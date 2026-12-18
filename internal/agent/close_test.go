//go:build unix

package agent

import (
	"context"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/IrfanAli17899/go-agent-harness/internal/mcp/mcptest"
)

// A server the model started must not outlive the agent.
func TestCloseStopsBackgroundProcesses(t *testing.T) {
	a := newTestAgent(t, Options{})
	var out string
	for _, tool := range a.Session.Config().Tools {
		if tool.Spec().Name == "bash" {
			var err error
			out, err = tool.Run(context.Background(), []byte(`{"command":"echo pid=$$; exec sleep 60","background":true}`))
			if err != nil {
				t.Fatal(err)
			}
		}
	}
	_, pid, ok := strings.Cut(out, "(pid ")
	if !ok {
		t.Fatalf("no pid in %q", out)
	}
	var n int
	for _, c := range pid {
		if c < '0' || c > '9' {
			break
		}
		n = n*10 + int(c-'0')
	}

	a.Close()
	for start := time.Now(); syscall.Kill(n, 0) == nil; time.Sleep(20 * time.Millisecond) {
		if time.Since(start) > 2*time.Second {
			t.Fatalf("pid %d still alive after Close", n)
		}
	}
}

func TestMCPServersFromConfig(t *testing.T) {
	server := &mcptest.HTTPServer{}
	fake := httptest.NewServer(server)
	defer fake.Close()
	dir := t.TempDir()
	cfg := `{"mcpServers":{
		"web":   {"url":"` + fake.URL + `"},
		"keyed": {"command":"x","env":{"K":"${NOT_SET_ANYWHERE}"}}}}`
	if err := os.WriteFile(filepath.Join(dir, ".mcp.json"), []byte(cfg), 0o644); err != nil {
		t.Fatal(err)
	}

	a := newTestAgent(t, Options{Dir: dir})
	if names := strings.Join(a.ToolNames(), ","); !strings.Contains(names, "bash_kill,web__echo,web__fail") {
		t.Errorf("tools = %s; MCP tools must follow the built-ins", names)
	}
	st := a.MCP()
	if len(st) != 2 || st[0].Name != "keyed" || st[0].Err == nil || !strings.Contains(st[0].Err.Error(), "NOT_SET_ANYWHERE not set") || st[1].Err != nil {
		t.Errorf("status = %+v", st)
	}
	for _, tool := range a.Session.Config().Tools {
		if tool.Spec().Name == "web__echo" {
			if got, err := tool.Run(context.Background(), []byte(`{"text":"through the agent"}`)); err != nil || got != "echo: through the agent" {
				t.Errorf("web__echo = %q, %v", got, err)
			}
		}
	}

	a.Close()
	server.Mu().Lock()
	if !server.Deleted {
		t.Error("Agent.Close must close MCP sessions")
	}
	server.Mu().Unlock()

	if _, err := New(Options{Dir: dir, MCP: filepath.Join(dir, "typo.json"), CtxLimit: 1000, Getenv: env(map[string]string{"ANTHROPIC_API_KEY": "k"})}); err == nil || !strings.Contains(err.Error(), "typo.json") {
		t.Errorf("missing explicit config: err = %v, want it to fail naming the file", err)
	}

	bad := filepath.Join(dir, "bad.json")
	os.WriteFile(bad, []byte("{"), 0o644)
	if _, err := New(Options{Dir: dir, MCP: bad, CtxLimit: 1000, Getenv: env(map[string]string{"ANTHROPIC_API_KEY": "k"})}); err == nil || !strings.Contains(err.Error(), "bad.json") {
		t.Errorf("broken config: err = %v, want it to fail naming the file", err)
	}
}
