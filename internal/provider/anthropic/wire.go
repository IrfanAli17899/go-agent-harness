// Package anthropic adapts the Anthropic Messages API to llm.Provider. It works with any
// server that speaks the same format (Claude, LM Studio, Ollama), is built on net/http,
// and holds no conversation state.
package anthropic

import (
	"encoding/json"

	"github.com/IrfanAli17899/go-agent-harness/internal/llm"
)

// Wire types: the exact JSON the Messages API sends and receives. Nothing outside this
// package sees them; toWire and fromWire translate to and from llm types.

type request struct {
	Model     string    `json:"model"`
	System    string    `json:"system,omitempty"`
	MaxTokens int       `json:"max_tokens,omitempty"`
	Messages  []message `json:"messages"`
	Stream    bool      `json:"stream,omitempty"`
	Thinking  thinking  `json:"thinking,omitzero"`
	Tools     []tool    `json:"tools,omitempty"`
}

type message struct {
	Role    string  `json:"role"`
	Content []block `json:"content"`
}

type block struct {
	Type string `json:"type"`
	Text string `json:"text,omitempty"`

	// thinking: a pointer so empty reasoning is still sent as "thinking": "" (the API 400s without it).
	Thinking  *string `json:"thinking,omitempty"`
	Signature string  `json:"signature,omitempty"`

	// tool_use
	ID    string          `json:"id,omitempty"`
	Name  string          `json:"name,omitempty"`
	Input json.RawMessage `json:"input,omitempty"`

	// tool_result
	ToolUseID string `json:"tool_use_id,omitempty"`
	Content   string `json:"content,omitempty"`
	IsError   bool   `json:"is_error,omitempty"`
}

type tool struct {
	Name        string          `json:"name"`
	Description string          `json:"description,omitempty"`
	InputSchema json.RawMessage `json:"input_schema"`
}

type thinking struct {
	Type    string `json:"type"`
	Display string `json:"display,omitempty"`
}

type response struct {
	StopReason string  `json:"stop_reason"`
	Usage      usage   `json:"usage"`
	Content    []block `json:"content"`
}

type usage struct {
	InputTokens  int `json:"input_tokens"`
	OutputTokens int `json:"output_tokens"`
}

// event is one SSE "data:" payload. Only the fields for the event's Type are set.
type event struct {
	Type    string `json:"type"`
	Index   int    `json:"index"`
	Message struct {
		Usage usage `json:"usage"`
	} `json:"message"`
	ContentBlock block `json:"content_block"`
	Delta        struct {
		Type        string `json:"type"`
		Text        string `json:"text"`
		Thinking    string `json:"thinking"`
		Signature   string `json:"signature"`
		PartialJSON string `json:"partial_json"`
		StopReason  string `json:"stop_reason"`
	} `json:"delta"`
	Usage usage `json:"usage"`
	Error struct {
		Type    string `json:"type"`
		Message string `json:"message"`
	} `json:"error"`
}

func toWire(r llm.Request) request {
	w := request{
		Model:     r.Model,
		System:    r.System,
		MaxTokens: r.MaxTokens,
		Messages:  make([]message, 0, len(r.Messages)),
	}
	for _, m := range r.Messages {
		wm := message{Role: string(m.Role)}
		for _, b := range m.Content {
			wm.Content = append(wm.Content, toWireBlock(b))
		}
		w.Messages = append(w.Messages, wm)
	}
	for _, t := range r.Tools {
		w.Tools = append(w.Tools, tool{Name: t.Name, Description: t.Description, InputSchema: t.InputSchema})
	}
	if r.Thinking {
		w.Thinking = thinking{Type: "adaptive", Display: "summarized"}
	}
	return w
}

func toWireBlock(b llm.Block) block {
	switch b.Type {
	case llm.BlockThinking:
		t := b.Text
		return block{Type: "thinking", Thinking: &t, Signature: b.Signature}
	case llm.BlockToolUse:
		return block{Type: "tool_use", ID: b.ID, Name: b.Name, Input: b.Input}
	case llm.BlockToolResult:
		return block{Type: "tool_result", ToolUseID: b.ToolUseID, Content: b.Text, IsError: b.IsError}
	default:
		return block{Type: string(b.Type), Text: b.Text}
	}
}

// fromWire keeps text, thinking and tool_use blocks. Thinking keeps its signature because it
// must be sent back unchanged. Empty text blocks are dropped: the API rejects them.
func fromWire(w response) *llm.Response {
	r := &llm.Response{
		StopReason: llm.StopReason(w.StopReason),
		Usage:      llm.Usage{InputTokens: w.Usage.InputTokens, OutputTokens: w.Usage.OutputTokens},
	}
	for _, b := range w.Content {
		switch b.Type {
		case "text":
			if b.Text != "" {
				r.Content = append(r.Content, llm.Block{Type: llm.BlockText, Text: b.Text})
			}
		case "thinking":
			var t string
			if b.Thinking != nil {
				t = *b.Thinking
			}
			r.Content = append(r.Content, llm.Block{Type: llm.BlockThinking, Text: t, Signature: b.Signature})
		case "tool_use":
			r.Content = append(r.Content, llm.Block{Type: llm.BlockToolUse, ID: b.ID, Name: b.Name, Input: b.Input})
		}
	}
	return r
}
