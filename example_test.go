package sdmux_test

import (
	"bytes"
	"context"
	"fmt"
	"os"
	"time"

	"github.com/bretmlw/sdmux"
)

// Flashing an image and switching the card back, using the simulator so the
// example runs anywhere. With hardware, use sdmux.Open (or sdmux.Native()).
func Example() {
	dir, _ := os.MkdirTemp("", "sdmux-example")
	defer os.RemoveAll(dir)
	sim, _ := sdmux.NewSim(dir)
	sim.Reset(sdmux.SimBoard{Serial: "BENCH1", CardSize: 64 << 20, MediaDelay: time.Millisecond})

	ctx := context.Background()
	b, err := sim.System().Open(ctx, "BENCH1")
	if err != nil {
		fmt.Println(err)
		return
	}
	defer b.Close()

	img, _ := sdmux.NewImage(bytes.NewReader(make([]byte, 1<<20)), 1<<20)
	res, err := b.Flash(ctx, img, sdmux.FlashOptions{Verify: true, SwitchToTarget: true})
	if err != nil {
		fmt.Println(err)
		return
	}
	fmt.Println(res.ImageSize, res.Verified, res.Route)
	// Output: 1048576 true target
}

func ExampleSystem_List() {
	dir, _ := os.MkdirTemp("", "sdmux-example")
	defer os.RemoveAll(dir)
	sim, _ := sdmux.NewSim(dir)
	sim.Reset(sdmux.SimBoard{Serial: "A"}, sdmux.SimBoard{Serial: "B", NoReader: true})

	boards, _ := sim.System().List(context.Background())
	for _, b := range boards {
		fmt.Println(b.Serial, b.Complete(), b.Warnings)
	}
	// Output:
	// A true []
	// B false [no GL823K card reader (05e3:0751) found next to the CP2102N]
}
