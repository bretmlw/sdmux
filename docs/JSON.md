# JSON output

With `--json`, these commands write one JSON document to stdout. Fields marked *optional* are left out when they don't apply. Callers must ignore fields they don't know: new ones can be added without changing the CLI contract level (`api`, see [RELEASES.md](RELEASES.md)).

Numbers are plain JSON numbers: USB IDs are decimal (`4292` is `0x10c4`), sizes are bytes, and `duration` is nanoseconds.

## `sdmux list --json`

An array of boards (empty if none are found):

```json
[
  {
    "serial": "6c40…e1",
    "console_port": "/dev/ttyUSB0",
    "bridge": {"path": "7-1.1", "vendor_id": 4292, "product_id": 60000, "manufacturer": "Silicon Labs", "product": "CP2102N USB to UART Bridge Controller", "serial": "6c40…e1", "port": 1},
    "hub":    {"path": "7-1", "vendor_id": 6790, "product_id": 32913, "product": "USB2.0 HUB"},
    "reader": {"path": "7-1.2", "vendor_id": 1507, "product_id": 1873, "product": "USB Storage", "port": 2},
    "warnings": ["…"]
  }
]
```

| Field | Meaning |
|---|---|
| `serial` | The board's ID: the CP2102N's USB serial number. Pass it to `-b` |
| `console_port` | *optional.* The serial device for the target's console |
| `bridge`, `hub`, `reader` | The board's USB devices. `hub` and `reader` are optional: a board with no `reader` is incomplete. Each has `path` (the OS's location for it), `vendor_id`, `product_id`, and optionally `manufacturer`, `product`, `serial` and `port` (its port on the hub) |
| `warnings` | *optional.* Anything unexpected about the board's USB layout |

## `sdmux status --json`

```json
{"board": "6c40…e1", "route": "reader", "card_present": true, "pins": 215,
 "media": {"name": "sda", "path": "/dev/sda", "size": 31914983424, "sector_size": 512}}
```

| Field | Meaning |
|---|---|
| `board` | The board's serial |
| `route` | `"target"` or `"reader"` |
| `card_present` | Whether the socket's card-detect switch sees a card |
| `pins` | The CP2102N's pin latch as a number; bit *n* is GPIO.*n* |
| `media` | *optional.* The card's disk, present when the card is on the reader and the host sees it. Same fields as `wait` |

## `sdmux wait --json`

The card's disk once it appears:

```json
{"name": "sda", "path": "/dev/sda", "size": 31914983424, "sector_size": 512}
```

`size` is in bytes; `sector_size` is the disk's logical sector size.

## `sdmux flash --json`

```json
{
  "board": "6c40…e1",
  "disk": {"name": "sda", "path": "/dev/sda", "size": 31914983424, "sector_size": 512},
  "image_size": 11023679488,
  "bytes_written": 11023679488,
  "sha256": "…",
  "verified": true,
  "duration": 954000000000,
  "route": "target"
}
```

| Field | Meaning |
|---|---|
| `disk` | The disk that was written |
| `image_size` | Bytes in the (uncompressed) image |
| `bytes_written` | Bytes written to the card, including padding to a whole sector |
| `sha256` | SHA-256 of the uncompressed image, as hex |
| `verified` | Whether the card was read back and matched (`--verify`) |
| `duration` | How long the flash took, in nanoseconds |
| `route` | Where the card is now: `"target"`, or `"reader"` with `--stay` |

Progress is written to stderr as JSON lines while it runs; see the README.

## `sdmux version --json`

```json
{"version": "v0.2.0", "api": 1, "commit": "…", "go": "go1.27.3", "os": "linux", "arch": "arm64"}
```

`commit` and `modified` are optional. `modified: true` means the binary was built from uncommitted changes.

## Errors

With `--json`, a failing command writes one line to stderr instead of a message:

```json
{"error": "…", "kind": "busy", "exit": 4}
```

`kind` is one of the error kinds listed in the README, and `exit` is the process's exit code.
