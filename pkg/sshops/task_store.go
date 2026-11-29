package sshops

import (
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/google/uuid"
)

var ErrTaskStore = errors.New("ssh_tasks_store_unavailable")

type taskStore struct {
	dir  string
	aead cipher.AEAD
}

// ConfigureHistory must run before serving requests. Only redacted execution
// evidence is archived; SSH credentials and live grants are never serialized.
func (m *Manager) ConfigureHistory(dir string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.store != nil {
		return nil
	}
	if err := os.MkdirAll(dir, 0700); err != nil {
		return ErrTaskStore
	}
	info, err := os.Lstat(dir)
	if err != nil || !info.IsDir() || info.Mode().Perm()&0077 != 0 {
		return ErrTaskStore
	}
	keyPath := filepath.Join(dir, "key")
	key, err := os.ReadFile(keyPath)
	if os.IsNotExist(err) {
		existing, e := filepath.Glob(filepath.Join(dir, "*.enc"))
		if e != nil || len(existing) > 0 {
			return ErrTaskStore
		}
		key = make([]byte, 32)
		if _, e = rand.Read(key); e != nil {
			return ErrTaskStore
		}
		file, e := os.OpenFile(keyPath, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
		if e != nil {
			return ErrTaskStore
		}
		_, e = file.Write(key)
		syncErr := file.Sync()
		closeErr := file.Close()
		if e != nil || syncErr != nil || closeErr != nil {
			return ErrTaskStore
		}
	} else if err != nil {
		return ErrTaskStore
	}
	info, err = os.Lstat(keyPath)
	if err != nil || !info.Mode().IsRegular() || info.Mode().Perm()&0077 != 0 || len(key) != 32 {
		return ErrTaskStore
	}
	block, err := aes.NewCipher(key)
	if err != nil {
		return ErrTaskStore
	}
	aead, err := cipher.NewGCM(block)
	if err != nil {
		return ErrTaskStore
	}
	store := &taskStore{dir: dir, aead: aead}
	files, err := filepath.Glob(filepath.Join(dir, "*.enc"))
	if err != nil {
		return ErrTaskStore
	}
	restored := map[string]*Proposal{}
	for _, file := range files {
		id := strings.TrimSuffix(filepath.Base(file), ".enc")
		if _, err = uuid.Parse(id); err != nil {
			return ErrTaskStore
		}
		info, err = os.Lstat(file)
		if err != nil || !info.Mode().IsRegular() || info.Size() > 2*1024*1024 || info.Mode().Perm()&0077 != 0 {
			return ErrTaskStore
		}
		data, e := os.ReadFile(file)
		if e != nil || len(data) < aead.NonceSize() {
			return ErrTaskStore
		}
		plain, e := aead.Open(nil, data[:aead.NonceSize()], data[aead.NonceSize():], []byte("n9e-ssh-task-v1:"+id))
		if e != nil {
			return ErrTaskStore
		}
		var p Proposal
		if json.Unmarshal(plain, &p) != nil || p.ID != id || p.OwnerID <= 0 || p.ChatID == "" {
			return ErrTaskStore
		}
		if p.Phase == "running" || p.Phase == "stopping" {
			p.Phase = "interrupted"
			p.StopStatus = "unknown"
			p.StopReason = "server_restarted"
			p.Stage = "done"
			p.FinishedAt = time.Now().Unix()
			p.UpdatedAt = p.FinishedAt
		} else if p.Phase == "pending" {
			p.Phase = "cancelled"
			p.StopReason = "authorization_expired"
			p.Stage = "done"
			p.FinishedAt = time.Now().Unix()
			p.UpdatedAt = p.FinishedAt
		}
		if err = store.save(&p); err != nil {
			return err
		}
		restored[id] = &p
	}
	m.store = store
	for id, p := range restored {
		m.proposals[id] = p
	}
	return nil
}
func (s *taskStore) save(p *Proposal) error {
	if _, err := uuid.Parse(p.ID); err != nil {
		return ErrTaskStore
	}
	plain, err := json.Marshal(p)
	if err != nil {
		return ErrTaskStore
	}
	nonce := make([]byte, s.aead.NonceSize())
	if _, err = rand.Read(nonce); err != nil {
		return ErrTaskStore
	}
	encrypted := s.aead.Seal(nonce, nonce, plain, []byte("n9e-ssh-task-v1:"+p.ID))
	f, err := os.CreateTemp(s.dir, ".task-*")
	if err != nil {
		return ErrTaskStore
	}
	defer os.Remove(f.Name())
	if _, err = f.Write(encrypted); err != nil {
		f.Close()
		return ErrTaskStore
	}
	if err = f.Sync(); err != nil {
		f.Close()
		return ErrTaskStore
	}
	if err = f.Close(); err != nil {
		return ErrTaskStore
	}
	if err = os.Rename(f.Name(), filepath.Join(s.dir, p.ID+".enc")); err != nil {
		return ErrTaskStore
	}
	return nil
}
func (m *Manager) saveLocked(p *Proposal) error {
	if m.store == nil {
		return nil
	}
	p.RecordError = ""
	if err := m.store.save(p); err != nil {
		p.RecordError = ErrTaskStore.Error()
		return err
	}
	return nil
}
func (m *Manager) taskOwned(id string, owner int64, chat string) (*Proposal, error) {
	p := m.proposals[id]
	if p == nil || p.OwnerID != owner || (chat != "" && p.ChatID != chat) {
		return nil, ErrUnavailable
	}
	return p, nil
}

type TaskPage struct {
	Items   []Proposal `json:"items"`
	Total   int        `json:"total"`
	Active  int        `json:"active"`
	Pending int        `json:"pending"`
}

func (m *Manager) Tasks(owner int64, offset, limit int) TaskPage {
	m.mu.Lock()
	defer m.mu.Unlock()
	if offset < 0 {
		offset = 0
	}
	if limit <= 0 || limit > 100 {
		limit = 30
	}
	page := TaskPage{Items: []Proposal{}}
	list := []*Proposal{}
	for _, p := range m.proposals {
		if p.OwnerID == owner {
			list = append(list, p)
			if p.Phase == "running" || p.Phase == "stopping" {
				page.Active++
			}
			if p.Phase == "pending" {
				page.Pending++
			}
		}
	}
	sort.Slice(list, func(i, j int) bool {
		if list[i].CreatedAt == list[j].CreatedAt {
			return list[i].ID > list[j].ID
		}
		return list[i].CreatedAt > list[j].CreatedAt
	})
	page.Total = len(list)
	for i := offset; i < len(list) && i < offset+limit; i++ {
		p := *list[i]
		p.Command = ""
		p.VerifyCommand = ""
		p.Result = nil
		p.Verification = nil
		p.RecoveryCheck = nil
		page.Items = append(page.Items, p)
	}
	return page
}
func (m *Manager) StopProposal(id string, owner int64) (Proposal, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	p, err := m.taskOwned(id, owner, "")
	if err != nil {
		return Proposal{}, err
	}
	if p.Phase != "running" && p.Phase != "stopping" {
		return cloneProposal(p), nil
	}
	if p.Phase == "stopping" {
		return cloneProposal(p), nil
	}
	s := m.sessions[p.SessionID]
	if s == nil || s.cancel == nil {
		return Proposal{}, ErrUnavailable
	}
	p.Phase = "stopping"
	p.StopStatus = "requested"
	p.StopReason = "user_requested"
	p.UpdatedAt = time.Now().Unix()
	// A storage failure must not prevent the operator from stopping a command.
	_ = m.saveLocked(p)
	s.cancel()
	return cloneProposal(p), nil
}
