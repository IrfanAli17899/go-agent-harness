package main

import (
	"bufio"
	"context"
	"flag"
	"fmt"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"time"

	"github.com/IrfanAli17899/go-agent-harness/internal/agent"
	"github.com/IrfanAli17899/go-agent-harness/internal/harness"
	"github.com/IrfanAli17899/go-agent-harness/internal/llm"
	"github.com/IrfanAli17899/go-agent-harness/internal/provider"
)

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
	})
	u.stopSpin()
	if err != nil {
		fail(err.Error())
	}
	defer a.Close()
	s := a.Session
	fmt.Fprintf(os.Stderr, "[agent] %s  tools: %s  root: %s\n", a.Model(), strings.Join(a.ToolNames(), ", "), a.Root())
	for _, st := range a.MCP() {
		if st.Err != nil {
			fmt.Fprintf(os.Stderr, "\033[33m[mcp] %s: %v\033[0m\n", st.Name, st.Err)
		} else {
			fmt.Fprintf(os.Stderr, "[mcp] %s: %d tools\n", st.Name, len(st.Tools))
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
		fmt.Fprintln(os.Stderr, "\n[exit] stopping processes started by tools")
		a.Close()
		os.Exit(130)
	}()
	for {
		fmt.Fprint(os.Stderr, "> ")
		if !scanner.Scan() {
			fmt.Fprintln(os.Stderr)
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
			fmt.Fprintln(os.Stderr, "[reset] history and totals cleared")
		default:
			runChat(ctx, s, line, u)
		}
	}

	if err := scanner.Err(); err != nil {
		fail("Scanning err: " + err.Error())
	}
}

// runModel shows the current model, or switches with "<model>", "<provider>" or "<provider>:<model>".
func runModel(a *agent.Agent, ref string) {
	if ref == "" {
		fmt.Fprintln(os.Stderr, "[model]", a.Model())
		return
	}
	changed, err := a.SwitchModel(ref)
	switch {
	case err != nil:
		fmt.Fprintln(os.Stderr, "[model] error:", err)
	case !changed:
		fmt.Fprintln(os.Stderr, "[model] already on", a.Model())
	default:
		fmt.Fprintln(os.Stderr, "[model] now", a.Model())
	}
}

func runChat(ctx context.Context, s *harness.Session, line string, u *ui) {
	res, err := s.Chat(ctx, line, u.events())
	u.stopSpin()
	u.endLine()
	fmt.Println()
	if err != nil {
		fmt.Fprintln(os.Stderr, "request error:", err)
		return
	}

	st := s.Stats()
	fmt.Fprintf(os.Stderr, "\n[turn %d] in %d  out %d  steps %d  tools %d  |  session: in %d  out %d  |  ctx %d/%d (%d%%)\n\n",
		st.Turns, res.Usage.InputTokens, res.Usage.OutputTokens, res.Steps, res.ToolCalls,
		st.TotalIn, st.TotalOut, st.CtxUsed, s.Config().CtxLimit, s.CtxPercent())

	switch {
	case res.StepLimit:
		fmt.Fprintln(os.Stderr, "warning: stopped after the model-call limit with tools still pending")
	case res.StopReason == llm.StopEndTurn:
	case res.StopReason == llm.StopMaxTokens:
		fmt.Fprintln(os.Stderr, "warning: answer cut off (hit max_tokens)")
	default:
		fmt.Fprintln(os.Stderr, "stop reason:", res.StopReason)
	}

	if res.Reply == "" && res.ToolCalls == 0 {
		fmt.Fprintln(os.Stderr, "empty reply, the model used all its tokens thinking; message not saved")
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
		fmt.Fprintln(os.Stderr, "usage: /count <text>")
		return
	}
	c, err := s.Count(ctx, text)
	if err != nil {
		fmt.Fprintln(os.Stderr, "count error:", err)
		return
	}
	fmt.Fprintf(os.Stderr, "[count] %d tokens (%s)\n", c.Tokens, c.Method)
}

func printCompacted(c harness.CompactResult) {
	if c.Truncated {
		fmt.Fprintln(os.Stderr, "[compact] warning: summary cut off (hit max_tokens)")
	}
	fmt.Fprintf(os.Stderr, "[compact] summarized %d messages, kept last %d\n", c.Summarized, c.Kept)
}

func printCompactSkipped(err error) {
	fmt.Fprintln(os.Stderr, "[compact] skipped:", err)
}

func fail(msg string) {
	fmt.Fprintln(os.Stderr, msg)
	os.Exit(1)
}

// ui renders one Chat turn: thinking dimmed on stderr, answer text on stdout, tool activity
// on stderr. It also asks the user to approve tools that change things.
type ui struct {
	in       *bufio.Scanner
	lastKind llm.Kind
	tty      bool          // stderr is a terminal: only then are spinners drawn
	spinStop chan struct{} // non-nil while a spinner runs
	spinDone chan struct{}
}

func newUI(in *bufio.Scanner) *ui {
	fi, err := os.Stderr.Stat()
	return &ui{in: in, tty: err == nil && fi.Mode()&os.ModeCharDevice != 0}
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
	u.spinStop, u.spinDone = stop, done
	start := time.Now()
	go func() {
		defer close(done)
		frames := []rune("⠋⠙⠹⠸⠼⠴⠦⠧⠇⠏")
		tick := time.NewTicker(100 * time.Millisecond)
		defer tick.Stop()
		for i := 0; ; i++ {
			fmt.Fprintf(os.Stderr, "\r\033[2m%c %s… %ds\033[0m\033[K", frames[i%len(frames)], label, int(time.Since(start).Seconds()))
			select {
			case <-stop:
				fmt.Fprint(os.Stderr, "\r\033[K")
				return
			case <-tick.C:
			}
		}
	}()
}

// stopSpin clears the spinner line; every printing method calls it first.
func (u *ui) stopSpin() {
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
			fmt.Fprint(os.Stderr, "\033[2mThinking: \033[0m")
		}
		u.lastKind = kind
	}

	switch kind {
	case llm.KindThinking:
		fmt.Fprint(os.Stderr, "\033[2m"+chunk+"\033[0m")
	case llm.KindText:
		fmt.Print(chunk)
	}
}

// endLine ends any streamed output so the next line starts clean.
func (u *ui) endLine() {
	if u.lastKind != llm.KindNone {
		fmt.Fprintln(os.Stderr)
		u.lastKind = llm.KindNone
	}
}

func (u *ui) toolCall(c harness.ToolCall) {
	u.stopSpin()
	u.endLine()
	if c.Preview == "" {
		fmt.Fprintf(os.Stderr, "\033[36m[tool] %s %s\033[0m\n", c.Name, short(string(c.Input), 200))
		return
	}
	fmt.Fprintf(os.Stderr, "\033[36m[tool] %s\033[0m\n", c.Name)
	for _, line := range strings.Split(c.Preview, "\n") {
		if strings.HasPrefix(line, "⚠") {
			fmt.Fprintf(os.Stderr, "    \033[1;31m%s\033[0m\n", line)
			continue
		}
		fmt.Fprintf(os.Stderr, "    %s\n", line)
	}
}

func (u *ui) toolResult(c harness.ToolCall, r harness.ToolResult) {
	u.stopSpin()
	if r.IsError {
		fmt.Fprintf(os.Stderr, "  \033[31m✗ %s: %s\033[0m\n", c.Name, short(r.Text, 200))
		return
	}
	line := short(r.Text, 100)
	if line != r.Text {
		line += fmt.Sprintf(" [%d bytes]", len(r.Text))
	}
	fmt.Fprintf(os.Stderr, "  ✓ %s: %s\n", c.Name, line)
}

func (u *ui) approve(c harness.ToolCall) bool {
	u.stopSpin()
	fmt.Fprintf(os.Stderr, "  allow %s? [y/N] ", c.Name)
	if !u.in.Scan() {
		return false
	}
	a := strings.ToLower(strings.TrimSpace(u.in.Text()))
	return a == "y" || a == "yes"
}

// short keeps the first line of s, cut to n bytes, for one-line terminal output.
func short(s string, n int) string {
	s, _, cut := strings.Cut(s, "\n")
	if len(s) > n {
		s, cut = s[:n], true
	}
	if cut {
		s += "…"
	}
	return s
}
