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

type Block struct {
	Type     string `json:"type"`
	Thinking string `json:"thinking"`
	Text     string `json:"text"`
}

type Usage struct {
	InputTokens  int `json:"input_tokens"`
	OutputTokens int `json:"output_tokens"`
}

type Kind int

const (
	KindNone Kind = iota
	KindThinking
	KindText
)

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
	m := flag.String("model", "claude-haiku-5-5", "<model-name>")
	s := flag.String("system", "", "<system-prompt>")
	t := flag.Bool("think", false, "stream the model's thinking to stderr (dimmed)")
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
	var turn, totalIn, totalOut int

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
		lastKind := KindNone
		r, err := send(url, ak, *m, *s, *t, append(history, user),
			func(kind Kind, chunk string) {
				if kind != lastKind {
					if lastKind != KindNone {
						fmt.Fprintln(os.Stderr)
					}
					if kind == KindThinking {
						fmt.Fprint(os.Stderr, "\033[2mThinking: \033[0m")
					}
					lastKind = kind
				}

				switch kind {
				case KindThinking:
					fmt.Fprint(os.Stderr, "\033[2m"+chunk+"\033[0m")
				case KindText:
					fmt.Print(chunk)
				}

			})

		fmt.Println() // adding a new line
		if err != nil {
			fmt.Fprintln(os.Stderr, "request error:", err)
			continue
		}

		turn++
		totalIn += r.Usage.InputTokens
		totalOut += r.Usage.OutputTokens

		fmt.Fprintf(os.Stderr, "\n[turn %d] in %d  out %d  |  session: in %d  out %d\n\n",
			turn, r.Usage.InputTokens, r.Usage.OutputTokens, totalIn, totalOut)

		if r.StopReason != "end_turn" && r.StopReason != "max_tokens" {
			fmt.Fprintln(os.Stderr, "stop reason:", r.StopReason)
		}

		reply := r.Text()
		if r.StopReason == "max_tokens" {
			fmt.Fprintln(os.Stderr, "warning: answer cut off (hit max_tokens)")
		}
		if reply == "" {
			fmt.Fprintln(os.Stderr, "empty reply, the model used all its tokens thinking; message not saved")
			continue
		}

		history = append(history, user, Message{Role: "assistant", Content: reply})
	}

	if err := scanner.Err(); err != nil {
		fmt.Fprintln(os.Stderr, "Scanning err:", err)
		os.Exit(1)
	}

}

func send(url, key, model, system string, thinking bool, messages []Message, onDelta func(Kind, string)) (*Response, error) {
	b := Request{Model: model, MaxTokens: 16000, Messages: messages, System: system, Stream: true}
	if thinking {
		b.Thinking = Thinking{Type: "adaptive", Display: "summarized"}
	}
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

	if res.StatusCode != http.StatusOK {
		data, err := io.ReadAll(res.Body)
		if err != nil {
			return nil, fmt.Errorf("read response: %w", err)
		}
		return nil, fmt.Errorf("API error %d: %s", res.StatusCode, data)
	}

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
	return &r, nil
}
