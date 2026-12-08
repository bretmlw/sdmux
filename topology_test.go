package sdmux

import (
	"strings"
	"testing"
)

func TestLinuxParent(t *testing.T) {
	cases := map[string]struct {
		parent string
		port   int
	}{
		"usb1":    {"", 0},
		"1-4":     {"usb1", 4},
		"1-4.2":   {"1-4", 2},
		"3-1.4.1": {"3-1.4", 1},
	}
	for name, want := range cases {
		p, port := linuxParent(name)
		if p != want.parent || port != want.port {
			t.Errorf("linuxParent(%q) = %q, %d; want %q, %d", name, p, port, want.parent, want.port)
		}
	}
}

func TestDarwinParent(t *testing.T) {
	cases := []struct {
		loc, parent uint32
		port        int
	}{
		{0x14120000, 0x14100000, 2},
		{0x14100000, 0, 1},
		{0x01234560, 0x01234500, 6},
		{0x14000000, 0, 0},
	}
	for _, c := range cases {
		p, port := darwinParent(c.loc)
		if p != c.parent || port != c.port {
			t.Errorf("darwinParent(%#08x) = %#08x, %d; want %#08x, %d", c.loc, p, port, c.parent, c.port)
		}
	}
}

func TestParseWindowsInstanceID(t *testing.T) {
	vid, pid, serial, ok := parseWindowsInstanceID(`USB\VID_10C4&PID_EA60\A8B6C5F0E0C2EC11`)
	if !ok || vid != 0x10c4 || pid != 0xea60 || serial != "A8B6C5F0E0C2EC11" {
		t.Errorf("CP2102N: %04x %04x %q %v", vid, pid, serial, ok)
	}
	if _, _, serial, ok := parseWindowsInstanceID(`USB\VID_1A86&PID_8091\5&2A1B3C4D&0&3`); !ok || serial != "" {
		t.Errorf("hub without serial: %q %v", serial, ok)
	}
	if _, _, _, ok := parseWindowsInstanceID(`USB\VID_05E3&PID_0749&MI_00\6&1234&0&0000`); ok {
		t.Error("interface of a composite device accepted")
	}
	if _, _, _, ok := parseWindowsInstanceID(`USBSTOR\Disk&Ven_Generic\000000000001&0`); ok {
		t.Error("USBSTOR accepted")
	}
}

func node(id, parent string, port int, vid, pid uint16, serial string) usbNode {
	return usbNode{ID: id, ParentID: parent, USBDevice: USBDevice{Path: id, VendorID: vid, ProductID: pid, Serial: serial, Port: port}}
}

func hubNode(id, parent string, port int, vid uint16) usbNode {
	n := node(id, parent, port, vid, 0x8091, "")
	n.IsHub = true
	return n
}

func TestFindPartialBoards(t *testing.T) {
	nodes := []usbNode{
		hubNode("usb1", "", 0, 0x1d6b),
		// A healthy board: not partial.
		hubNode("1-1", "usb1", 1, VendorWCH),
		node("1-1.2", "1-1", 2, VendorGenesys, 0x0751, ""),
		node("1-1.1", "1-1", 1, VendorSiliconLabs, ProductCP210x, "aaa"),
		// Dead CP2102N. The Genesys hub beside the reader is not a reader.
		hubNode("1-2", "usb1", 2, VendorWCH),
		hubNode("1-2.1", "1-2", 1, VendorGenesys),
		node("1-2.3", "1-2", 3, VendorGenesys, 0x0751, ""),
		// Hub alone.
		hubNode("1-3", "usb1", 3, VendorWCH),
		// A non-hub WCH device, such as a CH340 serial adapter: not a hub at all.
		node("1-4", "usb1", 4, VendorWCH, 0x7523, ""),
		// Another maker's hub: not a board.
		hubNode("1-5", "usb1", 5, 0x0bda),
	}
	got := findPartialBoards(nodes)
	if len(got) != 2 {
		t.Fatalf("got %+v", got)
	}
	if got[0].Hub.Path != "1-2" || got[0].Reader == nil || got[0].Reader.Path != "1-2.3" {
		t.Errorf("dead CP2102N: %+v", got[0])
	}
	if got[1].Hub.Path != "1-3" || got[1].Reader != nil {
		t.Errorf("hub alone: %+v", got[1])
	}
}

func TestUSBDevicesSkipsRootHubs(t *testing.T) {
	got := usbDevices([]usbNode{
		hubNode("usb1", "", 0, 0x1d6b),
		node("1-2", "usb1", 2, 0x046d, 0xc52b, "secret"),
		hubNode("1-1", "usb1", 1, VendorWCH),
	})
	if len(got) != 2 || got[0].Path != "1-1" || got[1].Path != "1-2" {
		t.Fatalf("got %+v", got)
	}
	if strings.Contains(got[1].String(), "secret") {
		t.Errorf("String() shows the serial: %s", got[1])
	}
}

func TestFindBoards(t *testing.T) {
	nodes := []usbNode{
		hubNode("usb1", "", 0, 0x1d6b),
		// Board A, as designed.
		hubNode("1-4", "usb1", 4, VendorWCH),
		node("1-4.2", "1-4", 2, VendorGenesys, 0x0751, ""),
		node("1-4.1", "1-4", 1, VendorSiliconLabs, ProductCP210x, "bbb"),
		// Board B, reader missing.
		hubNode("1-5", "usb1", 5, VendorWCH),
		node("1-5.1", "1-5", 1, VendorSiliconLabs, ProductCP210x, "aaa"),
		// An ordinary CP2102 dongle on a root port.
		node("1-3", "usb1", 3, VendorSiliconLabs, ProductCP210x, "0001"),
		// A CP2102 dongle in a dock whose Genesys hub also has a Genesys SD reader.
		hubNode("1-6", "usb1", 6, 0x05e3),
		node("1-6.2", "1-6", 2, VendorSiliconLabs, ProductCP210x, "ccc"),
		node("1-6.1", "1-6", 1, VendorGenesys, 0x0751, ""),
	}
	nodes[3].TTY = "/dev/ttyUSB0"

	boards := findBoards(nodes, false)
	if len(boards) != 2 {
		t.Fatalf("found %d boards, want 2: %+v", len(boards), boards)
	}
	a, b := boards[1], boards[0] // sorted by serial: aaa, bbb
	if a.Serial != "bbb" || !a.Complete() || a.Reader.Path != "1-4.2" || a.ConsolePort != "/dev/ttyUSB0" || len(a.Warnings) != 0 {
		t.Errorf("board A: %+v", a)
	}
	if b.Serial != "aaa" || b.Complete() || len(b.Warnings) == 0 {
		t.Errorf("board B should be incomplete with a warning: %+v", b)
	}
	// The dongle in a "dock" with a Genesys hub and reader is not a board...
	all := findBoards(nodes, true)
	if len(all) != 4 {
		t.Fatalf("ListAll found %d, want 4", len(all))
	}
	// ...and even ListAll pairs it only with warnings about the hub and ports.
	if c := all[3]; c.Serial != "ccc" || len(c.Warnings) < 2 {
		t.Errorf("dock dongle: %+v", c)
	}
}

func TestFindBoardsNoSerial(t *testing.T) {
	nodes := []usbNode{
		hubNode("1-4", "", 4, VendorWCH),
		node("1-4.2", "1-4", 2, VendorGenesys, 0x0751, ""),
		node("1-4.1", "1-4", 1, VendorSiliconLabs, ProductCP210x, ""),
	}
	boards := findBoards(nodes, false)
	if len(boards) != 1 || boards[0].Serial != "1-4.1" || len(boards[0].Warnings) == 0 {
		t.Errorf("board without serial: %+v", boards)
	}
}

func TestFindBoardsReaderIdentity(t *testing.T) {
	nodes := []usbNode{
		hubNode("usb1", "", 0, 0x1d6b),
		// A generic WCH hub with a CP2102N dongle and a different Genesys
		// reader: the reader must not be taken for the board's.
		hubNode("1-1", "usb1", 1, VendorWCH),
		node("1-1.1", "1-1", 1, VendorSiliconLabs, ProductCP210x, "dongle"),
		node("1-1.2", "1-1", 2, VendorGenesys, 0x0723, ""),
		// The same chips as the board, on the wrong ports.
		hubNode("1-2", "usb1", 2, VendorWCH),
		node("1-2.3", "1-2", 3, VendorSiliconLabs, ProductCP210x, "swapped"),
		node("1-2.4", "1-2", 4, VendorGenesys, ProductGL823K, ""),
		// The board as built.
		hubNode("1-3", "usb1", 3, VendorWCH),
		node("1-3.1", "1-3", 1, VendorSiliconLabs, ProductCP210x, "real"),
		node("1-3.2", "1-3", 2, VendorGenesys, ProductGL823K, ""),
	}
	got := map[string]Info{}
	for _, b := range findBoards(nodes, false) {
		got[b.Serial] = b
	}
	if b := got["dongle"]; b.Reader != nil {
		t.Errorf("a non-GL823K Genesys device was taken for the reader: %+v", b)
	}
	if w := got["swapped"].wrongPorts(); w == "" {
		t.Error("wrong hub ports not reported")
	}
	if b := got["real"]; b.Reader == nil || b.wrongPorts() != "" || len(b.Warnings) != 0 {
		t.Errorf("the real board: %+v (wrongPorts %q)", b, b.wrongPorts())
	}
}
