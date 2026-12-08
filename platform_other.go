//go:build !linux && !darwin && !windows

package sdmux

import "context"

// unsupportedPlatform lets the package (and the simulator) build on other
// systems; every hardware operation fails with ErrUnsupported.
type unsupportedPlatform struct{}

func newNativePlatform() platform { return unsupportedPlatform{} }

func (unsupportedPlatform) name() string    { return "unsupported" }
func (unsupportedPlatform) lockDir() string { return defaultLockDir() }
func (unsupportedPlatform) nodes(ctx context.Context) ([]usbNode, error) {
	return nil, ErrUnsupported
}
func (unsupportedPlatform) open(ctx context.Context, info Info) (device, error) {
	return nil, ErrUnsupported
}
