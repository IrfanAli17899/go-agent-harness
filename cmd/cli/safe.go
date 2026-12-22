package main

import (
	"fmt"
	"io"
	"os"
	"reflect"
	"strings"
	"unicode"
	"unicode/utf8"
)

// safe makes text from outside (the model, a file, a command, an MCP server) harmless to
// print. A terminal obeys control characters: they can move the cursor up and rewrite the
// line above "allow bash? [y/N]", hide text, or fill the clipboard. They are shown as
// escapes (\x1b) and not dropped, so an approval prompt shows that something odd is there.
// Newlines and tabs stay.
func safe(s string) string {
	var b strings.Builder
	for i := 0; i < len(s); {
		r, n := utf8.DecodeRuneInString(s[i:])
		switch {
		case r == utf8.RuneError && n == 1: // a stray byte; 0x9b alone starts an escape on some terminals
			fmt.Fprintf(&b, `\x%02x`, s[i])
		case r == '\n' || r == '\t' || !unicode.IsControl(r) && !invisible(r):
			b.WriteString(s[i : i+n])
		case r < 0x100:
			fmt.Fprintf(&b, `\x%02x`, r)
		default:
			fmt.Fprintf(&b, `\u{%x}`, r)
		}
		i += n
	}
	return b.String()
}

// invisible reports characters that reorder the text around them or hide in it, so a line
// reads differently from what it is. The joiners and direction marks that Arabic, Urdu
// and emoji really use are not included.
func invisible(r rune) bool {
	switch {
	case r >= 0x202a && r <= 0x202e, r >= 0x2066 && r <= 0x2069: // bidi overrides and isolates
		return true
	case r == 0x200b, r == 0x2060, r == 0xfeff, r == 0x2028, r == 0x2029: // zero-width, line separators
		return true
	}
	return r >= 0xe0000 && r <= 0xe007f // tag characters: invisible ASCII
}

// say prints to stderr. The format is ours and may hold colors; every argument that is
// text goes through safe. All terminal output but the answer itself is printed with it.
func say(format string, args ...any) { fsay(os.Stderr, format, args...) }

func fsay(w io.Writer, format string, args ...any) {
	for i, a := range args {
		switch v := a.(type) {
		case string:
			args[i] = safe(v)
		case error:
			args[i] = safe(v.Error())
		default:
			if rv := reflect.ValueOf(a); rv.Kind() == reflect.String { // such as llm.StopReason
				args[i] = safe(rv.String())
			}
		}
	}
	fmt.Fprintf(w, format, args...)
}

// oneLine is s for a place where a line break would let it pose as output of ours.
func oneLine(s string) string { return strings.ReplaceAll(s, "\n", `\n`) }
