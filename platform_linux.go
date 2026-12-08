//go:build linux

package sdmux

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"unsafe"

	"golang.org/x/sys/unix"
)

// linuxPlatform finds boards through sysfs and talks to the CP2102N with
// USB control transfers on its usbfs node (/dev/bus/usb/BBB/DDD). Vendor
// requests to the device do not need the interface, so the kernel's cp210x
// driver stays bound and /dev/ttyUSBn keeps working.
//
// The roots are fields so tests can point them at a fake tree.
type linuxPlatform struct {
	sysRoot  string // "/sys"
	devRoot  string // "/dev"
	procRoot string // "/proc"

	// regularDisks lets tests use regular files as disks. Real use requires
	// a block device whose device number is the reader's.
	regularDisks bool
}

func newNativePlatform() platform {
	return &linuxPlatform{sysRoot: "/sys", devRoot: "/dev", procRoot: "/proc"}
}

func (p *linuxPlatform) name() string    { return "linux" }
func (p *linuxPlatform) lockDir() string { return defaultLockDir() }

func (p *linuxPlatform) usbDir() string { return filepath.Join(p.sysRoot, "bus", "usb", "devices") }

func readAttr(dir, name string) string {
	b, err := os.ReadFile(filepath.Join(dir, name))
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(b))
}

func readHex16(dir, name string) uint16 {
	v, _ := strconv.ParseUint(readAttr(dir, name), 16, 16)
	return uint16(v)
}

func (p *linuxPlatform) nodes(ctx context.Context) ([]usbNode, error) {
	entries, err := os.ReadDir(p.usbDir())
	if err != nil {
		return nil, fmt.Errorf("sdmux: reading %s: %w", p.usbDir(), err)
	}
	var nodes []usbNode
	for _, e := range entries {
		name := e.Name()
		if strings.Contains(name, ":") { // interfaces, not devices
			continue
		}
		dir := filepath.Join(p.usbDir(), name)
		parent, port := linuxParent(name)
		n := usbNode{
			USBDevice: USBDevice{
				Path:         name,
				VendorID:     readHex16(dir, "idVendor"),
				ProductID:    readHex16(dir, "idProduct"),
				Manufacturer: readAttr(dir, "manufacturer"),
				Product:      readAttr(dir, "product"),
				Serial:       readAttr(dir, "serial"),
				Port:         port,
			},
			ID:       name,
			ParentID: parent,
			IsHub:    readAttr(dir, "bDeviceClass") == "09",
		}
		if n.VendorID == VendorSiliconLabs {
			if m, _ := filepath.Glob(filepath.Join(dir, name+":1.0", "ttyUSB*")); len(m) > 0 {
				n.TTY = filepath.Join(p.devRoot, filepath.Base(m[0]))
			}
		}
		nodes = append(nodes, n)
	}
	return nodes, nil
}

func (p *linuxPlatform) open(ctx context.Context, info Info) (device, error) {
	d := &linuxDevice{p: p, bridge: filepath.Join(p.usbDir(), info.Bridge.Path), tty: info.ConsolePort}
	if info.Reader != nil {
		d.reader = filepath.Join(p.usbDir(), info.Reader.Path)
	}
	return d, nil
}

type linuxDevice struct {
	p      *linuxPlatform
	bridge string // sysfs dir of the CP2102N
	reader string // sysfs dir of the GL823K, "" if missing
	tty    string
}

// usbCtrlTransfer is struct usbdevfs_ctrltransfer from <linux/usbdevice_fs.h>.
// Go lays it out like C on both 32- and 64-bit targets.
type usbCtrlTransfer struct {
	RequestType uint8
	Request     uint8
	Value       uint16
	Index       uint16
	Length      uint16
	Timeout     uint32 // ms
	Data        unsafe.Pointer
}

// USBDEVFS_CONTROL = _IOWR('U', 0, struct usbdevfs_ctrltransfer)
var usbdevfsControl = uintptr(0xc0000000 | uintptr(unsafe.Sizeof(usbCtrlTransfer{}))<<16 | 'U'<<8 | 0)

func (d *linuxDevice) usbfsPath() (string, error) {
	bus, err1 := strconv.Atoi(readAttr(d.bridge, "busnum"))
	dev, err2 := strconv.Atoi(readAttr(d.bridge, "devnum"))
	if err1 != nil || err2 != nil {
		return "", fmt.Errorf("%w: %s is gone", ErrDisconnected, d.bridge)
	}
	return filepath.Join(d.p.devRoot, "bus", "usb", fmt.Sprintf("%03d", bus), fmt.Sprintf("%03d", dev)), nil
}

func (d *linuxDevice) control(ctx context.Context, req controlRequest, data []byte) (int, error) {
	path, err := d.usbfsPath()
	if err != nil {
		return 0, err
	}
	fd, err := unix.Open(path, unix.O_RDWR|unix.O_CLOEXEC, 0)
	if err != nil {
		switch {
		case errors.Is(err, unix.EACCES), errors.Is(err, unix.EPERM):
			return 0, fmt.Errorf("%w: opening %s (install the udev rule with \"sudo sdmux setup\", see docs/PLATFORMS.md): %v", ErrPermission, path, err)
		case errors.Is(err, unix.ENOENT), errors.Is(err, unix.ENODEV):
			return 0, fmt.Errorf("%w: %s", ErrDisconnected, path)
		}
		return 0, fmt.Errorf("sdmux: opening %s: %w", path, err)
	}
	defer unix.Close(fd)

	ct := usbCtrlTransfer{
		RequestType: req.RequestType, Request: req.Request, Value: req.Value, Index: req.Index,
		Length: req.Length, Timeout: 1000,
	}
	if req.Length > 0 {
		if len(data) < int(req.Length) {
			return 0, fmt.Errorf("sdmux: control buffer %d < wLength %d", len(data), req.Length)
		}
		ct.Data = unsafe.Pointer(&data[0])
	}
	r, _, errno := unix.Syscall(unix.SYS_IOCTL, uintptr(fd), usbdevfsControl, uintptr(unsafe.Pointer(&ct)))
	if errno != 0 {
		switch errno {
		case unix.ENODEV, unix.ENOENT, unix.ESHUTDOWN:
			return 0, fmt.Errorf("%w: %v", ErrDisconnected, errno)
		case unix.EPIPE:
			return 0, fmt.Errorf("sdmux: CP2102N rejected request (%s): %v", req, errno)
		}
		return 0, fmt.Errorf("sdmux: control transfer (%s): %w", req, errno)
	}
	return int(r), nil
}

func (d *linuxDevice) readLatch(ctx context.Context) (uint8, error) {
	return readLatchVia(ctx, d.control)
}

func (d *linuxDevice) writeLatch(ctx context.Context, mask, value uint8) error {
	_, err := d.control(ctx, writeLatchRequest(mask, value), nil)
	return err
}

func (d *linuxDevice) partNumber(ctx context.Context) (uint8, error) {
	return partNumberVia(ctx, d.control)
}

func (d *linuxDevice) firmware(ctx context.Context) ([3]byte, error) {
	return firmwareVia(ctx, d.control)
}

// blockDir returns the sysfs dir of the reader's disk ("/sys/.../block/sdb").
func (d *linuxDevice) blockDir() (string, error) {
	if d.reader == "" {
		return "", ErrNoReader
	}
	m, _ := filepath.Glob(filepath.Join(d.reader, "*:*", "host*", "target*", "*", "block", "*"))
	if len(m) == 0 {
		if _, err := os.Stat(d.reader); err != nil {
			return "", fmt.Errorf("%w: card reader is gone", ErrDisconnected)
		}
		return "", ErrNoMedia // usb-storage not bound yet, or no LUN
	}
	return m[0], nil
}

func (d *linuxDevice) media(ctx context.Context) (*Disk, error) {
	dir, err := d.blockDir()
	if err != nil {
		return nil, err
	}
	name := filepath.Base(dir)
	// Opening a removable SCSI disk makes the kernel re-check for media (one
	// TEST UNIT READY; O_NONBLOCK succeeds without media). Do it on every poll:
	// without udisks nothing else polls, and sysfs keeps the previous card's
	// size after the card leaves, so a non-zero size alone proves nothing.
	if fd, err := unix.Open(filepath.Join(d.p.devRoot, name), unix.O_RDONLY|unix.O_NONBLOCK|unix.O_CLOEXEC, 0); err == nil {
		unix.Close(fd)
	}
	sectors, _ := strconv.ParseInt(readAttr(dir, "size"), 10, 64)
	if sectors == 0 {
		return nil, ErrNoMedia
	}
	sector, _ := strconv.Atoi(readAttr(filepath.Join(dir, "queue"), "logical_block_size"))
	if sector <= 0 {
		sector = 512
	}
	// sysfs "size" is always in 512-byte units.
	return &Disk{Name: name, Path: filepath.Join(d.p.devRoot, name), Size: sectors * 512, SectorSize: sector}, nil
}

// mounts returns the mount points of the reader's disk (blk, its sysfs dir)
// and its partitions, matched by device number so /dev/disk/by-* sources are
// caught too.
func (d *linuxDevice) mounts(blk string) ([]string, error) {
	devs := map[string]bool{}
	name := filepath.Base(blk)
	if v := readAttr(blk, "dev"); v != "" {
		devs[v] = true
	}
	parts, _ := filepath.Glob(filepath.Join(blk, name+"*", "dev"))
	for _, pp := range parts {
		if v := readAttr(filepath.Dir(pp), "dev"); v != "" {
			devs[v] = true
		}
	}
	f, err := os.Open(filepath.Join(d.p.procRoot, "self", "mountinfo"))
	if err != nil {
		return nil, err
	}
	defer f.Close()
	var mps []string
	sc := bufio.NewScanner(f)
	for sc.Scan() {
		fields := strings.Fields(sc.Text())
		if len(fields) < 5 {
			continue
		}
		if devs[fields[2]] {
			mps = append(mps, unescapeMountinfo(fields[4]))
		}
	}
	return mps, sc.Err()
}

// unescapeMountinfo undoes the octal escapes (\040 for space) in mountinfo.
func unescapeMountinfo(s string) string {
	if !strings.Contains(s, `\`) {
		return s
	}
	var b strings.Builder
	for i := 0; i < len(s); i++ {
		if s[i] == '\\' && i+3 < len(s) {
			if v, err := strconv.ParseUint(s[i+1:i+4], 8, 8); err == nil {
				b.WriteByte(byte(v))
				i += 3
				continue
			}
		}
		b.WriteByte(s[i])
	}
	return b.String()
}

func (d *linuxDevice) openDisk(ctx context.Context, disk *Disk, unmount bool) (diskHandle, error) {
	// Re-resolve the disk through this board's reader instead of trusting the
	// name: if the reader re-enumerated, the old name may now belong to
	// another disk. ErrNoMedia makes the caller look the disk up again.
	blk, err := d.blockDir()
	if err != nil {
		return nil, err
	}
	if filepath.Base(blk) != disk.Name {
		return nil, fmt.Errorf("%w: the reader's disk is now %s, not %s", ErrNoMedia, filepath.Base(blk), disk.Name)
	}
	mps, err := d.mounts(blk)
	if err != nil {
		return nil, fmt.Errorf("sdmux: checking mounts: %w", err)
	}
	if len(mps) > 0 && !unmount {
		return nil, fmt.Errorf("%w: %s (set Unmount, or unmount them)", ErrMounted, strings.Join(mps, ", "))
	}
	// Innermost first: mountinfo lists /mnt before /mnt/boot.
	for i := len(mps) - 1; i >= 0; i-- {
		mp := mps[i]
		if err := unix.Unmount(mp, 0); err != nil {
			if errors.Is(err, unix.EPERM) {
				return nil, fmt.Errorf("%w: unmounting %s needs root", ErrPermission, mp)
			}
			return nil, fmt.Errorf("sdmux: unmounting %s: %w", mp, err)
		}
	}
	// O_EXCL on a block device claims it exclusively: it fails if anything
	// has it mounted or claimed, and keeps others from mounting it meanwhile.
	f, err := os.OpenFile(disk.Path, os.O_RDWR|syscall.O_EXCL|syscall.O_CLOEXEC, 0)
	if err != nil {
		switch {
		case errors.Is(err, unix.EACCES), errors.Is(err, unix.EPERM):
			return nil, fmt.Errorf("%w: opening %s (join the 'disk' group or run as root)", ErrPermission, disk.Path)
		case errors.Is(err, unix.EBUSY):
			return nil, fmt.Errorf("sdmux: %s is in use (mounted, or open by another program)", disk.Path)
		case errors.Is(err, unix.ENOMEDIUM), errors.Is(err, unix.ENXIO), errors.Is(err, unix.ENOENT):
			return nil, fmt.Errorf("%w: %v", ErrNoMedia, err)
		}
		return nil, err
	}
	// The node opened must be the reader's disk: a block device with the
	// device number sysfs gives for it.
	if err := d.checkDiskIdentity(f, blk); err != nil {
		f.Close()
		return nil, err
	}
	var size uint64
	if _, _, errno := unix.Syscall(unix.SYS_IOCTL, f.Fd(), unix.BLKGETSIZE64, uintptr(unsafe.Pointer(&size))); errno == 0 && int64(size) != disk.Size {
		f.Close()
		return nil, fmt.Errorf("sdmux: %s changed size (%d, expected %d); was the card swapped?", disk.Path, size, disk.Size)
	}
	return &linuxDisk{f: f, path: disk.Path, sector: disk.SectorSize}, nil
}

// checkDiskIdentity makes sure f is the block device described by the sysfs
// dir blk, so a device node that now belongs to another disk is never written.
func (d *linuxDevice) checkDiskIdentity(f *os.File, blk string) error {
	var st unix.Stat_t
	if err := unix.Fstat(int(f.Fd()), &st); err != nil {
		return fmt.Errorf("sdmux: checking %s: %w", f.Name(), err)
	}
	if st.Mode&unix.S_IFMT != unix.S_IFBLK {
		if d.p.regularDisks && st.Mode&unix.S_IFMT == unix.S_IFREG {
			return nil
		}
		return fmt.Errorf("sdmux: %s is not a block device; refusing to write it", f.Name())
	}
	want := readAttr(blk, "dev")
	got := fmt.Sprintf("%d:%d", unix.Major(uint64(st.Rdev)), unix.Minor(uint64(st.Rdev)))
	if want == "" || got != want {
		return fmt.Errorf("%w: %s is device %s, but the reader's disk is %q; was the board replugged?", ErrNoMedia, f.Name(), got, want)
	}
	return nil
}

type linuxDisk struct {
	f      *os.File
	path   string
	sector int
	direct *os.File // O_DIRECT read handle for verification

	// Write-behind: ranges handed to writeback but not yet waited for,
	// oldest first. See writeBehindLimit.
	inflight      []diskRange
	inflightBytes int64
	noWriteBehind bool // sync_file_range unsupported; plain buffered writes
}

type diskRange struct{ off, n int64 }

// writeBehindLimit bounds how much written data may wait in the page cache
// for the card. Without it, Linux buffers gigabytes (dirty_ratio of RAM), so
// WriteAt returns long before the card has the data: flash progress reaches
// 100% early and the final Sync takes minutes. 32 MiB is about a second at
// card speeds, and keeps enough queued that the card never idles.
const writeBehindLimit = 32 << 20

func (h *linuxDisk) WriteAt(p []byte, off int64) (int, error) {
	n, err := h.f.WriteAt(p, off)
	if n > 0 && err == nil {
		err = h.writeBehind(off, int64(n))
	}
	return n, err
}

// writeBehind starts writeback of the range just written, then waits for the
// oldest ranges until no more than writeBehindLimit is in flight. It does not
// make the data durable (no cache flush); Sync still does that at the end.
func (h *linuxDisk) writeBehind(off, n int64) error {
	if h.noWriteBehind {
		return nil
	}
	fd := int(h.f.Fd())
	if err := unix.SyncFileRange(fd, off, n, unix.SYNC_FILE_RANGE_WRITE); err != nil {
		if errors.Is(err, unix.ENOSYS) || errors.Is(err, unix.EINVAL) || errors.Is(err, unix.ESPIPE) {
			h.noWriteBehind = true // fall back to the final Sync alone
			h.inflight, h.inflightBytes = nil, 0
			return nil
		}
		return fmt.Errorf("sdmux: writing %s: %w", h.path, err)
	}
	h.inflight = append(h.inflight, diskRange{off, n})
	h.inflightBytes += n
	for h.inflightBytes > writeBehindLimit {
		r := h.inflight[0]
		h.inflight = h.inflight[1:]
		h.inflightBytes -= r.n
		const wait = unix.SYNC_FILE_RANGE_WAIT_BEFORE | unix.SYNC_FILE_RANGE_WRITE | unix.SYNC_FILE_RANGE_WAIT_AFTER
		if err := unix.SyncFileRange(fd, r.off, r.n, wait); err != nil {
			return fmt.Errorf("sdmux: writing %s: %w", h.path, err)
		}
	}
	return nil
}

// ReadAt reads through the O_DIRECT handle once DropCache has opened it, so
// verification reads the card, not the page cache.
func (h *linuxDisk) ReadAt(p []byte, off int64) (int, error) {
	if h.direct == nil {
		return h.f.ReadAt(p, off)
	}
	buf := alignedBuffer(len(p), 4096) // O_DIRECT: aligned buffer, sector-multiple size and offset
	n, err := h.direct.ReadAt(buf, off)
	copy(p, buf[:n])
	return n, err
}
func (h *linuxDisk) Sync() error { return h.f.Sync() }

// DropCache makes verification read the card: it opens an O_DIRECT handle,
// which bypasses the page cache. If O_DIRECT is refused, it falls back to
// evicting the cached pages (fadvise needs no privileges; after Sync every
// page is clean, so it drops them).
func (h *linuxDisk) DropCache() error {
	if err := h.f.Sync(); err != nil {
		return err
	}
	if h.direct == nil {
		if f, err := os.OpenFile(h.path, os.O_RDONLY|syscall.O_DIRECT|syscall.O_CLOEXEC, 0); err == nil {
			h.direct = f
			return nil
		}
	}
	_, _, _ = unix.Syscall(unix.SYS_IOCTL, h.f.Fd(), unix.BLKFLSBUF, 0)
	return unix.Fadvise(int(h.f.Fd()), 0, 0, unix.FADV_DONTNEED)
}

func (h *linuxDisk) Close(reread bool) error {
	if h.direct != nil {
		h.direct.Close()
	}
	if reread {
		_, _, _ = unix.Syscall(unix.SYS_IOCTL, h.f.Fd(), unix.BLKRRPART, 0)
	}
	return h.f.Close()
}

func (d *linuxDevice) openSerial(cfg ConsoleConfig) (serialPort, error) {
	if d.tty == "" {
		return nil, errors.New("sdmux: no serial port for this board (is the cp210x driver loaded?)")
	}
	return openUnixSerial(d.tty, cfg.baud())
}

func (d *linuxDevice) close() error { return nil }
