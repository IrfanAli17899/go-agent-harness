// Package provider is the registry of model backends. Every interface (CLI, server, eval)
// builds providers through it, so none of them hard-code a backend. To add one, implement
// llm.Provider in its own package and register it below.
package provider

import (
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/IrfanAli17899/go-agent-harness/internal/llm"
	"github.com/IrfanAli17899/go-agent-harness/internal/provider/anthropic"
)

// Default is the provider used when none is named.
const Default = "anthropic"

var ErrUnknown = errors.New("unknown provider")

type entry struct {
	fromEnv      func(getenv func(string) string) (llm.Provider, error)
	defaultModel string
	keys         []string // environment variables that hold its credentials
}

var registry = map[string]entry{
	"anthropic": {fromEnv: anthropic.FromEnv, defaultModel: anthropic.DefaultModel,
		keys: []string{"ANTHROPIC_API_KEY", "ANTHROPIC_AUTH_TOKEN"}},
}

// Names lists the registered providers in sorted order.
func Names() []string {
	names := make([]string, 0, len(registry))
	for n := range registry {
		names = append(names, n)
	}
	slices.Sort(names)
	return names
}

// KeyVars lists the environment variables that hold any provider's credentials. They belong
// to the harness, so nothing else it starts may be given them.
func KeyVars() []string {
	var vars []string
	for _, n := range Names() {
		vars = append(vars, registry[n].keys...)
	}
	return vars
}

// New builds the named provider, reading its credentials through getenv (usually os.Getenv).
func New(name string, getenv func(string) string) (llm.Provider, error) {
	e, err := lookup(name)
	if err != nil {
		return nil, err
	}
	return e.fromEnv(getenv)
}

// DefaultModel is the model the named provider uses when none is given.
func DefaultModel(name string) (string, error) {
	e, err := lookup(name)
	if err != nil {
		return "", err
	}
	return e.defaultModel, nil
}

// ParseRef splits a model reference into provider and model:
//
//	"anthropic:claude-opus-5-5" -> ("anthropic", "claude-opus-5-5")
//	"anthropic"                 -> ("anthropic", "")
//	"claude-opus-5-5"           -> ("", "claude-opus-5-5")
//	"qwen3:32b"                 -> ("", "qwen3:32b")
//
// A prefix counts as a provider only if it is registered, so model names that contain
// colons (common on Ollama) stay whole.
func ParseRef(ref string) (name, model string) {
	ref = strings.TrimSpace(ref)
	if _, ok := registry[ref]; ok {
		return ref, ""
	}
	if p, m, found := strings.Cut(ref, ":"); found {
		if _, ok := registry[p]; ok {
			return p, m
		}
	}
	return "", ref
}

func lookup(name string) (entry, error) {
	e, ok := registry[name]
	if !ok {
		return entry{}, fmt.Errorf("%w %q (available: %s)", ErrUnknown, name, strings.Join(Names(), ", "))
	}
	return e, nil
}
