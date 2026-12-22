package mcp

import (
	"crypto/sha256"
	"encoding/hex"
	"os"
	"path/filepath"
	"slices"
	"strings"
)

// Trust remembers which project configs the user agreed to start servers from, as one hash
// per line in File. The hash covers the folder and the exact content, so a config that
// changes (after a git pull, say) is asked about again. It does not cover a script the
// config runs: agreeing to "./server.sh" is agreeing to whatever that file becomes.
type Trust struct{ File string }

// DefaultTrustFile is in the user's config folder, never in a project: a repository must
// not be able to ship its own approval.
func DefaultTrustFile() string {
	dir, err := os.UserConfigDir()
	if err != nil {
		return "" // nowhere to remember: the user is asked every time
	}
	return filepath.Join(dir, "go-agent-harness", "trusted-mcp")
}

func trustKey(dir string, config []byte) string {
	h := sha256.New()
	h.Write([]byte(dir + "\x00"))
	h.Write(config)
	return hex.EncodeToString(h.Sum(nil))
}

func (t Trust) Has(dir string, config []byte) bool {
	data, err := os.ReadFile(t.File)
	return err == nil && slices.Contains(strings.Fields(string(data)), trustKey(dir, config))
}

func (t Trust) Add(dir string, config []byte) error {
	if err := os.MkdirAll(filepath.Dir(t.File), 0o700); err != nil {
		return err
	}
	f, err := os.OpenFile(t.File, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600)
	if err != nil {
		return err
	}
	_, err = f.WriteString(trustKey(dir, config) + "\n")
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	return err
}
