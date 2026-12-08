package sdmux

import (
	"bytes"
	"context"
	"errors"
	"io"
	"os"
	"strings"
	"testing"
	"time"
)

func newTestSim(t *testing.T, boards ...SimBoard) (*Sim, *Board) {
	t.Helper()
	s, err := NewSim(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if len(boards) == 0 {
		boards = []SimBoard{{CardSize: 64 << 20, MediaDelay: 5 * time.Millisecond}}
	}
	if boards[0].Serial == "" {
		boards[0].Serial = "SIM0001"
	}
	if err := s.Reset(boards...); err != nil {
		t.Fatal(err)
	}
	b, err := s.System().Open(context.Background(), boards[0].Serial)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { b.Close() })
	return s, b
}

func TestSimPowerOnAndRoute(t *testing.T) {
	ctx := context.Background()
	s, b := newTestSim(t)
	st, err := b.Status(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if st.Route != RouteTarget || !st.CardPresent || st.Media != nil {
		t.Errorf("power-on status %+v", st)
	}
	if err := b.SetRoute(ctx, RouteReader); err != nil {
		t.Fatal(err)
	}
	if _, err := b.Media(ctx); !errors.Is(err, ErrNoMedia) {
		t.Errorf("disk appeared before the card powered up: %v", err)
	}
	d, err := b.WaitForMedia(ctx, 2*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	if d.Size != 64<<20 {
		t.Errorf("disk %+v", d)
	}
	// The route is in the shared state: a second process sees it.
	b2, err := s.System().Open(ctx, "sim0001")
	if err != nil {
		t.Fatal(err)
	}
	if r, _ := b2.Route(ctx); r != RouteReader {
		t.Errorf("second handle sees %v", r)
	}
	if err := b.SetRoute(ctx, RouteTarget); err != nil {
		t.Fatal(err)
	}
	if _, err := b.Media(ctx); !errors.Is(err, ErrNoMedia) {
		t.Errorf("disk still there after switching to the target: %v", err)
	}
}

func TestSimNoCard(t *testing.T) {
	ctx := context.Background()
	s, b := newTestSim(t)
	if err := s.SetCard(b.Serial(), false); err != nil {
		t.Fatal(err)
	}
	if p, _ := b.CardPresent(ctx); p {
		t.Error("card-detect says present")
	}
	b.SetRoute(ctx, RouteReader)
	_, err := b.WaitForMedia(ctx, 100*time.Millisecond)
	if !errors.Is(err, ErrNoMedia) || !strings.Contains(err.Error(), "empty socket") {
		t.Errorf("WaitForMedia without a card: %v", err)
	}
}

func TestSimNoReader(t *testing.T) {
	_, b := newTestSim(t, SimBoard{NoReader: true, MediaDelay: time.Millisecond})
	if b.Info().Complete() {
		t.Error("board without reader reported complete")
	}
	img, _ := NewImage(bytes.NewReader([]byte("x")), 1)
	if _, err := b.Flash(context.Background(), img, FlashOptions{}); !errors.Is(err, ErrNoReader) {
		t.Errorf("Flash without reader: %v", err)
	}
}

func TestFlash(t *testing.T) {
	ctx := context.Background()
	for _, kind := range []string{"", "xz"} {
		s, b := newTestSim(t)
		data := randomBytes(5<<20+123, 7) // not a whole number of sectors or chunks
		img, err := NewImage(bytes.NewReader(compress(t, kind, data)), int64(len(data)))
		if err != nil {
			t.Fatal(err)
		}
		var phases []Phase
		res, err := b.Flash(ctx, img, FlashOptions{
			Verify: true, SwitchToTarget: true, BufferSize: 1 << 20,
			Progress: func(p Progress) {
				if len(phases) == 0 || phases[len(phases)-1] != p.Phase {
					phases = append(phases, p.Phase)
				}
			},
		})
		if err != nil {
			t.Fatalf("%q: %v", kind, err)
		}
		if res.ImageSize != int64(len(data)) || res.BytesWritten%512 != 0 || res.BytesWritten < res.ImageSize || !res.Verified || res.Route != RouteTarget {
			t.Errorf("%q: result %+v", kind, res)
		}
		want := []Phase{PhaseSwitching, PhaseWaiting, PhasePreparing, PhaseWriting, PhaseSyncing, PhaseVerifying, PhaseReturning, PhaseDone}
		if strings.Join(phaseStrings(phases), ",") != strings.Join(phaseStrings(want), ",") {
			t.Errorf("%q: phases %v", kind, phases)
		}
		card, err := os.ReadFile(s.CardPath(b.Serial()))
		if err != nil {
			t.Fatal(err)
		}
		if !bytes.Equal(card[:len(data)], data) {
			t.Errorf("%q: card contents differ from the image", kind)
		}
		if !bytes.Equal(card[len(data):res.BytesWritten], make([]byte, res.BytesWritten-int64(len(data)))) {
			t.Errorf("%q: padding is not zero", kind)
		}
		if r, _ := b.Route(ctx); r != RouteTarget {
			t.Errorf("%q: left on %v", kind, r)
		}
	}
}

func phaseStrings(ps []Phase) []string {
	s := make([]string, len(ps))
	for i, p := range ps {
		s[i] = string(p)
	}
	return s
}

func TestFlashTooLarge(t *testing.T) {
	ctx := context.Background()
	_, b := newTestSim(t, SimBoard{CardSize: 1 << 20, MediaDelay: time.Millisecond})
	img, _ := NewImage(bytes.NewReader(make([]byte, 2<<20)), 2<<20)
	if _, err := b.Flash(ctx, img, FlashOptions{}); !errors.Is(err, ErrImageTooLarge) {
		t.Errorf("known size: %v", err)
	}
	// Unknown size: caught while writing.
	img, _ = NewImage(io.LimitReader(zeroReader{}, 2<<20), -1)
	if _, err := b.Flash(ctx, img, FlashOptions{}); !errors.Is(err, ErrImageTooLarge) {
		t.Errorf("unknown size: %v", err)
	}
	if r, _ := b.Route(ctx); r != RouteReader {
		t.Errorf("failed flash should leave the card on the reader, got %v", r)
	}
}

type zeroReader struct{}

func (zeroReader) Read(p []byte) (int, error) {
	clear(p)
	return len(p), nil
}

func TestFlashCardPulledMidWrite(t *testing.T) {
	ctx := context.Background()
	s, b := newTestSim(t)
	img, _ := NewImage(io.LimitReader(zeroReader{}, 16<<20), 16<<20)
	pulled := false
	_, err := b.Flash(ctx, img, FlashOptions{BufferSize: 1 << 20, Progress: func(p Progress) {
		if p.Phase == PhaseWriting && p.Bytes >= 4<<20 && !pulled {
			pulled = true
			// Another program switches the card away behind our back.
			s.update(func(st *simState) error { st.Boards[0].Latch |= 1 << PinSDSwitch; return nil })
		}
	}})
	if err == nil || !strings.Contains(err.Error(), "medium not present") {
		t.Errorf("flash with the card pulled: %v", err)
	}
}

func TestFlashCancel(t *testing.T) {
	old := bytes.Repeat([]byte{0xaa}, 64<<20)
	for _, tc := range []struct {
		name     string
		cancelAt int64 // cancel once this many image bytes are written
		cleared  bool  // the card's first MiB must be zero afterwards
	}{
		// The first chunk is held back, so nothing has touched the card yet.
		{"before any write", 1, false},
		// The second chunk has been written: the card start was cleared first.
		{"after writing", 2 << 20, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s, b := newTestSim(t)
			if err := os.WriteFile(s.CardPath(b.Serial()), old, 0o644); err != nil {
				t.Fatal(err)
			}
			ctx, cancel := context.WithCancel(context.Background())
			img, _ := NewImage(io.LimitReader(zeroReader{}, 32<<20), 32<<20)
			_, err := b.Flash(ctx, img, FlashOptions{BufferSize: 1 << 20, Progress: func(p Progress) {
				if p.Phase == PhaseWriting && p.Bytes >= tc.cancelAt {
					cancel()
				}
			}})
			if !errors.Is(err, context.Canceled) {
				t.Errorf("cancelled flash: %v", err)
			}
			card, _ := os.ReadFile(s.CardPath(b.Serial()))
			if tc.cleared {
				// An interrupted flash leaves no partition table.
				if !bytes.Equal(card[:clearHead], make([]byte, clearHead)) {
					t.Error("interrupted flash left data in the first MiB")
				}
			} else if !bytes.Equal(card[:clearHead], old[:clearHead]) {
				t.Error("flash cancelled before writing changed the card")
			}
		})
	}
}

func TestFlashCancelledBeforeStart(t *testing.T) {
	s, b := newTestSim(t)
	old := bytes.Repeat([]byte{0xaa}, 8<<20)
	if err := os.WriteFile(s.CardPath(b.Serial()), old, 0o644); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	img, _ := NewImage(io.LimitReader(zeroReader{}, 1<<20), 1<<20)
	if _, err := b.Flash(ctx, img, FlashOptions{}); !errors.Is(err, context.Canceled) {
		t.Fatalf("flash with a cancelled context: %v", err)
	}
	if r, err := b.Route(context.Background()); err != nil || r != RouteTarget {
		t.Errorf("route after a cancelled flash: %v %v, want target", r, err)
	}
	card, _ := os.ReadFile(s.CardPath(b.Serial()))
	if !bytes.Equal(card, old) {
		t.Error("flash with a cancelled context changed the card")
	}
}

func TestFlashEmptyImageLeavesCard(t *testing.T) {
	s, b := newTestSim(t)
	old := bytes.Repeat([]byte{0xaa}, 8<<20)
	if err := os.WriteFile(s.CardPath(b.Serial()), old, 0o644); err != nil {
		t.Fatal(err)
	}
	img, _ := NewImage(bytes.NewReader(nil), -1)
	if _, err := b.Flash(context.Background(), img, FlashOptions{}); !errors.Is(err, ErrBadImage) {
		t.Fatalf("empty image: %v", err)
	}
	card, _ := os.ReadFile(s.CardPath(b.Serial()))
	if len(card) < len(old) || !bytes.Equal(card[:len(old)], old) {
		t.Error("an empty image changed the card")
	}
	if _, err := b.Flash(context.Background(), nil, FlashOptions{}); err == nil {
		t.Error("Flash with a nil image succeeded")
	}
}

func TestFlashSerialisedInProcess(t *testing.T) {
	ctx := context.Background()
	s, b := newTestSim(t)
	img, _ := NewImage(io.LimitReader(zeroReader{}, 8<<20), 8<<20)
	var switched chan error
	res, err := b.Flash(ctx, img, flashOpts(func(p Progress) {
		if p.Phase == PhaseWriting && p.Bytes > 0 && switched == nil {
			switched = make(chan error, 1)
			// Another goroutine switches the card mid-flash: it must wait.
			go func() { switched <- b.SetRoute(ctx, RouteTarget) }()
			time.Sleep(50 * time.Millisecond)
		}
	}))
	if err != nil {
		t.Fatalf("flash disturbed by a concurrent SetRoute: %v", err)
	}
	if res.Route != RouteReader {
		t.Errorf("route %v", res.Route)
	}
	if err := <-switched; err != nil {
		t.Errorf("SetRoute after the flash: %v", err)
	}
	_ = s
}

func flashOpts(progress func(Progress)) FlashOptions {
	return FlashOptions{BufferSize: 1 << 20, Progress: progress}
}

func TestFlashRefusesWrongChip(t *testing.T) {
	_, b := newTestSim(t, SimBoard{Serial: "X", PartNumber: 0x02, MediaDelay: time.Millisecond})
	img, _ := NewImage(bytes.NewReader(make([]byte, 512)), 512)
	if _, err := b.Flash(context.Background(), img, FlashOptions{}); err == nil || !strings.Contains(err.Error(), "refusing") {
		t.Errorf("flash on a non-CP2102N: %v", err)
	}
	if r, _ := b.Route(context.Background()); r != RouteTarget {
		t.Error("card was switched before the chip check")
	}
}

// corruptDisk flips a byte on read-back to check verification catches it.
type corruptDisk struct {
	diskHandle
	at int64
}

func (c corruptDisk) ReadAt(p []byte, off int64) (int, error) {
	n, err := c.diskHandle.ReadAt(p, off)
	if c.at >= off && c.at < off+int64(n) {
		p[c.at-off] ^= 0xff
	}
	return n, err
}

func TestVerifyDetectsCorruption(t *testing.T) {
	s, b := newTestSim(t)
	ctx := context.Background()
	b.SetRoute(ctx, RouteReader)
	disk, err := b.WaitForMedia(ctx, time.Second)
	if err != nil {
		t.Fatal(err)
	}
	h, err := b.dev.openDisk(ctx, disk, false)
	if err != nil {
		t.Fatal(err)
	}
	defer h.Close(false)
	_ = s
	w := &flashWriter{h: corruptDisk{h, 3<<20 + 5}, disk: disk, sector: 512, buf: make([]byte, 1<<20), whole: nopHash{}, progress: func(int64) {}}
	if err := w.copy(ctx, bytes.NewReader(randomBytes(4<<20, 3)), 4<<20); err != nil {
		t.Fatal(err)
	}
	err = w.verify(ctx, func(int64) {})
	if !errors.Is(err, ErrVerifyFailed) || !strings.Contains(err.Error(), "offset 3145728") {
		t.Errorf("verify: %v", err)
	}
}

type nopHash struct{}

func (nopHash) Write(p []byte) (int, error) { return len(p), nil }
func (nopHash) Sum(b []byte) []byte         { return b }
func (nopHash) Reset()                      {}
func (nopHash) Size() int                   { return 0 }
func (nopHash) BlockSize() int              { return 1 }

func TestLock(t *testing.T) {
	ctx := context.Background()
	s, b := newTestSim(t)
	other, err := s.System().Open(ctx, b.Serial())
	if err != nil {
		t.Fatal(err)
	}
	defer other.Close()
	if err := b.TryLock(); err != nil {
		t.Fatal(err)
	}
	if err := other.SetRoute(ctx, RouteReader); !errors.Is(err, ErrBusy) {
		t.Errorf("SetRoute while locked elsewhere: %v", err)
	}
	if err := b.SetRoute(ctx, RouteReader); err != nil {
		t.Errorf("SetRoute by the lock holder: %v", err)
	}
	lctx, cancel := context.WithTimeout(ctx, 300*time.Millisecond)
	defer cancel()
	if err := other.Lock(lctx); !errors.Is(err, ErrBusy) {
		t.Errorf("Lock should time out busy: %v", err)
	}
	b.Unlock()
	if err := other.SetRoute(ctx, RouteTarget); err != nil {
		t.Errorf("SetRoute after unlock: %v", err)
	}
}

func TestSimConsole(t *testing.T) {
	_, b := newTestSim(t)
	c, err := b.OpenConsole(ConsoleConfig{Baud: 1500000})
	if err != nil {
		t.Fatal(err)
	}
	buf := make([]byte, 256)
	n, err := c.Read(buf)
	if err != nil || !strings.Contains(string(buf[:n]), "1500000 baud") {
		t.Errorf("banner %q, %v", buf[:n], err)
	}
	c.Write([]byte("ls\r"))
	n, _ = c.Read(buf)
	if !strings.HasPrefix(string(buf[:n]), "ls\r\nsim# ") {
		t.Errorf("echo %q", buf[:n])
	}
	c.SetReadDeadline(time.Now().Add(20 * time.Millisecond))
	if _, err := c.Read(buf); !errors.Is(err, os.ErrDeadlineExceeded) {
		t.Errorf("deadline: %v", err)
	}
	c.SetReadDeadline(time.Time{})
	done := make(chan error)
	go func() { _, err := c.Read(buf); done <- err }()
	time.Sleep(20 * time.Millisecond)
	c.Close()
	if err := <-done; !errors.Is(err, ErrClosed) {
		t.Errorf("Read after Close: %v", err)
	}
}

func TestOpenSelection(t *testing.T) {
	ctx := context.Background()
	s, _ := newTestSim(t, SimBoard{Serial: "B"}, SimBoard{Serial: "A"})
	if _, err := s.System().Open(ctx, ""); !errors.Is(err, ErrAmbiguous) {
		t.Errorf("Open(\"\") with two boards: %v", err)
	}
	if _, err := s.System().Open(ctx, "nope"); !errors.Is(err, ErrNotFound) {
		t.Errorf("Open(nope): %v", err)
	}
	l, _ := s.System().List(ctx)
	if len(l) != 2 || l[0].Serial != "A" {
		t.Errorf("list %+v", l)
	}
}
