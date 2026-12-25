// Package files reads and writes the small files weaver keeps: a line, a
// value, whole or not at all.
package files

import (
	"cmp"
	"errors"
	"os"
	"path/filepath"
	"strconv"
	"strings"
)

// FirstLine is a file's first line (as `read -r`: without its newline).
func FirstLine(f string) (string, error) {
	b, err := os.ReadFile(f)
	if err != nil {
		return "", err
	}
	if i := strings.IndexByte(string(b), '\n'); i >= 0 {
		b = b[:i]
	}
	return string(b), nil
}

// ReadTrim is a file's content without its trailing newlines, as $(<file).
func ReadTrim(f string) (string, error) {
	b, err := os.ReadFile(f)
	if err != nil {
		return "", err
	}
	return strings.TrimRight(string(b), "\n"), nil
}

// Put leaves file f holding text and a newline, for readers that may read
// it meanwhile (fzf's keys, its transforms): alone when it holds that
// already, else replaced whole (a rename); a new file is just written.
func Put(f, text string) error {
	text = strings.TrimRight(text, "\n")
	cur, err := ReadTrim(f)
	if err != nil {
		return os.WriteFile(f, []byte(text+"\n"), 0o644)
	}
	if cur == text {
		return nil
	}
	return WriteAtomic(f, []byte(text+"\n"))
}

// StateHome is where programs keep their state: $XDG_STATE_HOME, else
// ~/.local/state.
func StateHome() string {
	return cmp.Or(os.Getenv("XDG_STATE_HOME"), os.Getenv("HOME")+"/.local/state")
}

// Exists is whether f is there (a broken link counts).
func Exists(f string) bool {
	_, err := os.Lstat(f)
	return err == nil
}

// IsDir: is there a folder at p, or behind the link there?
func IsDir(p string) bool {
	st, err := os.Stat(p)
	return err == nil && st.IsDir()
}

// WriteAtomic writes b to file f through a temporary file beside it, so a
// reader sees the old content or the new, never half.
func WriteAtomic(f string, b []byte) error { return replace(f, b, false) }

// WriteSynced is WriteAtomic for what nothing could make again: on the disk
// before it takes f's place (some 5 ms), so that a machine that stops as it is
// written leaves f whole too.
func WriteSynced(f string, b []byte) error { return replace(f, b, true) }

func replace(f string, b []byte, synced bool) error {
	if err := os.MkdirAll(filepath.Dir(f), 0o755); err != nil {
		return err
	}
	tmp := f + "." + strconv.Itoa(os.Getpid())
	err := os.WriteFile(tmp, b, 0o644)
	if err == nil && synced {
		err = flush(tmp)
	}
	if err == nil {
		err = os.Rename(tmp, f)
	}
	if err != nil {
		os.Remove(tmp)
	}
	return err
}

// flush has file f's content on the disk itself.
func flush(f string) error {
	fh, err := os.Open(f)
	if err != nil {
		return err
	}
	return errors.Join(fh.Sync(), fh.Close())
}
