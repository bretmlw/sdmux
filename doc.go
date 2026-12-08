// Package sdmux controls the "Remote microSD & UART" board from a host computer.
//
// The board plugs into a target computer's microSD slot and holds the real
// card. Over one USB-C cable the host gets:
//
//   - a USB card reader (Genesys GL823K) that sees the card while it is
//     switched to the host ("reader" route),
//   - a USB serial port (Silicon Labs CP2102N) wired to the target's 3.3 V
//     console UART, and
//   - control of the card switch through the CP2102N's GPIO pins.
//
// All three sit behind the board's own USB hub (WCH CH334R), which is how this
// package pairs a serial port with its card reader when several boards are
// connected.
//
// # Quick start
//
//	b, err := sdmux.Open(ctx, "")        // the only connected board; or pass its serial number
//	if err != nil { ... }
//	defer b.Close()
//
//	img, err := sdmux.OpenImage("raspios.img.xz")
//	if err != nil { ... }
//	defer img.Close()
//
//	// Target should be powered off here (smart plug, PoE).
//	res, err := b.Flash(ctx, img, sdmux.FlashOptions{Verify: true, SwitchToTarget: true})
//	// Power the target on again.
//
//	con, err := b.OpenConsole(sdmux.ConsoleConfig{Baud: 115200})
//	// read the boot log from con
//
// # Platforms
//
// Linux, macOS and Windows are supported without cgo. Each has its own
// way of reaching the CP2102N's GPIO latch (usbfs, IOKit, Silicon Labs'
// CP210xRuntime.dll) and of finding and writing the card reader's disk; see
// docs/PLATFORMS.md for permissions and prerequisites.
//
// # Simulation
//
// [Simulator] returns a [System] backed by files in a directory instead of
// hardware. It follows the board's real behaviour (power-on route, card
// power delay, card disappearing from the reader when switched away), so code
// built on this package can be developed and tested without a board.
//
// # Hardware facts this package relies on
//
// GPIO.5 is SD_SW (high = card on target, the power-on default; low = card on
// the reader). GPIO.3 is the socket's card-detect switch (low = card present).
// GPIO.4 is wired to the GL823K's GPIO pin. The CP2102N's pins are in their
// factory open-drain mode, so writing a 1 releases a pin to its pull-up and
// reading the latch returns the pin level. docs/HARDWARE.md has the details
// and docs/BRINGUP.md lists what still has to be confirmed on real boards.
package sdmux
