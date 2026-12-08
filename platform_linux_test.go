//go:build linux

package sdmux

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

// fakeSysfs builds the parts of /sys, /dev and /proc the Linux backend reads,
// laid out like a real board: hub 1-4 (CH334R), reader 1-4.2, CP2102N 1-4.1.
func fakeSysfs(t *testing.T, cardSectors string) *linuxPlatform {
	t.Helper()
	root := t.TempDir()
	write := func(path, content string) {
		t.Helper()
		full := filepath.Join(root, path)
		if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(full, []byte(content+"\n"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	dev := func(name, vid, pid, class, serial, product string) {
		d := "sys/bus/usb/devices/" + name + "/"
		write(d+"idVendor", vid)
		write(d+"idProduct", pid)
		write(d+"bDeviceClass", class)
		write(d+"product", product)
		write(d+"busnum", "1")
		write(d+"devnum", "7")
		if serial != "" {
			write(d+"serial", serial)
		}
	}
	dev("usb1", "1d6b", "0002", "09", "", "xHCI Host Controller")
	dev("1-4", "1a86", "8091", "09", "", "USB2.0 HUB")
	dev("1-4.2", "05e3", "0751", "00", "000000000001", "USB Storage")
	dev("1-4.1", "10c4", "ea60", "00", "a8b6c5f0", "CP2102N USB to UART Bridge Controller")
	dev("1-3", "10c4", "ea60", "00", "0001", "CP2102 USB to UART Bridge Controller")
	// Interface dirs, tty and block device.
	if err := os.MkdirAll(filepath.Join(root, "sys/bus/usb/devices/1-4.1/1-4.1:1.0/ttyUSB3"), 0o755); err != nil {
		t.Fatal(err)
	}
	blk := "sys/bus/usb/devices/1-4.2/1-4.2:1.0/host6/target6:0:0/6:0:0:0/block/sdx/"
	write(blk+"size", cardSectors)
	write(blk+"queue/logical_block_size", "512")
	write(blk+"dev", "8:48")
	write(blk+"sdx1/dev", "8:49")
	write(blk+"sdx2/dev", "8:50")
	// As in real sysfs, /sys/class/block/sdx links to the device's dir.
	if err := os.MkdirAll(filepath.Join(root, "sys/class/block"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join(root, blk), filepath.Join(root, "sys/class/block/sdx")); err != nil {
		t.Fatal(err)
	}
	write("proc/self/mountinfo",
		"25 1 8:2 / / rw,relatime shared:1 - ext4 /dev/sda2 rw\n"+
			"90 25 8:49 / /media/user/boot\\040fs rw,nosuid shared:50 - vfat /dev/sdx1 rw")
	return &linuxPlatform{sysRoot: filepath.Join(root, "sys"), devRoot: filepath.Join(root, "dev"), procRoot: filepath.Join(root, "proc"), regularDisks: true}
}

func TestLinuxDiscovery(t *testing.T) {
	p := fakeSysfs(t, "62521344")
	sys := &System{p: p}
	boards, err := sys.List(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if len(boards) != 1 {
		t.Fatalf("got %d boards: %+v", len(boards), boards)
	}
	b := boards[0]
	if b.Serial != "a8b6c5f0" || b.Reader == nil || b.Reader.Path != "1-4.2" || b.Hub == nil || b.Hub.VendorID != VendorWCH {
		t.Errorf("board: %+v", b)
	}
	if b.ConsolePort != filepath.Join(p.devRoot, "ttyUSB3") {
		t.Errorf("console port %q", b.ConsolePort)
	}
	if len(b.Warnings) != 0 {
		t.Errorf("warnings: %v", b.Warnings)
	}
	all, _ := sys.ListAll(context.Background())
	if len(all) != 2 {
		t.Errorf("ListAll found %d", len(all))
	}

	board, err := sys.Open(context.Background(), "A8B6C5F0") // case-insensitive
	if err != nil {
		t.Fatal(err)
	}
	d, err := board.Media(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	want := &Disk{Name: "sdx", Path: filepath.Join(p.devRoot, "sdx"), Size: 62521344 * 512, SectorSize: 512}
	if !reflect.DeepEqual(d, want) {
		t.Errorf("media = %+v, want %+v", d, want)
	}
	ld := board.dev.(*linuxDevice)
	if path, err := ld.usbfsPath(); err != nil || path != filepath.Join(p.devRoot, "bus/usb/001/007") {
		t.Errorf("usbfs path %q, %v", path, err)
	}
	blk, err := ld.blockDir()
	if err != nil {
		t.Fatal(err)
	}
	mps, err := ld.mounts(blk)
	if err != nil || len(mps) != 1 || mps[0] != "/media/user/boot fs" {
		t.Errorf("mounts = %q, %v", mps, err)
	}
	if _, err := ld.openDisk(context.Background(), d, false); !errors.Is(err, ErrMounted) {
		t.Errorf("openDisk on a mounted card: %v, want ErrMounted", err)
	}
}

func TestLinuxNoMedia(t *testing.T) {
	sys := &System{p: fakeSysfs(t, "0")}
	b, err := sys.Open(context.Background(), "")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := b.Media(context.Background()); !errors.Is(err, ErrNoMedia) {
		t.Errorf("Media with size 0: %v", err)
	}
}

func TestUSBDevFSIoctlNumber(t *testing.T) {
	// _IOWR('U', 0, struct usbdevfs_ctrltransfer): 24-byte struct on 64-bit.
	if want := uintptr(0xc0185500); ptrSize == 8 && usbdevfsControl != want {
		t.Errorf("USBDEVFS_CONTROL = %#x, want %#x", usbdevfsControl, want)
	}
	if want := uintptr(0xc0105500); ptrSize == 4 && usbdevfsControl != want {
		t.Errorf("USBDEVFS_CONTROL = %#x, want %#x", usbdevfsControl, want)
	}
}

const ptrSize = 4 << (^uintptr(0) >> 63)

func TestUnescapeMountinfo(t *testing.T) {
	if got := unescapeMountinfo(`/a\040b\011c`); got != "/a b\tc" {
		t.Errorf("got %q", got)
	}
}

// Writes go through write-behind: no more than writeBehindLimit may be in
// flight after any WriteAt, and the data lands where it was written, including
// out-of-order writes like Flash's head-last pattern.
func TestLinuxDiskWriteBehind(t *testing.T) {
	f, err := os.CreateTemp(t.TempDir(), "disk")
	if err != nil {
		t.Fatal(err)
	}
	h := &linuxDisk{f: f, path: f.Name(), sector: 512}
	defer h.Close(false)

	const chunk = 4 << 20
	const chunks = 20 // 80 MiB, well over the limit
	buf := make([]byte, chunk)
	for i := 1; i < chunks; i++ { // chunk 0 last, as Flash does
		for j := range buf {
			buf[j] = byte(i)
		}
		if _, err := h.WriteAt(buf, int64(i)*chunk); err != nil {
			t.Fatal(err)
		}
		if h.inflightBytes > writeBehindLimit {
			t.Fatalf("after chunk %d: %d bytes in flight, limit %d", i, h.inflightBytes, writeBehindLimit)
		}
	}
	if h.noWriteBehind {
		t.Fatal("sync_file_range not used")
	}
	clear(buf)
	if _, err := h.WriteAt(buf, 0); err != nil {
		t.Fatal(err)
	}
	if err := h.Sync(); err != nil {
		t.Fatal(err)
	}
	got := make([]byte, chunk)
	for i := 0; i < chunks; i++ {
		if _, err := f.ReadAt(got, int64(i)*chunk); err != nil {
			t.Fatal(err)
		}
		if got[0] != byte(i) || got[chunk-1] != byte(i) {
			t.Fatalf("chunk %d reads %d/%d", i, got[0], got[chunk-1])
		}
	}
}

func TestLinuxOpenDiskIdentity(t *testing.T) {
	p := fakeSysfs(t, "2048")
	// No mounts, and a 1 MiB regular file standing in for the disk node.
	if err := os.WriteFile(filepath.Join(p.procRoot, "self", "mountinfo"), []byte("25 1 8:2 / / rw - ext4 /dev/sda2 rw\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(p.devRoot, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(p.devRoot, "sdx"), make([]byte, 1<<20), 0o644); err != nil {
		t.Fatal(err)
	}
	sys := &System{p: p}
	board, err := sys.Open(context.Background(), "")
	if err != nil {
		t.Fatal(err)
	}
	ld := board.dev.(*linuxDevice)
	d, err := ld.media(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	// A disk name that is no longer the reader's must not be opened.
	stale := *d
	stale.Name, stale.Path = "sdy", filepath.Join(p.devRoot, "sdy")
	if _, err := ld.openDisk(context.Background(), &stale, false); !errors.Is(err, ErrNoMedia) {
		t.Errorf("openDisk on a stale name: %v, want ErrNoMedia", err)
	}
	// Outside tests, only a block device is accepted.
	p.regularDisks = false
	if h, err := ld.openDisk(context.Background(), d, false); err == nil || !strings.Contains(err.Error(), "not a block device") {
		if h != nil {
			h.Close(false)
		}
		t.Errorf("openDisk on a regular file: %v, want a refusal", err)
	}
	p.regularDisks = true
	h, err := ld.openDisk(context.Background(), d, false)
	if err != nil {
		t.Fatalf("openDisk on the test disk: %v", err)
	}
	h.Close(false)
}
