package sshops

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"io"
	"net"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"golang.org/x/crypto/ssh"
)

func TestManagedSSHStreamsAndStopsOnlyItsProcessGroup(t *testing.T) {
	for _, name := range []string{"confirmed", "unknown", "completed"} {
		confirmed := name == "confirmed"
		t.Run(name, func(t *testing.T) {
			_, key, err := ed25519.GenerateKey(rand.Reader)
			require.NoError(t, err)
			signer, err := ssh.NewSignerFromKey(key)
			require.NoError(t, err)
			config := &ssh.ServerConfig{NoClientAuth: true}
			config.AddHostKey(signer)
			listener, err := net.Listen("tcp", "127.0.0.1:0")
			require.NoError(t, err)
			defer listener.Close()
			stopScript := make(chan string, 1)
			go func() {
				conn, e := listener.Accept()
				if e != nil {
					return
				}
				defer conn.Close()
				server, channels, requests, e := ssh.NewServerConn(conn, config)
				if e != nil {
					return
				}
				defer server.Close()
				go ssh.DiscardRequests(requests)
				for incoming := range channels {
					ch, reqs, e := incoming.Accept()
					if e != nil {
						return
					}
					go func() {
						defer ch.Close()
						for req := range reqs {
							if req.Type != "exec" {
								req.Reply(false, nil)
								continue
							}
							var cmd struct{ Command string }
							_ = ssh.Unmarshal(req.Payload, &cmd)
							req.Reply(true, nil)
							body, _ := io.ReadAll(ch)
							if strings.HasPrefix(cmd.Command, "setsid --wait bash") {
								marker := regexp.MustCompile(`__N9E_TASK_[a-f0-9-]+__`).FindString(cmd.Command)
								io.WriteString(ch, marker+"4321:98765\nfirst line\npassword=fixture-secret\n")
								if name == "completed" {
									ch.SendRequest("exit-status", false, ssh.Marshal(struct{ Status uint32 }{23}))
									return
								}
								for range reqs {
								} // no exit until the cancellation channel closes us
							} else {
								stopScript <- string(body)
								code := uint32(0)
								if !confirmed {
									code = 3
								}
								ch.SendRequest("exit-status", false, ssh.Marshal(struct{ Status uint32 }{code}))
							}
							return
						}
					}()
				}
			}()
			client, err := ssh.Dial("tcp", listener.Addr().String(), &ssh.ClientConfig{User: "fixture", HostKeyCallback: ssh.FixedHostKey(signer.PublicKey()), Timeout: time.Second})
			require.NoError(t, err)
			defer client.Close()
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			live := make(chan Result, 8)
			ctx = context.WithValue(ctx, executionHooksKey{}, &executionHooks{output: func(r Result) { live <- r }})
			finished := make(chan Result, 1)
			go func() { finished <- runSSH(ctx, client, "fixture-command", nil) }()
			select {
			case r := <-live:
				require.Contains(t, r.Output, "first line")
				require.Zero(t, r.FinishedAt)
				require.NotContains(t, r.Output, "__N9E_TASK_")
			case <-time.After(5 * time.Second):
				t.Fatal("no live output before command exit")
			}
			if name == "completed" {
				select {
				case r := <-finished:
					require.Equal(t, 23, r.ExitCode)
					require.Empty(t, r.Error)
					require.Empty(t, r.StopStatus)
				case <-time.After(5 * time.Second):
					t.Fatal("command did not finish")
				}
				return
			}
			cancel()
			select {
			case r := <-finished:
				require.Equal(t, "ssh_ops_interrupted", r.Error)
				require.Equal(t, name, r.StopStatus)
				require.NotContains(t, r.Output, "fixture-secret")
				require.NotContains(t, r.Output, "__N9E_TASK_")
				require.NotZero(t, r.FinishedAt)
			case <-time.After(5 * time.Second):
				t.Fatal("cancellation did not finish")
			}
			script := <-stopScript
			require.Contains(t, script, "pid=4321\nexpected=98765")
			require.Contains(t, script, `[ "${20}" = "$expected" ]`)
			require.Contains(t, script, `kill -TERM -- "-$pid"`)
			require.Contains(t, script, `kill -KILL -- "-$pid"`)
			require.NotContains(t, script, "fixture-command")
		})
	}
}
