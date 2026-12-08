//go:build linux || darwin

package sdmux

import (
	"errors"
	"fmt"
	"os"
	"time"

	"golang.org/x/sys/unix"
)

// unixSerial is a raw 8N1 serial port. The fd is non-blocking and wrapped in
// an *os.File, so the Go runtime poller provides read deadlines and Close
// unblocks a pending Read.
type unixSerial struct {
	f *os.File
}

func openUnixSerial(path string, baud int) (*unixSerial, error) {
	fd, err := unix.Open(path, unix.O_RDWR|unix.O_NOCTTY|unix.O_NONBLOCK|unix.O_CLOEXEC, 0)
	if err != nil {
		switch {
		case errors.Is(err, unix.EACCES), errors.Is(err, unix.EPERM):
			return nil, fmt.Errorf("%w: opening %s (join the 'dialout' group on Linux)", ErrPermission, path)
		case errors.Is(err, unix.EBUSY):
			return nil, fmt.Errorf("sdmux: %s is open in another program", path)
		}
		return nil, fmt.Errorf("sdmux: opening %s: %w", path, err)
	}
	// Exclusive: a second open fails with EBUSY instead of stealing data.
	if err := unix.IoctlSetInt(fd, unix.TIOCEXCL, 0); err != nil {
		unix.Close(fd)
		return nil, fmt.Errorf("sdmux: %s: TIOCEXCL: %w", path, err)
	}
	// TIOCEXCL does not stop root (CAP_SYS_ADMIN), and sdmux often runs as
	// root, so also take an advisory lock that every sdmux honours.
	if err := unix.Flock(fd, unix.LOCK_EX|unix.LOCK_NB); err != nil {
		unix.Close(fd)
		if errors.Is(err, unix.EWOULDBLOCK) {
			return nil, fmt.Errorf("sdmux: %s is open in another program", path)
		}
		return nil, fmt.Errorf("sdmux: %s: locking: %w", path, err)
	}
	t, err := getTermios(fd)
	if err != nil {
		unix.Close(fd)
		return nil, fmt.Errorf("sdmux: %s: reading termios: %w", path, err)
	}
	t.Iflag &^= unix.IGNBRK | unix.BRKINT | unix.PARMRK | unix.ISTRIP | unix.INLCR | unix.IGNCR | unix.ICRNL | unix.IXON | unix.IXOFF | unix.IXANY
	t.Oflag &^= unix.OPOST
	t.Lflag &^= unix.ECHO | unix.ECHONL | unix.ICANON | unix.ISIG | unix.IEXTEN
	t.Cflag &^= unix.CSIZE | unix.PARENB | unix.CSTOPB | unix.CRTSCTS
	t.Cflag |= unix.CS8 | unix.CREAD | unix.CLOCAL
	t.Cc[unix.VMIN] = 1
	t.Cc[unix.VTIME] = 0
	if err := setTermiosBaud(fd, t, baud); err != nil {
		unix.Close(fd)
		return nil, fmt.Errorf("sdmux: %s: setting %d baud: %w", path, baud, err)
	}
	return &unixSerial{f: os.NewFile(uintptr(fd), path)}, nil
}

func (s *unixSerial) Read(p []byte) (int, error)        { return s.f.Read(p) }
func (s *unixSerial) Write(p []byte) (int, error)       { return s.f.Write(p) }
func (s *unixSerial) SetReadDeadline(t time.Time) error { return s.f.SetReadDeadline(t) }
func (s *unixSerial) Close() error                      { return s.f.Close() }
