//go:build unix

package tools

import (
	"fmt"
	"net"
	"os"
	"path/filepath"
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
	// A slow machine may need a while to start python, and until then connecting is refused.
	deadline := time.Now().Add(10 * time.Second)
	for {
		c, err := net.DialTimeout("tcp", fmt.Sprintf("127.0.0.1:%d", port), 2*time.Second)
		if err == nil {
			c.Close()
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("server not reachable: %v", err)
		}
		time.Sleep(50 * time.Millisecond)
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

// Live finding: create-next-app with no name asked a question, read end-of-file and
// exited 0 at once; that was reported as a failure and the model went hunting.
func TestBackgroundCommandThatFinishesCleanlyIsNotAnError(t *testing.T) {
	_, b := newJobs(t)
	got, err := bg(t, b, "printf 'What is your project named? › my-app'; read name || true")
	if err != nil {
		t.Fatalf("exit 0 reported as error: %v", err)
	}
	t.Logf("result:\n%s", got)
	for _, want := range []string{"exited with code 0", "project named? › my-app", "did not need background", "stopped at a question"} {
		if !strings.Contains(got, want) {
			t.Errorf("result %q lacks %q", got, want)
		}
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

// Live finding: qwen3-4b ran `npm run dev` in the foreground with a 300s timeout. The
// model decides what runs in the background; the harness makes a wrong call cost time,
// not the server.
func TestForegroundCommandStillRunningAtTimeoutMovesToBackground(t *testing.T) {
	j, b := newJobs(t)
	b.Timeout = 300 * time.Millisecond
	got, err := b.Run(ctx, []byte(`{"command":"echo started; sleep 60"}`))
	if err != nil {
		t.Fatalf("promotion reported as error: %v", err)
	}
	for _, want := range []string{"moved to the background", "bg1", "running", "started", "wait_seconds", "only if"} {
		if !strings.Contains(got, want) {
			t.Errorf("result %q lacks %q", got, want)
		}
	}
	if len(j.fg) != 0 {
		t.Error("promoted job is still tracked as foreground")
	}
	if out, _ := (BashOutput{j}).Run(ctx, []byte(`{"id":"bg1"}`)); !strings.Contains(out, "(no new output)") {
		t.Errorf("output already shown must not repeat: %q", out)
	}
	if got, err := (BashKill{j}).Run(ctx, []byte(`{"id":"bg1"}`)); err != nil || !strings.Contains(got, "stopped") {
		t.Errorf("kill = %q, %v", got, err)
	}
}

func TestForegroundTimeoutStopsCommandWhenBackgroundIsFull(t *testing.T) {
	j, b := newJobs(t)
	for range maxJobs {
		if _, err := bg(t, b, "sleep 60"); err != nil {
			t.Fatal(err)
		}
	}
	b.Timeout = 300 * time.Millisecond
	start := time.Now()
	_, err := b.Run(ctx, []byte(`{"command":"echo started; (sleep 1; touch survived) & sleep 60"}`))
	if err == nil || !strings.Contains(err.Error(), "timed out") || !strings.Contains(err.Error(), "started") {
		t.Errorf("err = %v, want a timeout with the output", err)
	}
	assertNoSurvivor(t, b.Dir)
	if took := time.Since(start); took > 4*time.Second {
		t.Errorf("took %s; the whole process group must be stopped", took)
	}
	if len(j.bg) != maxJobs || len(j.fg) != 0 {
		t.Errorf("bg %d fg %d", len(j.bg), len(j.fg))
	}
}

// assertNoSurvivor fails if a child of a stopped command lived on to touch dir/survived.
func assertNoSurvivor(t *testing.T, dir string) {
	t.Helper()
	time.Sleep(1500 * time.Millisecond)
	if _, err := os.Stat(filepath.Join(dir, "survived")); err == nil {
		t.Error("a child process outlived the stopped command")
	}
}

// Live finding: qwen3-4b saw no new output from a quiet npm install, took it for stuck,
// and killed it. wait_seconds lets the model wait for a slow command instead.
func TestBashOutputCanWaitForAJobToFinish(t *testing.T) {
	j, b := newJobs(t)
	if _, err := bg(t, b, "sleep 1; echo installed"); err != nil {
		t.Fatal(err)
	}
	start := time.Now()
	got, err := BashOutput{j}.Run(ctx, []byte(`{"id":"bg1","wait_seconds":10}`))
	if err != nil || !strings.Contains(got, "exited with code 0") || !strings.Contains(got, "installed") {
		t.Errorf("got %q, %v; want the finished job and its output", got, err)
	}
	if took := time.Since(start); took > 3*time.Second {
		t.Errorf("took %s; the wait must end when the job exits", took)
	}

	if _, err := bg(t, b, "sleep 60"); err != nil {
		t.Fatal(err)
	}
	start = time.Now()
	got, _ = BashOutput{j}.Run(ctx, []byte(`{"id":"bg2","wait_seconds":1}`))
	if took := time.Since(start); !strings.Contains(got, "running") || took < time.Second || took > 3*time.Second {
		t.Errorf("got %q after %s; want still running after about 1s", got, took)
	}
	if _, err := (BashOutput{j}).Run(ctx, []byte(`{"id":"bg2","wait_seconds":601}`)); err == nil {
		t.Error("wait_seconds over the limit: want an error")
	}
}
