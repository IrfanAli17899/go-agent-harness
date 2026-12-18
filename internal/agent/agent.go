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
	"github.com/IrfanAli17899/go-agent-harness/internal/mcp"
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
	MCP      string              // MCP config file; empty means .mcp.json in Dir (optional)
}

// Agent is a Session plus what it was built from: the provider's registry name, which
// Session does not know, and the project root the tools are confined to.
type Agent struct {
	Session  *harness.Session
	provider string
	root     *os.Root
	jobs     *tools.Jobs
	mcp      []*mcp.Client
	mcpState []mcp.Status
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

	if o.MCP == "" {
		o.MCP = filepath.Join(dir, ".mcp.json") // optional: no file means no MCP servers
	} else if _, err := os.Stat(o.MCP); err != nil {
		root.Close()
		return nil, fmt.Errorf("mcp config: %w", err) // asked for by name, so it must exist
	}
	mcfg, err := mcp.LoadConfig(o.MCP)
	if err != nil {
		root.Close()
		return nil, err
	}

	jobs := tools.NewJobs()
	all := defaultTools(root, jobs)
	clients, mtools, states := mcp.Start(mcfg, mcp.Options{Dir: dir, Getenv: o.Getenv})
	for _, t := range mtools {
		all = append(all, t)
	}
	a := &Agent{provider: o.Provider, root: root, jobs: jobs, mcp: clients, mcpState: states, getenv: o.Getenv}

	a.Session, err = harness.NewSession(p, harness.Config{
		Model:    model,
		System:   o.System,
		Think:    o.Think,
		CtxLimit: o.CtxLimit,
		Tools:    all,
	})
	if err != nil {
		a.Close()
		return nil, err
	}
	return a, nil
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
	for _, c := range a.mcp {
		c.Close()
	}
	return a.root.Close()
}

// MCP reports each configured MCP server: its tools, or why it was skipped.
func (a *Agent) MCP() []mcp.Status { return a.mcpState }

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
