package sdmux

import (
	"context"
	"fmt"
)

// controlFunc performs a USB control transfer and returns the bytes moved.
type controlFunc func(ctx context.Context, req controlRequest, data []byte) (int, error)

func readLatchVia(ctx context.Context, ctl controlFunc) (uint8, error) {
	var b [1]byte
	n, err := ctl(ctx, readLatchRequest(), b[:])
	if err != nil {
		return 0, err
	}
	if n != 1 {
		return 0, fmt.Errorf("sdmux: read latch returned %d bytes", n)
	}
	return b[0], nil
}

func partNumberVia(ctx context.Context, ctl controlFunc) (uint8, error) {
	var b [1]byte
	n, err := ctl(ctx, partNumberRequest(), b[:])
	if err != nil {
		return 0, err
	}
	if n != 1 {
		return 0, fmt.Errorf("sdmux: part number returned %d bytes", n)
	}
	return b[0], nil
}

func firmwareVia(ctx context.Context, ctl controlFunc) ([3]byte, error) {
	var b [3]byte
	n, err := ctl(ctx, firmwareRequest(), b[:])
	if err != nil {
		return b, err
	}
	if n != 3 {
		return b, fmt.Errorf("sdmux: firmware version returned %d bytes", n)
	}
	return b, nil
}
