// Package text cuts strings by byte budget without splitting a UTF-8 character in half.
package text

import (
	"strings"
	"unicode/utf8"
)

// Head returns at most the first n bytes of s, ending on a character boundary.
func Head(s string, n int) string {
	if len(s) <= n {
		return s
	}
	for i := n; i >= 0 && i > n-utf8.UTFMax; i-- {
		if utf8.RuneStart(s[i]) {
			return s[:i]
		}
	}
	return s[:n] // not UTF-8 text: any cut is as good as another
}

// Tail returns s without the partial character it may start with, for text whose front
// was dropped at an arbitrary byte.
func Tail(s string) string {
	for i := 0; i < len(s) && i < utf8.UTFMax; i++ {
		if utf8.RuneStart(s[i]) {
			return s[i:]
		}
	}
	return s
}

// Line keeps the first line of s, cut to n bytes, with "…" when anything was left out.
func Line(s string, n int) string {
	line, _, more := strings.Cut(s, "\n")
	if short := Head(line, n); more || short != line {
		return short + "…"
	}
	return line
}
