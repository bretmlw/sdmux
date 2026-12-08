package sdmux

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math/rand/v2"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"
)

// Sim is a simulated set of boards kept in a directory, so several processes
// (a test, the sdmux CLI with --sim) can share it. It behaves like the
// hardware where it matters to software:
//
//   - a new board powers up with the card on the target;
//   - switching to the reader makes the card's disk appear only after the
//     card-power delay (13-73 ms, random) plus MediaDelay (the reader and OS
//     starting the card);
//   - switching back to the target makes the disk vanish: writes to an open
//     disk fail, as they would when the reader loses the card;
//   - card-detect follows SetCard, and the reader sees no disk without a card;
//   - the console is a fake target that prints a banner and echoes input.
//
// The card itself is a sparse file, <dir>/<serial>.img, which a test can
// inspect after a flash.
type Sim struct {
	dir string
	sys *System
	mu  sync.Mutex
}

// SimBoard configures a simulated board.
type SimBoard struct {
	// Serial is the board's ID ("SIM0001" by default).
	Serial string `json:"serial"`
	// CardSize is the card's size in bytes (default 1 GiB).
	CardSize int64 `json:"card_size"`
	// NoCard starts with an empty socket.
	NoCard bool `json:"no_card"`
	// MediaDelay is how long after the card powers up its disk appears
	// (default 1.5 s; set it small in tests).
	MediaDelay time.Duration `json:"media_delay"`
	// NoReader leaves the card reader out of the topology, like a board
	// whose GL823K failed to enumerate.
	NoReader bool `json:"no_reader"`
	// NoBridge leaves the CP2102N out of the topology, like a board whose
	// CP2102N failed to enumerate. List does not show such a board.
	NoBridge bool `json:"no_bridge"`
	// RouteRevertAfter makes the card fall back to the target this long after
	// switching to the reader, like a CP2102N reset by a sagging USB supply.
	RouteRevertAfter time.Duration `json:"route_revert_after,omitempty"`
	// PartNumber is what the simulated CP210x reports (default 0x20,
	// CP2102N QFN28); set another value to test the wrong-chip check.
	PartNumber uint8 `json:"part_number,omitempty"`
}

type simBoardState struct {
	SimBoard
	Latch       uint8     `json:"latch"`
	ReaderSince time.Time `json:"reader_since"` // when the route last went to the reader
	PowerDelay  int64     `json:"power_delay_ns"`
}

type simState struct {
	Boards []*simBoardState `json:"boards"`
}

// NewSim opens the simulation in dir, creating it with one default board
// ("SIM0001", 1 GiB card) if it does not exist yet.
func NewSim(dir string) (*Sim, error) {
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return nil, err
	}
	s := &Sim{dir: dir}
	s.sys = &System{p: &simPlatform{s: s}}
	if _, err := os.Stat(s.statePath()); os.IsNotExist(err) {
		if err := s.Reset(SimBoard{}); err != nil {
			return nil, err
		}
	}
	return s, nil
}

// Simulator is NewSim(dir).System().
func Simulator(dir string) (*System, error) {
	s, err := NewSim(dir)
	if err != nil {
		return nil, err
	}
	return s.System(), nil
}

// System returns the System to list and open the simulated boards with.
func (s *Sim) System() *System { return s.sys }

// Dir returns the simulation directory.
func (s *Sim) Dir() string { return s.dir }

// Reset replaces all simulated boards with the given ones (one default board
// if none are given) and blanks their cards.
func (s *Sim) Reset(boards ...SimBoard) error {
	if len(boards) == 0 {
		boards = []SimBoard{{}}
	}
	st := &simState{}
	for i, b := range boards {
		if b.Serial == "" {
			b.Serial = fmt.Sprintf("SIM%04d", i+1)
		}
		if b.CardSize <= 0 {
			b.CardSize = 1 << 30
		}
		if b.MediaDelay == 0 {
			b.MediaDelay = 1500 * time.Millisecond
		}
		_ = os.Remove(s.CardPath(b.Serial))
		st.Boards = append(st.Boards, &simBoardState{SimBoard: b, Latch: 0xff})
	}
	return s.update(func(old *simState) error { *old = *st; return nil })
}

// SetCard inserts (true) or removes (false) the card of a simulated board.
func (s *Sim) SetCard(serial string, present bool) error {
	return s.update(func(st *simState) error {
		b := st.find(serial)
		if b == nil {
			return fmt.Errorf("%w: %s", ErrNotFound, serial)
		}
		b.NoCard = !present
		return nil
	})
}

// CardPath is the file that holds a simulated board's card.
func (s *Sim) CardPath(serial string) string {
	return filepath.Join(s.dir, strings.ToUpper(serial)+".img")
}

func (s *Sim) statePath() string { return filepath.Join(s.dir, "state.json") }

func (st *simState) find(serial string) *simBoardState {
	for _, b := range st.Boards {
		if strings.EqualFold(b.Serial, serial) {
			return b
		}
	}
	return nil
}

func (s *Sim) load() (*simState, error) {
	b, err := os.ReadFile(s.statePath())
	if err != nil {
		if os.IsNotExist(err) {
			return &simState{}, nil
		}
		return nil, err
	}
	st := &simState{}
	if err := json.Unmarshal(b, st); err != nil {
		return nil, fmt.Errorf("sdmux: simulator state %s: %w", s.statePath(), err)
	}
	return st, nil
}

// update does a read-modify-write of the state under a file lock.
func (s *Sim) update(fn func(*simState) error) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	f, err := os.OpenFile(filepath.Join(s.dir, "state.lock"), os.O_RDWR|os.O_CREATE, 0o666)
	if err != nil {
		return err
	}
	defer f.Close()
	for {
		err = lockFile(f)
		if err != errLockHeld {
			break
		}
		time.Sleep(5 * time.Millisecond)
	}
	if err != nil {
		return err
	}
	defer unlockFile(f)
	st, err := s.load()
	if err != nil {
		return err
	}
	if err := fn(st); err != nil {
		return err
	}
	b, err := json.MarshalIndent(st, "", "  ")
	if err != nil {
		return err
	}
	tmp := s.statePath() + ".tmp"
	if err := os.WriteFile(tmp, b, 0o644); err != nil {
		return err
	}
	return os.Rename(tmp, s.statePath())
}

func (s *Sim) board(serial string) (*simBoardState, error) {
	st, err := s.load()
	if err != nil {
		return nil, err
	}
	b := st.find(serial)
	if b == nil {
		return nil, fmt.Errorf("%w: simulated board %s was removed", ErrDisconnected, serial)
	}
	return b, nil
}

// pins combines the written latch with the card-detect input.
func (b *simBoardState) pins() uint8 {
	p := b.Latch
	if b.reverted(time.Now()) {
		p |= 1 << PinSDSwitch
	}
	if !b.NoCard {
		p &^= 1 << PinCardDetect
	} else {
		p |= 1 << PinCardDetect
	}
	return p
}

// reverted reports whether RouteRevertAfter has put the card back on the target.
func (b *simBoardState) reverted(now time.Time) bool {
	return b.RouteRevertAfter > 0 && routeFromPins(b.Latch) == RouteReader &&
		now.Sub(b.ReaderSince) >= b.RouteRevertAfter
}

func (b *simBoardState) mediaReady(now time.Time) bool {
	return routeFromPins(b.Latch) == RouteReader && !b.reverted(now) && !b.NoCard && !b.NoReader &&
		now.Sub(b.ReaderSince) >= time.Duration(b.PowerDelay)+b.MediaDelay
}

type simPlatform struct{ s *Sim }

func (p *simPlatform) name() string    { return "simulator" }
func (p *simPlatform) lockDir() string { return filepath.Join(p.s.dir, "locks") }

func (p *simPlatform) nodes(ctx context.Context) ([]usbNode, error) {
	st, err := p.s.load()
	if err != nil {
		return nil, err
	}
	var nodes []usbNode
	for i, b := range st.Boards {
		hub := fmt.Sprintf("sim-%d", i+1)
		nodes = append(nodes, usbNode{
			USBDevice: USBDevice{Path: hub, VendorID: VendorWCH, ProductID: 0x8091, Product: "USB2.0 HUB"},
			ID:        hub, IsHub: true,
		})
		if !b.NoBridge {
			nodes = append(nodes, usbNode{
				USBDevice: USBDevice{Path: hub + ".1", VendorID: VendorSiliconLabs, ProductID: ProductCP210x,
					Manufacturer: "Silicon Labs", Product: "CP2102N USB to UART Bridge Controller", Serial: b.Serial, Port: hubPortBridge},
				ID: hub + ".1", ParentID: hub, TTY: "sim:" + b.Serial,
			})
		}
		if !b.NoReader {
			nodes = append(nodes, usbNode{
				USBDevice: USBDevice{Path: hub + ".2", VendorID: VendorGenesys, ProductID: 0x0751,
					Manufacturer: "Generic", Product: "USB Storage", Port: hubPortReader},
				ID: hub + ".2", ParentID: hub,
			})
		}
	}
	return nodes, nil
}

func (p *simPlatform) open(ctx context.Context, info Info) (device, error) {
	return &simDevice{s: p.s, serial: info.Serial}, nil
}

type simDevice struct {
	s      *Sim
	serial string
}

func (d *simDevice) readLatch(ctx context.Context) (uint8, error) {
	b, err := d.s.board(d.serial)
	if err != nil {
		return 0, err
	}
	return b.pins(), nil
}

func (d *simDevice) writeLatch(ctx context.Context, mask, value uint8) error {
	return d.s.update(func(st *simState) error {
		b := st.find(d.serial)
		if b == nil {
			return ErrDisconnected
		}
		before := routeFromPins(b.Latch)
		b.Latch = b.Latch&^mask | value&mask
		if before == RouteTarget && routeFromPins(b.Latch) == RouteReader {
			b.ReaderSince = time.Now()
			// SiP32431 enable delay from R11/C21: 13-73 ms.
			b.PowerDelay = int64(13*time.Millisecond) + rand.Int64N(int64(60*time.Millisecond))
		}
		return nil
	})
}

func (d *simDevice) partNumber(ctx context.Context) (uint8, error) {
	b, err := d.s.board(d.serial)
	if err != nil {
		return 0, err
	}
	if b.PartNumber != 0 {
		return b.PartNumber, nil
	}
	return PartCP2102NQFN28, nil
}
func (d *simDevice) firmware(ctx context.Context) ([3]byte, error) { return [3]byte{1, 0, 8}, nil }

func (d *simDevice) media(ctx context.Context) (*Disk, error) {
	b, err := d.s.board(d.serial)
	if err != nil {
		return nil, err
	}
	if !b.mediaReady(time.Now()) {
		return nil, ErrNoMedia
	}
	return &Disk{Name: "sim-" + b.Serial, Path: d.s.CardPath(b.Serial), Size: b.CardSize, SectorSize: 512}, nil
}

func (d *simDevice) openDisk(ctx context.Context, disk *Disk, unmount bool) (diskHandle, error) {
	f, err := os.OpenFile(disk.Path, os.O_RDWR|os.O_CREATE, 0o644)
	if err != nil {
		return nil, err
	}
	if fi, err := f.Stat(); err == nil && fi.Size() != disk.Size {
		_ = f.Truncate(disk.Size) // sparse
	}
	return &simDisk{d: d, f: f}, nil
}

type simDisk struct {
	d *simDevice
	f *os.File
}

var errSimMediumGone = errors.New("sim: medium not present (card switched away from the reader)")

func (h *simDisk) check() error {
	b, err := h.d.s.board(h.d.serial)
	if err != nil {
		return err
	}
	if !b.mediaReady(time.Now()) {
		return errSimMediumGone
	}
	return nil
}

func (h *simDisk) WriteAt(p []byte, off int64) (int, error) {
	if err := h.check(); err != nil {
		return 0, err
	}
	return h.f.WriteAt(p, off)
}

func (h *simDisk) ReadAt(p []byte, off int64) (int, error) {
	if err := h.check(); err != nil {
		return 0, err
	}
	return h.f.ReadAt(p, off)
}

func (h *simDisk) Sync() error             { return h.f.Sync() }
func (h *simDisk) DropCache() error        { return nil }
func (h *simDisk) Close(reread bool) error { return h.f.Close() }

func (d *simDevice) openSerial(cfg ConsoleConfig) (serialPort, error) {
	b, err := d.s.board(d.serial)
	if err != nil {
		return nil, err
	}
	c := &simConsole{}
	c.cond = sync.NewCond(&c.mu)
	where := "the target"
	if routeFromPins(b.Latch) == RouteReader {
		where = "the reader (target has no card)"
	}
	c.out = []byte(fmt.Sprintf("sdmux simulator: console for %s at %d baud; card is on %s\r\nsim# ", b.Serial, cfg.baud(), where))
	return c, nil
}

func (d *simDevice) close() error { return nil }

// simConsole is a fake target shell: it echoes what is written and prints a
// prompt after each line.
type simConsole struct {
	mu       sync.Mutex
	cond     *sync.Cond
	out      []byte
	closed   bool
	deadline time.Time
	timer    *time.Timer
}

func (c *simConsole) Read(p []byte) (int, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	for len(c.out) == 0 {
		if c.closed {
			return 0, io.EOF
		}
		if !c.deadline.IsZero() && !time.Now().Before(c.deadline) {
			return 0, os.ErrDeadlineExceeded
		}
		c.cond.Wait()
	}
	n := copy(p, c.out)
	c.out = c.out[n:]
	return n, nil
}

func (c *simConsole) Write(p []byte) (int, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.closed {
		return 0, ErrClosed
	}
	for _, ch := range p {
		if ch == '\r' || ch == '\n' {
			c.out = append(c.out, "\r\nsim# "...)
		} else {
			c.out = append(c.out, ch)
		}
	}
	c.cond.Broadcast()
	return len(p), nil
}

func (c *simConsole) SetReadDeadline(t time.Time) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.deadline = t
	if c.timer != nil {
		c.timer.Stop()
	}
	if !t.IsZero() {
		c.timer = time.AfterFunc(time.Until(t), func() {
			c.mu.Lock()
			c.cond.Broadcast()
			c.mu.Unlock()
		})
	}
	c.cond.Broadcast()
	return nil
}

func (c *simConsole) Close() error {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.closed = true
	c.cond.Broadcast()
	return nil
}
