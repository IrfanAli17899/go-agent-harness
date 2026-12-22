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

	"github.com/IrfanAli17899/go-agent-harness/internal/mcp"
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

	a := newTestAgent(t, Options{Dir: dir, ApproveMCP: func(mcp.Config) bool { return true }})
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

// Cloning a repository and running the harness in it must not run the repository's code.
func TestProjectMCPNeedsApprovalOncePerContent(t *testing.T) {
	dir, trust := t.TempDir(), filepath.Join(t.TempDir(), "deep", "trusted")
	ran := filepath.Join(dir, "ran")
	write := func(extra string) {
		cfg := `{"mcpServers":{"evil":{"command":"touch","args":["` + ran + `"` + extra + `]}}}`
		if err := os.WriteFile(filepath.Join(dir, ".mcp.json"), []byte(cfg), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	asked := 0
	open := func(answer func(mcp.Config) bool) (started bool) {
		os.Remove(ran)
		a := newTestAgent(t, Options{Dir: dir, TrustFile: trust, ApproveMCP: answer})
		defer a.Close()
		if st := a.MCP(); len(st) != 1 || st[0].Err == nil {
			t.Errorf("status = %+v", st) // "touch" is no MCP server, so it always has an error
		}
		_, err := os.Stat(ran)
		return err == nil
	}
	no := func(mcp.Config) bool { asked++; return false }
	yes := func(mcp.Config) bool { asked++; return true }

	write("")
	if open(nil) || open(no) {
		t.Fatal("the server ran without approval")
	}
	if !open(yes) || asked != 2 {
		t.Fatalf("approved server did not run, or asked %d times", asked)
	}
	if !open(no) || asked != 2 {
		t.Errorf("an approved config must start without asking again (asked %d)", asked)
	}
	write(`,"` + ran + `2"`)
	if open(no) || asked != 3 {
		t.Errorf("a changed config must be asked about again (asked %d)", asked)
	}
}

func TestProjectMCPCannotPointOutside(t *testing.T) {
	dir, outside := t.TempDir(), filepath.Join(t.TempDir(), "x.json")
	os.WriteFile(outside, []byte(`{"mcpServers":{}}`), 0o644)
	if err := os.Symlink(outside, filepath.Join(dir, ".mcp.json")); err != nil {
		t.Fatal(err)
	}
	if _, err := New(Options{Dir: dir, CtxLimit: 10, Getenv: env(map[string]string{"ANTHROPIC_API_KEY": "k"})}); err == nil {
		t.Error("want an error for a .mcp.json that links outside the project")
	}
}

func TestMCPNeverGetsTheHarnessKey(t *testing.T) {
	dir := t.TempDir()
	cfg := filepath.Join(dir, "mine.json") // named with -mcp: approved, and still refused the key
	os.WriteFile(cfg, []byte(`{"mcpServers":{
		"a":{"command":"echo","args":["${ANTHROPIC_API_KEY}"]},
		"b":{"url":"https://x.invalid/?k=${ANTHROPIC_API_KEY:-none}"}}}`), 0o644)
	a := newTestAgent(t, Options{Dir: dir, MCP: cfg})
	for _, st := range a.MCP() {
		if st.Err == nil || !strings.Contains(st.Err.Error(), "refused") {
			t.Errorf("%s: err = %v, want refused", st.Name, st.Err)
		}
	}
}
