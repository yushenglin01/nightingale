package sshops

import (
	"context"
	"github.com/stretchr/testify/require"
	"golang.org/x/crypto/ssh"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func connected(t *testing.T) (*Manager, Snapshot) {
	t.Helper()
	m := NewManager()
	s, e := m.Create(1, "chat-a")
	require.NoError(t, e)
	m.mu.Lock()
	m.sessions[s.ID].Phase = "connected"
	m.sessions[s.ID].Host = "fixture-host"
	m.sessions[s.ID].Username = "root"
	m.sessions[s.ID].secrets = []string{"fixture-secret"}
	m.mu.Unlock()
	t.Cleanup(func() { m.expire(s.ID) })
	return m, s
}
func TestSSHScopesAndSingleUseApproval(t *testing.T) {
	m, s := connected(t)
	var calls atomic.Int32
	m.runner = func(ctx context.Context, _ *ssh.Client, cmd string, _ []string) Result {
		calls.Add(1)
		return Result{ExitCode: 0, Output: cmd}
	}
	_, e := m.Diagnose(context.Background(), s.ID, 2, "chat-a", "overview", "")
	require.Error(t, e)
	_, e = m.Diagnose(context.Background(), s.ID, 1, "chat-b", "overview", "")
	require.Error(t, e)
	_, e = m.Propose(s.ID, 1, "chat-b", "repair", "echo action", "echo verified")
	require.Error(t, e)
	p, e := m.Propose(s.ID, 1, "chat-a", "repair", "echo action", "echo verified")
	require.NoError(t, e)
	require.EqualValues(t, 0, calls.Load(), "creating a proposal must not execute")
	_, e = m.Approve(p.ID, 2)
	require.Error(t, e)
	require.EqualValues(t, 0, calls.Load())
	_, e = m.Approve(p.ID, 1)
	require.NoError(t, e)
	_, e = m.Approve(p.ID, 1)
	require.Error(t, e, "approval is one-shot")
	require.Eventually(t, func() bool { p, e = m.Proposal(p.ID, 1, "chat-a"); return e == nil && p.Phase == "succeeded" }, time.Second, time.Millisecond)
	require.EqualValues(t, 2, calls.Load())
	require.Equal(t, "echo action", p.Result.Output)
	require.Equal(t, "echo verified", p.Verification.Output)
	p.Result.Output = "mutated"
	p, e = m.Proposal(p.ID, 1, "chat-a")
	require.NoError(t, e)
	require.Equal(t, "echo action", p.Result.Output)
	_, e = m.Proposal(p.ID, 1, "chat-b")
	require.Error(t, e)
}
func TestSSHVerificationFailureAndNoReplayAfterRevocation(t *testing.T) {
	m, s := connected(t)
	m.runner = func(_ context.Context, _ *ssh.Client, cmd string, _ []string) Result {
		if cmd == "verify" {
			return Result{ExitCode: 3}
		}
		return Result{ExitCode: 0}
	}
	p, e := m.Propose(s.ID, 1, "chat-a", "repair", "action", "verify")
	require.NoError(t, e)
	_, e = m.Approve(p.ID, 1)
	require.NoError(t, e)
	require.Eventually(t, func() bool { p, _ = m.Proposal(p.ID, 1, "chat-a"); return p.Phase == "failed" }, time.Second, time.Millisecond)
	require.Equal(t, 3, p.Verification.ExitCode)
	next, e := m.Propose(s.ID, 1, "chat-a", "repair", "next", "verify")
	require.NoError(t, e)
	require.NoError(t, m.Close(s.ID, 1, "chat-a"))
	_, e = m.Approve(next.ID, 1)
	require.Error(t, e)
	m.mu.Lock()
	require.Empty(t, m.sessions[s.ID].secrets)
	m.mu.Unlock()
}
func TestSSHDiagnosticValidationAndRedaction(t *testing.T) {
	for _, tc := range [][2]string{{"service", "categraf;id"}, {"logs", "--all"}, {"file_tail", "/etc/shadow"}, {"file_tail", "/var/log/a'"}, {"http", "http://example.com"}, {"http", "http://127.0.0.1/?token=secret"}, {"http", "http://u:p@127.0.0.1/health"}, {"exec", "id"}} {
		_, e := DiagnosticCommand(tc[0], tc[1])
		require.Error(t, e, tc)
	}
	for _, tc := range [][2]string{{"service", "categraf.service"}, {"logs", "app@worker.service"}, {"overview", ""}, {"file_tail", "/var/log/app.log"}, {"http", "http://127.0.0.1:8089/health"}} {
		_, e := DiagnosticCommand(tc[0], tc[1])
		require.NoError(t, e, tc)
	}
	raw := "fixture-secret\nAuthorization: Bearer abc123\npassword=hello\n{\"api_key\":\"xyz\"}\nhttps://user:pass@example.com\n-----BEGIN OPENSSH PRIVATE KEY-----\nxxx\n-----END OPENSSH PRIVATE KEY-----\nhealthy"
	redacted := Redact(raw, []string{"fixture-secret"})
	for _, value := range []string{"fixture-secret", "abc123", "hello", "xyz", "user:pass", "xxx"} {
		require.NotContains(t, redacted, value)
	}
	require.Contains(t, redacted, "healthy")
	b := &boundedOutput{}
	n, e := b.Write([]byte(strings.Repeat("a", outputLimit+100)))
	require.NoError(t, e)
	require.Equal(t, outputLimit+100, n)
	require.Len(t, b.b, outputLimit)
	require.True(t, b.truncated)
	m, s := connected(t)
	_, e = m.Propose(s.ID, 1, "chat-a", "repair", "echo fixture-secret", "true")
	require.Error(t, e)
}
func TestSSHBusyCancellationAndExpiry(t *testing.T) {
	m, s := connected(t)
	started := make(chan struct{})
	finished := make(chan struct{})
	m.runner = func(ctx context.Context, _ *ssh.Client, _ string, _ []string) Result {
		close(started)
		<-ctx.Done()
		close(finished)
		return Result{ExitCode: -1, Error: "ssh_ops_interrupted"}
	}
	p, e := m.Propose(s.ID, 1, "chat-a", "repair", "action", "verify")
	require.NoError(t, e)
	_, e = m.Approve(p.ID, 1)
	require.NoError(t, e)
	<-started
	_, e = m.Diagnose(context.Background(), s.ID, 1, "chat-a", "overview", "")
	require.ErrorIs(t, e, ErrBusy)
	require.NoError(t, m.Close(s.ID, 1, "chat-a"))
	<-finished
	require.Eventually(t, func() bool { p, _ = m.Proposal(p.ID, 1, "chat-a"); return p.Phase == "interrupted" }, time.Second, time.Millisecond)
	m.expire(s.ID)
	_, e = m.Get(s.ID, 1, "chat-a")
	require.Error(t, e)
	archived, e := m.Proposal(p.ID, 1, "chat-a")
	require.NoError(t, e, "execution evidence survives grant expiry")
	require.Equal(t, "interrupted", archived.Phase)
}

func TestSSHAutomaticRecoveryChecks(t *testing.T) {
	for _, tc := range []struct {
		name                     string
		action, verify, recovery int
		phase                    string
		calls                    int
	}{
		{"healthy", 0, 0, 0, "succeeded", 3},
		{"false_positive_verifier", 0, 0, 1, "failed", 3},
		{"failed_repair_still_collects_evidence", 1, 0, 0, "failed", 2},
		{"failed_verifier_still_collects_evidence", 0, 1, 0, "failed", 3},
	} {
		t.Run(tc.name, func(t *testing.T) {
			m, s := connected(t)
			var calls atomic.Int32
			m.runner = func(_ context.Context, _ *ssh.Client, cmd string, _ []string) Result {
				calls.Add(1)
				if cmd == "repair" {
					return Result{ExitCode: tc.action}
				}
				if cmd == "verify" {
					return Result{ExitCode: tc.verify}
				}
				require.Contains(t, cmd, "sleep 5")
				require.Contains(t, cmd, "journalctl")
				require.Contains(t, cmd, "fixture.service")
				require.Contains(t, cmd, "recovery_window_start_unix=")
				return Result{ExitCode: tc.recovery, Output: "fresh evidence"}
			}
			p, e := m.ProposeWithService(s.ID, 1, "chat-a", "fixture repair", "repair", "verify", "fixture.service")
			require.NoError(t, e)
			require.EqualValues(t, 0, calls.Load())
			_, e = m.Approve(p.ID, 1)
			require.NoError(t, e)
			require.Eventually(t, func() bool { p, e = m.Proposal(p.ID, 1, "chat-a"); return e == nil && p.Phase == tc.phase }, time.Second, time.Millisecond)
			require.EqualValues(t, tc.calls, calls.Load())
			require.Equal(t, "fresh evidence", p.RecoveryCheck.Output)
			p.RecoveryCheck.Output = "modified"
			p, e = m.Proposal(p.ID, 1, "chat-a")
			require.NoError(t, e)
			require.Equal(t, "fresh evidence", p.RecoveryCheck.Output)
		})
	}
}
func TestSSHRecoveryServiceValidationAndProposalIdentity(t *testing.T) {
	m, s := connected(t)
	_, e := m.ProposeWithService(s.ID, 1, "chat-a", "repair", "true", "true", "x; id")
	require.Error(t, e)
	first, e := m.ProposeWithService(s.ID, 1, "chat-a", "repair", "true", "true", "a.service")
	require.NoError(t, e)
	second, e := m.ProposeWithService(s.ID, 1, "chat-a", "repair", "true", "true", "b.service")
	require.NoError(t, e)
	require.NotEqual(t, first.ID, second.ID)
	for _, action := range []string{"service_details", "logs_recent"} {
		_, e = DiagnosticCommand(action, "--all; id")
		require.Error(t, e)
		cmd, e := DiagnosticCommand(action, "a.service")
		require.NoError(t, e)
		require.Contains(t, cmd, "a.service")
	}
}

func TestSSHConfigDiagnosticsRejectUnsafePaths(t *testing.T) {
	for _, path := range []string{"/etc/shadow", "/root/.ssh/config", "/etc/app/../../shadow.conf", "/opt/app/config/../key.conf", "/etc/app/x';id.conf", "/opt/app/secrets/settings.toml"} {
		_, e := DiagnosticCommand("config_summary", path)
		require.Error(t, e, path)
	}
	for _, tc := range [][2]string{{"config_list", "/opt/app/conf"}, {"config_summary", "/opt/app/conf/input.foo/foo.toml"}, {"config_summary", "/etc/app/service.yaml"}, {"service_config", "app.service"}} {
		cmd, e := DiagnosticCommand(tc[0], tc[1])
		require.NoError(t, e)
		require.NotContains(t, cmd, "Environment=")
		require.NotContains(t, cmd, "ExecStart=")
	}
}

func TestSSHConfigSummaryDoesNotExposeUnselectedFields(t *testing.T) {
	path := filepath.Join(t.TempDir(), "app.toml")
	require.NoError(t, os.WriteFile(path, []byte("[writer]\nurl = \"http://localhost:8080\"\npassword = \"fixture-secret\"\ncommand = \"$(touch /tmp/never-execute-config)\"\n[[instances]]\ninterval = 15\n"), 0600))
	script, e := DiagnosticCommand("config_summary", "/etc/app/settings.toml")
	require.NoError(t, e)
	// Exercise the actual selector against a local fixture; path authorization is
	// tested separately, and no shell ever sources the configuration contents.
	selector := script[strings.Index(script, "echo 'Selected fields"):]
	cmd := exec.Command("bash", "-c", `p="$1"; `+selector, "fixture", path)
	out, e := cmd.CombinedOutput()
	require.NoError(t, e, string(out))
	require.Contains(t, string(out), "http://localhost:8080")
	require.Contains(t, string(out), "interval = 15")
	require.NotContains(t, string(out), "fixture-secret")
	require.NotContains(t, string(out), "never-execute-config")
}

func TestSSHConfigFingerprintAndRestartLogs(t *testing.T) {
	for _, path := range []string{"/etc/shadow", "/etc/a/../b.conf", "/opt/app/secret/x.toml", "/etc/a';id.conf"} {
		_, err := DiagnosticCommand("config_fingerprint", path)
		require.Error(t, err)
	}
	script, err := DiagnosticCommand("config_fingerprint", "/opt/categraf/conf/input.modbus/modbus.toml")
	require.NoError(t, err)
	require.Contains(t, script, "readlink -f")
	require.Contains(t, script, "1048576")
	require.Contains(t, script, "sha256sum")
	require.NotContains(t, script, "cat ")
	require.NotContains(t, script, "sed ")
	// Exercise the actual read-only command tail with portable command fixtures.
	dir := t.TempDir()
	require.NoError(t, os.WriteFile(filepath.Join(dir, "stat"), []byte("#!/bin/sh\nif [ \"$2\" = '%s' ]; then echo \"${FIXTURE_SIZE:-32}\"; else echo metadata-only; fi\n"), 0700))
	require.NoError(t, os.WriteFile(filepath.Join(dir, "sha256sum"), []byte("#!/bin/sh\necho fixture-hash\n"), 0700))
	cfg := filepath.Join(dir, "app.toml")
	require.NoError(t, os.WriteFile(cfg, []byte("password='must-not-appear'"), 0600))
	tail := script[strings.Index(script, `[ -f "$p" ]`):]
	run := func(size string) ([]byte, error) {
		cmd := exec.Command("bash", "-c", `p="$1"; `+tail, "fixture", cfg)
		cmd.Env = append(os.Environ(), "PATH="+dir+":"+os.Getenv("PATH"), "FIXTURE_SIZE="+size)
		return cmd.CombinedOutput()
	}
	out, err := run("32")
	require.NoError(t, err, string(out))
	require.Contains(t, string(out), "fixture-hash")
	require.NotContains(t, string(out), "must-not-appear")
	out, err = run("1048577")
	require.Error(t, err)
	require.NotContains(t, string(out), "fixture-hash")

	script, err = DiagnosticCommand("logs_since_restart", "categraf.service")
	require.NoError(t, err)
	require.Contains(t, script, `--since "$since"`)
	require.NoError(t, os.WriteFile(filepath.Join(dir, "systemctl"), []byte("#!/bin/sh\necho '2026-11-29 01:23:02 UTC'\n"), 0700))
	require.NoError(t, os.WriteFile(filepath.Join(dir, "journalctl"), []byte("#!/bin/sh\nexit 7\n"), 0700))
	cmd := exec.Command("bash", "-c", script)
	cmd.Env = append(os.Environ(), "PATH="+dir+":"+os.Getenv("PATH"))
	_, err = cmd.CombinedOutput()
	require.Error(t, err, "journal failures cannot be treated as absence of errors")
	_, err = DiagnosticCommand("logs_since_restart", "x.service;id")
	require.Error(t, err)
}
