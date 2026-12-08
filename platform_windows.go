//go:build windows

package sdmux

import (
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"strings"
	"sync"
	"time"

	"golang.org/x/sys/windows"
	"golang.org/x/sys/windows/registry"
)

// winPlatform finds boards with SetupAPI, controls the card switch through
// Silicon Labs' CP210xRuntime.dll on the board's COM port, and writes the
// card through \\.\PhysicalDriveN after locking and dismounting its volumes.
//
// Windows does not let libusb send requests to a device another driver owns,
// so unlike Linux and macOS the GPIO path needs the Silicon Labs VCP driver
// and its runtime DLL (docs/PLATFORMS.md). UNVERIFIED on Windows; see
// docs/BRINGUP.md.
type winPlatform struct{}

func newNativePlatform() platform { return winPlatform{} }

func (winPlatform) name() string    { return "windows" }
func (winPlatform) lockDir() string { return defaultLockDir() }

// DEVPKEY_Device_Parent from devpkey.h.
var devpkeyParent = windows.DEVPROPKEY{
	FmtID: windows.DEVPROPGUID{Data1: 0x4340a6c5, Data2: 0x93fa, Data3: 0x4706, Data4: [8]byte{0x97, 0x2c, 0x7b, 0x64, 0x80, 0x08, 0xa5, 0xa7}},
	PID:   8,
}

// DEVPKEY_Device_BusReportedDeviceDesc: the device's own USB product string
// (SPDRP_DEVICEDESC is the driver INF's description).
var devpkeyBusReportedDesc = windows.DEVPROPKEY{
	FmtID: windows.DEVPROPGUID{Data1: 0x540b947e, Data2: 0x8b40, Data3: 0x45bc, Data4: [8]byte{0xa8, 0xa2, 0x6a, 0x0b, 0x89, 0x4c, 0xbd, 0xa2}},
	PID:   4,
}

// GUID_DEVINTERFACE_DISK from ntddstor.h.
var guidDevinterfaceDisk = windows.GUID{Data1: 0x53f56307, Data2: 0xb6bf, Data3: 0x11d0, Data4: [8]byte{0x94, 0xf2, 0x00, 0xa0, 0xc9, 0x1e, 0xfb, 0x8b}}

// devices calls fn for each present device of an enumerator ("USB", "USBSTOR").
func devices(enumerator string, fn func(set windows.DevInfo, data *windows.DevInfoData, id string)) error {
	set, err := windows.SetupDiGetClassDevsEx(nil, enumerator, 0, windows.DIGCF_PRESENT|windows.DIGCF_ALLCLASSES, 0, "")
	if err != nil {
		return fmt.Errorf("sdmux: SetupDiGetClassDevsEx(%s): %w", enumerator, err)
	}
	defer set.Close()
	for i := 0; ; i++ {
		data, err := set.EnumDeviceInfo(i)
		if errors.Is(err, windows.ERROR_NO_MORE_ITEMS) {
			return nil
		}
		if err != nil {
			continue
		}
		id, err := windows.SetupDiGetDeviceInstanceId(set, data)
		if err != nil {
			continue
		}
		fn(set, data, id)
	}
}

func regString(set windows.DevInfo, data *windows.DevInfoData, p windows.SPDRP) string {
	v, err := windows.SetupDiGetDeviceRegistryProperty(set, data, p)
	if err != nil {
		return ""
	}
	s, _ := v.(string)
	return s
}

func regStrings(set windows.DevInfo, data *windows.DevInfoData, p windows.SPDRP) []string {
	v, err := windows.SetupDiGetDeviceRegistryProperty(set, data, p)
	if err != nil {
		return nil
	}
	ss, _ := v.([]string)
	return ss
}

func devString(set windows.DevInfo, data *windows.DevInfoData, key *windows.DEVPROPKEY) string {
	v, err := windows.SetupDiGetDeviceProperty(set, data, key)
	if err != nil {
		return ""
	}
	s, _ := v.(string)
	return s
}

// parentID returns the device's parent instance ID, upper-cased like the
// node IDs: Windows compares instance IDs case-insensitively, and the
// parent property is not guaranteed to use the same case as the ID itself.
func parentID(set windows.DevInfo, data *windows.DevInfoData) string {
	return strings.ToUpper(devString(set, data, &devpkeyParent))
}

func (winPlatform) nodes(ctx context.Context) ([]usbNode, error) {
	var nodes []usbNode
	err := devices("USB", func(set windows.DevInfo, data *windows.DevInfoData, id string) {
		vid, pid, serial, ok := parseWindowsInstanceID(id)
		if !ok {
			return
		}
		n := usbNode{
			USBDevice: USBDevice{
				Path: id, VendorID: vid, ProductID: pid, Serial: serial,
				Manufacturer: regString(set, data, windows.SPDRP_MFG),
				Product:      devString(set, data, &devpkeyBusReportedDesc),
			},
			ID:       strings.ToUpper(id),
			ParentID: parentID(set, data),
		}
		if n.Product == "" {
			n.Product = regString(set, data, windows.SPDRP_DEVICEDESC)
		}
		// SPDRP_ADDRESS of a USB device is its port number on the parent hub.
		if v, err := windows.SetupDiGetDeviceRegistryProperty(set, data, windows.SPDRP_ADDRESS); err == nil {
			if a, ok := v.(uint32); ok {
				n.Port = int(a)
			}
		}
		for _, c := range regStrings(set, data, windows.SPDRP_COMPATIBLEIDS) {
			if strings.EqualFold(c, `USB\Class_09`) {
				n.IsHub = true
			}
		}
		if vid == VendorSiliconLabs {
			if k, err := windows.SetupDiOpenDevRegKey(set, data, windows.DICS_FLAG_GLOBAL, 0, windows.DIREG_DEV, windows.KEY_READ); err == nil {
				key := registry.Key(k)
				if s, _, err := key.GetStringValue("PortName"); err == nil {
					n.TTY = s
				}
				key.Close()
			}
		}
		nodes = append(nodes, n)
	})
	return nodes, err
}

func (winPlatform) open(ctx context.Context, info Info) (device, error) {
	d := &winDevice{com: info.ConsolePort}
	if info.Reader != nil {
		d.reader = info.Reader.Path
	}
	return d, nil
}

type winDevice struct {
	com    string // "COM5"
	reader string // PnP instance ID of the GL823K

	mu      sync.Mutex
	console *winSerial // open console, shared for GPIO requests
}

// withCOM runs fn with a handle to the board's COM port: the open console's
// if there is one (the port can only be opened once), else a temporary one.
func (d *winDevice) withCOM(fn func(h windows.Handle) error) error {
	d.mu.Lock()
	c := d.console
	d.mu.Unlock()
	if c != nil {
		if err := c.withHandle(fn); !errors.Is(err, ErrClosed) {
			return err
		}
	}
	if d.com == "" {
		return errors.New("sdmux: board has no COM port (is the Silicon Labs CP210x VCP driver installed?)")
	}
	h, err := openCOM(d.com)
	if err != nil {
		return err
	}
	defer windows.CloseHandle(h)
	return fn(h)
}

func openCOM(com string) (windows.Handle, error) {
	p, err := windows.UTF16PtrFromString(`\\.\` + com)
	if err != nil {
		return 0, err
	}
	h, err := windows.CreateFile(p, windows.GENERIC_READ|windows.GENERIC_WRITE, 0, nil, windows.OPEN_EXISTING, 0, 0)
	if err != nil {
		if errors.Is(err, windows.ERROR_ACCESS_DENIED) {
			return 0, fmt.Errorf("sdmux: %s is open in another program; close it (Windows allows one user of a COM port, and the card switch goes through it too)", com)
		}
		if errors.Is(err, windows.ERROR_FILE_NOT_FOUND) {
			return 0, fmt.Errorf("%w: %s", ErrDisconnected, com)
		}
		return 0, fmt.Errorf("sdmux: opening %s: %w", com, err)
	}
	return h, nil
}

func (d *winDevice) readLatch(ctx context.Context) (uint8, error) {
	var v uint8
	err := d.withCOM(func(h windows.Handle) (err error) {
		v, err = rtReadLatch(h)
		return
	})
	return v, err
}

func (d *winDevice) writeLatch(ctx context.Context, mask, value uint8) error {
	return d.withCOM(func(h windows.Handle) error { return rtWriteLatch(h, mask, value) })
}

func (d *winDevice) partNumber(ctx context.Context) (uint8, error) {
	var v uint8
	err := d.withCOM(func(h windows.Handle) (err error) {
		v, err = rtPartNumber(h)
		return
	})
	return v, err
}

func (d *winDevice) firmware(ctx context.Context) ([3]byte, error) {
	return [3]byte{}, ErrUnsupported
}

// Storage IOCTLs (winioctl.h).
const (
	ioctlStorageGetDeviceNumber = 0x2d1080
	ioctlStorageCheckVerify2    = 0x2d0800
	ioctlDiskGetLengthInfo      = 0x7405c
	ioctlDiskGetDriveGeometry   = 0x70000
	ioctlDiskUpdateProperties   = 0x70140
	ioctlVolumeGetDiskExtents   = 0x560000
	fsctlLockVolume             = 0x90018
	fsctlDismountVolume         = 0x90020
)

func ioctl(h windows.Handle, code uint32, in, out []byte) (uint32, error) {
	var inp, outp *byte
	if len(in) > 0 {
		inp = &in[0]
	}
	if len(out) > 0 {
		outp = &out[0]
	}
	var n uint32
	err := windows.DeviceIoControl(h, code, inp, uint32(len(in)), outp, uint32(len(out)), &n, nil)
	return n, err
}

// diskNumber finds the PhysicalDrive number of the reader's disk.
func (d *winDevice) diskNumber() (uint32, error) {
	if d.reader == "" {
		return 0, ErrNoReader
	}
	var diskID string
	err := devices("USBSTOR", func(set windows.DevInfo, data *windows.DevInfoData, id string) {
		if diskID == "" && strings.EqualFold(parentID(set, data), d.reader) {
			diskID = id
		}
	})
	if err != nil {
		return 0, err
	}
	if diskID == "" {
		return 0, ErrNoMedia // usbstor not started yet
	}
	paths, err := windows.CM_Get_Device_Interface_List(diskID, &guidDevinterfaceDisk, windows.CM_GET_DEVICE_INTERFACE_LIST_PRESENT)
	if err != nil || len(paths) == 0 || paths[0] == "" {
		return 0, ErrNoMedia
	}
	p, err := windows.UTF16PtrFromString(paths[0])
	if err != nil {
		return 0, err
	}
	h, err := windows.CreateFile(p, 0, windows.FILE_SHARE_READ|windows.FILE_SHARE_WRITE, nil, windows.OPEN_EXISTING, 0, 0)
	if err != nil {
		if isNotYet(err) {
			return 0, ErrNoMedia
		}
		return 0, fmt.Errorf("sdmux: opening disk interface: %w", err)
	}
	defer windows.CloseHandle(h)
	out := make([]byte, 12) // STORAGE_DEVICE_NUMBER
	if _, err := ioctl(h, ioctlStorageGetDeviceNumber, nil, out); err != nil {
		return 0, fmt.Errorf("sdmux: IOCTL_STORAGE_GET_DEVICE_NUMBER: %w", err)
	}
	return binary.LittleEndian.Uint32(out[4:]), nil
}

// Errors while the reader is starting the card or re-enumerating. After a
// media change CHECK_VERIFY reports ERROR_MEDIA_CHANGED or ERROR_IO_DEVICE
// before the media is usable (IOCTL_STORAGE_CHECK_VERIFY docs), so these
// mean "not yet", not failure.
var notYet = []windows.Errno{
	windows.ERROR_NOT_READY, windows.ERROR_MEDIA_CHANGED, windows.ERROR_IO_DEVICE,
	windows.ERROR_NO_MEDIA_IN_DRIVE, windows.ERROR_DEVICE_NOT_CONNECTED,
	windows.ERROR_FILE_NOT_FOUND, windows.ERROR_NO_SUCH_DEVICE,
}

func isNotYet(err error) bool {
	for _, e := range notYet {
		if errors.Is(err, e) {
			return true
		}
	}
	return false
}

func physicalDrive(n uint32) string { return fmt.Sprintf(`\\.\PhysicalDrive%d`, n) }

func openPath(path string, access, flags uint32) (windows.Handle, error) {
	p, err := windows.UTF16PtrFromString(path)
	if err != nil {
		return 0, err
	}
	return windows.CreateFile(p, access, windows.FILE_SHARE_READ|windows.FILE_SHARE_WRITE, nil, windows.OPEN_EXISTING, flags, 0)
}

func (d *winDevice) media(ctx context.Context) (*Disk, error) {
	n, err := d.diskNumber()
	if err != nil {
		return nil, err
	}
	path := physicalDrive(n)
	h, err := openPath(path, windows.GENERIC_READ, 0)
	readable := err == nil
	if !readable {
		// Without admin rights the disk can still be asked whether it has media.
		if h, err = openPath(path, 0, 0); err != nil {
			if isNotYet(err) {
				return nil, ErrNoMedia
			}
			return nil, fmt.Errorf("sdmux: opening %s: %w", path, err)
		}
	}
	defer windows.CloseHandle(h)
	if _, err := ioctl(h, ioctlStorageCheckVerify2, nil, nil); err != nil {
		if isNotYet(err) {
			return nil, ErrNoMedia
		}
		return nil, fmt.Errorf("sdmux: IOCTL_STORAGE_CHECK_VERIFY2 on %s: %w", path, err)
	}
	disk := &Disk{Name: fmt.Sprintf("PhysicalDrive%d", n), Path: path, SectorSize: 512}
	if readable {
		out := make([]byte, 8)
		if _, err := ioctl(h, ioctlDiskGetLengthInfo, nil, out); err == nil {
			disk.Size = int64(binary.LittleEndian.Uint64(out))
		}
		geo := make([]byte, 24) // DISK_GEOMETRY
		if _, err := ioctl(h, ioctlDiskGetDriveGeometry, nil, geo); err == nil {
			if bps := binary.LittleEndian.Uint32(geo[20:]); bps != 0 {
				disk.SectorSize = int(bps)
			}
		}
		if disk.Size == 0 {
			return nil, ErrNoMedia
		}
	}
	return disk, nil
}

func (d *winDevice) openDisk(ctx context.Context, disk *Disk, unmount bool) (diskHandle, error) {
	var n uint32
	if _, err := fmt.Sscanf(disk.Name, "PhysicalDrive%d", &n); err != nil {
		return nil, fmt.Errorf("sdmux: bad disk name %q", disk.Name)
	}
	vols, err := lockVolumesOnDisk(n)
	if err != nil {
		return nil, err
	}
	h, err := openPath(disk.Path, windows.GENERIC_READ|windows.GENERIC_WRITE, windows.FILE_FLAG_WRITE_THROUGH)
	if err != nil {
		closeHandles(vols)
		if errors.Is(err, windows.ERROR_ACCESS_DENIED) {
			return nil, fmt.Errorf("%w: opening %s (run as Administrator)", ErrPermission, disk.Path)
		}
		return nil, fmt.Errorf("sdmux: opening %s: %w", disk.Path, err)
	}
	out := make([]byte, 8)
	if _, err := ioctl(h, ioctlDiskGetLengthInfo, nil, out); err == nil && disk.Size > 0 {
		if got := int64(binary.LittleEndian.Uint64(out)); got != disk.Size {
			windows.CloseHandle(h)
			closeHandles(vols)
			return nil, fmt.Errorf("sdmux: %s changed size (%d, expected %d); was the card swapped?", disk.Path, got, disk.Size)
		}
	}
	w := &winDisk{path: disk.Path, h: h, vols: vols, sector: disk.SectorSize}
	if err := w.clearPartitionTable(); err != nil {
		w.Close(false)
		return nil, err
	}
	return w, nil
}

// clearPartitionTable zeroes the first MiB (MBR, GPT header and entries) and
// has Windows re-read the layout, so the card has no partitions and no
// volumes while the image is written. That closes two races: a volume that
// arrives after lockVolumesOnDisk looked, and Windows mounting the new
// partitions mid-write. Flash writes the image's first chunk (holding the new
// partition table) last.
func (w *winDisk) clearPartitionTable() error {
	zero := make([]byte, 1<<20)
	if _, err := w.WriteAt(zero, 0); err != nil {
		if errors.Is(err, windows.ERROR_ACCESS_DENIED) {
			return fmt.Errorf("sdmux: clearing the card's partition table: a volume on it is mounted and could not be locked (%w)", err)
		}
		return fmt.Errorf("sdmux: clearing the card's partition table: %w", err)
	}
	if err := windows.FlushFileBuffers(w.h); err != nil {
		return err
	}
	_, err := ioctl(w.h, ioctlDiskUpdateProperties, nil, nil)
	return err
}

// lockVolumesOnDisk locks and dismounts every volume on PhysicalDriveN and
// returns their handles, which must stay open until writing is done (closing
// them releases the locks). Windows refuses raw writes inside a mounted
// volume, and would otherwise keep writing to the card's FAT partition.
func lockVolumesOnDisk(n uint32) ([]windows.Handle, error) {
	buf := make([]uint16, windows.MAX_PATH+1)
	find, err := windows.FindFirstVolume(&buf[0], uint32(len(buf)))
	if err != nil {
		return nil, fmt.Errorf("sdmux: FindFirstVolume: %w", err)
	}
	defer windows.FindVolumeClose(find)
	var locked []windows.Handle
	for {
		name := strings.TrimSuffix(windows.UTF16ToString(buf), `\`)
		// GET_VOLUME_DISK_EXTENTS needs no access rights, so only the card's
		// own volumes are ever opened for writing.
		if q, err := openPath(name, 0, 0); err == nil {
			ours := volumeOnDisk(q, n)
			windows.CloseHandle(q)
			if ours {
				h, err := openPath(name, windows.GENERIC_READ|windows.GENERIC_WRITE, 0)
				if err == nil {
					if err = lockAndDismount(h); err != nil {
						windows.CloseHandle(h)
					}
				}
				if err != nil {
					closeHandles(locked)
					if errors.Is(err, windows.ERROR_ACCESS_DENIED) {
						return nil, fmt.Errorf("%w: locking volume %s on the card (run as Administrator)", ErrPermission, name)
					}
					return nil, fmt.Errorf("sdmux: locking volume %s on the card: %w (close programs using it)", name, err)
				}
				locked = append(locked, h)
			}
		}
		if err := windows.FindNextVolume(find, &buf[0], uint32(len(buf))); err != nil {
			if errors.Is(err, windows.ERROR_NO_MORE_FILES) {
				return locked, nil
			}
			closeHandles(locked)
			return nil, fmt.Errorf("sdmux: FindNextVolume: %w", err)
		}
	}
}

func volumeOnDisk(h windows.Handle, n uint32) bool {
	out := make([]byte, 8+24*16) // VOLUME_DISK_EXTENTS with room for 16 extents
	if _, err := ioctl(h, ioctlVolumeGetDiskExtents, nil, out); err != nil {
		return false
	}
	count := binary.LittleEndian.Uint32(out)
	for i := uint32(0); i < count && i < 16; i++ {
		if binary.LittleEndian.Uint32(out[8+24*i:]) == n {
			return true
		}
	}
	return false
}

func lockAndDismount(h windows.Handle) error {
	var err error
	for try := 0; try < 20; try++ {
		if _, err = ioctl(h, fsctlLockVolume, nil, nil); err == nil {
			break
		}
		time.Sleep(100 * time.Millisecond)
	}
	if err != nil {
		return err
	}
	_, err = ioctl(h, fsctlDismountVolume, nil, nil)
	return err
}

func closeHandles(hs []windows.Handle) {
	for _, h := range hs {
		windows.CloseHandle(h)
	}
}

type winDisk struct {
	path   string
	h      windows.Handle
	vh     windows.Handle // unbuffered read handle for verification
	vols   []windows.Handle
	sector int
}

func (w *winDisk) WriteAt(p []byte, off int64) (int, error) {
	ov := windows.Overlapped{Offset: uint32(off), OffsetHigh: uint32(off >> 32)}
	var n uint32
	err := windows.WriteFile(w.h, p, &n, &ov)
	if errors.Is(err, windows.ERROR_ACCESS_DENIED) {
		err = fmt.Errorf("a volume on the card was mounted during the write (%w)", err)
	}
	return int(n), err
}

func (w *winDisk) ReadAt(p []byte, off int64) (int, error) {
	h := w.h
	if w.vh != 0 {
		h = w.vh
	}
	// FILE_FLAG_NO_BUFFERING needs a sector-aligned buffer.
	buf := alignedBuffer(len(p), 4096)
	ov := windows.Overlapped{Offset: uint32(off), OffsetHigh: uint32(off >> 32)}
	var n uint32
	err := windows.ReadFile(h, buf, &n, &ov)
	copy(p, buf[:n])
	return int(n), err
}

func (w *winDisk) Sync() error { return windows.FlushFileBuffers(w.h) }

// DropCache opens a second, unbuffered handle so verification reads come from
// the card, not the cache.
func (w *winDisk) DropCache() error {
	if w.vh != 0 {
		return nil
	}
	h, err := openPath(w.path, windows.GENERIC_READ, windows.FILE_FLAG_NO_BUFFERING)
	if err != nil {
		return err
	}
	w.vh = h
	return nil
}

func (w *winDisk) Close(reread bool) error {
	if w.vh != 0 {
		windows.CloseHandle(w.vh)
	}
	closeHandles(w.vols) // releases the volume locks
	if reread {
		_, _ = ioctl(w.h, ioctlDiskUpdateProperties, nil, nil)
	}
	return windows.CloseHandle(w.h)
}

func (d *winDevice) openSerial(cfg ConsoleConfig) (serialPort, error) {
	if d.com == "" {
		return nil, errors.New("sdmux: board has no COM port (is the Silicon Labs CP210x VCP driver installed?)")
	}
	s, err := openWinSerial(d.com, cfg.baud())
	if err != nil {
		return nil, err
	}
	d.mu.Lock()
	d.console = s
	d.mu.Unlock()
	s.onClose = func() {
		d.mu.Lock()
		if d.console == s {
			d.console = nil
		}
		d.mu.Unlock()
	}
	return s, nil
}

func (d *winDevice) close() error { return nil }
