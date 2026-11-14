package main

import (
	"bytes"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"net/http"
	"os"
	"strings"
)

type Message struct {
	Role    string `json:"role"`
	Content string `json:"content"`
}

type Request struct {
	Model     string    `json:"model"`
	MaxTokens int       `json:"max_tokens"`
	Messages  []Message `json:"messages"`
}
type Response struct {
	Model      string  `json:"model"`
	StopReason string  `json:"stop_reason"`
	Usage      Usage   `json:"usage"`
	Content    []Block `json:"content"`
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

func main() {
	m := flag.String("m", "claude-opus-5-5", "<model-name>")
	flag.Parse()
	history := []Message{}

	p := flag.Arg(0)

	if strings.TrimSpace(p) == "" || flag.NArg() != 1 {
		flag.Usage()
		os.Exit(2)
	}
	history = append(history, Message{Role: "user", Content: p})

	ak := strings.TrimSpace(os.Getenv("ANTHROPIC_API_KEY"))
	if ak == "" {
		fmt.Fprintln(os.Stderr, "ANTHROPIC_API_KEY is not set (export it in your shell)")
		os.Exit(1)
	}

	base := strings.TrimSpace(os.Getenv("ANTHROPIC_BASE_URL"))
	if base == "" {
		base = "https://api.anthropic.com"
	}
	url := strings.TrimRight(base, "/") + "/v1/messages"

	r, err := send(url, ak, *m, history)
	if err != nil {
		fmt.Fprintln(os.Stderr, "request error:", err)
		os.Exit(1)
	}

	for _, v := range r.Content {
		if v.Type == "text" {
			fmt.Println(v.Text)
		}
	}
	fmt.Fprintf(os.Stderr, "\nStop Reason: %s\n", r.StopReason)
	if r.StopReason == "max_tokens" {
		fmt.Fprintln(os.Stderr, "warning: answer cut off (hit max_tokens)")
	}

	fmt.Fprintf(os.Stderr, "\nUsage: input tokens: %d output tokens: %d\n", r.Usage.InputTokens, r.Usage.OutputTokens)
}

func send(url, key, model string, history []Message) (*Response, error) {
	b := Request{Model: model, MaxTokens: 16000, Messages: history}
	bm, err := json.Marshal(b)
	if err != nil {
		return nil, fmt.Errorf("encode request: %w", err)
	}

	req, err := http.NewRequest("POST", url, bytes.NewReader(bm))
	if err != nil {
		return nil, fmt.Errorf("build request: %w", err)
	}
	req.Header.Set("x-api-key", key)
	req.Header.Set("anthropic-version", "2026-10-21")
	req.Header.Set("content-type", "application/json")

	res, err := http.DefaultClient.Do(req)
	if err != nil {
		return nil, fmt.Errorf("send request: %w", err)
	}
	defer res.Body.Close()

	data, err := io.ReadAll(res.Body)
	if err != nil {
		return nil, fmt.Errorf("read response: %w", err)
	}

	if res.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("API error %d: %s", res.StatusCode, data)
	}

	var r Response
	if err := json.Unmarshal(data, &r); err != nil {
		return nil, fmt.Errorf("parse response: %w", err)
	}
	return &r, nil
}
