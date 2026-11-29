package sshops

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"errors"
	"fmt"
	"github.com/ccfos/nightingale/v6/pkg/sshonboard"
	"github.com/stretchr/testify/require"
	"golang.org/x/crypto/ssh"
	"io"
	"net"
	"strconv"
	"strings"
	"testing"
	"time"
)

func TestSSHTransportAuthenticationExecutionAndCancellation(t *testing.T) {
	_, key, e := ed25519.GenerateKey(rand.Reader)
	require.NoError(t, e)
	signer, e := ssh.NewSignerFromKey(key)
	require.NoError(t, e)
	config := &ssh.ServerConfig{PasswordCallback: func(_ ssh.ConnMetadata, p []byte) (*ssh.Permissions, error) {
		if string(p) != "fixture-password" {
			return nil, errors.New("no")
		}
		return nil, nil
	}}
	config.AddHostKey(signer)
	listener, e := net.Listen("tcp", "127.0.0.1:0")
	require.NoError(t, e)
	defer listener.Close()
	received := make(chan [2]string, 10)
	waitingForCancellation := make(chan struct{})
	transportClosed := make(chan struct{})
	go func() {
		for {
			conn, e := listener.Accept()
			if e != nil {
				return
			}
			go func() {
				defer conn.Close()
				server, channels, requests, e := ssh.NewServerConn(conn, config)
				if e != nil {
					return
				}
				defer server.Close()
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
							_ = ssh.Unmarshal(req.Payload, &cmd)
							req.Reply(true, nil)
							body, _ := io.ReadAll(channel)
							received <- [2]string{cmd.Command, string(body)}
							if strings.Contains(string(body), "fixture-wait-for-cancel") {
								close(waitingForCancellation)
								for range reqs {
								}
								close(transportClosed)
								return
							}
							var status uint32
							for _, code := range []uint32{124, 137} {
								if strings.Contains(string(body), fmt.Sprintf("\nexit %d\n", code)) {
									status = code
								}
							}
							io.WriteString(channel, "healthy\npassword=remote-secret\nfixture-password")
							channel.SendRequest("exit-status", false, ssh.Marshal(struct{ Status uint32 }{status}))
							return
						}
					}()
				}
			}()
		}
	}()
	host, portText, _ := net.SplitHostPort(listener.Addr().String())
	port, _ := strconv.Atoi(portText)
	m := NewManager()
	s, e := m.Create(1, "transport-chat")
	require.NoError(t, e)
	defer m.expire(s.ID)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	s, e = m.Probe(ctx, s.ID, 1, host, port)
	require.NoError(t, e)
	require.Equal(t, ssh.FingerprintSHA256(signer.PublicKey()), s.Fingerprint)
	_, e = m.Connect(ctx, s.ID, 2, s.Fingerprint, sshonboard.Credentials{Username: "root", Password: "fixture-password"})
	require.Error(t, e)
	_, e = m.Connect(ctx, s.ID, 1, "wrong-pin", sshonboard.Credentials{Username: "root", Password: "fixture-password"})
	require.Error(t, e)
	s, e = m.Connect(ctx, s.ID, 1, s.Fingerprint, sshonboard.Credentials{Username: "root", Password: "fixture-password"})
	require.NoError(t, e)
	result, e := m.Diagnose(ctx, s.ID, 1, "transport-chat", "service", "categraf.service")
	require.NoError(t, e)
	require.Equal(t, 0, result.ExitCode)
	require.Contains(t, result.Output, "healthy")
	require.NotContains(t, result.Output, "remote-secret")
	require.NotContains(t, result.Output, "fixture-password")
	command := <-received
	require.Equal(t, "bash -s", command[0])
	require.Contains(t, command[1], "set -euo pipefail")
	require.Contains(t, command[1], "'categraf.service'")
	require.NotContains(t, command[1], "fixture-password")

	m.mu.Lock()
	client := m.sessions[s.ID].client
	m.mu.Unlock()
	for _, code := range []int{124, 137} {
		t.Run(fmt.Sprintf("exit_%d_is_not_an_imposed_timeout", code), func(t *testing.T) {
			result := runSSH(ctx, client, fmt.Sprintf("exit %d", code), nil)
			require.Equal(t, code, result.ExitCode)
			require.Empty(t, result.Error)
		})
	}

	commandContext, stopCommand := context.WithCancel(context.Background())
	defer stopCommand()
	finished := make(chan Result, 1)
	go func() { finished <- runSSH(commandContext, client, "fixture-wait-for-cancel", nil) }()
	select {
	case <-waitingForCancellation:
	case <-time.After(5 * time.Second):
		t.Fatal("SSH command did not start")
	}
	stopCommand()
	select {
	case result := <-finished:
		require.Equal(t, "ssh_ops_interrupted", result.Error)
		require.Equal(t, -1, result.ExitCode)
	case <-time.After(5 * time.Second):
		t.Fatal("SSH cancellation did not interrupt execution")
	}
	select {
	case <-transportClosed:
	case <-time.After(5 * time.Second):
		t.Fatal("SSH cancellation did not close the transport")
	}
}
