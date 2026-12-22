package tools

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestWriteFileCreatesAndOverwrites(t *testing.T) {
	root := newRoot(t)
	tool := WriteFile{Root: root}

	if _, err := tool.Run(ctx, []byte(`{"path":"new/deep/x.go","content":"package x\n"}`)); err != nil {
		t.Fatal(err)
	}
	if got, _ := root.ReadFile("new/deep/x.go"); string(got) != "package x\n" {
		t.Errorf("content = %q", got)
	}
	if p := tool.Preview([]byte(`{"path":"a.txt","content":"one\ntwo"}`)); p != "overwrite a.txt (5 -> 7 bytes)\n+ one\n+ two" {
		t.Errorf("preview = %q", p)
	}
	if _, err := tool.Run(ctx, []byte(`{"path":"a.txt","content":"new"}`)); err != nil {
		t.Fatal(err)
	}
	if got, _ := root.ReadFile("a.txt"); string(got) != "new" {
		t.Errorf("overwrite left %q", got)
	}
}

func TestEditFileReplacesExactlyOnce(t *testing.T) {
	root := newRoot(t)
	if err := root.WriteFile("calc.go", []byte("func Add(a, b int) int { return a - b }\n// a - b\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	tool := EditFile{Root: root}

	for in, want := range map[string]string{
		`{"path":"calc.go","old_text":"return a * b","new_text":"x"}`: "not found",
		`{"path":"calc.go","old_text":"a - b","new_text":"a + b"}`:    "appears 2 times",
		`{"path":"calc.go","old_text":"","new_text":"x"}`:             "old_text is empty",
		`{"path":"missing.go","old_text":"a","new_text":"b"}`:         "no such file",
	} {
		if _, err := tool.Run(ctx, []byte(in)); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%s: err = %v, want %q", in, err, want)
		}
	}

	if _, err := tool.Run(ctx, []byte(`{"path":"calc.go","old_text":"return a - b","new_text":"return a + b"}`)); err != nil {
		t.Fatal(err)
	}
	got, _ := root.ReadFile("calc.go")
	if string(got) != "func Add(a, b int) int { return a + b }\n// a - b\n" {
		t.Errorf("content = %q", got)
	}
	if info, _ := root.Stat("calc.go"); info.Mode().Perm() != 0o600 {
		t.Errorf("mode = %v, want the original 0600 kept", info.Mode().Perm())
	}
}

func TestWriteToolsNeedApprovalAndStayInRoot(t *testing.T) {
	root := newRoot(t)
	if err := os.WriteFile(filepath.Join(root.Name(), ".env"), []byte("KEY=1"), 0o644); err != nil {
		t.Fatal(err)
	}
	write, edit := WriteFile{Root: root}, EditFile{Root: root}
	if !write.NeedsApproval() || !edit.NeedsApproval() {
		t.Fatal("write tools must need approval")
	}
	for _, path := range []string{"../outside/secret.txt", "/tmp/x", "escape", ".env"} {
		if _, err := write.Run(ctx, []byte(`{"path":"`+path+`","content":"x"}`)); err == nil {
			t.Errorf("write_file %q: want an error", path)
		}
		if _, err := edit.Run(ctx, []byte(`{"path":"`+path+`","old_text":"s","new_text":"x"}`)); err == nil {
			t.Errorf("edit_file %q: want an error", path)
		}
	}
	if got, _ := os.ReadFile(filepath.Join(root.Name(), "..", "outside", "secret.txt")); string(got) != "secret" {
		t.Errorf("file outside the root changed: %q", got)
	}
}

func TestPrefixLinesCapsPreview(t *testing.T) {
	got := prefixLines(strings.Repeat("x\n", previewLines+3), "+ ", previewLines)
	if strings.Count(got, "+ x") != previewLines || !strings.HasSuffix(got, "... 3 more lines") {
		t.Errorf("preview = %q", got)
	}
}
