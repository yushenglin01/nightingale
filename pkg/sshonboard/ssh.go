package sshonboard

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"regexp"
	"strconv"
	"strings"
	"time"

	"golang.org/x/crypto/ssh"
)

type Credentials struct {
	Username   string `json:"username"`
	Password   string `json:"password"`
	PrivateKey string `json:"private_key"`
	Passphrase string `json:"passphrase"`
}

var hostname = regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9._-]{0,252}$`)

func ValidateAddress(host string, port int) error {
	if port < 1 || port > 65535 || (net.ParseIP(host) == nil && !hostname.MatchString(host)) {
		return fail("ssh_invalid_address")
	}
	return nil
}
func connection(ctx context.Context, host string, port int, conf *ssh.ClientConfig) (*ssh.Client, error) {
	ctx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	conn, err := (&net.Dialer{}).DialContext(ctx, "tcp", net.JoinHostPort(host, strconv.Itoa(port)))
	if err != nil {
		return nil, err
	}
	stop := context.AfterFunc(ctx, func() { conn.Close() })
	defer stop()
	deadline, _ := ctx.Deadline()
	conn.SetDeadline(deadline)
	c, ch, r, err := ssh.NewClientConn(conn, net.JoinHostPort(host, strconv.Itoa(port)), conf)
	if err != nil {
		conn.Close()
		return nil, err
	}
	conn.SetDeadline(time.Time{})
	return ssh.NewClient(c, ch, r), nil
}

// Fingerprint stops the handshake before authentication; no credential is sent.
func Fingerprint(ctx context.Context, host string, port int) (string, error) {
	if err := ValidateAddress(host, port); err != nil {
		return "", err
	}
	var fp string
	sentinel := errors.New("key captured")
	_, _ = connection(ctx, host, port, &ssh.ClientConfig{User: "n9e-key-probe", HostKeyCallback: func(_ string, _ net.Addr, k ssh.PublicKey) error { fp = ssh.FingerprintSHA256(k); return sentinel }})
	if fp == "" {
		return "", fail("ssh_connect_failed")
	}
	return fp, nil
}
func (c Credentials) auth() (ssh.AuthMethod, error) {
	if !hostname.MatchString(c.Username) || len(c.Password) > 8192 || len(c.PrivateKey) > 65536 || len(c.Passphrase) > 8192 {
		return nil, fail("ssh_invalid_credentials")
	}
	if c.PrivateKey != "" && c.Password == "" {
		var signer ssh.Signer
		var err error
		if c.Passphrase != "" {
			signer, err = ssh.ParsePrivateKeyWithPassphrase([]byte(c.PrivateKey), []byte(c.Passphrase))
		} else {
			signer, err = ssh.ParsePrivateKey([]byte(c.PrivateKey))
		}
		if err != nil {
			return nil, fail("ssh_invalid_key")
		}
		return ssh.PublicKeys(signer), nil
	}
	if c.Password != "" && c.PrivateKey == "" {
		return ssh.Password(c.Password), nil
	}
	return nil, fail("ssh_invalid_credentials")
}
func ValidateCredentials(c Credentials) error { _, e := c.auth(); return e }

// DialPinned is shared by onboarding and operator-authorized diagnostic sessions.
func DialPinned(ctx context.Context, host string, port int, fingerprint string, cred Credentials) (*ssh.Client, error) {
	if e := ValidateAddress(host, port); e != nil {
		return nil, e
	}
	auth, e := cred.auth()
	if e != nil {
		return nil, e
	}
	if fingerprint == "" {
		return nil, fail("ssh_host_key_changed")
	}
	changed := false
	client, e := connection(ctx, host, port, &ssh.ClientConfig{User: cred.Username, Auth: []ssh.AuthMethod{auth}, HostKeyCallback: func(_ string, _ net.Addr, key ssh.PublicKey) error {
		if ssh.FingerprintSHA256(key) != fingerprint {
			changed = true
			return errors.New("host key mismatch")
		}
		return nil
	}})
	if changed {
		return nil, fail("ssh_host_key_changed")
	}
	if e != nil {
		return nil, fail("ssh_auth_failed")
	}
	return client, nil
}

// Install executes only the shipped script via stdin. No command or script can
// be supplied by the model. Remote output is discarded, including error output.
func Install(ctx context.Context, s Snapshot, cred Credentials, script string, progress func(string, bool, bool)) error {
	return InstallWithPackages(ctx, s, cred, script, nil, progress)
}

// InstallWithPackages prefers operator-staged packages over a remote download.
// Only server-owned package paths are accepted; the HTTP request has no file path field.
func InstallWithPackages(ctx context.Context, s Snapshot, cred Credentials, script string, packages map[string]string, progress func(string, bool, bool)) error {
	auth, err := cred.auth()
	if err != nil {
		return err
	}
	changed := false
	client, err := connection(ctx, s.Host, s.Port, &ssh.ClientConfig{User: cred.Username, Auth: []ssh.AuthMethod{auth}, HostKeyCallback: func(_ string, _ net.Addr, k ssh.PublicKey) error {
		if ssh.FingerprintSHA256(k) != s.Fingerprint {
			changed = true
			return errors.New("host key mismatch")
		}
		return nil
	}})
	if changed {
		return fail("ssh_host_key_changed")
	}
	if err != nil {
		return fail("ssh_auth_failed")
	}
	defer client.Close()
	stop := context.AfterFunc(ctx, func() { client.Close() })
	defer stop()
	if len(packages) > 0 {
		progress("installing", false, false)
		prepared, cleanup, e := stagePackage(client, s.ID, script, packages)
		if e != nil {
			return e
		}
		defer cleanup()
		script = prepared
	}
	session, err := client.NewSession()
	if err != nil {
		return fail("ssh_session_failed")
	}
	defer session.Close()
	session.Stdin = strings.NewReader(script)
	session.Stdout = io.Discard
	session.Stderr = io.Discard
	command := "sudo -n bash -s"
	if cred.Username == "root" {
		command = "bash -s"
	}
	progress("installing", false, false)
	if err = session.Run(command); err != nil {
		var exit *ssh.ExitError
		if errors.As(err, &exit) {
			switch exit.ExitStatus() {
			case 40:
				return fail("ssh_existing_install")
			case 41:
				return fail("ssh_linux_required")
			case 42:
				return fail("ssh_service_failed")
			case 43:
				return fail("ssh_package_checksum_failed")
			}
		}
		return fail("ssh_install_failed")
	}
	return nil
}

func stagePackage(client *ssh.Client, id, script string, packages map[string]string) (string, func(), error) {
	noop := func() {}
	if !regexp.MustCompile(`^[a-zA-Z0-9-]+$`).MatchString(id) {
		return "", noop, fail("ssh_invalid_install_config")
	}
	session, e := client.NewSession()
	if e != nil {
		return "", noop, fail("ssh_session_failed")
	}
	output, e := session.Output("uname -s; uname -m")
	session.Close()
	if e != nil {
		return "", noop, fail("ssh_session_failed")
	}
	system := strings.Fields(string(output))
	if len(system) != 2 || system[0] != "Linux" {
		return "", noop, fail("ssh_linux_required")
	}
	arch := ""
	switch system[1] {
	case "x86_64", "amd64":
		arch = "amd64"
	case "aarch64", "arm64":
		arch = "arm64"
	default:
		return "", noop, fail("ssh_arch_unsupported")
	}
	path := packages[arch]
	if path == "" {
		return script, noop, nil
	}
	file, e := os.Open(path)
	if e != nil {
		return "", noop, fail("ssh_package_unavailable")
	}
	defer file.Close()
	stat, e := file.Stat()
	if e != nil || !stat.Mode().IsRegular() || stat.Size() == 0 || stat.Size() > 256*1024*1024 {
		return "", noop, fail("ssh_package_unavailable")
	}
	session, e = client.NewSession()
	if e != nil {
		return "", noop, fail("ssh_session_failed")
	}
	output, e = session.Output("umask 077; mktemp -d /tmp/n9e-categraf-upload.XXXXXXXXXX")
	session.Close()
	dir := strings.TrimSpace(string(output))
	if e != nil || !regexp.MustCompile(`^/tmp/n9e-categraf-upload\.[a-zA-Z0-9]{8,16}$`).MatchString(dir) {
		return "", noop, fail("ssh_package_upload_failed")
	}
	remote := dir + "/package.tar.gz"
	cleanup := func() {
		s, e := client.NewSession()
		if e == nil {
			defer s.Close()
			s.Run("rm -f -- " + remote + "; rmdir -- " + dir)
		}
	}
	session, e = client.NewSession()
	if e != nil {
		return "", noop, fail("ssh_session_failed")
	}
	hash := sha256.New()
	session.Stdin = io.TeeReader(file, hash)
	session.Stdout = io.Discard
	session.Stderr = io.Discard
	e = session.Run("umask 077; cat > " + remote)
	session.Close()
	if e != nil {
		cleanup()
		return "", noop, fail("ssh_package_upload_failed")
	}
	prepared, e := useStagedPackage(script, remote, fmt.Sprintf("%x", hash.Sum(nil)))
	if e != nil {
		cleanup()
		return "", noop, e
	}
	return prepared, cleanup, nil
}
func useStagedPackage(script, path, checksum string) (string, error) {
	if !regexp.MustCompile(`^/tmp/n9e-categraf-upload\.[a-zA-Z0-9]{8,16}/package\.tar\.gz$`).MatchString(path) || !regexp.MustCompile(`^[a-f0-9]{64}$`).MatchString(checksum) || strings.Count(script, "GOT=0\n") != 1 {
		return "", fail("ssh_invalid_install_config")
	}
	replacement := fmt.Sprintf("GOT=1\nprintf '%%s  %%s\\n' '%s' '%s' | sha256sum -c - >/dev/null || exit 43\ncp -- '%s' \"$TARBALL\"\n", checksum, path, path)
	return strings.Replace(script, "GOT=0\n", replacement, 1), nil
}
