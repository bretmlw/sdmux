//go:build darwin

package sdmux

// Minimal IOKit and CoreFoundation bindings through purego (no cgo, so the
// package cross-compiles for macOS from any OS).
//
// UNVERIFIED: everything in this file is written from Apple's headers
// (IOKitLib.h, IOUSBLib.h, IOCFPlugIn.h, CFPlugInCOM.h) and has not been run
// on a Mac yet (the board's USB IDs and ports were only read with macOS's own
// tools). docs/BRINGUP.md has the checks. The vtable layout is
// double-checked at run time: after getting the device interface we ask it
// for its vendor ID and refuse to send requests unless it says 0x10c4.

import (
	"encoding/binary"
	"encoding/hex"
	"fmt"
	"strings"
	"sync"
	"time"
	"unsafe"

	"github.com/ebitengine/purego"
)

const (
	kCFStringEncodingUTF8         = 0x08000100
	kCFNumberSInt64Type           = 4
	kIORegistryIterateRecursively = 1

	kIOReturnSuccess          = 0
	kIOReturnNotOpen          = 0xe00002cd
	kIOReturnExclusiveAccess  = 0xe00002c5
	kIOReturnNoDevice         = 0xe00002c0
	kIOReturnNotResponding    = 0xe00002ed
	kIOReturnNotAttached      = 0xe00002d9
	kIOReturnOffline          = 0xe00002d7
	kIOReturnAborted          = 0xe00002eb
	kIOUSBPipeStalled         = 0xe000404f // USB.h
	kUSBHostReturnPipeStalled = 0xe0005000 // IOUSBHostFamilyDefinitions.h
)

// UUIDs from IOUSBLib.h / IOCFPlugIn.h.
const (
	uuidIOUSBDeviceUserClientTypeID = "9DC7B780-9EC0-11D4-A54F-000A27052861"
	uuidIOCFPlugInInterfaceID       = "C244E858-109C-11D4-91D4-0050E4C6426F"
	uuidIOUSBDeviceInterfaceID      = "5C8187D0-9EF3-11D4-8B45-000A27052861"
)

// Indexes into the COM vtables. Slot 0 is IUNKNOWN_C_GUTS' _reserved.
const (
	vtQueryInterface = 1
	vtRelease        = 3
	// IOUSBDeviceInterface (IOUSBDEVICE_FUNCS_100)
	vtUSBDeviceOpen    = 8
	vtUSBDeviceClose   = 9
	vtGetDeviceVendor  = 13
	vtGetDeviceProduct = 14
	vtGetLocationID    = 20
	vtDeviceRequest    = 26
)

var (
	iokitOnce sync.Once
	iokitErr  error

	cfStringCreateWithCString func(alloc uintptr, cstr string, encoding uint32) uintptr
	cfStringGetCString        func(str uintptr, buf *byte, size int64, encoding uint32) uint8
	cfGetTypeID               func(cf uintptr) uint64
	cfStringGetTypeID         func() uint64
	cfNumberGetTypeID         func() uint64
	cfBooleanGetTypeID        func() uint64
	cfNumberGetValue          func(num uintptr, theType int64, valuePtr *int64) uint8
	cfBooleanGetValue         func(b uintptr) uint8
	cfRelease                 func(cf uintptr)
	cfUUIDCreateFromString    func(alloc uintptr, str uintptr) uintptr

	ioServiceMatching                 func(name string) uintptr
	ioServiceGetMatchingServices      func(mainPort uint32, matching uintptr, existing *uint32) int32
	ioServiceGetMatchingService       func(mainPort uint32, matching uintptr) uint32
	ioIteratorNext                    func(it uint32) uint32
	ioObjectRelease                   func(obj uint32) int32
	ioRegistryEntryCreateCFProperty   func(entry uint32, key uintptr, alloc uintptr, options uint32) uintptr
	ioRegistryEntrySearchCFProperty   func(entry uint32, plane string, key uintptr, alloc uintptr, options uint32) uintptr
	ioBSDNameMatching                 func(mainPort uint32, options uint32, bsdName string) uintptr
	ioCreatePlugInInterfaceForService func(service uint32, pluginType uintptr, interfaceType uintptr, theInterface *uintptr, theScore *int32) int32
	ioDestroyPlugInInterface          func(iface uintptr) int32
)

func loadIOKit() error {
	iokitOnce.Do(func() {
		defer func() {
			if r := recover(); r != nil { // RegisterLibFunc panics on a missing symbol
				iokitErr = fmt.Errorf("sdmux: loading IOKit: %v", r)
			}
		}()
		cf, err := purego.Dlopen("/System/Library/Frameworks/CoreFoundation.framework/CoreFoundation", purego.RTLD_NOW|purego.RTLD_GLOBAL)
		if err != nil {
			iokitErr = fmt.Errorf("sdmux: loading CoreFoundation: %w", err)
			return
		}
		io, err := purego.Dlopen("/System/Library/Frameworks/IOKit.framework/IOKit", purego.RTLD_NOW|purego.RTLD_GLOBAL)
		if err != nil {
			iokitErr = fmt.Errorf("sdmux: loading IOKit: %w", err)
			return
		}
		purego.RegisterLibFunc(&cfStringCreateWithCString, cf, "CFStringCreateWithCString")
		purego.RegisterLibFunc(&cfStringGetCString, cf, "CFStringGetCString")
		purego.RegisterLibFunc(&cfGetTypeID, cf, "CFGetTypeID")
		purego.RegisterLibFunc(&cfStringGetTypeID, cf, "CFStringGetTypeID")
		purego.RegisterLibFunc(&cfNumberGetTypeID, cf, "CFNumberGetTypeID")
		purego.RegisterLibFunc(&cfBooleanGetTypeID, cf, "CFBooleanGetTypeID")
		purego.RegisterLibFunc(&cfNumberGetValue, cf, "CFNumberGetValue")
		purego.RegisterLibFunc(&cfBooleanGetValue, cf, "CFBooleanGetValue")
		purego.RegisterLibFunc(&cfRelease, cf, "CFRelease")
		purego.RegisterLibFunc(&cfUUIDCreateFromString, cf, "CFUUIDCreateFromString")

		purego.RegisterLibFunc(&ioServiceMatching, io, "IOServiceMatching")
		purego.RegisterLibFunc(&ioServiceGetMatchingServices, io, "IOServiceGetMatchingServices")
		purego.RegisterLibFunc(&ioServiceGetMatchingService, io, "IOServiceGetMatchingService")
		purego.RegisterLibFunc(&ioIteratorNext, io, "IOIteratorNext")
		purego.RegisterLibFunc(&ioObjectRelease, io, "IOObjectRelease")
		purego.RegisterLibFunc(&ioRegistryEntryCreateCFProperty, io, "IORegistryEntryCreateCFProperty")
		purego.RegisterLibFunc(&ioRegistryEntrySearchCFProperty, io, "IORegistryEntrySearchCFProperty")
		purego.RegisterLibFunc(&ioBSDNameMatching, io, "IOBSDNameMatching")
		purego.RegisterLibFunc(&ioCreatePlugInInterfaceForService, io, "IOCreatePlugInInterfaceForService")
		purego.RegisterLibFunc(&ioDestroyPlugInInterface, io, "IODestroyPlugInInterface")
	})
	return iokitErr
}

// cfstr makes a CFString; release it with cfRelease.
func cfstr(s string) uintptr { return cfStringCreateWithCString(0, s, kCFStringEncodingUTF8) }

// cfToGo converts a CFString, CFNumber or CFBoolean to string, int64 or bool.
func cfToGo(v uintptr) any {
	if v == 0 {
		return nil
	}
	switch cfGetTypeID(v) {
	case cfStringGetTypeID():
		buf := make([]byte, 1024)
		if cfStringGetCString(v, &buf[0], int64(len(buf)), kCFStringEncodingUTF8) == 0 {
			return nil
		}
		if i := strings.IndexByte(string(buf), 0); i >= 0 {
			buf = buf[:i]
		}
		return string(buf)
	case cfNumberGetTypeID():
		var n int64
		if cfNumberGetValue(v, kCFNumberSInt64Type, &n) == 0 {
			return nil
		}
		return n
	case cfBooleanGetTypeID():
		return cfBooleanGetValue(v) != 0
	}
	return nil
}

// regProp reads a property of a registry entry.
func regProp(entry uint32, key string) any {
	k := cfstr(key)
	defer cfRelease(k)
	v := ioRegistryEntryCreateCFProperty(entry, k, 0, 0)
	if v == 0 {
		return nil
	}
	defer cfRelease(v)
	return cfToGo(v)
}

// regSearch finds a property on the entry or any of its descendants in the
// IOService plane (depth first, parents before children).
func regSearch(entry uint32, key string) any {
	k := cfstr(key)
	defer cfRelease(k)
	v := ioRegistryEntrySearchCFProperty(entry, "IOService", k, 0, kIORegistryIterateRecursively)
	if v == 0 {
		return nil
	}
	defer cfRelease(v)
	return cfToGo(v)
}

func propString(v any) string {
	s, _ := v.(string)
	return s
}

func propInt(v any) int64 {
	n, _ := v.(int64)
	return n
}

// usbServices calls fn for every IOUSBHostDevice; fn must not keep svc
// beyond the call unless it returns true (then the caller owns it).
func usbServices(fn func(svc uint32) (keep bool)) error {
	if err := loadIOKit(); err != nil {
		return err
	}
	matching := ioServiceMatching("IOUSBHostDevice") // consumed by the call below
	var it uint32
	if kr := ioServiceGetMatchingServices(0, matching, &it); kr != kIOReturnSuccess {
		return fmt.Errorf("sdmux: IOServiceGetMatchingServices: %#x", uint32(kr))
	}
	defer ioObjectRelease(it)
	for {
		svc := ioIteratorNext(it)
		if svc == 0 {
			return nil
		}
		if !fn(svc) {
			ioObjectRelease(svc)
		}
	}
}

// findUSBService returns the IOUSBHostDevice at a locationID; release it
// with ioObjectRelease.
func findUSBService(loc uint32) (uint32, error) {
	var found uint32
	err := usbServices(func(svc uint32) bool {
		if found == 0 && uint32(propInt(regProp(svc, "locationID"))) == loc {
			found = svc
			return true
		}
		return false
	})
	if err != nil {
		return 0, err
	}
	if found == 0 {
		return 0, fmt.Errorf("%w: no USB device at location %#08x", ErrDisconnected, loc)
	}
	return found, nil
}

// uuidBytes parses a UUID into its 16 bytes as two little-endian words, the
// way a CFUUIDBytes passed by value lands in registers on both amd64 (SysV:
// two INTEGER eightbytes) and arm64 (AAPCS64: composite <= 16 bytes in two
// X registers).
func uuidBytes(s string) (lo, hi uintptr) {
	b, err := hex.DecodeString(strings.ReplaceAll(s, "-", ""))
	if err != nil || len(b) != 16 {
		panic("sdmux: bad UUID " + s)
	}
	return uintptr(binary.LittleEndian.Uint64(b[:8])), uintptr(binary.LittleEndian.Uint64(b[8:]))
}

func cfuuid(s string) uintptr {
	str := cfstr(s)
	if str == 0 {
		panic("sdmux: CFStringCreateWithCString failed")
	}
	defer cfRelease(str)
	u := cfUUIDCreateFromString(0, str)
	if u == 0 {
		panic("sdmux: CFUUIDCreateFromString failed for " + s)
	}
	return u
}

// cptr turns an address of C memory into an unsafe.Pointer without the
// direct uintptr conversion go vet warns about.
func cptr(p uintptr) unsafe.Pointer { return *(*unsafe.Pointer)(unsafe.Pointer(&p)) }

// vcall calls slot index of a COM-style interface (obj is the interface's
// "**vtable" handle) with obj as the first argument.
//
//go:uintptrescapes
func vcall(obj uintptr, index int, args ...uintptr) uint32 {
	vtbl := *(*uintptr)(cptr(obj))
	fn := *(*uintptr)(unsafe.Add(cptr(vtbl), index*int(unsafe.Sizeof(uintptr(0)))))
	all := append([]uintptr{obj}, args...)
	r1, _, _ := purego.SyscallN(fn, all...)
	return uint32(r1)
}

// iousbDevRequest is IOUSBDevRequest from IOUSBLib.h.
type iousbDevRequest struct {
	RequestType uint8
	Request     uint8
	Value       uint16
	Index       uint16
	Length      uint16
	Data        unsafe.Pointer
	LenDone     uint32
}

// usbDeviceInterface wraps an IOUSBDeviceInterface for one device.
type usbDeviceInterface struct {
	plugin uintptr
	dev    uintptr
}

func openUSBDeviceInterface(svc uint32) (*usbDeviceInterface, error) {
	userClient := cfuuid(uuidIOUSBDeviceUserClientTypeID)
	plugInIface := cfuuid(uuidIOCFPlugInInterfaceID)
	defer cfRelease(userClient)
	defer cfRelease(plugInIface)

	var plugin uintptr
	var score int32
	var kr int32
	for try := 0; try < 5; try++ { // can fail briefly right after enumeration
		kr = ioCreatePlugInInterfaceForService(svc, userClient, plugInIface, &plugin, &score)
		if kr == kIOReturnSuccess && plugin != 0 {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	if kr != kIOReturnSuccess || plugin == 0 {
		return nil, fmt.Errorf("sdmux: IOCreatePlugInInterfaceForService: %#x", uint32(kr))
	}
	lo, hi := uuidBytes(uuidIOUSBDeviceInterfaceID)
	dev := new(uintptr)
	if hr := vcall(plugin, vtQueryInterface, lo, hi, uintptr(unsafe.Pointer(dev))); hr != 0 || *dev == 0 {
		ioDestroyPlugInInterface(plugin)
		return nil, fmt.Errorf("sdmux: QueryInterface(IOUSBDeviceInterface): %#x", hr)
	}
	u := &usbDeviceInterface{plugin: plugin, dev: *dev}

	// Sanity check the vtable layout before sending anything.
	vid := new(uint16)
	if kr := vcall(u.dev, vtGetDeviceVendor, uintptr(unsafe.Pointer(vid))); kr != kIOReturnSuccess || *vid != VendorSiliconLabs {
		u.close()
		return nil, fmt.Errorf("sdmux: IOUSBDeviceInterface sanity check failed (kr %#x, vendor %#04x); not sending requests", kr, *vid)
	}
	return u, nil
}

func (u *usbDeviceInterface) request(req controlRequest, data []byte) (int, error) {
	if len(data) < int(req.Length) {
		return 0, fmt.Errorf("sdmux: control buffer %d < wLength %d", len(data), req.Length)
	}
	r := &iousbDevRequest{RequestType: req.RequestType, Request: req.Request, Value: req.Value, Index: req.Index, Length: req.Length}
	if req.Length > 0 {
		r.Data = unsafe.Pointer(&data[0])
	}
	kr := vcall(u.dev, vtDeviceRequest, uintptr(unsafe.Pointer(r)))
	if kr == kIOReturnAborted { // a documented transient result: retry once
		kr = vcall(u.dev, vtDeviceRequest, uintptr(unsafe.Pointer(r)))
	}
	if kr == kIOReturnNotOpen {
		// IOUSBLib.h: the device does not have to be open for DeviceRequest,
		// but some requests may need it. Try opening; if a driver holds the
		// device exclusively, report that rather than the retry's NotOpen.
		if okr := vcall(u.dev, vtUSBDeviceOpen); okr != kIOReturnSuccess {
			kr = okr
		} else {
			defer vcall(u.dev, vtUSBDeviceClose)
			kr = vcall(u.dev, vtDeviceRequest, uintptr(unsafe.Pointer(r)))
		}
	}
	switch kr {
	case kIOReturnSuccess:
		return int(r.LenDone), nil
	case kIOReturnNoDevice, kIOReturnNotResponding, kIOReturnNotAttached, kIOReturnOffline:
		return 0, fmt.Errorf("%w: IOKit %#x", ErrDisconnected, kr)
	case kIOReturnExclusiveAccess:
		return 0, fmt.Errorf("sdmux: CP2102N is held exclusively by another program (IOKit %#x)", kr)
	case kIOUSBPipeStalled, kUSBHostReturnPipeStalled:
		return 0, fmt.Errorf("sdmux: CP2102N rejected request (%s): IOKit %#x", req, kr)
	}
	return 0, fmt.Errorf("sdmux: DeviceRequest (%s): IOKit %#x", req, kr)
}

func (u *usbDeviceInterface) close() {
	if u.dev != 0 {
		vcall(u.dev, vtRelease)
		u.dev = 0
	}
	if u.plugin != 0 {
		ioDestroyPlugInInterface(u.plugin)
		u.plugin = 0
	}
}
