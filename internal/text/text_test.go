package text

import (
	"strings"
	"testing"
	"unicode/utf8"
)

func TestCutsNeverSplitACharacter(t *testing.T) {
	s := "شعور €😀 done"
	for n := range len(s) + 2 {
		head := Head(s, n)
		if len(head) > n || !strings.HasPrefix(s, head) || !utf8.ValidString(head) || (n < len(s) && n-len(head) > 3) {
			t.Errorf("Head(%d) = %q", n, head)
		}
		if n <= len(s) {
			if tail := Tail(s[n:]); !strings.HasSuffix(s, tail) || !utf8.ValidString(tail) {
				t.Errorf("Tail from %d = %q", n, tail)
			}
		}
	}
	if got := Head("\x80\x80\x80\x80\x80\x80", 5); len(got) != 5 {
		t.Errorf("binary data: %d bytes, want 5", len(got))
	}
}

func TestLine(t *testing.T) {
	for in, want := range map[string]string{"abc": "abc", "abcdef": "abcd…", "ab\ncd": "ab…", "": ""} {
		if got := Line(in, 4); got != want {
			t.Errorf("Line(%q) = %q, want %q", in, got, want)
		}
	}
}
