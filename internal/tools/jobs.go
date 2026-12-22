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
	"github.com/IrfanAli17899/go-agent-harness/internal/proc"
	"github.com/IrfanAli17899/go-agent-harness/internal/text"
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
	fg   map[*job]bool
	next int

	closed bool // set by Close: nothing may start afterwards
}

type job struct {
	id, command string
	cmd         *exec.Cmd
	out         *logBuf
	read        int // output offset already returned by bash_output
	started     time.Time
	done        chan struct{}
	exitErr     error
	stopped     bool // guarded by Jobs.mu
}

func NewJobs() *Jobs {
	return &Jobs{bg: map[string]*job{}, fg: map[*job]bool{}}
}

// launch starts command in its own process group, with plain-output env and no input.
// done closes when it exits.
func launch(dir, command string) (*job, error) {
	out := &logBuf{}
	cmd := exec.Command("bash", "-c", command)
	cmd.Dir = dir
	cmd.Env = proc.Env()
	cmd.Stdout, cmd.Stderr = out, out // stdin stays nil: the command reads end-of-file
	proc.SetGroup(cmd)
	cmd.WaitDelay = 2 * time.Second // stop waiting for pipes a leftover child still holds
	if err := cmd.Start(); err != nil {
		return nil, err
	}
	jb := &job{command: command, cmd: cmd, out: out, started: time.Now(), done: make(chan struct{})}
	go func() {
		jb.exitErr = cmd.Wait()
		close(jb.done)
	}()
	return jb, nil
}

// launch starts command as a foreground job that Close can stop, until untrack or adopt.
// Starting and registering happen under one lock, so a command can never slip in between
// Close killing everything and the program exiting. A nil Jobs tracks nothing.
func (j *Jobs) launch(dir, command string) (*job, error) {
	if j == nil {
		return launch(dir, command)
	}
	j.mu.Lock()
	defer j.mu.Unlock()
	if j.closed {
		return nil, errors.New("the harness is shutting down; no new commands")
	}
	jb, err := launch(dir, command)
	if err != nil {
		return nil, err
	}
	j.fg[jb] = true
	return jb, nil
}

func (j *Jobs) untrack(jb *job) {
	if j == nil {
		return
	}
	j.mu.Lock()
	delete(j.fg, jb)
	j.mu.Unlock()
}

// adopt turns a foreground job into a background job with an id, if there is room.
func (j *Jobs) adopt(jb *job) bool {
	if j == nil {
		return false
	}
	j.mu.Lock()
	defer j.mu.Unlock()
	running := 0
	for _, b := range j.bg {
		if !b.exited() {
			running++
		}
	}
	if running >= maxJobs || j.closed {
		return false
	}
	j.next++
	jb.id = fmt.Sprintf("bg%d", j.next)
	j.bg[jb.id] = jb
	delete(j.fg, jb)
	return true
}

func (j *Jobs) start(dir, command string) (string, error) {
	jb, err := j.launch(dir, command)
	if err != nil {
		return "", err
	}
	if !j.adopt(jb) {
		stop(jb)
		j.untrack(jb)
		return "", fmt.Errorf("%d background processes are already running; stop one with bash_kill first", maxJobs)
	}
	select {
	case <-jb.done:
	case <-time.After(jobStartWait):
	}

	report, err := j.output(jb.id)
	if err != nil {
		return "", err
	}
	if jb.exited() {
		if jb.exitErr != nil {
			return "", errors.New(report)
		}
		return report + fmt.Sprintf("\n[it finished within %s, so it did not need background; run commands like this without it]", jobStartWait), nil
	}
	return report + readMore(jb.id), nil
}

// promote turns a foreground job still running at its timeout into a background job,
// so a slow install keeps going and a server keeps serving. It reports false when the
// background is full.
func (j *Jobs) promote(jb *job, after time.Duration) (string, bool) {
	if !j.adopt(jb) {
		return "", false
	}
	report, _ := j.output(jb.id)
	return fmt.Sprintf("still running after %s, so it was moved to the background and keeps running. "+
		"It may just be slow (installs and builds often take minutes, often without printing anything), or it "+
		"may be meant to run until stopped. To wait for it to finish, call bash_output with wait_seconds. "+
		"Stop it with bash_kill only if its output shows it is stuck or it is no longer needed.\n%s%s",
		after, report, readMore(jb.id)), true
}

func readMore(id string) string {
	return fmt.Sprintf("\n[check it with bash_output {\"id\":%q}, adding \"wait_seconds\" to wait for it to finish; stop it with bash_kill]", id)
}

// stop kills a job's process group and waits for it to exit.
func stop(jb *job) {
	proc.KillGroup(jb.cmd)
	<-jb.done
}

// fullOutput is everything a finished foreground job wrote, capped for the model.
func fullOutput(jb *job) string {
	text, _, missed := jb.out.since(0)
	var c capped
	c.Write([]byte(text))
	s := annotate(c.String())
	if missed > 0 {
		s = fmt.Sprintf("[%d bytes of earlier output were dropped]\n", missed) + s
	}
	return s
}

// wait blocks until the job exits, d passes, or ctx ends, whichever comes first.
func (j *Jobs) wait(ctx context.Context, id string, d time.Duration) error {
	j.mu.Lock()
	jb, err := j.find(id)
	j.mu.Unlock()
	if err != nil {
		return err
	}
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-jb.done:
	case <-t.C:
	case <-ctx.Done():
		return ctx.Err()
	}
	return nil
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
		b.WriteString("\n" + annotate(c.String()))
	}
	return b.String(), nil
}

func (j *Jobs) kill(id string) (string, error) {
	j.mu.Lock()
	jb, err := j.find(id)
	if err == nil && !jb.exited() {
		jb.stopped = true
		proc.KillGroup(jb.cmd)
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
	j.mu.Lock()
	defer j.mu.Unlock()
	return jb.status(), nil
}

// Close stops every process bash started, background and foreground, and waits briefly
// for background ones to exit. Nothing can be started afterwards.
func (j *Jobs) Close() {
	j.mu.Lock()
	j.closed = true
	var waits []chan struct{}
	for _, jb := range j.bg {
		if !jb.exited() {
			jb.stopped = true
			proc.KillGroup(jb.cmd)
			waits = append(waits, jb.done)
		}
	}
	for jb := range j.fg {
		if !jb.exited() { // a finished one's pid may belong to another process by now
			proc.KillGroup(jb.cmd)
		}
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

// status describes jb; the caller holds Jobs.mu.
func (jb *job) status() string {
	head := fmt.Sprintf("%s ($ %s): ", jb.id, text.Line(jb.command, 80))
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

type outputInput struct {
	ID          string `json:"id"`
	WaitSeconds int    `json:"wait_seconds,omitempty"`
}

func (BashOutput) Spec() llm.Tool {
	return llm.Tool{
		Name: "bash_output",
		Description: "Show whether a background bash process is still running, and the output it wrote since the " +
			"last check. Set wait_seconds to first wait up to that long for it to finish: use it for slow commands " +
			"such as installs and builds instead of checking repeatedly.",
		InputSchema: json.RawMessage(`{"type":"object","properties":{` +
			`"id":{"type":"string","description":"The id bash returned, such as bg1."},` +
			`"wait_seconds":{"type":"integer","minimum":1,"maximum":600,"description":"Wait up to this long for the process to exit before reporting."}},` +
			`"required":["id"],"additionalProperties":false}`),
	}
}

func (BashOutput) NeedsApproval() bool { return false }

func (t BashOutput) Run(ctx context.Context, input json.RawMessage) (string, error) {
	var in outputInput
	if err := decode(input, &in); err != nil {
		return "", err
	}
	if in.WaitSeconds < 0 || in.WaitSeconds > int(maxTimeout/time.Second) {
		return "", fmt.Errorf("wait_seconds must be between 1 and %d", int(maxTimeout.Seconds()))
	}
	if in.WaitSeconds > 0 {
		if err := t.Jobs.wait(ctx, in.ID, time.Duration(in.WaitSeconds)*time.Second); err != nil {
			return "", err
		}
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
