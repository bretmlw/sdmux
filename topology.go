package sdmux

import (
	"fmt"
	"regexp"
	"sort"
	"strconv"
	"strings"
)

// USBDevice describes one USB device as the OS reports it.
type USBDevice struct {
	// Path is the platform's stable location for the device: the sysfs name on
	// Linux ("1-4.2"), the IOKit locationID on macOS ("0x14120000"), the PnP
	// instance ID on Windows ("USB\VID_10C4&PID_EA60\0123").
	Path         string `json:"path"`
	VendorID     uint16 `json:"vendor_id"`
	ProductID    uint16 `json:"product_id"`
	Manufacturer string `json:"manufacturer,omitempty"`
	Product      string `json:"product,omitempty"`
	Serial       string `json:"serial,omitempty"`
	// Port is the device's port number on its parent hub (0 if unknown).
	Port int `json:"port,omitempty"`
}

func (d USBDevice) String() string {
	s := fmt.Sprintf("%04x:%04x at %s", d.VendorID, d.ProductID, d.Path)
	if d.Product != "" {
		s += " (" + d.Product + ")"
	}
	return s
}

// Info describes a connected board. It is what List returns and what a Board
// was opened from.
type Info struct {
	// Serial is the CP2102N's USB serial number. It is unique per chip and is
	// the board's identity; pass it to Open.
	Serial string `json:"serial"`
	// ConsolePort is the serial device for the target console ("/dev/ttyUSB0",
	// "/dev/cu.usbserial-0123", "COM5"). Empty if the OS has no driver bound.
	ConsolePort string `json:"console_port,omitempty"`
	// Bridge is the CP2102N (UART + card switch control).
	Bridge USBDevice `json:"bridge"`
	// Hub is the board's CH334R hub, if the OS reported it.
	Hub *USBDevice `json:"hub,omitempty"`
	// Reader is the GL823K card reader, or nil if it was not found.
	Reader *USBDevice `json:"reader,omitempty"`
	// Warnings lists anything unexpected about the topology (missing reader,
	// unexpected port numbers or vendor IDs). An empty list means the board
	// looks exactly as designed.
	Warnings []string `json:"warnings,omitempty"`
}

// Complete reports whether both the CP2102N and the card reader were found.
func (i Info) Complete() bool { return i.Reader != nil }

// wrongPorts describes a hub port layout that is not the board's (CP2102N on
// port 1, reader on port 2), or returns "" if it matches or a port is
// unknown. Flash refuses such a board: a CP210x dongle and a card reader on a
// generic hub with the same chips would otherwise pass for one.
func (i Info) wrongPorts() string {
	if i.Reader == nil || i.Bridge.Port == 0 || i.Reader.Port == 0 {
		return ""
	}
	if i.Bridge.Port == hubPortBridge && i.Reader.Port == hubPortReader {
		return ""
	}
	return fmt.Sprintf("the CP2102N is on hub port %d and the reader on port %d, but the board has them on ports %d and %d",
		i.Bridge.Port, i.Reader.Port, hubPortBridge, hubPortReader)
}

// usbNode is one device from a platform's enumeration, with enough topology
// to pair a CP2102N with its sibling card reader.
type usbNode struct {
	USBDevice
	ID       string // same as Path; the key for ParentID
	ParentID string // "" for root devices
	IsHub    bool
	TTY      string // serial port bound to this device, if any
}

// findBoards picks the boards out of a platform's device list.
//
// A board is a CP2102N (10c4:ea60) on a WCH hub (1a86, the board's CH334R)
// that also has a Genesys GL823K card reader (05e3:0751) on it. Other Genesys
// devices on the hub are not taken for the reader. A CP2102N on a WCH hub without a Genesys sibling is returned
// too, marked incomplete, so a board whose reader failed to enumerate still
// shows up. Other CP210x devices are skipped unless all is true (or their
// product string names the board): requiring the WCH hub keeps an ordinary
// USB-serial dongle in a dock with a Genesys hub and SD reader from being
// taken for a board, which would make Flash write the dock's card.
func findBoards(nodes []usbNode, all bool) []Info {
	byID := make(map[string]*usbNode, len(nodes))
	children := make(map[string][]*usbNode)
	for i := range nodes {
		n := &nodes[i]
		byID[n.ID] = n
		if n.ParentID != "" {
			children[n.ParentID] = append(children[n.ParentID], n)
		}
	}

	var boards []Info
	for i := range nodes {
		n := &nodes[i]
		if n.VendorID != VendorSiliconLabs || n.ProductID != ProductCP210x {
			continue
		}
		info := Info{Serial: n.Serial, ConsolePort: n.TTY, Bridge: n.USBDevice}
		if info.Serial == "" {
			info.Warnings = append(info.Warnings, "CP2102N reports no serial number; it cannot be told apart from other boards")
			info.Serial = n.ID
		}

		parent := byID[n.ParentID]
		if parent != nil {
			hub := parent.USBDevice
			info.Hub = &hub
		}
		var readers []*usbNode
		var others []string
		for _, s := range children[n.ParentID] {
			if s == n || s.VendorID != VendorGenesys || s.IsHub { // Genesys also makes hubs
				continue
			}
			if s.ProductID != ProductGL823K {
				others = append(others, fmt.Sprintf("%04x:%04x", s.VendorID, s.ProductID))
				continue
			}
			readers = append(readers, s)
		}
		named := strings.Contains(strings.ToLower(n.Product), "microsd")
		wchHub := parent != nil && parent.VendorID == VendorWCH

		switch {
		case n.ParentID == "" || (parent != nil && !parent.IsHub):
			if !all && !named {
				continue
			}
			info.Warnings = append(info.Warnings, "CP2102N is not behind a hub; this is not the board's topology")
		case !wchHub && !all && !named:
			continue
		case len(readers) == 0:
			msg := "no GL823K card reader (05e3:0751) found next to the CP2102N"
			if len(others) > 0 {
				msg += "; ignoring other Genesys devices " + strings.Join(others, ", ")
			}
			info.Warnings = append(info.Warnings, msg)
		default:
			sort.Slice(readers, func(a, b int) bool { return readers[a].Port < readers[b].Port })
			r := readers[0].USBDevice
			info.Reader = &r
			if len(readers) > 1 {
				info.Warnings = append(info.Warnings, fmt.Sprintf("%d GL823K readers on the hub; using the one on port %d", len(readers), r.Port))
			}
		}
		if parent != nil && !wchHub {
			info.Warnings = append(info.Warnings, fmt.Sprintf("parent hub is %04x:%04x, expected a WCH CH334R (1a86)", parent.VendorID, parent.ProductID))
		}
		if n.Port != 0 && n.Port != hubPortBridge {
			info.Warnings = append(info.Warnings, fmt.Sprintf("CP2102N is on hub port %d, expected %d", n.Port, hubPortBridge))
		}
		if info.Reader != nil && info.Reader.Port != 0 && info.Reader.Port != hubPortReader {
			info.Warnings = append(info.Warnings, fmt.Sprintf("card reader is on hub port %d, expected %d", info.Reader.Port, hubPortReader))
		}
		boards = append(boards, info)
	}
	sort.Slice(boards, func(a, b int) bool { return boards[a].Serial < boards[b].Serial })
	return boards
}

// PartialBoard is a WCH hub with no CP210x device on it. That is how a board
// looks when its CP2102N failed to enumerate, but an unrelated hub built on a
// WCH chip looks the same, so treat it as a diagnostic hint only.
type PartialBoard struct {
	Hub USBDevice `json:"hub"`
	// Reader is a Genesys device on the hub, or nil if there is none.
	Reader *USBDevice `json:"reader,omitempty"`
}

// findPartialBoards picks out the WCH hubs that have no CP210x device on them.
func findPartialBoards(nodes []usbNode) []PartialBoard {
	children := make(map[string][]*usbNode)
	for i := range nodes {
		if nodes[i].ParentID != "" {
			children[nodes[i].ParentID] = append(children[nodes[i].ParentID], &nodes[i])
		}
	}
	var partial []PartialBoard
next:
	for i := range nodes {
		n := &nodes[i]
		if !n.IsHub || n.VendorID != VendorWCH {
			continue
		}
		p := PartialBoard{Hub: n.USBDevice}
		kids := children[n.ID]
		sort.Slice(kids, func(a, b int) bool { return kids[a].Port < kids[b].Port })
		for _, k := range kids {
			if k.VendorID == VendorSiliconLabs && k.ProductID == ProductCP210x {
				continue next
			}
			if k.VendorID == VendorGenesys && !k.IsHub && p.Reader == nil {
				r := k.USBDevice
				p.Reader = &r
			}
		}
		partial = append(partial, p)
	}
	sort.Slice(partial, func(a, b int) bool { return partial[a].Hub.Path < partial[b].Hub.Path })
	return partial
}

// usbDevices returns every device except the OS's root hubs, sorted by path.
func usbDevices(nodes []usbNode) []USBDevice {
	const vendorLinuxRootHub = 0x1d6b
	var devs []USBDevice
	for i := range nodes {
		if nodes[i].VendorID != vendorLinuxRootHub {
			devs = append(devs, nodes[i].USBDevice)
		}
	}
	sort.Slice(devs, func(a, b int) bool { return devs[a].Path < devs[b].Path })
	return devs
}

// linuxParent splits a sysfs USB device name into its parent and port:
// "1-4.2" -> ("1-4", 2), "1-4" -> ("usb1", 4), "usb1" -> ("", 0).
func linuxParent(name string) (parent string, port int) {
	if strings.HasPrefix(name, "usb") {
		return "", 0
	}
	if i := strings.LastIndexByte(name, '.'); i >= 0 {
		p, _ := strconv.Atoi(name[i+1:])
		return name[:i], p
	}
	if i := strings.IndexByte(name, '-'); i >= 0 {
		p, _ := strconv.Atoi(name[i+1:])
		return "usb" + name[:i], p
	}
	return "", 0
}

// darwinParent derives the parent's locationID and the port from an IOKit
// locationID. The top byte is the bus; each following nibble is a hub port,
// left to right, with trailing zeros: 0x14120000 is bus 0x14, port 1, then
// port 2. Its parent is 0x14100000 and its port is 2. A device on a root
// port (0x14100000) gets parent 0 ("none"): IOKit has no device for the bus
// itself, so root-port devices must not all look like siblings.
func darwinParent(loc uint32) (parent uint32, port int) {
	for shift := 0; shift < 24; shift += 4 {
		if nib := (loc >> shift) & 0xf; nib != 0 {
			parent = loc &^ (0xf << shift)
			if parent&0x00ffffff == 0 {
				parent = 0
			}
			return parent, int(nib)
		}
	}
	return 0, 0
}

var winVIDPID = regexp.MustCompile(`(?i)VID_([0-9A-F]{4})&PID_([0-9A-F]{4})`)

// parseWindowsInstanceID splits "USB\VID_10C4&PID_EA60\0123" into its IDs and
// serial. ok is false for anything that is not a whole USB device (for
// example a composite device's "&MI_00" interface). Windows makes up an
// instance ID containing '&' when a device has no serial number; serial is ""
// then.
func parseWindowsInstanceID(id string) (vid, pid uint16, serial string, ok bool) {
	parts := strings.Split(id, `\`)
	if len(parts) != 3 || !strings.EqualFold(parts[0], "USB") {
		return 0, 0, "", false
	}
	if strings.Contains(strings.ToUpper(parts[1]), "&MI_") {
		return 0, 0, "", false
	}
	m := winVIDPID.FindStringSubmatch(parts[1])
	if m == nil {
		return 0, 0, "", false
	}
	v, _ := strconv.ParseUint(m[1], 16, 16)
	p, _ := strconv.ParseUint(m[2], 16, 16)
	serial = parts[2]
	if strings.Contains(serial, "&") {
		serial = ""
	}
	return uint16(v), uint16(p), serial, true
}
