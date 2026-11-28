package sshonboard

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"golang.org/x/crypto/ssh"
)

// This fixture speaks the real SSH protocol but never runs a shell.
func testSSH(t *testing.T, password string, exit uint32) (string, int, string, *atomic.Int32, <-chan string) {
	t.Helper()
	_, key, e := ed25519.GenerateKey(rand.Reader)
	require.NoError(t, e)
	signer, e := ssh.NewSignerFromKey(key)
	require.NoError(t, e)
	auths := &atomic.Int32{}
	conf := &ssh.ServerConfig{PasswordCallback: func(_ ssh.ConnMetadata, p []byte) (*ssh.Permissions, error) {
		auths.Add(1)
		if string(p) != password {
			return nil, errors.New("bad password")
		}
		return nil, nil
	}}
	conf.AddHostKey(signer)
	listener, e := net.Listen("tcp", "127.0.0.1:0")
	require.NoError(t, e)
	t.Cleanup(func() { listener.Close() })
	scripts := make(chan string, 10)
	go func() {
		for {
			conn, e := listener.Accept()
			if e != nil {
				return
			}
			go func() {
				defer conn.Close()
				c, channels, requests, e := ssh.NewServerConn(conn, conf)
				if e != nil {
					return
				}
				defer c.Close()
				go ssh.DiscardRequests(requests)
				for incoming := range channels {
					channel, reqs, e := incoming.Accept()
					if e != nil {
						return
					}
					go func() {
						defer channel.Close()
						for req := range reqs {
							if req.Type != "exec" {
								req.Reply(false, nil)
								continue
							}
							var cmd struct{ Command string }
							ssh.Unmarshal(req.Payload, &cmd)
							if cmd.Command != "bash -s" && cmd.Command != "sudo -n bash -s" {
								req.Reply(false, nil)
								return
							}
							req.Reply(true, nil)
							body, _ := io.ReadAll(channel)
							scripts <- string(body)
							io.WriteString(channel, "remote secret: "+password)
							channel.SendRequest("exit-status", false, ssh.Marshal(struct{ Status uint32 }{exit}))
							return
						}
					}()
				}
			}()
		}
	}()
	host, p, _ := net.SplitHostPort(listener.Addr().String())
	port, _ := strconv.Atoi(p)
	return host, port, ssh.FingerprintSHA256(signer.PublicKey()), auths, scripts
}
func TestSSHHandshakePinningAndSecretIsolation(t *testing.T) {
	host, port, fp, auths, scripts := testSSH(t, "test-private-password", 0)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	observed, e := Fingerprint(ctx, host, port)
	require.NoError(t, e)
	require.Equal(t, fp, observed)
	require.Zero(t, auths.Load())
	snap := Snapshot{Host: host, Port: port, Fingerprint: "SHA256:wrong"}
	e = Install(ctx, snap, Credentials{Username: "root", Password: "test-private-password"}, "fixed script", func(string, bool, bool) {})
	require.EqualError(t, e, "ssh_host_key_changed")
	require.Zero(t, auths.Load())
	snap.Fingerprint = fp
	require.NoError(t, Install(ctx, snap, Credentials{Username: "root", Password: "test-private-password"}, "fixed script", func(string, bool, bool) {}))
	require.Equal(t, "fixed script", <-scripts)
	b, _ := json.Marshal(snap)
	require.NotContains(t, string(b), "test-private-password")
}
func TestSSHInstallFailsClosed(t *testing.T) {
	host, port, fp, _, _ := testSSH(t, "pw", 40)
	e := Install(context.Background(), Snapshot{Host: host, Port: port, Fingerprint: fp}, Credentials{Username: "root", Password: "pw"}, "fixture", func(string, bool, bool) {})
	require.EqualError(t, e, "ssh_existing_install")
	for _, h := range []string{"host;id", "user@host", "-oProxyCommand=id", "localhost\n"} {
		require.Error(t, ValidateAddress(h, 22))
	}
	require.Error(t, ValidateCredentials(Credentials{Username: "root", Password: "pw", PrivateKey: "key"}))
	require.Error(t, ValidateCredentials(Credentials{Username: "root", PrivateKey: "not a key"}))
}
func TestSSHManagerOwnershipIdempotenceAndCancellation(t *testing.T) {
	m := NewManager()
	s, e := m.Create(1, "chat")
	require.NoError(t, e)
	same, _ := m.Create(1, "chat")
	require.Equal(t, s.ID, same.ID)
	_, e = m.Get(s.ID, 2)
	require.Error(t, e)
	require.Error(t, m.Cancel(s.ID, 2))
	_, e = m.Start(s.ID, 1, "unverified", nil)
	require.Error(t, e)
	m.jobs[s.ID].Phase = "ready"
	m.jobs[s.ID].Fingerprint = "fp"
	started := make(chan struct{})
	ended := make(chan struct{})
	_, e = m.Start(s.ID, 1, "fp", func(ctx context.Context, s Snapshot, p func(string, bool, bool)) error {
		close(started)
		<-ctx.Done()
		p("verifying", true, true)
		close(ended)
		return nil
	})
	require.NoError(t, e)
	<-started
	_, e = m.Start(s.ID, 1, "fp", nil)
	require.Error(t, e)
	require.NoError(t, m.Cancel(s.ID, 1))
	<-ended
	got, _ := m.Get(s.ID, 1)
	require.Equal(t, "cancelled", got.Phase)
	require.False(t, got.Heartbeat)
}
func TestSSHManagerRequiresBothSignalsAndRedactsErrors(t *testing.T) {
	for _, tc := range []struct {
		beat, metrics bool
		err           error
		want          string
	}{{true, false, nil, "failed"}, {false, true, nil, "failed"}, {true, true, nil, "succeeded"}, {false, false, errors.New("password=secret"), "failed"}} {
		m := NewManager()
		s, _ := m.Create(1, "chat")
		m.jobs[s.ID].Phase = "ready"
		m.jobs[s.ID].Fingerprint = "fp"
		_, e := m.Start(s.ID, 1, "fp", func(ctx context.Context, s Snapshot, p func(string, bool, bool)) error {
			p("verifying", tc.beat, tc.metrics)
			return tc.err
		})
		require.NoError(t, e)
		require.Eventually(t, func() bool { j, _ := m.Get(s.ID, 1); return terminal(j.Phase) }, time.Second, time.Millisecond)
		j, _ := m.Get(s.ID, 1)
		require.Equal(t, tc.want, j.Phase)
		b, _ := json.Marshal(j)
		require.False(t, strings.Contains(string(b), "secret"))
	}
}

func TestSSHStagedPackageRequiresChecksumBeforeUse(t *testing.T) {
	dir, e := os.MkdirTemp("/tmp", "n9e-categraf-upload.")
	require.NoError(t, e)
	defer os.RemoveAll(dir)
	path := filepath.Join(dir, "package.tar.gz")
	content := []byte("package fixture")
	require.NoError(t, os.WriteFile(path, content, 0600))
	sum := fmt.Sprintf("%x", sha256.Sum256(content))
	template := "set -e\nTARBALL=" + filepath.Join(t.TempDir(), "copied") + "\nGOT=0\nprintf done\n"
	script, e := useStagedPackage(template, path, sum)
	require.NoError(t, e)
	c := exec.Command("bash", "-s")
	c.Stdin = strings.NewReader(script)
	out, e := c.CombinedOutput()
	require.NoError(t, e, string(out))
	require.Equal(t, "done", string(out))
	require.NoError(t, os.WriteFile(path, []byte("tampered"), 0600))
	c = exec.Command("bash", "-s")
	c.Stdin = strings.NewReader(script)
	out, e = c.CombinedOutput()
	require.Error(t, e)
	var exit *exec.ExitError
	require.ErrorAs(t, e, &exit)
	require.Equal(t, 43, exit.ExitCode())
	require.NotContains(t, string(out), "done")
	_, e = useStagedPackage(template, "/tmp/evil';id", sum)
	require.Error(t, e)
	_, e = useStagedPackage(template, path, "invalid")
	require.Error(t, e)
}
