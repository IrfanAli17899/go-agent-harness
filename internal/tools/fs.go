package tools

import (
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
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
	if isSecret(t.Root, in.Path) {
		return "", fmt.Errorf("refused: %s looks like a secrets file (env file, key, or certificate); "+
			"ask the user for the specific value you need instead", in.Path)
	}
	info, err := t.Root.Stat(in.Path)
	if err != nil {
		return "", err
	}
	if info.IsDir() {
		return "", fmt.Errorf("%s is a directory; use list_dir", in.Path)
	}
	if info.Size() > maxFileSize {
		return "", fmt.Errorf("%s is %d bytes; files over %d bytes are not read", in.Path, info.Size(), maxFileSize)
	}
	data, err := t.Root.ReadFile(in.Path)
	if err != nil {
		return "", err
	}
	return truncate(string(data)), nil
}

// maxLinks bounds how many symlinks isSecret follows before refusing.
const maxLinks = 10

// isSecret reports whether name is a secrets file, either by its own name or through a
// symlink to one: "notes.txt -> .env" must be refused too. An unresolvable link counts as
// not secret, since Root will then fail to read it anyway.
func isSecret(root *os.Root, name string) bool {
	for range maxLinks {
		if secretName(filepath.Base(name)) {
			return true
		}
		info, err := root.Lstat(name)
		if err != nil || info.Mode()&fs.ModeSymlink == 0 {
			return false
		}
		target, err := root.Readlink(name)
		if err != nil {
			return false
		}
		if !filepath.IsAbs(target) {
			target = filepath.Join(filepath.Dir(name), target)
		}
		name = target
	}
	return true
}

// secretName matches file names that usually hold credentials. Templates such as
// .env.example are allowed: they exist to be read.
func secretName(base string) bool {
	b := strings.ToLower(base)
	switch {
	case b == ".env.example", b == ".env.sample", b == ".env.template":
		return false
	case b == ".env", strings.HasPrefix(b, ".env."), b == ".netrc", b == ".pgpass":
		return true
	case strings.HasPrefix(b, "id_rsa"), strings.HasPrefix(b, "id_ed25519"), strings.HasPrefix(b, "id_ecdsa"):
		return true
	}
	switch filepath.Ext(b) {
	case ".pem", ".key", ".p12", ".pfx":
		return true
	}
	return false
}
