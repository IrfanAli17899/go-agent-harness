package main

import (
	"bufio"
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
	System    string    `json:"system,omitempty"`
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

func (r *Response) Text() string {
	var t strings.Builder
	for _, b := range r.Content {
		if b.Type == "text" {
			t.WriteString(b.Text)
		}
	}
	return t.String()
}

func main() {
	m := flag.String("m", "claude-opus-5-5", "<model-name>")
	s := flag.String("s", "", "<system-prompt>")
	flag.Parse()

	history := []Message{}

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

	scanner := bufio.NewScanner(os.Stdin)

	for {
		fmt.Fprint(os.Stderr, "> ")
		if !scanner.Scan() {
			fmt.Fprintln(os.Stderr)
			break
		}

		line := strings.TrimSpace(scanner.Text())
		if line == "" {
			continue
		}
		if line == "exit" {
			break
		}

		user := Message{Role: "user", Content: line}
		r, err := send(url, ak, *m, *s, append(history, user))
		if err != nil {
			fmt.Fprintln(os.Stderr, "request error:", err)
			continue
		}

		reply := r.Text()
		if r.StopReason == "max_tokens" {
			fmt.Fprintln(os.Stderr, "warning: answer cut off (hit max_tokens)")
		}
		if reply == "" {
			fmt.Fprintln(os.Stderr, "empty reply, the model used all its tokens thinking; message not saved")
			continue
		}

		fmt.Println(reply)
		history = append(history, user, Message{Role: "assistant", Content: reply})

		fmt.Fprintf(os.Stderr, "\nStop Reason: %s\nUsage: input tokens: %d output tokens: %d\n\n", r.StopReason, r.Usage.InputTokens, r.Usage.OutputTokens)
	}

	if err := scanner.Err(); err != nil {
		fmt.Fprintln(os.Stderr, "Scanning err:", err)
		os.Exit(1)
	}

}

func send(url, key, model, system string, messages []Message) (*Response, error) {
	b := Request{Model: model, MaxTokens: 16000, Messages: messages, System: system}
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
