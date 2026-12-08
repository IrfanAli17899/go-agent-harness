package main

import (
	"bufio"
	"flag"
	"fmt"
	"os"
	"strings"
)

func main() {
	model := flag.String("model", "claude-haiku-5-5", "<model-name>")
	system := flag.String("system", "", "<system-prompt>")
	think := flag.Bool("think", false, "stream the model's thinking to stderr (dimmed)")
	ctxLimit := flag.Int("ctx", 2000, "token budget for history before compaction (client-side)")
	flag.Parse()

	if *ctxLimit <= 0 {
		fmt.Fprintln(os.Stderr, "-ctx must be greater than 0")
		os.Exit(1)
	}

	key := strings.TrimSpace(os.Getenv("ANTHROPIC_API_KEY"))
	if key == "" {
		fmt.Fprintln(os.Stderr, "ANTHROPIC_API_KEY is not set (export it in your shell)")
		os.Exit(1)
	}

	base := strings.TrimSpace(os.Getenv("ANTHROPIC_BASE_URL"))
	if base == "" {
		base = "https://api.anthropic.com"
	}

	s := &Session{
		base:     strings.TrimRight(base, "/"),
		key:      key,
		model:    *model,
		system:   *system,
		think:    *think,
		ctxLimit: *ctxLimit,
	}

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
			s.count(strings.TrimSpace(arg))
		case "/compact":
			if err := s.compact(); err != nil {
				fmt.Fprintln(os.Stderr, "[compact] skipped:", err)
			}
		case "/reset":
			s.reset()
		default:
			s.chat(line)
		}
	}

	if err := scanner.Err(); err != nil {
		fmt.Fprintln(os.Stderr, "Scanning err:", err)
		os.Exit(1)
	}
}

// newPrinter returns an onDelta callback: thinking dimmed on stderr, text on stdout.
func newPrinter() func(Kind, string) {
	lastKind := KindNone
	return func(kind Kind, chunk string) {
		if kind != lastKind {
			if lastKind != KindNone {
				fmt.Fprintln(os.Stderr)
			}
			if kind == KindThinking {
				fmt.Fprint(os.Stderr, "\033[2mThinking: \033[0m")
			}
			lastKind = kind
		}

		switch kind {
		case KindThinking:
			fmt.Fprint(os.Stderr, "\033[2m"+chunk+"\033[0m")
		case KindText:
			fmt.Print(chunk)
		}
	}
}
