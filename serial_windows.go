//go:build windows

package sdmux

import (
	"errors"
	"fmt"
	"os"
	"sync"
	"sync/atomic"
	"time"
	"unsafe"

	"golang.org/x/sys/windows"
)

// winSerial is a COM port opened for synchronous I/O. Windows serialises
// all I/O on a synchronous handle, including the runtime DLL's
// DeviceIoControl, so every call (read, write, GPIO) takes ioMu: a sync.Mutex
// hands over fairly once a waiter has waited 1 ms, so the console's read
// loop cannot starve a card switch. Reads use a 100 ms timeout and loop, so
// a GPIO request, a write, a deadline or Close waits at most about 100 ms.
type winSerial struct {
	h       windows.Handle
	ioMu    sync.Mutex // held for each I/O call; guards closed
	closed  bool
	closing atomic.Bool
	dlMu    sync.Mutex
	dl      time.Time
	onClose func()
}

func openWinSerial(com string, baud int) (*winSerial, error) {
	h, err := openCOM(com)
	if err != nil {
		return nil, err
	}
	var dcb windows.DCB
	dcb.DCBlength = uint32(unsafeSizeofDCB)
	if err := windows.GetCommState(h, &dcb); err != nil {
		windows.CloseHandle(h)
		return nil, fmt.Errorf("sdmux: GetCommState(%s): %w", com, err)
	}
	dcb.BaudRate = uint32(baud)
	dcb.ByteSize = 8
	dcb.Parity = 0   // NOPARITY
	dcb.StopBits = 0 // ONESTOPBIT
	// fBinary | fDtrControl=DTR_CONTROL_ENABLE | fRtsControl=RTS_CONTROL_ENABLE;
	// no flow control, no error replacement.
	dcb.Flags = 0x0001 | 0x0010 | 0x1000
	if err := windows.SetCommState(h, &dcb); err != nil {
		windows.CloseHandle(h)
		return nil, fmt.Errorf("sdmux: SetCommState(%s, %d baud): %w", com, baud, err)
	}
	to := windows.CommTimeouts{
		ReadIntervalTimeout:        0xffffffff,
		ReadTotalTimeoutMultiplier: 0xffffffff,
		ReadTotalTimeoutConstant:   100, // return after 100 ms if nothing arrives
		WriteTotalTimeoutConstant:  5000,
	}
	if err := windows.SetCommTimeouts(h, &to); err != nil {
		windows.CloseHandle(h)
		return nil, fmt.Errorf("sdmux: SetCommTimeouts(%s): %w", com, err)
	}
	return &winSerial{h: h}, nil
}

// withHandle runs one I/O call on the port. It returns ErrClosed once Close
// has started, so a GPIO request can fall back to opening the port itself.
func (s *winSerial) withHandle(fn func(h windows.Handle) error) error {
	if s.closing.Load() {
		return ErrClosed
	}
	s.ioMu.Lock()
	defer s.ioMu.Unlock()
	if s.closed {
		return ErrClosed
	}
	return fn(s.h)
}

func (s *winSerial) Read(p []byte) (int, error) {
	if len(p) == 0 {
		return 0, nil
	}
	for {
		s.dlMu.Lock()
		dl := s.dl
		s.dlMu.Unlock()
		if !dl.IsZero() && !time.Now().Before(dl) {
			return 0, os.ErrDeadlineExceeded
		}
		var n uint32
		err := s.withHandle(func(h windows.Handle) error { return windows.ReadFile(h, p, &n, nil) })
		if n > 0 {
			return int(n), nil
		}
		if err != nil {
			return 0, err
		}
	}
}

func (s *winSerial) Write(p []byte) (int, error) {
	total := 0
	for total < len(p) {
		var n uint32
		err := s.withHandle(func(h windows.Handle) error { return windows.WriteFile(h, p[total:], &n, nil) })
		total += int(n)
		if err != nil {
			return total, err
		}
		if n == 0 {
			return total, errors.New("sdmux: serial write timed out")
		}
	}
	return total, nil
}

func (s *winSerial) SetReadDeadline(t time.Time) error {
	s.dlMu.Lock()
	s.dl = t
	s.dlMu.Unlock()
	return nil
}

// Close waits for the I/O call in progress (at most a 100 ms read, or a
// write) rather than cancelling it: CancelIoEx would also abort a GPIO
// request another goroutine is making through this handle.
func (s *winSerial) Close() error {
	if !s.closing.CompareAndSwap(false, true) {
		return nil
	}
	s.ioMu.Lock()
	s.closed = true
	err := windows.CloseHandle(s.h)
	s.ioMu.Unlock()
	if s.onClose != nil {
		s.onClose()
	}
	return err
}

const unsafeSizeofDCB = unsafe.Sizeof(windows.DCB{})
