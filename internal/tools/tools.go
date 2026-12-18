// Package tools holds the tools the agent can call. Every tool works inside one root
// directory opened with os.Root, so "../", absolute paths and symlinks cannot escape it.
package tools

import (
	"bytes"
	"encoding/json"
	"fmt"
)

// maxOutput caps what one tool call returns to the model, so a big file cannot flood the context.
const maxOutput = 10_000

func truncate(s string) string {
	if len(s) <= maxOutput {
		return s
	}
	return s[:maxOutput] + fmt.Sprintf("\n[truncated: showing %d of %d bytes]", maxOutput, len(s))
}

// decode parses a tool's JSON input into v. Unknown fields are an error, so a model that
// guesses the wrong argument name is told so instead of silently getting defaults.
func decode(input json.RawMessage, v any) error {
	d := json.NewDecoder(bytes.NewReader(input))
	d.DisallowUnknownFields()
	if err := d.Decode(v); err != nil {
		return fmt.Errorf("invalid input: %w", err)
	}
	return nil
}
