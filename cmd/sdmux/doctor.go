package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"runtime"
	"time"

	"github.com/bretmlw/sdmux"
)

const (
	// routeHoldCheck is how long the switch test waits after the disk appears
	// before re-reading the route. Starting a card draws the most current, so
	// a supply sag that resets the CP2102N shows up here.
	routeHoldCheck = time.Second
	// diskGoneTimeout is how long the OS gets to notice the card has left.
	diskGoneTimeout = 10 * time.Second
	// noCardMediaTimeout limits the wait for a disk when card-detect reports an
	// empty socket. The wait still happens, to catch reversed card-detect.
	noCardMediaTimeout = 5 * time.Second
)

// doctorReport prints check results and remembers whether any failed.
type doctorReport struct {
	out    io.Writer
	failed bool
}

func (r *doctorReport) ok(name, value string) {
	fmt.Fprintf(r.out, "  ok   %-12s %s\n", name+":", value)
}

func (r *doctorReport) fail(name string, err error) {
	r.failed = true
	fmt.Fprintf(r.out, "  FAIL %-12s %v\n", name+":", err)
}

func (r *doctorReport) skip(name, why string) {
	fmt.Fprintf(r.out, "  --   %-12s %s\n", name+":", why)
}

func (r *doctorReport) check(name string, fn func() (string, error)) bool {
	v, err := fn()
	if err != nil {
		r.fail(name, err)
		return false
	}
	r.ok(name, v)
	return true
}

// cmdDoctor checks every board (and other CP210x devices) step by step and
// prints what worked, for bring-up and bug reports. It changes nothing unless
// --switch asks for the switch test.
func (c *cli) cmdDoctor(ctx context.Context) error {
	out := c.stdout
	sys, err := c.system()
	if err != nil {
		return err
	}
	fmt.Fprintf(out, "sdmux %s, %s/%s, backend %s\n\n", version, runtime.GOOS, runtime.GOARCH, sys.Name())
	all, err := sys.ListAll(ctx)
	if err != nil {
		fmt.Fprintf(out, "FAIL listing USB devices: %v\n", err)
		return err
	}
	r := &doctorReport{out: out}
	for _, info := range all {
		c.doctorDevice(ctx, sys, r, info)
	}
	boards, err := sys.List(ctx)
	if err != nil {
		return err
	}
	if err := c.doctorPartial(ctx, sys, len(boards)); err != nil {
		return err
	}
	if len(boards) == 0 {
		return c.doctorNoBoard(ctx, sys)
	}
	if c.doSw {
		if err := c.doctorSwitch(ctx, sys, r); err != nil {
			return err
		}
	}
	if r.failed {
		return errors.New("some checks failed (see above)")
	}
	return nil
}

// doctorDevice runs the read-only checks on one CP210x device.
func (c *cli) doctorDevice(ctx context.Context, sys *sdmux.System, r *doctorReport, info sdmux.Info) {
	out := c.stdout
	fmt.Fprintf(out, "CP210x %s\n", info.Serial)
	fmt.Fprintf(out, "  bridge:  %s\n", info.Bridge)
	if info.Hub != nil {
		fmt.Fprintf(out, "  hub:     %s\n", *info.Hub)
	}
	if info.Reader != nil {
		fmt.Fprintf(out, "  reader:  %s\n", *info.Reader)
	} else {
		fmt.Fprintln(out, "  reader:  not found")
	}
	port := info.ConsolePort
	if port == "" {
		port = "none (no driver bound?)"
	}
	fmt.Fprintf(out, "  console: %s\n", port)
	for _, w := range info.Warnings {
		fmt.Fprintf(out, "  warning: %s\n", w)
	}
	b, err := sys.Open(ctx, info.Serial)
	if err != nil {
		fmt.Fprintf(out, "  (not a board: %v)\n\n", err)
		return
	}
	defer b.Close()
	r.check("part number", func() (string, error) {
		pn, err := b.PartNumber(ctx)
		if err != nil {
			return "", err
		}
		if pn != sdmux.PartCP2102NQFN28 {
			return "", fmt.Errorf("%#02x, expected %#02x (CP2102N QFN28)", pn, sdmux.PartCP2102NQFN28)
		}
		return fmt.Sprintf("%#02x (CP2102N QFN28)", pn), nil
	})
	r.check("firmware", func() (string, error) {
		v, err := b.FirmwareVersion(ctx)
		if errors.Is(err, sdmux.ErrUnsupported) {
			return "not readable on this platform", nil
		}
		return v, err
	})
	var st sdmux.Status
	r.check("pins", func() (string, error) {
		var err error
		st, err = b.Status(ctx)
		if err != nil {
			return "", err
		}
		card := "socket empty"
		if st.CardPresent {
			card = "card present"
		}
		return fmt.Sprintf("%08b: card on %s, %s", st.Pins, st.Route, card), nil
	})
	if st.Route == sdmux.RouteReader && info.Reader != nil && !st.CardPresent {
		r.skip("disk", "socket empty, so no disk expected")
	}
	if st.Route == sdmux.RouteReader && info.Reader != nil && st.CardPresent {
		r.check("disk", func() (string, error) {
			if st.Media == nil {
				return "", errors.New("card is on the reader but the OS has no disk for it")
			}
			return fmt.Sprintf("%s, %s, %d-byte sectors", st.Media.Path, humanBytes(st.Media.Size), st.Media.SectorSize), nil
		})
	}
	if info.ConsolePort != "" {
		r.check("console", func() (string, error) {
			con, err := b.OpenConsole(sdmux.ConsoleConfig{})
			if err != nil {
				return "", err
			}
			con.Close()
			return "opens at 115200 baud", nil
		})
	}
	fmt.Fprintln(out)
}

// doctorPartial reports WCH hubs with no CP210x device on them. A board is
// identified by its CP2102N, so nothing else would mention a board whose
// CP2102N is dead. Once real boards were found, an empty WCH hub is most
// likely unrelated, so only hubs with a reader on them are reported then.
func (c *cli) doctorPartial(ctx context.Context, sys *sdmux.System, boards int) error {
	partial, err := sys.PartialBoards(ctx)
	if err != nil {
		return err
	}
	out := c.stdout
	for _, p := range partial {
		if p.Reader == nil && boards > 0 {
			continue
		}
		fmt.Fprintln(out, "Possible board with no CP2102N")
		fmt.Fprintf(out, "  hub:     %s\n", p.Hub)
		if p.Reader != nil {
			fmt.Fprintf(out, "  reader:  %s\n", *p.Reader)
			fmt.Fprintln(out, "  The hub and reader are on USB but the CP2102N is not, so the card cannot be\n"+
				"  switched and the console will not open. Check U3 and its +3V3 output (TP2).")
		} else {
			fmt.Fprintln(out, "  reader:  not found")
			fmt.Fprintln(out, "  Only the hub is on USB. Check the hub's downstream connections and the power\n"+
				"  to U1 and U3 (TP1 should be 5 V, TP2 3.3 V).")
		}
		fmt.Fprintln(out, "  An unrelated hub built on a WCH chip looks the same.")
		fmt.Fprintln(out)
	}
	return nil
}

// doctorNoBoard lists what the OS can see, so the output alone is enough to
// tell a dead board from a hub with an unexpected vendor ID, on every OS.
func (c *cli) doctorNoBoard(ctx context.Context, sys *sdmux.System) error {
	devs, err := sys.USBDevices(ctx)
	if err != nil {
		return err
	}
	out := c.stdout
	fmt.Fprintln(out, "No board found. A board is a WCH 1a86 hub with a Genesys 05e3 card reader and a\n"+
		"10c4:ea60 CP2102N on it. If it is not listed below, check that the cable carries\n"+
		"data as well as power, and that TP1 on the board reads 5 V.")
	fmt.Fprintln(out, "\nUSB devices this computer can see:")
	if len(devs) == 0 {
		fmt.Fprintln(out, "  none")
	}
	for _, d := range devs {
		fmt.Fprintf(out, "  %s\n", d)
	}
	return sdmux.ErrNotFound
}

// doctorSwitch moves the card to the reader and back, then restores the route
// it started on, whatever fails along the way. It only ever touches a real
// board with the expected part number, never another CP210x device.
func (c *cli) doctorSwitch(ctx context.Context, sys *sdmux.System, r *doctorReport) error {
	b, err := sys.Open(ctx, c.board)
	if err != nil {
		return err
	}
	defer b.Close()
	pn, err := b.PartNumber(ctx)
	if err != nil {
		return err
	}
	if pn != sdmux.PartCP2102NQFN28 {
		return fmt.Errorf("not switching board %s: part number %#02x, expected %#02x", b.Serial(), pn, sdmux.PartCP2102NQFN28)
	}
	if err := c.confirm("run the switch test", fmt.Sprintf("This switches the card on board %s to the reader and back, which cuts the\n"+
		"target's card power. The card is not written to, but the target should be powered off.", b.Serial())); err != nil {
		return err
	}
	if err := b.TryLock(); err != nil {
		return err
	}
	start, err := b.Route(ctx)
	if err != nil {
		return err
	}

	fmt.Fprintf(c.stdout, "Switch test, board %s (card started on the %s)\n", b.Serial(), start)
	defer func() {
		rctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
		defer cancel()
		if got, err := b.Route(rctx); err == nil && got == start {
			r.ok("restored", "card is on the "+start.String())
			return
		}
		if err := b.SetRoute(rctx, start); err != nil {
			r.fail("restored", fmt.Errorf("could not put the card back on the %s: %w", start, err))
			return
		}
		r.ok("restored", "card is on the "+start.String())
	}()

	toRoute := func(to sdmux.Route) bool {
		return r.check("to "+to.String(), func() (string, error) {
			if err := b.SetRoute(ctx, to); err != nil {
				return "", err
			}
			return "pin reads " + to.String(), nil
		})
	}
	if start == sdmux.RouteReader && !toRoute(sdmux.RouteTarget) {
		return nil
	}
	present, err := b.CardPresent(ctx)
	if err != nil {
		r.fail("card detect", err)
		return nil
	}
	if !toRoute(sdmux.RouteReader) {
		return nil
	}
	disk := c.doctorSwitchDisk(ctx, b, r, present)
	if ctx.Err() != nil {
		return ctx.Err()
	}
	if !toRoute(sdmux.RouteTarget) {
		return nil
	}
	if disk {
		r.check("disk gone", func() (string, error) {
			return waitDiskGone(ctx, b, diskGoneTimeout)
		})
	}
	return ctx.Err()
}

// doctorSwitchDisk checks the card reaches the host and the route holds while
// it starts. It reports whether a disk appeared.
func (c *cli) doctorSwitchDisk(ctx context.Context, b *sdmux.Board, r *doctorReport, present bool) bool {
	if b.Info().Reader == nil {
		r.fail("disk", sdmux.ErrNoReader)
		return false
	}
	timeout := c.timeout
	if !present {
		timeout = min(timeout, noCardMediaTimeout)
	}
	began := time.Now()
	d, err := b.WaitForMedia(ctx, timeout)
	if err != nil {
		if present {
			r.fail("disk", err)
		} else {
			r.skip("disk", "socket empty, so the path to the reader was not tested; insert a card")
		}
		return false
	}
	if !present {
		r.fail("card detect", errors.New("reports an empty socket, but a disk appeared; the polarity may be reversed"))
	}
	r.ok("disk", fmt.Sprintf("%s, %s, appeared after %s", d.Path, humanBytes(d.Size), time.Since(began).Round(100*time.Millisecond)))

	select {
	case <-ctx.Done():
		return true
	case <-time.After(routeHoldCheck):
	}
	r.check("route held", func() (string, error) {
		got, err := b.Route(ctx)
		if err != nil {
			return "", fmt.Errorf("%w (the CP2102N may have reset; check the USB supply at TP1)", err)
		}
		if got != sdmux.RouteReader {
			return "", fmt.Errorf("card fell back to the %s (the CP2102N may have reset; check the USB supply at TP1)", got)
		}
		return fmt.Sprintf("still on the reader %s after the disk appeared", routeHoldCheck), nil
	})
	return true
}

// waitDiskGone polls until the OS no longer has the card's disk.
func waitDiskGone(ctx context.Context, b *sdmux.Board, timeout time.Duration) (string, error) {
	began := time.Now()
	deadline := time.After(timeout)
	tick := time.NewTicker(250 * time.Millisecond)
	defer tick.Stop()
	for {
		switch _, err := b.Media(ctx); {
		case errors.Is(err, sdmux.ErrNoMedia):
			return "the OS noticed after " + time.Since(began).Round(100*time.Millisecond).String(), nil
		case err != nil:
			return "", err
		}
		select {
		case <-ctx.Done():
			return "", ctx.Err()
		case <-deadline:
			return "", fmt.Errorf("the OS still has the disk after %s", timeout)
		case <-tick.C:
		}
	}
}
