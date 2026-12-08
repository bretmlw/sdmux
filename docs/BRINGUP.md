# Bring-up checklist

What to check when the first boards arrive, in order. Each step says what the software assumes, how to check it, and where to change the code if the assumption is wrong. Run everything on a Linux host first; it has the best tooling. Then repeat the "macOS" and "Windows" sections on those machines.

Capture this output for every board and keep it with the bring-up notes:

```bash
lsusb -t
lsusb -v -d 10c4:ea60 | head -40
lsusb -v -d 1a86: | grep -E 'bmAttributes|Powered|MaxPower'
lsusb -v -d 05e3: | grep -E 'bmAttributes|Powered|MaxPower'
sdmux list --all
sdmux doctor
```

Results from the first board (2026-11-12; Orange Pi 6 on Ubuntu 26.04 as host, Pi 5 as target) are noted against each item below.

`sdmux doctor` is read-only. If it finds no board, it says whether a hub or reader is there without the CP2102N and lists every USB device the OS can see, so the output is useful on macOS and Windows too, where `lsusb` is missing. Use a scratch card for all of this.

## 1. Enumeration and topology (Linux)

Plug the board in with no card and the target unplugged.

- [x] `lsusb` shows three devices: WCH `1a86:8091` hub, Genesys `05e3:0751` reader, `10c4:ea60` CP2102N. (First board, 2026-11-12: read with macOS's `system_profiler`, then on Linux.)
- [ ] If the CP2102N is missing, `sdmux doctor` prints "Possible board with no CP2102N". That is a hardware fault, not a software one: check U3 and its +3V3 output at TP2.
- [x] The CP2102N is on hub port 1 and the reader on port 2 (first board, read with macOS's `system_profiler`; the opposite of the schematic's pin labels). `cp2102n.go` now expects this. `lsusb -t` on Linux agrees.
- [x] The hub reports self-powered (`bmAttributes 0xe0`). The reader declares 98 mA and the CP2102N 100 mA. If the hub reports bus-powered and the reader declares over 100 mA, the host refuses the reader; `dmesg` says "insufficient available bus power".
- [x] `sdmux list` shows the board with no warnings, and `/dev/ttyUSB0` as its console.
- [x] `sdmux doctor` reports part number `0x20`, firmware 1.0.8.
- [x] Reader product ID filled in to `udev/60-sdmux.rules` (the commented block-device rule) and `docs/HARDWARE.md`.
- [x] **Several boards on one host** (2026-12-08, v0.2.0 release binary, two boards on the Orange Pi 6; the second board's target isn't working, but its USB side is):
  - `sdmux list` shows both boards, each with its own console and reader port.
  - With no `-b` and no `SDMUX_BOARD`, commands that need a board exit 3 with kind `ambiguous`.
  - `-b <serial>` and `SDMUX_BOARD=<serial>` both pick the right board.
  - While one board was flashing, `status` and `gpio` on the other board worked, and `status` on the flashing board worked too.
  - Switching the flashing board from a second shell exited 4 with kind `busy`, naming the flashing process's pid; the flash carried on unharmed.

## 2. Pins and card-detect

- [ ] Run `sudo sdmux setup` and the group commands it prints. Then, as a normal user, `sdmux gpio` works (proves usbfs vendor requests work while `cp210x` is bound).
- [ ] With no card: GPIO.3 reads 1. Insert a card: GPIO.3 reads 0. (First board: reads 0 with a card in; the empty socket is still to check.) If it is the other way round, set `cardDetectActiveLow = false` in `cp2102n.go`.
- [x] Fresh power-up: GPIO.5 reads 1, DEV LED on (card on target). Also true on a USB charger with no host.
- [x] Pin reads return the pin levels, not the latch: GPIO.4 reads 0 with its latch at 1 (see step 6).

## 3. Switching

- [x] Target powered off, card in the socket: `sdmux doctor --switch`. First board: 12 passes (disk after 100–300 ms, gone 400–500 ms after switching back), including the first switch after a replug. **One unexplained failure**: the first run after the board was plugged in reported the pin at "reader" but no disk for 30 s, the kernel saw no card, and DEV reportedly stayed on. Not reproduced. If it happens again, measure TP4 while `sdmux` says "reader": about 3.3 V means the SD_SW line is broken after U3 pin 21. It moves the card to the reader and back, then restores the route it started on, and reports each step: the pin, how long the disk took to appear, whether the route held for a second after that (a USB supply sag that resets the CP2102N shows up here), and whether the OS noticed the card leave. It proves the path to the reader. It cannot prove the path to the target, so watch the LEDs and use step 4 for that.
- [x] `sdmux reader`: RDR LED on, PWR LED on, and within a few seconds `sdmux status` shows the disk and `dmesg` shows the reader attaching the card. Note how long it takes (`sdmux wait --switch` prints the disk when it appears; time it).
- [x] `sdmux target`: DEV LED on, disk goes away (`dmesg` shows media removed).
- [x] **The route holds after the program exits.** `sdmux reader`, then wait a minute and check `sdmux status` and the LEDs. (Held for 60 s.) The library assumes the CP2102N keeps its latch until reset.
- [ ] Unplug and replug USB while on the reader: the card comes back on the target (pins float high in reset).
- [ ] **USB suspend.** With the card on the reader, force the CP2102N into autosuspend: `echo auto | sudo tee /sys/bus/usb/devices/<cp2102n>/power/control` (with no console open), wait 5 s, check `cat .../power/runtime_status` says `suspended`, then look at the LEDs. If the card has gone back to the target, GPIO.5's suspend value is high: keep autosuspend off (the udev rule does this) and note it in HARDWARE.md. Set it back with `echo on`.
- [ ] Host suspend/resume with the card on the reader: note whether the route survives.
- [ ] **Re-switch timing (Linux).** After `sdmux target`, `cat /sys/block/sdX/size` probably still shows the old size. Then `sdmux flash` straight away should still work: it re-checks media every poll and retries opening the disk until the card is ready.
- [ ] The headless case: on a machine without udisks (or with it stopped), `sdmux wait --switch` still finds the disk. If not, the media re-check in `platform_linux.go` (`media`, which opens `/dev/sdX` to trigger it) needs another approach, such as writing to `/sys/block/sdX/device/rescan` as root.

## 4. Flashing

- [x] `sdmux flash --verify -y raspios.img.xz` completes and the target boots from the card. First board: a 10.3 GiB clone of the Pi 5's card (shrunk from 29.5 GiB) written and verified in 15m54s (card write about 24 MB/s, read-back about 27 MB/s); the Pi 5 booted from it at SDR104 with no mmc errors. The progress bar reached 100% about 2 minutes early, because writes went through the page cache (up to about 2 GB dirty) before the final flush. Fixed since (write-behind limited to 32 MiB, `platform_linux.go`). Re-run with the v0.2.0 release binary (2026-12-08, `--verify -y --json`, while the second board was being tested): exit 0, verified, SHA-256 matching the image, in 17m20s. Progress reported every phase in order (switching, waiting, preparing, 569 writing updates, one syncing, 369 verifying, returning, done), and the card went back to the target. The Pi 5 then booted from it (Raspberry Pi OS, Debian 13) at SDR104 with no mmc errors.
- [ ] Pi 5 power-up: after unplugging and replugging its supply, the Pi waited in standby until its power button was pressed (twice, both with the board fitted; the board's PWR LED flickered at plug-in). Check whether the same happens with the card directly in the Pi's slot; if it only happens with the board, capture the Pi's bootloader output (`BOOT_UART=1` is already set in its EEPROM) with the board's UART header. Wire the header to the Pi 5's 3-pin debug connector for this, not the 40-pin header: during a warm reboot with the board on GPIO14/15, nothing arrived from the bootloader or firmware, only Linux's output. Since then (2026-12-08, board fitted): a power cycle through a smart plug (10 s off) booted the Pi straight away with no button press, with the network up about 55 s after power returned. So it doesn't happen every time; left open until it's seen again or ruled out.
- [ ] Repeat with the desktop auto-mounting: the flash should still work (with `--unmount` as root if it reports mounted partitions).
- [ ] Kill the flash halfway (Ctrl-C): the card stays on the reader; the next flash works.
- [ ] Flash a UHS card, boot a Pi 5 from it, and check `dmesg` on the Pi for SD CRC errors (signal integrity through the switch). First board, with the Pi's existing card (not flashed): the Pi 5 booted through the switch at **SDR104**, read 570 MB with direct I/O at 57 MB/s, and logged no mmc errors. Still to do: a baseline with the same card directly in the Pi, and repeated reboots.

## 5. Console

- [x] `sdmux console` at 115200 shows the target's boot log; typing works; Ctrl-] quits.

  First board (2026-11-12): the Pi 5 was running Armbian 26.8.1, wired to the 40-pin header (board GND to pin 6, TXO to pin 10, RXI to pin 8). Armbian puts the Pi 5's console on the debug connector (`ttyAMA10`), so `dtparam=uart0_console` was added to `/boot/firmware/config.txt`; that moves `serial0`, the kernel console and the login getty to GPIO14/15 (`ttyAMA0`). Results:
  - Typing and echo work both ways, and the `--log` file matches what was shown.
  - Ctrl-] quits on a terminal.
  - 66,399 bytes from the Pi arrived intact (SHA-256 match).
  - 12 sessions in a row each got the login prompt.
  - The first two sessions showed none of the Pi's replies, although the Pi's UART counters show it received what was typed and sent its replies. Not reproduced since; the cause is unknown.
  - The boot log is only Linux's terminal probes, because Armbian boots with `loglevel=1`.
- [ ] `sdmux console --baud 1500000` on a Rockchip board.
- [ ] `sdmux console --baud 3000000` loopback (TXO to RXI with a jumper) for the maximum rate.
- [ ] While `sdmux console` runs, `sdmux reader` in a second terminal works on Linux and macOS.

## 6. GL823K GPIO (experiment)

CP2102N GPIO.4 is wired to the GL823K's GPIO pin, which reference designs use as card-detect.

- [x] First board: the GL823K drives its GPIO pin low itself (GPIO.4 reads 0 with the CP2102N's latch released), so the CP2102N cannot signal anything on it and the experiment is moot. Leave GPIO.4 as an open-drain input; never configure it as push-pull.

## 7. macOS

Every item here exercises code that has never run on a Mac (`iokit_darwin.go`, `platform_darwin.go`, `serial_darwin.go`).

- [ ] `sdmux list`: the board appears, with its `/dev/cu.*` port. If not, `ioreg -p IOUSB -l -w0` and check the property names used in `platform_darwin.go` (`locationID`, `USB Serial Number`, `IOCalloutDevice`).
- [ ] `sdmux doctor`: part number `0x20`. If it fails with "IOUSBDeviceInterface sanity check failed", the vtable or UUIDs in `iokit_darwin.go` are wrong; nothing has been sent to the device.
- [ ] `sdmux reader` / `target` switch the card while `sdmux console` is open in another terminal (proves `DeviceRequest` works while the serial driver owns the device; if it fails with an exclusive-access error, report it).
- [ ] `sdmux doctor --switch`: every step passes and the disk appears as `/dev/rdiskN`.
- [ ] `sudo sdmux flash --verify -y image.img.xz` and the target boots.
- [ ] `sdmux console --baud 1500000` (non-standard rate through `IOSSIOSPEED`).
- [ ] Test on both an Intel and an Apple Silicon Mac if possible (the device interface call passes a 16-byte struct in registers, which differs between them).

## 8. Windows

Code that has never run on Windows: `platform_windows.go`, `cp210xrt_windows.go`, `serial_windows.go`.

- [ ] Device Manager shows "Silicon Labs CP210x USB to UART Bridge (COMn)" and a USB mass storage device. If the CP2102N has no COM port, install the Silicon Labs VCP driver.
- [ ] Put `CP210xRuntime.dll` (matching the executable's architecture) next to `sdmux.exe`. Silicon Labs' AN223 lists the latch functions for the CP2103/4/5/8 only; AN978 is believed to add the CP2102N. This step confirms it. If Silicon Labs has no arm64 build of the DLL, Windows on Arm users need the x64 `sdmux.exe` (it runs under emulation) with the x64 DLL.
- [ ] `sdmux list` shows the board with its COM port and reader. Check the serial matches Linux (Windows may upper-case it).
- [ ] `sdmux doctor`: part number `0x20`, pins readable.
- [ ] `sdmux gpio`: GPIO.5 and GPIO.3 read as on Linux. This confirms the runtime DLL uses the same bit order (bit n = GPIO.n).
- [ ] `sdmux reader` / `target` switch the card (and fail with a clear message while PuTTY has the COM port open).
- [ ] `sdmux doctor --switch`: every step passes.
- [ ] In an Administrator prompt, `sdmux flash --verify -y image.img.xz`: no "format disk" pop-ups, and the target boots. Do it with the card holding a FAT partition that Explorer has mounted (the flash locks and dismounts it, then clears the partition table before writing).
- [ ] Keep `sdmux console` open and switch with `sdmux reader` from the same program (the library shares the COM handle; the CLI does not, so this needs a small test program).
- [ ] Without Administrator, `sdmux status` with the card on the reader shows the disk (size unknown is fine).
- [ ] `sdmux console` shows colours correctly in Windows Terminal.

## Assumptions marked UNVERIFIED in the code

`grep -rn UNVERIFIED *.go` lists them. In summary:

| Assumption | Where | Checked in step |
|---|---|---|
| Hub ports: CP2102N 1, reader 2 | `cp2102n.go` | 1 (confirmed, first board) |
| Card-detect low = card present | `cp2102n.go` | 2 (card in reads 0; empty socket to check) |
| Route latch persists after release / exit | (design) | 3 (confirmed for 60 s) |
| Reading the latch returns pin levels for open-drain pins | (design) | 2 (confirmed) |
| macOS IOKit bindings, vtable and UUIDs | `iokit_darwin.go` | 7 |
| `DeviceRequest` works while the serial driver owns the device | `platform_darwin.go` | 7 |
| Windows runtime DLL bit order and behaviour | `cp210xrt_windows.go` | 8 |
| Windows device-tree walk (USBSTOR parent is the reader) | `platform_windows.go` | 8 |
| USB autosuspend leaves the route alone (or is kept off) | `udev/60-sdmux.rules`, HARDWARE.md | 3 |
