package sshops

import (
	"context"
	"fmt"
	"regexp"
	"strings"
	"time"

	"github.com/google/uuid"
	"golang.org/x/crypto/ssh"
)

type remoteProcess struct {
	pid     string
	started string
}

// A fresh session group lets cancellation target this approved command and its
// foreground children. --wait preserves the child exit status if setsid forks.
// The start tick guards against signalling a reused PID.
func managedShell(marker string) string {
	return `setsid --wait bash -c 'printf "` + marker + `%s:%s\n" "$$" "$(awk '\''{print $22}'\'' /proc/$$/stat)"; exec bash -s'`
}
func stopGroupScript(p remoteProcess) string {
	return fmt.Sprintf(`pid=%s
expected=%s
command -v ps >/dev/null && command -v awk >/dev/null || exit 3
alive() {
  local snapshot status
  snapshot=$(ps -eo pgid=,stat=) || exit 3
  printf '%%s\n' "$snapshot" | awk -v id="$pid" '$1 == id && $2 !~ /^Z/ { live=1 } END { exit !live }'
  status=$?
  [ "$status" -le 1 ] || exit 3
  return "$status"
}
if [ ! -r "/proc/$pid/stat" ]; then alive && exit 3; exit 0; fi
stat=$(cat "/proc/$pid/stat") || exit 3
rest=${stat##*) }
set -- $rest
[ "${20}" = "$expected" ] && [ "$3" = "$pid" ] && [ "$4" = "$pid" ] || exit 3
kill -TERM -- "-$pid" 2>/dev/null || { alive && exit 3; exit 0; }
for attempt in 1 2 3 4 5; do alive || exit 0; sleep 1; done
kill -KILL -- "-$pid" 2>/dev/null || true
for attempt in 1 2 3; do alive || exit 0; sleep 0.2; done
exit 3`, p.pid, p.started)
}
func stopRemoteGroup(client *ssh.Client, p remoteProcess) string {
	// This bounds cancellation acknowledgement, never command execution.
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	stop := context.AfterFunc(ctx, func() { client.Close() })
	defer stop()
	sh, err := client.NewSession()
	if err != nil {
		return "unknown"
	}
	defer sh.Close()
	sh.Stdin = strings.NewReader(stopGroupScript(p))
	if err = sh.Run("bash -s"); err != nil {
		return "unknown"
	}
	return "confirmed"
}
func runManagedSSH(ctx context.Context, client *ssh.Client, command string, secrets []string, hooks *executionHooks) Result {
	started := time.Now().Unix()
	result := Result{ExitCode: -1, StartedAt: started}
	finishError := func(code string) Result { result.Error = code; result.FinishedAt = time.Now().Unix(); return result }
	if ctx.Err() != nil {
		result.StopStatus = "not_started"
		return finishError("ssh_ops_interrupted")
	}
	if client == nil {
		return finishError("ssh_ops_disconnected")
	}
	// Channel creation must also remain cancellable, before a process exists.
	stopOpening := context.AfterFunc(ctx, func() { client.Close() })
	sh, err := client.NewSession()
	stoppedOpening := stopOpening()
	if err != nil {
		if ctx.Err() != nil {
			result.StopStatus = "not_started"
			return finishError("ssh_ops_interrupted")
		}
		return finishError("ssh_ops_disconnected")
	}
	defer sh.Close()
	if !stoppedOpening || ctx.Err() != nil {
		result.StopStatus = "not_started"
		return finishError("ssh_ops_interrupted")
	}
	marker := "__N9E_TASK_" + uuid.NewString() + "__"
	pattern := regexp.MustCompile(`^` + regexp.QuoteMeta(marker) + `([1-9][0-9]*):([0-9]+)$`)
	process := make(chan remoteProcess, 1)
	// Bound snapshot work under noisy scripts; redaction still happens before
	// buffering, and snapshots never expose partial unredacted lines.
	output := newLiveOutput(secrets, started, nil)
	outputFinished := make(chan struct{})
	outputFlushed := make(chan struct{})
	go func() {
		defer close(outputFlushed)
		ticker := time.NewTicker(200 * time.Millisecond)
		defer ticker.Stop()
		for {
			select {
			case <-outputFinished:
				if hooks.output != nil {
					hooks.output(output.result())
				}
				return
			case <-ticker.C:
				if hooks.output != nil {
					hooks.output(output.result())
				}
			}
		}
	}()
	stdout := output.stream(func(line string) bool {
		match := pattern.FindStringSubmatch(line)
		if match == nil {
			return false
		}
		select {
		case process <- remoteProcess{match[1], match[2]}:
		default:
		}
		return true
	})
	stderr := output.stream(nil)
	sh.Stdout = stdout
	sh.Stderr = stderr
	sh.Stdin = strings.NewReader("export LC_ALL=C\nset -euo pipefail\n" + command + "\n")
	executionFinished := make(chan struct{})
	cancellationFinished := make(chan string, 1)
	go func() {
		select {
		case <-ctx.Done():
		case <-executionFinished:
			if ctx.Err() == nil {
				cancellationFinished <- ""
				return
			}
		}
		select {
		case p := <-process:
			status := stopRemoteGroup(client, p)
			if status != "confirmed" {
				client.Close()
			}
			sh.Close()
			cancellationFinished <- status
		case <-time.After(2 * time.Second):
			client.Close()
			cancellationFinished <- "unknown"
		}
	}()
	err = sh.Run(managedShell(marker))
	close(executionFinished)
	stopStatus := <-cancellationFinished
	stdout.finish()
	stderr.finish()
	close(outputFinished)
	<-outputFlushed
	result = output.finishResult()
	result.StopStatus = stopStatus
	if ctx.Err() != nil {
		result.Error = "ssh_ops_interrupted"
		return result
	}
	if err == nil {
		result.ExitCode = 0
	} else if exit, ok := err.(*ssh.ExitError); ok {
		result.ExitCode = exit.ExitStatus()
	} else {
		result.Error = "ssh_ops_disconnected"
	}
	return result
}
