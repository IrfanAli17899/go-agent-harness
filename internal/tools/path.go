package tools

import (
	"crypto/rand"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"
)

// maxLinks bounds how many symlinks resolve follows before giving up.
const maxLinks = 10

// resolved is a path with every symlink followed.
type resolved struct {
	path   string // relative to the root, no symlinks left in it
	secret bool   // it is a secrets file, or was reached through a name that is one
}

// resolve follows every symlink in name, in directories as well as in the last part, so the
// secrets check sees the file that would really be opened: "notes.txt -> .env" and
// "docs -> .aws" are both caught. Parts that do not exist yet are kept as they are. It is
// not what confines a path to the root; os.Root does that again on every open.
func resolve(root *os.Root, name string) (resolved, error) {
	if name == "" {
		return resolved{}, errors.New("path is empty")
	}
	if filepath.IsAbs(name) {
		return resolved{}, fmt.Errorf("%s: use a path relative to the project root", name)
	}
	var r resolved
	var done []string
	todo := strings.Split(filepath.ToSlash(name), "/")
	links := 0
	for len(todo) > 0 {
		part := todo[0]
		todo = todo[1:]
		switch part {
		case "", ".":
			continue
		case "..":
			if len(done) == 0 {
				return resolved{}, fmt.Errorf("%s: path escapes the project root", name)
			}
			done = done[:len(done)-1]
			continue
		}
		here := path.Join(append(slices.Clone(done), part)...)
		info, err := root.Lstat(here)
		if err != nil || info.Mode()&fs.ModeSymlink == 0 {
			done = append(done, part)
			continue
		}
		if links++; links > maxLinks {
			return resolved{}, fmt.Errorf("%s: too many symlinks", name)
		}
		r.secret = r.secret || secretPath(here)
		target, err := root.Readlink(here)
		if err != nil {
			return resolved{}, err
		}
		if filepath.IsAbs(target) {
			return resolved{}, fmt.Errorf("%s: path escapes the project root (symlink to %s)", name, target)
		}
		todo = append(strings.Split(filepath.ToSlash(target), "/"), todo...)
	}
	r.path = path.Join(done...)
	if r.path == "" {
		r.path = "."
	}
	r.secret = r.secret || secretPath(r.path)
	return r, nil
}

// secretPath reports whether p is a secrets file by its name or by the directory it is in.
func secretPath(p string) bool {
	base := strings.ToLower(path.Base(p))
	if publicKey(base) {
		return false
	}
	low := "/" + strings.ToLower(p) + "/"
	for _, dir := range []string{"/.aws/", "/.ssh/", "/.gnupg/", "/.docker/config.json/", "/.kube/config/"} {
		if strings.Contains(low, dir) {
			return true
		}
	}
	return secretName(base)
}

func publicKey(base string) bool {
	return strings.HasPrefix(base, "id_") && strings.HasSuffix(base, ".pub")
}

// secretName matches file names that usually hold credentials. Templates such as
// .env.example are allowed: they exist to be read. So are public keys.
func secretName(base string) bool {
	b := strings.ToLower(base)
	switch b {
	case ".env.example", ".env.sample", ".env.template":
		return false
	case ".env", ".envrc", ".netrc", ".pgpass", ".git-credentials", ".npmrc", ".pypirc", ".dockercfg":
		return true
	}
	if publicKey(b) {
		return false
	}
	for _, prefix := range []string{".env.", "id_rsa", "id_dsa", "id_ecdsa", "id_ed25519"} {
		if strings.HasPrefix(b, prefix) {
			return true
		}
	}
	switch path.Ext(b) {
	case ".pem", ".key", ".p12", ".pfx", ".jks", ".keystore", ".ppk", ".tfstate", ".tfvars":
		return true
	}
	return strings.HasSuffix(b, ".tfstate.backup")
}

// readRegular reads a file resolve has returned. It refuses anything but a regular file (a
// named pipe would block forever, a device never ends) and never reads past maxFileSize,
// whatever size the file claims to have.
func readRegular(root *os.Root, r resolved) ([]byte, fs.FileInfo, error) {
	before, err := root.Lstat(r.path)
	if err != nil {
		return nil, nil, err
	}
	if before.IsDir() {
		return nil, nil, fmt.Errorf("%s is a directory; use list_dir", r.path)
	}
	if !before.Mode().IsRegular() {
		return nil, nil, fmt.Errorf("%s is not a regular file", r.path)
	}
	f, err := root.OpenFile(r.path, os.O_RDONLY|openNonblock, 0)
	if err != nil {
		return nil, nil, err
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil {
		return nil, nil, err
	}
	if !os.SameFile(before, info) {
		return nil, nil, fmt.Errorf("%s was replaced while it was being opened; try again", r.path)
	}
	data, err := io.ReadAll(io.LimitReader(f, maxFileSize+1))
	if err != nil {
		return nil, nil, err
	}
	if len(data) > maxFileSize {
		return nil, nil, fmt.Errorf("%s is %d bytes; files over %d bytes are not read", r.path, max(info.Size(), maxFileSize+1), maxFileSize)
	}
	return data, info, nil
}

// writeAtomic writes data to a temporary file next to p and renames it into place, so a
// crash or a full disk leaves the old file whole instead of half a new one. An existing
// file keeps its permissions; a read-only one is refused, as a plain write would be.
func writeAtomic(root *os.Root, p string, data []byte) (err error) {
	old, statErr := root.Lstat(p)
	switch {
	case errors.Is(statErr, fs.ErrNotExist):
	case statErr != nil:
		return statErr
	case !old.Mode().IsRegular():
		return fmt.Errorf("%s is not a regular file", p)
	case old.Mode().Perm()&0o200 == 0:
		return fmt.Errorf("%s is read-only", p)
	}

	perm := fs.FileMode(0o644)
	if old != nil {
		perm = old.Mode().Perm() // from the start: a private file's new content is never readable by others
	}
	tmp := path.Join(path.Dir(p), ".harness-"+rand.Text()+".tmp")
	f, err := root.OpenFile(tmp, os.O_WRONLY|os.O_CREATE|os.O_EXCL, perm)
	if err != nil {
		return err
	}
	defer func() {
		if err != nil {
			root.Remove(tmp)
		}
	}()
	_, err = f.Write(data)
	if err == nil && old != nil {
		err = f.Chmod(perm) // the umask may have removed some
	}
	if err == nil {
		err = f.Sync()
	}
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	if err != nil {
		return err
	}
	return root.Rename(tmp, p)
}
