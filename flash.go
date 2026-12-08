package sdmux

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"hash"
	"io"
	"time"
)

// Phase is a step of Flash, reported through FlashOptions.Progress.
type Phase string

const (
	PhaseSwitching Phase = "switching" // connecting the card to the reader
	PhaseWaiting   Phase = "waiting"   // waiting for the OS to see the card
	PhasePreparing Phase = "preparing" // unmounting and opening the disk
	PhaseWriting   Phase = "writing"
	PhaseSyncing   Phase = "syncing" // flushing caches to the card
	PhaseVerifying Phase = "verifying"
	PhaseReturning Phase = "returning" // switching the card back to the target
	PhaseDone      Phase = "done"
)

// Progress is passed to FlashOptions.Progress. Total is -1 while the image
// size is unknown (compressed images).
type Progress struct {
	Phase Phase
	Bytes int64
	Total int64
	Disk  *Disk
}

// FlashOptions controls Flash.
type FlashOptions struct {
	// Verify reads the card back after writing and compares it with the image.
	Verify bool
	// SwitchToTarget switches the card back to the target after a successful
	// flash, before the disk is closed, so the host OS never mounts the new
	// partitions (macOS and Windows would otherwise write to them). If false,
	// the card stays on the reader. After a failure the card always stays on
	// the reader so a half-written card is not booted.
	SwitchToTarget bool
	// MediaTimeout bounds the wait for the card to appear (0 = 30 s).
	MediaTimeout time.Duration
	// Unmount unmounts mounted partitions of the card on Linux (needs
	// privileges) instead of failing with ErrMounted. On macOS and Windows the
	// card's volumes are always unmounted/dismounted; it is our own card.
	Unmount bool
	// BufferSize is the write chunk size (0 = 4 MiB). Rounded up to a
	// multiple of the sector size.
	BufferSize int
	// Progress, if set, is called from Flash's goroutine at each phase and
	// about every BufferSize bytes. Keep it quick, and don't call the same
	// Board's SetRoute, SetPins, Unlock or Close from it: they wait for the
	// Flash to finish, so they would deadlock.
	Progress func(Progress)
}

// FlashResult describes a finished flash.
type FlashResult struct {
	Disk Disk `json:"disk"`
	// ImageSize is the number of image bytes written (uncompressed).
	ImageSize int64 `json:"image_size"`
	// BytesWritten includes zero padding up to a whole sector.
	BytesWritten int64 `json:"bytes_written"`
	// SHA256 of the uncompressed image.
	SHA256   string        `json:"sha256"`
	Verified bool          `json:"verified"`
	Duration time.Duration `json:"duration"`
	// Route is where the card was left.
	Route Route `json:"route"`
}

// Flash writes an image to the card:
//
//  1. switches the card to the reader (if it is not already there),
//  2. waits for the OS to see the card,
//  3. unmounts it and opens the raw disk exclusively,
//  4. writes the image (zero-padding the last sector), flushes caches,
//  5. optionally reads it back and compares,
//  6. optionally switches the card back to the target.
//
// The target should be powered off for the whole flash; Flash cannot check
// that. The board lock is held throughout, so other processes cannot switch
// the card meanwhile. On error the card is left on the reader.
//
// The image must end cleanly: a truncated or corrupt compressed image, a
// source that fails part-way, or a raw image that is not exactly img.Size
// bytes long (when the size is known) fails with ErrBadImage. The image's
// first chunk, which holds the partition table, is written last, so a flash
// that fails or is cancelled while writing leaves the card with zeroes where
// the partition table goes: nothing will mount or boot it.
//
// The disk written is always the one behind this board's own card reader;
// Flash never takes a disk path from the caller.
func (b *Board) Flash(ctx context.Context, img *Image, opts FlashOptions) (*FlashResult, error) {
	var res *FlashResult
	err := b.withLock(func() (err error) {
		res, err = b.flash(ctx, img, opts)
		return
	})
	return res, err
}

func (b *Board) flash(ctx context.Context, img *Image, opts FlashOptions) (*FlashResult, error) {
	start := time.Now()
	if img == nil {
		return nil, errors.New("sdmux: Flash needs an image")
	}
	if b.info.Reader == nil {
		return nil, ErrNoReader
	}
	if why := b.info.wrongPorts(); why != "" {
		return nil, fmt.Errorf("sdmux: %s does not look like a Remote microSD & UART board (%s); refusing to flash", b.info.Serial, why)
	}
	// Nothing below may switch the card or touch it once the caller has
	// given up.
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	report := func(p Progress) {
		if opts.Progress != nil {
			opts.Progress(p)
		}
	}

	// Belt and braces on top of the topology check in findBoards: never write
	// a card on behalf of a CP210x that is not this board's CP2102N.
	pn, err := b.PartNumber(ctx)
	switch {
	case errors.Is(err, ErrUnsupported):
	case err != nil:
		return nil, err
	case pn != PartCP2102NQFN28:
		return nil, fmt.Errorf("sdmux: %s reports CP210x part %#02x, not a CP2102N QFN28 (%#02x); refusing to flash", b.info.Serial, pn, PartCP2102NQFN28)
	}

	route, err := b.Route(ctx)
	if err != nil {
		return nil, err
	}
	if route != RouteReader {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		report(Progress{Phase: PhaseSwitching, Total: img.Size})
		if err := b.setRoute(ctx, RouteReader); err != nil {
			return nil, err
		}
	}

	report(Progress{Phase: PhaseWaiting, Total: img.Size})
	disk, err := b.WaitForMedia(ctx, opts.MediaTimeout)
	if err != nil {
		return nil, err
	}
	if img.Size >= 0 && disk.Size > 0 && img.Size > disk.Size {
		return nil, fmt.Errorf("%w: image %d bytes, card %d bytes", ErrImageTooLarge, img.Size, disk.Size)
	}

	report(Progress{Phase: PhasePreparing, Total: img.Size, Disk: disk})
	h, err := b.openDiskRetry(ctx, disk, opts)
	if err != nil {
		return nil, err
	}
	closed := false
	defer func() {
		if !closed {
			_ = h.Close(false)
		}
	}()

	sector := disk.SectorSize
	if sector <= 0 {
		sector = 512
	}
	bufSize := opts.BufferSize
	if bufSize <= 0 {
		bufSize = 4 << 20
	}
	bufSize = (bufSize + sector - 1) / sector * sector

	w := &flashWriter{h: h, disk: disk, sector: sector, buf: make([]byte, bufSize), whole: sha256.New(),
		progress: func(n int64) { report(Progress{Phase: PhaseWriting, Bytes: n, Total: img.Size, Disk: disk}) }}
	report(Progress{Phase: PhaseWriting, Total: img.Size, Disk: disk})
	if err := w.copy(ctx, img, img.Size); err != nil {
		return nil, err
	}

	report(Progress{Phase: PhaseSyncing, Bytes: w.imageLen, Total: w.imageLen, Disk: disk})
	if err := h.Sync(); err != nil {
		return nil, fmt.Errorf("sdmux: flushing %s: %w", disk.Path, err)
	}

	res := &FlashResult{
		Disk: *disk, ImageSize: w.imageLen, BytesWritten: w.written,
		SHA256: hex.EncodeToString(w.whole.Sum(nil)), Route: RouteReader,
	}
	if opts.Verify {
		if err := w.verify(ctx, func(n int64) {
			report(Progress{Phase: PhaseVerifying, Bytes: n, Total: w.imageLen, Disk: disk})
		}); err != nil {
			return nil, err
		}
		res.Verified = true
	}

	if opts.SwitchToTarget {
		report(Progress{Phase: PhaseReturning, Bytes: w.imageLen, Total: w.imageLen, Disk: disk})
		// Switch while the disk is still open, so the OS has no chance to
		// mount the freshly written partitions.
		if err := b.setRoute(ctx, RouteTarget); err != nil {
			return nil, fmt.Errorf("sdmux: image written, but switching back to the target failed: %w", err)
		}
		res.Route = RouteTarget
	}
	closed = true
	if err := h.Close(!opts.SwitchToTarget); err != nil && !opts.SwitchToTarget {
		return nil, fmt.Errorf("sdmux: closing %s: %w", disk.Path, err)
	}
	res.Duration = time.Since(start)
	report(Progress{Phase: PhaseDone, Bytes: w.imageLen, Total: w.imageLen, Disk: disk})
	return res, nil
}

// openDiskRetry opens the card, retrying while the OS still reports no media:
// right after a switch the OS can list the disk (Linux keeps the old size in
// sysfs, Windows reports a media change) before the reader has the card ready.
func (b *Board) openDiskRetry(ctx context.Context, disk *Disk, opts FlashOptions) (diskHandle, error) {
	timeout := opts.MediaTimeout
	if timeout <= 0 {
		timeout = 30 * time.Second
	}
	deadline := time.Now().Add(timeout)
	for {
		var h diskHandle
		err := b.do(func(d device) (err error) {
			h, err = d.openDisk(ctx, disk, opts.Unmount)
			return
		})
		if err == nil || !errors.Is(err, ErrNoMedia) || time.Now().After(deadline) {
			return h, err
		}
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-time.After(250 * time.Millisecond):
		}
		d, err := b.Media(ctx)
		switch {
		case err == nil:
			*disk = *d
		case !errors.Is(err, ErrNoMedia):
			return nil, err
		}
	}
}

// flashWriter writes an image in sector-aligned chunks and remembers a hash
// per chunk for verification.
//
// It first zeroes the start of the card and writes the image's first chunk
// (which holds the partition table) last, so until the write has finished
// the card has no partition table: no OS mounts half-written partitions,
// and an interrupted flash leaves a card nothing will try to boot or mount.
type flashWriter struct {
	h        diskHandle
	disk     *Disk
	sector   int
	buf      []byte
	whole    hash.Hash
	chunks   [][32]byte // sha256 of each chunk's image bytes
	lens     []int      // image bytes in each chunk (the last may be short)
	imageLen int64      // image bytes written
	written  int64      // bytes written including padding
	head     []byte     // the first chunk, written last
	cleared  bool       // clearStart has run: the card has been changed
	progress func(int64)
}

// ensureCleared zeroes the start of the card before the first write to it.
// It is not done earlier, so a flash that fails on the image's first chunk
// (an empty, unreadable or oversized image) or is cancelled before any write
// leaves the card as it was.
func (w *flashWriter) ensureCleared() error {
	if w.cleared {
		return nil
	}
	w.cleared = true
	return w.clearStart()
}

// left says what a failed flash leaves on the card.
func (w *flashWriter) left() string {
	if w.cleared {
		return cardLeftBlank
	}
	return cardUnchanged
}

// clearHead is how much of the card start is zeroed before writing: MBR,
// the primary GPT and the usual 1 MiB partition alignment gap.
const clearHead = 1 << 20

func (w *flashWriter) clearStart() error {
	n := int64(clearHead)
	if w.disk.Size > 0 && w.disk.Size < n {
		n = w.disk.Size / int64(w.sector) * int64(w.sector)
	}
	if err := writeFull(w.h, make([]byte, n), 0); err != nil {
		return fmt.Errorf("sdmux: clearing the start of %s: %w", w.disk.Path, err)
	}
	return nil
}

// copy writes the image from r. size is the image's declared length, or -1
// if it is only known once the stream ends.
//
// Only a clean io.EOF ends the image. Anything else from the source, in
// particular the io.ErrUnexpectedEOF that the gzip, xz, zstd and bzip2
// decoders return for a cut-off archive, fails the flash with ErrBadImage, as
// does a stream that is not exactly size bytes long. On any failure the
// image's first chunk has not been written: if anything was written, the
// start of the card is the zeroes clearStart wrote and the card has no
// partition table; if the flash failed on the first chunk, the card is as it
// was.
func (w *flashWriter) copy(ctx context.Context, r io.Reader, size int64) error {
	for {
		if err := ctx.Err(); err != nil {
			return err
		}
		n, rerr := readChunk(r, w.buf)
		if rerr != nil && rerr != io.EOF {
			return w.badImage(ctx, rerr, w.imageLen+int64(n))
		}
		if err := ctx.Err(); err != nil {
			return err
		}
		if size >= 0 && w.imageLen+int64(n) > size {
			return fmt.Errorf("%w: the image is longer than its declared size of %d bytes (%s)", ErrBadImage, size, w.left())
		}
		if n > 0 {
			chunk := w.buf[:n]
			w.whole.Write(chunk)
			w.chunks = append(w.chunks, sha256.Sum256(chunk))
			w.lens = append(w.lens, n)
			padded := (n + w.sector - 1) / w.sector * w.sector
			for i := n; i < padded; i++ {
				w.buf[i] = 0
			}
			if w.disk.Size > 0 && w.written+int64(padded) > w.disk.Size {
				state := "card is now partly written"
				if !w.cleared {
					state = cardUnchanged
				}
				return fmt.Errorf("%w: image exceeds the card's %d bytes (%s)", ErrImageTooLarge, w.disk.Size, state)
			}
			if w.written == 0 {
				w.head = append([]byte(nil), w.buf[:padded]...)
			} else {
				if err := w.ensureCleared(); err != nil {
					return err
				}
				if err := writeFull(w.h, w.buf[:padded], w.written); err != nil {
					return fmt.Errorf("sdmux: writing %s at %d: %w", w.disk.Path, w.written, err)
				}
			}
			w.written += int64(padded)
			w.imageLen += int64(n)
			w.progress(w.imageLen)
		}
		if rerr == nil {
			continue
		}
		// A clean end of the image.
		if w.imageLen == 0 {
			return fmt.Errorf("%w: the image is empty", ErrBadImage)
		}
		if size >= 0 && w.imageLen != size {
			return fmt.Errorf("%w: the image ended after %d of its declared %d bytes (%s)", ErrBadImage, w.imageLen, size, w.left())
		}
		if err := w.ensureCleared(); err != nil {
			return err
		}
		if err := writeFull(w.h, w.head, 0); err != nil {
			return fmt.Errorf("sdmux: writing %s at 0: %w", w.disk.Path, err)
		}
		return nil
	}
}

// cardLeftBlank and cardUnchanged say what a failed flash leaves behind.
const (
	cardLeftBlank = "the card is left on the reader without a partition table"
	cardUnchanged = "the card is left on the reader unchanged"
)

// badImage reports a read of the image that failed read bytes into it. A read
// that failed because the caller's context ended (an HTTP body, say) stays a
// context error.
func (w *flashWriter) badImage(ctx context.Context, rerr error, read int64) error {
	if err := ctx.Err(); err != nil && errors.Is(rerr, err) {
		return fmt.Errorf("sdmux: reading image: %w", rerr)
	}
	what := "reading the image failed"
	if errors.Is(rerr, io.ErrUnexpectedEOF) {
		what = "the image is truncated"
	}
	return fmt.Errorf("%w: %s after %d bytes: %w (%s)", ErrBadImage, what, read, rerr, w.left())
}

// readChunk fills buf from r and returns r's own error untouched. io.ReadFull
// is not used because it reports a short final chunk as io.ErrUnexpectedEOF,
// which is also what a decompressor returns for a truncated archive; here
// io.EOF always means the source ended cleanly and anything else is a failure.
func readChunk(r io.Reader, buf []byte) (n int, err error) {
	for n < len(buf) && err == nil {
		var m int
		m, err = r.Read(buf[n:])
		n += m
	}
	return n, err
}

func writeFull(h diskHandle, p []byte, off int64) error {
	for len(p) > 0 {
		n, err := h.WriteAt(p, off)
		if err != nil {
			return err
		}
		if n == 0 {
			return io.ErrShortWrite
		}
		p, off = p[n:], off+int64(n)
	}
	return nil
}

func (w *flashWriter) verify(ctx context.Context, progress func(int64)) error {
	if err := w.h.DropCache(); err != nil {
		return fmt.Errorf("sdmux: dropping cache before verify: %w", err)
	}
	var off, done int64
	for i, sum := range w.chunks {
		if err := ctx.Err(); err != nil {
			return err
		}
		n := w.lens[i]
		padded := (n + w.sector - 1) / w.sector * w.sector
		buf := w.buf[:padded]
		if _, err := readFull(w.h, buf, off); err != nil {
			return fmt.Errorf("sdmux: reading back %s at %d: %w", w.disk.Path, off, err)
		}
		if sha256.Sum256(buf[:n]) != sum {
			return fmt.Errorf("%w: data differs in the %d bytes at offset %d", ErrVerifyFailed, n, off)
		}
		off += int64(padded)
		done += int64(n)
		progress(done)
	}
	return nil
}

func readFull(h diskHandle, p []byte, off int64) (int, error) {
	total := 0
	for len(p) > 0 {
		n, err := h.ReadAt(p, off)
		total += n
		if err != nil && !(errors.Is(err, io.EOF) && len(p) == n) {
			return total, err
		}
		if n == 0 {
			return total, io.ErrUnexpectedEOF
		}
		p, off = p[n:], off+int64(n)
	}
	return total, nil
}
