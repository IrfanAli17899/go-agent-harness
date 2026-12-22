package tools

import (
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"io/fs"
	"os"
	"slices"
	"strings"

	"github.com/IrfanAli17899/go-agent-harness/internal/llm"
)

// maxFileSize stops read_file from loading huge files into memory just to truncate them.
const maxFileSize = 1 << 20

type pathInput struct {
	Path string `json:"path"`
}

func pathSchema(desc string) json.RawMessage {
	return json.RawMessage(fmt.Sprintf(`{"type":"object","properties":{"path":{"type":"string","description":%q}},"required":["path"],"additionalProperties":false}`, desc))
}

// ListDir lists one directory inside Root.
type ListDir struct{ Root *os.Root }

func (ListDir) Spec() llm.Tool {
	return llm.Tool{
		Name:        "list_dir",
		Description: "List the entries of a project directory, sorted by name. Directories end with /.",
		InputSchema: pathSchema(`Directory path relative to the project root. Use "." for the root.`),
	}
}

func (ListDir) NeedsApproval() bool { return false }

func (t ListDir) Run(_ context.Context, input json.RawMessage) (string, error) {
	var in pathInput
	if err := decode(input, &in); err != nil {
		return "", err
	}
	if in.Path == "" {
		in.Path = "."
	}
	// Checked before opening: opening a named pipe would block.
	if info, err := t.Root.Stat(in.Path); err != nil {
		return "", err
	} else if !info.IsDir() {
		return "", fmt.Errorf("%s is not a directory", in.Path)
	}
	f, err := t.Root.Open(in.Path)
	if err != nil {
		return "", err
	}
	defer f.Close()
	entries, err := f.ReadDir(-1)
	if err != nil {
		return "", err
	}
	if len(entries) == 0 {
		return "(empty directory)", nil
	}
	slices.SortFunc(entries, func(a, b fs.DirEntry) int { return cmp.Compare(a.Name(), b.Name()) })

	var b strings.Builder
	for _, e := range entries {
		b.WriteString(e.Name())
		if e.IsDir() {
			b.WriteByte('/')
		}
		b.WriteByte('\n')
	}
	return truncate(b.String()), nil
}

// ReadFile returns the contents of one file inside Root.
type ReadFile struct{ Root *os.Root }

func (ReadFile) Spec() llm.Tool {
	return llm.Tool{
		Name:        "read_file",
		Description: "Read a text file from the project. Output over 10,000 bytes is truncated.",
		InputSchema: pathSchema("File path relative to the project root."),
	}
}

func (ReadFile) NeedsApproval() bool { return false }

func (t ReadFile) Run(_ context.Context, input json.RawMessage) (string, error) {
	var in pathInput
	if err := decode(input, &in); err != nil {
		return "", err
	}
	p, err := resolve(t.Root, in.Path)
	if err != nil {
		return "", err
	}
	if p.secret {
		return "", fmt.Errorf("refused: %s looks like a secrets file (env file, key, or certificate); "+
			"ask the user for the specific value you need instead", in.Path)
	}
	data, _, err := readRegular(t.Root, p)
	if err != nil {
		return "", err
	}
	return truncate(string(data)), nil
}
