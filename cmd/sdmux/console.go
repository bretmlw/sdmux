package main

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"

	"github.com/bretmlw/sdmux"
	"golang.org/x/term"
)

const escapeKey = 0x1d // Ctrl-]

// cmdConsole bridges the terminal and the target console. In raw mode Ctrl-C
// goes to the target; Ctrl-] quits.
func (c *cli) cmdConsole(ctx context.Context, b *sdmux.Board) error {
	baud := c.baud
	if baud <= 0 {
		baud = 115200
	}
	con, err := b.OpenConsole(sdmux.ConsoleConfig{Baud: baud})
	if err != nil {
		return err
	}
	defer con.Close()

	var logw io.Writer
	if c.logFile != "" {
		f, err := os.OpenFile(c.logFile, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o644)
		if err != nil {
			return err
		}
		defer f.Close()
		logw = f
	}

	tty := false
	if f, ok := c.stdin.(*os.File); ok && term.IsTerminal(int(f.Fd())) {
		old, err := term.MakeRaw(int(f.Fd()))
		if err != nil {
			return err
		}
		defer term.Restore(int(f.Fd()), old)
		tty = true
	}
	enableVirtualTerminal(c.stdout)
	quit := ""
	if tty {
		quit = "; Ctrl-] to quit"
	}
	fmt.Fprintf(c.stderr, "connected to %s (board %s) at %d baud%s\r\n", b.Info().ConsolePort, b.Serial(), baud, quit)

	errc := make(chan error, 2)
	go func() { // target -> terminal
		buf := make([]byte, 4096)
		for {
			n, err := con.Read(buf)
			if n > 0 {
				c.stdout.Write(buf[:n])
				if logw != nil {
					logw.Write(buf[:n])
				}
			}
			if err != nil {
				errc <- err
				return
			}
		}
	}()
	go func() { // terminal -> target
		buf := make([]byte, 1024)
		for {
			n, err := c.stdin.Read(buf)
			if n > 0 {
				data := buf[:n]
				if i := bytes.IndexByte(data, escapeKey); tty && i >= 0 {
					con.Write(data[:i])
					errc <- nil
					return
				}
				if _, werr := con.Write(data); werr != nil {
					errc <- werr
					return
				}
			}
			if err != nil {
				if errors.Is(err, io.EOF) {
					return // input closed (pipe): keep showing output until interrupted
				}
				errc <- err
				return
			}
		}
	}()

	select {
	case <-ctx.Done():
	case err := <-errc:
		if err != nil && !errors.Is(err, sdmux.ErrClosed) && !errors.Is(err, io.EOF) {
			return err
		}
	}
	fmt.Fprint(c.stderr, "\r\ndisconnected\r\n")
	return nil
}
