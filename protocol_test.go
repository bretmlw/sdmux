package sdmux

import (
	"testing"
)

func TestWriteLatchEncoding(t *testing.T) {
	// Same encoding as Linux cp210x_gpio_set(): wIndex = state<<8 | mask.
	cases := []struct {
		mask, value uint8
		index       uint16
	}{
		{1 << PinSDSwitch, 0, 0x0020},                // card to reader
		{1 << PinSDSwitch, 1 << PinSDSwitch, 0x2020}, // card to target
		{1 << PinSDSwitch, 0xff, 0x2020},             // bits outside the mask are dropped
		{0x30, 0x10, 0x1030},
	}
	for _, c := range cases {
		r := writeLatchRequest(c.mask, c.value)
		if r.RequestType != 0x40 || r.Request != 0xff || r.Value != 0x37e1 || r.Length != 0 {
			t.Fatalf("writeLatchRequest header = %s", r)
		}
		if r.Index != c.index {
			t.Errorf("writeLatchRequest(%#x, %#x).Index = %#04x, want %#04x", c.mask, c.value, r.Index, c.index)
		}
	}
	if r := readLatchRequest(); r.RequestType != 0xc0 || r.Request != 0xff || r.Value != 0x00c2 || r.Length != 1 || !r.in() {
		t.Errorf("readLatchRequest = %s", r)
	}
	if r := partNumberRequest(); r.Value != 0x370b || r.Length != 1 {
		t.Errorf("partNumberRequest = %s", r)
	}
}

func TestPinDecoding(t *testing.T) {
	if routeFromPins(0xff) != RouteTarget {
		t.Error("all pins high should be the target route (power-on default)")
	}
	if routeFromPins(0xff&^(1<<PinSDSwitch)) != RouteReader {
		t.Error("SD_SW low should be the reader route")
	}
	if cardPresentFromPins(0xff) {
		t.Error("card-detect high should mean no card")
	}
	if !cardPresentFromPins(0xff &^ (1 << PinCardDetect)) {
		t.Error("card-detect low should mean card present")
	}
	if routePinValue(RouteTarget) != 1<<PinSDSwitch || routePinValue(RouteReader) != 0 {
		t.Error("routePinValue")
	}
}

func TestParseRoute(t *testing.T) {
	for s, want := range map[string]Route{"target": RouteTarget, "dut": RouteTarget, "reader": RouteReader, "host": RouteReader} {
		if got, err := ParseRoute(s); err != nil || got != want {
			t.Errorf("ParseRoute(%q) = %v, %v", s, got, err)
		}
	}
	if _, err := ParseRoute("sideways"); err == nil {
		t.Error("ParseRoute accepted junk")
	}
}
