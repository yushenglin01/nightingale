// Package sshonboard runs bounded, operator-initiated Categraf installation jobs.
// Credentials and remote output never enter job snapshots or the AI transcript.
package sshonboard

import (
	"context"
	"errors"
	"sync"
	"time"

	"github.com/google/uuid"
)

type Snapshot struct {
	ID          string `json:"id"`
	Ident       string `json:"ident"`
	Host        string `json:"host,omitempty"`
	Port        int    `json:"port,omitempty"`
	Fingerprint string `json:"fingerprint,omitempty"`
	Phase       string `json:"phase"`
	Step        string `json:"step"`
	Error       string `json:"error,omitempty"`
	Heartbeat   bool   `json:"heartbeat"`
	Metrics     bool   `json:"metrics"`
}
type job struct {
	Snapshot
	owner   int64
	chat    string
	created time.Time
	cancel  context.CancelFunc
}
type Manager struct {
	mu   sync.Mutex
	jobs map[string]*job
}

var Default = NewManager()

func NewManager() *Manager { return &Manager{jobs: make(map[string]*job)} }

var ErrUnavailable = errors.New("ssh_job_unavailable")

func (m *Manager) Create(owner int64, chat string) (Snapshot, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	for id, j := range m.jobs {
		if time.Since(j.created) > 24*time.Hour {
			if j.cancel != nil {
				j.cancel()
			}
			delete(m.jobs, id)
		}
	}
	if owner <= 0 || chat == "" || len(m.jobs) >= 1000 {
		return Snapshot{}, ErrUnavailable
	}
	for _, j := range m.jobs {
		if j.owner == owner && j.chat == chat && !terminal(j.Phase) {
			return j.Snapshot, nil
		}
	}
	id := uuid.NewString()
	j := &job{Snapshot: Snapshot{ID: id, Ident: "n9e-" + id, Phase: "pending"}, owner: owner, chat: chat, created: time.Now()}
	m.jobs[id] = j
	return j.Snapshot, nil
}
func terminal(p string) bool { return p == "succeeded" || p == "failed" || p == "cancelled" }
func (m *Manager) owned(id string, owner int64) (*job, error) {
	j := m.jobs[id]
	if j == nil || j.owner != owner || time.Since(j.created) > 24*time.Hour {
		return nil, ErrUnavailable
	}
	return j, nil
}
func (m *Manager) Get(id string, owner int64) (Snapshot, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	j, e := m.owned(id, owner)
	if e != nil {
		return Snapshot{}, e
	}
	return j.Snapshot, nil
}
func (m *Manager) Probe(ctx context.Context, id string, owner int64, host string, port int) (Snapshot, error) {
	if err := ValidateAddress(host, port); err != nil {
		return Snapshot{}, err
	}
	m.mu.Lock()
	j, e := m.owned(id, owner)
	if e != nil {
		m.mu.Unlock()
		return Snapshot{}, e
	}
	if j.Phase != "pending" && j.Phase != "ready" {
		m.mu.Unlock()
		return Snapshot{}, ErrUnavailable
	}
	j.Phase = "probing"
	j.Fingerprint = ""
	j.Host = host
	j.Port = port
	m.mu.Unlock()
	fp, err := Fingerprint(ctx, host, port)
	m.mu.Lock()
	defer m.mu.Unlock()
	if j.Phase == "probing" {
		j.Phase = "pending"
		if err == nil {
			j.Fingerprint = fp
			j.Phase = "ready"
		}
	}
	return j.Snapshot, err
}

// Start consumes an intent exactly once. The runner is supplied by the server,
// never by a model or HTTP request. At most eight installs run per center.
func (m *Manager) Start(id string, owner int64, fingerprint string, run func(context.Context, Snapshot, func(string, bool, bool)) error) (Snapshot, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	j, e := m.owned(id, owner)
	if e != nil {
		return Snapshot{}, e
	}
	if j.Phase != "ready" || fingerprint == "" || j.Fingerprint != fingerprint {
		return Snapshot{}, ErrUnavailable
	}
	count := 0
	for _, v := range m.jobs {
		if v.cancel != nil && !terminal(v.Phase) {
			count++
		}
		if v.ID != id && v.Host == j.Host && v.Port == j.Port && v.cancel != nil && !terminal(v.Phase) {
			return Snapshot{}, ErrUnavailable
		}
	}
	if count >= 8 {
		return Snapshot{}, ErrUnavailable
	}
	ctx, cancel := context.WithTimeout(context.Background(), 12*time.Minute)
	j.cancel = cancel
	j.Phase = "connecting"
	j.Step = "connecting"
	snap := j.Snapshot
	go func() {
		defer cancel()
		err := run(ctx, snap, func(phase string, beat, metrics bool) {
			m.mu.Lock()
			defer m.mu.Unlock()
			if !terminal(j.Phase) {
				j.Phase = phase
				j.Step = phase
				j.Heartbeat = beat
				j.Metrics = metrics
			}
		})
		m.mu.Lock()
		defer m.mu.Unlock()
		if j.Phase == "cancelled" {
			return
		}
		if err != nil {
			j.Phase = "failed"
			j.Error = "ssh_execution_failed"
			var safe *Failure
			if errors.As(err, &safe) {
				j.Error = safe.Code
			}
			if ctx.Err() != nil {
				j.Error = "ssh_timeout"
			}
		} else if j.Heartbeat && j.Metrics {
			j.Phase = "succeeded"
		} else {
			j.Phase = "failed"
			j.Error = "ssh_verification_failed"
		}
	}()
	return snap, nil
}
func (m *Manager) Cancel(id string, owner int64) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	j, e := m.owned(id, owner)
	if e != nil {
		return e
	}
	if !terminal(j.Phase) {
		j.Phase = "cancelled"
		if j.cancel != nil {
			j.cancel()
		}
	}
	return nil
}

type Failure struct{ Code string }

func (e *Failure) Error() string { return e.Code }
func fail(code string) error     { return &Failure{Code: code} }
