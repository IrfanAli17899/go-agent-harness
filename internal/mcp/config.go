// Package mcp is a Model Context Protocol client. It starts or connects to the MCP servers
// in a config file, lists their tools, and offers each one to the agent as an ordinary
// tool. Nothing here knows any particular server: search, GitHub or a database are just
// entries in the config.
package mcp

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"maps"
	"os"
	"regexp"
	"slices"
	"strconv"
	"strings"
)

const (
	ProjectFile = ".mcp.json"
	maxConfig   = 1 << 20
)

// Config is the "mcpServers" format shared by Claude Code and Claude Desktop, so existing
// config files work unchanged.
type Config struct {
	Servers map[string]Server `json:"mcpServers"`
}

// Server is one entry. A local server has a command (stdio); a remote one has a url
// (streamable HTTP). Values may reference environment variables as ${NAME} or
// ${NAME:-default}, so the file holds references, never secrets.
type Server struct {
	Type    string            `json:"type,omitempty"`
	Command string            `json:"command,omitempty"`
	Args    []string          `json:"args,omitempty"`
	Env     map[string]string `json:"env,omitempty"`
	URL     string            `json:"url,omitempty"`
	Headers map[string]string `json:"headers,omitempty"`
}

// LoadConfig reads a config file. A missing file is an empty config: MCP is optional.
func LoadConfig(path string) (Config, error) {
	c, _, err := load(path, func() (fs.File, error) { return os.Open(path) })
	return c, err
}

// LoadProjectConfig reads .mcp.json from a project folder. Opening it through root means a
// symlink cannot point it at a file outside the project. It also returns the exact bytes
// read, to ask the user about and remember.
func LoadProjectConfig(root *os.Root) (Config, []byte, error) {
	return load(ProjectFile, func() (fs.File, error) { return root.Open(ProjectFile) })
}

func load(path string, open func() (fs.File, error)) (Config, []byte, error) {
	f, err := open()
	if errors.Is(err, fs.ErrNotExist) {
		return Config{}, nil, nil
	}
	if err != nil {
		return Config{}, nil, fmt.Errorf("mcp config: %w", err)
	}
	defer f.Close()
	data, err := io.ReadAll(io.LimitReader(f, maxConfig+1))
	if err != nil {
		return Config{}, nil, fmt.Errorf("mcp config: %w", err)
	}
	if len(data) > maxConfig {
		return Config{}, nil, fmt.Errorf("mcp config %s: over %d bytes", path, maxConfig)
	}
	var c Config
	if err := json.Unmarshal(data, &c); err != nil {
		return Config{}, nil, fmt.Errorf("mcp config %s: %w", path, err)
	}
	return c, data, nil
}

// Names lists the servers in a fixed order, so tools are offered in the same order every
// run (a changing tool list would also break prompt caching).
func (c Config) Names() []string {
	names := make([]string, 0, len(c.Servers))
	for n := range c.Servers {
		names = append(names, n)
	}
	slices.Sort(names)
	return names
}

// transport says how to reach the server: "stdio" or "http".
func (s Server) transport() (string, error) {
	t := s.Type
	if t == "" {
		switch {
		case s.Command != "":
			t = "stdio"
		case s.URL != "":
			t = "http"
		}
	}
	switch t {
	case "stdio":
		if s.Command == "" {
			return "", errors.New("stdio server needs a command")
		}
		return "stdio", nil
	case "http", "streamable-http", "streamableHttp":
		if s.URL == "" {
			return "", errors.New("http server needs a url")
		}
		return "http", nil
	case "sse":
		return "", errors.New("the old SSE transport is not supported; use the server's streamable HTTP endpoint (type \"http\")")
	case "":
		return "", errors.New("needs a command (local server) or a url (remote server)")
	}
	return "", fmt.Errorf("unknown type %q", t)
}

var varRef = regexp.MustCompile(`\$\{([A-Za-z_][A-Za-z0-9_]*)(:-([^}]*))?\}`)

// vars lists the environment variables the server's entry reads, sorted.
func (s Server) vars() []string {
	values := append([]string{s.Command, s.URL}, s.Args...)
	values = slices.AppendSeq(values, maps.Values(s.Env))
	values = slices.AppendSeq(values, maps.Values(s.Headers))
	var names []string
	for _, v := range values {
		for _, m := range varRef.FindAllStringSubmatch(v, -1) {
			names = append(names, m[1])
		}
	}
	slices.Sort(names)
	return slices.Compact(names)
}

// Describe says what starting the servers would do, for the user to approve: every command
// in full, every address, and every environment variable they are given. References are
// shown as ${NAME}, never their values.
func (c Config) Describe() string {
	var b strings.Builder
	for _, name := range c.Names() {
		s := c.Servers[name]
		kind, err := s.transport()
		switch {
		case err != nil:
			fmt.Fprintf(&b, "%s: cannot start: %v\n", quote(name), err)
			continue
		case kind == "stdio":
			fmt.Fprintf(&b, "%s: runs  %s", quote(name), quote(s.Command))
			for _, a := range s.Args {
				b.WriteString(" " + quote(a))
			}
			b.WriteByte('\n')
			for _, kv := range s.envPairs() {
				fmt.Fprintf(&b, "    env %s\n", quote(kv))
			}
		default:
			fmt.Fprintf(&b, "%s: connects to  %s\n", quote(name), quote(s.URL))
			for _, k := range slices.Sorted(maps.Keys(s.Headers)) {
				fmt.Fprintf(&b, "    header %s\n", quote(k+": "+s.Headers[k]))
			}
		}
		if vars := s.vars(); len(vars) > 0 {
			fmt.Fprintf(&b, "    gets your environment variables: %s\n", joinNames(vars))
		}
	}
	return strings.TrimSuffix(b.String(), "\n")
}

var plain = regexp.MustCompile(`^[A-Za-z0-9_@%+=:,./${}?&~-]+$`)

// quote leaves simple words alone and quotes the rest, so one argument cannot pass for two,
// or for a line of its own.
func quote(s string) string {
	if plain.MatchString(s) {
		return s
	}
	return strconv.Quote(s)
}

// expand fills in ${NAME} references from getenv. It returns the names that are unset or
// empty with no default: a server missing its key is skipped rather than started broken.
func (s Server) expand(getenv func(string) string) (Server, []string) {
	var missing []string
	sub := func(v string) string {
		return varRef.ReplaceAllStringFunc(v, func(ref string) string {
			m := varRef.FindStringSubmatch(ref)
			if val := getenv(m[1]); val != "" {
				return val
			}
			if m[2] != "" {
				return m[3]
			}
			if !slices.Contains(missing, m[1]) {
				missing = append(missing, m[1])
			}
			return ""
		})
	}
	out := s
	out.Command = sub(s.Command)
	out.URL = sub(s.URL)
	out.Args = make([]string, len(s.Args))
	for i, a := range s.Args {
		out.Args[i] = sub(a)
	}
	out.Env = subMap(s.Env, sub)
	out.Headers = subMap(s.Headers, sub)
	slices.Sort(missing) // maps are read in random order
	return out, missing
}

func subMap(m map[string]string, sub func(string) string) map[string]string {
	if m == nil {
		return nil
	}
	out := make(map[string]string, len(m))
	for k, v := range m {
		out[k] = sub(v)
	}
	return out
}

// envPairs turns the server's env map into sorted "KEY=value" pairs.
func (s Server) envPairs() []string {
	pairs := make([]string, 0, len(s.Env))
	for k, v := range s.Env {
		pairs = append(pairs, k+"="+v)
	}
	slices.Sort(pairs)
	return pairs
}

func joinNames(names []string) string { return strings.Join(names, ", ") }
