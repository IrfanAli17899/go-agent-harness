package mcp

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"mime"
	"net/http"
	"strings"
	"sync"
	"time"
)

// httpTransport speaks MCP's streamable HTTP transport: every client message is a POST
// to one endpoint. The server answers a request with plain JSON or with an SSE stream
// (which may carry its own notifications and requests before the response), and answers
// notifications with 202 Accepted. A session id from the server, if any, goes back on
// every later request.
type httpTransport struct {
	url     string
	headers map[string]string
	client  *http.Client
	recv    chan []byte
	ctx     context.Context // lives as long as the transport; streams read under it
	cancel  context.CancelFunc
	streams sync.WaitGroup
	once    sync.Once

	mu      sync.Mutex
	session string
	version string
	closed  bool
}

func newHTTP(s Server) *httpTransport {
	ctx, cancel := context.WithCancel(context.Background())
	return &httpTransport{
		url:     s.URL,
		headers: s.Headers,
		client:  &http.Client{},
		recv:    make(chan []byte, 16),
		ctx:     ctx,
		cancel:  cancel,
	}
}

func (t *httpTransport) setProtocolVersion(v string) {
	t.mu.Lock()
	t.version = v
	t.mu.Unlock()
}

func (t *httpTransport) newRequest(ctx context.Context, method string, body []byte) (*http.Request, error) {
	req, err := http.NewRequestWithContext(ctx, method, t.url, bytes.NewReader(body))
	if err != nil {
		return nil, err
	}
	for k, v := range t.headers {
		req.Header.Set(k, v)
	}
	t.mu.Lock()
	if t.session != "" {
		req.Header.Set("Mcp-Session-Id", t.session)
	}
	if t.version != "" {
		req.Header.Set("MCP-Protocol-Version", t.version)
	}
	t.mu.Unlock()
	return req, nil
}

func (t *httpTransport) Send(_ context.Context, msg []byte) error {
	t.mu.Lock()
	if t.closed {
		t.mu.Unlock()
		return errors.New("connection closed")
	}
	t.streams.Add(1) // Close waits for every send, so none pushes after Recv closes
	t.mu.Unlock()
	defer t.streams.Done()

	req, err := t.newRequest(t.ctx, http.MethodPost, msg)
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json, text/event-stream")
	resp, err := t.client.Do(req)
	if err != nil {
		return err
	}
	if sid := resp.Header.Get("Mcp-Session-Id"); sid != "" {
		t.mu.Lock()
		t.session = sid
		t.mu.Unlock()
	}

	if resp.StatusCode == http.StatusAccepted || resp.StatusCode == http.StatusNoContent {
		resp.Body.Close()
		return nil
	}
	if resp.StatusCode >= 300 {
		body, _ := io.ReadAll(io.LimitReader(resp.Body, 300))
		resp.Body.Close()
		err := fmt.Errorf("HTTP %d: %s", resp.StatusCode, strings.TrimSpace(string(body)))
		if resp.StatusCode == http.StatusUnauthorized || resp.StatusCode == http.StatusForbidden {
			err = fmt.Errorf("%w (check the headers for this server in the MCP config)", err)
		}
		return err
	}

	ct, _, _ := mime.ParseMediaType(resp.Header.Get("Content-Type"))
	if ct == "text/event-stream" {
		t.streams.Add(1)
		go func() {
			defer t.streams.Done()
			defer resp.Body.Close()
			readSSE(resp.Body, t.push)
		}()
		return nil
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(io.LimitReader(resp.Body, maxMessage))
	if err != nil {
		return err
	}
	body = bytes.TrimSpace(body)
	if len(body) == 0 {
		return nil
	}
	if body[0] == '[' { // a batch, from servers on older protocol versions
		var batch []json.RawMessage
		if err := json.Unmarshal(body, &batch); err != nil {
			return err
		}
		for _, m := range batch {
			t.push(m)
		}
		return nil
	}
	t.push(body)
	return nil
}

func (t *httpTransport) push(msg []byte) {
	select {
	case t.recv <- msg:
	case <-t.ctx.Done():
	}
}

// readSSE passes the data of each server-sent event to emit. Event names, ids and
// comments carry nothing the client needs.
func readSSE(r io.Reader, emit func([]byte)) {
	sc := bufio.NewScanner(r)
	sc.Buffer(make([]byte, 64<<10), maxMessage)
	var data []string
	flush := func() {
		if len(data) > 0 {
			emit([]byte(strings.Join(data, "\n")))
			data = nil
		}
	}
	for sc.Scan() {
		line := sc.Text()
		switch {
		case line == "":
			flush()
		case strings.HasPrefix(line, "data:"):
			data = append(data, strings.TrimPrefix(strings.TrimPrefix(line, "data:"), " "))
		}
	}
	flush()
}

func (t *httpTransport) Recv() <-chan []byte { return t.recv }

// Close ends the session on the server (best effort), stops open streams, and closes Recv.
func (t *httpTransport) Close() error {
	t.once.Do(func() {
		t.mu.Lock()
		session := t.session
		t.closed = true
		t.mu.Unlock()
		if session != "" {
			ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
			if req, err := t.newRequest(ctx, http.MethodDelete, nil); err == nil {
				if resp, err := t.client.Do(req); err == nil {
					resp.Body.Close()
				}
			}
			cancel()
		}
		t.cancel()
		t.streams.Wait()
		close(t.recv)
	})
	return nil
}
