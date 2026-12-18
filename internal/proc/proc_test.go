package proc

import (
	"slices"
	"testing"
)

func TestEnvDropsSecretsAndLetsExtraWin(t *testing.T) {
	t.Setenv("ANTHROPIC_API_KEY", "sk-leak")
	t.Setenv("PATH", "/usr/bin")
	env := Env("PATH=/custom", "TAVILY_API_KEY=tv")
	for _, kv := range env {
		if kv == "ANTHROPIC_API_KEY=sk-leak" {
			t.Error("secret passed to child")
		}
		if kv == "PATH=/usr/bin" {
			t.Error("extra PATH must replace ours")
		}
	}
	for _, want := range []string{"PATH=/custom", "TAVILY_API_KEY=tv", "NO_COLOR=1", "TERM=dumb"} {
		if !slices.Contains(env, want) {
			t.Errorf("env lacks %s: %v", want, env)
		}
	}
}
