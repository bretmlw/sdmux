package sdmux

import (
	"fmt"
	"sync"
	"time"
)

// ConsoleConfig sets up the target console port. The line is always 8 data
// bits, no parity, 1 stop bit, no flow control (the board only wires TX, RX
// and GND).
type ConsoleConfig struct {
	// Baud rate; 0 means 115200. The board's series resistors are sized for
	// up to 3 Mbaud; 1500000 is common on Rockchip consoles.
	Baud int
}

func (c ConsoleConfig) baud() int {
	if c.Baud <= 0 {
		return 115200
	}
	return c.Baud
}

// serialPort is the platform's serial port.
type serialPort interface {
	Read(p []byte) (int, error)
	Write(p []byte) (int, error)
	SetReadDeadline(t time.Time) error
	Close() error
}

// Console is the target's serial console. Read blocks until data arrives, the
// read deadline passes (os.ErrDeadlineExceeded) or the console is closed
// (ErrClosed); Close unblocks a pending Read.
//
// On Windows the COM port can only be open once, and the card switch is
// controlled through the same port, so while a Console is open the Board
// routes its GPIO requests through it. Close the Console before another
// program opens the port.
type Console struct {
	mu     sync.Mutex
	port   serialPort
	closed bool
}

// OpenConsole opens the target console. Only one Console per board can be
// open at a time on Windows; Linux and macOS open the port exclusively too
// (TIOCEXCL, plus an advisory lock that also stops a second sdmux run as root),
// so a second program (or a second Console) gets an error rather than half
// the data.
func (b *Board) OpenConsole(cfg ConsoleConfig) (*Console, error) {
	if b.info.ConsolePort == "" && b.sys.p.name() != "simulator" {
		return nil, fmt.Errorf("sdmux: board %s has no serial port (is the CP210x driver loaded?)", b.info.Serial)
	}
	var port serialPort
	err := b.do(func(d device) (err error) {
		port, err = d.openSerial(cfg)
		return
	})
	if err != nil {
		return nil, err
	}
	return &Console{port: port}, nil
}

func (c *Console) Read(p []byte) (int, error) {
	n, err := c.port.Read(p)
	if err != nil && c.isClosed() {
		return n, ErrClosed
	}
	return n, err
}

func (c *Console) Write(p []byte) (int, error) {
	if c.isClosed() {
		return 0, ErrClosed
	}
	return c.port.Write(p)
}

// SetReadDeadline makes Read return os.ErrDeadlineExceeded after t; the zero
// time removes the deadline.
func (c *Console) SetReadDeadline(t time.Time) error { return c.port.SetReadDeadline(t) }

// Close closes the port and unblocks Read.
func (c *Console) Close() error {
	c.mu.Lock()
	if c.closed {
		c.mu.Unlock()
		return nil
	}
	c.closed = true
	c.mu.Unlock()
	return c.port.Close()
}

func (c *Console) isClosed() bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.closed
}
