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
			`{"type":"content_block_delta","delta":{"type":"thinking_delta","thinking":"hmm"}}`,
			`{"type":"content_block_delta","delta":{"type":"text_delta","text":"Hel"}}`,
			`{"type":"content_block_delta","delta":{"type":"text_delta","text":""}}`,
			`{"type":"content_block_delta","delta":{"type":"text_delta","text":"lo"}}`,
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
}

func TestStreamWithoutStopReasonIsAnError(t *testing.T) {
	c := newTestClient(t, func(w http.ResponseWriter, r *http.Request) {
		sse(w,
			`{"type":"message_start","message":{"usage":{"input_tokens":3}}}`,
			`{"type":"content_block_delta","delta":{"type":"text_delta","text":"cut"}}`,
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
	if r.Text() != "ok" || len(r.Content) != 1 || r.StopReason != llm.StopMaxTokens {
		t.Errorf("response = %+v, want text-only blocks and max_tokens", r)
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
