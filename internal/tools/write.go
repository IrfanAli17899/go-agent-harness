package tools

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path"
	"path/filepath"
	"strings"

	"github.com/IrfanAli17899/go-agent-harness/internal/llm"
)

// previewLines caps how much of a change Preview shows; FullPreview has the rest.
const previewLines = 12

// WriteFile creates a file or replaces its whole content, inside Root. It changes the
// user's files, so every call needs approval.
type WriteFile struct{ Root *os.Root }

type writeInput struct {
	Path    string `json:"path"`
	Content string `json:"content"`
}

func (WriteFile) Spec() llm.Tool {
	return llm.Tool{
		Name: "write_file",
		Description: "Create a file, or replace the whole content of an existing one. Missing parent " +
			"directories are created. For a small change to an existing file, use edit_file instead.",
		InputSchema: json.RawMessage(`{"type":"object","properties":{` +
			`"path":{"type":"string","description":"File path relative to the project root."},` +
			`"content":{"type":"string","description":"The complete new content of the file."}},` +
			`"required":["path","content"],"additionalProperties":false}`),
	}
}

func (WriteFile) NeedsApproval() bool { return true }

func (t WriteFile) Preview(input json.RawMessage) string { return t.preview(input, previewLines) }

// FullPreview is Preview with nothing left out.
func (t WriteFile) FullPreview(input json.RawMessage) string { return t.preview(input, 0) }

func (t WriteFile) preview(input json.RawMessage, limit int) string {
	var in writeInput
	if decode(input, &in) != nil {
		return "invalid input"
	}
	name := showPath(t.Root, in.Path)
	head := fmt.Sprintf("create %s (%d bytes)", name, len(in.Content))
	if info, err := t.Root.Stat(in.Path); err == nil {
		head = fmt.Sprintf("overwrite %s (%d -> %d bytes)", name, info.Size(), len(in.Content))
	}
	return head + "\n" + prefixLines(in.Content, "+ ", limit)
}

func (t WriteFile) Run(_ context.Context, input json.RawMessage) (string, error) {
	var in writeInput
	if err := decode(input, &in); err != nil {
		return "", err
	}
	p, err := resolveWritable(t.Root, in.Path)
	if err != nil {
		return "", err
	}
	if err := checkSize(in.Path, len(in.Content)); err != nil {
		return "", err
	}
	if dir := path.Dir(p.path); dir != "." {
		if err := t.Root.MkdirAll(dir, 0o755); err != nil {
			return "", err
		}
	}
	if err := writeAtomic(t.Root, p.path, []byte(in.Content)); err != nil {
		return "", err
	}
	return fmt.Sprintf("wrote %d bytes to %s", len(in.Content), in.Path), nil
}

// EditFile replaces one exact piece of text in an existing file, inside Root. It changes
// the user's files, so every call needs approval.
type EditFile struct{ Root *os.Root }

type editInput struct {
	Path    string `json:"path"`
	OldText string `json:"old_text"`
	NewText string `json:"new_text"`
}

func (EditFile) Spec() llm.Tool {
	return llm.Tool{
		Name: "edit_file",
		Description: "Replace one exact piece of text in an existing file. old_text must match the file " +
			"exactly, including whitespace, and appear exactly once: include surrounding lines to make it " +
			"unique. Read the file first.",
		InputSchema: json.RawMessage(`{"type":"object","properties":{` +
			`"path":{"type":"string","description":"File path relative to the project root."},` +
			`"old_text":{"type":"string","description":"Exact text to replace; must appear exactly once."},` +
			`"new_text":{"type":"string","description":"Text to put in its place."}},` +
			`"required":["path","old_text","new_text"],"additionalProperties":false}`),
	}
}

func (EditFile) NeedsApproval() bool { return true }

func (t EditFile) Preview(input json.RawMessage) string { return t.preview(input, previewLines) }

// FullPreview is Preview with nothing left out.
func (t EditFile) FullPreview(input json.RawMessage) string { return t.preview(input, 0) }

func (t EditFile) preview(input json.RawMessage, limit int) string {
	var in editInput
	if decode(input, &in) != nil {
		return "invalid input"
	}
	return "edit " + showPath(t.Root, in.Path) + "\n" +
		prefixLines(in.OldText, "- ", limit) + "\n" + prefixLines(in.NewText, "+ ", limit)
}

func (t EditFile) Run(_ context.Context, input json.RawMessage) (string, error) {
	var in editInput
	if err := decode(input, &in); err != nil {
		return "", err
	}
	if in.OldText == "" {
		return "", errors.New("old_text is empty; to create or replace a whole file, use write_file")
	}
	p, err := resolveWritable(t.Root, in.Path)
	if err != nil {
		return "", err
	}
	data, _, err := readRegular(t.Root, p)
	if err != nil {
		return "", err
	}

	text := string(data)
	switch n := strings.Count(text, in.OldText); n {
	case 0:
		return "", fmt.Errorf("old_text not found in %s; read the file and copy the text exactly", in.Path)
	case 1:
	default:
		return "", fmt.Errorf("old_text appears %d times in %s; include more surrounding text so it matches once", n, in.Path)
	}
	text = strings.Replace(text, in.OldText, in.NewText, 1)
	if err := checkSize(in.Path, len(text)); err != nil { // the new size: an edit can grow a file
		return "", err
	}
	if err := writeAtomic(t.Root, p.path, []byte(text)); err != nil {
		return "", err
	}
	return "edited " + in.Path, nil
}

// resolveWritable finds the file a write would really change. It refuses secrets files even
// though the user approves every write: a yes given in a hurry should not cost them a key.
func resolveWritable(root *os.Root, name string) (resolved, error) {
	p, err := resolve(root, name)
	if err != nil {
		return p, err
	}
	if p.secret {
		return p, fmt.Errorf("refused: %s looks like a secrets file; the user must change it themselves", name)
	}
	return p, nil
}

// checkSize refuses to write a file too big to have been read and reviewed.
func checkSize(name string, size int) error {
	if size > maxFileSize {
		return fmt.Errorf("%s would be %d bytes; files over %d bytes are not written", name, size, maxFileSize)
	}
	return nil
}

// showPath is name for a preview, with the real target when a symlink leads elsewhere, so
// the user approves the file that changes and not just the name of a link to it.
func showPath(root *os.Root, name string) string {
	p, err := resolve(root, name)
	if err != nil || p.path == path.Clean(filepath.ToSlash(name)) {
		return name
	}
	return name + " (symlink to " + p.path + ")"
}

// prefixLines marks each line of s for a diff-style preview, keeping the first limit lines,
// or all of them when limit is 0.
func prefixLines(s, prefix string, limit int) string {
	lines := strings.Split(strings.TrimSuffix(s, "\n"), "\n")
	more := 0
	if limit > 0 && len(lines) > limit {
		more = len(lines) - limit
		lines = lines[:limit]
	}
	for i, l := range lines {
		lines[i] = prefix + l
	}
	out := strings.Join(lines, "\n")
	if more > 0 {
		out += fmt.Sprintf("\n  ... %d more lines", more)
	}
	return out
}
