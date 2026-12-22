package mcp

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"time"
)

// protocolVersion is the MCP version we ask for. Servers may answer with an older one;
// the tool messages this client uses are the same in all of supportedVersions.
const protocolVersion = "2025-11-25"

var supportedVersions = []string{"2025-11-25", "2025-06-18", "2025-03-26", "2024-11-05"}

// maxAnswers bounds how many of the server's requests are answered at once.
const maxAnswers = 8

// Client is a connection to one MCP server. Requests are matched to responses by id, so
// several calls can be in flight on one connection.
type Client struct {
	Name   string // the server's name in the config
	Server string // the name the server gives itself

	t       Transport
	mu      sync.Mutex
	next    int64
	pending map[int64]chan message
	answers chan struct{} // slots for replies in progress; see readLoop
	done    chan struct{} // closed when the connection ends
	err     error         // why it ended; set before done closes
}

type message struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id,omitempty"`
	Method  string          `json:"method,omitempty"`
	Params  json.RawMessage `json:"params,omitempty"`
	Result  json.RawMessage `json:"result,omitempty"`
	Error   *rpcError       `json:"error,omitempty"`
}

type rpcError struct {
	Code    int    `json:"code"`
	Message string `json:"message"`
}

func (e *rpcError) Error() string { return fmt.Sprintf("%s (code %d)", e.Message, e.Code) }

// connect runs the MCP handshake over t: initialize, check the version, then the
// initialized notification. Only then may tools be listed or called.
func connect(ctx context.Context, name string, t Transport) (*Client, error) {
	c := &Client{Name: name, t: t, pending: map[int64]chan message{},
		answers: make(chan struct{}, maxAnswers), done: make(chan struct{})}
	go c.readLoop()

	var init struct {
		ProtocolVersion string `json:"protocolVersion"`
		ServerInfo      struct {
			Name string `json:"name"`
		} `json:"serverInfo"`
	}
	params := map[string]any{
		"protocolVersion": protocolVersion,
		"capabilities":    map[string]any{},
		"clientInfo":      map[string]string{"name": "go-agent-harness", "version": "0.1.0"},
	}
	if err := c.call(ctx, "initialize", params, &init); err != nil {
		c.Close()
		return nil, err
	}
	if !slices.Contains(supportedVersions, init.ProtocolVersion) {
		c.Close()
		return nil, fmt.Errorf("server speaks MCP %q; this client supports %s", init.ProtocolVersion, strings.Join(supportedVersions, ", "))
	}
	if v, ok := t.(versioned); ok {
		v.setProtocolVersion(init.ProtocolVersion)
	}
	c.Server = init.ServerInfo.Name
	if err := c.notify(ctx, "notifications/initialized"); err != nil {
		c.Close()
		return nil, err
	}
	return c, nil
}

func (c *Client) call(ctx context.Context, method string, params, out any) error {
	if err := c.stopped(); err != nil {
		return err
	}
	c.mu.Lock()
	c.next++
	id := c.next
	ch := make(chan message, 1)
	c.pending[id] = ch
	c.mu.Unlock()
	defer func() {
		c.mu.Lock()
		delete(c.pending, id)
		c.mu.Unlock()
	}()

	req := map[string]any{"jsonrpc": "2.0", "id": id, "method": method}
	if params != nil {
		req["params"] = params
	}
	b, err := json.Marshal(req)
	if err != nil {
		return err
	}
	if err := c.t.Send(ctx, b); err != nil {
		if err := c.stopped(); err != nil {
			return err // "server stopped: <why>" says more than a broken pipe
		}
		return fmt.Errorf("%s: %w", method, err)
	}

	select {
	case m := <-ch:
		if m.Error != nil {
			return fmt.Errorf("%s: %w", method, m.Error)
		}
		if out != nil {
			if err := json.Unmarshal(m.Result, out); err != nil {
				return fmt.Errorf("%s: bad result: %w", method, err)
			}
		}
		return nil
	case <-ctx.Done():
		return fmt.Errorf("%s: %w", method, ctx.Err())
	case <-c.done:
		return c.err
	}
}

// stopped returns why the connection ended, or nil while it is up.
func (c *Client) stopped() error {
	select {
	case <-c.done:
		return c.err
	default:
		return nil
	}
}

func (c *Client) notify(ctx context.Context, method string) error {
	b, _ := json.Marshal(map[string]any{"jsonrpc": "2.0", "method": method})
	return c.t.Send(ctx, b)
}

// readLoop routes everything the server sends: responses to their waiting call, requests
// to answer, and notifications (logs, "tools changed") to nowhere for now.
func (c *Client) readLoop() {
	for raw := range c.t.Recv() {
		var m message
		if json.Unmarshal(raw, &m) != nil {
			continue
		}
		switch {
		case m.Method != "" && len(m.ID) > 0:
			// A server that floods us with requests gets some of them ignored. Waiting for a
			// slot here instead would hold up the responses behind them.
			select {
			case c.answers <- struct{}{}:
				go func() {
					defer func() { <-c.answers }()
					c.answer(m)
				}()
			default:
			}
		case m.Method != "":
		default:
			var id int64
			if json.Unmarshal(m.ID, &id) != nil {
				continue
			}
			c.mu.Lock()
			ch := c.pending[id]
			delete(c.pending, id) // a second response with this id finds nobody, so ch <- m never blocks
			c.mu.Unlock()
			if ch != nil {
				ch <- m
			}
		}
	}
	err := fmt.Errorf("mcp server %s stopped", c.Name)
	if r, ok := c.t.(reasoner); ok && r.reason() != "" {
		err = fmt.Errorf("%w: %s", err, r.reason())
	}
	c.err = err
	close(c.done)
}

// answer replies to a request from the server. This client offers no capabilities
// (sampling, roots, elicitation), so only ping succeeds.
func (c *Client) answer(m message) {
	resp := map[string]any{"jsonrpc": "2.0", "id": m.ID}
	if m.Method == "ping" {
		resp["result"] = map[string]any{}
	} else {
		resp["error"] = rpcError{Code: -32601, Message: "method not found: " + m.Method}
	}
	b, _ := json.Marshal(resp)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	c.t.Send(ctx, b)
}

// ToolInfo is a tool as the server describes it. InputSchema is JSON Schema, the same
// shape the model API expects, so it passes through unchanged.
type ToolInfo struct {
	Name        string          `json:"name"`
	Description string          `json:"description"`
	InputSchema json.RawMessage `json:"inputSchema"`
}

// ListTools returns every tool the server offers, following pagination.
func (c *Client) ListTools(ctx context.Context) ([]ToolInfo, error) {
	var all []ToolInfo
	cursor := ""
	for range 100 {
		var params any
		if cursor != "" {
			params = map[string]string{"cursor": cursor}
		}
		var page struct {
			Tools      []ToolInfo `json:"tools"`
			NextCursor string     `json:"nextCursor"`
		}
		if err := c.call(ctx, "tools/list", params, &page); err != nil {
			return nil, err
		}
		all = append(all, page.Tools...)
		if page.NextCursor == "" {
			return all, nil
		}
		cursor = page.NextCursor
	}
	return nil, errors.New("tools/list: too many pages")
}

type content struct {
	Type     string `json:"type"`
	Text     string `json:"text"`
	MimeType string `json:"mimeType"`
	Data     string `json:"data"`
	URI      string `json:"uri"`
	Name     string `json:"name"`
	Resource *struct {
		URI  string `json:"uri"`
		Text string `json:"text"`
	} `json:"resource"`
}

// CallTool runs a tool and returns its result as text. isError means the tool ran and
// failed; err means the call itself did not go through.
func (c *Client) CallTool(ctx context.Context, name string, args json.RawMessage) (text string, isError bool, err error) {
	if len(args) == 0 || string(args) == "null" {
		args = json.RawMessage(`{}`)
	}
	var r struct {
		Content           []content       `json:"content"`
		StructuredContent json.RawMessage `json:"structuredContent"`
		IsError           bool            `json:"isError"`
	}
	if err := c.call(ctx, "tools/call", map[string]any{"name": name, "arguments": args}, &r); err != nil {
		return "", false, err
	}
	var parts []string
	for _, p := range r.Content {
		parts = append(parts, p.render())
	}
	if len(parts) == 0 && len(r.StructuredContent) > 0 {
		parts = append(parts, string(r.StructuredContent))
	}
	return strings.Join(parts, "\n"), r.IsError, nil
}

// render turns one content block into text. The model only gets text from tools here,
// so images and audio are described, not passed.
func (p content) render() string {
	switch p.Type {
	case "text":
		return p.Text
	case "image", "audio":
		return fmt.Sprintf("[%s omitted: %s, %d bytes base64]", p.Type, p.MimeType, len(p.Data))
	case "resource":
		if p.Resource != nil && p.Resource.Text != "" {
			return p.Resource.Text
		}
		if p.Resource != nil {
			return "[resource: " + p.Resource.URI + "]"
		}
	case "resource_link":
		return fmt.Sprintf("[link: %s %s]", p.Name, p.URI)
	}
	return "[" + p.Type + " content omitted]"
}

// Close ends the connection, and for a local server, the process.
func (c *Client) Close() error { return c.t.Close() }
