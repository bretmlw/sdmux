package sdmux

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"time"
)

// platform is one way of reaching boards: the native OS backend or the simulator.
type platform interface {
	name() string
	// nodes lists USB devices with their topology.
	nodes(ctx context.Context) ([]usbNode, error)
	// open returns a device handle for a board found by nodes.
	open(ctx context.Context, info Info) (device, error)
	// lockDir is where per-board lock files live.
	lockDir() string
}

// device is the per-board backend. Methods are only called with Board.mu held.
type device interface {
	// readLatch returns the CP2102N's GPIO pin levels (bit n = GPIO.n).
	readLatch(ctx context.Context) (uint8, error)
	// writeLatch sets the pins in mask to value.
	writeLatch(ctx context.Context, mask, value uint8) error
	// partNumber returns the CP210x part number (0x20 for CP2102N QFN28).
	partNumber(ctx context.Context) (uint8, error)
	// firmware returns the CP2102N firmware version, or ErrUnsupported.
	firmware(ctx context.Context) ([3]byte, error)
	// media returns the card reader's disk, or ErrNoMedia. It may poke the OS
	// to re-check for media, so it can be called in a polling loop.
	media(ctx context.Context) (*Disk, error)
	// openDisk unmounts/dismounts the card's volumes and opens the disk for
	// raw read/write.
	openDisk(ctx context.Context, d *Disk, unmount bool) (diskHandle, error)
	// openSerial opens the console port.
	openSerial(cfg ConsoleConfig) (serialPort, error)
	close() error
}

// diskHandle is an open raw disk.
type diskHandle interface {
	WriteAt(p []byte, off int64) (int, error)
	ReadAt(p []byte, off int64) (int, error)
	// Sync flushes OS and device write caches.
	Sync() error
	// DropCache makes later reads come from the card rather than OS cache.
	DropCache() error
	// Close releases the disk. reread asks the OS to rescan the partition
	// table (only meaningful if the card stays on the reader).
	Close(reread bool) error
}

// System is a source of boards: real hardware ([Native]) or a [Simulator].
// The package-level List and Open use Native.
type System struct {
	p platform
}

var (
	nativeOnce sync.Once
	nativeSys  *System
)

// Native returns the System for boards connected to this computer.
func Native() *System {
	nativeOnce.Do(func() { nativeSys = &System{p: newNativePlatform()} })
	return nativeSys
}

// Name says which backend this is ("linux", "darwin", "windows", "simulator").
func (s *System) Name() string { return s.p.name() }

// List returns the connected boards, sorted by serial number. Boards whose
// card reader is missing are included (Info.Complete reports false), so a
// half-working board is still visible.
func (s *System) List(ctx context.Context) ([]Info, error) {
	return s.list(ctx, false)
}

// ListAll is List plus every other CP210x device (USB-serial dongles), each
// with warnings saying why it does not look like a board. Meant for
// diagnostics.
func (s *System) ListAll(ctx context.Context) ([]Info, error) {
	return s.list(ctx, true)
}

func (s *System) list(ctx context.Context, all bool) ([]Info, error) {
	nodes, err := s.p.nodes(ctx)
	if err != nil {
		return nil, err
	}
	return findBoards(nodes, all), nil
}

// PartialBoards returns the WCH hubs with no CP210x device on them, which may
// be boards whose CP2102N failed to enumerate. List cannot show those, because
// a board is identified by its CP2102N. Meant for diagnostics.
func (s *System) PartialBoards(ctx context.Context) ([]PartialBoard, error) {
	nodes, err := s.p.nodes(ctx)
	if err != nil {
		return nil, err
	}
	return findPartialBoards(nodes), nil
}

// USBDevices returns every USB device the OS reports, except its root hubs.
// Meant for diagnostics.
func (s *System) USBDevices(ctx context.Context) ([]USBDevice, error) {
	nodes, err := s.p.nodes(ctx)
	if err != nil {
		return nil, err
	}
	return usbDevices(nodes), nil
}

// Open opens the board with the given CP2102N serial number (case
// insensitive). An empty serial opens the only connected board and fails with
// ErrAmbiguous if there are several. Opening does no I/O to the board.
func (s *System) Open(ctx context.Context, serial string) (*Board, error) {
	boards, err := s.List(ctx)
	if err != nil {
		return nil, err
	}
	var info *Info
	switch {
	case serial == "" && len(boards) == 1:
		info = &boards[0]
	case serial == "" && len(boards) == 0:
		return nil, ErrNotFound
	case serial == "":
		names := make([]string, len(boards))
		for i, b := range boards {
			names[i] = b.Serial
		}
		return nil, fmt.Errorf("%w (connected: %s)", ErrAmbiguous, strings.Join(names, ", "))
	default:
		for i := range boards {
			if strings.EqualFold(boards[i].Serial, serial) {
				info = &boards[i]
				break
			}
		}
		if info == nil {
			return nil, fmt.Errorf("%w: no board with serial %q", ErrNotFound, serial)
		}
	}
	dev, err := s.p.open(ctx, *info)
	if err != nil {
		return nil, err
	}
	return &Board{sys: s, info: *info, dev: dev}, nil
}

// List lists boards on this computer; see System.List.
func List(ctx context.Context) ([]Info, error) { return Native().List(ctx) }

// Open opens a board on this computer; see System.Open.
func Open(ctx context.Context, serial string) (*Board, error) { return Native().Open(ctx, serial) }

// Board is an open board. Its methods are safe for concurrent use; operations
// on the USB device are serialised.
type Board struct {
	sys  *System
	info Info

	mu     sync.Mutex // guards dev calls and closed
	dev    device
	closed bool

	// opMu serialises operations that change the board (SetRoute, SetPins,
	// Flash) within this process, whether or not the inter-process lock is
	// held. Unlock and Close wait for it, so a running Flash keeps its lock.
	opMu sync.Mutex

	lockMu sync.Mutex // guards lock
	lock   *fileLock  // held while this Board has the board locked
}

// Info returns what was known about the board when it was opened.
func (b *Board) Info() Info { return b.info }

// Serial is the board's CP2102N serial number.
func (b *Board) Serial() string { return b.info.Serial }

// Close releases the board (and its lock, if held). It waits for a Flash in
// progress on this Board to finish (cancel its context to stop it sooner).
// Open consoles stay usable until they are closed themselves.
func (b *Board) Close() error {
	b.opMu.Lock()
	defer b.opMu.Unlock()
	b.lockMu.Lock()
	if b.lock != nil {
		b.lock.release()
		b.lock = nil
	}
	b.lockMu.Unlock()

	b.mu.Lock()
	defer b.mu.Unlock()
	if b.closed {
		return nil
	}
	b.closed = true
	return b.dev.close()
}

func (b *Board) do(fn func(d device) error) error {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.closed {
		return ErrClosed
	}
	return fn(b.dev)
}

// Pins returns the CP2102N's GPIO pin levels (bit n = GPIO.n). See the Pin*
// constants for what the board connects to each pin.
func (b *Board) Pins(ctx context.Context) (uint8, error) {
	var v uint8
	err := b.do(func(d device) (err error) {
		v, err = d.readLatch(ctx)
		return
	})
	return v, err
}

// SetPins drives the pins in mask to value (1 releases an open-drain pin to
// its pull-up, 0 pulls it low) and leaves the others alone. This is a
// low-level escape hatch for bring-up; use SetRoute to switch the card.
// It takes the board lock like SetRoute.
func (b *Board) SetPins(ctx context.Context, mask, value uint8) error {
	return b.withLock(func() error {
		return b.do(func(d device) error { return d.writeLatch(ctx, mask, value) })
	})
}

// Route returns where the card is connected, read from the SD_SW pin.
func (b *Board) Route(ctx context.Context) (Route, error) {
	p, err := b.Pins(ctx)
	if err != nil {
		return 0, err
	}
	return routeFromPins(p), nil
}

// SetRoute connects the card to the target or to the reader and checks the
// switch pin read back as written.
//
// Switching to the reader cuts the target's card power at once; the reader
// side powers the card 13-73 ms later, and the OS sees the disk once the
// reader has started the card (use WaitForMedia). Switch to the target only
// while the target is powered off, or power-cycle it afterwards: the card is
// powered immediately, but a running target will not re-initialise it.
//
// SetRoute fails with ErrBusy while another process holds the board lock
// (for example during a flash).
func (b *Board) SetRoute(ctx context.Context, r Route) error {
	if r != RouteTarget && r != RouteReader {
		return fmt.Errorf("sdmux: invalid route %d", int(r))
	}
	return b.withLock(func() error { return b.setRoute(ctx, r) })
}

func (b *Board) setRoute(ctx context.Context, r Route) error {
	return b.do(func(d device) error {
		if err := d.writeLatch(ctx, 1<<PinSDSwitch, routePinValue(r)); err != nil {
			return err
		}
		p, err := d.readLatch(ctx)
		if err != nil {
			return err
		}
		if got := routeFromPins(p); got != r {
			return fmt.Errorf("%w: wrote %s, pin reads %s (pins %08b)", ErrRouteMismatch, r, got, p)
		}
		return nil
	})
}

// CardPresent reads the socket's card-detect switch.
func (b *Board) CardPresent(ctx context.Context) (bool, error) {
	p, err := b.Pins(ctx)
	if err != nil {
		return false, err
	}
	return cardPresentFromPins(p), nil
}

// PartNumber returns the CP210x part number; PartCP2102NQFN28 is expected.
func (b *Board) PartNumber(ctx context.Context) (uint8, error) {
	var v uint8
	err := b.do(func(d device) (err error) {
		v, err = d.partNumber(ctx)
		return
	})
	return v, err
}

// FirmwareVersion returns the CP2102N firmware version as "major.minor.build".
func (b *Board) FirmwareVersion(ctx context.Context) (string, error) {
	var v [3]byte
	err := b.do(func(d device) (err error) {
		v, err = d.firmware(ctx)
		return
	})
	if err != nil {
		return "", err
	}
	return fmt.Sprintf("%d.%d.%d", v[0], v[1], v[2]), nil
}

// Status is a snapshot of the board.
type Status struct {
	Route       Route `json:"route"`
	CardPresent bool  `json:"card_present"`
	Pins        uint8 `json:"pins"`
	// Media is the reader's disk when the card is on the reader and the OS
	// sees it; nil otherwise.
	Media *Disk `json:"media,omitempty"`
}

// Status reads the pins and, if the card is on the reader, looks for its disk
// (without waiting).
func (b *Board) Status(ctx context.Context) (Status, error) {
	p, err := b.Pins(ctx)
	if err != nil {
		return Status{}, err
	}
	st := Status{Route: routeFromPins(p), CardPresent: cardPresentFromPins(p), Pins: p}
	if st.Route == RouteReader && b.info.Reader != nil {
		d, err := b.Media(ctx)
		switch {
		case err == nil:
			st.Media = d
		case !errors.Is(err, ErrNoMedia):
			return st, err
		}
	}
	return st, nil
}

// Disk is the card as the OS sees it through the board's reader.
type Disk struct {
	// Name is the OS's name for the disk ("sdb", "disk4", "PhysicalDrive3").
	Name string `json:"name"`
	// Path is the device to open for raw access ("/dev/sdb", "/dev/rdisk4",
	// `\\.\PhysicalDrive3`).
	Path string `json:"path"`
	// Size in bytes; 0 if the OS would not say (Windows without admin rights).
	Size int64 `json:"size"`
	// SectorSize is the logical block size, normally 512.
	SectorSize int `json:"sector_size"`
}

// Media returns the reader's disk if the card is on the reader and the OS has
// it, or ErrNoMedia. It does not switch the card or wait.
func (b *Board) Media(ctx context.Context) (*Disk, error) {
	if b.info.Reader == nil {
		return nil, ErrNoReader
	}
	var d *Disk
	err := b.do(func(dev device) (err error) {
		d, err = dev.media(ctx)
		return
	})
	return d, err
}

// WaitForMedia polls until the reader's disk appears, the timeout passes or
// ctx is done. It does not switch the card. A timeout of 0 means 30 s.
//
// It returns ErrNoMedia, with the reason read from the pins, only when the
// timeout passes. If ctx is cancelled or reaches its own deadline first, it
// returns ctx's error (context.Canceled or context.DeadlineExceeded).
//
// The card appears 13-73 ms after switching to the reader plus however long
// the GL823K and the OS take to start it (typically under 2 s).
func (b *Board) WaitForMedia(ctx context.Context, timeout time.Duration) (*Disk, error) {
	if timeout <= 0 {
		timeout = 30 * time.Second
	}
	parent := ctx
	ctx, cancel := context.WithTimeout(parent, timeout)
	defer cancel()
	tick := time.NewTicker(250 * time.Millisecond)
	defer tick.Stop()
	for {
		d, err := b.Media(ctx)
		if err == nil {
			return d, nil
		}
		if err != nil && !errors.Is(err, ErrNoMedia) {
			return nil, err
		}
		select {
		case <-ctx.Done():
			// Only the timeout means "no media". If the caller's context
			// ended, say so: callers retry ErrNoMedia.
			if err := parent.Err(); err != nil {
				return nil, fmt.Errorf("sdmux: waiting for the card: %w", err)
			}
			return nil, b.noMediaReason(context.WithoutCancel(ctx), timeout)
		case <-tick.C:
		}
	}
}

// noMediaReason explains a WaitForMedia timeout using the pins.
func (b *Board) noMediaReason(ctx context.Context, timeout time.Duration) error {
	ctx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	p, err := b.Pins(ctx)
	if err != nil {
		return fmt.Errorf("%w after %s (and reading the pins failed: %v)", ErrNoMedia, timeout, err)
	}
	var why []string
	if routeFromPins(p) != RouteReader {
		why = append(why, "the card is switched to the target")
	}
	if !cardPresentFromPins(p) {
		why = append(why, "card-detect reports an empty socket")
	}
	if len(why) == 0 {
		why = append(why, "card is on the reader and card-detect reports a card, but the OS has no disk")
	}
	return fmt.Errorf("%w after %s: %s", ErrNoMedia, timeout, strings.Join(why, "; "))
}

// Lock takes the board's inter-process lock, waiting until ctx is done. While
// held, other processes' SetRoute, SetPins and Flash fail with ErrBusy. Use
// it to keep the board for a whole test session; it is released by Unlock or
// Close. Locking an already locked Board is a no-op.
func (b *Board) Lock(ctx context.Context) error {
	for {
		err := b.TryLock()
		if !errors.Is(err, ErrBusy) {
			return err
		}
		select {
		case <-ctx.Done():
			return err
		case <-time.After(200 * time.Millisecond):
		}
	}
}

// TryLock is Lock without waiting; it returns ErrBusy if another process
// holds the lock, or if this Board is in the middle of a Flash.
func (b *Board) TryLock() error {
	if !b.opMu.TryLock() {
		return fmt.Errorf("%w: board %s: an operation is in progress on this Board", ErrBusy, b.info.Serial)
	}
	defer b.opMu.Unlock()
	b.lockMu.Lock()
	defer b.lockMu.Unlock()
	b.mu.Lock()
	closed := b.closed
	b.mu.Unlock()
	if closed {
		return ErrClosed
	}
	if b.lock != nil {
		return nil
	}
	l, err := acquireLock(b.sys.p.lockDir(), b.info.Serial)
	if err != nil {
		return err
	}
	b.lock = l
	return nil
}

// Unlock releases a lock taken with Lock or TryLock. It waits for a Flash in
// progress on this Board to finish.
func (b *Board) Unlock() {
	b.opMu.Lock()
	defer b.opMu.Unlock()
	b.lockMu.Lock()
	defer b.lockMu.Unlock()
	if b.lock != nil {
		b.lock.release()
		b.lock = nil
	}
}

// withLock runs fn holding the board lock: the Board's own if it has one,
// otherwise a temporary one, plus opMu so operations on this Board from
// several goroutines do not interleave (a SetRoute in the middle of a Flash).
func (b *Board) withLock(fn func() error) error {
	b.opMu.Lock()
	defer b.opMu.Unlock()
	b.lockMu.Lock()
	held := b.lock != nil
	b.lockMu.Unlock()
	if held {
		return fn()
	}
	l, err := acquireLock(b.sys.p.lockDir(), b.info.Serial)
	if err != nil {
		return err
	}
	defer l.release()
	return fn()
}
