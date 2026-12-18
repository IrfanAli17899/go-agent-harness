package tools

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os/exec"
	"slices"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/IrfanAli17899/go-agent-harness/internal/llm"
)

const (
	maxJobs   = 5
	jobLogMax = 256 << 10 // output kept per background process; older output is dropped
)

// jobStartWait is how long a new background process is watched before bash returns, so a
// command that fails at once (a typo, a port in use) is reported as failed.
var jobStartWait = 2 * time.Second

// Jobs tracks the processes bash starts: background ones, which keep running between
// calls, and foreground ones while they run. Close stops them all; whoever creates Jobs
// must call it on exit, or servers outlive the harness.
type Jobs struct {
	mu   sync.Mutex
	bg   map[string]*job
	fg   map[*exec.Cmd]bool
	next int
}

type job struct {
	id, command string
	cmd         *exec.Cmd
	out         *logBuf
	read        int // output offset already returned by bash_output
	started     time.Time
	done        chan struct{}
	exitErr     error
	stopped     bool
}

func NewJobs() *Jobs {
	return &Jobs{bg: map[string]*job{}, fg: map[*exec.Cmd]bool{}}
}

// track registers a started foreground command until the returned func is called.
// A nil Jobs tracks nothing.
func (j *Jobs) track(cmd *exec.Cmd) (untrack func()) {
	if j == nil {
		return func() {}
	}
	j.mu.Lock()
	j.fg[cmd] = true
	j.mu.Unlock()
	return func() {
		j.mu.Lock()
		delete(j.fg, cmd)
		j.mu.Unlock()
	}
}

func (j *Jobs) start(dir, command string) (string, error) {
	j.mu.Lock()
	running := 0
	for _, jb := range j.bg {
		if !jb.exited() {
			running++
		}
	}
	if running >= maxJobs {
		j.mu.Unlock()
		return "", fmt.Errorf("%d background processes are already running; stop one with bash_kill first", maxJobs)
	}

	out := &logBuf{}
	cmd := exec.Command("bash", "-c", command)
	cmd.Dir = dir
	cmd.Env = filteredEnv()
	cmd.Stdout, cmd.Stderr = out, out
	setGroup(cmd)
	cmd.WaitDelay = 2 * time.Second
	if err := cmd.Start(); err != nil {
		j.mu.Unlock()
		return "", err
	}
	j.next++
	jb := &job{id: fmt.Sprintf("bg%d", j.next), command: command, cmd: cmd, out: out, started: time.Now(), done: make(chan struct{})}
	j.bg[jb.id] = jb
	j.mu.Unlock()

	go func() {
		jb.exitErr = cmd.Wait()
		close(jb.done)
	}()
	select {
	case <-jb.done:
	case <-time.After(jobStartWait):
	}

	report, err := j.output(jb.id)
	if err != nil {
		return "", err
	}
	if jb.exited() {
		return "", errors.New(report)
	}
	return report + fmt.Sprintf("\n[read more with bash_output {\"id\":%q}; stop with bash_kill]", jb.id), nil
}

// output returns the job's status and the output it wrote since the last call.
func (j *Jobs) output(id string) (string, error) {
	j.mu.Lock()
	defer j.mu.Unlock()
	jb, err := j.find(id)
	if err != nil {
		return "", err
	}
	text, next, missed := jb.out.since(jb.read)
	jb.read = next

	var b strings.Builder
	b.WriteString(jb.status())
	if missed > 0 {
		fmt.Fprintf(&b, "\n[%d bytes of older output were dropped]", missed)
	}
	if text == "" {
		b.WriteString("\n(no new output)")
	} else {
		var c capped
		c.Write([]byte(text))
		b.WriteString("\n" + c.String())
	}
	return b.String(), nil
}

func (j *Jobs) kill(id string) (string, error) {
	j.mu.Lock()
	jb, err := j.find(id)
	if err == nil && !jb.exited() {
		jb.stopped = true
		killGroup(jb.cmd)
	}
	j.mu.Unlock()
	if err != nil {
		return "", err
	}
	select {
	case <-jb.done:
	case <-time.After(5 * time.Second):
		return "", fmt.Errorf("%s did not stop within 5s", id)
	}
	return jb.status(), nil
}

// Close stops every process bash started, background and foreground, and waits briefly
// for background ones to exit.
func (j *Jobs) Close() {
	j.mu.Lock()
	var waits []chan struct{}
	for _, jb := range j.bg {
		if !jb.exited() {
			jb.stopped = true
			killGroup(jb.cmd)
			waits = append(waits, jb.done)
		}
	}
	for cmd := range j.fg {
		killGroup(cmd)
	}
	j.mu.Unlock()

	deadline := time.After(5 * time.Second)
	for _, w := range waits {
		select {
		case <-w:
		case <-deadline:
			return
		}
	}
}

func (j *Jobs) find(id string) (*job, error) {
	if jb, ok := j.bg[id]; ok {
		return jb, nil
	}
	ids := make([]string, 0, len(j.bg))
	for k := range j.bg {
		ids = append(ids, k)
	}
	sort.Strings(ids)
	if len(ids) == 0 {
		return nil, fmt.Errorf("no background process %q; none have been started", id)
	}
	return nil, fmt.Errorf("no background process %q; known: %s", id, strings.Join(ids, ", "))
}

func (jb *job) exited() bool {
	select {
	case <-jb.done:
		return true
	default:
		return false
	}
}

func (jb *job) status() string {
	head := fmt.Sprintf("%s ($ %s): ", jb.id, short1(jb.command, 80))
	if !jb.exited() {
		return head + fmt.Sprintf("running for %s (pid %d)", time.Since(jb.started).Round(time.Second), jb.cmd.Process.Pid)
	}
	if jb.stopped {
		return head + "stopped"
	}
	var exit *exec.ExitError
	if errors.As(jb.exitErr, &exit) {
		return head + fmt.Sprintf("exited with code %d", exit.ExitCode())
	}
	if jb.exitErr != nil {
		return head + "failed: " + jb.exitErr.Error()
	}
	return head + "exited with code 0"
}

func short1(s string, n int) string {
	s, _, cut := strings.Cut(s, "\n")
	if len(s) > n {
		s, cut = s[:n], true
	}
	if cut {
		s += "…"
	}
	return s
}

// logBuf is a concurrency-safe output buffer that keeps the last jobLogMax bytes.
type logBuf struct {
	mu   sync.Mutex
	data []byte
	base int // bytes dropped from the front so far
}

func (l *logBuf) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.data = append(l.data, p...)
	if over := len(l.data) - jobLogMax; over > 0 {
		l.data = slices.Clone(l.data[over:])
		l.base += over
	}
	return len(p), nil
}

// since returns output written after offset off, the offset to continue from, and how
// many bytes after off were already dropped.
func (l *logBuf) since(off int) (text string, next, missed int) {
	l.mu.Lock()
	defer l.mu.Unlock()
	start := off - l.base
	if start < 0 {
		missed, start = -start, 0
	}
	return string(l.data[start:]), l.base + len(l.data), missed
}

// BashOutput reads a background process's status and new output. It only reads, so it
// needs no approval.
type BashOutput struct{ Jobs *Jobs }

type jobInput struct {
	ID string `json:"id"`
}

func jobSchema(desc string) json.RawMessage {
	return json.RawMessage(`{"type":"object","properties":{"id":{"type":"string","description":` +
		fmt.Sprintf("%q", desc) + `}},"required":["id"],"additionalProperties":false}`)
}

func (BashOutput) Spec() llm.Tool {
	return llm.Tool{
		Name:        "bash_output",
		Description: "Show whether a background bash process is still running, and the output it wrote since the last check.",
		InputSchema: jobSchema("The id bash returned, such as bg1."),
	}
}

func (BashOutput) NeedsApproval() bool { return false }

func (t BashOutput) Run(_ context.Context, input json.RawMessage) (string, error) {
	var in jobInput
	if err := decode(input, &in); err != nil {
		return "", err
	}
	return t.Jobs.output(in.ID)
}

// BashKill stops a background process and everything it started. It only stops what this
// harness started, so it needs no approval.
type BashKill struct{ Jobs *Jobs }

func (BashKill) Spec() llm.Tool {
	return llm.Tool{
		Name:        "bash_kill",
		Description: "Stop a background bash process and everything it started.",
		InputSchema: jobSchema("The id bash returned, such as bg1."),
	}
}

func (BashKill) NeedsApproval() bool { return false }

func (t BashKill) Run(_ context.Context, input json.RawMessage) (string, error) {
	var in jobInput
	if err := decode(input, &in); err != nil {
		return "", err
	}
	return t.Jobs.kill(in.ID)
}
