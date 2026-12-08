package sdmux

import (
	"bytes"
	"compress/gzip"
	"io"
	"math/rand/v2"
	"os"
	"path/filepath"
	"testing"

	"github.com/klauspost/compress/zstd"
	"github.com/ulikunitz/xz"
)

func randomBytes(n int, seed uint64) []byte {
	r := rand.New(rand.NewPCG(seed, seed))
	b := make([]byte, n)
	for i := range b {
		b[i] = byte(r.Uint32())
	}
	return b
}

func compress(t *testing.T, kind string, data []byte) []byte {
	t.Helper()
	var buf bytes.Buffer
	var w io.WriteCloser
	var err error
	switch kind {
	case "gzip":
		w = gzip.NewWriter(&buf)
	case "xz":
		w, err = xz.NewWriter(&buf)
	case "zstd":
		w, err = zstd.NewWriter(&buf)
	case "":
		return data
	}
	if err != nil {
		t.Fatal(err)
	}
	if _, err := w.Write(data); err != nil {
		t.Fatal(err)
	}
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

func TestOpenImage(t *testing.T) {
	data := randomBytes(300_001, 1)
	for _, kind := range []string{"", "gzip", "xz", "zstd"} {
		path := filepath.Join(t.TempDir(), "img")
		if err := os.WriteFile(path, compress(t, kind, data), 0o644); err != nil {
			t.Fatal(err)
		}
		im, err := OpenImage(path)
		if err != nil {
			t.Fatalf("%q: %v", kind, err)
		}
		if im.Compression != kind {
			t.Errorf("compression %q, want %q", im.Compression, kind)
		}
		wantSize := int64(len(data))
		if kind != "" {
			wantSize = -1
		}
		if im.Size != wantSize {
			t.Errorf("%q: size %d, want %d", kind, im.Size, wantSize)
		}
		got, err := io.ReadAll(im)
		if err != nil || !bytes.Equal(got, data) {
			t.Errorf("%q: read %d bytes, err %v", kind, len(got), err)
		}
		if err := im.Close(); err != nil {
			t.Error(err)
		}
	}
}

func TestOpenImageRejectsZip(t *testing.T) {
	path := filepath.Join(t.TempDir(), "img.zip")
	os.WriteFile(path, []byte("PK\x03\x04rest"), 0o644)
	if _, err := OpenImage(path); err == nil {
		t.Error("zip accepted")
	}
}
