# Changelog

Versions follow [docs/RELEASES.md](docs/RELEASES.md). `api` is the command-line contract level that `sdmux version --json` reports.

## v0.2.0 (2026-12-08)

First public release, on GitHub at `github.com/bretmlw/sdmux`. Released into the public domain under the Unlicense. CLI contract `api` 1 (one error `kind` added).

Safety:
- **Flash checks the disk it opens is really this board's reader (Linux).** The disk is looked up again through the board's reader, and the device node must be a block device with the reader's device number. Before, a disk that took over the reader's old device name after a re-enumeration, with the same size, could have been opened.
- **Flash refuses a board whose USB layout doesn't match the real board's.** The reader must be a GL823K (`05e3:0751`), and when the OS reports hub ports, the CP2102N must be on port 1 and the reader on port 2. A CP210x dongle and a card reader on a generic hub with the same WCH chip could otherwise pass for a board.
- **A cancelled flash no longer touches the card.** Flash checks for cancellation before switching the card, and zeroes the card's start only just before its first write. A flash cancelled before writing, or one that fails on the image's first chunk (an empty, unreadable or oversized image), now leaves the card as it was.
- **The serial console takes an advisory lock as well as `TIOCEXCL`,** which does not stop root, so a second `sdmux` run as root can no longer share or re-baud an open console.

Command line:
- The first Ctrl-C (or SIGTERM or SIGHUP) cancels cleanly, and a second one stops `sdmux` at once. Ctrl-C at the confirmation prompt now cancels.
- `sdmux --help` prints the usage and exits 0.
- `sdmux --json reader` / `target` no longer print a plain-text line on stderr, and `sdmux --json` with no command reports a JSON usage error.
- `go install …@vX.Y.Z` builds report their version instead of `dev`.
- `console --baud 0` reports the 115200 it actually uses.
- `sdmux setup` installs the udev rule as two lines, so a system without a `plugdev` group still gets the access tag and the autosuspend setting, and it says to run `setup` again after creating `plugdev`.
- `--unmount` unmounts nested mounts innermost first.
- The undocumented route name `ts` is gone; `target`, `dut`, `device`, `reader` and `host` remain.

Library:
- `Board.TryLock` and `Lock` return `ErrClosed` on a closed Board instead of taking a lock that is never released.
- `Flash` with a nil image returns an error instead of panicking.
- On Windows, device and parent instance IDs are compared without regard to case.

Releases:
- Release binaries are built by a GitHub Actions workflow with the latest stable Go. The 32-bit ARM build targets ARMv6, so it also runs on a Pi Zero or Pi 1. `SHA256SUMS` also covers `VERSION`.
- New [docs/JSON.md](docs/JSON.md) describes the JSON each command prints.

Fixed since v0.1.0:

- **A truncated or corrupt image is no longer flashed as a success.** `flash` took the "unexpected EOF" that the gzip, xz, zstd and bzip2 decoders return for a cut-off archive as the end of the image: it wrote the part it had, exited 0 and, with `--verify`, reported it as verified. Now only a clean end of the stream ends the image. A cut-off or corrupt compressed image, a source that fails part-way, a raw image that is shorter or longer than its declared size (a regular file's size, or the `size` given to `NewImage`), and an empty image all fail with the new `ErrBadImage` (CLI `kind` `bad_image`, exit 1). The card is left on the reader with no partition table, as after a cancelled flash, because the image's first chunk is written last.
- **The lock file can no longer be aimed at another file.** A local user who created `/tmp/sdmux-locks` first could make the lock path a link to any file and have an `sdmux` run as root empty it and make it world-writable. The lock directory and lock file are now opened without following symbolic links. The directory must belong to root or the caller, or be sticky and world-writable. The lock file must be a regular file with one name. Only a lock file that `sdmux` created, or that the caller owns, is chmodded. The "held by" text in the busy error is read from the checked file, not by opening the path again. Locking between users works as before.
- **A cancelled wait is no longer reported as `no_media`.** `WaitForMedia`, `sdmux wait` and the wait inside `flash` returned `ErrNoMedia` when the caller's context was cancelled or reached its deadline, so a caller that retries `no_media` retried a run it had stopped. They now return the context's error (`canceled` or `timeout`). `no_media` means only that the wait's own timeout passed.

## v0.1.0 (2026-11-12)

First release, shared privately and never published. CLI contract `api` 1.

- Library `github.com/bretmlw/sdmux` and CLI `sdmux` for Linux, macOS and Windows: list boards, switch the card between target and reader, flash images (raw, gz, xz, zst, bz2) with optional verify, open the target's serial console, and run read-only or switching diagnostics (`doctor`, `doctor --switch`). There's also a simulator for tests (`--sim DIR`, `sdmux.Simulator`).
- `sdmux setup` installs the Linux udev rule for non-root switching and turns off USB autosuspend for the board.
- `sdmux version --json` reports the version, the `api` level and the commit.
- With `--json`, errors are written to stderr as a JSON object (`error`, `kind`, `exit`), and flash progress as JSON lines (`phase`, `bytes`, `total`, `disk`).
- Linux flash keeps no more than 32 MiB waiting in the page cache for the card. Progress then follows what the card has written, and the final flush is short. *Not yet re-run on hardware.*

Checked on the first board (2026-11-12): the Linux backend on an Orange Pi 6 (Ubuntu 26.04, arm64), with a Raspberry Pi 5 as target.
- Discovery and IDs: hub `1a86:8091` with the CP2102N on port 1 and the reader `05e3:0751` on port 2.
- Switching both ways: the disk appears 100–300 ms after switching to the reader.
- The route holds after the program exits.
- Flash with verify: about 24 MB/s write and 27 MB/s read-back.
- The Pi 5 boots through the board at SDR104.
- The serial console at 115200 (Pi 5 on its 40-pin header): typing both ways, `--log`, Ctrl-], and 66 KB received intact.

Not yet checked on hardware:
- the macOS and Windows backends;
- USB autosuspend behaviour;
- card-detect with an empty socket.

See [docs/BRINGUP.md](docs/BRINGUP.md).
