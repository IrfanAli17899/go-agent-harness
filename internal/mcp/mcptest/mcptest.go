// Package mcptest is a fake MCP server for tests: the same tools over stdio and over
// streamable HTTP, so the client is tested against the protocol, not against one vendor.
package mcptest

import (
	"bufio"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"strings"
	"sync"
	"time"
)

type msg struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id,omitempty"`
	Method  string          `json:"method,omitempty"`
	Params  json.RawMessage `json:"params,omitempty"`
	Result  any             `json:"result,omitempty"`
	Error   any             `json:"error,omitempty"`
}

var pages = map[string]struct {
	tools []map[string]any
	next  string
}{
	"": {[]map[string]any{
		{"name": "echo", "description": "Echo the text back.", "inputSchema": map[string]any{
			"type": "object", "properties": map[string]any{"text": map[string]any{"type": "string"}}, "required": []string{"text"}}},
		{"name": "fail", "description": "Always fails.", "inputSchema": map[string]any{"type": "object"}},
		{"name": "env", "description": "Return an environment variable of the server process."},
	}, "page2"},
	"page2": {[]map[string]any{
		{"name": "image", "description": "Return an image and a caption."},
		{"name": "slow", "description": "Answer after 2 seconds."},
		{"name": "crash", "description": "Make the server exit."},
		{"name": "bad name!", "description": "A name the model API would reject."},
	}, ""},
}

// Handle answers one message. It returns what the server sends back, in order: for
// tools/call that is a log notification and a request to the client first, so the
// client must route by id, then the response. Notifications get nothing back.
func Handle(raw []byte, version string) [][]byte {
	var m msg
	if json.Unmarshal(raw, &m) != nil || m.Method == "" || len(m.ID) == 0 {
		return nil
	}
	reply := func(result any) []byte {
		b, _ := json.Marshal(msg{JSONRPC: "2.0", ID: m.ID, Result: result})
		return b
	}
	switch m.Method {
	case "initialize":
		v := version
		if v == "" {
			var p struct {
				ProtocolVersion string `json:"protocolVersion"`
			}
			json.Unmarshal(m.Params, &p)
			v = p.ProtocolVersion
		}
		return [][]byte{reply(map[string]any{
			"protocolVersion": v,
			"capabilities":    map[string]any{"tools": map[string]any{}},
			"serverInfo":      map[string]any{"name": "fake-server", "version": "1"},
		})}
	case "tools/list":
		var p struct {
			Cursor string `json:"cursor"`
		}
		json.Unmarshal(m.Params, &p)
		pg := pages[p.Cursor]
		res := map[string]any{"tools": pg.tools}
		if pg.next != "" {
			res["nextCursor"] = pg.next
		}
		return [][]byte{reply(res)}
	case "tools/call":
		var p struct {
			Name      string            `json:"name"`
			Arguments map[string]string `json:"arguments"`
		}
		json.Unmarshal(m.Params, &p)
		note, _ := json.Marshal(msg{JSONRPC: "2.0", Method: "notifications/message", Params: json.RawMessage(`{"level":"info","data":"working"}`)})
		ask, _ := json.Marshal(msg{JSONRPC: "2.0", ID: json.RawMessage(`"srv-1"`), Method: "sampling/createMessage", Params: json.RawMessage(`{}`)})
		text := func(s string, isErr bool) []byte {
			return reply(map[string]any{"content": []map[string]any{{"type": "text", "text": s}}, "isError": isErr})
		}
		var res []byte
		switch p.Name {
		case "echo":
			res = text("echo: "+p.Arguments["text"], false)
		case "fail":
			res = text("it failed on purpose", true)
		case "env":
			res = text(p.Arguments["name"]+"="+os.Getenv(p.Arguments["name"]), false)
		case "image":
			res = reply(map[string]any{"content": []map[string]any{
				{"type": "image", "mimeType": "image/png", "data": "iVBORw0KGgo="},
				{"type": "text", "text": "a tiny picture"},
			}})
		case "slow":
			time.Sleep(2 * time.Second)
			res = text("finally", false)
		default:
			b, _ := json.Marshal(msg{JSONRPC: "2.0", ID: m.ID, Error: map[string]any{"code": -32602, "message": "unknown tool " + p.Name}})
			res = b
		}
		return [][]byte{note, ask, res}
	case "ping":
		return [][]byte{reply(map[string]any{})}
	}
	b, _ := json.Marshal(msg{JSONRPC: "2.0", ID: m.ID, Error: map[string]any{"code": -32601, "message": "method not found"}})
	return [][]byte{b}
}

// ServeStdio runs the fake server on r and w until r closes. The "crash" tool makes it
// exit with code 3 after writing to stderr, like a server that dies mid-call.
func ServeStdio(r io.Reader, w io.Writer, version string) {
	fmt.Fprintln(os.Stderr, "fake server ready")
	sc := bufio.NewScanner(r)
	var mu sync.Mutex
	for sc.Scan() {
		line := append([]byte(nil), sc.Bytes()...)
		if strings.Contains(string(line), `"name":"crash"`) {
			fmt.Fprintln(os.Stderr, "boom: crashed on purpose")
			os.Exit(3)
		}
		go func() { // concurrent, like a real server: a slow call must not block others
			for _, out := range Handle(line, version) {
				mu.Lock()
				w.Write(append(out, '\n'))
				mu.Unlock()
			}
		}()
	}
}

// HTTPServer is the fake over streamable HTTP. It records what the client sent, so tests
// can check the session and version headers and the closing DELETE.
type HTTPServer struct {
	Token   string // if set, requests need "Authorization: Bearer <Token>"
	Version string // protocol version to answer with; empty echoes the client's

	mu       sync.Mutex
	version  string        // negotiated at initialize
	Headers  []http.Header // of every request after initialize
	Deleted  bool
	Answered []string // ids of responses the client sent back
}

func (s *HTTPServer) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if s.Token != "" && r.Header.Get("Authorization") != "Bearer "+s.Token {
		http.Error(w, "unauthorized", http.StatusUnauthorized)
		return
	}
	switch r.Method {
	case http.MethodDelete:
		s.mu.Lock()
		s.Deleted = true
		s.mu.Unlock()
		return
	case http.MethodPost:
	default:
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	body, _ := io.ReadAll(r.Body)
	var m msg
	json.Unmarshal(body, &m)

	if m.Method != "initialize" {
		s.mu.Lock()
		s.Headers = append(s.Headers, r.Header.Clone())
		version := s.version
		s.mu.Unlock()
		if r.Header.Get("Mcp-Session-Id") != "sess-1" {
			http.Error(w, "missing or wrong session", http.StatusBadRequest)
			return
		}
		if r.Header.Get("MCP-Protocol-Version") != version {
			http.Error(w, "missing or wrong protocol version", http.StatusBadRequest)
			return
		}
	}
	if m.Method == "" || len(m.ID) == 0 { // a notification, or the client answering us
		if m.Method == "" {
			s.mu.Lock()
			s.Answered = append(s.Answered, string(m.ID))
			s.mu.Unlock()
		}
		w.WriteHeader(http.StatusAccepted)
		return
	}

	out := Handle(body, s.Version)
	if m.Method == "initialize" {
		var res struct {
			Result struct {
				ProtocolVersion string `json:"protocolVersion"`
			} `json:"result"`
		}
		json.Unmarshal(out[0], &res)
		s.mu.Lock()
		s.version = res.Result.ProtocolVersion
		s.mu.Unlock()
		w.Header().Set("Mcp-Session-Id", "sess-1")
		w.Header().Set("Content-Type", "application/json")
		w.Write(out[0])
		return
	}
	w.Header().Set("Content-Type", "text/event-stream")
	for i, o := range out {
		fmt.Fprintf(w, "event: message\nid: %d\ndata: %s\n\n", i, o)
		if f, ok := w.(http.Flusher); ok {
			f.Flush()
		}
	}
}

// Mu guards the recorded fields; hold it while reading them.
func (s *HTTPServer) Mu() *sync.Mutex { return &s.mu }
