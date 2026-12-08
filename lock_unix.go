//go:build unix

package sdmux

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"time"

	"golang.org/x/sys/unix"
)

var errLockHeld = errors.New("lock held")

func lockFile(f *os.File) error {
	err := unix.Flock(int(f.Fd()), unix.LOCK_EX|unix.LOCK_NB)
	if errors.Is(err, unix.EWOULDBLOCK) {
		return errLockHeld
	}
	return err
}

func unlockFile(f *os.File) error {
	return unix.Flock(int(f.Fd()), unix.LOCK_UN)
}

// openLockFile opens (creating it if needed) the lock file name in dir.
//
// The default directory is /tmp/sdmux-locks, which any local user can create
// before sdmux first runs, and sdmux is often run as root. So:
//
//   - the directory is opened without following a symbolic link and must be
//     one that lockDirTrusted accepts;
//   - the file is opened relative to that directory handle with O_NOFOLLOW,
//     so neither a swapped directory nor a symbolic link in place of the lock
//     file can redirect it;
//   - the file must be a regular file with exactly one name. A hard link to
//     somebody else's file has two, and a FIFO or device is not regular;
//   - only a file this call created, or one the caller owns, is chmodded.
//
// The caller truncates and writes the file, which is safe after these checks:
// it is a regular file that exists only inside the lock directory.
func openLockFile(dir, name string) (*os.File, error) {
	dfd, err := openLockDir(dir)
	if err != nil {
		return nil, err
	}
	defer unix.Close(dfd)

	path := filepath.Join(dir, name)
	const flags = unix.O_NOFOLLOW | unix.O_CLOEXEC | unix.O_NONBLOCK // O_NONBLOCK: never hang on a FIFO
	var fd int
	created := false
	for try := 0; ; try++ {
		fd, err = openatRetry(dfd, name, unix.O_RDWR|unix.O_CREAT|unix.O_EXCL|flags, 0o666)
		if err == nil {
			created = true
			break
		}
		createErr := err
		// Something is there already (or the directory is not ours to
		// create in): open what exists.
		fd, err = openatRetry(dfd, name, unix.O_RDWR|flags, 0)
		if errors.Is(err, unix.EACCES) || errors.Is(err, unix.EPERM) {
			// Lock file made by another user: a read-only handle can still be locked.
			fd, err = openatRetry(dfd, name, unix.O_RDONLY|flags, 0)
		}
		if err == nil {
			break
		}
		switch {
		case errors.Is(err, unix.ENOENT) && !errors.Is(createErr, unix.EEXIST):
			return nil, fmt.Errorf("sdmux: creating lock file %s: %w", path, createErr)
		case errors.Is(err, unix.ENOENT) && try < 5:
			continue // removed between the two opens; create it
		case errors.Is(err, unix.ELOOP), errors.Is(err, unix.EMLINK): // EMLINK: FreeBSD's O_NOFOLLOW error
			return nil, fmt.Errorf("sdmux: lock file %s is a symbolic link; refusing to use it (remove it)", path)
		case errors.Is(err, unix.EISDIR):
			return nil, fmt.Errorf("sdmux: lock file %s is not a regular file; refusing to use it (remove it)", path)
		}
		return nil, fmt.Errorf("sdmux: lock file %s: %w", path, err)
	}

	var st unix.Stat_t
	if err := unix.Fstat(fd, &st); err != nil {
		unix.Close(fd)
		return nil, fmt.Errorf("sdmux: lock file %s: %w", path, err)
	}
	if uint32(st.Mode)&unix.S_IFMT != unix.S_IFREG {
		unix.Close(fd)
		return nil, fmt.Errorf("sdmux: lock file %s is not a regular file; refusing to use it (remove it)", path)
	}
	if st.Nlink != 1 {
		unix.Close(fd)
		return nil, fmt.Errorf("sdmux: lock file %s has %d hard links; refusing to use it (remove it)", path, st.Nlink)
	}
	if created || st.Uid == uint32(os.Geteuid()) {
		// 0666 whatever the umask, so every user can take the lock.
		_ = unix.Fchmod(fd, 0o666)
	}
	_ = unix.SetNonblock(fd, false)
	return os.NewFile(uintptr(fd), path), nil
}

// openLockDir returns a descriptor for the lock directory, creating the
// directory if it does not exist, after checking it can be trusted.
func openLockDir(dir string) (int, error) {
	dir = filepath.Clean(dir)
	created := false
	err := unix.Mkdir(dir, 0o777)
	if errors.Is(err, unix.ENOENT) {
		if err := os.MkdirAll(filepath.Dir(dir), 0o777); err != nil {
			return -1, fmt.Errorf("sdmux: lock directory: %w", err)
		}
		err = unix.Mkdir(dir, 0o777)
	}
	switch {
	case err == nil:
		created = true
	case errors.Is(err, unix.EEXIST):
	default:
		return -1, fmt.Errorf("sdmux: lock directory %s: %w", dir, err)
	}

	// O_NOFOLLOW: a symbolic link here would aim the lock at another
	// directory (parent directories are followed as usual).
	dfd, err := openatRetry(unix.AT_FDCWD, dir, unix.O_RDONLY|unix.O_DIRECTORY|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0)
	if err != nil {
		if errors.Is(err, unix.ELOOP) || errors.Is(err, unix.EMLINK) || errors.Is(err, unix.ENOTDIR) {
			return -1, fmt.Errorf("sdmux: lock directory %s is a symbolic link or not a directory; refusing to use it (remove it)", dir)
		}
		return -1, fmt.Errorf("sdmux: lock directory %s: %w", dir, err)
	}
	var st unix.Stat_t
	if err := unix.Fstat(dfd, &st); err != nil {
		unix.Close(dfd)
		return -1, fmt.Errorf("sdmux: lock directory %s: %w", dir, err)
	}
	euid := uint32(os.Geteuid())
	if created && st.Uid == euid {
		// Sticky and world-writable like /tmp, so every user can lock boards.
		if unix.Fchmod(dfd, 0o1777) == nil {
			st.Mode |= unix.S_ISVTX | 0o777
		}
	}
	// Another user's sdmux may have made the directory a moment ago and not
	// yet set its mode: look again briefly before refusing it.
	for try := 0; try < 5 && !lockDirTrusted(st.Uid, euid, uint32(st.Mode)); try++ {
		time.Sleep(10 * time.Millisecond)
		if err := unix.Fstat(dfd, &st); err != nil {
			unix.Close(dfd)
			return -1, fmt.Errorf("sdmux: lock directory %s: %w", dir, err)
		}
	}
	if !lockDirTrusted(st.Uid, euid, uint32(st.Mode)) {
		unix.Close(dfd)
		return -1, fmt.Errorf("sdmux: lock directory %s belongs to user %d and is not sticky and world-writable (mode %04o); refusing to use it (remove it, or chmod 1777 it)",
			dir, st.Uid, uint32(st.Mode)&0o7777)
	}
	return dfd, nil
}

// lockDirTrusted reports whether a lock directory with this owner and mode
// may be used by a process running as euid: it must belong to root or to the
// caller, or be sticky and world-writable like /tmp (the mode sdmux gives it,
// so that the directory one user made works for every other user).
func lockDirTrusted(owner, euid, mode uint32) bool {
	if mode&unix.S_IFMT != unix.S_IFDIR {
		return false
	}
	if owner == 0 || owner == euid {
		return true
	}
	return mode&unix.S_ISVTX != 0 && mode&0o002 != 0
}

func openatRetry(dirfd int, path string, flags int, mode uint32) (int, error) {
	for {
		fd, err := unix.Openat(dirfd, path, flags, mode)
		if err != unix.EINTR {
			return fd, err
		}
	}
}
