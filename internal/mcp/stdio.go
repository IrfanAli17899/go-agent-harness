package mcp

import (
	"bufio"
	"context"
	"fmt"
	"io"
	"os/exec"
	"strings"
	"sync"
	"time"

	"github.com/IrfanAli17899/go-agent-harness/internal/proc"
)

const maxMessage = 32 << 20 // a single JSON-RPC line from a server

// stdio runs a local server as a child process and speaks JSON-RPC over its stdin and
// stdout, one message per line. stderr is the server's log: kept, not shown, and
// reported if the server dies.
type stdio struct {
	cmd     *exec.Cmd
	in      io.WriteCloser
	mu      sync.Mutex // one writer at a time
	recv    chan []byte
	stderr  *tailBuf
	done    chan struct{} // closed after the process exited and stdout was drained
	waitErr error
}

func startStdio(s Server, dir string) (*stdio, error) {
	cmd := exec.Command(s.Command, s.Args...)
	cmd.Dir = dir
	cmd.Env = proc.Env(s.envPairs()...)
	t := &stdio{cmd: cmd, recv: make(chan []byte, 16), stderr: &tailBuf{max: 4 << 10}, done: make(chan struct{})}
	cmd.Stderr = t.stderr
	proc.SetGroup(cmd)
	cmd.WaitDelay = 2 * time.Second

	in, err := cmd.StdinPipe()
	if err != nil {
		return nil, err
	}
	out, err := cmd.StdoutPipe()
	if err != nil {
		return nil, err
	}
	if err := cmd.Start(); err != nil {
		return nil, fmt.Errorf("start %s: %w", s.Command, err)
	}
	t.in = in

	go func() {
		sc := bufio.NewScanner(out)
		sc.Buffer(make([]byte, 64<<10), maxMessage)
		for sc.Scan() {
			line := sc.Bytes()
			if len(strings.TrimSpace(string(line))) == 0 {
				continue
			}
			t.recv <- append([]byte(nil), line...)
		}
		t.waitErr = cmd.Wait() // only after stdout is drained, as os/exec requires
		close(t.done)          // before recv: whoever sees recv close can read reason()
		close(t.recv)
	}()
	return t, nil
}

func (t *stdio) Send(_ context.Context, msg []byte) error {
	t.mu.Lock()
	defer t.mu.Unlock()
	if _, err := t.in.Write(append(msg, '\n')); err != nil {
		return fmt.Errorf("write to server: %w", err)
	}
	return nil
}

func (t *stdio) Recv() <-chan []byte { return t.recv }

// Close asks the server to exit by closing its stdin, as the spec suggests, then kills
// its process group if it has not exited within a second.
func (t *stdio) Close() error {
	t.in.Close()
	select {
	case <-t.done:
		return nil
	case <-time.After(time.Second):
	}
	proc.KillGroup(t.cmd)
	select {
	case <-t.done:
	case <-time.After(3 * time.Second):
	}
	return nil
}

func (t *stdio) reason() string {
	select {
	case <-t.done:
	default:
		return ""
	}
	r := "exited"
	if t.waitErr != nil {
		r = t.waitErr.Error()
	}
	if s := strings.TrimSpace(t.stderr.String()); s != "" {
		r += "; stderr: " + s
	}
	return r
}

// tailBuf keeps the last max bytes written to it.
type tailBuf struct {
	mu  sync.Mutex
	max int
	b   []byte
}

func (t *tailBuf) Write(p []byte) (int, error) {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.b = append(t.b, p...)
	if over := len(t.b) - t.max; over > 0 {
		t.b = append([]byte(nil), t.b[over:]...)
	}
	return len(p), nil
}

func (t *tailBuf) String() string {
	t.mu.Lock()
	defer t.mu.Unlock()
	return string(t.b)
}
