package main

import (
	"bufio"
	"context"
	"flag"
	"fmt"
	"os"
	"os/signal"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/IrfanAli17899/go-agent-harness/internal/agent"
	"github.com/IrfanAli17899/go-agent-harness/internal/harness"
	"github.com/IrfanAli17899/go-agent-harness/internal/llm"
	"github.com/IrfanAli17899/go-agent-harness/internal/mcp"
	"github.com/IrfanAli17899/go-agent-harness/internal/provider"
	"github.com/IrfanAli17899/go-agent-harness/internal/text"
)

const maxLine = 10 << 20 // one line of input, so a large paste fits

// main is the terminal UI: it reads input, calls the agent, and prints what comes back.
// Building the agent (provider, model, tools, root) is agent.New's job, not main's.
func main() {
	providerName := flag.String("provider", provider.Default, "model provider: "+strings.Join(provider.Names(), ", "))
	model := flag.String("model", "", "model name (default: the provider's default)")
	system := flag.String("system", "", "<system-prompt>")
	dir := flag.String("dir", ".", "project root for the file tools (bash is not confined to it)")
	think := flag.Bool("think", false, "stream the model's thinking to stderr (dimmed)")
	ctxLimit := flag.Int("ctx", 100000, "token budget for history before compaction (client-side)")
	mcpPath := flag.String("mcp", "", "MCP servers config (default: .mcp.json in -dir, if present)")
	flag.Parse()

	scanner := bufio.NewScanner(os.Stdin)
	scanner.Buffer(make([]byte, 64<<10), maxLine)
	u := newUI(scanner)
	u.working("starting") // MCP servers may take a while: npx can download on first use
	a, err := agent.New(agent.Options{
		Provider: *providerName,
		Model:    *model,
		System:   *system,
		Think:    *think,
		CtxLimit: *ctxLimit,
		Dir:      *dir,
		MCP:      *mcpPath,

		ApproveMCP: u.approveMCP,
	})
	u.stopSpin()
	if err != nil {
		fail(err.Error())
	}
	defer a.Close()
	s := a.Session
	say("[agent] %s  tools: %s  root: %s\n", a.Model(), strings.Join(a.ToolNames(), ", "), a.Root())
	for _, st := range a.MCP() {
		if st.Err != nil {
			say("\033[33m[mcp] %s: %s\033[0m\n", oneLine(st.Name), strings.ReplaceAll(st.Err.Error(), "\n", "\n    "))
		} else {
			say("[mcp] %s: %d tools\n", oneLine(st.Name), len(st.Tools))
		}
	}

	ctx := context.Background()

	// Ctrl-C ends the program, so stop what the tools started first: their processes run in
	// their own process groups and would not get the terminal's signal.
	sig := make(chan os.Signal, 1)
	signal.Notify(sig, os.Interrupt, syscall.SIGTERM)
	go func() {
		<-sig
		u.stopSpin()
		say("\n[exit] stopping processes started by tools\n")
		a.Close()
		os.Exit(130)
	}()
	for {
		say("> ")
		if !scanner.Scan() {
			say("\n")
			break
		}

		line := strings.TrimSpace(scanner.Text())
		if line == "" {
			continue
		}
		if line == "exit" {
			break
		}

		cmd, arg, _ := strings.Cut(line, " ")
		switch cmd {
		case "/count":
			runCount(ctx, s, strings.TrimSpace(arg))
		case "/compact":
			u.working("compacting")
			c, err := s.Compact(ctx)
			u.stopSpin()
			if err != nil {
				printCompactSkipped(err)
			} else {
				printCompacted(c)
			}
		case "/model":
			runModel(a, strings.TrimSpace(arg))
		case "/reset":
			s.Reset()
			say("[reset] history and totals cleared\n")
		default:
			runChat(ctx, s, line, u)
		}
	}

	if err := scanner.Err(); err != nil {
		a.Close() // os.Exit skips the defer, and background processes must not be left running
		fail("Scanning err: " + err.Error())
	}
}

// runModel shows the current model, or switches with "<model>", "<provider>" or "<provider>:<model>".
func runModel(a *agent.Agent, ref string) {
	if ref == "" {
		say("[model] %v\n", a.Model())
		return
	}
	changed, err := a.SwitchModel(ref)
	switch {
	case err != nil:
		say("[model] error: %v\n", err)
	case !changed:
		say("[model] already on %v\n", a.Model())
	default:
		say("[model] now %v\n", a.Model())
	}
}

func runChat(ctx context.Context, s *harness.Session, line string, u *ui) {
	res, err := s.Chat(ctx, line, u.events())
	u.stopSpin()
	u.endLine()
	fmt.Println()
	if err != nil {
		say("request error: %v\n", err)
		return
	}

	st := s.Stats()
	say("\n[turn %d] in %d  out %d  steps %d  tools %d  |  session: in %d  out %d  |  ctx %d/%d (%d%%)\n\n",
		st.Turns, res.Usage.InputTokens, res.Usage.OutputTokens, res.Steps, res.ToolCalls,
		st.TotalIn, st.TotalOut, st.CtxUsed, s.Config().CtxLimit, s.CtxPercent())

	switch {
	case res.StepLimit:
		say("warning: stopped after the model-call limit with tools still pending\n")
	case res.StopReason == llm.StopEndTurn:
	case res.StopReason == llm.StopMaxTokens:
		say("warning: answer cut off (hit max_tokens)\n")
	default:
		say("stop reason: %v\n", res.StopReason)
	}

	if res.Reply == "" && res.ToolCalls == 0 {
		say("empty reply, the model used all its tokens thinking; message not saved\n")
		return
	}
	if res.CompactErr != nil {
		printCompactSkipped(res.CompactErr)
	} else if res.Compacted != nil {
		printCompacted(*res.Compacted)
	}
}

func runCount(ctx context.Context, s *harness.Session, text string) {
	if text == "" {
		say("usage: /count <text>\n")
		return
	}
	c, err := s.Count(ctx, text)
	if err != nil {
		say("count error: %v\n", err)
		return
	}
	say("[count] %d tokens (%s)\n", c.Tokens, c.Method)
}

func printCompacted(c harness.CompactResult) {
	if c.Truncated {
		say("[compact] warning: summary cut off (hit max_tokens)\n")
	}
	say("[compact] summarized %d messages, kept last %d\n", c.Summarized, c.Kept)
}

func printCompactSkipped(err error) {
	say("[compact] skipped: %v\n", err)
}

func fail(msg string) {
	say("%s\n", msg)
	os.Exit(1)
}

// ui renders one Chat turn: thinking dimmed on stderr, answer text on stdout, tool activity
// on stderr. It also asks the user to approve tools that change things.
type ui struct {
	in       *bufio.Scanner
	lastKind llm.Kind
	tty      bool // stderr is a terminal: only then are spinners drawn
	inTTY    bool // stdin is a terminal: someone is there to answer

	spinMu   sync.Mutex    // the Ctrl-C handler stops the spinner from its own goroutine
	spinStop chan struct{} // non-nil while a spinner runs
	spinDone chan struct{}
}

func newUI(in *bufio.Scanner) *ui {
	return &ui{in: in, tty: isTTY(os.Stderr), inTTY: isTTY(os.Stdin)}
}

func isTTY(f *os.File) bool {
	fi, err := f.Stat()
	return err == nil && fi.Mode()&os.ModeCharDevice != 0
}

// working shows a spinner with the elapsed time until the next output, so a slow model or
// a long command never looks like a hang.
func (u *ui) working(label string) {
	u.stopSpin()
	u.endLine()
	if !u.tty {
		return
	}
	stop, done := make(chan struct{}), make(chan struct{})
	u.spinMu.Lock()
	u.spinStop, u.spinDone = stop, done
	u.spinMu.Unlock()
	start := time.Now()
	go func() {
		defer close(done)
		frames := []rune("⠋⠙⠹⠸⠼⠴⠦⠧⠇⠏")
		tick := time.NewTicker(100 * time.Millisecond)
		defer tick.Stop()
		for i := 0; ; i++ {
			say("\r\033[2m%c %s… %ds\033[0m\033[K", frames[i%len(frames)], label, int(time.Since(start).Seconds()))
			select {
			case <-stop:
				say("\r\033[K")
				return
			case <-tick.C:
			}
		}
	}()
}

// stopSpin clears the spinner line; every printing method calls it first.
func (u *ui) stopSpin() {
	u.spinMu.Lock()
	defer u.spinMu.Unlock()
	if u.spinStop == nil {
		return
	}
	close(u.spinStop)
	<-u.spinDone
	u.spinStop = nil
}

func (u *ui) events() harness.Events {
	return harness.Events{Delta: u.delta, ToolCall: u.toolCall, ToolResult: u.toolResult, Approve: u.approve, Working: u.working}
}

func (u *ui) delta(kind llm.Kind, chunk string) {
	u.stopSpin()
	if kind != u.lastKind {
		u.endLine()
		if kind == llm.KindThinking {
			say("\033[2mThinking: \033[0m")
		}
		u.lastKind = kind
	}

	switch kind {
	case llm.KindThinking:
		say("\033[2m%s\033[0m", chunk)
	case llm.KindText:
		fmt.Print(safe(chunk))
	}
}

// endLine ends any streamed output so the next line starts clean.
func (u *ui) endLine() {
	if u.lastKind != llm.KindNone {
		say("\n")
		u.lastKind = llm.KindNone
	}
}

func (u *ui) toolCall(c harness.ToolCall) {
	u.stopSpin()
	u.endLine()
	if c.Preview == "" {
		say("\033[36m[tool] %s %s\033[0m\n", oneLine(c.Name), text.Line(string(c.Input), 200))
		return
	}
	say("\033[36m[tool] %s\033[0m\n", oneLine(c.Name))
	printPreview(c.Preview)
}

func printPreview(preview string) {
	for _, line := range strings.Split(preview, "\n") {
		if strings.HasPrefix(line, "⚠") {
			say("    \033[1;31m%s\033[0m\n", line)
			continue
		}
		say("    %s\n", line)
	}
}

func (u *ui) toolResult(c harness.ToolCall, r harness.ToolResult) {
	u.stopSpin()
	if r.IsError {
		say("  \033[31m✗ %s: %s\033[0m\n", oneLine(c.Name), text.Line(r.Text, 200))
		return
	}
	line := text.Line(r.Text, 100)
	if line != r.Text {
		line += fmt.Sprintf(" [%d bytes]", len(r.Text))
	}
	say("  ✓ %s: %s\n", oneLine(c.Name), line)
}

// approve asks before a tool runs. When the preview left something out, v shows it all.
func (u *ui) approve(c harness.ToolCall) bool {
	u.stopSpin()
	for {
		choices := "[y/N]"
		if c.Full != "" {
			choices = "[y/N/v = view full]"
		}
		say("  allow %s? %s ", oneLine(c.Name), choices)
		switch u.answer() {
		case "y", "yes":
			return true
		case "v", "view":
			if c.Full != "" {
				printPreview(c.Full)
				continue
			}
		}
		return false
	}
}

// approveMCP asks before the project's own MCP servers are started. When input is piped in
// there is nobody to ask, and the first line is the task, not an answer.
func (u *ui) approveMCP(cfg mcp.Config) bool {
	u.stopSpin()
	if !u.inTTY {
		say("[mcp] input is not a terminal, so nobody can approve %s; to start its servers, name the file with -mcp\n", mcp.ProjectFile)
		return false
	}
	say("\033[1;33m[mcp] this project wants to start MCP servers. They run on your computer, as you:\033[0m\n")
	printPreview(cfg.Describe())
	say("  start them? [y/N] (yes is remembered until %s changes) ", mcp.ProjectFile)
	a := u.answer()
	u.working("starting")
	return a == "y" || a == "yes"
}

// answer reads one line; the end of input is an empty answer.
func (u *ui) answer() string {
	if !u.in.Scan() {
		return ""
	}
	return strings.ToLower(strings.TrimSpace(u.in.Text()))
}
