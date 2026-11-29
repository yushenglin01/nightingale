package sshops

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"golang.org/x/crypto/ssh"
)

func TestTaskHistoryOwnershipEncryptionAndRestart(t *testing.T) {
	m, s := connected(t)
	dir := t.TempDir()
	require.NoError(t, os.Chmod(dir, 0700))
	require.NoError(t, m.ConfigureHistory(dir))
	m.runner = func(ctx context.Context, _ *ssh.Client, cmd string, _ []string) Result {
		if h := hooksFrom(ctx); h != nil {
			h.output(Result{ExitCode: -1, Output: "live redacted output\n"})
		}
		return Result{ExitCode: 0, Output: cmd}
	}
	p, e := m.Propose(s.ID, 1, "chat-a", "check disk", "df -h", "true")
	require.NoError(t, e)
	_, e = m.Approve(p.ID, 1)
	require.NoError(t, e)
	require.Eventually(t, func() bool { p, e = m.Proposal(p.ID, 1, "chat-a"); return e == nil && p.Phase == "succeeded" }, time.Second, time.Millisecond)
	pending, e := m.Propose(s.ID, 1, "chat-a", "pending", "date", "true")
	require.NoError(t, e)
	data, e := os.ReadFile(filepath.Join(dir, p.ID+".enc"))
	require.NoError(t, e)
	require.NotContains(t, string(data), "df -h")
	m.expire(s.ID)
	restored := NewManager()
	require.NoError(t, restored.ConfigureHistory(dir))
	task, e := restored.Proposal(p.ID, 1, "chat-a")
	require.NoError(t, e)
	require.Equal(t, "succeeded", task.Phase)
	require.Equal(t, "df -h", task.Result.Output)
	task, e = restored.Proposal(pending.ID, 1, "chat-a")
	require.NoError(t, e)
	require.Equal(t, "cancelled", task.Phase)
	_, e = restored.Proposal(p.ID, 2, "")
	require.ErrorIs(t, e, ErrUnavailable)
	_, e = restored.Proposal(p.ID, 1, "another-chat")
	require.ErrorIs(t, e, ErrUnavailable)
	require.Zero(t, restored.Tasks(2, 0, 30).Total)
	page := restored.Tasks(1, 0, 1)
	require.Equal(t, 2, page.Total)
	require.Len(t, page.Items, 1)
	require.Empty(t, page.Items[0].Command)
	require.Nil(t, page.Items[0].Result)
	_, e = restored.Approve(p.ID, 1)
	require.Error(t, e, "restart must never replay completed commands")
}
func TestRestartMarksUnfinishedTaskUnknown(t *testing.T) {
	m, s := connected(t)
	dir := t.TempDir()
	require.NoError(t, os.Chmod(dir, 0700))
	require.NoError(t, m.ConfigureHistory(dir))
	p, e := m.Propose(s.ID, 1, "chat-a", "check", "echo safe", "true")
	require.NoError(t, e)
	m.mu.Lock()
	task := m.proposals[p.ID]
	task.Phase = "running"
	task.Stage = "verifying"
	task.Result = &Result{ExitCode: 0, Output: "action finished"}
	require.NoError(t, m.saveLocked(task))
	m.mu.Unlock()
	restored := NewManager()
	require.NoError(t, restored.ConfigureHistory(dir))
	taskCopy, e := restored.Proposal(p.ID, 1, "")
	require.NoError(t, e)
	require.Equal(t, "interrupted", taskCopy.Phase)
	require.Equal(t, "unknown", taskCopy.StopStatus)
	require.Equal(t, "server_restarted", taskCopy.StopReason)
	require.Equal(t, "action finished", taskCopy.Result.Output)
	_, e = restored.Approve(p.ID, 1)
	require.Error(t, e)
}
func TestStopTaskDuringVerificationAndLiveOutput(t *testing.T) {
	m, s := connected(t)
	started := make(chan struct{})
	done := make(chan struct{})
	m.runner = func(ctx context.Context, _ *ssh.Client, cmd string, _ []string) Result {
		if cmd == "action" {
			return Result{ExitCode: 0, Output: "action done"}
		}
		hooksFrom(ctx).output(Result{Output: "checking service\n", ExitCode: -1, StartedAt: time.Now().Unix()})
		close(started)
		<-ctx.Done()
		close(done)
		return Result{ExitCode: -1, Error: "ssh_ops_interrupted", StopStatus: "confirmed"}
	}
	p, e := m.Propose(s.ID, 1, "chat-a", "test", "action", "verify")
	require.NoError(t, e)
	_, e = m.Approve(p.ID, 1)
	require.NoError(t, e)
	<-started
	current, e := m.Proposal(p.ID, 1, "")
	require.NoError(t, e)
	require.Equal(t, "verifying", current.Stage)
	require.Equal(t, "action done", current.Result.Output)
	require.Equal(t, "checking service\n", current.Verification.Output)
	_, e = m.StopProposal(p.ID, 2)
	require.ErrorIs(t, e, ErrUnavailable)
	current, e = m.StopProposal(p.ID, 1)
	require.NoError(t, e)
	require.Equal(t, "stopping", current.Phase)
	<-done
	require.Eventually(t, func() bool { current, e = m.Proposal(p.ID, 1, ""); return e == nil && current.Phase == "interrupted" }, time.Second, time.Millisecond)
	require.Equal(t, "confirmed", current.StopStatus)
	require.Equal(t, "user_requested", current.StopReason)
	_, e = m.StopProposal(p.ID, 1)
	require.NoError(t, e, "stop is idempotent")
}
func TestLiveOutputRedactsAcrossChunksAndKeepsTail(t *testing.T) {
	snapshots := []Result{}
	out := newLiveOutput([]string{"fixture-password"}, 1, func(r Result) { snapshots = append(snapshots, r) })
	stream := out.stream(nil)
	stream.Write([]byte("fixture-pass"))
	require.Empty(t, snapshots)
	stream.Write([]byte("word\nAuthorization: Bea"))
	stream.Write([]byte("rer private-token\n-----BEGIN OPENSSH PRIVATE KEY-----\nkey-body\n"))
	stream.Write([]byte("-----END OPENSSH PRIVATE KEY-----\ncompleted\n"))
	stream.finish()
	for _, r := range snapshots {
		require.NotContains(t, r.Output, "fixture-pass")
		require.NotContains(t, r.Output, "private-token")
		require.NotContains(t, r.Output, "key-body")
	}
	require.Contains(t, out.result().Output, "completed")
	out.emit = nil
	stream.Write([]byte(strings.Repeat("line\n", 20000) + "last evidence\n"))
	require.True(t, out.result().Truncated)
	require.LessOrEqual(t, len(out.result().Output), taskLogLimit)
	require.Contains(t, out.result().Output, "last evidence")
	stream.Write([]byte(strings.Repeat("x", maxOutputLine+1) + "\nnext\n"))
	require.Contains(t, out.result().Output, "next\n")
}
func TestTaskArchiveFailurePreventsExecution(t *testing.T) {
	m, s := connected(t)
	dir := t.TempDir()
	require.NoError(t, os.Chmod(dir, 0700))
	require.NoError(t, m.ConfigureHistory(dir))
	p, e := m.Propose(s.ID, 1, "chat-a", "test", "true", "true")
	require.NoError(t, e)
	require.NoError(t, os.RemoveAll(dir))
	_, e = m.Approve(p.ID, 1)
	require.ErrorIs(t, e, ErrTaskStore)
	m.mu.Lock()
	require.False(t, m.sessions[s.ID].busy)
	m.mu.Unlock()
}
