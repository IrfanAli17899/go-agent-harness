package tools

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// newRoot builds dir/{a.txt, sub/b.txt, escape -> ../outside/secret.txt} and opens dir as the root.
func newRoot(t *testing.T) *os.Root {
	t.Helper()
	base := t.TempDir()
	dir, outside := filepath.Join(base, "project"), filepath.Join(base, "outside")
	for _, d := range []string{filepath.Join(dir, "sub"), outside} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	files := map[string]string{
		filepath.Join(dir, "a.txt"):          "alpha",
		filepath.Join(dir, "sub", "b.txt"):   "beta",
		filepath.Join(outside, "secret.txt"): "secret",
	}
	for p, s := range files {
		if err := os.WriteFile(p, []byte(s), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Symlink(filepath.Join(outside, "secret.txt"), filepath.Join(dir, "escape")); err != nil {
		t.Fatal(err)
	}
	root, err := os.OpenRoot(dir)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { root.Close() })
	return root
}

var ctx = context.Background()

func TestListDir(t *testing.T) {
	tool := ListDir{Root: newRoot(t)}
	for _, path := range []string{".", "", "./"} {
		got, err := tool.Run(ctx, []byte(`{"path":"`+path+`"}`))
		if err != nil || got != "a.txt\nescape\nsub/\n" {
			t.Errorf("path %q: got %q, %v", path, got, err)
		}
	}
}

func TestReadFile(t *testing.T) {
	tool := ReadFile{Root: newRoot(t)}
	got, err := tool.Run(ctx, []byte(`{"path":"sub/b.txt"}`))
	if err != nil || got != "beta" {
		t.Fatalf("got %q, %v", got, err)
	}
}

func TestToolsCannotLeaveRoot(t *testing.T) {
	root := newRoot(t)
	for _, path := range []string{"../outside/secret.txt", "/etc/passwd", "escape", "sub/../../outside"} {
		if got, err := (ReadFile{Root: root}).Run(ctx, []byte(`{"path":"`+path+`"}`)); err == nil {
			t.Errorf("read_file %q escaped the root: %q", path, got)
		}
		if got, err := (ListDir{Root: root}).Run(ctx, []byte(`{"path":"`+path+`"}`)); err == nil {
			t.Errorf("list_dir %q escaped the root: %q", path, got)
		}
	}
}

func TestBadInputIsAnError(t *testing.T) {
	tool := ReadFile{Root: newRoot(t)}
	for _, in := range []string{`{"file":"a.txt"}`, `not json`, `{"path":"sub"}`, `{"path":"missing.txt"}`} {
		if _, err := tool.Run(ctx, []byte(in)); err == nil {
			t.Errorf("input %s: want an error", in)
		}
	}
}

func TestTruncate(t *testing.T) {
	long := strings.Repeat("x", maxOutput+5)
	got := truncate(long)
	if !strings.HasPrefix(got, strings.Repeat("x", maxOutput)+"\n[truncated: showing 10000 of 10005 bytes]") {
		t.Errorf("truncate = ...%q", got[maxOutput-5:])
	}
	if truncate("short") != "short" {
		t.Error("short output must pass through unchanged")
	}
}

func TestReadFileRefusesSecrets(t *testing.T) {
	root := newRoot(t)
	dir := root.Name()
	for _, name := range []string{".env", ".env.local", ".env.example", "server.KEY", "id_rsa", "id_ed25519.pub", "cert.pem", "notes.txt"} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte("SECRET"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Symlink(".env", filepath.Join(dir, "innocent.txt")); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("../.env", filepath.Join(dir, "sub", "up.txt")); err != nil {
		t.Fatal(err)
	}

	tool := ReadFile{Root: root}
	for _, path := range []string{".env", ".env.local", "server.KEY", "id_rsa", "cert.pem", "innocent.txt", "sub/up.txt", "./sub/../.env"} {
		got, err := tool.Run(ctx, []byte(`{"path":"`+path+`"}`))
		if err == nil || !strings.Contains(err.Error(), "refused") {
			t.Errorf("%s: got %q, %v; want refused", path, got, err)
		}
	}
	for _, path := range []string{".env.example", "notes.txt", "id_ed25519.pub"} {
		if _, err := tool.Run(ctx, []byte(`{"path":"`+path+`"}`)); err != nil {
			t.Errorf("%s: %v; want it readable", path, err)
		}
	}
}

func TestAnnotateCleansOutputAndSpotsQuestions(t *testing.T) {
	for in, want := range map[string]string{
		"\x1b[2K\x1b[1G\x1b[36m?\x1b[39m \x1b[1mWhat is your project named?\x1b[22m \x1b[90m›\x1b[39m my-app": "? What is your project named? › my-app\n[the command stopped at a question",
		"Continue? [y/N] ": "Continue? [y/N]\n[the command stopped at a question",
		"installing 10%\rinstalling 55%\rinstalling 100%\ndone\n": "installing 100%\ndone",
		"\x1b]0;title\x07ok\n": "ok",
		"":                     "(no output)",
		"\n\n":                 "(no output)",
		"?   \tdemo\t[no test files]\nok  \tdemo/calc\t0.2s\n": "?   \tdemo\t[no test files]\nok  \tdemo/calc\t0.2s",
		"see https://x.dev/docs?page=2 for more\nexit 0":       "see https://x.dev/docs?page=2 for more\nexit 0",
	} {
		got := annotate(in)
		if !strings.HasPrefix(got, want) {
			t.Errorf("annotate(%q)\n got %q\nwant prefix %q", in, got, want)
		}
		if !strings.Contains(want, "[the command stopped") && strings.Contains(got, "[the command stopped") {
			t.Errorf("annotate(%q): unexpected question note", in)
		}
	}
}
