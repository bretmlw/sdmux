package sdmux

import (
	"bufio"
	"bytes"
	"compress/bzip2"
	"compress/gzip"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"

	"github.com/klauspost/compress/zstd"
	"github.com/ulikunitz/xz"
)

// Image is a disk image to write to the card: a raw image, or one compressed
// with gzip, xz, zstd or bzip2 (detected from its first bytes, not its name).
type Image struct {
	// Name is the file's base name, for messages.
	Name string
	// Size is the uncompressed size in bytes, or -1 if it is only known after
	// reading the whole stream (compressed images, pipes).
	Size int64
	// Compression is "", "gzip", "xz", "zstd" or "bzip2".
	Compression string

	r       io.Reader
	closers []io.Closer
}

// Read reads uncompressed image data.
func (im *Image) Read(p []byte) (int, error) { return im.r.Read(p) }

// Close releases the file and decompressor.
func (im *Image) Close() error {
	var first error
	for i := len(im.closers) - 1; i >= 0; i-- {
		if err := im.closers[i].Close(); err != nil && first == nil {
			first = err
		}
	}
	im.closers = nil
	return first
}

var (
	magicGzip  = []byte{0x1f, 0x8b}
	magicXZ    = []byte{0xfd, '7', 'z', 'X', 'Z', 0x00}
	magicZstd  = []byte{0x28, 0xb5, 0x2f, 0xfd}
	magicBzip2 = []byte{'B', 'Z', 'h'}
	magicZip   = []byte{'P', 'K', 0x03, 0x04}
)

// OpenImage opens an image file, decompressing it if needed.
func OpenImage(path string) (*Image, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	fi, err := f.Stat()
	if err != nil {
		f.Close()
		return nil, err
	}
	size := int64(-1)
	if fi.Mode().IsRegular() {
		size = fi.Size()
	}
	im, err := newImage(f, size, f)
	if err != nil {
		f.Close()
		return nil, fmt.Errorf("sdmux: %s: %w", path, err)
	}
	im.Name = filepath.Base(path)
	return im, nil
}

// NewImage wraps a stream (for example an HTTP body) as an Image,
// decompressing it if needed. size is the stream's length if known, else -1;
// it is ignored for compressed streams. Closing the Image does not close r.
func NewImage(r io.Reader, size int64) (*Image, error) {
	im, err := newImage(r, size, nil)
	if err != nil {
		return nil, fmt.Errorf("sdmux: %w", err)
	}
	im.Name = "stream"
	return im, nil
}

func newImage(r io.Reader, size int64, c io.Closer) (*Image, error) {
	im := &Image{Size: size}
	if c != nil {
		im.closers = append(im.closers, c)
	}
	br := bufio.NewReaderSize(r, 1<<20)
	head, err := br.Peek(8)
	if err != nil && !errors.Is(err, io.EOF) {
		return nil, err
	}
	switch {
	case bytes.HasPrefix(head, magicXZ):
		xr, err := xz.NewReader(br)
		if err != nil {
			return nil, fmt.Errorf("xz: %w", err)
		}
		im.r, im.Compression = xr, "xz"
	case bytes.HasPrefix(head, magicZstd):
		zr, err := zstd.NewReader(br, zstd.WithDecoderMaxMemory(1<<31))
		if err != nil {
			return nil, fmt.Errorf("zstd: %w", err)
		}
		im.r, im.Compression = zr, "zstd"
		im.closers = append(im.closers, closerFunc(func() error { zr.Close(); return nil }))
	case bytes.HasPrefix(head, magicGzip):
		gr, err := gzip.NewReader(br)
		if err != nil {
			return nil, fmt.Errorf("gzip: %w", err)
		}
		im.r, im.Compression = gr, "gzip"
		im.closers = append(im.closers, gr)
	case bytes.HasPrefix(head, magicBzip2):
		im.r, im.Compression = bzip2.NewReader(br), "bzip2"
	case bytes.HasPrefix(head, magicZip):
		return nil, errors.New("zip archives are not supported; extract the .img first")
	default:
		im.r = br
		return im, nil
	}
	im.Size = -1
	return im, nil
}

type closerFunc func() error

func (f closerFunc) Close() error { return f() }
