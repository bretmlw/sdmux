# Platform notes

The library has one backend per OS. All are pure Go (no cgo), so `GOOS=... go build` works from any machine.

| | Linux | macOS | Windows |
|---|---|---|---|
| Find boards | sysfs (`/sys/bus/usb/devices`) | IOKit registry (`IOUSBHostDevice`) | SetupAPI |
| Card switch (GPIO) | USB control transfer via usbfs (`/dev/bus/usb/BBB/DDD`) | USB control transfer via `IOUSBDeviceInterface` | `CP210xRuntime.dll` on the COM port |
| Console | `/dev/ttyUSBn` | `/dev/cu.*` | `COMn` |
| Card disk | `/dev/sdX` | `/dev/rdiskN` | `\\.\PhysicalDriveN` |
| Flashing needs | `disk` group or root | `sudo` | Administrator |

## Linux

Drivers: the kernel's `cp210x` and `usb-storage`, present in every distribution kernel. No `udisks`, desktop or GPIO library is needed; it works headless.

Permissions:

| Operation | Needs |
|---|---|
| list | nothing |
| status, reader / target / gpio / doctor (reads or writes the switch through `/dev/bus/usb/...`) | the udev rule below, or root |
| console (`/dev/ttyUSBn`) | `dialout` group (`uucp` on Arch) |
| flash (`/dev/sdX`) | `disk` group, or root |
| flash `--unmount` of a mounted card | root |

Install the udev rule so members of `plugdev` (and the user at the local seat) can switch the card. The rule is built into the binary:

```bash
sudo sdmux setup
```

This writes `/etc/udev/rules.d/60-sdmux.rules`, reloads udev, and prints the `groupadd` and `usermod` commands you still need, tailored to the groups this system has (`dialout` or `uucp`, and whether `plugdev` exists). It does not change group memberships itself. If the installed rule differs from this version's, for example because you added the reader rule, it asks first and keeps the old file as `60-sdmux.rules.bak`; `--yes` skips the question. `sdmux setup --print` shows the rule without installing it. To remove it, delete the file.

To install by hand instead:

```bash
sudo cp udev/60-sdmux.rules /etc/udev/rules.d/
sudo udevadm control --reload && sudo udevadm trigger
sudo usermod -aG plugdev,dialout "$USER"   # log in again afterwards
```

Flashing needs root, or the `disk` group, which gives write access to every disk on the machine. The rule file has a commented-out rule that gives `plugdev` write access to GL823K card readers (`05e3:0751`), so flashing works without root. It matches every GL823K reader on the machine, not just the board's, so read its comment before enabling it.

Notes:

- The switch goes through usbfs rather than the kernel's `cp210x` gpiochip, because it does not depend on how the gpiochip is set up and uses the same requests as macOS. The driver stays bound and the console keeps working while switching.
- Desktops may auto-mount the card when it appears on the reader. `Flash` refuses to write to a mounted card (`ErrMounted`) unless `Unmount` is set. It always opens the disk with `O_EXCL`, so nothing can mount it during the write, and switches the card back before closing it, so nothing mounts the new partitions.
- Headless systems have nothing polling removable media. The library re-checks the reader by opening `/dev/sdX` each time it polls, so a card switched to the reader is noticed without udisks (sysfs keeps showing the previous card's size until something re-checks, so the size alone is not trusted).
- Writes go through the page cache, but no more than 32 MiB may wait for the card (`sync_file_range` write-behind), so flash progress follows what the card has actually written and the final flush is short.
- Verification reads the card back through a second `O_DIRECT` handle, so it compares against the card, not the page cache.
- The udev rule also turns USB autosuspend off for the CP2102N (see HARDWARE.md on suspend).

## macOS

Drivers: macOS 11 and later bind their own CP210x serial driver (the port is named after the USB location, for example `/dev/cu.usbserial-110`). Silicon Labs' VCP driver also works (`/dev/cu.SLAB_USBtoUART*`). The library takes the port name from IOKit, so either is fine.

- Switching the card and reading status need no privileges.
- Flashing writes `/dev/rdiskN`, which needs `sudo`. `Flash` runs `diskutil unmountDisk` first (macOS mounts the card's FAT partition as soon as it appears). If that fails because something has files open, `Unmount` / `--unmount` uses `diskutil unmountDisk force`.
- macOS may show "The disk you attached was not readable" for a blank or Linux-only card. That is harmless; ignore it.
- The IOKit code is written from Apple's headers and checks itself before sending anything: it asks the device interface for its vendor ID and refuses to send requests unless the answer is `0x10c4`. It has not run on a Mac yet (docs/BRINGUP.md).

## Windows

Drivers:

- **Silicon Labs CP210x VCP driver** (`silabser.sys`). Windows Update normally installs it automatically when the board is plugged in. If the board shows up without a COM port, install the "CP210x Universal Windows Driver" from Silicon Labs.
- **`CP210xRuntime.dll`**, Silicon Labs' runtime library, which is the only supported way to reach the CP2102N's GPIO while the VCP driver owns it (Windows will not let libusb send requests to a device another driver has). It comes with Silicon Labs' CP210x software (AN978). Ship it next to `sdmux.exe`: Windows looks in the executable's directory first. Without it, the console and listing still work, and switching fails with an error that says so. Check Silicon Labs' licence terms before redistributing the DLL.

Permissions and quirks:

- Flashing needs an Administrator prompt (raw access to `\\.\PhysicalDriveN`). Without it, `status` still reports whether the reader has a card, but not its size.
- A COM port can be open in only one program at a time, and the card switch goes through the same port. While PuTTY or any other program has the console open, `sdmux reader` / `target` fail with a message saying so. Inside one program, `Board` shares the handle of an open `Console` automatically.
- Before writing, `Flash` locks and dismounts every volume on the card (Windows refuses raw writes inside a mounted volume), then zeroes the partition table and has Windows re-read it, so no volume can appear or mount while the image is written. The image's first MiB (its partition table) is written last. After a flash it switches the card back before releasing the disk, so Explorer does not mount the new partitions or offer to format them. With `--stay`, Windows may pop up "You need to format the disk" for Linux partitions; cancel it.
- `CP210xRuntime.dll` is loaded only from the executable's directory or System32, never from the current directory or `PATH`.
- The serial console reads with a 100 ms poll, so a pending read delays a card switch by at most 100 ms.

## Other systems

FreeBSD and other Unix systems build, but only the simulator works; hardware calls return `ErrUnsupported`.
