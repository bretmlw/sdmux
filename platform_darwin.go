//go:build darwin

package sdmux

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"regexp"
	"strconv"
	"strings"
	"syscall"
)

// darwinPlatform finds boards in the IOKit registry and sends the CP2102N's
// vendor requests through an IOUSBDeviceInterface. Device-level requests do
// not need the device opened exclusively, so the serial driver (Apple's or
// Silicon Labs') stays attached and the /dev/cu.* port keeps working.
// UNVERIFIED on a Mac; see docs/BRINGUP.md.
type darwinPlatform struct{}

func newNativePlatform() platform { return darwinPlatform{} }

func (darwinPlatform) name() string    { return "darwin" }
func (darwinPlatform) lockDir() string { return defaultLockDir() }

func locString(loc uint32) string { return fmt.Sprintf("0x%08x", loc) }

func parseLoc(s string) (uint32, error) {
	v, err := strconv.ParseUint(strings.TrimPrefix(s, "0x"), 16, 32)
	return uint32(v), err
}

func (darwinPlatform) nodes(ctx context.Context) ([]usbNode, error) {
	var nodes []usbNode
	err := usbServices(func(svc uint32) bool {
		loc := uint32(propInt(regProp(svc, "locationID")))
		parent, port := darwinParent(loc)
		n := usbNode{
			USBDevice: USBDevice{
				Path:         locString(loc),
				VendorID:     uint16(propInt(regProp(svc, "idVendor"))),
				ProductID:    uint16(propInt(regProp(svc, "idProduct"))),
				Manufacturer: firstString(regProp(svc, "USB Vendor Name"), regProp(svc, "kUSBVendorString")),
				Product:      firstString(regProp(svc, "USB Product Name"), regProp(svc, "kUSBProductString")),
				Serial:       firstString(regProp(svc, "USB Serial Number"), regProp(svc, "kUSBSerialNumberString")),
				Port:         port,
			},
			ID:    locString(loc),
			IsHub: propInt(regProp(svc, "bDeviceClass")) == 9,
		}
		if parent != 0 {
			n.ParentID = locString(parent)
		}
		if n.VendorID == VendorSiliconLabs {
			n.TTY = propString(regSearch(svc, "IOCalloutDevice"))
		}
		nodes = append(nodes, n)
		return false
	})
	return nodes, err
}

func firstString(vs ...any) string {
	for _, v := range vs {
		if s := propString(v); s != "" {
			return s
		}
	}
	return ""
}

func (darwinPlatform) open(ctx context.Context, info Info) (device, error) {
	bridge, err := parseLoc(info.Bridge.Path)
	if err != nil {
		return nil, err
	}
	d := &darwinDevice{bridge: bridge, tty: info.ConsolePort}
	if info.Reader != nil {
		r, err := parseLoc(info.Reader.Path)
		if err != nil {
			return nil, err
		}
		d.reader, d.hasReader = r, true
	}
	return d, nil
}

type darwinDevice struct {
	bridge    uint32
	reader    uint32
	hasReader bool
	tty       string
}

func (d *darwinDevice) control(ctx context.Context, req controlRequest, data []byte) (int, error) {
	svc, err := findUSBService(d.bridge)
	if err != nil {
		return 0, err
	}
	defer ioObjectRelease(svc)
	u, err := openUSBDeviceInterface(svc)
	if err != nil {
		return 0, err
	}
	defer u.close()
	return u.request(req, data)
}

func (d *darwinDevice) readLatch(ctx context.Context) (uint8, error) {
	return readLatchVia(ctx, d.control)
}

func (d *darwinDevice) writeLatch(ctx context.Context, mask, value uint8) error {
	_, err := d.control(ctx, writeLatchRequest(mask, value), nil)
	return err
}

func (d *darwinDevice) partNumber(ctx context.Context) (uint8, error) {
	return partNumberVia(ctx, d.control)
}

func (d *darwinDevice) firmware(ctx context.Context) ([3]byte, error) {
	return firmwareVia(ctx, d.control)
}

var wholeDisk = regexp.MustCompile(`^disk[0-9]+`)

func (d *darwinDevice) media(ctx context.Context) (*Disk, error) {
	if !d.hasReader {
		return nil, ErrNoReader
	}
	svc, err := findUSBService(d.reader)
	if err != nil {
		return nil, err
	}
	defer ioObjectRelease(svc)
	// The whole-disk IOMedia (diskN) only exists while a card is present; its
	// partitions (diskNsM) are its children, so the depth-first search finds
	// the whole disk first. Take the diskN prefix anyway, to be safe.
	name := wholeDisk.FindString(propString(regSearch(svc, "BSD Name")))
	if name == "" {
		return nil, ErrNoMedia
	}
	media := ioServiceGetMatchingService(0, ioBSDNameMatching(0, 0, name))
	if media == 0 {
		return nil, ErrNoMedia
	}
	defer ioObjectRelease(media)
	size := propInt(regProp(media, "Size"))
	if size <= 0 {
		return nil, ErrNoMedia
	}
	sector := int(propInt(regProp(media, "Preferred Block Size")))
	if sector <= 0 {
		sector = 512
	}
	return &Disk{Name: name, Path: "/dev/r" + name, Size: size, SectorSize: sector}, nil
}

// DKIOCSYNCHRONIZECACHE = _IO('d', 22) from <sys/disk.h>.
const dkiocSynchronizeCache = 0x20006416

func (d *darwinDevice) openDisk(ctx context.Context, disk *Disk, unmount bool) (diskHandle, error) {
	// Always unmount: macOS mounts the card's FAT partition as soon as it
	// appears, and a raw write to a mounted disk fails with EBUSY.
	whole := "/dev/" + disk.Name
	out, err := exec.CommandContext(ctx, "/usr/sbin/diskutil", "unmountDisk", whole).CombinedOutput()
	if err != nil {
		if !unmount {
			return nil, fmt.Errorf("%w: diskutil unmountDisk %s: %s (set Unmount to force)", ErrMounted, whole, strings.TrimSpace(string(out)))
		}
		if out, err := exec.CommandContext(ctx, "/usr/sbin/diskutil", "unmountDisk", "force", whole).CombinedOutput(); err != nil {
			return nil, fmt.Errorf("sdmux: diskutil unmountDisk force %s: %s", whole, strings.TrimSpace(string(out)))
		}
	}
	f, err := os.OpenFile(disk.Path, os.O_RDWR, 0)
	if err != nil {
		switch {
		case errors.Is(err, syscall.EACCES), errors.Is(err, syscall.EPERM):
			return nil, fmt.Errorf("%w: opening %s (run with sudo)", ErrPermission, disk.Path)
		case errors.Is(err, syscall.EBUSY):
			return nil, fmt.Errorf("sdmux: %s is busy (still mounted, or open in another program)", disk.Path)
		}
		return nil, err
	}
	return &darwinDisk{f: f}, nil
}

// darwinDisk is a raw (/dev/rdiskN) disk: no OS cache, I/O in whole sectors.
type darwinDisk struct{ f *os.File }

func (h *darwinDisk) WriteAt(p []byte, off int64) (int, error) { return h.f.WriteAt(p, off) }
func (h *darwinDisk) ReadAt(p []byte, off int64) (int, error)  { return h.f.ReadAt(p, off) }

// Sync asks the card reader to flush its write cache. Raw devices have no
// OS cache, and F_FULLFSYNC (what os.File.Sync uses) is not meant for them.
func (h *darwinDisk) Sync() error {
	_, _, errno := syscall.Syscall(syscall.SYS_IOCTL, h.f.Fd(), dkiocSynchronizeCache, 0)
	if errno != 0 && errno != syscall.ENOTTY && errno != syscall.ENOTSUP && errno != syscall.EINVAL {
		return errno
	}
	return nil
}

func (h *darwinDisk) DropCache() error        { return nil }
func (h *darwinDisk) Close(reread bool) error { return h.f.Close() }

func (d *darwinDevice) openSerial(cfg ConsoleConfig) (serialPort, error) {
	if d.tty == "" {
		return nil, errors.New("sdmux: no serial port for this board (is a CP210x driver installed?)")
	}
	return openUnixSerial(d.tty, cfg.baud())
}

func (d *darwinDevice) close() error { return nil }
