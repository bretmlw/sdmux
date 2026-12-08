package sdmux

import "errors"

// Errors returned by this package. Use errors.Is to test for them; most are
// wrapped with more detail (which board, which disk, what the OS said).
var (
	// ErrNotFound means no matching board is connected.
	ErrNotFound = errors.New("sdmux: board not found")
	// ErrAmbiguous means several boards are connected and none was named.
	ErrAmbiguous = errors.New("sdmux: more than one board connected; name one by serial number")
	// ErrNoReader means the board's CP2102N was found but its card reader was not
	// (reader not enumerated, or the board's hub topology is not as expected).
	ErrNoReader = errors.New("sdmux: card reader not found for this board")
	// ErrNoMedia means the card reader has no card (the card is on the target,
	// the socket is empty, or the reader has not finished starting the card).
	ErrNoMedia = errors.New("sdmux: no card in the reader")
	// ErrBusy means another process (or another Board value) holds the board's lock.
	ErrBusy = errors.New("sdmux: board is in use by another process")
	// ErrPermission means the OS refused access; see docs/PLATFORMS.md.
	ErrPermission = errors.New("sdmux: permission denied")
	// ErrMounted means a partition of the card is mounted and FlashOptions.Unmount was not set.
	ErrMounted = errors.New("sdmux: card has mounted partitions")
	// ErrImageTooLarge means the image does not fit on the card.
	ErrImageTooLarge = errors.New("sdmux: image is larger than the card")
	// ErrBadImage means the image could not be read to a clean end: a
	// compressed image is truncated or corrupt, the source failed part-way, a
	// raw image is not as long as its declared size, or it is empty. Flash
	// leaves the card on the reader: without a partition table if it had
	// started writing, or unchanged if it failed on the image's first 4 MiB.
	ErrBadImage = errors.New("sdmux: image is truncated, corrupt or unreadable")
	// ErrVerifyFailed means read-back after flashing did not match the image.
	ErrVerifyFailed = errors.New("sdmux: verification failed")
	// ErrRouteMismatch means the switch pin did not read back as written.
	ErrRouteMismatch = errors.New("sdmux: card switch did not change")
	// ErrDisconnected means the board went away during an operation.
	ErrDisconnected = errors.New("sdmux: board disconnected")
	// ErrUnsupported means the operation is not available on this platform.
	ErrUnsupported = errors.New("sdmux: not supported on this platform")
	// ErrClosed means the Board or Console was closed.
	ErrClosed = errors.New("sdmux: closed")
)
