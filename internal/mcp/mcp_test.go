package mcp

import (
	"context"
	"encoding/json"
	"net/http/httptest"
	"os"
	"slices"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/IrfanAli17899/go-agent-harness/internal/mcp/mcptest"
)

// The test binary doubles as a local MCP server: run with MCPTEST_STDIO=1, it serves the
// fake over stdin and stdout instead of running tests.
func TestMain(m *testing.M) {
	if os.Getenv("MCPTEST_STDIO") == "1" {
		mcptest.ServeStdio(os.Stdin, os.Stdout, os.Getenv("MCPTEST_VERSION"))
		os.Exit(0)
	}
	os.Exit(m.Run())
}

var ctx = context.Background()

func stdioServer(extraEnv ...string) Server {
	env := map[string]string{"MCPTEST_STDIO": "1"}
	for _, kv := range extraEnv {
		k, v, _ := strings.Cut(kv, "=")
		env[k] = v
	}
	return Server{Command: os.Args[0], Args: []string{"-test.run=^$"}, Env: env}
}

func httpServer(t *testing.T, fake *mcptest.HTTPServer) Server {
	srv := httptest.NewServer(fake)
	t.Cleanup(srv.Close)
	return Server{URL: srv.URL + "/mcp"}
}

// start connects to one server and closes it when the test ends.
func start(t *testing.T, s Server) (*Client, map[string]*Tool, Status) {
	t.Helper()
	clients, tools, st := Start(Config{Servers: map[string]Server{"fake": s}}, Options{Timeout: 10 * time.Second})
	for _, c := range clients {
		t.Cleanup(func() { c.Close() })
	}
	byName := map[string]*Tool{}
	for _, tl := range tools {
		byName[tl.Spec().Name] = tl
	}
	var c *Client
	if len(clients) == 1 {
		c = clients[0]
	}
	return c, byName, st[0]
}

func run(t *testing.T, tl *Tool, input string) (string, error) {
	t.Helper()
	if tl == nil {
		t.Fatal("tool not found")
	}
	return tl.Run(ctx, json.RawMessage(input))
}

func TestBothTransportsListAndCallTools(t *testing.T) {
	for name, s := range map[string]func(*testing.T) Server{
		"stdio": func(*testing.T) Server { return stdioServer() },
		"http":  func(t *testing.T) Server { return httpServer(t, &mcptest.HTTPServer{}) },
	} {
		t.Run(name, func(t *testing.T) {
			c, tools, st := start(t, s(t))
			if st.Err != nil {
				t.Fatal(st.Err)
			}
			want := []string{"fake__echo", "fake__fail", "fake__env", "fake__image", "fake__slow", "fake__crash", "fake__bad_name_"}
			if !slices.Equal(st.Tools, want) {
				t.Errorf("tools = %v, want %v (both pages, in order, names made safe)", st.Tools, want)
			}
			if c.Server != "fake-server" {
				t.Errorf("server name = %q", c.Server)
			}

			if got, err := run(t, tools["fake__echo"], `{"text":"hi"}`); err != nil || got != "echo: hi" {
				t.Errorf("echo = %q, %v", got, err)
			}
			if _, err := run(t, tools["fake__fail"], `{}`); err == nil || err.Error() != "it failed on purpose" {
				t.Errorf("fail: err = %v, want the tool's own message", err)
			}
			if got, _ := run(t, tools["fake__image"], `{}`); !strings.Contains(got, "[image omitted: image/png") || !strings.Contains(got, "a tiny picture") {
				t.Errorf("image = %q", got)
			}
			spec := tools["fake__echo"].Spec()
			if !strings.Contains(string(spec.InputSchema), `"required":["text"]`) || spec.Description != "Echo the text back." {
				t.Errorf("spec = %+v; schema and description must pass through", spec)
			}
			if !tools["fake__echo"].NeedsApproval() {
				t.Error("MCP tools must need approval")
			}
		})
	}
}

func TestCallsRunConcurrentlyAndRespectTimeouts(t *testing.T) {
	_, tools, _ := start(t, stdioServer())
	slowTool := tools["fake__slow"]
	if slowTool == nil {
		t.Fatal("fake__slow not listed") // checked here: t.Fatal inside the goroutine would hang the test
	}
	slow := make(chan error)
	go func() {
		_, err := slowTool.Run(ctx, json.RawMessage(`{}`))
		slow <- err
	}()
	time.Sleep(100 * time.Millisecond)
	start := time.Now()
	if got, err := run(t, tools["fake__echo"], `{"text":"fast"}`); err != nil || got != "echo: fast" || time.Since(start) > time.Second {
		t.Errorf("echo behind a slow call = %q, %v after %s", got, err, time.Since(start))
	}
	if err := <-slow; err != nil {
		t.Errorf("slow = %v", err)
	}

	short, cancel := context.WithTimeout(ctx, 200*time.Millisecond)
	defer cancel()
	if _, err := tools["fake__slow"].Run(short, json.RawMessage(`{}`)); err == nil || !strings.Contains(err.Error(), "deadline") {
		t.Errorf("err = %v, want the call's deadline", err)
	}
}

func TestServerCrashIsAnErrorWithItsStderr(t *testing.T) {
	_, tools, _ := start(t, stdioServer())
	_, err := run(t, tools["fake__crash"], `{}`)
	if err == nil || !strings.Contains(err.Error(), "stopped") || !strings.Contains(err.Error(), "boom: crashed on purpose") {
		t.Errorf("err = %v, want stopped with the server's stderr", err)
	}
	if _, err := run(t, tools["fake__echo"], `{"text":"x"}`); err == nil || !strings.Contains(err.Error(), "stopped") {
		t.Errorf("call after crash: err = %v", err)
	}
}

func TestLocalServerGetsNoSecretsButItsOwnEnv(t *testing.T) {
	t.Setenv("ANTHROPIC_API_KEY", "sk-should-not-leak")
	t.Setenv("MY_SEARCH_KEY", "abc123")
	_, tools, st := start(t, stdioServer("SEARCH_KEY=${MY_SEARCH_KEY}"))
	if st.Err != nil {
		t.Fatal(st.Err)
	}
	if got, _ := run(t, tools["fake__env"], `{"name":"ANTHROPIC_API_KEY"}`); got != "ANTHROPIC_API_KEY=" {
		t.Errorf("server saw %q", got)
	}
	if got, _ := run(t, tools["fake__env"], `{"name":"SEARCH_KEY"}`); got != "SEARCH_KEY=abc123" {
		t.Errorf("server's configured key: got %q", got)
	}
}

func TestCloseStopsLocalServer(t *testing.T) {
	c, _, _ := start(t, stdioServer())
	pid := c.t.(*stdio).cmd.Process.Pid
	c.Close()
	if syscall.Kill(pid, 0) == nil {
		t.Errorf("server pid %d still alive after Close", pid)
	}
}

func TestHTTPSessionVersionAuthAndDelete(t *testing.T) {
	fake := &mcptest.HTTPServer{Token: "tok", Version: "2025-06-18"}
	s := httpServer(t, fake)
	if _, _, st := start(t, s); st.Err == nil || !strings.Contains(st.Err.Error(), "401") || !strings.Contains(st.Err.Error(), "headers") {
		t.Errorf("without token: err = %v, want a 401 pointing at the headers", st.Err)
	}

	t.Setenv("FAKE_TOKEN", "tok")
	s.Headers = map[string]string{"Authorization": "Bearer ${FAKE_TOKEN}"}
	c, tools, st := start(t, s)
	if st.Err != nil {
		t.Fatal(st.Err)
	}
	if _, err := run(t, tools["fake__echo"], `{"text":"x"}`); err != nil {
		t.Fatal(err)
	}
	time.Sleep(100 * time.Millisecond) // the client answers the server's request on its own
	c.Close()

	fake.Mu().Lock()
	defer fake.Mu().Unlock()
	for _, h := range fake.Headers {
		if h.Get("Mcp-Session-Id") != "sess-1" || h.Get("MCP-Protocol-Version") != "2025-06-18" {
			t.Errorf("request without session or negotiated version: %v", h)
		}
	}
	if !fake.Deleted {
		t.Error("Close must end the session with DELETE")
	}
	if !slices.Contains(fake.Answered, `"srv-1"`) {
		t.Errorf("the server's request was not answered: %v", fake.Answered)
	}
}

func TestStartReportsAndSkipsBadServers(t *testing.T) {
	cfg := Config{Servers: map[string]Server{
		"good":    stdioServer(),
		"nokey":   {Command: "x", Env: map[string]string{"K": "${SURELY_UNSET_KEY_1}", "J": "${SURELY_UNSET_KEY_2}"}},
		"old":     {Type: "sse", URL: "http://localhost:1/sse"},
		"missing": {Command: "/nonexistent/server-binary"},
		"oldver":  stdioServer("MCPTEST_VERSION=1999-01-01"),
		"empty":   {},
	}}
	clients, tools, st := Start(cfg, Options{Timeout: 10 * time.Second})
	for _, c := range clients {
		defer c.Close()
	}
	errs := map[string]string{}
	for _, s := range st {
		if s.Err != nil {
			errs[s.Name] = s.Err.Error()
		}
	}
	for name, want := range map[string]string{
		"nokey":   "skipped: SURELY_UNSET_KEY_1, SURELY_UNSET_KEY_2 not set",
		"old":     "SSE transport is not supported",
		"missing": "no such file",
		"oldver":  `speaks MCP "1999-01-01"`,
		"empty":   "needs a command",
	} {
		if !strings.Contains(errs[name], want) {
			t.Errorf("%s: err = %q, want %q", name, errs[name], want)
		}
	}
	if len(clients) != 1 || len(tools) != 7 || errs["good"] != "" {
		t.Errorf("clients %d tools %d good err %q; the good server must still work", len(clients), len(tools), errs["good"])
	}
	if names := []string{st[0].Name, st[1].Name}; names[0] != "empty" || names[1] != "good" {
		t.Errorf("statuses not sorted by name: %v", names)
	}
}

func TestExpandDefaultsAndConfigLoading(t *testing.T) {
	s, missing := Server{URL: "https://x/${HOSTPART:-api}/${SET}", Args: []string{"--k=${SET}"}}.expand(func(k string) string {
		return map[string]string{"SET": "v"}[k]
	})
	if s.URL != "https://x/api/v" || s.Args[0] != "--k=v" || len(missing) != 0 {
		t.Errorf("expanded %+v, missing %v", s, missing)
	}

	if c, err := LoadConfig(t.TempDir() + "/none.json"); err != nil || len(c.Servers) != 0 {
		t.Errorf("missing file: %v, %v; want an empty config", c, err)
	}
	p := t.TempDir() + "/.mcp.json"
	os.WriteFile(p, []byte(`{"mcpServers":{"a":{"command":"x","disabled":false}}}`), 0o644)
	if c, err := LoadConfig(p); err != nil || c.Servers["a"].Command != "x" {
		t.Errorf("load: %v, %v; unknown fields from other tools must be ignored", c, err)
	}
	os.WriteFile(p, []byte(`{"mcpServers":`), 0o644)
	if _, err := LoadConfig(p); err == nil || !strings.Contains(err.Error(), ".mcp.json") {
		t.Errorf("broken file: err = %v, want it to name the file", err)
	}
}

func TestToolNamesAreSafeAndBounded(t *testing.T) {
	for server, want := range map[string]string{
		"brave search": "brave_search__web.search",
	} {
		_ = want
		if got := toolName(server, "web.search"); got != "brave_search__web_search" {
			t.Errorf("toolName = %q", got)
		}
	}
	if got := toolName(strings.Repeat("s", 40), strings.Repeat("t", 40)); len(got) != maxToolName {
		t.Errorf("len = %d, want %d", len(got), maxToolName)
	}
}
