package harness

import (
	"context"
	"encoding/json"
	"fmt"

	"github.com/IrfanAli17899/go-agent-harness/internal/llm"
)

// Tool is an action the model can ask for. The harness decides whether it runs: unknown
// tools and denied approvals never reach Run. A Run error goes back to the model as an
// error result so it can adapt; it does not end the turn.
type Tool interface {
	Spec() llm.Tool
	NeedsApproval() bool
	Run(ctx context.Context, input json.RawMessage) (string, error)
}

// Previewer is an optional Tool method: a short, human-readable description of what a
// call will change, shown when asking the user for approval.
type Previewer interface {
	Preview(input json.RawMessage) string
}

// FullPreviewer is an optional Tool method for a tool whose Preview may leave something
// out: the same description, complete, so nobody has to approve what they cannot see.
type FullPreviewer interface {
	FullPreview(input json.RawMessage) string
}

type ToolCall struct {
	ID      string
	Name    string
	Input   json.RawMessage
	Preview string // set when the tool is a Previewer
	Full    string // set only when Preview left something out
}

type ToolResult struct {
	Text    string
	IsError bool
}

// Events are how Chat reports progress to a UI. Every field is optional.
type Events struct {
	Delta      func(llm.Kind, string)     // streamed text and thinking
	ToolCall   func(ToolCall)             // the model asked for a tool
	ToolResult func(ToolCall, ToolResult) // the tool ran, failed, or was refused
	Approve    func(ToolCall) bool        // asked before a tool that needs approval; nil denies
	Working    func(label string)         // a wait begins: "thinking", "running <tool>", "compacting"
}

func (ev Events) orNoop() Events {
	if ev.Delta == nil {
		ev.Delta = func(llm.Kind, string) {}
	}
	if ev.ToolCall == nil {
		ev.ToolCall = func(ToolCall) {}
	}
	if ev.ToolResult == nil {
		ev.ToolResult = func(ToolCall, ToolResult) {}
	}
	if ev.Approve == nil {
		ev.Approve = func(ToolCall) bool { return false }
	}
	if ev.Working == nil {
		ev.Working = func(string) {}
	}
	return ev
}

// runTools answers one batch of tool calls. Every approval is asked first, so the user sees
// the whole batch and nothing runs half-approved; then the allowed calls run in order.
// It returns one tool_result per call, to go back to the model in a single user message.
func (s *Session) runTools(ctx context.Context, uses []llm.Block, ev Events) []llm.Block {
	calls := make([]ToolCall, len(uses))
	results := make([]ToolResult, len(uses))
	allowed := make([]Tool, len(uses)) // nil where the call was refused

	for i, u := range uses {
		calls[i] = ToolCall{ID: u.ID, Name: u.Name, Input: u.Input}
		if p, ok := s.tools[u.Name].(Previewer); ok {
			calls[i].Preview = p.Preview(u.Input)
		}
		if p, ok := s.tools[u.Name].(FullPreviewer); ok {
			if full := p.FullPreview(u.Input); full != calls[i].Preview {
				calls[i].Full = full
			}
		}
		ev.ToolCall(calls[i])
		allowed[i], results[i] = s.check(calls[i], ev.Approve)
	}

	out := make([]llm.Block, 0, len(uses))
	for i, t := range allowed {
		if t != nil {
			ev.Working("running " + calls[i].Name)
			results[i] = run(ctx, t, calls[i])
		}
		ev.ToolResult(calls[i], results[i])
		out = append(out, toolResultBlock(calls[i].ID, results[i]))
	}
	return out
}

// check returns the tool to run, or nil and the refusal to send back instead.
func (s *Session) check(call ToolCall, approve func(ToolCall) bool) (Tool, ToolResult) {
	t, ok := s.tools[call.Name]
	if !ok {
		return nil, ToolResult{Text: fmt.Sprintf("unknown tool %q", call.Name), IsError: true}
	}
	if t.NeedsApproval() && !approve(call) {
		return nil, ToolResult{Text: "the user declined this action", IsError: true}
	}
	return t, ToolResult{}
}

func run(ctx context.Context, t Tool, call ToolCall) ToolResult {
	out, err := t.Run(ctx, call.Input)
	if err != nil {
		return ToolResult{Text: err.Error(), IsError: true}
	}
	return ToolResult{Text: out}
}

// refuseAll answers every call without running it. Every tool_use needs a tool_result,
// or the next request is rejected.
func refuseAll(uses []llm.Block, reason string) []llm.Block {
	out := make([]llm.Block, 0, len(uses))
	for _, u := range uses {
		out = append(out, toolResultBlock(u.ID, ToolResult{Text: reason, IsError: true}))
	}
	return out
}

func toolResultBlock(id string, r ToolResult) llm.Block {
	return llm.Block{Type: llm.BlockToolResult, ToolUseID: id, Text: r.Text, IsError: r.IsError}
}
