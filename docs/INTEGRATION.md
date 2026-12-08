# Integrating sdmux into another Go program

For anyone building Remote microSD & UART support into their own test setup (see [RELEASES.md](RELEASES.md) for versioning). It covers the API, the order things have to happen in, what can go wrong, and how to test without hardware. `go doc -all github.com/bretmlw/sdmux` has the full reference; the CLI in `cmd/sdmux` is a complete working user of the library.

## Getting the module

```bash
go get github.com/bretmlw/sdmux@v0.2.0
```

Pin an exact release in `go.mod` (Go's checksum database then guarantees you get the same source every time), and log the version with each run (RELEASES.md). It needs Go 1.26+ (its `golang.org/x/sys` and `x/term` versions do). Dependencies: `golang.org/x/sys`, `github.com/ebitengine/purego` (macOS only), `github.com/ulikunitz/xz` and `github.com/klauspost/compress` (image decompression). No cgo.

## The model

| Type | What it is |
|---|---|
| `System` | Where boards come from: `sdmux.Native()` for real hardware, `sdmux.Simulator(dir)` for tests. Take a `*System` as a dependency so tests can pass the simulator. |
| `Info` | A connected board: `Serial` (its stable ID), `ConsolePort`, the USB devices, `Complete()` (reader found), `Warnings`. From `System.List`. |
| `Board` | An open board, from `System.Open(ctx, serial)`. Safe for concurrent use. |
| `Route` | `RouteTarget` (power-on default) or `RouteReader`. |
| `Disk` | The card as the OS sees it through the board's reader. Never chosen by the caller: `Flash` only writes the disk it found behind this board's own reader. |
| `Image` | An image to flash, from `OpenImage(path)` or `NewImage(reader, size)`; decompresses gzip/xz/zstd/bzip2 by content. |
| `Console` | The target's serial port: `io.ReadWriteCloser` plus `SetReadDeadline`. |

Identify boards by `Info.Serial` (the CP2102N's factory serial, unique per board, stable across ports and reboots). Do not store `ConsolePort`, `/dev/sdX` or USB paths: they change when the board is replugged. Compare serials case-insensitively (Windows upper-cases them).

## Opening a board

```go
sys := sdmux.Native()
boards, err := sys.List(ctx)          // all boards, including incomplete ones
b, err := sys.Open(ctx, serial)       // "" = the only board (ErrAmbiguous if several)
defer b.Close()
```

`Open` does no I/O to the board; failures show up on the first operation. `Board.Close` does not close an open `Console`.

## The flash-and-boot cycle

Power control is outside this package (use your own smart plug, PoE switch or relay). The order matters:

```go
// 1. Keep the board for this session; other processes then get ErrBusy.
if err := b.Lock(ctx); err != nil { ... }
defer b.Unlock()

// 2. Power the target off. Switching the card away from a running target
//    pulls its root filesystem out from under it.
power.Off(target)

// 3. Flash. This switches to the reader, waits for the card, writes,
//    flushes, optionally verifies, and switches back to the target before
//    releasing the disk.
img, err := sdmux.OpenImage(path)
defer img.Close()
res, err := b.Flash(ctx, img, sdmux.FlashOptions{
    Verify:         true,
    SwitchToTarget: true,
    Progress:       func(p sdmux.Progress) { log.Printf("%s %d/%d", p.Phase, p.Bytes, p.Total) },
})

// 4. Open the console before powering on, so the first boot lines are caught.
con, err := b.OpenConsole(sdmux.ConsoleConfig{Baud: 115200})
defer con.Close()

// 5. Power the target on and read the console.
power.On(target)
```

Notes:

- `SwitchToTarget: true` is almost always what you want. After a failed flash the card stays on the reader regardless, so a half-written card is not booted by accident.
- Flash holds the board lock for its whole duration, whether or not you called `Lock`. Within the process, other changes to the same `Board` (`SetRoute`, `SetPins`, `Unlock`, `Close`) wait until it finishes; cancel the flash's context to stop it sooner.
- Flash checks the CP210x part number first and refuses anything but a CP2102N QFN28, on top of the topology check that found the board.
- It zeroes the first MiB of the card just before its first write, and writes the image's first chunk (its partition table) last. An interrupted flash leaves a card with no partition table, which nothing will mount or boot. A flash that is cancelled before writing, or fails on the image's first chunk (an empty, unreadable or oversized image), leaves the card unchanged.
- The image must end cleanly. A compressed image that is cut off or corrupt, a source that returns an error, and a raw image that is not exactly `Image.Size` bytes long (when the size is known: a regular file, or the `size` passed to `NewImage`) all fail with `ErrBadImage` rather than being written as far as they went. The card is then in the interrupted state above, and stays on the reader. One case can't be detected: a file made of several compressed streams joined end to end (multi-member gzip, multi-frame zstd), cut exactly between two of them.
- Verification reads the whole image back, roughly doubling the time. The card's own write is the usual failure point, so it is worth it in CI.
- `FlashResult.SHA256` is the hash of the uncompressed image; log it to tie a test run to an image.

### Getting files off the card after a test

Power the target off, `SetRoute(ctx, RouteReader)`, `WaitForMedia(ctx, 0)`, then mount or read `Disk.Path` with your own tooling (mounting is OS-specific and needs privileges, so this package does not do it). Switch back with `SetRoute(ctx, RouteTarget)` when done.

## Reading the console

```go
con.SetReadDeadline(time.Now().Add(2 * time.Minute))
buf := make([]byte, 4096)
for {
    n, err := con.Read(buf)
    log.Write(buf[:n])
    if errors.Is(err, os.ErrDeadlineExceeded) { /* boot timed out */ }
    if err != nil { break }
}
```

- `Close` from another goroutine unblocks a pending `Read`, which then returns `sdmux.ErrClosed`.
- Only one `Console` per board at a time; the port is opened exclusively on every OS.
- On Windows the card switch goes through the COM port too. Keep using the same `Board` that opened the `Console` and it shares the handle. A separate process cannot switch the card while the console is open there.
- If the board is unplugged, `Read` returns an OS error. Re-`List` and re-`Open`.

## Errors

All errors can be tested with `errors.Is`; most are wrapped with detail meant for a human, including a hint on how to fix it.

| Error | Meaning | What to do |
|---|---|---|
| `ErrNotFound` | No board, or none with that serial | Check cabling; `List` again |
| `ErrAmbiguous` | `Open("")` with several boards | Pass a serial |
| `ErrNoReader` | Board found but its card reader is not | Board fault or USB issue; `sdmux doctor` |
| `ErrNoMedia` | Reader has no card | From `WaitForMedia`, the message says why (card on target, socket empty, or the OS never showed a disk) |
| `ErrBusy` | Another process holds the board lock | Wait (`Lock(ctx)` retries), or fail the job |
| `ErrPermission` | OS refused | Message names the fix (udev rule, group, sudo, Administrator) |
| `ErrMounted` | Card partitions mounted (Linux, macOS without force) | Set `FlashOptions.Unmount`, or unmount |
| `ErrImageTooLarge` | Image bigger than the card | If found mid-write (compressed image), the card is partly written |
| `ErrBadImage` | The image could not be read to a clean end: a truncated or corrupt compressed image, a source that failed part-way, a raw image shorter or longer than its declared size, or an empty one | Fetch the image again. The card is on the reader, with no partition table (or unchanged, if it failed on the first chunk) |
| `ErrVerifyFailed` | Read-back mismatch | Bad card or reader; message has the offset |
| `ErrRouteMismatch` | SD_SW did not read back as written | Hardware fault or wrong board |
| `ErrDisconnected` | Board went away mid-operation | Re-`List` and re-`Open` |
| `ErrUnsupported` | Not possible on this OS, or `CP210xRuntime.dll` missing on Windows | Message says which |

`context` cancellation is honoured everywhere that waits or copies; a cancelled flash returns `context.Canceled` and leaves the card on the reader. `WaitForMedia` (and the wait inside `Flash`) returns `ErrNoMedia` only when its own timeout passes; if the caller's context is cancelled or reaches its deadline first, the error is the context's.

## Concurrency and processes

- `Board` methods are safe from several goroutines; USB requests are serialised per `Board`, and changes (`SetRoute`, `SetPins`, `Flash`) never interleave: a `SetRoute` from one goroutine waits for a `Flash` in another.
- The inter-process lock is an OS file lock in `/tmp/sdmux-locks` (Linux, macOS) or `%ProgramData%\sdmux\locks` (Windows), released automatically if the process dies. While another process holds it, `SetRoute`, `SetPins` and `Flash` fail with `ErrBusy`. Because `/tmp` is open to every local user and `sdmux` often runs as root, the lock directory must belong to root or to the caller, or be sticky and world-writable (mode 1777, which is how `sdmux` creates it, so every user can lock boards). A lock directory or lock file that is a symbolic link, and a lock file that is a hard link or not a regular file, are refused with an error naming the path to remove. Read-only calls (`Status`, `Route`, `Pins`, `Media`) and `OpenConsole` do not take the lock.
- Two `Board` values for the same serial in one process also exclude each other through the lock.

## Hot-plug

There is no event API. Poll `List` (it only reads OS device tables, so it is cheap) and diff by `Serial`. After a replug the console port and disk name usually change; `Open` again.

## Status and diagnostics

- `Status` returns the route, card-detect, raw pins, and the reader's disk if visible. Use it for a dashboard.
- `PartNumber` should be `PartCP2102NQFN28` (0x20). Anything else means a wrong device or a bad board.
- `Info.Warnings` lists topology surprises; log them.
- `System.PartialBoards` finds WCH hubs with no CP2102N, which `List` cannot show because a board is identified by its CP2102N. `System.USBDevices` lists everything the OS sees. An unrelated hub built on a WCH chip also appears in `PartialBoards`, so show it as a hint, not a fault.
- `sdmux doctor` runs the read-only checks and prints the results; ask users for its output in bug reports. `sdmux doctor --switch` adds a switch test, which cuts the target's card power.
- `LinuxUdevRules` returns the udev rule if your own installer needs it; `sudo sdmux setup` installs it.

## Testing with the simulator

```go
sim, err := sdmux.NewSim(t.TempDir())
sim.Reset(sdmux.SimBoard{Serial: "BENCH1", CardSize: 256 << 20, MediaDelay: 10 * time.Millisecond})
sys := sim.System()   // pass this wherever production code takes Native()

b, _ := sys.Open(ctx, "BENCH1")
res, err := b.Flash(ctx, img, sdmux.FlashOptions{SwitchToTarget: true})
data, _ := os.ReadFile(sim.CardPath("BENCH1"))   // what was written

sim.SetCard("BENCH1", false)                      // pull the card out
```

The simulator follows the board's behaviour: power-on route is the target, the disk appears only after the card-power delay plus `MediaDelay`, writes fail if the card is switched away mid-write, card-detect follows `SetCard`, the lock works across processes, and the console is a fake shell that prints a banner and echoes input. State lives in the directory, so a test and the CLI (`sdmux --sim DIR ...`) can share one simulation. `SimBoard.NoReader` simulates a board whose reader failed.

Keep `MediaDelay` small in tests; the default (1.5 s) is realistic for interactive use.

## Things to know before relying on it

- [BRINGUP.md](BRINGUP.md) lists what has been checked on a real board and what hasn't. The Linux backend has been run on hardware (discovery, switching, flashing with verify, the console). Card-detect with an empty socket hasn't been checked, and the macOS and Windows backends haven't been run on hardware: treat them as untested.
- CP2102N GPIO.4 is wired to the GL823K's GPIO pin, but the GL823K drives that pin low itself, so it carries nothing useful. Leave it alone.
- The TX/RX LEDs only work after the CP2102N's configuration (reprogrammable over USB) is set for its TXT/RXT functions. That is a one-off step with Silicon Labs' tools and is not done by this package.
