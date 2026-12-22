package httpjson

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"testing"
	"time"
)

func TestIdleBodyFailsOnSilenceNotOnSlowness(t *testing.T) {
	url := server(t, func(w http.ResponseWriter, r *http.Request) {
		for range 6 { // longer in total than the limit, but never silent for that long
			fmt.Fprint(w, "x")
			w.(http.Flusher).Flush()
			time.Sleep(50 * time.Millisecond)
		}
		if r.URL.Path == "/stall" {
			<-r.Context().Done()
		}
	})
	for path, wantErr := range map[string]error{"/": nil, "/stall": ErrIdle} {
		cctx, cancel := context.WithCancel(ctx)
		req, _ := http.NewRequestWithContext(cctx, "GET", url+path, nil)
		res, err := NewClient().Do(req)
		if err != nil {
			t.Fatal(err)
		}
		body := IdleBody(res.Body, 200*time.Millisecond, cancel)
		data, err := io.ReadAll(body)
		body.Close()
		if string(data) != "xxxxxx" || !errors.Is(err, wantErr) {
			t.Errorf("%s: %q, %v; want %v", path, data, err, wantErr)
		}
	}
}

func TestRepliesAreBounded(t *testing.T) {
	url := server(t, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/err" {
			w.WriteHeader(500)
		}
		chunk := strings.Repeat("x", 1<<20)
		for range 40 {
			if _, err := io.WriteString(w, chunk); err != nil {
				return
			}
		}
	})
	var out any
	if err := PostJSON(ctx, NewClient(), url, nil, 1, &out); err == nil || !strings.Contains(err.Error(), "over") {
		t.Errorf("huge reply: err = %.80v", err)
	}
	var se *StatusError
	if err := PostJSON(ctx, NewClient(), url+"/err", nil, 1, &out); !errors.As(err, &se) || len(se.Body) != maxErrorReply {
		t.Errorf("huge error reply: err = %.80v", err)
	}
}

func TestOrigin(t *testing.T) {
	for in, want := range map[string]string{
		"https://A.com/x":     "https://a.com:443",
		"https://a.com:443/y": "https://a.com:443",
		"http://a.com":        "http://a.com:80",
		"https://a.com:8443":  "https://a.com:8443",
	} {
		u, _ := url.Parse(in)
		if got := origin(u); got != want {
			t.Errorf("origin(%s) = %s, want %s", in, got, want)
		}
	}
}
