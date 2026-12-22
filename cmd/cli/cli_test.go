package main

import (
	"bufio"
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"github.com/IrfanAli17899/go-agent-harness/internal/harness"
	"github.com/IrfanAli17899/go-agent-harness/internal/llm"
)

func TestSafeShowsControlCharacters(t *testing.T) {
	for in, want := range map[string]string{
		"plain\n\ttext":               "plain\n\ttext",
		"\x1b[2A\x1b[2Kallow":         `\x1b[2A\x1b[2Kallow`,
		"\x1b]52;c;cm0=\x07":          `\x1b]52;c;cm0=\x07`,
		"rm -rf /\recho hi      ":     `rm -rf /\x0decho hi      `,
		"c1 \u009b2J raw \x9b2J":      `c1 \x9b2J raw \x9b2J`,
		"a\u202egnp.exe\u200bz":       `a\u{202e}gnp.exe\u{200b}z`,
		"شعور می\u200cخواهم 👩\u200d💻": "شعور می\u200cخواهم 👩\u200d💻", // real text keeps its joiners
	} {
		if got := safe(in); got != want {
			t.Errorf("safe(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestSayCleansEveryKindOfText(t *testing.T) {
	var b strings.Builder
	fsay(&b, "\033[2m%s %v %v %d\033[0m", "a\x1b", errors.New("b\x1b"), llm.StopReason("c\x1b"), 4)
	if want := "\033[2ma\\x1b b\\x1b c\\x1b 4\033[0m"; b.String() != want {
		t.Errorf("got %q, want %q", b.String(), want)
	}
}

func TestApproveAnswers(t *testing.T) {
	call := harness.ToolCall{Name: "write_file", Input: json.RawMessage(`{}`), Preview: "short", Full: "all of it"}
	for in, want := range map[string]bool{"y\n": true, "YES\n": true, "\n": false, "n\n": false, "": false, "v\ny\n": true, "v\nv\nn\n": false, "v\n": false} {
		if got := newUI(bufio.NewScanner(strings.NewReader(in))).approve(call); got != want {
			t.Errorf("%q: %v, want %v", in, got, want)
		}
	}
	call.Full = "" // nothing was left out, so v is not an answer
	if newUI(bufio.NewScanner(strings.NewReader("v\ny\n"))).approve(call) {
		t.Error("v without a full view must count as no")
	}
}
