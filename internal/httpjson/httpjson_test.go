package httpjson

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"
)

var ctx = context.Background()

func server(t *testing.T, h http.HandlerFunc) string {
	t.Helper()
	srv := httptest.NewServer(h)
	t.Cleanup(srv.Close)
	return srv.URL
}

func TestPostJSONSendsHeadersAndBodyAndDecodes(t *testing.T) {
	url := server(t, func(w http.ResponseWriter, r *http.Request) {
		var in map[string]string
		json.NewDecoder(r.Body).Decode(&in)
		if r.Method != "POST" || r.Header.Get("x-test") != "yes" ||
			r.Header.Get("content-type") != "application/json" || in["q"] != "hi" {
			http.Error(w, "bad request shape", http.StatusBadRequest)
			return
		}
		fmt.Fprint(w, `{"a":"ok"}`)
	})

	var out struct{ A string }
	err := PostJSON(ctx, http.DefaultClient, url, http.Header{"X-Test": {"yes"}}, map[string]string{"q": "hi"}, &out)
	if err != nil || out.A != "ok" {
		t.Fatalf("out=%+v err=%v", out, err)
	}
}

func TestNon200IsStatusErrorWithBody(t *testing.T) {
	url := server(t, func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, "rate limited", http.StatusTooManyRequests)
	})

	_, err := Post(ctx, http.DefaultClient, url, nil, struct{}{})
	var se *StatusError
	if !errors.As(err, &se) || se.Status != http.StatusTooManyRequests || string(se.Body) != "rate limited\n" {
		t.Fatalf("err = %#v, want *StatusError 429 with body", err)
	}
}

func TestPostJSONBadReplyIsDecodeError(t *testing.T) {
	url := server(t, func(w http.ResponseWriter, r *http.Request) { fmt.Fprint(w, "not json") })

	var out struct{}
	err := PostJSON(ctx, http.DefaultClient, url, nil, struct{}{}, &out)
	var se *StatusError
	if err == nil || errors.As(err, &se) {
		t.Fatalf("err = %v, want a decode error, not a StatusError", err)
	}
}

func TestPostRespectsCancelledContext(t *testing.T) {
	url := server(t, func(w http.ResponseWriter, r *http.Request) { fmt.Fprint(w, "{}") })
	cctx, cancel := context.WithCancel(ctx)
	cancel()

	if _, err := Post(cctx, http.DefaultClient, url, nil, struct{}{}); !errors.Is(err, context.Canceled) {
		t.Fatalf("err = %v, want context.Canceled", err)
	}
}
