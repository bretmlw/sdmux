//go:build darwin

package sdmux

import (
	"syscall"
	"unsafe"

	"golang.org/x/sys/unix"
)

func getTermios(fd int) (*unix.Termios, error) {
	return unix.IoctlGetTermios(fd, unix.TIOCGETA)
}

// IOSSIOSPEED = _IOW('T', 2, speed_t) from <IOKit/serial/ioss.h>; speed_t is
// an unsigned long (8 bytes).
const iossiospeed = 0x80085402

var standardBauds = map[int]bool{
	300: true, 600: true, 1200: true, 2400: true, 4800: true, 9600: true, 19200: true,
	38400: true, 57600: true, 115200: true, 230400: true,
}

// setTermiosBaud applies the termios settings at a standard rate, then sets
// any other rate (460800, 1500000, 3000000, ...) with IOSSIOSPEED, which is
// how macOS serial drivers take non-standard rates.
func setTermiosBaud(fd int, t *unix.Termios, baud int) error {
	speed := uint64(9600)
	if standardBauds[baud] {
		speed = uint64(baud)
	}
	t.Ispeed, t.Ospeed = speed, speed
	if err := unix.IoctlSetTermios(fd, unix.TIOCSETA, t); err != nil {
		return err
	}
	if standardBauds[baud] {
		return nil
	}
	s := uint64(baud)
	if _, _, errno := syscall.Syscall(syscall.SYS_IOCTL, uintptr(fd), iossiospeed, uintptr(unsafe.Pointer(&s))); errno != 0 {
		return errno
	}
	return nil
}
