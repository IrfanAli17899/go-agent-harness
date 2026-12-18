package harness

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"testing"

	"github.com/IrfanAli17899/go-agent-harness/internal/llm"
)

// fakeTool records its calls and returns out, or err if set.
type fakeTool struct {
	name     string
	approval bool
	out      string
	err      error
	calls    []string
}

func (t *fakeTool) Spec() llm.Tool {
	return llm.Tool{Name: t.name, InputSchema: json.RawMessage(`{"type":"object"}`)}
}
func (t *fakeTool) NeedsApproval() bool { return t.approval }
func (t *fakeTool) Run(_ context.Context, in json.RawMessage) (string, error) {
	t.calls = append(t.calls, string(in))
	return t.out, t.err
}

func toolUse(id, name string) llm.Block {
	return llm.Block{Type: llm.BlockToolUse, ID: id, Name: name, Input: json.RawMessage(`{"path":"a.go"}`)}
}

func asksFor(uses ...llm.Block) *llm.Response {
	return &llm.Response{Content: uses, StopReason: llm.StopToolUse, Usage: llm.Usage{InputTokens: 10, OutputTokens: 5}}
}

func says(text string) *llm.Response {
	return &llm.Response{Content: []llm.Block{{Type: llm.BlockText, Text: text}}, StopReason: llm.StopEndTurn,
		Usage: llm.Usage{InputTokens: 30, OutputTokens: 4}}
}

func newToolSession(t *testing.T, f *fakeProvider, tools ...Tool) *Session {
	t.Helper()
	s, err := NewSession(f, Config{CtxLimit: 100000, Tools: tools})
	if err != nil {
		t.Fatal(err)
	}
	return s
}

// lastResults returns the tool_result blocks of the last request's last message.
func lastResults(t *testing.T, f *fakeProvider) []llm.Block {
	t.Helper()
	msgs := f.requests[len(f.requests)-1].Messages
	last := msgs[len(msgs)-1]
	if last.Role != llm.RoleUser {
		t.Fatalf("last message role = %s, want user with tool results", last.Role)
	}
	return last.Content
}

func TestChatRunsToolsAndLoops(t *testing.T) {
	thinking := llm.Block{Type: llm.BlockThinking, Text: "", Signature: "sig"}
	f := &fakeProvider{script: []*llm.Response{
		asksFor(thinking, toolUse("tu_1", "read_file")),
		says("it prints hi"),
	}}
	read := &fakeTool{name: "read_file", out: "package main"}
	s := newToolSession(t, f, read)

	var events []string
	res, err := s.Chat(ctx, "what does a.go do?", Events{
		ToolCall:   func(c ToolCall) { events = append(events, "call "+c.Name) },
		ToolResult: func(c ToolCall, r ToolResult) { events = append(events, "result "+r.Text) },
	})
	if err != nil {
		t.Fatal(err)
	}

	if res.Reply != "it prints hi" || res.Steps != 2 || res.ToolCalls != 1 || res.Usage != (llm.Usage{InputTokens: 40, OutputTokens: 9}) {
		t.Errorf("result = %+v", res)
	}
	if len(read.calls) != 1 || read.calls[0] != `{"path":"a.go"}` {
		t.Errorf("tool calls = %v", read.calls)
	}
	if len(events) != 2 || events[0] != "call read_file" || events[1] != "result package main" {
		t.Errorf("events = %v", events)
	}
	if len(f.requests[0].Tools) != 1 || f.requests[0].Tools[0].Name != "read_file" {
		t.Errorf("tools sent = %+v", f.requests[0].Tools)
	}

	// The second request carries the assistant's tool call (thinking kept) and our result.
	second := f.requests[1].Messages
	if len(second) != 3 || second[1].Content[0].Signature != "sig" || second[1].Content[1].ID != "tu_1" {
		t.Fatalf("second request = %+v", second)
	}
	if r := second[2].Content[0]; r.Type != llm.BlockToolResult || r.ToolUseID != "tu_1" || r.Text != "package main" || r.IsError {
		t.Errorf("tool result = %+v", r)
	}
	if len(s.history) != 4 || s.Stats().Turns != 1 {
		t.Errorf("history = %d messages, turns = %d; want 4 and 1", len(s.history), s.Stats().Turns)
	}
}

func TestToolErrorsGoBackToTheModel(t *testing.T) {
	f := &fakeProvider{script: []*llm.Response{
		asksFor(toolUse("tu_1", "read_file"), toolUse("tu_2", "no_such_tool")),
		says("sorry"),
	}}
	s := newToolSession(t, f, &fakeTool{name: "read_file", err: errors.New("open a.go: no such file")})

	if _, err := s.Chat(ctx, "read it", noop); err != nil {
		t.Fatal(err)
	}
	got := lastResults(t, f)
	if len(got) != 2 {
		t.Fatalf("results = %+v, want both answered in one message", got)
	}
	if got[0].ToolUseID != "tu_1" || !got[0].IsError || got[0].Text != "open a.go: no such file" {
		t.Errorf("failed tool = %+v", got[0])
	}
	if got[1].ToolUseID != "tu_2" || !got[1].IsError {
		t.Errorf("unknown tool = %+v", got[1])
	}
}

func TestToolNeedingApprovalRunsOnlyWhenApproved(t *testing.T) {
	for _, tc := range []struct {
		name    string
		approve func(ToolCall) bool
		wantRun bool
	}{
		{"approved", func(ToolCall) bool { return true }, true},
		{"declined", func(ToolCall) bool { return false }, false},
		{"no approver", nil, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := &fakeProvider{script: []*llm.Response{asksFor(toolUse("tu_1", "write_file")), says("ok")}}
			write := &fakeTool{name: "write_file", approval: true, out: "written"}
			s := newToolSession(t, f, write)

			if _, err := s.Chat(ctx, "write it", Events{Approve: tc.approve}); err != nil {
				t.Fatal(err)
			}
			if ran := len(write.calls) == 1; ran != tc.wantRun {
				t.Errorf("ran = %v, want %v", ran, tc.wantRun)
			}
			if r := lastResults(t, f)[0]; r.IsError == tc.wantRun {
				t.Errorf("result = %+v", r)
			}
		})
	}
}

func TestAllApprovalsAreAskedBeforeAnyToolRuns(t *testing.T) {
	f := &fakeProvider{script: []*llm.Response{
		asksFor(toolUse("tu_1", "write_file"), toolUse("tu_2", "list_dir"), toolUse("tu_3", "write_file")),
		says("done"),
	}}
	write := &fakeTool{name: "write_file", approval: true, out: "written"}
	list := &fakeTool{name: "list_dir", out: "a.go"}
	s := newToolSession(t, f, write, list)

	var asked []string
	approve := func(c ToolCall) bool {
		if len(write.calls)+len(list.calls) > 0 {
			t.Error("a tool ran before every approval was answered")
		}
		asked = append(asked, c.ID)
		return c.ID == "tu_1" // approve the first write, decline the second
	}
	if _, err := s.Chat(ctx, "edit twice", Events{Approve: approve}); err != nil {
		t.Fatal(err)
	}

	if len(asked) != 2 || asked[0] != "tu_1" || asked[1] != "tu_3" {
		t.Errorf("approvals asked for %v, want tu_1 then tu_3 (list_dir needs none)", asked)
	}
	got := lastResults(t, f)
	if len(write.calls) != 1 || len(list.calls) != 1 || got[0].IsError || got[1].IsError || !got[2].IsError {
		t.Errorf("runs: write=%d list=%d, results=%+v", len(write.calls), len(list.calls), got)
	}
	for i, id := range []string{"tu_1", "tu_2", "tu_3"} {
		if got[i].ToolUseID != id {
			t.Errorf("result %d is for %s, want %s (order must match the calls)", i, got[i].ToolUseID, id)
		}
	}
}

func TestChatStopsAtStepLimit(t *testing.T) {
	f := &fakeProvider{}
	for range maxSteps + 5 {
		f.script = append(f.script, asksFor(toolUse("tu", "read_file")))
	}
	read := &fakeTool{name: "read_file", out: "x"}
	s := newToolSession(t, f, read)

	res, err := s.Chat(ctx, "loop forever", noop)
	if err != nil {
		t.Fatal(err)
	}
	if !res.StepLimit || res.Steps != maxSteps || len(f.requests) != maxSteps || len(read.calls) != maxSteps-1 {
		t.Fatalf("steplimit=%v steps=%d requests=%d runs=%d", res.StepLimit, res.Steps, len(f.requests), len(read.calls))
	}
	last := s.history[len(s.history)-1]
	if last.Role != llm.RoleUser || !last.Content[0].IsError {
		t.Errorf("last saved message = %+v, want refused tool results so the history stays valid", last)
	}
}

func TestFailedRequestMidLoopSavesNothing(t *testing.T) {
	f := &fakeProvider{script: []*llm.Response{asksFor(toolUse("tu_1", "read_file"))}, streamErr: errors.New("overloaded")}
	s := newToolSession(t, f, &fakeTool{name: "read_file", out: "x"})

	if _, err := s.Chat(ctx, "read it", noop); err == nil {
		t.Fatal("want the stream error")
	}
	if len(s.history) != 0 {
		t.Errorf("history = %d messages, want the failed turn discarded", len(s.history))
	}
}

func TestNewSessionRejectsDuplicateTools(t *testing.T) {
	_, err := NewSession(&fakeProvider{}, Config{CtxLimit: 10, Tools: []Tool{&fakeTool{name: "x"}, &fakeTool{name: "x"}}})
	if !errors.Is(err, ErrDuplicateTool) {
		t.Errorf("err = %v, want ErrDuplicateTool", err)
	}
}

func TestCompactNeverSplitsAToolCall(t *testing.T) {
	f := &fakeProvider{summary: "earlier: asked about a.go"}
	s := newToolSession(t, f)
	user := func(text string) llm.Message { return llm.TextMessage(llm.RoleUser, text) }
	bot := func(text string) llm.Message { return llm.TextMessage(llm.RoleAssistant, text) }
	s.history = []llm.Message{
		user("A"), bot("a"),
		user("B"),
		{Role: llm.RoleAssistant, Content: []llm.Block{toolUse("tu_1", "read_file")}},
		{Role: llm.RoleUser, Content: []llm.Block{{Type: llm.BlockToolResult, ToolUseID: "tu_1", Text: "package main"}}},
		bot("b"),
		user("C"), bot("c"),
	}

	c, err := s.Compact(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if c.Summarized != 2 || c.Kept != 6 || s.history[0].Text() != "B" {
		t.Fatalf("result = %+v, first kept = %+v; want turns B and C kept whole", c, s.history[0])
	}

	// Compact again: only turn A's place is gone, so B (with its tool pair) goes to the summary.
	s.history = append(s.history, user("D"), bot("d"))
	if _, err := s.Compact(ctx); err != nil {
		t.Fatal(err)
	}
	body := f.requests[len(f.requests)-1].Messages[0].Text()
	if !strings.Contains(body, `[called read_file {"path":"a.go"}]`) || !strings.Contains(body, "[tool result: package main]") {
		t.Errorf("transcript must show tool calls and results:\n%s", body)
	}
	if s.history[0].Text() != "C" {
		t.Errorf("first kept = %q, want C", s.history[0].Text())
	}
}

// Live finding: after compaction the API rejected kept thinking blocks with "Invalid
// signature: the block is bound to a different conversation".
func TestCompactDropsThinkingFromKeptTurns(t *testing.T) {
	s := newToolSession(t, &fakeProvider{summary: "earlier stuff"})
	thinking := llm.Block{Type: llm.BlockThinking, Text: "hmm", Signature: "sig"}
	s.history = []llm.Message{
		llm.TextMessage(llm.RoleUser, "A"), llm.TextMessage(llm.RoleAssistant, "a"),
		llm.TextMessage(llm.RoleUser, "B"),
		{Role: llm.RoleAssistant, Content: []llm.Block{thinking, toolUse("tu_1", "read_file")}},
		{Role: llm.RoleUser, Content: []llm.Block{{Type: llm.BlockToolResult, ToolUseID: "tu_1", Text: "x"}}},
		{Role: llm.RoleAssistant, Content: []llm.Block{thinking}}, // thinking only: nothing left after the drop
		llm.TextMessage(llm.RoleUser, "C"),
		{Role: llm.RoleAssistant, Content: []llm.Block{thinking, {Type: llm.BlockText, Text: "c"}}},
	}
	original := s.history

	if _, err := s.Compact(ctx); err != nil {
		t.Fatal(err)
	}
	for i, m := range s.history {
		if len(m.Content) == 0 {
			t.Errorf("message %d is empty", i)
		}
		for _, b := range m.Content {
			if b.Type == llm.BlockThinking {
				t.Errorf("message %d still has a thinking block", i)
			}
		}
	}
	if len(s.history) != 5 || s.history[1].Content[0].ID != "tu_1" || s.history[4].Text() != "c" {
		t.Errorf("kept = %+v, want B's tool pair and C with only thinking removed", s.history)
	}
	if original[7].Content[0].Type != llm.BlockThinking {
		t.Error("compaction must not modify the old history's messages in place")
	}
}

type previewTool struct{ fakeTool }

func (previewTool) Preview(in json.RawMessage) string { return "will change " + string(in) }

func TestToolCallCarriesPreview(t *testing.T) {
	f := &fakeProvider{script: []*llm.Response{asksFor(toolUse("tu_1", "write_file"), toolUse("tu_2", "read_file")), says("ok")}}
	s := newToolSession(t, f, &previewTool{fakeTool{name: "write_file", approval: true}}, &fakeTool{name: "read_file"})

	var previews []string
	_, err := s.Chat(ctx, "go", Events{
		ToolCall: func(c ToolCall) { previews = append(previews, c.Preview) },
		Approve:  func(c ToolCall) bool { return c.Preview != "" },
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(previews) != 2 || previews[0] != `will change {"path":"a.go"}` || previews[1] != "" {
		t.Errorf("previews = %q", previews)
	}
}

// Live finding: with a 2000-token budget and a 4 KB file read in each of the kept turns,
// compaction ran every turn and the context kept growing (112% -> 306%).
func TestCompactClearsOldToolResultsAndKeepsLatest(t *testing.T) {
	f := &fakeProvider{summary: "earlier stuff"}
	s, err := NewSession(f, Config{CtxLimit: 2000})
	if err != nil {
		t.Fatal(err)
	}
	big := strings.Repeat("x", 3000)
	toolTurn := func(name, id string) []llm.Message {
		return []llm.Message{
			llm.TextMessage(llm.RoleUser, name),
			{Role: llm.RoleAssistant, Content: []llm.Block{toolUse(id, "read_file")}},
			{Role: llm.RoleUser, Content: []llm.Block{{Type: llm.BlockToolResult, ToolUseID: id, Text: big}}},
			llm.TextMessage(llm.RoleAssistant, "done "+name),
		}
	}

	// Two kept turns fit once the older one's result is cleared.
	s.history = slices.Concat(toolTurn("A", "tu_a"), toolTurn("B", "tu_b"), toolTurn("C", "tu_c"))
	if _, err := s.Compact(ctx); err != nil {
		t.Fatal(err)
	}
	if len(s.history) != 8 || s.history[0].Text() != "B" {
		t.Fatalf("kept %d messages starting %q, want turns B and C", len(s.history), s.history[0].Text())
	}
	if r := s.history[2].Content[0].Text; !strings.HasPrefix(r, "[cleared to save context: 3000 bytes") {
		t.Errorf("older kept result = %.40q..., want it cleared", r)
	}
	if r := s.history[6].Content[0].Text; r != big {
		t.Error("the latest turn's tool result must be kept whole")
	}

	// When the latest turn alone is big, the older one goes to the summary entirely.
	s.history = slices.Concat(toolTurn("C", "tu_c"), toolTurn("D", "tu_d"))
	s.history[5].Content[0].Text = strings.Repeat("y", 5000)
	if _, err := s.Compact(ctx); err != nil {
		t.Fatal(err)
	}
	if len(s.history) != 4 || s.history[0].Text() != "D" {
		t.Errorf("kept %d messages starting %q, want only turn D", len(s.history), s.history[0].Text())
	}
}

func TestWorkingMarksEveryWait(t *testing.T) {
	f := &fakeProvider{script: []*llm.Response{asksFor(toolUse("tu_1", "read_file")), says("ok")}}
	s := newToolSession(t, f, &fakeTool{name: "read_file"})

	var labels []string
	if _, err := s.Chat(ctx, "go", Events{Working: func(l string) { labels = append(labels, l) }}); err != nil {
		t.Fatal(err)
	}
	if got := strings.Join(labels, ","); got != "thinking,running read_file,thinking" {
		t.Errorf("labels = %s", got)
	}
}
