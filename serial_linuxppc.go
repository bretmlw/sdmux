//go:build linux && (ppc64 || ppc64le)

package sdmux

import "golang.org/x/sys/unix"

// On PowerPC the plain termios already carries the speeds (there is no
// termios2), so TCGETS/TCSETS with BOTHER do what termios2 does elsewhere.

func getTermios(fd int) (*unix.Termios, error) {
	return unix.IoctlGetTermios(fd, unix.TCGETS)
}

func setTermiosBaud(fd int, t *unix.Termios, baud int) error {
	t.Cflag &^= unix.CBAUD | unix.CIBAUD
	t.Cflag |= unix.BOTHER
	t.Ispeed = uint32(baud)
	t.Ospeed = uint32(baud)
	return unix.IoctlSetTermios(fd, unix.TCSETS, t)
}
