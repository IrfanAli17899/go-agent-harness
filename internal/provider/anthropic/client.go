package anthropic

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"

	"github.com/IrfanAli17899/go-agent-harness/internal/httpjson"
	"github.com/IrfanAli17899/go-agent-harness/internal/llm"
)

const (
	DefaultBaseURL = "https://api.anthropic.com"
	DefaultModel   = "claude-haiku-5-5"
	apiVersion     = "2026-10-21"
	maxStream      = 32 << 20 // bytes of one streamed reply; far above any real answer
)

// Client is an llm.Provider for servers that speak the Anthropic Messages API.
type Client struct {
	base, key string
	http      *http.Client
}

var _ llm.Provider = (*Client)(nil)

// New returns a client for base, or for DefaultBaseURL when base is empty.
func New(base, key string) *Client {
	base = strings.TrimRight(strings.TrimSpace(base), "/")
	if base == "" {
		base = DefaultBaseURL
	}
	return &Client{base: base, key: key, http: httpjson.NewClient()}
}

// FromEnv builds a client from ANTHROPIC_API_KEY and, if set, ANTHROPIC_BASE_URL.
func FromEnv(getenv func(string) string) (llm.Provider, error) {
	key := strings.TrimSpace(getenv("ANTHROPIC_API_KEY"))
	if key == "" {
		return nil, errors.New("ANTHROPIC_API_KEY is not set (export it in your shell)")
	}
	return New(getenv("ANTHROPIC_BASE_URL"), key), nil
}

// Complete sends a non-streaming request.
func (c *Client) Complete(ctx context.Context, req llm.Request) (*llm.Response, error) {
	var w response
	if err := httpjson.PostJSON(ctx, c.http, c.base+"/v1/messages", c.header(), toWire(req), &w); err != nil {
		return nil, err
	}
	return fromWire(w), nil
}

// Stream sends a streaming request, calls onDelta for every text or thinking chunk,
// and returns the assembled response (text only) once the stream ends.
func (c *Client) Stream(ctx context.Context, req llm.Request, onDelta func(llm.Kind, string)) (*llm.Response, error) {
	b := toWire(req)
	b.Stream = true

	res, err := httpjson.Post(ctx, c.http, c.base+"/v1/messages", c.header(), b)
	if err != nil {
		return nil, err
	}
	defer res.Body.Close()

	var w response
	var bufs []*strings.Builder // streamed text per content block, same index as w.Content
	sc := bufio.NewScanner(res.Body)
	sc.Buffer(make([]byte, 0, 64*1024), 1024*1024)

	size := 0
	for sc.Scan() {
		if size += len(sc.Bytes()); size > maxStream {
			return nil, fmt.Errorf("stream over %d bytes", maxStream)
		}
		data, found := strings.CutPrefix(sc.Text(), "data:")
		if !found || strings.TrimSpace(data) == "" {
			continue
		}

		var ev event
		if err := json.Unmarshal([]byte(data), &ev); err != nil {
			return nil, fmt.Errorf("error in data parsing: %w", err)
		}

		switch ev.Type {
		case "message_start":
			w.Usage.InputTokens = ev.Message.Usage.InputTokens
		case "content_block_start":
			if ev.Index != len(w.Content) {
				return nil, fmt.Errorf("content block %d started out of order", ev.Index)
			}
			w.Content = append(w.Content, ev.ContentBlock)
			bufs = append(bufs, &strings.Builder{})
		case "content_block_delta":
			if ev.Index < 0 || ev.Index >= len(w.Content) {
				return nil, fmt.Errorf("delta for unknown content block %d", ev.Index)
			}
			buf := bufs[ev.Index]
			switch ev.Delta.Type {
			case "text_delta":
				if ev.Delta.Text == "" {
					continue
				}
				onDelta(llm.KindText, ev.Delta.Text)
				buf.WriteString(ev.Delta.Text)
			case "thinking_delta":
				if ev.Delta.Thinking == "" {
					continue
				}
				onDelta(llm.KindThinking, ev.Delta.Thinking)
				buf.WriteString(ev.Delta.Thinking)
			case "signature_delta":
				w.Content[ev.Index].Signature += ev.Delta.Signature
			case "input_json_delta":
				buf.WriteString(ev.Delta.PartialJSON)
			}
		case "message_delta":
			w.StopReason = ev.Delta.StopReason
			w.Usage.OutputTokens = ev.Usage.OutputTokens
		case "error":
			return nil, fmt.Errorf("stream error %s: %s", ev.Error.Type, ev.Error.Message)
		}
	}
	if err := sc.Err(); err != nil {
		return nil, fmt.Errorf("API Scanning err: %w", err)
	}
	if w.StopReason == "" {
		return nil, errors.New("stream ended early: no stop_reason")
	}
	w.Content = finishBlocks(w.Content, bufs)
	return fromWire(w), nil
}

// finishBlocks moves each block's streamed text into place. A tool_use whose input is not
// valid JSON was cut off by max_tokens; it is dropped, because a tool_use without a
// matching tool_result makes the next request fail.
func finishBlocks(blocks []block, bufs []*strings.Builder) []block {
	out := blocks[:0]
	for i, b := range blocks {
		s := bufs[i].String()
		switch b.Type {
		case "text":
			b.Text = s
		case "thinking":
			b.Thinking = &s
		case "tool_use":
			if s == "" {
				s = "{}"
			}
			if !json.Valid([]byte(s)) {
				continue
			}
			b.Input = json.RawMessage(s)
		}
		out = append(out, b)
	}
	return out
}

// CountTokens returns llm.ErrUnsupported when the server lacks the endpoint.
// LM Studio answers 200 with an error body, so a missing count means missing endpoint.
func (c *Client) CountTokens(ctx context.Context, req llm.Request) (int, error) {
	var out struct {
		InputTokens int `json:"input_tokens"`
	}
	err := httpjson.PostJSON(ctx, c.http, c.base+"/v1/messages/count_tokens", c.header(), toWire(req), &out)

	var statusErr *httpjson.StatusError
	if errors.As(err, &statusErr) && statusErr.Status == http.StatusNotFound {
		return 0, llm.ErrUnsupported
	}
	if err != nil {
		return 0, err
	}
	if out.InputTokens == 0 {
		return 0, llm.ErrUnsupported
	}
	return out.InputTokens, nil
}

// header is the Anthropic auth and versioning every request carries.
func (c *Client) header() http.Header {
	h := http.Header{}
	h.Set("x-api-key", c.key)
	h.Set("anthropic-version", apiVersion)
	return h
}
