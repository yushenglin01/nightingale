// Package sshops holds short-lived, chat-scoped SSH grants. The model can run
// fixed diagnostics; arbitrary commands require an authenticated UI approval.
package sshops

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/url"
	"regexp"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/ccfos/nightingale/v6/pkg/sshonboard"
	"github.com/google/uuid"
	"golang.org/x/crypto/ssh"
)

var ErrUnavailable = errors.New("ssh_ops_unavailable")
var ErrBusy = errors.New("ssh_ops_busy")

const lifetime = time.Hour
const outputLimit = 24 * 1024

type Snapshot struct {
	ID          string `json:"id"`
	Host        string `json:"host,omitempty"`
	Port        int    `json:"port,omitempty"`
	Username    string `json:"username,omitempty"`
	Fingerprint string `json:"fingerprint,omitempty"`
	Phase       string `json:"phase"`
	ExpiresAt   int64  `json:"expires_at"`
}
type Result struct {
	Output     string `json:"output"`
	ExitCode   int    `json:"exit_code"`
	Truncated  bool   `json:"truncated"`
	Error      string `json:"error,omitempty"`
	StartedAt  int64  `json:"started_at"`
	FinishedAt int64  `json:"finished_at"`
}
type Proposal struct {
	ID                  string  `json:"id"`
	SessionID           string  `json:"session_id"`
	Host                string  `json:"host"`
	Username            string  `json:"username"`
	Reason              string  `json:"reason"`
	Command             string  `json:"command"`
	VerifyCommand       string  `json:"verify_command"`
	VerificationService string  `json:"verification_service,omitempty"`
	RecoveryCheck       *Result `json:"recovery_check,omitempty"`
	Phase               string  `json:"phase"`
	Result              *Result `json:"result,omitempty"`
	Verification        *Result `json:"verification,omitempty"`
	CreatedAt           int64   `json:"created_at"`
}
type session struct {
	hostID string
	Snapshot
	owner   int64
	chat    string
	client  *ssh.Client
	secrets []string
	busy    bool
	cancel  context.CancelFunc
}
type Manager struct {
	mu        sync.Mutex
	sessions  map[string]*session
	proposals map[string]*Proposal
	// runner is replaceable only in package tests, never through HTTP/model input.
	runner func(context.Context, *ssh.Client, string, []string) Result
}

var Default = NewManager()

func NewManager() *Manager {
	return &Manager{sessions: map[string]*session{}, proposals: map[string]*Proposal{}, runner: runSSH}
}
func (m *Manager) owned(id string, owner int64, chat string) (*session, error) {
	s := m.sessions[id]
	if s == nil || owner != s.owner || (chat != "" && chat != s.chat) || time.Now().Unix() >= s.ExpiresAt {
		return nil, ErrUnavailable
	}
	return s, nil
}
func (m *Manager) Create(owner int64, chat string) (Snapshot, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if owner <= 0 || chat == "" || len(m.sessions) >= 128 {
		return Snapshot{}, ErrUnavailable
	}
	for _, s := range m.sessions {
		if s.owner == owner && s.chat == chat && (s.Phase == "pending" || s.Phase == "ready") && time.Now().Unix() < s.ExpiresAt {
			return s.Snapshot, nil
		}
	}
	s := &session{Snapshot: Snapshot{ID: uuid.NewString(), Phase: "pending", ExpiresAt: time.Now().Add(lifetime).Unix()}, owner: owner, chat: chat}
	m.sessions[s.ID] = s
	time.AfterFunc(lifetime, func() { m.expire(s.ID) })
	return s.Snapshot, nil
}
func (m *Manager) expire(id string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if s := m.sessions[id]; s != nil {
		m.closeLocked(s)
		delete(m.sessions, id)
	}
	for k, p := range m.proposals {
		if p.SessionID == id {
			delete(m.proposals, k)
		}
	}
}
func (m *Manager) closeLocked(s *session) {
	s.Phase = "closed"
	s.secrets = nil
	if s.cancel != nil {
		s.cancel()
	}
	if s.client != nil {
		s.client.Close()
		s.client = nil
	}
	for _, p := range m.proposals {
		if p.SessionID == s.ID && p.Phase == "pending" {
			p.Phase = "cancelled"
		}
	}
}
func (m *Manager) Close(id string, owner int64, chat string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	s, e := m.owned(id, owner, chat)
	if e != nil {
		return e
	}
	m.closeLocked(s)
	return nil
}
func (m *Manager) Get(id string, owner int64, chat string) (Snapshot, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	s, e := m.owned(id, owner, chat)
	if e != nil {
		return Snapshot{}, e
	}
	return s.Snapshot, nil
}
func (m *Manager) List(owner int64, chat string) []Snapshot {
	m.mu.Lock()
	defer m.mu.Unlock()
	out := []Snapshot{}
	for _, s := range m.sessions {
		if s.owner == owner && s.chat == chat && time.Now().Unix() < s.ExpiresAt {
			out = append(out, s.Snapshot)
		}
	}
	return out
}
func (m *Manager) Probe(ctx context.Context, id string, owner int64, host string, port int) (Snapshot, error) {
	if e := sshonboard.ValidateAddress(host, port); e != nil {
		return Snapshot{}, e
	}
	m.mu.Lock()
	s, e := m.owned(id, owner, "")
	if e != nil {
		m.mu.Unlock()
		return Snapshot{}, e
	}
	if s.Phase != "pending" && s.Phase != "ready" {
		m.mu.Unlock()
		return Snapshot{}, ErrUnavailable
	}
	s.Host = host
	s.Port = port
	s.Phase = "probing"
	s.Fingerprint = ""
	m.mu.Unlock()
	fp, e := sshonboard.Fingerprint(ctx, host, port)
	m.mu.Lock()
	defer m.mu.Unlock()
	if s.Phase == "probing" {
		s.Phase = "pending"
		if e == nil {
			s.Fingerprint = fp
			s.Phase = "ready"
		}
	}
	return s.Snapshot, e
}
func (m *Manager) Connect(ctx context.Context, id string, owner int64, fp string, cred sshonboard.Credentials) (Snapshot, error) {
	if e := sshonboard.ValidateCredentials(cred); e != nil {
		return Snapshot{}, e
	}
	m.mu.Lock()
	s, e := m.owned(id, owner, "")
	if e != nil {
		m.mu.Unlock()
		return Snapshot{}, e
	}
	if s.Phase != "ready" || fp == "" || fp != s.Fingerprint {
		m.mu.Unlock()
		return Snapshot{}, ErrUnavailable
	}
	s.Phase = "connecting"
	host, port := s.Host, s.Port
	m.mu.Unlock()
	client, e := sshonboard.DialPinned(ctx, host, port, fp, cred)
	m.mu.Lock()
	defer m.mu.Unlock()
	if s.Phase != "connecting" || time.Now().Unix() >= s.ExpiresAt {
		if client != nil {
			client.Close()
		}
		return Snapshot{}, ErrUnavailable
	}
	if e != nil {
		s.Phase = "ready"
		return s.Snapshot, e
	}
	s.client = client
	s.Username = cred.Username
	s.Phase = "connected"
	s.secrets = []string{cred.Password, cred.PrivateKey, cred.Passphrase}
	return s.Snapshot, nil
}
func (m *Manager) acquire(id string, owner int64, chat string) (*session, *ssh.Client, []string, error) {
	s, e := m.owned(id, owner, chat)
	if e != nil {
		return nil, nil, nil, e
	}
	if s.Phase != "connected" {
		return nil, nil, nil, ErrUnavailable
	}
	if s.busy {
		return nil, nil, nil, ErrBusy
	}
	n := 0
	for _, v := range m.sessions {
		if v.busy {
			n++
		}
	}
	if n >= 8 {
		return nil, nil, nil, ErrBusy
	}
	s.busy = true
	return s, s.client, append([]string(nil), s.secrets...), nil
}
func (m *Manager) Diagnose(ctx context.Context, id string, owner int64, chat, action, service string) (Result, error) {
	command, e := DiagnosticCommand(action, service)
	if e != nil {
		return Result{}, e
	}
	m.mu.Lock()
	s, client, secrets, e := m.acquire(id, owner, chat)
	if e != nil {
		m.mu.Unlock()
		return Result{}, e
	}
	ctx, cancel := context.WithCancel(ctx)
	s.cancel = cancel
	m.mu.Unlock()
	defer cancel()
	r := m.runner(ctx, client, command, secrets)
	m.mu.Lock()
	s.busy = false
	s.cancel = nil
	m.mu.Unlock()
	return r, nil
}

var serviceName = regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9_.@:-]{0,127}$`)

func DiagnosticCommand(action, service string) (string, error) {
	switch action {
	case "config_list", "config_summary", "config_fingerprint":
		return configDiagnostic(action, service)
	case "overview":
		return "date -Is; hostname; uname -srmo; uptime; free -m; df -h -x tmpfs -x devtmpfs; systemctl --no-pager --failed", nil
	case "processes":
		return "ps -eo pid,ppid,user,stat,pcpu,pmem,comm --sort=-pcpu | sed -n '1,60p'", nil
	case "network":
		return "ip -brief address; ip route; ss -s; ss -lntup", nil
	case "services":
		return "systemctl --no-pager --plain list-units --type=service --all | sed -n '1,100p'; systemctl --no-pager list-timers --all | sed -n '1,60p'", nil
	case "containers":
		return "docker ps --format '{{.ID}} {{.Names}} {{.Status}} {{.Ports}}'", nil
	case "file_tail":
		if !regexp.MustCompile(`^/var/log/[a-zA-Z0-9._/-]{1,240}$`).MatchString(service) {
			return "", errors.New("ssh_ops_invalid_path")
		}
		return "p=$(readlink -f -- '" + service + "') || exit 2; case \"$p\" in /var/log/*) [ -f \"$p\" ] && tail -n 120 -- \"$p\" ;; *) exit 2 ;; esac", nil
	case "http":
		u, e := url.Parse(service)
		if e != nil || (u.Scheme != "http" && u.Scheme != "https") || (u.Hostname() != "127.0.0.1" && u.Hostname() != "::1" && u.Hostname() != "localhost") || u.User != nil || u.RawQuery != "" || u.Fragment != "" || !regexp.MustCompile(`^https?://[a-zA-Z0-9.:\[\]/_-]+$`).MatchString(service) {
			return "", errors.New("ssh_ops_invalid_url")
		}
		return "curl --noproxy '*' --proto '=http,https' --connect-timeout 3 --max-time 10 --silent --show-error --fail --output /dev/null --write-out 'http_status=%{http_code} elapsed=%{time_total}\\n' '" + service + "'", nil
	case "service", "service_details", "service_config", "logs", "logs_recent", "logs_since_restart":
		if !serviceName.MatchString(service) {
			return "", errors.New("ssh_ops_invalid_service")
		}
		if action == "service_config" {
			return "systemctl --no-pager cat -- '" + service + "' | awk '/^# \\// || /^\\[/ || /^(Description|After|Requires|Wants|ConditionPathExists|ConditionPathIsDirectory|AssertPathExists|Type|User|Group|WorkingDirectory|ConfigurationDirectory|Restart|RestartSec|TimeoutStartSec)=/ {print}'", nil
		}
		if action == "service_details" {
			return "systemctl --no-pager show --property=Id,LoadState,ActiveState,SubState,Result,ConditionResult,AssertResult,Conditions,Asserts,Requires,Wants,After,TriggeredBy,FragmentPath,DropInPaths,WorkingDirectory,User -- '" + service + "'", nil
		}
		if action == "logs_since_restart" {
			return "since=$(systemctl show --property=ActiveEnterTimestamp --value -- '" + service + "') || exit 2; [ -n \"$since\" ] && [ \"$since\" != 'n/a' ] || exit 2; date -Is; printf 'service_active_since=%s\\n' \"$since\"; journalctl --no-pager --output=short-iso --since \"$since\" -n 120 -u '" + service + "'", nil
		}
		if action == "logs_recent" {
			return "date -Is; journalctl --no-pager --output=short-iso --since '2 minutes ago' -n 120 -u '" + service + "'", nil
		}
		if action == "service" {
			return "systemctl --no-pager show --property=Id,LoadState,ActiveState,SubState,MainPID,ExecMainStatus,NRestarts,ActiveEnterTimestamp,Result -- '" + service + "'", nil
		}
		return "journalctl --no-pager --output=short-iso --since '30 minutes ago' -n 120 -u '" + service + "'", nil
	}
	return "", errors.New("ssh_ops_invalid_action")
}
func (m *Manager) Propose(id string, owner int64, chat, reason, command, verify string) (Proposal, error) {
	return m.ProposeWithService(id, owner, chat, reason, command, verify, "")
}
func (m *Manager) ProposeWithService(id string, owner int64, chat, reason, command, verify, service string) (Proposal, error) {
	if service != "" && !serviceName.MatchString(service) {
		return Proposal{}, errors.New("ssh_ops_invalid_service")
	}
	if strings.TrimSpace(reason) == "" || len(reason) > 2000 || strings.TrimSpace(command) == "" || len(command) > 8192 || strings.TrimSpace(verify) == "" || len(verify) > 8192 || strings.ContainsRune(command+verify, 0) {
		return Proposal{}, errors.New("ssh_ops_invalid_command")
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	s, e := m.owned(id, owner, chat)
	if e != nil {
		return Proposal{}, e
	}
	if s.Phase != "connected" {
		return Proposal{}, ErrUnavailable
	}
	n := 0
	for _, p := range m.proposals {
		if p.SessionID == id {
			n++
		}
		if p.SessionID == id && p.Phase == "pending" && p.Command == command && p.VerifyCommand == verify && p.VerificationService == service {
			return *p, nil
		}
	}
	if n >= 100 {
		return Proposal{}, ErrUnavailable
	}
	for _, secret := range s.secrets {
		if secret != "" && strings.Contains(reason+command+verify, secret) {
			return Proposal{}, errors.New("ssh_ops_secret_in_command")
		}
	}
	p := &Proposal{ID: uuid.NewString(), SessionID: id, Host: s.Host, Username: s.Username, Reason: reason, Command: command, VerifyCommand: verify, VerificationService: service, Phase: "pending", CreatedAt: time.Now().Unix()}
	m.proposals[p.ID] = p
	return *p, nil
}
func cloneProposal(p *Proposal) Proposal {
	b, _ := json.Marshal(p)
	var out Proposal
	_ = json.Unmarshal(b, &out)
	return out
}
func (m *Manager) Proposal(id string, owner int64, chat string) (Proposal, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	p := m.proposals[id]
	if p == nil {
		return Proposal{}, ErrUnavailable
	}
	if _, e := m.owned(p.SessionID, owner, chat); e != nil {
		return Proposal{}, e
	}
	return cloneProposal(p), nil
}

// Approve is called only by the HTTP route, never exposed as a model tool.
// Commands are immutable; the approval body cannot substitute a different script.
func (m *Manager) Approve(id string, owner int64) (Proposal, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	p := m.proposals[id]
	if p == nil {
		return Proposal{}, ErrUnavailable
	}
	if _, e := m.owned(p.SessionID, owner, ""); e != nil {
		return Proposal{}, e
	}
	if p.Phase != "pending" {
		return Proposal{}, ErrUnavailable
	}
	s, client, secrets, e := m.acquire(p.SessionID, owner, "")
	if e != nil {
		return Proposal{}, e
	}
	// Approved work outlives the HTTP request and has no fixed execution deadline.
	// Revoking or expiring the grant still cancels the action and its checks.
	ctx, cancel := context.WithCancel(context.Background())
	s.cancel = cancel
	p.Phase = "running"
	initial := *p
	go func() {
		defer cancel()
		actionStarted := time.Now().Unix()
		r := m.runner(ctx, client, initial.Command, secrets)
		var v *Result
		if r.Error == "" && r.ExitCode == 0 && ctx.Err() == nil {
			result := m.runner(ctx, client, initial.VerifyCommand, secrets)
			v = &result
		}
		var recovery *Result
		if initial.VerificationService != "" && ctx.Err() == nil && r.Error == "" {
			check := m.runner(ctx, client, recoveryCommand(initial.VerificationService, actionStarted), secrets)
			recovery = &check
		}
		m.mu.Lock()
		defer m.mu.Unlock()
		s.busy = false
		s.cancel = nil
		p.Result = &r
		p.Verification = v
		p.RecoveryCheck = recovery
		p.Phase = "failed"
		if r.ExitCode == 0 && r.Error == "" && v != nil && v.ExitCode == 0 && v.Error == "" && (initial.VerificationService == "" || (recovery != nil && recovery.ExitCode == 0 && recovery.Error == "")) {
			p.Phase = "succeeded"
		}
		if ctx.Err() != nil || r.Error == "ssh_ops_interrupted" || (v != nil && v.Error == "ssh_ops_interrupted") || (recovery != nil && recovery.Error == "ssh_ops_interrupted") {
			p.Phase = "interrupted"
		}
	}()
	return initial, nil
}
func (m *Manager) CancelProposal(id string, owner int64) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	p := m.proposals[id]
	if p == nil {
		return ErrUnavailable
	}
	if _, e := m.owned(p.SessionID, owner, ""); e != nil {
		return e
	}
	if p.Phase != "pending" {
		return ErrUnavailable
	}
	p.Phase = "cancelled"
	return nil
}

type boundedOutput struct {
	mu        sync.Mutex
	b         []byte
	truncated bool
}

func (b *boundedOutput) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	n := len(p)
	space := outputLimit - len(b.b)
	if n > space {
		b.truncated = true
		p = p[:space]
	}
	b.b = append(b.b, p...)
	return n, nil
}

var pem = regexp.MustCompile(`(?s)-----BEGIN [^-]*PRIVATE KEY-----.*?(-----END [^-]*PRIVATE KEY-----|$)`)
var secretField = regexp.MustCompile(`(?im)(\b(?:password|passwd|pwd|token|api[_-]?key|secret|authorization|cookie|set-cookie)\b["']?\s*[:=]\s*)[^\r\n]+`)
var bearer = regexp.MustCompile(`(?i)\bBearer\s+[a-zA-Z0-9._~+/=-]+`)
var urlAuth = regexp.MustCompile(`(https?://)[^\s/@]+:[^\s/@]+@`)

func Redact(s string, secrets []string) string {
	for _, v := range secrets {
		if v != "" {
			s = strings.ReplaceAll(s, v, "[REDACTED]")
		}
	}
	s = pem.ReplaceAllString(s, "[REDACTED PRIVATE KEY]")
	s = secretField.ReplaceAllString(s, "${1}[REDACTED]")
	s = bearer.ReplaceAllString(s, "Bearer [REDACTED]")
	s = urlAuth.ReplaceAllString(s, "${1}[REDACTED]@")
	return strings.ToValidUTF8(s, "")
}
func runSSH(ctx context.Context, client *ssh.Client, command string, secrets []string) Result {
	r := Result{ExitCode: -1, StartedAt: time.Now().Unix()}
	finish := func() Result { r.FinishedAt = time.Now().Unix(); return r }
	if ctx.Err() != nil {
		r.Error = "ssh_ops_interrupted"
		return finish()
	}
	if client == nil {
		r.Error = "ssh_ops_disconnected"
		return finish()
	}
	// Closing a stuck transport also interrupts NewSession channel creation.
	stop := context.AfterFunc(ctx, func() { client.Close() })
	defer stop()
	sh, e := client.NewSession()
	if e != nil {
		r.Error = "ssh_ops_disconnected"
		if ctx.Err() != nil {
			r.Error = "ssh_ops_interrupted"
		}
		return finish()
	}
	defer sh.Close()
	output := &boundedOutput{}
	sh.Stdout = output
	sh.Stderr = output
	sh.Stdin = strings.NewReader("export LC_ALL=C\nset -euo pipefail\n" + command + "\n")
	// The script runs until completion or context/transport interruption.
	e = sh.Run("bash -s")
	output.mu.Lock()
	r.Output = Redact(string(output.b), secrets)
	r.Truncated = output.truncated
	output.mu.Unlock()
	if !utf8.ValidString(r.Output) {
		r.Output = strings.ToValidUTF8(r.Output, "")
	}
	if ctx.Err() != nil {
		r.Error = "ssh_ops_interrupted"
		return finish()
	}
	if e == nil {
		r.ExitCode = 0
	} else {
		var status *ssh.ExitError
		if errors.As(e, &status) {
			r.ExitCode = status.ExitStatus()
		} else {
			r.Error = "ssh_ops_disconnected"
		}
	}
	return finish()
}

// Keep output errors static: SSH server errors can contain remote data.
var _ io.Writer = (*boundedOutput)(nil)

func timeNowUnix() int64 { return time.Now().Unix() }
func (m *Manager) newHostGrant(h storedHost, chat string) (Snapshot, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if len(m.sessions) >= 128 {
		return Snapshot{}, ErrUnavailable
	}
	s := &session{Snapshot: Snapshot{ID: uuid.NewString(), Host: h.Host.Host, Port: h.Port, Fingerprint: h.Fingerprint, Phase: "ready", ExpiresAt: time.Now().Add(lifetime).Unix()}, owner: h.Owner, chat: chat, hostID: h.ID}
	m.sessions[s.ID] = s
	time.AfterFunc(lifetime, func() { m.expire(s.ID) })
	return s.Snapshot, nil
}
