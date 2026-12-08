# What the board looks like from the host

This is the hardware contract the software relies on. It matches the board's schematic (the board design is not published yet).

## USB topology

One USB-C cable (USB 2.0) goes to a WCH CH334R 4-port hub on the board. Two of its ports are used:

| Hub port | Device | USB ID | Host driver |
|---|---|---|---|
| 1 | Silicon Labs CP2102N (QFN28) | `10c4:ea60` | CP210x serial (`cp210x`, Silicon Labs VCP, Apple/SiLabs driver) |
| 2 | Genesys GL823K card reader | `05e3:0751` | mass storage (`usb-storage`, USBSTOR, IOUSBMassStorage) |

The hub reports as `1a86:8091`. The IDs and port numbers above were read from the first board on macOS (2026-11-12). The hub numbers its ports the opposite way to the pin labels used in the schematic (USB1 = GL823K, USB2 = CP2102N); that makes no difference to the hardware.

The CH334R has no pin or EEPROM to set its power mode, and the datasheet gives self-powered as the default configuration, and the first board does report as self-powered even though it runs from USB. The GL823K declares 98 mA and the CP2102N 100 mA, so they would fit within a bus-powered hub's 100 mA per port anyway.

**How a board is recognised:** a CP2102N (`10c4:ea60`) whose parent is a WCH (`1a86`) hub that also has a GL823K card reader (`05e3:0751`) on it. The CP2102N's factory-unique USB serial number is the board's ID. If the reader is missing, the board is still listed, marked incomplete. Requiring the WCH hub matters: a CP210x USB-serial dongle plugged into a dock that has a Genesys hub and a Genesys SD reader must not be mistaken for a board, or a flash would overwrite the dock's card. Ordinary dongles are ignored (the CLI's `list --all` shows them; so is a CP210x whose USB product string contains "microsd", for boards with a customised CP2102N).

These are common chips, so before writing anything `Flash` also checks:
- **the part number** is a CP2102N QFN28 (`0x20`);
- **the hub ports:** the CP2102N on port 1 and the reader on port 2, when the OS reports port numbers. A CP210x dongle and a GL823K reader on a generic hub built on the same WCH chip would otherwise pass for a board;
- **the disk itself (Linux):** it is looked up again through this board's reader, and the device node opened must be a block device with the reader's device number. If the reader re-enumerated and another disk took its old name, the flash stops instead of writing it.

## CP2102N pins

The CP2102N's GPIOs are left in their factory configuration: open-drain, latch high at reset. Writing 0 pulls a pin low; writing 1 releases it to its pull-up. Reading the latch returns the pin levels (confirmed on the first board: GPIO.4 reads 0 with its latch at 1).

| Pin | Net | Meaning |
|---|---|---|
| GPIO.5 | `SD_SW` (10k pull-up) | **1 = card on target** (power-on default), 0 = card on reader |
| GPIO.3 | `CARD_CD` (100k pull-up) | socket card-detect: 0 = card present (reads 0 with a card in on the first board; empty socket still to check) |
| GPIO.4 | `GL_GPIO` | wired to the GL823K's GPIO pin, which the GL823K drives low itself (first board). Leave it as an open-drain input |
| GPIO.0 | TX LED | only after configuring the TXT alternate function in the CP2102N's configuration memory, which is reprogrammable over USB |
| GPIO.1 | RX LED | only after configuring the RXT alternate function |
| GPIO.2, GPIO.6 | — | not used |

Because the pins float high whenever the CP2102N is in reset or not yet configured, **power-up, USB reset, host reboot and a CP2102N reset all return the card to the target**, even in the middle of a flash.

**USB suspend: to be confirmed.** While suspended, the CP2102N drives its GPIOs to separate "suspend" values from its configuration. If GPIO.5's suspend value is high (likely the factory default), suspending the CP2102N puts the card back on the target. Hosts do not suspend an idle CP2102N unless autosuspend is enabled (power-saving tools such as TLP and powertop enable it on Linux; the udev rule turns it off for the board). BRINGUP.md has the check. Setting GPIO.5's suspend value low in the CP2102N's configuration is not a fix: a suspended host would then hold the card on the reader. Keeping autosuspend off is.

## Vendor requests

The same requests the Linux `cp210x` driver uses for its gpiochip (Silicon Labs AN571). All go to endpoint 0 with device recipient, so they work while the serial driver owns the interface.

| Request | bmRequestType | bRequest | wValue | wIndex | Data |
|---|---|---|---|---|---|
| Read latch | `0xC0` | `0xFF` | `0x00C2` | 0 | 1 byte, bit n = GPIO.n |
| Write latch | `0x40` | `0xFF` | `0x37E1` | `value << 8 \| mask` | none |
| Part number | `0xC0` | `0xFF` | `0x370B` | 0 | 1 byte, `0x20` = CP2102N QFN28 |
| Firmware version | `0xC0` | `0xFF` | `0x0010` | 0 | 3 bytes |

On Windows the same operations go through Silicon Labs' `CP210xRuntime.dll` (`CP210xRT_ReadLatch`, `CP210xRT_WriteLatch`, `CP210xRT_GetPartNumber`) on the COM port handle.

## Card power and timing

- **Switching to the reader** (SD_SW low) cuts the target's card power at once and powers the card from the reader side 13–73 ms later (RC delay on the load switch enable). The card therefore always power-cycles and drops out of UHS-I 1.8 V mode before the GL823K sees it. The disk then appears once the GL823K and the OS have started the card; allow a few seconds (`WaitForMedia` defaults to 30 s).
- **Switching to the target** powers the card from the target's slot immediately. A running target does not re-initialise its card, so switch only while the target is powered off (smart plug, PoE), or power-cycle it afterwards.
- The analog switch only conducts while the card is powered, so neither side can back-power an unpowered card through its pull-ups.
- **Target passthrough needs USB power.** The switch and its control run from the host's 5 V. If the host port loses power (host off, cable pulled, port power switched off) while the target runs, the target loses its card. Keep the host on or use a self-powered hub; USB suspend and host reboots that keep port power are harmless.

## Serial console

3.3 V UART on a 2.54 mm header (left to right, top side, header at the top: GND, TXO, RXI). 8N1, no flow control, 300 baud to 3 Mbaud. Series resistors (2.2k on TXO, 4.7k on RXI) protect whichever side is unpowered.

## LEDs

DEV (yellow) and RDR (green) show the card route; PWR (red) is card power; ACT (red) is lit while a host has the reader configured and flashes on card access (it is off on a charger); TX/RX (yellow) once the CP2102N's alternate functions are configured.
