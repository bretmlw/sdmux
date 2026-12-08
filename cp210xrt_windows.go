//go:build windows

package sdmux

import (
	"fmt"
	"sync"
	"unsafe"

	"golang.org/x/sys/windows"
)

// Silicon Labs' CP210x runtime library (from Silicon Labs' CP210x software
// downloads, AN978/AN223, not the VCP driver package). It talks to the VCP
// driver through the COM port handle. It is loaded from the executable's
// directory or System32 only (not the current directory or PATH), so a
// stray DLL elsewhere cannot be picked up.
//
// UNVERIFIED: that the runtime's latch functions support the CP2102N (AN223
// lists CP2103/4/5/8; AN978 is believed to add the CP2102N), and that its
// latch bit order is GPIO.n = bit n as on the wire. Confirm on a real board
// (docs/BRINGUP.md).
var (
	rtOnce            sync.Once
	rtErr             error
	procReadLatch     *windows.Proc
	procWriteLatch    *windows.Proc
	procGetPartNumber *windows.Proc
)

func loadRuntime() error {
	rtOnce.Do(func() {
		h, err := windows.LoadLibraryEx("CP210xRuntime.dll", 0,
			windows.LOAD_LIBRARY_SEARCH_APPLICATION_DIR|windows.LOAD_LIBRARY_SEARCH_SYSTEM32)
		if err != nil {
			rtErr = fmt.Errorf("%w: CP210xRuntime.dll not found next to the executable or in System32; get it from Silicon Labs' CP210x software (AN978) and put it next to the executable (%v)", ErrUnsupported, err)
			return
		}
		dll := &windows.DLL{Name: "CP210xRuntime.dll", Handle: h}
		for _, p := range []struct {
			name string
			dst  **windows.Proc
		}{{"CP210xRT_ReadLatch", &procReadLatch}, {"CP210xRT_WriteLatch", &procWriteLatch}, {"CP210xRT_GetPartNumber", &procGetPartNumber}} {
			if *p.dst, err = dll.FindProc(p.name); err != nil {
				rtErr = fmt.Errorf("%w: CP210xRuntime.dll has no %s: %v", ErrUnsupported, p.name, err)
				return
			}
		}
	})
	return rtErr
}

var cp210xStatus = map[uintptr]string{
	0x01: "invalid handle",
	0x02: "invalid parameter",
	0x03: "device I/O failed",
	0x04: "function not supported",
	0x05: "global data error",
	0x06: "file error",
	0x08: "command failed",
	0x09: "invalid access type",
	0xff: "device not found",
}

// rtCall calls a runtime function. Callers pass Go pointers converted to
// uintptr in the call itself; uintptrescapes keeps them on the heap and alive
// for the call (as windows.Proc.Call does for its own callers).
//
//go:uintptrescapes
func rtCall(p **windows.Proc, args ...uintptr) error {
	if err := loadRuntime(); err != nil {
		return err
	}
	r, _, _ := (*p).Call(args...)
	if st := r & 0xff; st != 0 {
		msg := cp210xStatus[st]
		if msg == "" {
			msg = "unknown error"
		}
		return fmt.Errorf("sdmux: %s: %s (status %#02x)", (*p).Name, msg, st)
	}
	return nil
}

func rtReadLatch(h windows.Handle) (uint8, error) {
	var latch uint16
	if err := rtCall(&procReadLatch, uintptr(h), uintptr(unsafe.Pointer(&latch))); err != nil {
		return 0, err
	}
	return uint8(latch), nil
}

func rtWriteLatch(h windows.Handle, mask, value uint8) error {
	return rtCall(&procWriteLatch, uintptr(h), uintptr(mask), uintptr(value&mask))
}

func rtPartNumber(h windows.Handle) (uint8, error) {
	var pn uint8
	if err := rtCall(&procGetPartNumber, uintptr(h), uintptr(unsafe.Pointer(&pn))); err != nil {
		return 0, err
	}
	return pn, nil
}
