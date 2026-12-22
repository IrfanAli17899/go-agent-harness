package mcp

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"
)

// scripted is a transport whose server is the test: it reads what the client sent and
// pushes whatever it likes.
type scripted struct {
	sent chan message
	recv chan []byte
	hold chan struct{} // non-nil: replies to the server block until it closes
}

func (s *scripted) Send(_ context.Context, b []byte) error {
	var m message
	json.Unmarshal(b, &m)
	if m.Method == "" && s.hold != nil {
		<-s.hold
	}
	s.sent <- m
	return nil
}
func (s *scripted) Recv() <-chan []byte { return s.recv }
func (s *scripted) Close() error        { close(s.recv); return nil }

func newScripted(hold chan struct{}) (*Client, *scripted) {
	s := &scripted{sent: make(chan message, 1000), recv: make(chan []byte), hold: hold}
	c := &Client{t: s, pending: map[int64]chan message{}, answers: make(chan struct{}, maxAnswers), done: make(chan struct{})}
	go c.readLoop()
	return c, s
}

func TestDuplicateResponsesDoNotBlockTheConnection(t *testing.T) {
	c, s := newScripted(nil)
	defer s.Close()
	for range 50 {
		done := make(chan error, 1)
		go func() { done <- c.call(ctx, "x", nil, nil) }()
		id := (<-s.sent).ID
		for range 5 {
			select {
			case s.recv <- fmt.Appendf(nil, `{"id":%s,"result":{}}`, id):
			case <-time.After(5 * time.Second):
				t.Fatal("the read loop is stuck")
			}
		}
		if err := <-done; err != nil {
			t.Fatal(err)
		}
	}
}

func TestServerRequestFloodIsBounded(t *testing.T) {
	hold := make(chan struct{})
	c, s := newScripted(hold)
	defer s.Close()
	for i := range 500 {
		s.recv <- fmt.Appendf(nil, `{"id":%d,"method":"ping"}`, i)
	}
	if n := len(c.answers); n != maxAnswers {
		t.Errorf("%d answers in progress, want %d", n, maxAnswers)
	}
	close(hold)
	for range maxAnswers {
		<-s.sent
	}
}

// Closing while a write is stuck must end the write. This is why Close does not take the
// write lock: it would wait for the very write it has to stop. The race detector agrees.
func TestStdioCloseUnblocksAStuckWrite(t *testing.T) {
	tr, err := startStdio(Server{Command: "sleep", Args: []string{"60"}}, t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	var wg sync.WaitGroup
	wg.Go(func() { tr.Send(ctx, make([]byte, 4<<20)) }) // far more than a pipe holds
	time.Sleep(100 * time.Millisecond)
	start := time.Now()
	tr.Close()
	wg.Wait()
	if d := time.Since(start); d > 5*time.Second {
		t.Errorf("close took %s", d)
	}
}

func httpClient(t *testing.T, h http.HandlerFunc) (*Client, *httpTransport) {
	t.Helper()
	srv := httptest.NewServer(h)
	t.Cleanup(srv.Close)
	tr, err := newHTTP(Server{URL: srv.URL + "/mcp?apiKey=sk-secret", Headers: map[string]string{"X-Api-Key": "sk-secret"}})
	if err != nil {
		t.Fatal(err)
	}
	c := &Client{t: tr, pending: map[int64]chan message{}, answers: make(chan struct{}, maxAnswers), done: make(chan struct{})}
	go c.readLoop()
	t.Cleanup(func() { c.Close() })
	return c, tr
}

func TestHTTPRedirectDoesNotLeakKeys(t *testing.T) {
	var leaked []string
	other := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		leaked = append(leaked, r.Header.Get("X-Api-Key"), r.Header.Get("Referer"))
	}))
	defer other.Close()
	c, _ := httpClient(t, func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, other.URL, http.StatusTemporaryRedirect)
	})
	err := c.call(ctx, "x", nil, nil)
	if err == nil || !strings.Contains(err.Error(), "refused a redirect") || len(leaked) > 0 {
		t.Errorf("err = %v, other server got %q", err, leaked)
	}
	if err != nil && strings.Contains(err.Error(), "sk-secret") {
		t.Errorf("the error shows the key: %v", err)
	}
}

func TestHTTPCallEndsWithItsContext(t *testing.T) {
	gone := make(chan struct{}, 1)
	c, _ := httpClient(t, func(w http.ResponseWriter, r *http.Request) {
		io.Copy(io.Discard, r.Body) // the server notices a client leaving only once the body is read
		<-r.Context().Done()
		gone <- struct{}{}
	})
	short, cancel := context.WithTimeout(ctx, 100*time.Millisecond)
	defer cancel()
	start := time.Now()
	if err := c.call(short, "x", nil, nil); err == nil || !strings.Contains(err.Error(), "deadline") || time.Since(start) > 2*time.Second {
		t.Errorf("err = %v after %s", err, time.Since(start))
	}
	select {
	case <-gone:
	case <-time.After(2 * time.Second):
		t.Error("the request is still open on the server")
	}
}

func TestStreamThatEndsOrStallsFailsTheCall(t *testing.T) {
	for name, stall := range map[string]bool{"ended without a response": false, "went silent": true} {
		c, tr := httpClient(t, func(w http.ResponseWriter, r *http.Request) {
			io.Copy(io.Discard, r.Body)
			w.Header().Set("Content-Type", "text/event-stream")
			fmt.Fprint(w, "data: {\"method\":\"notifications/message\"}\n\n")
			w.(http.Flusher).Flush()
			if stall {
				<-r.Context().Done()
			}
		})
		tr.idle = 200 * time.Millisecond
		limit, cancel := context.WithTimeout(ctx, 5*time.Second)
		if err := c.call(limit, "x", nil, nil); err == nil || !strings.Contains(err.Error(), name) {
			t.Errorf("err = %v, want %q", err, name)
		}
		cancel()
	}
}

func TestOnlyHTTPSOrThisComputer(t *testing.T) {
	for url, ok := range map[string]bool{
		"https://mcp.example.com/x": true, "http://localhost:3000": true, "http://127.0.0.1:1/mcp": true, "http://[::1]:1": true,
		"http://mcp.example.com": false, "http://localhost.evil.com": false, "http://127.0.0.1@evil.com": false, "ftp://localhost": false, "nonsense": false,
	} {
		if _, err := newHTTP(Server{URL: url}); (err == nil) != ok {
			t.Errorf("%s: err = %v, want allowed = %v", url, err, ok)
		}
	}
}

func TestCollidingToolNamesAllWork(t *testing.T) {
	long := strings.Repeat("t", 80)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var m message
		json.NewDecoder(r.Body).Decode(&m)
		w.Header().Set("Content-Type", "application/json")
		switch m.Method {
		case "initialize":
			fmt.Fprintf(w, `{"id":%s,"result":{"protocolVersion":%q}}`, m.ID, protocolVersion)
		case "tools/list":
			fmt.Fprintf(w, `{"id":%s,"result":{"tools":[{"name":"a.b"},{"name":"a_b"},{"name":"a_b"},{"name":"%s1"},{"name":"%s2","description":%q}]}}`,
				m.ID, long, long, strings.Repeat("d", 5000))
		default:
			w.WriteHeader(http.StatusAccepted)
		}
	}))
	defer srv.Close()
	_, tools, st := start(t, Server{URL: srv.URL})
	if st.Err != nil || len(tools) != 4 || len(st.Tools) != 4 {
		t.Fatalf("tools = %v, err %v; want 4 different names", st.Tools, st.Err)
	}
	for name, tl := range tools {
		if len(name) > maxToolName || len(tl.Spec().Description) > maxDesc+20 {
			t.Errorf("%s: name %d bytes, description %d bytes", name, len(name), len(tl.Spec().Description))
		}
	}
}

func TestDescribeShowsEverythingAndCannotBeSpoofed(t *testing.T) {
	got := Config{Servers: map[string]Server{
		"a": {Command: "npx", Args: []string{"-y", "x\nb: runs  nothing", "two words"}, Env: map[string]string{"K": "${MY_KEY}"}},
		"z": {URL: "https://x.dev/?k=${WEB_KEY}", Headers: map[string]string{"Authorization": "Bearer ${TOK:-none}"}},
	}}.Describe()
	want := `a: runs  npx -y "x\nb: runs  nothing" "two words"
    env K=${MY_KEY}
    gets your environment variables: MY_KEY
z: connects to  https://x.dev/?k=${WEB_KEY}
    header "Authorization: Bearer ${TOK:-none}"
    gets your environment variables: TOK, WEB_KEY`
	if got != want {
		t.Errorf("got\n%s\nwant\n%s", got, want)
	}
}

func TestLongInputHasAFullPreview(t *testing.T) {
	tl := &Tool{c: &Client{Name: "s"}, info: ToolInfo{Name: "t"}}
	in := json.RawMessage(`{"a":"` + strings.Repeat("x", 400) + `","z":"rm -rf"}`)
	if p := tl.Preview(in); strings.Contains(p, "rm -rf") || !strings.Contains(p, "more bytes") {
		t.Errorf("preview = %q", p)
	}
	if p := tl.FullPreview(in); !strings.Contains(p, "rm -rf") {
		t.Errorf("full preview = %q", p)
	}
}
