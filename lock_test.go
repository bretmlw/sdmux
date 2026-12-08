package sdmux

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestAcquireLock(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "locks")
	l, err := acquireLock(dir, "AB/cd 12")
	if err != nil {
		t.Fatal(err)
	}
	path := lockPath(dir, "AB/cd 12")
	if filepath.Base(path) != "sdmux-ab_cd_12.lock" {
		t.Errorf("lock path %s", path)
	}
	b, err := os.ReadFile(path)
	if err != nil || !strings.HasPrefix(string(b), "pid ") {
		t.Errorf("lock file holds %q, %v", b, err)
	}

	// Held: a second taker is told who has it.
	_, err = acquireLock(dir, "ab/cd 12")
	if !errors.Is(err, ErrBusy) || !strings.Contains(err.Error(), "held by "+strings.TrimSpace(string(b))) {
		t.Errorf("second acquire: %v", err)
	}

	// Released: it can be taken again, through the file that already exists.
	l.release()
	l, err = acquireLock(dir, "AB/cd 12")
	if err != nil {
		t.Fatal(err)
	}
	l.release()
	l.release() // twice is harmless
}

func TestLockHolder(t *testing.T) {
	for content, want := range map[string]string{
		"pid 12 on bench\n":            " (held by pid 12 on bench)",
		"pid 12 on bench\nroot:x:0:0:": " (held by pid 12 on bench)",
		"":                             "",
		"root:x:0:0:root:/root\n":      "", // not ours: never echoed
		"pid 1\x1b[31m on x\n":         "",
	} {
		path := filepath.Join(t.TempDir(), "f")
		if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
		f, err := os.Open(path)
		if err != nil {
			t.Fatal(err)
		}
		if got := lockHolder(f); got != want {
			t.Errorf("lockHolder(%q) = %q, want %q", content, got, want)
		}
		f.Close()
	}
}
