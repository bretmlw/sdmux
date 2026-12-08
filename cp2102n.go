package sdmux

import "fmt"

// USB identifiers of the parts on the board.
const (
	VendorSiliconLabs = 0x10c4 // CP2102N
	ProductCP210x     = 0xea60 // shared by the whole CP210x family; PartNumber tells them apart
	VendorGenesys     = 0x05e3 // GL823K card reader
	ProductGL823K     = 0x0751 // the GL823K's product ID, confirmed on the first board
	VendorWCH         = 0x1a86 // CH334R hub
)

// Hub ports the board's CH334R reports. The schematic wires the GL823K to the
// pins it labels USB1 and the CP2102N to USB2, but the first board showed the
// CP2102N on port 1 and the reader on port 2 (macOS's system_profiler and
// Linux's lsusb -t, 2026-11-12). Discovery only warns on a mismatch, but
// Flash refuses a board whose ports are known and differ.
const (
	hubPortReader = 2
	hubPortBridge = 1
)

// CP2102N GPIO pins used by the board (pin n is bit n of the latch).
const (
	PinLEDTX      = 0 // GPIO.0: TX LED, only once configured for its TXT alternate function
	PinLEDRX      = 1 // GPIO.1: RX LED, only once configured for its RXT alternate function
	PinCardDetect = 3 // GPIO.3: socket card-detect switch, low = card present (100k pull-up)
	PinReaderGPIO = 4 // GPIO.4: wired to the GL823K's GPIO pin, which the GL823K drives low itself; unused
	PinSDSwitch   = 5 // GPIO.5: SD_SW, high = card on target (default), low = card on reader
)

// cardDetectActiveLow is the card-detect polarity. The TF-01A switch closes
// to ground when a card is inserted. UNVERIFIED on hardware (docs/BRINGUP.md).
const cardDetectActiveLow = true

// PartNumber values returned by the CP210x "get part number" request.
const (
	PartCP2102NQFN28 = 0x20 // the part on this board
	PartCP2102NQFN24 = 0x21
	PartCP2102NQFN20 = 0x22
)

// CP210x vendor requests. Values from Silicon Labs AN571 and the Linux
// cp210x driver (drivers/usb/serial/cp210x.c), which uses the same requests
// for its gpiochip on the CP2102N.
const (
	reqTypeVendorOut = 0x40 // host to device, vendor, device recipient
	reqTypeVendorIn  = 0xc0 // device to host, vendor, device recipient
	reqVendor        = 0xff // CP210X_VENDOR_SPECIFIC

	valReadLatch  = 0x00c2 // read GPIO latch / pin levels, 1 byte
	valWriteLatch = 0x37e1 // write GPIO latch; wIndex = value<<8 | mask
	valPartNumber = 0x370b // read part number, 1 byte
	valFirmware   = 0x0010 // CP2102N firmware version, 3 bytes
)

// controlRequest is a USB control transfer on endpoint 0.
type controlRequest struct {
	RequestType uint8
	Request     uint8
	Value       uint16
	Index       uint16
	Length      uint16 // bytes to read (IN) or write (OUT)
}

func (r controlRequest) in() bool { return r.RequestType&0x80 != 0 }

func (r controlRequest) String() string {
	return fmt.Sprintf("bmRequestType=%#02x bRequest=%#02x wValue=%#04x wIndex=%#04x wLength=%d",
		r.RequestType, r.Request, r.Value, r.Index, r.Length)
}

func readLatchRequest() controlRequest {
	return controlRequest{RequestType: reqTypeVendorIn, Request: reqVendor, Value: valReadLatch, Length: 1}
}

// writeLatchRequest sets the pins in mask to the corresponding bits of value
// and leaves the other pins alone.
func writeLatchRequest(mask, value uint8) controlRequest {
	return controlRequest{
		RequestType: reqTypeVendorOut,
		Request:     reqVendor,
		Value:       valWriteLatch,
		Index:       uint16(value&mask)<<8 | uint16(mask),
	}
}

func partNumberRequest() controlRequest {
	return controlRequest{RequestType: reqTypeVendorIn, Request: reqVendor, Value: valPartNumber, Length: 1}
}

func firmwareRequest() controlRequest {
	return controlRequest{RequestType: reqTypeVendorIn, Request: reqVendor, Value: valFirmware, Length: 3}
}

// Route is where the card is connected.
type Route int

const (
	// RouteTarget connects the card to the target computer (SD_SW high). This
	// is the board's power-on state and what a CP2102N reset returns to.
	RouteTarget Route = iota
	// RouteReader connects the card to the board's USB card reader (SD_SW low).
	RouteReader
)

func (r Route) String() string {
	switch r {
	case RouteTarget:
		return "target"
	case RouteReader:
		return "reader"
	}
	return fmt.Sprintf("Route(%d)", int(r))
}

// MarshalText encodes a Route as "target" or "reader" (so JSON shows names).
func (r Route) MarshalText() ([]byte, error) {
	if r != RouteTarget && r != RouteReader {
		return nil, fmt.Errorf("sdmux: invalid route %d", int(r))
	}
	return []byte(r.String()), nil
}

// UnmarshalText accepts what ParseRoute accepts.
func (r *Route) UnmarshalText(b []byte) error {
	v, err := ParseRoute(string(b))
	if err == nil {
		*r = v
	}
	return err
}

// ParseRoute accepts "target" (or "dut", "device") and "reader" (or "host").
func ParseRoute(s string) (Route, error) {
	switch s {
	case "target", "dut", "device":
		return RouteTarget, nil
	case "reader", "host":
		return RouteReader, nil
	}
	return 0, fmt.Errorf("sdmux: unknown route %q (want target or reader)", s)
}

func routeFromPins(pins uint8) Route {
	if pins&(1<<PinSDSwitch) != 0 {
		return RouteTarget
	}
	return RouteReader
}

func routePinValue(r Route) uint8 {
	if r == RouteTarget {
		return 1 << PinSDSwitch
	}
	return 0
}

func cardPresentFromPins(pins uint8) bool {
	low := pins&(1<<PinCardDetect) == 0
	return low == cardDetectActiveLow
}
