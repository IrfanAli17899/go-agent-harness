package anthropic

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/IrfanAli17899/go-agent-harness/internal/httpjson"
	"github.com/IrfanAli17899/go-agent-harness/internal/llm"
)

var ctx = context.Background()

// sse writes each event as an SSE "data:" line.
func sse(w http.ResponseWriter, events ...string) {
	w.Header().Set("content-type", "text/event-stream")
	for _, e := range events {
		fmt.Fprintf(w, "event: x\ndata: %s\n\n", e)
	}
}

func newTestClient(t *testing.T, h http.HandlerFunc) *Client {
	t.Helper()
	srv := httptest.NewServer(h)
	t.Cleanup(srv.Close)
	return New(srv.URL, "test-key")
}

func TestNewBaseURL(t *testing.T) {
	cases := map[string]string{
		"":                        DefaultBaseURL,
		"  ":                      DefaultBaseURL,
		"http://localhost:1234/":  "http://localhost:1234",
		" http://localhost:1234 ": "http://localhost:1234",
	}
	for in, want := range cases {
		if got := New(in, "k").base; got != want {
			t.Errorf("New(%q).base = %q, want %q", in, got, want)
		}
	}
}

func TestFromEnv(t *testing.T) {
	vars := map[string]string{"ANTHROPIC_API_KEY": " k ", "ANTHROPIC_BASE_URL": "http://localhost:1234/"}
	p, err := FromEnv(func(k string) string { return vars[k] })
	if err != nil {
		t.Fatal(err)
	}
	if c := p.(*Client); c.key != "k" || c.base != "http://localhost:1234" {
		t.Errorf("key=%q base=%q", c.key, c.base)
	}

	if _, err := FromEnv(func(string) string { return "" }); err == nil {
		t.Error("want an error when ANTHROPIC_API_KEY is missing")
	}
}

func userReq(text string) llm.Request {
	return llm.Request{Model: "m", Messages: []llm.Message{llm.TextMessage(llm.RoleUser, text)}}
}

func TestStreamAssemblesTextThinkingAndUsage(t *testing.T) {
	c := newTestClient(t, func(w http.ResponseWriter, r *http.Request) {
		sse(w,
			`{"type":"message_start","message":{"usage":{"input_tokens":12}}}`,
			`{"type":"content_block_start","index":0,"content_block":{"type":"thinking","thinking":"","signature":""}}`,
			`{"type":"content_block_delta","index":0,"delta":{"type":"thinking_delta","thinking":"hmm"}}`,
			`{"type":"content_block_delta","index":0,"delta":{"type":"signature_delta","signature":"sig"}}`,
			`{"type":"content_block_stop","index":0}`,
			`{"type":"content_block_start","index":1,"content_block":{"type":"text","text":""}}`,
			`{"type":"content_block_delta","index":1,"delta":{"type":"text_delta","text":"Hel"}}`,
			`{"type":"content_block_delta","index":1,"delta":{"type":"text_delta","text":""}}`,
			`{"type":"content_block_delta","index":1,"delta":{"type":"text_delta","text":"lo"}}`,
			`{"type":"content_block_stop","index":1}`,
			`{"type":"message_delta","delta":{"stop_reason":"end_turn"},"usage":{"output_tokens":5}}`,
		)
	})

	var got []string
	r, err := c.Stream(ctx, userReq("hi"), func(k llm.Kind, s string) {
		got = append(got, fmt.Sprintf("%d:%s", k, s))
	})
	if err != nil {
		t.Fatal(err)
	}

	if r.Text() != "Hello" {
		t.Errorf("text = %q, want Hello", r.Text())
	}
	if r.StopReason != llm.StopEndTurn || r.Usage != (llm.Usage{InputTokens: 12, OutputTokens: 5}) {
		t.Errorf("got stop=%q usage=%+v", r.StopReason, r.Usage)
	}
	want := []string{
		fmt.Sprintf("%d:hmm", llm.KindThinking),
		fmt.Sprintf("%d:Hel", llm.KindText),
		fmt.Sprintf("%d:lo", llm.KindText),
	}
	if strings.Join(got, ",") != strings.Join(want, ",") {
		t.Errorf("deltas = %v, want %v (empty chunks must be skipped)", got, want)
	}
	wantBlocks := []llm.Block{
		{Type: llm.BlockThinking, Text: "hmm", Signature: "sig"},
		{Type: llm.BlockText, Text: "Hello"},
	}
	if fmt.Sprint(r.Content) != fmt.Sprint(wantBlocks) {
		t.Errorf("content = %+v, want %+v (thinking must keep its signature)", r.Content, wantBlocks)
	}
}

func TestStreamAcceptsDataWithoutASpace(t *testing.T) {
	c := newTestClient(t, func(w http.ResponseWriter, r *http.Request) {
		sse(w,
			`{"type":"content_block_start","index":0,"content_block":{"type":"text","text":""}}`,
			`{"type":"content_block_delta","index":0,"delta":{"type":"text_delta","text":"Hello"}}`,
		)
		// A compact data field between ordinary events must not lose a delta.
		fmt.Fprint(w, `data:

data:{"type":"content_block_delta","index":0,"delta":{"type":"text_delta","text":" world"}}

data: {"type":"message_delta","delta":{"stop_reason":"end_turn"}}

`)
	})

	var deltas strings.Builder
	r, err := c.Stream(ctx, userReq("hi"), func(_ llm.Kind, text string) {
		deltas.WriteString(text)
	})
	if err != nil {
		t.Fatal(err)
	}
	if r.Text() != "Hello world" || deltas.String() != "Hello world" {
		t.Fatalf("text = %q, deltas = %q, want Hello world", r.Text(), deltas.String())
	}
}

func TestStreamAssemblesToolUse(t *testing.T) {
	c := newTestClient(t, func(w http.ResponseWriter, r *http.Request) {
		sse(w,
			`{"type":"message_start","message":{"usage":{"input_tokens":20}}}`,
			`{"type":"content_block_start","index":0,"content_block":{"type":"tool_use","id":"tu_1","name":"read_file","input":{}}}`,
			`{"type":"content_block_delta","index":0,"delta":{"type":"input_json_delta","partial_json":"{\"path\":"}}`,
			`{"type":"content_block_delta","index":0,"delta":{"type":"input_json_delta","partial_json":" \"a.go\"}"}}`,
			`{"type":"content_block_stop","index":0}`,
			`{"type":"content_block_start","index":1,"content_block":{"type":"tool_use","id":"tu_2","name":"list_dir","input":{}}}`,
			`{"type":"content_block_stop","index":1}`,
			`{"type":"message_delta","delta":{"stop_reason":"tool_use"},"usage":{"output_tokens":9}}`,
		)
	})
	r, err := c.Stream(ctx, userReq("read a.go"), func(llm.Kind, string) {})
	if err != nil {
		t.Fatal(err)
	}
	uses := r.ToolUses()
	if r.StopReason != llm.StopToolUse || len(uses) != 2 {
		t.Fatalf("stop=%q uses=%+v, want tool_use with 2 calls", r.StopReason, uses)
	}
	if uses[0].ID != "tu_1" || uses[0].Name != "read_file" || string(uses[0].Input) != `{"path": "a.go"}` {
		t.Errorf("first call = %+v %s", uses[0], uses[0].Input)
	}
	if string(uses[1].Input) != "{}" {
		t.Errorf("call with no input deltas has input %s, want {}", uses[1].Input)
	}
}

func TestStreamDropsTruncatedToolUse(t *testing.T) {
	c := newTestClient(t, func(w http.ResponseWriter, r *http.Request) {
		sse(w,
			`{"type":"message_start","message":{"usage":{"input_tokens":20}}}`,
			`{"type":"content_block_start","index":0,"content_block":{"type":"text","text":""}}`,
			`{"type":"content_block_delta","index":0,"delta":{"type":"text_delta","text":"Reading"}}`,
			`{"type":"content_block_stop","index":0}`,
			`{"type":"content_block_start","index":1,"content_block":{"type":"tool_use","id":"tu_1","name":"read_file","input":{}}}`,
			`{"type":"content_block_delta","index":1,"delta":{"type":"input_json_delta","partial_json":"{\"path\": \"a."}}`,
			`{"type":"message_delta","delta":{"stop_reason":"max_tokens"},"usage":{"output_tokens":9}}`,
		)
	})
	r, err := c.Stream(ctx, userReq("read a.go"), func(llm.Kind, string) {})
	if err != nil {
		t.Fatal(err)
	}
	if len(r.ToolUses()) != 0 || r.Text() != "Reading" {
		t.Errorf("content = %+v, want the text kept and the cut-off tool call dropped", r.Content)
	}
}

func TestToWireBlocks(t *testing.T) {
	req := llm.Request{
		Model: "m",
		Tools: []llm.Tool{{Name: "read_file", Description: "Read a file", InputSchema: json.RawMessage(`{"type":"object"}`)}},
		Messages: []llm.Message{
			llm.TextMessage(llm.RoleUser, "read a.go"),
			{Role: llm.RoleAssistant, Content: []llm.Block{
				{Type: llm.BlockThinking, Text: "", Signature: "sig"},
				{Type: llm.BlockToolUse, ID: "tu_1", Name: "read_file", Input: json.RawMessage(`{"path":"a.go"}`)},
			}},
			{Role: llm.RoleUser, Content: []llm.Block{
				{Type: llm.BlockToolResult, ToolUseID: "tu_1", Text: "no such file", IsError: true},
			}},
		},
	}
	b, err := json.Marshal(toWire(req))
	if err != nil {
		t.Fatal(err)
	}
	want := `{"model":"m","messages":[` +
		`{"role":"user","content":[{"type":"text","text":"read a.go"}]},` +
		`{"role":"assistant","content":[{"type":"thinking","thinking":"","signature":"sig"},` +
		`{"type":"tool_use","id":"tu_1","name":"read_file","input":{"path":"a.go"}}]},` +
		`{"role":"user","content":[{"type":"tool_result","tool_use_id":"tu_1","content":"no such file","is_error":true}]}],` +
		`"tools":[{"name":"read_file","description":"Read a file","input_schema":{"type":"object"}}]}`
	if string(b) != want {
		t.Errorf("body =\n%s\nwant\n%s", b, want)
	}
}

func TestStreamWithoutStopReasonIsAnError(t *testing.T) {
	c := newTestClient(t, func(w http.ResponseWriter, r *http.Request) {
		sse(w,
			`{"type":"message_start","message":{"usage":{"input_tokens":3}}}`,
			`{"type":"content_block_start","index":0,"content_block":{"type":"text","text":""}}`,
			`{"type":"content_block_delta","index":0,"delta":{"type":"text_delta","text":"cut"}}`,
		)
	})
	if _, err := c.Stream(ctx, userReq("hi"), func(llm.Kind, string) {}); err == nil {
		t.Fatal("want error for a stream that ends without stop_reason")
	}
}

func TestStreamErrorEvent(t *testing.T) {
	c := newTestClient(t, func(w http.ResponseWriter, r *http.Request) {
		sse(w, `{"type":"error","error":{"type":"overloaded_error","message":"busy"}}`)
	})
	_, err := c.Stream(ctx, userReq("hi"), func(llm.Kind, string) {})
	if err == nil || !strings.Contains(err.Error(), "overloaded_error") {
		t.Fatalf("err = %v, want overloaded_error", err)
	}
}

func TestNon200IsStatusError(t *testing.T) {
	c := newTestClient(t, func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, `{"error":"bad key"}`, http.StatusUnauthorized)
	})
	_, err := c.Complete(ctx, userReq("hi"))

	var se *httpjson.StatusError
	if !errors.As(err, &se) || se.Status != http.StatusUnauthorized {
		t.Fatalf("err = %v, want *httpjson.StatusError with 401", err)
	}
}

func TestCompleteSendsWireFormat(t *testing.T) {
	var got map[string]any
	c := newTestClient(t, func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("x-api-key") != "test-key" || r.Header.Get("anthropic-version") != apiVersion {
			http.Error(w, "missing headers", http.StatusBadRequest)
			return
		}
		json.NewDecoder(r.Body).Decode(&got)
		fmt.Fprint(w, `{"stop_reason":"max_tokens","usage":{"input_tokens":4,"output_tokens":1},
			"content":[{"type":"thinking","thinking":"x"},{"type":"text","text":"ok"}]}`)
	})

	req := userReq("hi")
	req.System, req.MaxTokens, req.Thinking = "be terse", 50, true
	r, err := c.Complete(ctx, req)
	if err != nil {
		t.Fatal(err)
	}

	wantBody := `{"max_tokens":50,"messages":[{"content":[{"text":"hi","type":"text"}],"role":"user"}],` +
		`"model":"m","system":"be terse","thinking":{"display":"summarized","type":"adaptive"}}`
	if b, _ := json.Marshal(got); string(b) != wantBody {
		t.Errorf("body =\n%s\nwant\n%s", b, wantBody)
	}
	if r.Text() != "ok" || len(r.Content) != 2 || r.Content[0].Type != llm.BlockThinking || r.StopReason != llm.StopMaxTokens {
		t.Errorf("response = %+v, want thinking kept, text ok, and max_tokens", r)
	}
}

func TestCountTokens(t *testing.T) {
	cases := []struct {
		name    string
		handler http.HandlerFunc
		want    int
		wantErr error
	}{
		{"endpoint present", func(w http.ResponseWriter, r *http.Request) { fmt.Fprint(w, `{"input_tokens":42}`) }, 42, nil},
		{"404 means unsupported", http.NotFound, 0, llm.ErrUnsupported},
		{"200 without a count means unsupported", func(w http.ResponseWriter, r *http.Request) {
			fmt.Fprint(w, `{"error":"unexpected endpoint"}`)
		}, 0, llm.ErrUnsupported},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			n, err := newTestClient(t, tc.handler).CountTokens(ctx, userReq("hi"))
			if n != tc.want || !errors.Is(err, tc.wantErr) {
				t.Errorf("got %d, %v; want %d, %v", n, err, tc.want, tc.wantErr)
			}
		})
	}
}

func TestCountTokensDoesNotHideAuthErrors(t *testing.T) {
	c := newTestClient(t, func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, "nope", http.StatusUnauthorized)
	})
	if _, err := c.CountTokens(ctx, userReq("hi")); errors.Is(err, llm.ErrUnsupported) || err == nil {
		t.Fatalf("err = %v, want a real error, not ErrUnsupported (a bad key must not trigger a billed probe)", err)
	}
}

func TestStreamRejectsBadBlockIndex(t *testing.T) {
	for _, index := range []string{"-1", "7"} {
		c := newTestClient(t, func(w http.ResponseWriter, r *http.Request) {
			sse(w, `{"type":"content_block_delta","index":`+index+`,"delta":{"type":"text_delta","text":"x"}}`)
		})
		if _, err := c.Stream(ctx, userReq("hi"), func(llm.Kind, string) {}); err == nil || !strings.Contains(err.Error(), "unknown content block") {
			t.Errorf("index %s: err = %v", index, err)
		}
	}
}

func TestKeyIsNotSentToAnotherOrigin(t *testing.T) {
	var leaked string
	other := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { leaked = r.Header.Get("x-api-key") }))
	defer other.Close()
	c := newTestClient(t, func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, other.URL, http.StatusTemporaryRedirect)
	})
	if _, err := c.Complete(ctx, userReq("hi")); err == nil || leaked != "" {
		t.Errorf("err = %v, other server got key %q", err, leaked)
	}
}
