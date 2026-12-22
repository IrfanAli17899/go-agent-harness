// Package agent assembles a ready-to-use harness.Session from plain options: provider,
// model, project root and tools. Every entry point (CLI, server, eval) starts here, so all
// of them get the same tools and guardrails and differ only in how they talk to the user.
package agent

import (
	"fmt"
	"os"
	"path/filepath"
	"sync"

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

	// ApproveMCP is asked before servers from the project's own .mcp.json are started,
	// unless this exact file was approved before: the folder may be a repository someone
	// else wrote, and starting a server runs a command. nil means no. A file named in MCP
	// is the user's own choice and is not asked about.
	ApproveMCP func(mcp.Config) bool
	TrustFile  string // where approvals are remembered; empty means mcp.DefaultTrustFile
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

	closeOnce sync.Once
	closeErr  error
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

	mcfg, approved, err := mcpConfig(o, dir, root)
	if err != nil {
		root.Close()
		return nil, err
	}

	jobs := tools.NewJobs()
	all := defaultTools(root, jobs)
	var clients []*mcp.Client
	var mtools []*mcp.Tool
	states := mcp.Skip(mcfg, mcp.ErrNotApproved)
	if approved {
		clients, mtools, states = mcp.Start(mcfg, mcp.Options{Dir: dir, Getenv: o.Getenv, Blocked: provider.KeyVars()})
	}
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

// mcpConfig loads the MCP config and settles whether its servers may start.
func mcpConfig(o Options, dir string, root *os.Root) (cfg mcp.Config, approved bool, err error) {
	if o.MCP != "" {
		if _, err := os.Stat(o.MCP); err != nil {
			return cfg, false, fmt.Errorf("mcp config: %w", err) // asked for by name, so it must exist
		}
		cfg, err = mcp.LoadConfig(o.MCP)
		return cfg, true, err
	}

	cfg, data, err := mcp.LoadProjectConfig(root) // optional: no file means no MCP servers
	if err != nil || len(cfg.Servers) == 0 {
		return cfg, false, err
	}
	if o.TrustFile == "" {
		o.TrustFile = mcp.DefaultTrustFile()
	}
	trust := mcp.Trust{File: o.TrustFile}
	if trust.Has(dir, data) {
		return cfg, true, nil
	}
	if o.ApproveMCP == nil || !o.ApproveMCP(cfg) {
		return cfg, false, nil
	}
	_ = trust.Add(dir, data) // if it cannot be remembered, the user is asked again next time
	return cfg, true, nil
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

// Close stops every process the agent's tools started, then releases the project root.
// Entry points must call it, also on Ctrl-C, or background servers outlive the agent.
// It may be called more than once and from any goroutine; the Agent must not be used after.
func (a *Agent) Close() error {
	a.closeOnce.Do(func() {
		a.jobs.Close()
		for _, c := range a.mcp {
			c.Close()
		}
		a.closeErr = a.root.Close()
	})
	return a.closeErr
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
