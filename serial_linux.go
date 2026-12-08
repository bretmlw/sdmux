//go:build linux && !ppc64 && !ppc64le

package sdmux

import "golang.org/x/sys/unix"

func getTermios(fd int) (*unix.Termios, error) {
	return unix.IoctlGetTermios(fd, unix.TCGETS2)
}

// setTermiosBaud uses termios2 with BOTHER, which takes any rate the driver
// supports (cp210x: up to 3 Mbaud), not only the Bxxxx constants.
func setTermiosBaud(fd int, t *unix.Termios, baud int) error {
	t.Cflag &^= unix.CBAUD | unix.CIBAUD
	t.Cflag |= unix.BOTHER
	t.Ispeed = uint32(baud)
	t.Ospeed = uint32(baud)
	return unix.IoctlSetTermios(fd, unix.TCSETS2, t)
}
