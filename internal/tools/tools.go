// Package tools holds the tools the agent can call. Every tool works inside one root
// directory opened with os.Root, so "../", absolute paths and symlinks cannot escape it.
package tools

import (
	"bytes"
	"encoding/json"
	"fmt"
	"regexp"
	"strings"

	"github.com/IrfanAli17899/go-agent-harness/internal/text"
)

// maxOutput caps what one tool call returns to the model, so a big file cannot flood the context.
const maxOutput = 10_000

func truncate(s string) string {
	if len(s) <= maxOutput {
		return s
	}
	return text.Head(s, maxOutput) + fmt.Sprintf("\n[truncated: showing %d of %d bytes]", maxOutput, len(s))
}

// decode parses a tool's JSON input into v. Unknown fields are an error, so a model that
// guesses the wrong argument name is told so instead of silently getting defaults.
func decode(input json.RawMessage, v any) error {
	d := json.NewDecoder(bytes.NewReader(input))
	d.DisallowUnknownFields()
	if err := d.Decode(v); err != nil {
		return fmt.Errorf("invalid input: %w", err)
	}
	return nil
}

// ansi matches terminal escape sequences: colors, cursor moves, line clears, titles.
var ansi = regexp.MustCompile(`\x1b(\[[0-9;?]*[ -/]*[@-~]|\][^\x07\x1b]*(\x07|\x1b\\)|[@-Z\\-_])`)

// askedQuestion matches a last line that is an unanswered prompt: "Project name? › my-app",
// "Continue? [y/N]", "Password:".
var askedQuestion = regexp.MustCompile(`(?i)(\?\s*(›.*)?|\[y/n\]|\(y/n\)|password:)\s*$`)

// annotate turns raw command output into what the model should read: escape codes removed,
// progress redraws (\r) collapsed to their final state, and a note when the command
// stopped at a question it could never get an answer to.
func annotate(s string) string {
	s = ansi.ReplaceAllString(s, "")
	lines := strings.Split(s, "\n")
	for i, l := range lines {
		l = strings.TrimRight(l, "\r")
		if j := strings.LastIndex(l, "\r"); j >= 0 {
			l = l[j+1:]
		}
		lines[i] = l
	}
	s = strings.TrimRight(strings.Join(lines, "\n"), "\n ")
	if s == "" {
		return "(no output)"
	}
	if askedQuestion.MatchString(s[strings.LastIndex(s, "\n")+1:]) {
		s += "\n[the command stopped at a question and got no answer: commands get no input. " +
			"Give the answer as arguments or flags (a name, --yes, a default), then run it again.]"
	}
	return s
}
