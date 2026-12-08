package main

import (
	"bufio"
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
)

type Message struct {
	Role    string `json:"role"`
	Content string `json:"content"`
}

type Request struct {
	Model     string    `json:"model"`
	System    string    `json:"system,omitempty"`
	MaxTokens int       `json:"max_tokens,omitempty"`
	Messages  []Message `json:"messages"`
	Stream    bool      `json:"stream,omitempty"`
	Thinking  Thinking  `json:"thinking,omitzero"`
}

type Thinking struct {
	Type    string `json:"type"`
	Display string `json:"display,omitempty"`
}

type Response struct {
	Model      string  `json:"model"`
	StopReason string  `json:"stop_reason"`
	Usage      Usage   `json:"usage"`
	Content    []Block `json:"content"`
}

func (r *Response) Text() string {
	var t strings.Builder
	for _, b := range r.Content {
		if b.Type == "text" {
			t.WriteString(b.Text)
		}
	}
	return t.String()
}

type Block struct {
	Type     string `json:"type"`
	Thinking string `json:"thinking"`
	Text     string `json:"text"`
}

type Usage struct {
	InputTokens  int `json:"input_tokens"`
	OutputTokens int `json:"output_tokens"`
}

type Event struct {
	Type    string `json:"type"`
	Message struct {
		Usage Usage `json:"usage"`
	} `json:"message"`
	Delta struct {
		Type       string `json:"type"`
		Text       string `json:"text"`
		Thinking   string `json:"thinking"`
		StopReason string `json:"stop_reason"`
	} `json:"delta"`
	Usage Usage `json:"usage"`
	Error struct {
		Type    string `json:"type"`
		Message string `json:"message"`
	} `json:"error"`
}

var errNoCountEndpoint = errors.New("count_tokens not supported by this server")

// APIError is any non-200 reply. Check the status with errors.As.
type APIError struct {
	Status int
	Body   []byte
}

func (e *APIError) Error() string {
	return fmt.Sprintf("API error %d: %s", e.Status, e.Body)
}

// post sends body to base+path. It only returns a response on 200; anything else is an *APIError.
func (s *Session) post(path string, body any) (*http.Response, error) {
	bm, err := json.Marshal(body)
	if err != nil {
		return nil, fmt.Errorf("encode request: %w", err)
	}

	req, err := http.NewRequest("POST", s.base+path, bytes.NewReader(bm))
	if err != nil {
		return nil, fmt.Errorf("build request: %w", err)
	}
	req.Header.Set("x-api-key", s.key)
	req.Header.Set("anthropic-version", "2026-10-21")
	req.Header.Set("content-type", "application/json")

	res, err := http.DefaultClient.Do(req)
	if err != nil {
		return nil, fmt.Errorf("send request: %w", err)
	}

	if res.StatusCode != http.StatusOK {
		defer res.Body.Close()
		data, err := io.ReadAll(res.Body)
		if err != nil {
			return nil, fmt.Errorf("read response: %w", err)
		}
		return nil, &APIError{Status: res.StatusCode, Body: data}
	}
	return res, nil
}

// postJSON sends in to base+path and decodes a 200 reply into out.
func (s *Session) postJSON(path string, in, out any) error {
	res, err := s.post(path, in)
	if err != nil {
		return err
	}
	defer res.Body.Close()

	body, err := io.ReadAll(res.Body)
	if err != nil {
		return fmt.Errorf("read response: %w", err)
	}
	if err := json.Unmarshal(body, out); err != nil {
		return fmt.Errorf("decode %s: %w", path, err)
	}
	return nil
}

func (s *Session) send(b Request, onDelta func(Kind, string)) (*Response, error) {
	b.MaxTokens = 16000
	b.Stream = true

	res, err := s.post("/v1/messages", b)
	if err != nil {
		return nil, err
	}
	defer res.Body.Close()

	var text strings.Builder
	var r Response
	sc := bufio.NewScanner(res.Body)
	sc.Buffer(make([]byte, 0, 64*1024), 1024*1024)

	for sc.Scan() {
		line := sc.Text()
		data, found := strings.CutPrefix(line, "data: ")
		if !found {
			continue
		}

		var ev Event
		if err := json.Unmarshal([]byte(data), &ev); err != nil {
			return nil, fmt.Errorf("error in data parsing: %w", err)
		}

		switch ev.Type {
		case "message_start":
			r.Usage.InputTokens = ev.Message.Usage.InputTokens
		case "content_block_delta":
			switch ev.Delta.Type {
			case "text_delta":
				if ev.Delta.Text == "" {
					continue
				}
				onDelta(KindText, ev.Delta.Text)
				text.WriteString(ev.Delta.Text)
			case "thinking_delta":
				if ev.Delta.Thinking == "" {
					continue
				}
				onDelta(KindThinking, ev.Delta.Thinking)
			}
		case "message_delta":
			r.StopReason = ev.Delta.StopReason
			r.Usage.OutputTokens = ev.Usage.OutputTokens
		case "error":
			return nil, fmt.Errorf("stream error %s: %s", ev.Error.Type, ev.Error.Message)
		}
	}
	r.Content = []Block{{Type: "text", Text: text.String()}}
	if err := sc.Err(); err != nil {
		return nil, fmt.Errorf("API Scanning err: %w", err)
	}
	if r.StopReason == "" {
		return nil, errors.New("stream ended early: no stop_reason")
	}
	return &r, nil
}

// countTokens returns errNoCountEndpoint when the server lacks the endpoint.
// LM Studio answers 200 with an error body, so a missing count means missing endpoint.
func (s *Session) countTokens(b Request) (int, error) {
	var out struct {
		InputTokens int `json:"input_tokens"`
	}
	err := s.postJSON("/v1/messages/count_tokens", b, &out)

	var apiErr *APIError
	if errors.As(err, &apiErr) && apiErr.Status == http.StatusNotFound {
		return 0, errNoCountEndpoint
	}
	if err != nil {
		return 0, err
	}
	if out.InputTokens == 0 {
		return 0, errNoCountEndpoint
	}
	return out.InputTokens, nil
}

// probeTokens is a real, billed request: full input plus 1 output token.
func (s *Session) probeTokens(b Request) (int, error) {
	b.MaxTokens = 1
	var r Response
	if err := s.postJSON("/v1/messages", b, &r); err != nil {
		return 0, err
	}
	return r.Usage.InputTokens, nil
}

type Kind int

const (
	KindNone Kind = iota
	KindThinking
	KindText
)
