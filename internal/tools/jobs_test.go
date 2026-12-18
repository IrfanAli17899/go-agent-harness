//go:build unix

package tools

import (
	"fmt"
	"net"
	"strings"
	"syscall"
	"testing"
	"time"
)

func newJobs(t *testing.T) (*Jobs, Bash) {
	t.Helper()
	old := jobStartWait
	jobStartWait = 300 * time.Millisecond
	t.Cleanup(func() { jobStartWait = old })
	j := NewJobs()
	t.Cleanup(j.Close)
	return j, Bash{Dir: t.TempDir(), Jobs: j}
}

func bg(t *testing.T, b Bash, command string) (string, error) {
	t.Helper()
	return b.Run(ctx, []byte(`{"command":`+quote(command)+`,"background":true}`))
}

func alive(pid int) bool { return syscall.Kill(pid, 0) == nil }

func TestBackgroundServerRunsAndStops(t *testing.T) {
	j, b := newJobs(t)
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	port := l.Addr().(*net.TCPAddr).Port
	l.Close()

	got, err := bg(t, b, fmt.Sprintf("echo listening; python3 -m http.server %d --bind 127.0.0.1", port))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(got, "bg1") || !strings.Contains(got, "running") || !strings.Contains(got, "listening") {
		t.Fatalf("start = %q", got)
	}
	if c, err := net.DialTimeout("tcp", fmt.Sprintf("127.0.0.1:%d", port), 2*time.Second); err != nil {
		t.Fatalf("server not reachable: %v", err)
	} else {
		c.Close()
	}

	out, err := BashOutput{j}.Run(ctx, []byte(`{"id":"bg1"}`))
	if _, newOut, _ := strings.Cut(out, "\n"); err != nil || !strings.Contains(out, "running") || newOut != "(no new output)" {
		t.Errorf("output = %q, %v; want running with only new output", out, err)
	}

	pid := j.bg["bg1"].cmd.Process.Pid
	if got, err := (BashKill{j}).Run(ctx, []byte(`{"id":"bg1"}`)); err != nil || !strings.Contains(got, "stopped") {
		t.Errorf("kill = %q, %v", got, err)
	}
	if _, err := net.DialTimeout("tcp", fmt.Sprintf("127.0.0.1:%d", port), 500*time.Millisecond); err == nil {
		t.Error("server still reachable after bash_kill")
	}
	if alive(pid) {
		t.Error("process still alive after bash_kill")
	}
}

func TestBackgroundCommandThatFailsAtOnceIsAnError(t *testing.T) {
	_, b := newJobs(t)
	_, err := bg(t, b, "echo port in use >&2; exit 1")
	if err == nil || !strings.Contains(err.Error(), "exited with code 1") || !strings.Contains(err.Error(), "port in use") {
		t.Errorf("err = %v", err)
	}
}

func TestJobsCloseStopsEverything(t *testing.T) {
	j, b := newJobs(t)
	if _, err := bg(t, b, "sleep 60 | cat"); err != nil {
		t.Fatal(err)
	}
	pid := j.bg["bg1"].cmd.Process.Pid

	fg := make(chan error)
	go func() {
		_, err := b.Run(ctx, []byte(`{"command":"sleep 60","timeout_seconds":120}`))
		fg <- err
	}()
	for start := time.Now(); ; time.Sleep(20 * time.Millisecond) {
		j.mu.Lock()
		n := len(j.fg)
		j.mu.Unlock()
		if n == 1 {
			break
		}
		if time.Since(start) > 2*time.Second {
			t.Fatal("foreground command never tracked")
		}
	}

	j.Close()
	select {
	case err := <-fg:
		if err == nil {
			t.Error("foreground command should report being stopped")
		}
	case <-time.After(5 * time.Second):
		t.Fatal("Close did not stop the foreground command")
	}
	if alive(pid) {
		t.Error("background process still alive after Close")
	}
}

func TestBackgroundLimitAndUnknownIDs(t *testing.T) {
	j, b := newJobs(t)
	if _, err := (BashOutput{j}).Run(ctx, []byte(`{"id":"bg9"}`)); err == nil || !strings.Contains(err.Error(), "none have been started") {
		t.Errorf("err = %v", err)
	}
	for i := range maxJobs {
		if _, err := bg(t, b, "sleep 60"); err != nil {
			t.Fatalf("job %d: %v", i, err)
		}
	}
	if _, err := bg(t, b, "sleep 60"); err == nil || !strings.Contains(err.Error(), "already running") {
		t.Errorf("err = %v, want the limit", err)
	}
	if _, err := (BashKill{j}).Run(ctx, []byte(`{"id":"nope"}`)); err == nil || !strings.Contains(err.Error(), "known: bg1, bg2") {
		t.Errorf("err = %v", err)
	}
}

func TestBashTimeoutCanBeRaisedAndIsBounded(t *testing.T) {
	b := Bash{Dir: t.TempDir(), Timeout: 200 * time.Millisecond}
	if _, err := b.Run(ctx, []byte(`{"command":"sleep 1; echo done","timeout_seconds":5}`)); err != nil {
		t.Errorf("err = %v; timeout_seconds should override the 200ms default", err)
	}
	for _, s := range []string{"601", "-1"} {
		if _, err := b.Run(ctx, []byte(`{"command":"true","timeout_seconds":`+s+`}`)); err == nil {
			t.Errorf("timeout_seconds %s: want an error", s)
		}
	}
	if _, err := (Bash{Dir: t.TempDir()}).Run(ctx, []byte(`{"command":"sleep 1","background":true}`)); err == nil {
		t.Error("background without Jobs: want an error")
	}
}

func TestLogBufKeepsTailAndCountsDropped(t *testing.T) {
	var l logBuf
	l.Write([]byte(strings.Repeat("a", jobLogMax)))
	l.Write([]byte("bbbb"))
	text, next, missed := l.since(0)
	if missed != 4 || !strings.HasSuffix(text, "bbbb") || next != jobLogMax+4 {
		t.Errorf("missed %d next %d", missed, next)
	}
	if text, _, _ := l.since(next); text != "" {
		t.Errorf("nothing new, got %d bytes", len(text))
	}
}
