package sshops

import (
	"bytes"
	"context"
	"strings"
	"sync"
	"time"
)

const taskLogLimit = 64 * 1024
const maxOutputLine = 64 * 1024

type executionHooksKey struct{}
type executionHooks struct{ output func(Result) }

func hooksFrom(ctx context.Context) *executionHooks {
	h, _ := ctx.Value(executionHooksKey{}).(*executionHooks)
	return h
}

// Each SSH stream buffers a complete line before redaction. A credential split
// between transport writes must never appear in a live snapshot or on disk.
type liveOutput struct {
	mu        sync.Mutex
	tail      []byte
	truncated bool
	secrets   []string
	started   int64
	emit      func(Result)
}
type outputStream struct {
	parent     *liveOutput
	pending    []byte
	dropping   bool
	privateKey bool
	control    func(string) bool
}

func newLiveOutput(secrets []string, started int64, emit func(Result)) *liveOutput {
	parts := append([]string(nil), secrets...)
	for _, secret := range secrets {
		if strings.ContainsAny(secret, "\r\n") {
			for _, line := range strings.Split(secret, "\n") {
				if line != "" {
					parts = append(parts, line)
				}
			}
		}
	}
	return &liveOutput{secrets: parts, started: started, emit: emit}
}
func (o *liveOutput) stream(control func(string) bool) *outputStream {
	return &outputStream{parent: o, control: control}
}
func (s *outputStream) Write(p []byte) (int, error) {
	n := len(p)
	for len(p) > 0 {
		end := bytes.IndexByte(p, '\n')
		count := len(p)
		if end >= 0 {
			count = end + 1
		}
		part := p[:count]
		p = p[count:]
		if !s.dropping {
			if len(s.pending)+len(part) > maxOutputLine {
				s.pending = nil
				s.dropping = true
				s.parent.append("[output line exceeded limit and was omitted]\n")
			} else {
				s.pending = append(s.pending, part...)
			}
		}
		if end >= 0 {
			if !s.dropping {
				s.flushLine()
			}
			s.pending = nil
			s.dropping = false
		}
	}
	return n, nil
}
func (s *outputStream) flushLine() {
	line := string(s.pending)
	if s.control != nil && s.control(strings.TrimSpace(line)) {
		return
	}
	if s.privateKey {
		if strings.Contains(line, "-----END ") && strings.Contains(line, "PRIVATE KEY-----") {
			s.privateKey = false
		}
		return
	}
	if strings.Contains(line, "-----BEGIN ") && strings.Contains(line, "PRIVATE KEY-----") {
		s.privateKey = !(strings.Contains(line, "-----END ") && strings.Contains(line, "PRIVATE KEY-----"))
		s.parent.append("[REDACTED PRIVATE KEY]\n")
		return
	}
	s.parent.append(Redact(line, s.parent.secrets))
}
func (s *outputStream) finish() {
	if !s.dropping && len(s.pending) > 0 {
		s.flushLine()
	}
	s.pending = nil
}
func (o *liveOutput) append(text string) {
	o.mu.Lock()
	o.tail = append(o.tail, []byte(text)...)
	if len(o.tail) > taskLogLimit {
		o.truncated = true
		o.tail = append([]byte(nil), o.tail[len(o.tail)-taskLogLimit:]...)
	}
	if o.emit != nil {
		o.emit(o.snapshotLocked())
	}
	o.mu.Unlock()
}
func (o *liveOutput) snapshotLocked() Result {
	return Result{Output: strings.ToValidUTF8(string(o.tail), ""), ExitCode: -1, Truncated: o.truncated, StartedAt: o.started}
}
func (o *liveOutput) result() Result { o.mu.Lock(); defer o.mu.Unlock(); return o.snapshotLocked() }
func (o *liveOutput) finishResult() Result {
	r := o.result()
	r.FinishedAt = time.Now().Unix()
	return r
}
