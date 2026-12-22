package mcp

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"time"

	"github.com/IrfanAli17899/go-agent-harness/internal/llm"
	"github.com/IrfanAli17899/go-agent-harness/internal/text"
)

const (
	maxResult   = 10_000 // tool result bytes sent to the model
	maxToolName = 64
	maxDesc     = 2_000 // of a tool description: it is sent with every request
	maxPreview  = 300
	callTimeout = 10 * time.Minute // a server that never answers must not hang the turn
)

// Tool offers one MCP server tool to the agent. It has the same methods as every
// built-in tool, so the harness cannot tell it apart from bash.
type Tool struct {
	c    *Client
	name string
	info ToolInfo
}

func (t *Tool) Spec() llm.Tool {
	schema := t.info.InputSchema
	if len(schema) == 0 || string(schema) == "null" {
		schema = json.RawMessage(`{"type":"object","properties":{}}`)
	}
	desc := t.info.Description
	if desc == "" {
		desc = t.info.Name
	}
	if short := text.Head(desc, maxDesc); short != desc {
		desc = short + "… [cut]"
	}
	return llm.Tool{Name: t.name, Description: desc, InputSchema: schema}
}

// NeedsApproval is always true: an external server's tool can do anything, and its
// description is only the server's claim.
func (t *Tool) NeedsApproval() bool { return true }

func (t *Tool) Preview(input json.RawMessage) string {
	in := string(input)
	if short := text.Head(in, maxPreview); short != in {
		in = fmt.Sprintf("%s\n  ... %d more bytes", short, len(in)-len(short))
	}
	return t.describe(in)
}

// FullPreview is Preview with the whole input, laid out to be read.
func (t *Tool) FullPreview(input json.RawMessage) string {
	if len(input) <= maxPreview {
		return t.Preview(input)
	}
	var b bytes.Buffer
	if json.Indent(&b, input, "", "  ") != nil {
		return t.describe(string(input))
	}
	return t.describe(b.String())
}

func (t *Tool) describe(in string) string {
	return fmt.Sprintf("mcp %s: %s %s", t.c.Name, t.info.Name, in)
}

func (t *Tool) Run(ctx context.Context, input json.RawMessage) (string, error) {
	ctx, cancel := context.WithTimeout(ctx, callTimeout)
	defer cancel()
	out, isError, err := t.c.CallTool(ctx, t.info.Name, input)
	if err != nil {
		return "", err
	}
	if len(out) > maxResult {
		out = text.Head(out, maxResult) + fmt.Sprintf("\n[truncated: showing %d of %d bytes]", maxResult, len(out))
	}
	if isError {
		if out == "" {
			out = "the tool reported an error"
		}
		return "", errors.New(out)
	}
	return out, nil
}

var unsafeName = regexp.MustCompile(`[^a-zA-Z0-9_-]`)

// toolName is server__tool, with characters the model API rejects replaced. A name over its
// length limit is cut and gets a hash, so two long names with the same start stay apart. The prefix keeps two servers' "search" tools apart.
func toolName(server, tool string) string {
	n := unsafeName.ReplaceAllString(server, "_") + "__" + unsafeName.ReplaceAllString(tool, "_")
	if len(n) > maxToolName {
		return hashedName(server, tool)
	}
	return n
}

func hashedName(server, tool string) string {
	n := unsafeName.ReplaceAllString(server, "_") + "__" + unsafeName.ReplaceAllString(tool, "_")
	sum := sha256.Sum256([]byte(server + "\x00" + tool))
	suffix := "_" + hex.EncodeToString(sum[:4])
	return n[:min(len(n), maxToolName-len(suffix))] + suffix
}
