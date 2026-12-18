package mcp

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"

	"github.com/IrfanAli17899/go-agent-harness/internal/llm"
)

const (
	maxResult   = 10_000 // tool result bytes sent to the model
	maxToolName = 64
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
	return llm.Tool{Name: t.name, Description: desc, InputSchema: schema}
}

// NeedsApproval is always true: an external server's tool can do anything, and its
// description is only the server's claim.
func (t *Tool) NeedsApproval() bool { return true }

func (t *Tool) Preview(input json.RawMessage) string {
	in := string(input)
	if len(in) > 300 {
		in = in[:300] + "…"
	}
	return fmt.Sprintf("mcp %s: %s %s", t.c.Name, t.info.Name, in)
}

func (t *Tool) Run(ctx context.Context, input json.RawMessage) (string, error) {
	text, isError, err := t.c.CallTool(ctx, t.info.Name, input)
	if err != nil {
		return "", err
	}
	if len(text) > maxResult {
		text = text[:maxResult] + fmt.Sprintf("\n[truncated: showing %d of %d bytes]", maxResult, len(text))
	}
	if isError {
		if text == "" {
			text = "the tool reported an error"
		}
		return "", errors.New(text)
	}
	return text, nil
}

var unsafeName = regexp.MustCompile(`[^a-zA-Z0-9_-]`)

// toolName is server__tool, with characters the model API rejects replaced, cut to its
// length limit. The prefix keeps two servers' "search" tools apart.
func toolName(server, tool string) string {
	n := unsafeName.ReplaceAllString(server, "_") + "__" + unsafeName.ReplaceAllString(tool, "_")
	if len(n) > maxToolName {
		n = n[:maxToolName]
	}
	return n
}
