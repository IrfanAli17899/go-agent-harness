// Package anthropic adapts the Anthropic Messages API to llm.Provider. It works with any
// server that speaks the same format (Claude, LM Studio, Ollama), is built on net/http,
// and holds no conversation state.
package anthropic

import "github.com/IrfanAli17899/go-agent-harness/internal/llm"

// Wire types: the exact JSON the Messages API sends and receives. Nothing outside this
// package sees them; toWire and fromWire translate to and from llm types.

type request struct {
	Model     string    `json:"model"`
	System    string    `json:"system,omitempty"`
	MaxTokens int       `json:"max_tokens,omitempty"`
	Messages  []message `json:"messages"`
	Stream    bool      `json:"stream,omitempty"`
	Thinking  thinking  `json:"thinking,omitzero"`
}

type message struct {
	Role    string  `json:"role"`
	Content []block `json:"content"`
}

type block struct {
	Type     string `json:"type"`
	Text     string `json:"text,omitempty"`
	Thinking string `json:"thinking,omitempty"`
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
	Message struct {
		Usage usage `json:"usage"`
	} `json:"message"`
	Delta struct {
		Type       string `json:"type"`
		Text       string `json:"text"`
		Thinking   string `json:"thinking"`
		StopReason string `json:"stop_reason"`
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
			wm.Content = append(wm.Content, block{Type: string(b.Type), Text: b.Text})
		}
		w.Messages = append(w.Messages, wm)
	}
	if r.Thinking {
		w.Thinking = thinking{Type: "adaptive", Display: "summarized"}
	}
	return w
}

// fromWire keeps text blocks only. Thinking is shown while streaming but not kept,
// because Anthropic rejects thinking blocks sent back without their signature.
func fromWire(w response) *llm.Response {
	r := &llm.Response{
		StopReason: llm.StopReason(w.StopReason),
		Usage:      llm.Usage{InputTokens: w.Usage.InputTokens, OutputTokens: w.Usage.OutputTokens},
	}
	for _, b := range w.Content {
		if b.Type == "text" {
			r.Content = append(r.Content, llm.Block{Type: llm.BlockText, Text: b.Text})
		}
	}
	return r
}
