package sdmux

import (
	"bytes"
	"compress/bzip2"
	"context"
	"errors"
	"io"
	"os"
	"strings"
	"testing"
	"testing/iotest"
	"time"
)

// testArchives returns one image per compressed format with its uncompressed
// contents. Go has no bzip2 writer, so that one is a checked-in file
// (testdata/pattern.img.bz2: 1 MiB + 123 bytes in eleven 100 kB blocks).
func testArchives(t *testing.T) []struct {
	kind          string
	archive, data []byte
} {
	t.Helper()
	data := randomBytes(1<<20+123, 9)
	bz, err := os.ReadFile("testdata/pattern.img.bz2")
	if err != nil {
		t.Fatal(err)
	}
	bzData, err := io.ReadAll(bzip2.NewReader(bytes.NewReader(bz)))
	if err != nil {
		t.Fatal(err)
	}
	return []struct {
		kind          string
		archive, data []byte
	}{
		{"gzip", compress(t, "gzip", data), data},
		{"xz", compress(t, "xz", data), data},
		{"zstd", compress(t, "zstd", data), data},
		{"bzip2", bz, bzData},
	}
}

// failedFlashBuf is the chunk size the failed-flash tests use: small enough
// that a cut-off archive still delivers several chunks.
const failedFlashBuf = 128 << 10

// oldCard fills the simulated card with non-zero data, like a card that held
// an image before.
func oldCard(t *testing.T, s *Sim, b *Board) {
	t.Helper()
	if err := os.WriteFile(s.CardPath(b.Serial()), bytes.Repeat([]byte{0xaa}, 64<<20), 0o644); err != nil {
		t.Fatal(err)
	}
}

// checkFailedFlash checks what a flash that failed while writing must leave
// behind: no result, the card on the reader, and no partition table (the
// image's first chunk is never written, so the start of the card is zero).
func checkFailedFlash(t *testing.T, s *Sim, b *Board, res *FlashResult) []byte {
	t.Helper()
	if res != nil {
		t.Errorf("failed flash returned a result: %+v", res)
	}
	if r, _ := b.Route(context.Background()); r != RouteReader {
		t.Errorf("failed flash left the card on %v, want the reader", r)
	}
	card, err := os.ReadFile(s.CardPath(b.Serial()))
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(card[:failedFlashBuf], make([]byte, failedFlashBuf)) {
		t.Error("failed flash left data where the partition table lives")
	}
	return card
}

// A complete archive of each format flashes and verifies.
func TestFlashArchives(t *testing.T) {
	for _, a := range testArchives(t) {
		t.Run(a.kind, func(t *testing.T) {
			s, b := newTestSim(t)
			oldCard(t, s, b)
			img, err := NewImage(bytes.NewReader(a.archive), int64(len(a.archive)))
			if err != nil {
				t.Fatal(err)
			}
			if img.Compression != a.kind || img.Size != -1 {
				t.Fatalf("detected %q, size %d", img.Compression, img.Size)
			}
			res, err := b.Flash(context.Background(), img, FlashOptions{Verify: true, SwitchToTarget: true, BufferSize: failedFlashBuf})
			if err != nil {
				t.Fatal(err)
			}
			if res.ImageSize != int64(len(a.data)) || !res.Verified || res.Route != RouteTarget {
				t.Errorf("result %+v", res)
			}
			card, _ := os.ReadFile(s.CardPath(b.Serial()))
			if !bytes.Equal(card[:len(a.data)], a.data) {
				t.Error("card contents differ from the image")
			}
		})
	}
}

// A cut-off archive must fail the flash, whether the cut is in the middle or
// only the last byte is missing. The decoders report this as
// io.ErrUnexpectedEOF, which the writer used to take for the end of the image.
func TestFlashTruncatedArchive(t *testing.T) {
	for _, a := range testArchives(t) {
		for _, cut := range []struct {
			name string
			keep int
		}{
			{"middle", len(a.archive) * 6 / 10},
			{"last byte", len(a.archive) - 1},
		} {
			t.Run(a.kind+"/"+cut.name, func(t *testing.T) {
				s, b := newTestSim(t)
				oldCard(t, s, b)
				img, err := NewImage(bytes.NewReader(a.archive[:cut.keep]), int64(cut.keep))
				if err != nil {
					t.Fatal(err)
				}
				if img.Compression != a.kind {
					t.Fatalf("detected %q", img.Compression)
				}
				res, err := b.Flash(context.Background(), img, FlashOptions{Verify: true, SwitchToTarget: true, BufferSize: failedFlashBuf})
				if !errors.Is(err, ErrBadImage) {
					t.Fatalf("flash of a truncated %s archive: %v", a.kind, err)
				}
				if !strings.Contains(err.Error(), "without a partition table") {
					t.Errorf("error does not say what state the card is in: %v", err)
				}
				card := checkFailedFlash(t, s, b, res)
				// The cut in the middle must really have delivered part of
				// the image, or this test would not cover the old bug.
				if cut.name == "middle" && !bytes.Equal(card[failedFlashBuf:2*failedFlashBuf], a.data[failedFlashBuf:2*failedFlashBuf]) {
					t.Error("expected the second chunk on the card: the truncated archive delivered no data")
				}
			})
		}
	}
}

// A raw image with a declared size must deliver exactly that many bytes.
func TestFlashRawSizeMismatch(t *testing.T) {
	data := randomBytes(1<<20, 5)
	for _, tc := range []struct {
		name     string
		declared int64
		want     string
	}{
		{"short", 2 << 20, "ended after 1048576 of its declared 2097152 bytes"},
		{"short by one", 1<<20 + 1, "ended after 1048576 of its declared 1048577 bytes"},
		{"long", 1<<20 - 1, "longer than its declared size of 1048575 bytes"},
		{"long by a chunk", 1<<20 - failedFlashBuf, "longer than its declared size"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s, b := newTestSim(t)
			oldCard(t, s, b)
			img, err := NewImage(bytes.NewReader(data), tc.declared)
			if err != nil {
				t.Fatal(err)
			}
			res, err := b.Flash(context.Background(), img, FlashOptions{Verify: true, SwitchToTarget: true, BufferSize: failedFlashBuf})
			if !errors.Is(err, ErrBadImage) || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("flash: %v", err)
			}
			checkFailedFlash(t, s, b, res)
		})
	}
}

// OpenImage declares a regular file's size, so a file that is cut short while
// it is being flashed fails too.
func TestFlashFileShrinks(t *testing.T) {
	s, b := newTestSim(t)
	path := t.TempDir() + "/shrinking.img"
	if err := os.WriteFile(path, randomBytes(2<<20, 6), 0o644); err != nil {
		t.Fatal(err)
	}
	img, err := OpenImage(path)
	if err != nil {
		t.Fatal(err)
	}
	defer img.Close()
	if err := os.Truncate(path, 1<<20+512); err != nil {
		t.Fatal(err)
	}
	res, err := b.Flash(context.Background(), img, FlashOptions{BufferSize: failedFlashBuf})
	if !errors.Is(err, ErrBadImage) {
		t.Fatalf("flash: %v", err)
	}
	checkFailedFlash(t, s, b, res)
}

// The image may end in a short chunk, with io.EOF arriving on its own or
// together with the last bytes, and with reads of any size.
func TestFlashCleanEnd(t *testing.T) {
	data := randomBytes(3*failedFlashBuf+777, 8)
	for _, tc := range []struct {
		name string
		r    io.Reader
		size int64
	}{
		{"known size", bytes.NewReader(data), int64(len(data))},
		{"unknown size", bytes.NewReader(data), -1},
		{"EOF with the last bytes", iotest.DataErrReader(bytes.NewReader(data)), int64(len(data))},
		{"one byte at a time", iotest.OneByteReader(bytes.NewReader(data[:failedFlashBuf+3])), -1},
		{"half reads", iotest.HalfReader(bytes.NewReader(data)), int64(len(data))},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s, b := newTestSim(t)
			img := &Image{Name: "test", Size: tc.size, r: tc.r}
			res, err := b.Flash(context.Background(), img, FlashOptions{Verify: true, BufferSize: failedFlashBuf})
			if err != nil {
				t.Fatal(err)
			}
			want := data
			if strings.HasPrefix(tc.name, "one byte") {
				want = data[:failedFlashBuf+3]
			}
			card, _ := os.ReadFile(s.CardPath(b.Serial()))
			if res.ImageSize != int64(len(want)) || !bytes.Equal(card[:len(want)], want) {
				t.Errorf("wrote %d bytes, want %d, or the contents differ", res.ImageSize, len(want))
			}
		})
	}
}

var errSourceBroke = errors.New("connection reset")

// A source that fails part-way (a download, say) fails the flash and keeps
// its own error; io.ErrUnexpectedEOF from a raw source is a failure too.
func TestFlashSourceError(t *testing.T) {
	for _, srcErr := range []error{errSourceBroke, io.ErrUnexpectedEOF} {
		s, b := newTestSim(t)
		oldCard(t, s, b)
		src := io.MultiReader(bytes.NewReader(randomBytes(3*failedFlashBuf+10, 4)), iotest.ErrReader(srcErr))
		img := &Image{Name: "test", Size: -1, r: src}
		res, err := b.Flash(context.Background(), img, FlashOptions{BufferSize: failedFlashBuf})
		if !errors.Is(err, ErrBadImage) || !errors.Is(err, srcErr) {
			t.Fatalf("%v: flash: %v", srcErr, err)
		}
		checkFailedFlash(t, s, b, res)
	}
}

func TestFlashEmptyImage(t *testing.T) {
	_, b := newTestSim(t)
	img, _ := NewImage(bytes.NewReader(nil), 0)
	if _, err := b.Flash(context.Background(), img, FlashOptions{}); !errors.Is(err, ErrBadImage) || !strings.Contains(err.Error(), "empty") {
		t.Errorf("flash of an empty image: %v", err)
	}
}

// cancelReader cancels a context from inside Read and returns its error, like
// an HTTP body whose request was cancelled.
type cancelReader struct {
	cancel context.CancelFunc
	ctx    context.Context
	left   int
}

func (c *cancelReader) Read(p []byte) (int, error) {
	if c.left <= 0 {
		c.cancel()
		return 0, c.ctx.Err()
	}
	n := min(len(p), c.left)
	clear(p[:n])
	c.left -= n
	return n, nil
}

// A read that fails because the caller cancelled is a cancellation, not a
// bad image.
func TestFlashSourceCancelled(t *testing.T) {
	s, b := newTestSim(t)
	oldCard(t, s, b)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	img := &Image{Name: "test", Size: -1, r: &cancelReader{cancel: cancel, ctx: ctx, left: 3*failedFlashBuf + 10}}
	res, err := b.Flash(ctx, img, FlashOptions{BufferSize: failedFlashBuf})
	if !errors.Is(err, context.Canceled) || errors.Is(err, ErrBadImage) {
		t.Fatalf("flash: %v", err)
	}
	checkFailedFlash(t, s, b, res)
}

// WaitForMedia tells the caller's own cancellation or deadline apart from its
// timeout: only the timeout is ErrNoMedia, which callers retry.
func TestWaitForMediaCancel(t *testing.T) {
	s, b := newTestSim(t)
	if err := s.SetCard(b.Serial(), false); err != nil {
		t.Fatal(err)
	}
	if err := b.SetRoute(context.Background(), RouteReader); err != nil {
		t.Fatal(err)
	}

	ctx, cancel := context.WithCancel(context.Background())
	time.AfterFunc(50*time.Millisecond, cancel)
	start := time.Now()
	_, err := b.WaitForMedia(ctx, 30*time.Second)
	if !errors.Is(err, context.Canceled) || errors.Is(err, ErrNoMedia) {
		t.Errorf("cancelled wait: %v", err)
	}
	if d := time.Since(start); d > 5*time.Second {
		t.Errorf("cancelled wait took %s", d)
	}

	ctx, cancel = context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancel()
	_, err = b.WaitForMedia(ctx, 30*time.Second)
	if !errors.Is(err, context.DeadlineExceeded) || errors.Is(err, ErrNoMedia) {
		t.Errorf("wait past the caller's deadline: %v", err)
	}

	// Already cancelled: no ErrNoMedia either.
	ctx, cancel = context.WithCancel(context.Background())
	cancel()
	if _, err := b.WaitForMedia(ctx, 30*time.Second); !errors.Is(err, context.Canceled) || errors.Is(err, ErrNoMedia) {
		t.Errorf("wait on a cancelled context: %v", err)
	}

	// The wait's own timeout is still ErrNoMedia, with the reason.
	_, err = b.WaitForMedia(context.Background(), 100*time.Millisecond)
	if !errors.Is(err, ErrNoMedia) || errors.Is(err, context.DeadlineExceeded) || !strings.Contains(err.Error(), "empty socket") {
		t.Errorf("timed-out wait: %v", err)
	}
}

// A flash cancelled while it waits for the card reports the cancellation.
func TestFlashCancelWhileWaiting(t *testing.T) {
	s, b := newTestSim(t)
	if err := s.SetCard(b.Serial(), false); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	img, _ := NewImage(bytes.NewReader(make([]byte, 512)), 512)
	_, err := b.Flash(ctx, img, FlashOptions{MediaTimeout: 30 * time.Second, Progress: func(p Progress) {
		if p.Phase == PhaseWaiting {
			time.AfterFunc(50*time.Millisecond, cancel)
		}
	}})
	if !errors.Is(err, context.Canceled) || errors.Is(err, ErrNoMedia) {
		t.Errorf("flash cancelled while waiting: %v", err)
	}
}
