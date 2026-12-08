//go:build unix

package sdmux

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"golang.org/x/sys/unix"
)

// victimFile is a file somebody else cares about, which a planted lock path
// must never get sdmux to empty or chmod.
func victimFile(t *testing.T) (path string, check func()) {
	t.Helper()
	path = filepath.Join(t.TempDir(), "victim")
	const content = "precious data\n"
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
	return path, func() {
		t.Helper()
		b, err := os.ReadFile(path)
		if err != nil || string(b) != content {
			t.Errorf("victim file now holds %q, %v", b, err)
		}
		if fi, err := os.Stat(path); err != nil || fi.Mode().Perm() != 0o600 {
			t.Errorf("victim file mode is now %v, %v", fi.Mode(), err)
		}
	}
}

func lockDirFor(t *testing.T) string {
	t.Helper()
	dir := filepath.Join(t.TempDir(), "locks")
	if err := os.Mkdir(dir, 0o777); err != nil {
		t.Fatal(err)
	}
	return dir
}

func wantRefused(t *testing.T, dir, what string) {
	t.Helper()
	l, err := acquireLock(dir, "S1")
	if err == nil {
		l.release()
		t.Fatalf("lock taken through %s", what)
	}
	if !strings.Contains(err.Error(), "refusing") {
		t.Errorf("%s: unexpected error: %v", what, err)
	}
}

func TestLockRefusesSymlink(t *testing.T) {
	victim, check := victimFile(t)
	dir := lockDirFor(t)
	if err := os.Symlink(victim, lockPath(dir, "S1")); err != nil {
		t.Fatal(err)
	}
	wantRefused(t, dir, "a symbolic link")
	check()

	// A dangling link must not create its target either.
	dir = lockDirFor(t)
	target := filepath.Join(t.TempDir(), "new")
	if err := os.Symlink(target, lockPath(dir, "S1")); err != nil {
		t.Fatal(err)
	}
	wantRefused(t, dir, "a dangling symbolic link")
	if _, err := os.Lstat(target); !os.IsNotExist(err) {
		t.Errorf("the link's target was created: %v", err)
	}
}

func TestLockRefusesHardLink(t *testing.T) {
	victim, check := victimFile(t)
	dir := lockDirFor(t)
	if err := os.Link(victim, lockPath(dir, "S1")); err != nil {
		t.Skipf("cannot make a hard link here: %v", err)
	}
	wantRefused(t, dir, "a hard link")
	check()
}

func TestLockRefusesNonRegularFile(t *testing.T) {
	dir := lockDirFor(t)
	if err := unix.Mkfifo(lockPath(dir, "S1"), 0o666); err != nil {
		t.Skipf("cannot make a FIFO here: %v", err)
	}
	done := make(chan struct{})
	go func() { defer close(done); wantRefused(t, dir, "a FIFO") }()
	select {
	case <-done:
	case <-time.After(10 * time.Second):
		t.Fatal("acquireLock hangs on a FIFO")
	}

	dir = lockDirFor(t)
	if err := os.Mkdir(lockPath(dir, "S1"), 0o777); err != nil {
		t.Fatal(err)
	}
	wantRefused(t, dir, "a directory")
}

func TestLockRefusesSymlinkedDir(t *testing.T) {
	real := lockDirFor(t)
	link := filepath.Join(t.TempDir(), "locks")
	if err := os.Symlink(real, link); err != nil {
		t.Fatal(err)
	}
	wantRefused(t, link, "a symbolic link to a directory")
	if ents, _ := os.ReadDir(real); len(ents) != 0 {
		t.Errorf("a lock file was created through the link: %v", ents)
	}

	// Not a directory at all.
	file := filepath.Join(t.TempDir(), "locks")
	if err := os.WriteFile(file, nil, 0o666); err != nil {
		t.Fatal(err)
	}
	wantRefused(t, file, "a file as the lock directory")
}

func TestLockDirTrusted(t *testing.T) {
	const me, other = 1000, 1001
	for _, tc := range []struct {
		name        string
		owner, euid uint32
		mode        uint32
		want        bool
	}{
		{"own directory", me, me, unix.S_IFDIR | 0o755, true},
		{"own directory, shared", me, me, unix.S_IFDIR | unix.S_ISVTX | 0o777, true},
		{"root's directory", 0, me, unix.S_IFDIR | 0o755, true},
		{"root using its own", 0, 0, unix.S_IFDIR | unix.S_ISVTX | 0o777, true},
		{"another user's shared directory", other, me, unix.S_IFDIR | unix.S_ISVTX | 0o777, true},
		{"root using a user's shared directory", me, 0, unix.S_IFDIR | unix.S_ISVTX | 0o777, true},
		{"another user's private directory", other, me, unix.S_IFDIR | 0o755, false},
		{"root using a user's private directory", me, 0, unix.S_IFDIR | 0o700, false},
		{"another user's, world-writable but not sticky", other, me, unix.S_IFDIR | 0o777, false},
		{"another user's, sticky but not world-writable", other, me, unix.S_IFDIR | unix.S_ISVTX | 0o775, false},
		{"not a directory", me, me, unix.S_IFREG | 0o666, false},
	} {
		if got := lockDirTrusted(tc.owner, tc.euid, tc.mode); got != tc.want {
			t.Errorf("%s: lockDirTrusted = %v, want %v", tc.name, got, tc.want)
		}
	}
}

// The directory and file sdmux creates are usable by every user whatever the
// umask, and an existing lock file made by someone else is used as it is.
func TestLockModes(t *testing.T) {
	old := unix.Umask(0o077)
	defer unix.Umask(old)

	dir := filepath.Join(t.TempDir(), "a", "locks")
	l, err := acquireLock(dir, "S1")
	if err != nil {
		t.Fatal(err)
	}
	l.release()
	if fi, err := os.Stat(dir); err != nil || fi.Mode() != os.ModeDir|os.ModeSticky|0o777 {
		t.Errorf("lock directory mode %v, %v", fi.Mode(), err)
	}
	if fi, err := os.Stat(lockPath(dir, "S1")); err != nil || fi.Mode() != 0o666 {
		t.Errorf("lock file mode %v, %v", fi.Mode(), err)
	}
}

// A lock file that cannot be opened for writing (made by another user under
// a tight umask) is locked through a read-only handle instead.
func TestLockReadOnlyFile(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root can write any file")
	}
	dir := lockDirFor(t)
	path := lockPath(dir, "S1")
	if err := os.WriteFile(path, []byte("pid 1 on elsewhere\n"), 0o444); err != nil {
		t.Fatal(err)
	}
	l, err := acquireLock(dir, "S1")
	if err != nil {
		t.Fatalf("lock on a read-only lock file: %v", err)
	}
	defer l.release()
	// The handle is read-only, so the holder line could not be replaced.
	if b, _ := os.ReadFile(path); string(b) != "pid 1 on elsewhere\n" {
		t.Errorf("lock file holds %q: it was not opened read-only", b)
	}
	if _, err := acquireLock(dir, "S1"); !errors.Is(err, ErrBusy) {
		t.Errorf("second acquire: %v", err)
	}
}
