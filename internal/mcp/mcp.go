package mcp

import (
	"context"
	"errors"
	"fmt"
	"os"
	"slices"
	"strings"
	"sync"
	"time"
)

// Status says how starting one configured server went, for the user to see.
type Status struct {
	Name  string
	Tools []string // tool names as offered to the model
	Err   error    // why the server was skipped; nil if it is connected
}

// Options for Start.
type Options struct {
	Dir     string              // working directory for local servers
	Getenv  func(string) string // fills ${NAME} references; nil means os.Getenv
	Blocked []string            // variables no server may be given: the harness's own keys
	Timeout time.Duration       // per server, for connecting and listing; zero means 60s
}

// ErrNotApproved is the Status of a server the user did not agree to start.
var ErrNotApproved = errors.New("not started: you have not approved this project's " + ProjectFile)

// Skip reports every server in cfg as left out because of err.
func Skip(cfg Config, err error) []Status {
	var st []Status
	for _, n := range cfg.Names() {
		st = append(st, Status{Name: n, Err: err})
	}
	return st
}

// Start connects to every server in cfg at once. A server that is missing a key, fails to
// start, or does not answer is reported in its Status and left out: it never blocks the
// agent or the other servers. Close the returned clients on exit.
func Start(cfg Config, o Options) ([]*Client, []*Tool, []Status) {
	if o.Getenv == nil {
		o.Getenv = os.Getenv
	}
	if o.Timeout == 0 {
		o.Timeout = 60 * time.Second
	}
	names := cfg.Names()
	type result struct {
		c     *Client
		infos []ToolInfo
		err   error
	}
	results := make([]result, len(names))
	var wg sync.WaitGroup
	for i, name := range names {
		wg.Add(1)
		go func() {
			defer wg.Done()
			c, infos, err := startOne(name, cfg.Servers[name], o)
			results[i] = result{c, infos, err}
		}()
	}
	wg.Wait()

	var clients []*Client
	var tools []*Tool
	statuses := make([]Status, len(names))
	taken := map[string]bool{}
	for i, r := range results {
		statuses[i] = Status{Name: names[i], Err: r.err}
		if r.err != nil {
			continue
		}
		clients = append(clients, r.c)
		for _, info := range r.infos {
			// Two names can become the same once made safe ("a.b" and "a_b"). The later one
			// gets a hash; a server that lists the same tool twice gets it once.
			name := toolName(names[i], info.Name)
			if taken[name] {
				name = hashedName(names[i], info.Name)
			}
			if taken[name] {
				continue
			}
			taken[name] = true
			t := &Tool{c: r.c, name: name, info: info}
			tools = append(tools, t)
			statuses[i].Tools = append(statuses[i].Tools, t.name)
		}
	}
	return clients, tools, statuses
}

func startOne(name string, s Server, o Options) (*Client, []ToolInfo, error) {
	for _, v := range s.vars() {
		if slices.ContainsFunc(o.Blocked, func(b string) bool { return strings.EqualFold(b, v) }) {
			return nil, nil, fmt.Errorf("refused: it asks for ${%s}, the harness's own key; if the server really needs one, export it under another name", v)
		}
	}
	s, missing := s.expand(o.Getenv)
	if len(missing) > 0 {
		return nil, nil, fmt.Errorf("skipped: %s not set", joinNames(missing))
	}
	kind, err := s.transport()
	if err != nil {
		return nil, nil, err
	}
	var t Transport
	if kind == "stdio" {
		if t, err = startStdio(s, o.Dir); err != nil {
			return nil, nil, err
		}
	} else {
		if t, err = newHTTP(s); err != nil {
			return nil, nil, err
		}
	}

	ctx, cancel := context.WithTimeout(context.Background(), o.Timeout)
	defer cancel()
	c, err := connect(ctx, name, t)
	if err != nil {
		t.Close()
		return nil, nil, err
	}
	infos, err := c.ListTools(ctx)
	if err != nil {
		c.Close()
		return nil, nil, err
	}
	return c, infos, nil
}
