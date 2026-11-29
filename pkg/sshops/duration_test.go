package sshops

import (
	"context"
	"testing"
	"testing/synctest"
	"time"

	"github.com/stretchr/testify/require"
	"golang.org/x/crypto/ssh"
)

// Virtual time exercises work past the former execution limits without adding
// several minutes to every test run.
func TestSSHLongCommandVerificationAndRecovery(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		m, s := connected(t)
		var commands []string
		m.runner = func(ctx context.Context, _ *ssh.Client, cmd string, _ []string) Result {
			commands = append(commands, cmd)
			select {
			case <-ctx.Done():
				return Result{ExitCode: -1, Error: "ssh_ops_interrupted"}
			case <-time.After(2 * time.Minute):
				return Result{ExitCode: 0, Output: cmd}
			}
		}
		p, err := m.ProposeWithService(s.ID, 1, "chat-a", "long repair", "repair", "verify", "app.service")
		require.NoError(t, err)
		_, err = m.Approve(p.ID, 1)
		require.NoError(t, err)

		time.Sleep(101 * time.Second)
		synctest.Wait()
		current, err := m.Proposal(p.ID, 1, "chat-a")
		require.NoError(t, err)
		require.Equal(t, "running", current.Phase)

		time.Sleep(5 * time.Minute)
		synctest.Wait()
		current, err = m.Proposal(p.ID, 1, "chat-a")
		require.NoError(t, err)
		require.Equal(t, "succeeded", current.Phase)
		require.Equal(t, "repair", current.Result.Output)
		require.Equal(t, "verify", current.Verification.Output)
		require.NotNil(t, current.RecoveryCheck)
		require.Len(t, commands, 3)
		require.Contains(t, commands[2], "app.service")
	})
}

func TestSSHLongCommandStillStopsOnGrantRevocation(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		m, s := connected(t)
		calls := 0
		m.runner = func(ctx context.Context, _ *ssh.Client, _ string, _ []string) Result {
			calls++
			<-ctx.Done()
			return Result{ExitCode: -1, Error: "ssh_ops_interrupted"}
		}
		p, err := m.Propose(s.ID, 1, "chat-a", "long task", "action", "verify")
		require.NoError(t, err)
		_, err = m.Approve(p.ID, 1)
		require.NoError(t, err)
		time.Sleep(2 * time.Minute)
		synctest.Wait()
		current, err := m.Proposal(p.ID, 1, "chat-a")
		require.NoError(t, err)
		require.Equal(t, "running", current.Phase)

		require.NoError(t, m.Close(s.ID, 1, "chat-a"))
		synctest.Wait()
		current, err = m.Proposal(p.ID, 1, "chat-a")
		require.NoError(t, err)
		require.Equal(t, "interrupted", current.Phase)
		require.Nil(t, current.Verification)
		require.Equal(t, 1, calls)
	})
}

func TestSSHDiagnosticDurationFollowsCaller(t *testing.T) {
	for _, callerTimeout := range []time.Duration{0, time.Minute} {
		t.Run(callerTimeout.String(), func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				m, s := connected(t)
				m.runner = func(ctx context.Context, _ *ssh.Client, _ string, _ []string) Result {
					select {
					case <-ctx.Done():
						return Result{ExitCode: -1, Error: "ssh_ops_interrupted"}
					case <-time.After(2 * time.Minute):
						return Result{ExitCode: 0}
					}
				}
				ctx := context.Background()
				if callerTimeout != 0 {
					var cancel context.CancelFunc
					ctx, cancel = context.WithTimeout(ctx, callerTimeout)
					defer cancel()
				}
				start := time.Now()
				result, err := m.Diagnose(ctx, s.ID, 1, "chat-a", "overview", "")
				require.NoError(t, err)
				if callerTimeout == 0 {
					require.Empty(t, result.Error)
					require.Zero(t, result.ExitCode)
					require.Equal(t, 2*time.Minute, time.Since(start))
				} else {
					require.Equal(t, "ssh_ops_interrupted", result.Error)
					require.Equal(t, callerTimeout, time.Since(start))
				}
			})
		})
	}
}
