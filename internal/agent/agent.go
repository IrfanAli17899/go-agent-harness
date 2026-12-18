// Package agent assembles a ready-to-use harness.Session from plain options: provider,
// model, project root and tools. Every entry point (CLI, server, eval) starts here, so all
// of them get the same tools and guardrails and differ only in how they talk to the user.
package agent

import (
	"fmt"
	"os"
	"path/filepath"

	"github.com/IrfanAli17899/go-agent-harness/internal/harness"
	"github.com/IrfanAli17899/go-agent-harness/internal/llm"
	"github.com/IrfanAli17899/go-agent-harness/internal/provider"
	"github.com/IrfanAli17899/go-agent-harness/internal/tools"
)

type Options struct {
	Provider string // registry name; empty means provider.Default
	Model    string // empty means the provider's default model
	System   string
	Think    bool
	CtxLimit int
	Dir      string              // project root; tools cannot reach files outside it
	Getenv   func(string) string // where providers read keys; nil means os.Getenv
}

// Agent is a Session plus what it was built from: the provider's registry name, which
// Session does not know, and the project root the tools are confined to.
type Agent struct {
	Session  *harness.Session
	provider string
	root     *os.Root
	jobs     *tools.Jobs
	getenv   func(string) string
}

func New(o Options) (*Agent, error) {
	if o.Getenv == nil {
		o.Getenv = os.Getenv
	}
	if o.Provider == "" {
		o.Provider = provider.Default
	}
	p, model, err := resolve(o.Provider, o.Model, o.Getenv)
	if err != nil {
		return nil, err
	}
	dir, err := filepath.Abs(o.Dir)
	if err != nil {
		return nil, fmt.Errorf("project root: %w", err)
	}
	root, err := os.OpenRoot(dir)
	if err != nil {
		return nil, fmt.Errorf("project root: %w", err)
	}

	jobs := tools.NewJobs()
	s, err := harness.NewSession(p, harness.Config{
		Model:    model,
		System:   o.System,
		Think:    o.Think,
		CtxLimit: o.CtxLimit,
		Tools:    defaultTools(root, jobs),
	})
	if err != nil {
		root.Close()
		return nil, err
	}
	return &Agent{Session: s, provider: o.Provider, root: root, jobs: jobs, getenv: o.Getenv}, nil
}

func defaultTools(root *os.Root, jobs *tools.Jobs) []harness.Tool {
	return []harness.Tool{
		tools.ListDir{Root: root},
		tools.ReadFile{Root: root},
		tools.WriteFile{Root: root},
		tools.EditFile{Root: root},
		tools.Bash{Dir: root.Name(), Jobs: jobs},
		tools.BashOutput{Jobs: jobs},
		tools.BashKill{Jobs: jobs},
	}
}

// Close releases the project root. The Agent must not be used afterwards.
// Close stops every process the agent's tools started, then releases the project root.
// Entry points must call it, also on Ctrl-C, or background servers outlive the agent.
func (a *Agent) Close() error {
	a.jobs.Close()
	return a.root.Close()
}

// Model returns the current "provider:model".
func (a *Agent) Model() string { return a.provider + ":" + a.Session.Config().Model }

// Root returns the project root the tools are confined to.
func (a *Agent) Root() string { return a.root.Name() }

// ToolNames lists the tools the model can call, in the order they are offered.
func (a *Agent) ToolNames() []string {
	var names []string
	for _, t := range a.Session.Config().Tools {
		names = append(names, t.Spec().Name)
	}
	return names
}

// SwitchModel changes model or provider mid-conversation. ref is "<model>",
// "<provider>" or "<provider>:<model>" (see provider.ParseRef). changed is false when ref
// names what is already in use.
func (a *Agent) SwitchModel(ref string) (changed bool, err error) {
	name, model := provider.ParseRef(ref)
	if name == "" || name == a.provider {
		if model == "" || model == a.Session.Config().Model {
			return false, nil
		}
		return true, a.Session.SetModel(model)
	}

	p, m, err := resolve(name, model, a.getenv)
	if err != nil {
		return false, err
	}
	if err := a.Session.SetProvider(p, m); err != nil {
		return false, err
	}
	a.provider = name
	return true, nil
}

// resolve builds the named provider and fills in its default model when model is empty.
func resolve(name, model string, getenv func(string) string) (llm.Provider, string, error) {
	p, err := provider.New(name, getenv)
	if err != nil {
		return nil, "", err
	}
	if model == "" {
		model, err = provider.DefaultModel(name)
	}
	return p, model, err
}
