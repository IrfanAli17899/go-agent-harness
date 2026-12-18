// Package proc starts child processes the way the agent's tools need them: in their own
// process group, so a whole tree can be stopped at once, and with an environment that
// holds no secrets. bash commands and local MCP servers both start this way.
package proc

import (
	"os"
	"strings"
)

// safeEnv is all a child gets from our environment. Everything else, API keys included,
// stays in the harness: a child cannot leak what it never received.
var safeEnv = []string{
	"PATH", "HOME", "USER", "LOGNAME", "SHELL", "LANG", "LC_ALL", "LC_CTYPE", "TMPDIR",
	"GOPATH", "GOROOT", "GOCACHE", "GOMODCACHE", "GOPROXY",
}

// Env returns a child's environment: the safe allowlist, a request for plain output (the
// model reads it as text; colors and cursor tricks only cost tokens), then extra
// "KEY=value" pairs, which win over everything before them.
func Env(extra ...string) []string {
	env := []string{"TERM=dumb", "NO_COLOR=1"}
	for _, k := range safeEnv {
		if v, ok := os.LookupEnv(k); ok {
			env = append(env, k+"="+v)
		}
	}
	for _, kv := range extra {
		k, _, _ := strings.Cut(kv, "=")
		env = slicesDeleteKey(env, k)
		env = append(env, kv)
	}
	return env
}

func slicesDeleteKey(env []string, key string) []string {
	out := env[:0]
	for _, kv := range env {
		if k, _, _ := strings.Cut(kv, "="); k != key {
			out = append(out, kv)
		}
	}
	return out
}
