//go:build windows

package sdmux

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"

	"golang.org/x/sys/windows"
)

var errLockHeld = errors.New("lock held")

// The lock covers one byte at 1 MiB, past the "held by" text, so other
// processes can still read who holds it (a lock on byte 0 would block reads).
const lockOffset = 1 << 20

func lockFile(f *os.File) error {
	ol := &windows.Overlapped{Offset: lockOffset}
	err := windows.LockFileEx(windows.Handle(f.Fd()),
		windows.LOCKFILE_EXCLUSIVE_LOCK|windows.LOCKFILE_FAIL_IMMEDIATELY, 0, 1, 0, ol)
	if errors.Is(err, windows.ERROR_LOCK_VIOLATION) {
		return errLockHeld
	}
	return err
}

func unlockFile(f *os.File) error {
	ol := &windows.Overlapped{Offset: lockOffset}
	return windows.UnlockFileEx(windows.Handle(f.Fd()), 0, 1, 0, ol)
}

// openLockFile opens (creating it if needed) the lock file name in dir, which
// is %ProgramData%\sdmux\locks by default. Creating a symbolic link on
// Windows needs a privilege ordinary users do not have, so this only refuses
// a lock directory or lock file that is a reparse point or not a regular
// file; the Unix version does more because /tmp is open to everyone.
func openLockFile(dir, name string) (*os.File, error) {
	if err := os.MkdirAll(dir, 0o777); err != nil {
		return nil, fmt.Errorf("sdmux: lock directory: %w", err)
	}
	if fi, err := os.Lstat(dir); err != nil {
		return nil, fmt.Errorf("sdmux: lock directory: %w", err)
	} else if !fi.IsDir() || fi.Mode()&(os.ModeSymlink|os.ModeIrregular) != 0 {
		return nil, fmt.Errorf("sdmux: lock directory %s is a link or not a directory; refusing to use it (remove it)", dir)
	}
	path := filepath.Join(dir, name)
	if fi, err := os.Lstat(path); err == nil && !fi.Mode().IsRegular() {
		return nil, fmt.Errorf("sdmux: lock file %s is not a regular file; refusing to use it (remove it)", path)
	}
	f, err := os.OpenFile(path, os.O_RDWR|os.O_CREATE, 0o666)
	if err != nil && os.IsPermission(err) {
		// Lock file made by another user: a read-only handle can still be locked.
		f, err = os.Open(path)
	}
	if err != nil {
		return nil, fmt.Errorf("sdmux: lock file: %w", err)
	}
	if fi, err := f.Stat(); err != nil || !fi.Mode().IsRegular() {
		f.Close()
		return nil, fmt.Errorf("sdmux: lock file %s is not a regular file; refusing to use it (remove it)", path)
	}
	return f, nil
}
