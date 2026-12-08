package sdmux

import (
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"unicode/utf8"
)

// fileLock is an advisory, inter-process lock on one board, held as an OS
// file lock (flock on Unix, LockFileEx on Windows) so it is released if the
// process dies.
type fileLock struct {
	f *os.File
}

func lockPath(dir, serial string) string {
	clean := strings.Map(func(r rune) rune {
		switch {
		case r >= 'a' && r <= 'z', r >= 'A' && r <= 'Z', r >= '0' && r <= '9', r == '-', r == '_':
			return r
		}
		return '_'
	}, strings.ToLower(serial))
	return filepath.Join(dir, "sdmux-"+clean+".lock")
}

// acquireLock takes the lock for one board. The lock directory is shared by
// every user of the machine and by default lives in /tmp, so nothing in it is
// trusted: openLockFile (per OS) checks the directory, never follows a
// symbolic link, and only hands back a regular file with a single name.
func acquireLock(dir, serial string) (*fileLock, error) {
	path := lockPath(dir, serial)
	f, err := openLockFile(dir, filepath.Base(path))
	if err != nil {
		return nil, err
	}
	if err := lockFile(f); err != nil {
		owner := ""
		if err == errLockHeld {
			// Read the holder through the handle that was checked, not by
			// opening the path again.
			owner = lockHolder(f)
		}
		f.Close()
		if err == errLockHeld {
			return nil, fmt.Errorf("%w: board %s%s", ErrBusy, serial, owner)
		}
		return nil, fmt.Errorf("sdmux: locking %s: %w", path, err)
	}
	// Best effort: a lock file made by another user may be read-only for us.
	host, _ := os.Hostname()
	_ = f.Truncate(0)
	_, _ = f.WriteAt([]byte("pid "+strconv.Itoa(os.Getpid())+" on "+host+"\n"), 0)
	return &fileLock{f: f}, nil
}

// lockHolder returns " (held by pid N on host)" from an open lock file, or ""
// if it does not hold a line that acquireLock wrote.
func lockHolder(f *os.File) string {
	buf := make([]byte, 300)
	n, _ := f.ReadAt(buf, 0)
	line, _, _ := strings.Cut(string(buf[:n]), "\n")
	line = strings.TrimSpace(line)
	if !strings.HasPrefix(line, "pid ") {
		return ""
	}
	for _, r := range line {
		if r < 0x20 || r == 0x7f || r == utf8.RuneError {
			return ""
		}
	}
	return " (held by " + line + ")"
}

func (l *fileLock) release() {
	if l == nil || l.f == nil {
		return
	}
	_ = l.f.Truncate(0)
	_ = unlockFile(l.f)
	_ = l.f.Close()
	l.f = nil
}

// defaultLockDir is shared by all users of the machine so two users cannot
// drive the same board at once: /tmp/sdmux-locks on Linux and macOS (macOS's
// os.TempDir is per user), %ProgramData%\sdmux\locks on Windows.
func defaultLockDir() string {
	if runtime.GOOS == "windows" {
		if pd := os.Getenv("ProgramData"); pd != "" {
			return filepath.Join(pd, "sdmux", "locks")
		}
		return filepath.Join(os.TempDir(), "sdmux-locks")
	}
	return "/tmp/sdmux-locks"
}
