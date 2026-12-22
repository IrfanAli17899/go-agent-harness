// Package httpjson holds the HTTP plumbing every provider adapter needs: POST a JSON body,
// treat any non-200 reply as an error, decode a JSON reply. Provider-specific details such as
// auth headers and endpoints stay in the adapters.
package httpjson

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"slices"
)

const (
	maxReply      = 32 << 20 // a JSON reply bigger than this is an error, not memory use
	maxErrorReply = 4 << 10  // kept of an error reply, which is shown to the user
)

// StatusError is any non-200 reply. Check the status with errors.As. Body is cut to
// maxErrorReply bytes.
type StatusError struct {
	Status int
	Body   []byte
}

func (e *StatusError) Error() string {
	return fmt.Sprintf("API error %d: %s", e.Status, e.Body)
}

// Post sends body as JSON to url with header added. It returns the open response only on 200;
// any other status is read, closed, and returned as a *StatusError. The caller closes the body.
// Reading the body fails with ErrIdle if the server goes silent.
func Post(ctx context.Context, c *http.Client, url string, header http.Header, body any) (*http.Response, error) {
	bm, err := json.Marshal(body)
	if err != nil {
		return nil, fmt.Errorf("encode request: %w", err)
	}

	ctx, cancel := context.WithCancel(ctx) // closing the body calls it
	req, err := http.NewRequestWithContext(ctx, "POST", url, bytes.NewReader(bm))
	if err != nil {
		cancel()
		return nil, fmt.Errorf("build request: %w", err)
	}
	for k, vs := range header {
		req.Header[k] = slices.Clone(vs)
	}
	req.Header.Set("content-type", "application/json")

	res, err := c.Do(req)
	if err != nil {
		cancel()
		return nil, fmt.Errorf("send request: %w", err)
	}
	res.Body = IdleBody(res.Body, IdleTimeout, cancel)

	if res.StatusCode != http.StatusOK {
		defer res.Body.Close()
		data, err := io.ReadAll(io.LimitReader(res.Body, maxErrorReply))
		if err != nil {
			return nil, fmt.Errorf("read response: %w", err)
		}
		return nil, &StatusError{Status: res.StatusCode, Body: data}
	}
	return res, nil
}

// PostJSON sends in as JSON to url and decodes a 200 reply into out.
func PostJSON(ctx context.Context, c *http.Client, url string, header http.Header, in, out any) error {
	res, err := Post(ctx, c, url, header, in)
	if err != nil {
		return err
	}
	defer res.Body.Close()

	data, err := io.ReadAll(io.LimitReader(res.Body, maxReply+1))
	if err != nil {
		return fmt.Errorf("read response: %w", err)
	}
	if len(data) > maxReply {
		return fmt.Errorf("read response: over %d bytes", maxReply)
	}
	if err := json.Unmarshal(data, out); err != nil {
		return fmt.Errorf("decode response: %w", err)
	}
	return nil
}
