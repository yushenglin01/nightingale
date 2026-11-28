package sshops

import (
	"context"
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"

	"github.com/ccfos/nightingale/v6/pkg/sshonboard"
	"github.com/google/uuid"
)

var ErrHostStore = errors.New("ssh_hosts_store_unavailable")

type Host struct {
	ID          string `json:"id"`
	Name        string `json:"name"`
	Host        string `json:"host"`
	Port        int    `json:"port"`
	Username    string `json:"username"`
	Fingerprint string `json:"fingerprint"`
	Enabled     bool   `json:"enabled"`
	AuthType    string `json:"auth_type"`
	TargetIdent string `json:"target_ident,omitempty"`
	TargetID    int64  `json:"target_id,omitempty"`
}
type HostInput struct {
	Host
	Password   string `json:"password,omitempty"`
	PrivateKey string `json:"private_key,omitempty"`
	Passphrase string `json:"passphrase,omitempty"`
}
type storedHost struct {
	Host
	Owner       int64                  `json:"owner"`
	Credentials sshonboard.Credentials `json:"credentials"`
}

// HostStore encrypts the entire host document, including credentials, using a
// per-installation AES-GCM key. Keep this directory outside source control.
type HostStore struct {
	mu    sync.Mutex
	dir   string
	aead  cipher.AEAD
	hosts map[string]storedHost
}

var HostDirectory string
var storeMu sync.Mutex
var hostStore *HostStore

func Hosts() (*HostStore, error) {
	storeMu.Lock()
	defer storeMu.Unlock()
	if hostStore != nil {
		return hostStore, nil
	}
	if HostDirectory == "" {
		return nil, ErrHostStore
	}
	s, e := OpenHostStore(HostDirectory)
	if e != nil {
		return nil, e
	}
	hostStore = s
	return s, nil
}
func OpenHostStore(dir string) (*HostStore, error) {
	if e := os.MkdirAll(dir, 0700); e != nil {
		return nil, ErrHostStore
	}
	st, e := os.Stat(dir)
	if e != nil || st.Mode().Perm()&0077 != 0 {
		return nil, ErrHostStore
	}
	keyPath := filepath.Join(dir, "key")
	key, e := os.ReadFile(keyPath)
	if os.IsNotExist(e) {
		// Never silently generate a replacement key for an existing encrypted store.
		if _, err := os.Stat(filepath.Join(dir, "hosts.enc")); !os.IsNotExist(err) {
			return nil, ErrHostStore
		}
		key = make([]byte, 32)
		if _, e = rand.Read(key); e != nil {
			return nil, ErrHostStore
		}
		f, err := os.OpenFile(keyPath, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
		if err != nil {
			return nil, ErrHostStore
		}
		_, e = f.Write(key)
		closeErr := f.Close()
		if e != nil || closeErr != nil {
			return nil, ErrHostStore
		}
	} else if e != nil {
		return nil, ErrHostStore
	}
	st, e = os.Lstat(keyPath)
	if e != nil || !st.Mode().IsRegular() || st.Mode().Perm()&0077 != 0 || len(key) != 32 {
		return nil, ErrHostStore
	}
	block, e := aes.NewCipher(key)
	if e != nil {
		return nil, ErrHostStore
	}
	aead, e := cipher.NewGCM(block)
	if e != nil {
		return nil, ErrHostStore
	}
	s := &HostStore{dir: dir, aead: aead, hosts: map[string]storedHost{}}
	b, e := os.ReadFile(filepath.Join(dir, "hosts.enc"))
	if os.IsNotExist(e) {
		return s, nil
	}
	if e != nil || len(b) < aead.NonceSize() {
		return nil, ErrHostStore
	}
	plain, e := aead.Open(nil, b[:aead.NonceSize()], b[aead.NonceSize():], []byte("nightingale-ssh-hosts-v1"))
	if e != nil {
		return nil, ErrHostStore
	}
	if json.Unmarshal(plain, &s.hosts) != nil || s.hosts == nil {
		return nil, ErrHostStore
	}
	return s, nil
}
func (s *HostStore) persist(next map[string]storedHost) error {
	plain, e := json.Marshal(next)
	if e != nil {
		return ErrHostStore
	}
	nonce := make([]byte, s.aead.NonceSize())
	if _, e = rand.Read(nonce); e != nil {
		return ErrHostStore
	}
	b := s.aead.Seal(nonce, nonce, plain, []byte("nightingale-ssh-hosts-v1"))
	f, e := os.CreateTemp(s.dir, ".hosts-*")
	if e != nil {
		return ErrHostStore
	}
	defer os.Remove(f.Name())
	if _, e = f.Write(b); e != nil {
		f.Close()
		return ErrHostStore
	}
	if e = f.Sync(); e != nil {
		f.Close()
		return ErrHostStore
	}
	if e = f.Close(); e != nil {
		return ErrHostStore
	}
	if e = os.Rename(f.Name(), filepath.Join(s.dir, "hosts.enc")); e != nil {
		return ErrHostStore
	}
	s.hosts = next
	return nil
}
func (s *HostStore) List(owner int64) []Host {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := []Host{}
	for _, h := range s.hosts {
		if h.Owner == owner {
			out = append(out, h.Host)
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out
}
func (s *HostStore) get(id string, owner int64) (storedHost, error) {
	h, ok := s.hosts[id]
	if !ok || h.Owner != owner {
		return storedHost{}, ErrUnavailable
	}
	return h, nil
}
func (s *HostStore) Save(ctx context.Context, owner int64, in HostInput) (Host, error) {
	if owner <= 0 || strings.TrimSpace(in.Name) == "" || len(in.Name) > 128 {
		return Host{}, errors.New("ssh_hosts_invalid_name")
	}
	if e := sshonboard.ValidateAddress(in.Host.Host, in.Port); e != nil {
		return Host{}, e
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	in.TargetIdent, in.TargetID = "", 0 // Bindings are managed separately, never trusted from save input.
	cred := sshonboard.Credentials{Username: in.Username, Password: in.Password, PrivateKey: in.PrivateKey, Passphrase: in.Passphrase}
	if in.ID != "" {
		old, e := s.get(in.ID, owner)
		if e != nil {
			return Host{}, e
		}
		if in.Host.Host == old.Host.Host && in.Port == old.Port && in.Username == old.Username && in.Fingerprint == old.Fingerprint {
			in.TargetIdent, in.TargetID = old.TargetIdent, old.TargetID
		}
		if in.Password == "" && in.PrivateKey == "" {
			if in.Host.Host != old.Host.Host || in.Port != old.Port || in.Username != old.Username {
				return Host{}, errors.New("ssh_hosts_credentials_required")
			}
			cred = old.Credentials
		}
	} else {
		if len(s.hosts) >= 1000 {
			return Host{}, ErrUnavailable
		}
		in.ID = uuid.NewString()
	}
	if e := sshonboard.ValidateCredentials(cred); e != nil {
		return Host{}, e
	}
	// A save is also an authenticated connectivity test with the exact reviewed key.
	client, e := sshonboard.DialPinned(ctx, in.Host.Host, in.Port, in.Fingerprint, cred)
	if e != nil {
		return Host{}, e
	}
	client.Close()
	in.AuthType = "password"
	if cred.PrivateKey != "" {
		in.AuthType = "key"
	}
	next := make(map[string]storedHost, len(s.hosts)+1)
	for id, h := range s.hosts {
		next[id] = h
	}
	next[in.ID] = storedHost{Host: in.Host, Owner: owner, Credentials: cred}
	if e = s.persist(next); e != nil {
		return Host{}, e
	}
	Default.RevokeHost(in.ID, owner)
	return in.Host, nil
}

// SetTarget atomically assigns one connection per device per administrator.
// Replacing either side revokes existing sessions so an old grant cannot outlive a binding change.
func (s *HostStore) SetTarget(id string, owner int64, ident string, targetID int64) (Host, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	h, e := s.get(id, owner)
	if e != nil {
		return Host{}, e
	}
	if (ident == "") != (targetID == 0) || targetID < 0 {
		return Host{}, ErrUnavailable
	}
	next := make(map[string]storedHost, len(s.hosts))
	revoked := []string{id}
	for k, v := range s.hosts {
		if ident != "" && v.Owner == owner && v.TargetIdent == ident {
			v.TargetIdent, v.TargetID = "", 0
			revoked = append(revoked, k)
		}
		next[k] = v
	}
	h.TargetIdent, h.TargetID = ident, targetID
	next[id] = h
	if e = s.persist(next); e != nil {
		return Host{}, e
	}
	for _, k := range revoked {
		Default.RevokeHost(k, owner)
	}
	return h.Host, nil
}

func (s *HostStore) ForTarget(owner int64, ident string, targetID int64) *Host {
	s.mu.Lock()
	defer s.mu.Unlock()
	if ident == "" || targetID <= 0 {
		return nil
	}
	for _, h := range s.hosts {
		if h.Owner == owner && h.TargetIdent == ident && h.TargetID == targetID {
			out := h.Host
			return &out
		}
	}
	return nil
}

func (s *HostStore) SetEnabled(id string, owner int64, enabled bool) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	h, e := s.get(id, owner)
	if e != nil {
		return e
	}
	h.Enabled = enabled
	next := map[string]storedHost{}
	for k, v := range s.hosts {
		next[k] = v
	}
	next[id] = h
	if e = s.persist(next); e != nil {
		return e
	}
	if !enabled {
		Default.RevokeHost(id, owner)
	}
	return nil
}
func (s *HostStore) Delete(id string, owner int64) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if _, e := s.get(id, owner); e != nil {
		return e
	}
	next := map[string]storedHost{}
	for k, v := range s.hosts {
		if k != id {
			next[k] = v
		}
	}
	if e := s.persist(next); e != nil {
		return e
	}
	Default.RevokeHost(id, owner)
	return nil
}
func (s *HostStore) Open(ctx context.Context, id string, owner int64, chat string) (Snapshot, error) {
	return s.OpenTarget(ctx, id, owner, chat, "", 0)
}

func (s *HostStore) OpenTarget(ctx context.Context, id string, owner int64, chat, ident string, targetID int64) (Snapshot, error) {
	// Keep edits/revocation serialized with opening a reusable grant.
	s.mu.Lock()
	defer s.mu.Unlock()
	h, e := s.get(id, owner)
	if e != nil {
		return Snapshot{}, e
	}
	if ident != "" && (h.TargetIdent != ident || targetID <= 0 || h.TargetID != targetID) {
		return Snapshot{}, errors.New("ssh_target_binding_changed")
	}
	if !h.Enabled {
		return Snapshot{}, errors.New("ssh_hosts_disabled")
	}
	return Default.ConnectHost(ctx, h, chat)
}
func (m *Manager) RevokeHost(id string, owner int64) {
	m.mu.Lock()
	defer m.mu.Unlock()
	for _, s := range m.sessions {
		if s.hostID == id && s.owner == owner {
			m.closeLocked(s)
		}
	}
}
func (m *Manager) ConnectHost(ctx context.Context, h storedHost, chat string) (Snapshot, error) {
	if chat == "" {
		return Snapshot{}, ErrUnavailable
	}
	m.mu.Lock()
	for _, s := range m.sessions {
		if s.hostID == h.ID && s.owner == h.Owner && s.chat == chat && s.Phase == "connected" && s.ExpiresAt > timeNowUnix() {
			out := s.Snapshot
			m.mu.Unlock()
			return out, nil
		}
	}
	m.mu.Unlock()
	// Do not reuse an in-progress manual card for a different host.
	grant, e := m.newHostGrant(h, chat)
	if e != nil {
		return Snapshot{}, e
	}
	out, e := m.Connect(ctx, grant.ID, h.Owner, h.Fingerprint, h.Credentials)
	if e != nil {
		m.expire(grant.ID)
	}
	return out, e
}
