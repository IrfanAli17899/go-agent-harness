package tools

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"time"

	"github.com/IrfanAli17899/go-agent-harness/internal/llm"
)

const (
	defaultTimeout = 30 * time.Second
	maxTimeout     = 10 * time.Minute
	outputHead     = maxOutput / 2 // bash keeps the start and the end of long output:
	outputTail     = maxOutput / 2 // test failures and errors are usually at the end
)

// safeEnv is the only environment a command gets. Everything else, API keys included,
// stays in the harness process: a command, or a prompt injection that wrote it, cannot
// read what it never received.
var safeEnv = []string{
	"PATH", "HOME", "USER", "LOGNAME", "SHELL", "LANG", "LC_ALL", "LC_CTYPE", "TMPDIR",
	"GOPATH", "GOROOT", "GOCACHE", "GOMODCACHE", "GOPROXY",
}

// Bash runs a shell command in Dir. It can do anything the user can, so every call needs
// approval. It is not a sandbox: Root confines the file tools, not this one.
type Bash struct {
	Dir     string
	Timeout time.Duration // used when the model sets none; zero means defaultTimeout
	Jobs    *Jobs         // tracks started processes and runs background ones; may be nil
}

type bashInput struct {
	Command        string `json:"command"`
	TimeoutSeconds int    `json:"timeout_seconds,omitempty"`
	Background     bool   `json:"background,omitempty"`
}

func (t Bash) Spec() llm.Tool {
	desc := "Run a bash command in the project root and return its combined output and exit code. " +
		"Commands get no input, so interactive prompts fail: pass flags such as --yes. Commands time out " +
		"after 30 seconds; set timeout_seconds (up to 600) for slow ones such as installs and builds. " +
		"Prefer read_file, list_dir and edit_file for files."
	props := `"command":{"type":"string","description":"The bash command to run."},` +
		`"timeout_seconds":{"type":"integer","minimum":1,"maximum":600,"description":"Seconds before the command is stopped. Default 30."}`
	if t.Jobs != nil {
		desc += " Decide for each command whether it finishes on its own. If it keeps running until " +
			"something stops it (it serves, listens, watches, or waits for events), set background to true: " +
			"it returns an id at once; read its output with bash_output and stop it with bash_kill. In the " +
			"foreground such a command blocks you until the timeout. Commands that finish run in the " +
			"foreground; give slow ones a larger timeout_seconds. A foreground command still running at its " +
			"timeout is moved to the background, not stopped."
		props += `,"background":{"type":"boolean","description":"Start the command and return at once, leaving it running."}`
	}
	return llm.Tool{
		Name:        "bash",
		Description: desc,
		InputSchema: json.RawMessage(`{"type":"object","properties":{` + props +
			`},"required":["command"],"additionalProperties":false}`),
	}
}

func (Bash) NeedsApproval() bool { return true }

func (Bash) Preview(input json.RawMessage) string {
	var in bashInput
	if decode(input, &in) != nil {
		return "invalid input"
	}
	out := "$ " + in.Command
	switch {
	case in.Background:
		out += "\n(keeps running in the background)"
	case in.TimeoutSeconds > 0:
		out += fmt.Sprintf("\n(timeout %ds)", in.TimeoutSeconds)
	}
	if r := risks(in.Command); len(r) > 0 {
		out += "\n⚠ " + strings.Join(r, "; ")
	}
	return out
}

// riskyPatterns flag commands worth a second look before approving. This is a hint against
// approving on autopilot, not a guard: a determined command (a script file, quoting tricks)
// gets past any pattern list, which is why every command still needs a yes.
var riskyPatterns = []struct {
	re   *regexp.Regexp
	note string
}{
	{regexp.MustCompile(`(^|[;&|(\s])(sudo|su|doas)\s`), "runs as root"},
	{regexp.MustCompile(`(^|[;&|(\s])(rm|rmdir|shred|unlink)\s|\s-delete\b|git\s+clean|git\s+reset\s+--hard|git\s+checkout\s+--\s`), "deletes files or discards changes"},
	{regexp.MustCompile(`\|\s*(sudo\s+)?(ba|z|da)?sh\b|(^|[;&|(\s])(eval|source|npx|bunx|uvx)\s|(^|[;&|(]\s*)\.\s|base64\s+(-d|-D|--decode)|(pnpm|yarn|npm)\s+(dlx|exec)\s|pipx\s+run\s`), "runs code it downloads, decodes, or builds"},
	{regexp.MustCompile(`(^|[;&|(\s])((npm|pnpm|yarn|bun)\s+(i|install|add|ci)|pip3?\s+install|(go|cargo|gem|brew)\s+install)\b`), "installs packages (their install scripts run)"},
	{regexp.MustCompile(`\b(curl|wget|nc|ncat|ssh|scp|rsync|ftp)\s|git\s+push`), "uses the network (can send data out)"},
	{regexp.MustCompile(`(^|[\s'"=:])(~|\$HOME|\$\{HOME\}|/(\s|$|\*)|/(Users|home|root|etc|usr|bin|sbin|var|System|Library|opt)\b)|(^|[\s'"=:/])\.\.(\s|$|/)`), "reaches outside the project"},
	{regexp.MustCompile(`(^|[;&|(\s])(dd|mkfs\S*|diskutil)\s|chmod\s+-R|chown\s+-R`), "changes disks or permissions"},
}

var wordSplit = regexp.MustCompile(`[\s;&|<>'"=()]+`)

// risks lists what a command may do that deserves attention, in a fixed order.
func risks(command string) []string {
	var out []string
	for _, p := range riskyPatterns {
		if p.re.MatchString(command) {
			out = append(out, p.note)
		}
	}
	for _, w := range wordSplit.Split(command, -1) {
		if secretName(filepath.Base(w)) || strings.Contains(w, ".ssh/") || strings.Contains(w, ".aws/") {
			out = append(out, "touches a secrets file")
			break
		}
	}
	return out
}

func (t Bash) Run(ctx context.Context, input json.RawMessage) (string, error) {
	var in bashInput
	if err := decode(input, &in); err != nil {
		return "", err
	}
	if strings.TrimSpace(in.Command) == "" {
		return "", errors.New("command is empty")
	}
	if in.TimeoutSeconds < 0 || time.Duration(in.TimeoutSeconds)*time.Second > maxTimeout {
		return "", fmt.Errorf("timeout_seconds must be between 1 and %d", int(maxTimeout.Seconds()))
	}
	if in.Background {
		if t.Jobs == nil {
			return "", errors.New("background commands are not available")
		}
		return t.Jobs.start(t.Dir, in.Command)
	}
	timeout := t.Timeout
	if in.TimeoutSeconds > 0 {
		timeout = time.Duration(in.TimeoutSeconds) * time.Second
	} else if timeout == 0 {
		timeout = defaultTimeout
	}
	jb, err := launch(t.Dir, in.Command)
	if err != nil {
		return "", err
	}
	defer t.Jobs.track(jb)()
	timer := time.NewTimer(timeout)
	defer timer.Stop()
	select {
	case <-jb.done:
	case <-ctx.Done():
		stop(jb)
		return "", ctx.Err()
	case <-timer.C:
		if report, ok := t.Jobs.promote(jb, timeout); ok {
			return report, nil
		}
		stop(jb)
		return "", fmt.Errorf("timed out after %s and was stopped; give slow commands a larger timeout_seconds, "+
			"and start commands that keep running with background: true\n%s", timeout, fullOutput(jb))
	}

	result := fullOutput(jb)
	var exit *exec.ExitError
	switch {
	case errors.As(jb.exitErr, &exit):
		return "", fmt.Errorf("exit code %d\n%s", exit.ExitCode(), result)
	case jb.exitErr != nil:
		return "", jb.exitErr
	}
	return "exit code 0\n" + result, nil
}

// filteredEnv also asks programs for plain output: no colors, no cursor tricks. The model
// reads the output as text, and escape codes only cost tokens and confuse it.
func filteredEnv() []string {
	env := []string{"TERM=dumb", "NO_COLOR=1"}
	for _, k := range safeEnv {
		if v, ok := os.LookupEnv(k); ok {
			env = append(env, k+"="+v)
		}
	}
	return env
}

// capped keeps the first outputHead and the last outputTail bytes written to it, so a
// noisy command cannot flood the context, and counts what it dropped.
type capped struct {
	head, tail []byte
	dropped    int
}

func (c *capped) Write(p []byte) (int, error) {
	n := len(p)
	if room := outputHead - len(c.head); room > 0 {
		take := min(room, len(p))
		c.head = append(c.head, p[:take]...)
		p = p[take:]
	}
	c.tail = append(c.tail, p...)
	if over := len(c.tail) - outputTail; over > 0 {
		c.dropped += over
		c.tail = c.tail[over:]
	}
	return n, nil
}

func (c *capped) String() string {
	if c.dropped == 0 {
		return string(c.head) + string(c.tail)
	}
	return fmt.Sprintf("%s\n[... %d bytes cut ...]\n%s", c.head, c.dropped, c.tail)
}
