package httpjson

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"strings"
	"sync/atomic"
	"time"
)

// IdleTimeout is how long a server may stay silent, before its reply or in the middle of
// it, before we give up. There is no limit on the total time: a long answer that keeps
// streaming is fine. It is generous because a local model can take minutes to read a long
// prompt before it says anything.
const IdleTimeout = 5 * time.Minute

// ErrIdle is a reply that stopped arriving.
var ErrIdle = errors.New("the server went silent")

// NewClient returns the client every connection that carries a key should use. It gives up
// on a server that never answers, and it does not follow a redirect to another origin: Go
// drops the Authorization header on those, but not x-api-key, a session id, or a key in
// the URL (which would go along in the Referer header).
func NewClient() *http.Client {
	tr := http.DefaultTransport.(*http.Transport).Clone()
	tr.ResponseHeaderTimeout = IdleTimeout
	return &http.Client{Transport: tr, CheckRedirect: sameOrigin}
}

func sameOrigin(req *http.Request, via []*http.Request) error {
	if from, to := origin(via[0].URL), origin(req.URL); from != to {
		return fmt.Errorf("refused a redirect from %s to %s: it could leak keys", from, to)
	}
	if len(via) >= 10 {
		return errors.New("stopped after 10 redirects")
	}
	return nil
}

func origin(u *url.URL) string {
	port := u.Port()
	if port == "" {
		port = map[string]string{"http": "80", "https": "443"}[u.Scheme]
	}
	return u.Scheme + "://" + net.JoinHostPort(strings.ToLower(u.Hostname()), port)
}

// IdleBody wraps a reply so that a single read waiting longer than d fails with ErrIdle.
// cancel must cancel the request; it is also called on Close.
func IdleBody(body io.ReadCloser, d time.Duration, cancel context.CancelFunc) io.ReadCloser {
	b := &idleBody{body: body, wait: d, cancel: cancel}
	b.timer = time.AfterFunc(d, func() {
		b.expired.Store(true)
		cancel()
	})
	b.timer.Stop() // it runs only while a read waits, not while the caller is busy
	return b
}

type idleBody struct {
	body    io.ReadCloser
	wait    time.Duration
	timer   *time.Timer
	cancel  context.CancelFunc
	expired atomic.Bool
}

func (b *idleBody) Read(p []byte) (int, error) {
	b.timer.Reset(b.wait)
	n, err := b.body.Read(p)
	b.timer.Stop()
	if err != nil && err != io.EOF && b.expired.Load() {
		err = fmt.Errorf("%w for %s", ErrIdle, b.wait)
	}
	return n, err
}

func (b *idleBody) Close() error {
	b.timer.Stop()
	b.cancel()
	return b.body.Close()
}
