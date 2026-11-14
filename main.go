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
	p := flag.Arg(0)

	if strings.TrimSpace(p) == "" || flag.NArg() != 1 {
		flag.Usage()
		os.Exit(2)
	}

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

	b := Request{Model: *m, MaxTokens: 16000, Messages: []Message{{Role: "user", Content: p}}}
	bm, err := json.Marshal(b)
	if err != nil {
		fmt.Fprintln(os.Stderr, "encode request:", err)
		os.Exit(1)
	}

	req, err := http.NewRequest("POST", url, bytes.NewReader(bm))
	if err != nil {
		fmt.Fprintln(os.Stderr, "build request:", err)
		os.Exit(1)
	}
	req.Header.Set("x-api-key", ak)
	req.Header.Set("anthropic-version", "2026-10-21")
	req.Header.Set("content-type", "application/json")

	res, err := http.DefaultClient.Do(req)
	if err != nil {
		fmt.Fprintln(os.Stderr, "send request:", err)
		os.Exit(1)
	}
	defer res.Body.Close()
	data, err := io.ReadAll(res.Body)

	if err != nil {
		fmt.Fprintln(os.Stderr, "read response:", err)
		os.Exit(1)
	}

	if res.StatusCode != http.StatusOK {
		fmt.Fprintln(os.Stderr, "request failed:", res.StatusCode, string(data))
		os.Exit(1)
	}

	var r Response

	if err := json.Unmarshal(data, &r); err != nil {
		fmt.Fprintln(os.Stderr, "error parsing response:", res.StatusCode, string(data))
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
