# sdmux

Host software for the **Remote microSD & UART** board: a Go library and a command-line tool that let one computer reflash, boot and watch another, with no hands on the card.

The board plugs into a target computer's microSD slot (a Raspberry Pi, for example) and holds the real card in its own socket. One USB-C cable connects it to a **host**. From the host, `sdmux` can:

- **switch the card** between the target and a USB card reader on the board;
- **flash an image** onto the card (raw, `.gz`, `.xz`, `.zst` or `.bz2`), optionally read it back to verify it, then hand the card back to the target;
- **open the target's serial console**, wired from the target's UART pins to the board's 3-pin header.

It runs on Linux, macOS and Windows as a single static binary, with no cgo and no drivers beyond the standard ones.

> **About the hardware:** the board's design files are not published yet. This repository is the software only. [docs/HARDWARE.md](docs/HARDWARE.md) describes exactly what the software expects from the board.

## Contents

- [Before you use the board: read this](#before-you-use-the-board-read-this)
- [Install](#install)
- [Set up the host](#set-up-the-host)
- [Wiring the board](#wiring-the-board)
- [Quick start](#quick-start)
- [Commands](#commands)
- [Scripting and automation](#scripting-and-automation)
- [Trying it without hardware](#trying-it-without-hardware)
- [Using the Go library](#using-the-go-library)
- [What's been tested](#whats-been-tested)
- [Troubleshooting](#troubleshooting)
- [Documentation](#documentation)
- [Building and releasing](#building-and-releasing)
- [Licence](#licence)

## Before you use the board: read this

These rules protect your card, your target and your data. `sdmux` can't enforce them for you, because the board can't tell whether the target is powered.

> [!WARNING]
> **Power the target off before switching the card to the reader.**
> `sdmux reader`, `sdmux flash` and `sdmux doctor --switch` cut the target's card power immediately. A running target loses its root filesystem mid-write, which can corrupt the card.

> [!WARNING]
> **Switch the card back to the target before powering the target on.**
> `sdmux flash` does this for you unless you pass `--stay`. Switching to the target while it's running doesn't make it re-read the card: power-cycle it afterwards.

> [!CAUTION]
> **Flashing erases the card completely.**
> `sdmux` only ever writes to the disk behind the board's own card reader, and asks for confirmation unless you pass `-y`. Still, double-check the board serial (`-b`) when several boards are connected.

> [!IMPORTANT]
> **Keep the board's USB port powered while the target runs.**
> The switch that connects the card to the target runs on the host's USB power. If the host shuts down, sleeps with USB power off, or the cable is pulled, the target loses its card. Use a port that stays powered (or a self-powered hub), and don't let the host suspend its USB ports.

Also good to know:

- **Power-up, a USB reset and a host reboot always return the card to the target.** A crashed or rebooting host never leaves the target without its card.
- **The console is 3.3 V only.** Connect it to 3.3 V UART pins, never to RS-232 or 5 V signals. Either side can be unpowered safely: the board's series resistors limit the current.
- **The plug is part of the board** in this revision. Support the board so it doesn't lever on the target's card slot.
- **The card is power-cycled every time it changes sides,** so it always starts clean, including UHS cards running at 1.8 V.

## Install

### Download a release (recommended)

Every [release](https://github.com/bretmlw/sdmux/releases) has a binary for each platform, a `SHA256SUMS` file and the source.

| Host | File |
|---|---|
| Linux, 64-bit Intel/AMD | `sdmux-linux-amd64` |
| Linux, 64-bit ARM (Raspberry Pi 4/5, most SBCs) | `sdmux-linux-arm64` |
| Linux, 32-bit ARM | `sdmux-linux-arm` |
| Linux, RISC-V | `sdmux-linux-riscv64` |
| macOS, Apple silicon / Intel | `sdmux-darwin-arm64` / `sdmux-darwin-amd64` |
| Windows, 64-bit Intel/AMD / ARM | `sdmux-windows-amd64.exe` / `sdmux-windows-arm64.exe` |

On Linux, for example:

```bash
VERSION=v0.2.0
curl -fLO https://github.com/bretmlw/sdmux/releases/download/$VERSION/sdmux-linux-arm64
curl -fLO https://github.com/bretmlw/sdmux/releases/download/$VERSION/SHA256SUMS
sha256sum -c --ignore-missing SHA256SUMS
chmod +x sdmux-linux-arm64
sudo mv sdmux-linux-arm64 /usr/local/bin/sdmux
sdmux version
```

On macOS, use `shasum -a 256 -c --ignore-missing SHA256SUMS`. If macOS refuses to run a downloaded binary, run `xattr -d com.apple.quarantine sdmux` once.

### Install with Go

With Go 1.26 or newer:

```bash
go install github.com/bretmlw/sdmux/cmd/sdmux@latest
```

### Build from source

```bash
git clone https://github.com/bretmlw/sdmux
cd sdmux
go build -o sdmux ./cmd/sdmux
```

## Set up the host

### Linux

The kernel's standard `cp210x` and `usb-storage` drivers are all it needs. It works headless, with no desktop, `udisks` or GPIO library.

1. **Install the udev rule,** so switching works without root and USB autosuspend stays off for the board:
   ```bash
   sudo sdmux setup
   ```
   This writes `/etc/udev/rules.d/60-sdmux.rules`, reloads udev, and prints the group commands for your system (for example `usermod -aG plugdev,dialout $USER`). Run those, then log in again.
2. **Flashing needs root,** or membership of the `disk` group, because it writes `/dev/sdX` directly. On a dedicated bench host, run `sudo sdmux flash …`.
3. **Turn off desktop auto-mounting** if the host runs a desktop. Otherwise it mounts the card every time it appears on the reader, and `flash` refuses to write to a mounted card. On GNOME:
   ```bash
   gsettings set org.gnome.desktop.media-handling automount false
   ```

| Operation | Needs |
|---|---|
| `list` | nothing |
| `status`, `reader`, `target`, `doctor`, `gpio` | the udev rule (or root) |
| `console` | the `dialout` group (`uucp` on Arch) |
| `flash` | root or the `disk` group; root for `--unmount` |

### macOS

Nothing to install: macOS 11 and later include a CP210x driver.

- Switching and status need no privileges.
- Flashing needs `sudo`.
- macOS may say "The disk you attached was not readable" when a card with Linux partitions appears on the reader. That's harmless: click **Ignore**.

### Windows

1. **Driver:** the Silicon Labs CP210x driver normally installs itself through Windows Update when the board is first plugged in. If the board appears without a COM port, install the "CP210x Universal Windows Driver" from Silicon Labs.
2. **`CP210xRuntime.dll`:** switching the card needs this Silicon Labs library next to `sdmux.exe`, matching its architecture. It comes with Silicon Labs' CP210x software (see AN978). It can't be bundled here. Listing boards and the console work without it.
3. **Flashing needs an Administrator prompt.**
4. **One program at a time:** while another program (PuTTY, for example) has the board's COM port open, switching fails with a message saying so, because the switch goes through the same port.

More detail for every OS is in [docs/PLATFORMS.md](docs/PLATFORMS.md).

## Wiring the board

1. **Plug the board into the target's microSD slot,** with the target powered off.
2. **Put the real card in the board's own socket.**
3. **Connect the board's USB-C port to the host.**
4. **Optional, for the console:** connect the board's 3-pin header to the target's 3.3 V UART:

   | Board pin | Connect to target |
   |---|---|
   | GND | GND |
   | TXO (board transmits) | the target's **RX** |
   | RXI (board receives) | the target's **TX** |

   TX and RX cross over. Swapped wires do no harm; the console just stays silent.

**LEDs on the board:**

| LED | Meaning |
|---|---|
| DEV (yellow) | the card is on the target |
| RDR (green) | the card is on the reader |
| PWR (red) | the card is powered |
| ACT (red) | the host has the reader active; flashes on card access. It's not an error light |

## Quick start

Target powered off, board plugged in:

```bash
sdmux list                                  # find the board and its serial
sdmux status                                # card on target or reader, card present?
sudo sdmux flash --verify raspios.img.xz    # flash, verify, hand the card back
sdmux console                               # then power the target on and watch it boot
```

## Commands

```
sdmux [flags] <command> [arguments]
```

### Global flags

These work before or after the command.

| Flag | What it does |
|---|---|
| `-b`, `--board SERIAL` | Which board to use. Not needed with only one board connected. You can also set `SDMUX_BOARD`. |
| `--json` | Machine-readable output for `list`, `status`, `wait`, `flash` and `version`. Errors and progress go to stderr as JSON lines (see [Scripting and automation](#scripting-and-automation)). |
| `--sim DIR` | Use the simulator in `DIR` instead of real hardware. You can also set `SDMUX_SIM`. |

A board's serial is the USB serial number of its CP2102N chip, a 32-character hex string. It never changes, so use it to tell boards apart. Device names such as `/dev/sdb` and `/dev/ttyUSB0` change on every replug.

### `sdmux list`

Lists connected boards, with each one's serial, console port and card reader, plus any warnings (for example, a board whose reader is missing).

- `--all` also lists every other CP210x serial adapter, to help find a board that isn't recognised.

### `sdmux status`

Shows:
- where the card is: `target` or `reader`;
- whether the socket has a card in it;
- the raw state of the control pins;
- when the card is on the reader, its disk and size.

### `sdmux reader`

Switches the card to the host's card reader. **Power the target off first.** The card appears as a disk on the host within about a second.

### `sdmux target`

Switches the card back to the target. Do this before powering the target on. If you mounted the card on the host, unmount it first: switching doesn't check, and the host loses the card mid-mount.

### `sdmux wait`

Waits for the card's disk to appear on the host, and prints it.

| Flag | What it does |
|---|---|
| `--switch` | Switch the card to the reader first. Power the target off first. |
| `--timeout DUR` | How long to wait (default `30s`). |

Use this when you want to mount the card yourself, for example to copy logs off it after a test run. Remember to run `sdmux target` afterwards.

### `sdmux flash IMAGE`

Writes an image to the card. **Power the target off first.** The steps:
1. switch the card to the reader;
2. wait for it to appear;
3. write the image and flush it;
4. optionally read it back and compare;
5. switch the card back to the target.

Images can be raw (`.img`) or compressed with gzip, xz, zstd or bzip2; the format is detected from the content, not the file name. `-` reads the image from stdin.

| Flag | What it does |
|---|---|
| `--verify` | Read the whole image back from the card and compare. Recommended. |
| `-y`, `--yes` | Don't ask for confirmation. |
| `--stay` | Leave the card on the reader afterwards instead of switching back. |
| `--unmount` | Unmount any mounted partitions on the card first. Needs root. |
| `--timeout DUR` | How long to wait for the card to appear (default `30s`). |

Safety built in:

- **It only writes the disk behind the board's own reader.** It finds that disk itself, so you can't point it at another disk. It also refuses a board whose USB layout doesn't match the real board's. On Linux it checks the disk it opens really is that reader's, so a disk that took over its device name is never written.
- **Mounted cards:** on Linux it refuses a mounted card unless you pass `--unmount`. macOS and Windows unmount the card's volumes themselves before writing.
- **An image bigger than the card fails.** A raw image file fails before anything is written. A compressed image, or one read from stdin, may fail part-way once it runs past the end of the card.
- **Cancelling is safe.** Ctrl-C before writing starts leaves the card untouched. A second Ctrl-C stops `sdmux` straight away.
- **A truncated or corrupt image fails** instead of being written as if it were complete.
- **It writes the image's first chunk (the partition table) last.** An interrupted flash therefore leaves a card that won't boot, never one that boots half-written. After any failure, the card stays on the reader.
- **It prints the image's SHA-256** (of the uncompressed data), so you can log exactly what was flashed.

Flash time depends on the image size, not the card's. A card writes at about 20–25 MB/s through the USB 2.0 reader. **Shrink images to their used space** for much faster flashing; most OS images expand themselves on first boot.

### `sdmux console`

Opens the target's serial console in your terminal. Press **Ctrl-]** to quit.

| Flag | What it does |
|---|---|
| `--baud N` | Baud rate (default `115200`). Up to 3,000,000. Many Rockchip boards use `1500000`. |
| `--log FILE` | Also append everything received to `FILE`. |

- **Open it before powering the target on,** to catch the whole boot. Anything the target sends while no console is open is lost.
- **When stdin isn't a terminal** (in a script), it streams the target's output until it receives SIGINT. For example:
  ```bash
  timeout -s INT 600 sdmux console --log boot.log < /dev/null
  ```
- **If you run it in the background over SSH,** detach it (`setsid`, `nohup`, or `systemd-run`), or it ends when the SSH session closes.

### `sdmux doctor`

Read-only checks of the board and the host setup: the USB devices found, drivers, permissions, the switch state and the card. Run it first when something doesn't work, and include its output in bug reports.

| Flag | What it does |
|---|---|
| `--switch` | Also switch the card to the reader and back, checking each step. **This cuts the target's card power: power the target off first.** Add `-y` to skip the prompt. |
| `--timeout DUR` | How long to wait for the card to appear (default `30s`). |

### `sdmux setup`

Linux only: installs the udev rule. Run it with `sudo`.

| Flag | What it does |
|---|---|
| `--print` | Print the rule instead of installing it. |
| `-y`, `--yes` | Replace an existing, different rule without asking. |

### `sdmux gpio [PIN 0|1]`

For hardware bring-up only. With no arguments it reads all the CP2102N's pins; with a pin and a value it drives that pin. **Pin 5 is the card switch:** writing 0 moves the card to the reader. Use `reader` and `target` for normal use.

### `sdmux sim init|card`

Manages the simulator (needs `--sim DIR`). See [Trying it without hardware](#trying-it-without-hardware).

| Command | What it does |
|---|---|
| `sim init` | Create a simulated setup in `DIR`. `--boards N` (default 1), `--card-size SIZE` (default `1G`), `--no-card` to start with an empty socket |
| `sim card in` / `sim card out` | Insert or remove the simulated card |

### `sdmux version`

Prints the version. `--json` adds the CLI contract level (`api`), the commit, and the Go version and platform it was built with.

### Aliases

These shorter or alternative names also work, and are kept stable:

| Alias | Same as |
|---|---|
| `ls` | `list` |
| `host` | `reader` |
| `dut` | `target` |
| `switch reader` / `switch target` | `reader` / `target` |
| `write` | `flash` |
| `con` | `console` |

### Exit codes

| Code | Meaning |
|---|---|
| 0 | success |
| 1 | error (see the message, or `kind` in `--json` mode) |
| 2 | wrong usage (bad flags or arguments) |
| 3 | board not found, or several boards and none chosen with `-b` |
| 4 | the board is busy: another `sdmux` process is using it |
| 5 | permission denied (the message says what to fix) |

## Scripting and automation

`sdmux` is built to be driven by test systems, either through the CLI with `--json` or by importing the Go library.

**With `--json`,** for `list`, `status`, `wait`, `flash` and `version`:
- **stdout** carries one JSON document. [docs/JSON.md](docs/JSON.md) shows each one.
- **stderr** carries only JSON lines:
  - **errors:** `{"error": "...", "kind": "busy", "exit": 4}`;
  - **flash progress:** `{"phase": "writing", "bytes": 123, "total": 456, "disk": "/dev/sda"}`. A line is written on every phase change, and at most once a second during a phase.
- **Phases, in order:** `switching` (only if the card was on the target), `waiting`, `preparing`, `writing`, `syncing`, `verifying` (only with `--verify`), `returning` (unless `--stay`), `done`.
- **Error kinds:** `not_found`, `ambiguous`, `no_reader`, `no_media`, `busy`, `permission`, `mounted`, `image_too_large`, `bad_image`, `verify_failed`, `route_mismatch`, `disconnected`, `unsupported`, `closed`, `canceled`, `timeout`, `usage`, and `error` for anything else.

```bash
sdmux version --json    # {"version":"v0.2.0","api":1,...}
sdmux -b SERIAL flash --verify -y --json image.img.zst
```

**A typical automated test cycle:**
1. Power the target off (smart plug, PoE switch or relay), and wait until it's really off.
2. Flash with `--verify`; the card returns to the target at the end.
3. Start `sdmux console --log FILE` in the background.
4. Power the target on.
5. Wait for the boot (console output, or the target appearing on the network).
6. Run your tests.
7. Power off. Optionally `sdmux wait --switch` and mount the card to collect files, then `sdmux target`.

**Rules for automation:**
- **Always pass `-b SERIAL`.**
- **Pin an exact `sdmux` version** and check `api` from `sdmux version --json` at startup.
- **Ignore JSON fields, error kinds and phases you don't recognise:** new ones may be added without changing `api`.
- **Log the `sdmux` version, the board serial and the image SHA-256** with each run.

[docs/RELEASES.md](docs/RELEASES.md) defines exactly what's stable.

## Trying it without hardware

The simulator behaves like a board with a card, so you can try every command and test your scripts without hardware:

```bash
SIM=$(mktemp -d)
sdmux --sim "$SIM" sim init --card-size 8G
sdmux --sim "$SIM" list
sdmux --sim "$SIM" flash -y --verify some.img.xz
sdmux --sim "$SIM" status
sdmux --sim "$SIM" console
```

The library has the same simulator: `sdmux.Simulator(dir)`.

## Using the Go library

```bash
go get github.com/bretmlw/sdmux@v0.2.0
```

```go
import "github.com/bretmlw/sdmux"

sys := sdmux.Native()               // or sdmux.Simulator(dir) in tests
b, err := sys.Open(ctx, serial)     // "" = the only connected board
if err != nil { ... }
defer b.Close()

if err := b.Lock(ctx); err != nil { ... }   // keep other processes off this board
defer b.Unlock()

// Power the target off first (your smart plug, PoE or relay).
img, err := sdmux.OpenImage("os.img.xz")
if err != nil { ... }
defer img.Close()
res, err := b.Flash(ctx, img, sdmux.FlashOptions{Verify: true, SwitchToTarget: true})

con, err := b.OpenConsole(sdmux.ConsoleConfig{Baud: 115200})
// Power the target on and read its boot log from con.
```

Errors can be matched with `errors.Is`: `sdmux.ErrBusy`, `sdmux.ErrNoMedia`, `sdmux.ErrVerifyFailed` and the rest.

Read [docs/INTEGRATION.md](docs/INTEGRATION.md) before building on the library: it covers the order things must happen in, what can go wrong, and testing with the simulator. The full API reference is on [pkg.go.dev](https://pkg.go.dev/github.com/bretmlw/sdmux).

## What's been tested

| Part | Status |
|---|---|
| Linux | Tested on the first board: discovery, switching, flashing with verify, the serial console, and two boards on one host. Host: an Orange Pi 6 (arm64, Ubuntu 26.04). Target: a Raspberry Pi 5 booting through the board at full UHS-I speed (SDR104) |
| macOS | The board's USB IDs and hub ports have been read on a Mac with macOS's own tools, but `sdmux` itself hasn't been run on a Mac yet |
| Windows | Builds and passes static checks, but hasn't been run on hardware yet |
| Simulator and core logic | Covered by the test suite on every platform |

[docs/BRINGUP.md](docs/BRINGUP.md) lists every check and its result. Reports from macOS and Windows users are very welcome.

## Troubleshooting

- **Start with `sdmux doctor`:** it explains most problems and tells you what to fix.
- **"no board found":** check the USB cable carries data (not a charge-only cable). `sdmux list --all` shows every CP210x device the system can see.
- **`no_media` after switching to the reader:** check there's a card in the socket. Then try `sdmux target`, wait a second, and try again.
- **`mounted`:** a desktop auto-mounted the card. Turn auto-mounting off, or pass `--unmount` (as root).
- **The console shows nothing:**
  - Check the TX/RX crossover and the baud rate.
  - Check the target actually outputs its console on those pins. On a **Raspberry Pi 5**, the default console is the small 3-pin debug connector, not GPIO14/15 on the 40-pin header. Add `dtparam=uart0_console` to `/boot/firmware/config.txt` to move it to pins 8 (TX) and 10 (RX). The Pi 5's bootloader output only ever appears on the debug connector.
- **The console shows only a login prompt:** many images boot with `quiet` or a low `loglevel`. Change the kernel command line to see the full boot log.
- **Raspberry Pi 5 stays in standby after its power is restored:** this has been seen with the board fitted, but not every time, and the cause isn't known yet. Pressing the Pi's power button boots it. If you automate power cycling, detect a boot timeout rather than assuming the target came up.

## Documentation

| Document | What's in it |
|---|---|
| [docs/HARDWARE.md](docs/HARDWARE.md) | What the board exposes over USB: devices, pins, the control protocol, timings |
| [docs/PLATFORMS.md](docs/PLATFORMS.md) | Drivers, permissions and quirks on Linux, macOS and Windows |
| [docs/INTEGRATION.md](docs/INTEGRATION.md) | Using the Go library in your own program |
| [docs/JSON.md](docs/JSON.md) | The JSON each command prints with `--json` |
| [docs/RELEASES.md](docs/RELEASES.md) | Versions, the CLI contract (`api`), and taking updates safely |
| [docs/BRINGUP.md](docs/BRINGUP.md) | Hardware checks and their results so far |
| [CHANGELOG.md](CHANGELOG.md) | What changed in each release |

## Building and releasing

```bash
go test -race ./...                              # the tests run on any OS, using the simulator
GOOS=windows go vet ./... && GOOS=darwin go vet ./...
./build-release.sh                               # cross-compile every platform into dist/
```

Pushing a tag `vX.Y.Z` runs the release workflow. It tests, builds every platform with `build-release.sh`, and publishes a GitHub release with the binaries, the source and `SHA256SUMS`. See [docs/RELEASES.md](docs/RELEASES.md).

## Licence

Released into the public domain under [the Unlicense](LICENSE): do whatever you like with it, no permission or credit needed. The code was written with AI assistance (Claude), and it comes with no warranty. You're responsible for checking it's fit for your use, and for your cards, data and hardware.
