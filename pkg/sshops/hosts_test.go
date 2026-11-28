package sshops

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"errors"
	"github.com/ccfos/nightingale/v6/pkg/sshonboard"
	"github.com/stretchr/testify/require"
	"golang.org/x/crypto/ssh"
	"net"
	"os"
	"path/filepath"
	"strconv"
	"testing"
)

func hostStoreFixture(t *testing.T) (HostInput, *HostStore) {
	t.Helper()
	_, key, e := ed25519.GenerateKey(rand.Reader)
	require.NoError(t, e)
	signer, e := ssh.NewSignerFromKey(key)
	require.NoError(t, e)
	conf := &ssh.ServerConfig{PasswordCallback: func(_ ssh.ConnMetadata, p []byte) (*ssh.Permissions, error) {
		if string(p) != "vault-fixture-password" {
			return nil, errors.New("no")
		}
		return nil, nil
	}}
	conf.AddHostKey(signer)
	listener, e := net.Listen("tcp", "127.0.0.1:0")
	require.NoError(t, e)
	t.Cleanup(func() { listener.Close() })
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
				for ch := range channels {
					ch.Reject(ssh.Prohibited, "no commands in vault fixture")
				}
			}()
		}
	}()
	host, p, _ := net.SplitHostPort(listener.Addr().String())
	port, _ := strconv.Atoi(p)
	dir := filepath.Join(t.TempDir(), "vault")
	store, e := OpenHostStore(dir)
	require.NoError(t, e)
	in := HostInput{Host: Host{Name: "fixture", Host: host, Port: port, Username: "root", Fingerprint: ssh.FingerprintSHA256(signer.PublicKey()), Enabled: true}, Password: "vault-fixture-password"}
	return in, store
}
func TestSSHHostEncryptionPersistenceAndRevocation(t *testing.T) {
	in, store := hostStoreFixture(t)
	h, e := store.Save(context.Background(), 1, in)
	require.NoError(t, e)
	encrypted, e := os.ReadFile(filepath.Join(store.dir, "hosts.enc"))
	require.NoError(t, e)
	require.NotContains(t, string(encrypted), in.Password)
	require.NotContains(t, string(encrypted), in.Name)
	reloaded, e := OpenHostStore(store.dir)
	require.NoError(t, e)
	require.Equal(t, []Host{h}, reloaded.List(1))
	require.Empty(t, reloaded.List(2))
	_, e = reloaded.Open(context.Background(), h.ID, 2, "other")
	require.Error(t, e)
	session, e := reloaded.Open(context.Background(), h.ID, 1, "chat-vault")
	require.NoError(t, e)
	require.Equal(t, "connected", session.Phase)
	t.Cleanup(func() { Default.expire(session.ID) })
	repeated, e := reloaded.Open(context.Background(), h.ID, 1, "chat-vault")
	require.NoError(t, e)
	require.Equal(t, session.ID, repeated.ID)
	require.NoError(t, reloaded.SetEnabled(h.ID, 1, false))
	closed, e := Default.Get(session.ID, 1, "chat-vault")
	require.NoError(t, e)
	require.Equal(t, "closed", closed.Phase)
	_, e = reloaded.Open(context.Background(), h.ID, 1, "chat-vault")
	require.ErrorContains(t, e, "disabled")
	require.Error(t, reloaded.Delete(h.ID, 2))
	require.NoError(t, reloaded.Delete(h.ID, 1))
	again, e := OpenHostStore(store.dir)
	require.NoError(t, e)
	require.Empty(t, again.List(1))
}
func TestSSHHostCannotRetargetStoredCredentialsAndFailsClosed(t *testing.T) {
	in, store := hostStoreFixture(t)
	h, e := store.Save(context.Background(), 1, in)
	require.NoError(t, e)
	edit := HostInput{Host: h}
	edit.Name = "renamed"
	_, e = store.Save(context.Background(), 1, edit)
	require.NoError(t, e)
	edit.Host.Host = "localhost"
	_, e = store.Save(context.Background(), 1, edit)
	require.ErrorContains(t, e, "credentials_required")
	edit.Host = h
	edit.Fingerprint = "SHA256:changed"
	_, e = store.Save(context.Background(), 1, edit)
	require.ErrorContains(t, e, "host_key_changed")
	require.Equal(t, "renamed", store.List(1)[0].Name)
	require.NoError(t, os.Remove(filepath.Join(store.dir, "key")))
	_, e = OpenHostStore(store.dir)
	require.ErrorIs(t, e, ErrHostStore)
	_, e = os.Stat(filepath.Join(store.dir, "key"))
	require.True(t, os.IsNotExist(e), "never replace the key for an existing ciphertext")
}
func TestSSHHostRejectsTamperedCiphertext(t *testing.T) {
	in, store := hostStoreFixture(t)
	_, e := store.Save(context.Background(), 1, in)
	require.NoError(t, e)
	path := filepath.Join(store.dir, "hosts.enc")
	b, e := os.ReadFile(path)
	require.NoError(t, e)
	b[len(b)-1] ^= 1
	require.NoError(t, os.WriteFile(path, b, 0600))
	_, e = OpenHostStore(store.dir)
	require.ErrorIs(t, e, ErrHostStore)
	require.Error(t, sshonboard.ValidateCredentials(sshonboard.Credentials{}))
}

func TestSSHDeviceBindingOwnershipPersistenceAndRevocation(t *testing.T) {
	in, store := hostStoreFixture(t)
	ctx := context.Background()
	// Forged binding fields in a normal profile save are ignored.
	in.TargetIdent, in.TargetID = "forged", 999
	first, err := store.Save(ctx, 1, in)
	require.NoError(t, err)
	require.Empty(t, first.TargetIdent)
	second, err := store.Save(ctx, 1, in)
	require.NoError(t, err)
	_, err = store.SetTarget(first.ID, 2, "device", 7)
	require.Error(t, err)
	_, err = store.SetTarget(first.ID, 1, "device", 7)
	require.NoError(t, err)
	require.Nil(t, store.ForTarget(2, "device", 7))
	require.Nil(t, store.ForTarget(1, "device", 8)) // deleted/recreated ident
	_, err = store.OpenTarget(ctx, first.ID, 1, "binding-chat", "device", 8)
	require.ErrorContains(t, err, "ssh_target_binding_changed")
	grant, err := store.OpenTarget(ctx, first.ID, 1, "binding-chat", "device", 7)
	require.NoError(t, err)
	t.Cleanup(func() { Default.expire(grant.ID) })
	// Replacing a connection is atomic and revokes the former connection's grant.
	_, err = store.SetTarget(second.ID, 1, "device", 7)
	require.NoError(t, err)
	require.Equal(t, second.ID, store.ForTarget(1, "device", 7).ID)
	_, err = store.OpenTarget(ctx, first.ID, 1, "binding-chat", "device", 7)
	require.ErrorContains(t, err, "ssh_target_binding_changed")
	closed, err := Default.Get(grant.ID, 1, "binding-chat")
	require.True(t, err != nil || closed.Phase != "connected")
	// Editing an unchanged SSH endpoint retains its server-managed binding.
	in.Host = second
	in.Password = ""
	saved, err := store.Save(ctx, 1, in)
	require.NoError(t, err)
	require.Equal(t, "device", saved.TargetIdent)
	reloaded, err := OpenHostStore(store.dir)
	require.NoError(t, err)
	require.Equal(t, second.ID, reloaded.ForTarget(1, "device", 7).ID)
	require.NoError(t, reloaded.SetEnabled(second.ID, 1, false))
	_, err = reloaded.OpenTarget(ctx, second.ID, 1, "binding-chat", "device", 7)
	require.ErrorContains(t, err, "ssh_hosts_disabled")
	_, err = reloaded.SetTarget(second.ID, 1, "", 0)
	require.NoError(t, err)
	require.Nil(t, reloaded.ForTarget(1, "device", 7))
}
