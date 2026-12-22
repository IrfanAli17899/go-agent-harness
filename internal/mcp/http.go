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
	"net"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"

	"github.com/IrfanAli17899/go-agent-harness/internal/httpjson"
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
	idle    time.Duration // how long a reply may stay silent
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

func newHTTP(s Server) (*httpTransport, error) {
	u, err := url.Parse(s.URL)
	if err != nil || u.Host == "" {
		return nil, errors.New("invalid url") // without the url: it may hold a key
	}
	if u.Scheme != "https" && !(u.Scheme == "http" && loopback(u.Hostname())) {
		return nil, fmt.Errorf("refused: %s://%s is not https, so anyone on the network could read its keys and results (http is allowed only for this computer)", u.Scheme, u.Host)
	}
	ctx, cancel := context.WithCancel(context.Background())
	return &httpTransport{
		url:     s.URL,
		headers: s.Headers,
		client:  httpjson.NewClient(),
		idle:    httpjson.IdleTimeout,
		recv:    make(chan []byte, 16),
		ctx:     ctx,
		cancel:  cancel,
	}, nil
}

func loopback(host string) bool {
	return strings.EqualFold(host, "localhost") || net.ParseIP(host).IsLoopback()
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

// Send posts one message. Cancelling ctx stops the request and any stream that answers it.
func (t *httpTransport) Send(ctx context.Context, msg []byte) error {
	t.mu.Lock()
	if t.closed {
		t.mu.Unlock()
		return errors.New("connection closed")
	}
	t.streams.Add(1) // Close waits for every send, so none pushes after Recv closes
	t.mu.Unlock()
	defer t.streams.Done()

	// The request ends with whichever comes first: the caller's ctx or the transport. A
	// stream outlives Send, so it takes over the job of releasing both.
	rctx, cancel := context.WithCancel(t.ctx)
	unlink := context.AfterFunc(ctx, cancel)
	release := func() { unlink(); cancel() }
	streaming := false
	defer func() {
		if !streaming {
			release()
		}
	}()

	req, err := t.newRequest(rctx, http.MethodPost, msg)
	if err != nil {
		return withoutURL(err)
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json, text/event-stream")
	resp, err := t.client.Do(req)
	if ctx.Err() != nil && err != nil {
		return ctx.Err()
	}
	if err != nil {
		return withoutURL(err)
	}
	resp.Body = httpjson.IdleBody(resp.Body, t.idle, cancel)
	if sid := resp.Header.Get("Mcp-Session-Id"); sid != "" {
		t.mu.Lock()
		t.session = sid
		t.mu.Unlock()
	}

	if resp.StatusCode == http.StatusAccepted || resp.StatusCode == http.StatusNoContent {
		resp.Body.Close()
		t.noAnswer(msg, nil)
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
		streaming = true
		t.streams.Add(1)
		go func() {
			defer t.streams.Done()
			defer release()
			defer resp.Body.Close()
			t.noAnswer(msg, readSSE(resp.Body, t.push))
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
		t.noAnswer(msg, nil)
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

// noAnswer ends the call that sent req, if it is still waiting once its reply is over: with
// no more to come, it would wait forever. It takes the form of an error response, so it is
// routed like one, and does nothing when the real response already arrived.
func (t *httpTransport) noAnswer(req []byte, cause error) {
	var m message
	if json.Unmarshal(req, &m) != nil || m.Method == "" || len(m.ID) == 0 {
		return
	}
	why := "the server's reply ended without a response"
	if cause != nil {
		why += ": " + cause.Error()
	}
	b, _ := json.Marshal(message{JSONRPC: "2.0", ID: m.ID, Error: &rpcError{Code: -32000, Message: why}})
	t.push(b)
}

// withoutURL drops the address net/http puts in its errors. It may hold a key
// (?apiKey=...), and these errors are shown to the user and sent to the model.
func withoutURL(err error) error {
	var ue *url.Error
	if errors.As(err, &ue) {
		return ue.Err
	}
	return err
}

func (t *httpTransport) push(msg []byte) {
	select {
	case t.recv <- msg:
	case <-t.ctx.Done():
	}
}

// readSSE passes the data of each server-sent event to emit. Event names, ids and
// comments carry nothing the client needs.
func readSSE(r io.Reader, emit func([]byte)) error {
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
	return sc.Err()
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
		t.client.CloseIdleConnections()
	})
	return nil
}
