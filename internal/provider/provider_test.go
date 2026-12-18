package provider

import (
	"errors"
	"strings"
	"testing"
)

func env(vars map[string]string) func(string) string {
	return func(k string) string { return vars[k] }
}

func TestNewAnthropic(t *testing.T) {
	if _, err := New("anthropic", env(map[string]string{"ANTHROPIC_API_KEY": "k"})); err != nil {
		t.Fatal(err)
	}
	if _, err := New("anthropic", env(nil)); err == nil || !strings.Contains(err.Error(), "ANTHROPIC_API_KEY") {
		t.Fatalf("err = %v, want missing-key error", err)
	}
}

func TestNewUnknownListsAvailable(t *testing.T) {
	_, err := New("nope", env(nil))
	if !errors.Is(err, ErrUnknown) || !strings.Contains(err.Error(), "anthropic") {
		t.Fatalf("err = %v, want ErrUnknown listing anthropic", err)
	}
}

func TestDefaultIsRegisteredAndHasAModel(t *testing.T) {
	m, err := DefaultModel(Default)
	if err != nil || m == "" {
		t.Fatalf("DefaultModel(%q) = %q, %v", Default, m, err)
	}
}

func TestParseRef(t *testing.T) {
	cases := []struct{ ref, name, model string }{
		{"anthropic:claude-opus-5-5", "anthropic", "claude-opus-5-5"},
		{"anthropic", "anthropic", ""},
		{"claude-opus-5-5", "", "claude-opus-5-5"},
		{"qwen3:32b", "", "qwen3:32b"}, // Ollama model names contain colons
		{"  anthropic:claude-haiku-5-5 ", "anthropic", "claude-haiku-5-5"},
	}
	for _, c := range cases {
		if name, model := ParseRef(c.ref); name != c.name || model != c.model {
			t.Errorf("ParseRef(%q) = (%q, %q), want (%q, %q)", c.ref, name, model, c.name, c.model)
		}
	}
}
