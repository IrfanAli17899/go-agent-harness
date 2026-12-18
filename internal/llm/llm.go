// Package llm defines the provider-neutral types the harness speaks. Each provider adapter
// translates these to and from its own wire format, so the harness never sees JSON shapes,
// endpoints, or provider-specific stop reasons.
package llm

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
)

// ErrUnsupported is returned by a Provider method the backing server cannot serve.
var ErrUnsupported = errors.New("not supported by this provider")

// Provider is one model backend. Implementations must be safe to call one request at a time.
type Provider interface {
	// Stream sends req, calls onDelta for each text or thinking chunk as it arrives,
	// and returns the assembled response once the stream ends.
	Stream(ctx context.Context, req Request, onDelta func(Kind, string)) (*Response, error)

	// Complete sends req and waits for the whole response.
	Complete(ctx context.Context, req Request) (*Response, error)

	// CountTokens returns the input tokens req would cost, or ErrUnsupported.
	CountTokens(ctx context.Context, req Request) (int, error)
}

type Role string

const (
	RoleUser      Role = "user"
	RoleAssistant Role = "assistant"
)

type BlockType string

const (
	BlockText       BlockType = "text"
	BlockThinking   BlockType = "thinking"    // Text holds the reasoning (may be empty); Signature is opaque
	BlockToolUse    BlockType = "tool_use"    // the model asks to run a tool
	BlockToolResult BlockType = "tool_result" // our answer to a tool_use, matched by ToolUseID
)

// Block is one piece of message content. Only the fields for its Type are set.
type Block struct {
	Type BlockType
	Text string // text, thinking, or tool_result content

	// Thinking: provider data that must be sent back unchanged in later requests.
	Signature string

	// tool_use
	ID    string
	Name  string
	Input json.RawMessage // raw JSON args; each tool decodes its own

	// tool_result
	ToolUseID string
	IsError   bool
}

type Message struct {
	Role    Role
	Content []Block
}

// TextMessage builds a message with a single text block.
func TextMessage(role Role, text string) Message {
	return Message{Role: role, Content: []Block{{Type: BlockText, Text: text}}}
}

// Text joins the message's text blocks.
func (m Message) Text() string { return joinText(m.Content) }

// Tool describes a tool the model may call. InputSchema is a JSON Schema object.
type Tool struct {
	Name        string
	Description string
	InputSchema json.RawMessage
}

type Request struct {
	Model     string
	System    string
	Messages  []Message
	Tools     []Tool
	MaxTokens int
	Thinking  bool // ask the model to show its reasoning, where the provider supports it
}

type StopReason string

// Normalized stop reasons. Adapters map their provider's values onto these;
// anything without a mapping is passed through unchanged.
const (
	StopEndTurn   StopReason = "end_turn"
	StopMaxTokens StopReason = "max_tokens"
	StopToolUse   StopReason = "tool_use" // run the requested tools, send results, call again
)

type Usage struct {
	InputTokens  int
	OutputTokens int
}

type Response struct {
	Content    []Block
	StopReason StopReason
	Usage      Usage
}

// Text joins the response's text blocks.
func (r *Response) Text() string { return joinText(r.Content) }

// ToolUses returns the tool calls the model asked for, in order.
func (r *Response) ToolUses() []Block {
	var out []Block
	for _, b := range r.Content {
		if b.Type == BlockToolUse {
			out = append(out, b)
		}
	}
	return out
}

// Kind tags a streamed chunk so the caller can render thinking and text differently.
type Kind int

const (
	KindNone Kind = iota
	KindThinking
	KindText
)

func joinText(blocks []Block) string {
	var b strings.Builder
	for _, bl := range blocks {
		if bl.Type == BlockText {
			b.WriteString(bl.Text)
		}
	}
	return b.String()
}
