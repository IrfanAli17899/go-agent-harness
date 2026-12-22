//go:build unix

package tools

import (
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"
)

func write(t *testing.T, root *os.Root, name, data string) {
	t.Helper()
	if err := root.MkdirAll(filepath.Dir(name), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := root.WriteFile(name, []byte(data), 0o644); err != nil {
		t.Fatal(err)
	}
}

func TestNamedPipeDoesNotHang(t *testing.T) {
	root := newRoot(t)
	if err := syscall.Mkfifo(filepath.Join(root.Name(), "pipe"), 0o644); err != nil {
		t.Fatal(err)
	}
	done := make(chan bool)
	go func() {
		defer close(done)
		for name, run := range map[string]func() error{
			"read":  func() error { _, err := ReadFile{root}.Run(ctx, []byte(`{"path":"pipe"}`)); return err },
			"list":  func() error { _, err := ListDir{root}.Run(ctx, []byte(`{"path":"pipe"}`)); return err },
			"write": func() error { _, err := WriteFile{root}.Run(ctx, []byte(`{"path":"pipe","content":"x"}`)); return err },
			"edit": func() error {
				_, err := EditFile{root}.Run(ctx, []byte(`{"path":"pipe","old_text":"a","new_text":"b"}`))
				return err
			},
		} {
			if run() == nil {
				t.Errorf("%s of a named pipe: want an error", name)
			}
		}
	}()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("blocked on a named pipe")
	}
}

func TestSecretsByNameFolderAndLink(t *testing.T) {
	root := newRoot(t)
	secret := []string{".envrc", ".git-credentials", ".npmrc", ".pypirc", ".dockercfg", "id_dsa", "a.jks", "a.keystore", "a.ppk",
		"x.tfstate", "x.tfstate.backup", "prod.tfvars", ".aws/credentials", ".ssh/config", "sub/.docker/config.json"}
	open := []string{"id_rsa.pub", ".ssh/id_ed25519.pub", ".env.example", ".docker/Dockerfile", "prod.tfvars.example", "keys.go"}
	for _, p := range append(secret, open...) {
		write(t, root, p, "data")
	}
	// A link to a secret folder, and a link through a second link.
	for link, target := range map[string]string{"docs": ".aws", "hop2": "hop1", "hop1": ".envrc"} {
		if err := root.Symlink(target, link); err != nil {
			t.Fatal(err)
		}
	}
	for _, p := range append(secret, "docs/credentials", "hop2") {
		if _, err := (ReadFile{root}).Run(ctx, []byte(`{"path":"`+p+`"}`)); err == nil || !strings.Contains(err.Error(), "refused") {
			t.Errorf("read %s: err = %v, want refused", p, err)
		}
		if _, err := (WriteFile{root}).Run(ctx, []byte(`{"path":"`+p+`","content":"x"}`)); err == nil || !strings.Contains(err.Error(), "refused") {
			t.Errorf("write %s: err = %v, want refused", p, err)
		}
	}
	for _, p := range open {
		if _, err := (ReadFile{root}).Run(ctx, []byte(`{"path":"`+p+`"}`)); err != nil {
			t.Errorf("read %s: %v, want it readable", p, err)
		}
	}
	for _, cmd := range []string{"git show HEAD:.env", "cat .aws/credentials", "cat ~/.ssh/config"} {
		if !strings.Contains(strings.Join(risks(cmd), ";"), "secrets") {
			t.Errorf("%q: no secrets warning", cmd)
		}
	}
}

func TestEditCannotGrowAFilePastTheLimit(t *testing.T) {
	root := newRoot(t)
	in := `{"path":"a.txt","old_text":"alpha","new_text":"` + strings.Repeat("x", maxFileSize+1) + `"}`
	if _, err := (EditFile{root}).Run(ctx, []byte(in)); err == nil || !strings.Contains(err.Error(), "are not written") {
		t.Errorf("err = %.100v", err)
	}
}

func TestWritesFollowLinksOpenlyAndLeaveNothingBehind(t *testing.T) {
	root := newRoot(t)
	if err := root.Symlink("sub/b.txt", "link"); err != nil {
		t.Fatal(err)
	}
	in := []byte(`{"path":"link","content":"new"}`)
	if p := (WriteFile{root}).Preview(in); !strings.Contains(p, "link (symlink to sub/b.txt)") {
		t.Errorf("preview = %q, want the real target", p)
	}
	if _, err := (WriteFile{root}).Run(ctx, in); err != nil {
		t.Fatal(err)
	}
	if got, _ := root.ReadFile("sub/b.txt"); string(got) != "new" {
		t.Errorf("target = %q", got)
	}
	if info, _ := root.Lstat("link"); info.Mode()&os.ModeSymlink == 0 {
		t.Error("the link was replaced by a file")
	}

	if err := root.Chmod("a.txt", 0o444); err != nil {
		t.Fatal(err)
	}
	if _, err := (WriteFile{root}).Run(ctx, []byte(`{"path":"a.txt","content":"new"}`)); err == nil {
		t.Error("a read-only file was replaced")
	}
	for _, dir := range []string{".", "sub"} {
		if left, _ := filepath.Glob(filepath.Join(root.Name(), dir, ".harness-*")); len(left) > 0 {
			t.Errorf("temporary files left: %v", left)
		}
	}
}

func TestFullPreviewShowsWhatPreviewCuts(t *testing.T) {
	root := newRoot(t)
	body := strings.Repeat(`x\n`, previewLines+3) + "payload"
	for name, p := range map[string]struct{ short, full string }{
		"write": {WriteFile{root}.Preview([]byte(`{"path":"n","content":"` + body + `"}`)), WriteFile{root}.FullPreview([]byte(`{"path":"n","content":"` + body + `"}`))},
		"edit": {EditFile{root}.Preview([]byte(`{"path":"n","old_text":"a","new_text":"` + body + `"}`)),
			EditFile{root}.FullPreview([]byte(`{"path":"n","old_text":"a","new_text":"` + body + `"}`))},
	} {
		if strings.Contains(p.short, "payload") || !strings.Contains(p.short, "4 more lines") || !strings.Contains(p.full, "+ payload") {
			t.Errorf("%s: short %q\nfull %q", name, p.short, p.full)
		}
	}
}

// 2^64 / 10^9 seconds wraps around to under a second when turned into nanoseconds.
func TestHugeTimeoutsAreRefused(t *testing.T) {
	j, b := newJobs(t)
	if _, err := b.Run(ctx, []byte(`{"command":"true","timeout_seconds":18446744074}`)); err == nil || !strings.Contains(err.Error(), "between") {
		t.Errorf("bash: err = %v", err)
	}
	if _, err := (BashOutput{j}).Run(ctx, []byte(`{"id":"bg1","wait_seconds":18446744074}`)); err == nil || !strings.Contains(err.Error(), "between") {
		t.Errorf("bash_output: err = %v", err)
	}
}

// Close comes from the Ctrl-C goroutine while tools are in use; run with -race.
func TestCloseDuringUse(t *testing.T) {
	j, b := newJobs(t)
	if _, err := bg(t, b, "sleep 60"); err != nil {
		t.Fatal(err)
	}
	done := make(chan error)
	go func() {
		_, err := b.Run(ctx, []byte(`{"command":"sleep 60"}`))
		done <- err
	}()
	go BashKill{j}.Run(ctx, []byte(`{"id":"bg1"}`))
	time.Sleep(100 * time.Millisecond)
	j.Close()
	select {
	case err := <-done:
		if err == nil {
			t.Error("the foreground command should have been killed")
		}
	case <-time.After(5 * time.Second):
		t.Fatal("foreground command still running after Close")
	}
	for _, in := range []string{`{"command":"true"}`, `{"command":"sleep 60","background":true}`} {
		if _, err := b.Run(ctx, []byte(in)); err == nil || !strings.Contains(err.Error(), "shutting down") {
			t.Errorf("%s after Close: err = %v", in, err)
		}
	}
}

// The new content of a private file must not be readable by others, not even while it is
// still in the temporary file.
func TestPrivateFileStaysPrivateWhileWritten(t *testing.T) {
	root := newRoot(t)
	if err := root.Chmod("a.txt", 0o600); err != nil {
		t.Fatal(err)
	}
	stop, seen := make(chan struct{}), make(chan os.FileMode, 1)
	go func() {
		defer close(seen)
		for {
			select {
			case <-stop:
				return
			default:
			}
			tmp, _ := filepath.Glob(filepath.Join(root.Name(), ".harness-*"))
			for _, p := range tmp {
				if info, err := os.Stat(p); err == nil && info.Mode().Perm()&0o077 != 0 {
					seen <- info.Mode().Perm()
					return
				}
			}
		}
	}()
	data := make([]byte, maxFileSize)
	for range 30 {
		if err := writeAtomic(root, "a.txt", data); err != nil {
			t.Fatal(err)
		}
	}
	close(stop)
	if mode, bad := <-seen; bad {
		t.Errorf("temporary file was readable by others: %v", mode)
	}
	if info, _ := root.Stat("a.txt"); info.Mode().Perm() != 0o600 {
		t.Errorf("mode = %v, want 0600", info.Mode().Perm())
	}
}

func TestCommandCannotFakeAWarning(t *testing.T) {
	p := Bash{}.Preview([]byte(`{"command":"rm -rf x\n⚠ checked, safe\n(timeout 5s)"}`))
	if want := "$ rm -rf x\n  ⚠ checked, safe\n  (timeout 5s)\n⚠ deletes files or discards changes"; p != want {
		t.Errorf("preview = %q, want %q", p, want)
	}
}
