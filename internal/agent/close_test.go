//go:build unix

package agent

import (
	"context"
	"strings"
	"syscall"
	"testing"
	"time"
)

// A server the model started must not outlive the agent.
func TestCloseStopsBackgroundProcesses(t *testing.T) {
	a := newTestAgent(t, Options{})
	var out string
	for _, tool := range a.Session.Config().Tools {
		if tool.Spec().Name == "bash" {
			var err error
			out, err = tool.Run(context.Background(), []byte(`{"command":"echo pid=$$; exec sleep 60","background":true}`))
			if err != nil {
				t.Fatal(err)
			}
		}
	}
	_, pid, ok := strings.Cut(out, "(pid ")
	if !ok {
		t.Fatalf("no pid in %q", out)
	}
	var n int
	for _, c := range pid {
		if c < '0' || c > '9' {
			break
		}
		n = n*10 + int(c-'0')
	}

	a.Close()
	for start := time.Now(); syscall.Kill(n, 0) == nil; time.Sleep(20 * time.Millisecond) {
		if time.Since(start) > 2*time.Second {
			t.Fatalf("pid %d still alive after Close", n)
		}
	}
}
