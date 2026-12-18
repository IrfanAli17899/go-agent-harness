package main

import (
	"bufio"
	"context"
	"flag"
	"fmt"
	"os"
	"strings"

	"github.com/IrfanAli17899/go-agent-harness/internal/harness"
	"github.com/IrfanAli17899/go-agent-harness/internal/llm"
	"github.com/IrfanAli17899/go-agent-harness/internal/provider"
)

// main is the terminal UI: it reads input, calls the Session, and prints what comes back.
func main() {
	providerName := flag.String("provider", provider.Default, "model provider: "+strings.Join(provider.Names(), ", "))
	model := flag.String("model", "", "model name (default: the provider's default)")
	system := flag.String("system", "", "<system-prompt>")
	think := flag.Bool("think", false, "stream the model's thinking to stderr (dimmed)")
	ctxLimit := flag.Int("ctx", 2000, "token budget for history before compaction (client-side)")
	flag.Parse()

	p, m, err := resolve(*providerName, *model)
	if err != nil {
		fail(err.Error())
	}
	s, err := harness.NewSession(p, harness.Config{
		Model:    m,
		System:   *system,
		Think:    *think,
		CtxLimit: *ctxLimit,
	})
	if err != nil {
		fail("invalid config: " + err.Error())
	}
	current := *providerName

	ctx := context.Background()
	scanner := bufio.NewScanner(os.Stdin)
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
			c, err := s.Compact(ctx)
			if err != nil {
				printCompactSkipped(err)
			} else {
				printCompacted(c)
			}
		case "/model":
			current = runModel(s, current, strings.TrimSpace(arg))
		case "/reset":
			s.Reset()
			fmt.Fprintln(os.Stderr, "[reset] history and totals cleared")
		default:
			runChat(ctx, s, line)
		}
	}

	if err := scanner.Err(); err != nil {
		fail("Scanning err: " + err.Error())
	}
}

// resolve builds the named provider and fills in its default model when model is empty.
func resolve(name, model string) (llm.Provider, string, error) {
	p, err := provider.New(name, os.Getenv)
	if err != nil {
		return nil, "", err
	}
	if model == "" {
		model, err = provider.DefaultModel(name)
	}
	return p, model, err
}

// runModel handles "/model", "/model <model>", "/model <provider>" and "/model <provider>:<model>".
// It returns the provider name in use afterwards.
func runModel(s *harness.Session, current, ref string) string {
	if ref == "" {
		fmt.Fprintf(os.Stderr, "[model] %s:%s\n", current, s.Config().Model)
		return current
	}

	name, model := provider.ParseRef(ref)
	if name == "" || name == current {
		if model == "" {
			fmt.Fprintf(os.Stderr, "[model] already on %s:%s\n", current, s.Config().Model)
			return current
		}
		if err := s.SetModel(model); err != nil {
			fmt.Fprintln(os.Stderr, "[model] error:", err)
			return current
		}
	} else {
		p, m, err := resolve(name, model)
		if err == nil {
			err = s.SetProvider(p, m)
		}
		if err != nil {
			fmt.Fprintln(os.Stderr, "[model] error:", err)
			return current
		}
		current = name
	}
	fmt.Fprintf(os.Stderr, "[model] now %s:%s\n", current, s.Config().Model)
	return current
}

func runChat(ctx context.Context, s *harness.Session, line string) {
	res, err := s.Chat(ctx, line, newPrinter())
	fmt.Println()
	if err != nil {
		fmt.Fprintln(os.Stderr, "request error:", err)
		return
	}

	st := s.Stats()
	fmt.Fprintf(os.Stderr, "\n[turn %d] in %d  out %d  |  session: in %d  out %d  |  ctx %d/%d (%d%%)\n\n",
		st.Turns, res.Usage.InputTokens, res.Usage.OutputTokens, st.TotalIn, st.TotalOut,
		st.CtxUsed, s.Config().CtxLimit, s.CtxPercent())

	switch res.StopReason {
	case llm.StopEndTurn:
	case llm.StopMaxTokens:
		fmt.Fprintln(os.Stderr, "warning: answer cut off (hit max_tokens)")
	default:
		fmt.Fprintln(os.Stderr, "stop reason:", res.StopReason)
	}

	if res.Reply == "" {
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

// newPrinter returns an onDelta callback: thinking dimmed on stderr, text on stdout.
func newPrinter() func(llm.Kind, string) {
	lastKind := llm.KindNone
	return func(kind llm.Kind, chunk string) {
		if kind != lastKind {
			if lastKind != llm.KindNone {
				fmt.Fprintln(os.Stderr)
			}
			if kind == llm.KindThinking {
				fmt.Fprint(os.Stderr, "\033[2mThinking: \033[0m")
			}
			lastKind = kind
		}

		switch kind {
		case llm.KindThinking:
			fmt.Fprint(os.Stderr, "\033[2m"+chunk+"\033[0m")
		case llm.KindText:
			fmt.Print(chunk)
		}
	}
}
