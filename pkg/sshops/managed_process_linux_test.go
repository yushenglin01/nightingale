//go:build linux

package sshops

import (
	"bufio"
	"bytes"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

// These tests run inside an isolated Linux container as well as Linux CI. Unlike
// the transport fixture, they exercise real setsid, /proc and process signals.
func TestManagedProcessExitAndStop(t *testing.T) {
	for _, utility := range []string{"bash", "setsid", "ps", "awk"} {
		if _, err := exec.LookPath(utility); err != nil {
			t.Skip("requires Linux process utilities: " + utility)
		}
	}

	t.Run("failed_process_inspection_is_not_confirmed_stop", func(t *testing.T) {
		dir := t.TempDir()
		require.NoError(t, os.WriteFile(filepath.Join(dir, "ps"), []byte("#!/bin/sh\nexit 8\n"), 0700))
		cmd := exec.Command("bash", "-s")
		cmd.Env = append(os.Environ(), "PATH="+dir+":"+os.Getenv("PATH"))
		cmd.Stdin = strings.NewReader(stopGroupScript(remoteProcess{"2147483647", "0"}))
		err := cmd.Run()
		var exit *exec.ExitError
		require.ErrorAs(t, err, &exit)
		require.Equal(t, 3, exit.ExitCode())
	})
	t.Run("exit_status_when_setsid_must_fork", func(t *testing.T) {
		cmd := exec.Command("bash", "-c", managedShell("MARK"))
		cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
		cmd.Stdin = strings.NewReader("printf 'evidence\\n'\nexit 23\n")
		output, err := cmd.CombinedOutput()
		var exit *exec.ExitError
		require.ErrorAs(t, err, &exit)
		require.Equal(t, 23, exit.ExitCode())
		require.Contains(t, string(output), "evidence")
	})
	t.Run("stop_foreground_children_and_reject_reused_pid", func(t *testing.T) {
		cmd := exec.Command("bash", "-c", managedShell("MARK"))
		cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
		cmd.Stdin = strings.NewReader("printf 'ready\\n'\nsleep 120 &\nwait\n")
		stdout, err := cmd.StdoutPipe()
		require.NoError(t, err)
		var stderr bytes.Buffer
		cmd.Stderr = &stderr
		require.NoError(t, cmd.Start())
		finished := make(chan error, 1)
		go func() { finished <- cmd.Wait() }()
		scanner := bufio.NewScanner(stdout)
		require.True(t, scanner.Scan())
		fields := strings.Split(strings.TrimPrefix(scanner.Text(), "MARK"), ":")
		require.Len(t, fields, 2)
		proc := remoteProcess{fields[0], fields[1]}
		stop := func(p remoteProcess) error {
			c := exec.Command("bash", "-s")
			c.Stdin = strings.NewReader(stopGroupScript(p))
			return c.Run()
		}
		t.Cleanup(func() { _ = stop(proc); _ = cmd.Process.Kill() })
		require.True(t, scanner.Scan())
		require.Equal(t, "ready", scanner.Text())
		require.Error(t, stop(remoteProcess{proc.pid, "0"}), "PID start mismatch must not signal")
		select {
		case <-finished:
			t.Fatal("mismatched PID identity stopped the task")
		default:
		}
		require.NoError(t, stop(proc), "the foreground process group must stop")
		select {
		case err := <-finished:
			require.Error(t, err)
		case <-time.After(5 * time.Second):
			t.Fatal("parent did not observe termination")
		}
	})
}
