package tools

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/IrfanAli17899/go-agent-harness/internal/llm"
)

// previewLines caps how much of a change is shown when asking for approval.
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

func (t WriteFile) Preview(input json.RawMessage) string {
	var in writeInput
	if decode(input, &in) != nil {
		return "invalid input"
	}
	head := fmt.Sprintf("create %s (%d bytes)", in.Path, len(in.Content))
	if info, err := t.Root.Stat(in.Path); err == nil {
		head = fmt.Sprintf("overwrite %s (%d -> %d bytes)", in.Path, info.Size(), len(in.Content))
	}
	return head + "\n" + prefixLines(in.Content, "+ ")
}

func (t WriteFile) Run(_ context.Context, input json.RawMessage) (string, error) {
	var in writeInput
	if err := decode(input, &in); err != nil {
		return "", err
	}
	if err := checkWritable(t.Root, in.Path, len(in.Content)); err != nil {
		return "", err
	}
	if dir := filepath.Dir(in.Path); dir != "." {
		if err := t.Root.MkdirAll(dir, 0o755); err != nil {
			return "", err
		}
	}
	if err := t.Root.WriteFile(in.Path, []byte(in.Content), 0o644); err != nil {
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

func (EditFile) Preview(input json.RawMessage) string {
	var in editInput
	if decode(input, &in) != nil {
		return "invalid input"
	}
	return "edit " + in.Path + "\n" + prefixLines(in.OldText, "- ") + "\n" + prefixLines(in.NewText, "+ ")
}

func (t EditFile) Run(_ context.Context, input json.RawMessage) (string, error) {
	var in editInput
	if err := decode(input, &in); err != nil {
		return "", err
	}
	if in.OldText == "" {
		return "", errors.New("old_text is empty; to create or replace a whole file, use write_file")
	}
	info, err := t.Root.Stat(in.Path)
	if err != nil {
		return "", err
	}
	if err := checkWritable(t.Root, in.Path, int(info.Size())); err != nil {
		return "", err
	}
	data, err := t.Root.ReadFile(in.Path)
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
	if err := t.Root.WriteFile(in.Path, []byte(text), info.Mode().Perm()); err != nil {
		return "", err
	}
	return "edited " + in.Path, nil
}

// checkWritable refuses writes the user would not want even after saying yes in a hurry:
// overwriting a secrets file, or a file too big to have been read and reviewed.
func checkWritable(root *os.Root, path string, size int) error {
	if path == "" {
		return errors.New("path is empty")
	}
	if isSecret(root, path) {
		return fmt.Errorf("refused: %s looks like a secrets file; the user must change it themselves", path)
	}
	if size > maxFileSize {
		return fmt.Errorf("%s would be %d bytes; files over %d bytes are not written", path, size, maxFileSize)
	}
	return nil
}

// prefixLines marks each line of s for a diff-style preview, keeping the first previewLines.
func prefixLines(s, prefix string) string {
	lines := strings.Split(strings.TrimSuffix(s, "\n"), "\n")
	more := len(lines) - previewLines
	if more > 0 {
		lines = lines[:previewLines]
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
