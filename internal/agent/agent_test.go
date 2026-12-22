package agent

import (
	"errors"
	"path/filepath"
	"strings"
	"testing"

	"github.com/IrfanAli17899/go-agent-harness/internal/provider"
)

func env(vars map[string]string) func(string) string {
	return func(k string) string { return vars[k] }
}

func newTestAgent(t *testing.T, o Options) *Agent {
	t.Helper()
	if o.Getenv == nil {
		o.Getenv = env(map[string]string{"ANTHROPIC_API_KEY": "k"})
	}
	if o.Dir == "" {
		o.Dir = t.TempDir()
	}
	if o.CtxLimit == 0 {
		o.CtxLimit = 1000
	}
	if o.TrustFile == "" {
		o.TrustFile = filepath.Join(t.TempDir(), "trusted") // never the real user's
	}
	a, err := New(o)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { a.Close() })
	return a
}

func TestNewUsesDefaultsAndRegistersTools(t *testing.T) {
	dir := t.TempDir()
	a := newTestAgent(t, Options{Dir: dir})

	want, _ := provider.DefaultModel(provider.Default)
	if a.Model() != provider.Default+":"+want {
		t.Errorf("model = %q", a.Model())
	}
	if got := strings.Join(a.ToolNames(), ","); got != "list_dir,read_file,write_file,edit_file,bash,bash_output,bash_kill" {
		t.Errorf("tools = %s", got)
	}
	if a.Root() != dir {
		t.Errorf("root = %q, want %q", a.Root(), dir)
	}
}

func TestRootIsShownAbsolute(t *testing.T) {
	t.Chdir(t.TempDir())
	a := newTestAgent(t, Options{Dir: "."})
	if !filepath.IsAbs(a.Root()) {
		t.Errorf("root = %q, want an absolute path", a.Root())
	}
}

func TestNewFailsClearly(t *testing.T) {
	cases := map[string]Options{
		"unknown provider": {Provider: "nope", Getenv: env(nil), Dir: t.TempDir(), CtxLimit: 10},
		"missing key":      {Getenv: env(nil), Dir: t.TempDir(), CtxLimit: 10},
		"missing root":     {Getenv: env(map[string]string{"ANTHROPIC_API_KEY": "k"}), Dir: "/no/such/dir", CtxLimit: 10},
		"bad ctx limit":    {Getenv: env(map[string]string{"ANTHROPIC_API_KEY": "k"}), Dir: t.TempDir()},
	}
	for name, o := range cases {
		if _, err := New(o); err == nil {
			t.Errorf("%s: want an error", name)
		}
	}
	if _, err := New(cases["unknown provider"]); !errors.Is(err, provider.ErrUnknown) {
		t.Errorf("unknown provider: err = %v, want provider.ErrUnknown", err)
	}
}

func TestSwitchModel(t *testing.T) {
	a := newTestAgent(t, Options{Model: "m1"})

	for _, tc := range []struct {
		ref         string
		wantChanged bool
		wantModel   string
	}{
		{"m2", true, "anthropic:m2"},
		{"anthropic:m3", true, "anthropic:m3"},
		{"anthropic", false, "anthropic:m3"},
		{"m3", false, "anthropic:m3"},
		{"qwen3:32b", true, "anthropic:qwen3:32b"}, // unregistered prefix: a model name with a colon
	} {
		changed, err := a.SwitchModel(tc.ref)
		if err != nil || changed != tc.wantChanged || a.Model() != tc.wantModel {
			t.Errorf("%q: changed=%v err=%v model=%q, want %v %q", tc.ref, changed, err, a.Model(), tc.wantChanged, tc.wantModel)
		}
	}
}
