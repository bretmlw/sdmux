// Command sdmux controls Remote microSD & UART boards: switch the card
// between the target and the host, flash images, and open the target's
// serial console. Run "sdmux help" for usage.
package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/signal"
	"runtime"
	"runtime/debug"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/bretmlw/sdmux"
)

// Set with -ldflags "-X main.version=... -X main.commit=... -X main.modified=..."
// by build-release.sh. Without them, the commit comes from Go's build info,
// which also counts untracked files anywhere in the repository as modified.
var (
	version  = "dev"
	commit   = ""
	modified = ""
)

// cliAPI is the level of the command-line contract that scripts and other
// programs rely on: command names and meanings, flags, --json fields and exit
// codes. It goes up by one only for a change that can break such a caller
// (something removed, renamed or meaning something else). Additions (new
// commands, flags or JSON fields) leave it alone. "sdmux version --json"
// reports it; docs/RELEASES.md has the policy.
const cliAPI = 1

const usage = `sdmux controls Remote microSD & UART boards.

Usage:
  sdmux [flags] <command> [arguments]

Commands:
  list               list connected boards (--all: every CP210x device)
  status             show where the card is, card-detect and the reader's disk
  reader             switch the card to the host's card reader
  target             switch the card to the target
  wait               wait for the card's disk to appear (--switch: switch first)
  flash IMAGE        write an image (raw, .gz, .xz, .zst, .bz2; "-" = stdin)
  console            open the target's serial console (Ctrl-] to quit)
  doctor             check a board and the host setup, for bring-up and bug reports
  setup              install what this OS needs (Linux: the udev rule; use sudo)
  gpio [PIN 0|1]     read all CP2102N pins, or drive one (bring-up only)
  sim init|card      manage the simulator (needs --sim)
  version            print the version

Flags (accepted before or after the command):
  -b, --board SERIAL board to use (default: the only one; env SDMUX_BOARD)
  --sim DIR          use the simulator in DIR instead of hardware (env SDMUX_SIM)
  --json             machine-readable output (list, status, wait, flash, version)

flash flags:
  --verify           read the card back and compare
  --stay             leave the card on the reader afterwards (default: back to target)
  --unmount          unmount mounted partitions first (Linux; needs privileges)
  --timeout DUR      how long to wait for the card to appear (default 30s)
  -y, --yes          do not ask for confirmation

console flags:
  --baud N           baud rate (default 115200)
  --log FILE         also append everything received to FILE

doctor flags:
  --switch           also switch the card to the reader and back, checking each
                     step; cuts the target's card power (-y: do not ask)
  --timeout DUR      how long to wait for the card to appear (default 30s)

setup flags:
  --print            print the Linux udev rule instead of installing it
  -y, --yes          replace an existing rule that differs without asking

Power the target off before "reader" or "flash", and switch back with
"target" (or let flash do it) before powering it on again.

Exit status: 0 ok, 1 error, 2 usage, 3 board not found or ambiguous,
4 board busy, 5 permission denied.
`

const (
	exitOK = iota
	exitErr
	exitUsage
	exitNotFound
	exitBusy
	exitPerm
)

type cli struct {
	stdin          io.Reader
	stdout, stderr io.Writer

	board   string
	simDir  string
	asJSON  bool
	all     bool
	verify  bool
	stay    bool
	unmount bool
	yes     bool
	doSw    bool
	timeout time.Duration
	baud    int
	logFile string

	ctx context.Context // the command's context, for prompts

	printRules bool

	// sim init
	simBoards int
	cardSize  string
	noCard    bool
}

func main() {
	// The first Ctrl-C (or SIGTERM/SIGHUP) cancels the operation cleanly; once
	// that has happened, a second one kills the process, in case something
	// is stuck where cancellation cannot reach it (a stalled image source).
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM, syscall.SIGHUP)
	defer stop()
	context.AfterFunc(ctx, stop)
	os.Exit(run(ctx, os.Args[1:], os.Stdin, os.Stdout, os.Stderr))
}

func (c *cli) flags(name string) *flag.FlagSet {
	fs := flag.NewFlagSet(name, flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	fs.StringVar(&c.board, "b", c.board, "")
	fs.StringVar(&c.board, "board", c.board, "")
	fs.StringVar(&c.simDir, "sim", c.simDir, "")
	fs.BoolVar(&c.asJSON, "json", c.asJSON, "")
	fs.BoolVar(&c.all, "all", c.all, "")
	fs.BoolVar(&c.verify, "verify", c.verify, "")
	fs.BoolVar(&c.stay, "stay", c.stay, "")
	fs.BoolVar(&c.unmount, "unmount", c.unmount, "")
	fs.BoolVar(&c.yes, "y", c.yes, "")
	fs.BoolVar(&c.yes, "yes", c.yes, "")
	fs.BoolVar(&c.doSw, "switch", c.doSw, "")
	fs.DurationVar(&c.timeout, "timeout", c.timeout, "")
	fs.IntVar(&c.baud, "baud", c.baud, "")
	fs.StringVar(&c.logFile, "log", c.logFile, "")
	fs.BoolVar(&c.printRules, "print", c.printRules, "")
	fs.IntVar(&c.simBoards, "boards", c.simBoards, "")
	fs.StringVar(&c.cardSize, "card-size", c.cardSize, "")
	fs.BoolVar(&c.noCard, "no-card", c.noCard, "")
	return fs
}

// parse accepts flags anywhere: before the command, after it, or between
// positional arguments.
func (c *cli) parse(name string, args []string) ([]string, error) {
	var pos []string
	for {
		fs := c.flags(name)
		if err := fs.Parse(args); err != nil {
			return nil, err
		}
		args = fs.Args()
		if len(args) == 0 {
			return pos, nil
		}
		if args[0] == "--" {
			return append(pos, args[1:]...), nil
		}
		pos = append(pos, args[0])
		args = args[1:]
	}
}

func run(ctx context.Context, args []string, stdin io.Reader, stdout, stderr io.Writer) int {
	c := &cli{stdin: stdin, stdout: stdout, stderr: stderr,
		board: os.Getenv("SDMUX_BOARD"), simDir: os.Getenv("SDMUX_SIM"),
		timeout: 30 * time.Second, baud: 115200, simBoards: 1, cardSize: "1G"}
	c.ctx = ctx
	pos, err := c.parse("sdmux", args)
	if errors.Is(err, flag.ErrHelp) {
		fmt.Fprint(stdout, usage)
		return exitOK
	}
	if err != nil {
		if c.asJSON {
			_ = json.NewEncoder(stderr).Encode(jsonError{Error: err.Error(), Kind: "usage", Exit: exitUsage})
			return exitUsage
		}
		fmt.Fprintf(stderr, "sdmux: %v\n\n%s", err, usage)
		return exitUsage
	}
	if len(pos) == 0 {
		if c.asJSON {
			_ = json.NewEncoder(stderr).Encode(jsonError{Error: "no command given", Kind: "usage", Exit: exitUsage})
			return exitUsage
		}
		fmt.Fprint(stderr, usage)
		return exitUsage
	}
	cmd, rest := pos[0], pos[1:]
	err = c.dispatch(ctx, cmd, rest)
	if err == nil {
		return exitOK
	}
	code := exitCode(err)
	msg := strings.TrimPrefix(err.Error(), "sdmux: ")
	if c.asJSON {
		// One JSON object on stderr, so a calling program gets the error kind
		// without parsing English. Progress lines (flash) look the same but
		// have "phase" instead of "error".
		enc := json.NewEncoder(stderr)
		_ = enc.Encode(jsonError{Error: msg, Kind: errorKind(err), Exit: code})
		return code
	}
	if code == exitUsage {
		fmt.Fprintf(stderr, "sdmux: %s\n\n%s", msg, usage)
		return code
	}
	fmt.Fprintf(stderr, "sdmux: %s\n", msg)
	return code
}

type jsonError struct {
	Error string `json:"error"`
	Kind  string `json:"kind"`
	Exit  int    `json:"exit"`
}

func exitCode(err error) int {
	var ue usageError
	switch {
	case errors.As(err, &ue):
		return exitUsage
	case errors.Is(err, sdmux.ErrNotFound), errors.Is(err, sdmux.ErrAmbiguous):
		return exitNotFound
	case errors.Is(err, sdmux.ErrBusy):
		return exitBusy
	case errors.Is(err, sdmux.ErrPermission):
		return exitPerm
	}
	return exitErr
}

// errorKinds names each library error for --json output. The names are part
// of the command-line contract (cliAPI): add new ones freely, never rename.
var errorKinds = []struct {
	err  error
	kind string
}{
	{sdmux.ErrNotFound, "not_found"},
	{sdmux.ErrAmbiguous, "ambiguous"},
	{sdmux.ErrNoReader, "no_reader"},
	{sdmux.ErrNoMedia, "no_media"},
	{sdmux.ErrBusy, "busy"},
	{sdmux.ErrPermission, "permission"},
	{sdmux.ErrMounted, "mounted"},
	{sdmux.ErrImageTooLarge, "image_too_large"},
	{sdmux.ErrBadImage, "bad_image"},
	{sdmux.ErrVerifyFailed, "verify_failed"},
	{sdmux.ErrRouteMismatch, "route_mismatch"},
	{sdmux.ErrDisconnected, "disconnected"},
	{sdmux.ErrUnsupported, "unsupported"},
	{sdmux.ErrClosed, "closed"},
	{context.Canceled, "canceled"},
	{context.DeadlineExceeded, "timeout"},
}

func errorKind(err error) string {
	var ue usageError
	if errors.As(err, &ue) {
		return "usage"
	}
	for _, k := range errorKinds {
		if errors.Is(err, k.err) {
			return k.kind
		}
	}
	return "error"
}

type usageError string

func (e usageError) Error() string { return string(e) }

func (c *cli) dispatch(ctx context.Context, cmd string, args []string) error {
	switch cmd {
	case "help", "-h", "--help":
		fmt.Fprint(c.stdout, usage)
		return nil
	case "version":
		if c.asJSON {
			return c.printJSON(versionInfo())
		}
		fmt.Fprintln(c.stdout, "sdmux", versionInfo().Version)
		return nil
	case "list", "ls":
		return c.cmdList(ctx)
	case "status":
		return c.withBoard(ctx, c.cmdStatus)
	case "reader", "host":
		return c.withBoard(ctx, func(ctx context.Context, b *sdmux.Board) error { return c.cmdSwitch(ctx, b, sdmux.RouteReader) })
	case "target", "dut":
		return c.withBoard(ctx, func(ctx context.Context, b *sdmux.Board) error { return c.cmdSwitch(ctx, b, sdmux.RouteTarget) })
	case "switch":
		if len(args) != 1 {
			return usageError("switch needs a route: reader or target")
		}
		r, err := sdmux.ParseRoute(args[0])
		if err != nil {
			return usageError(err.Error())
		}
		return c.withBoard(ctx, func(ctx context.Context, b *sdmux.Board) error { return c.cmdSwitch(ctx, b, r) })
	case "wait":
		return c.withBoard(ctx, c.cmdWait)
	case "flash", "write":
		if len(args) != 1 {
			return usageError("flash needs exactly one image")
		}
		return c.withBoard(ctx, func(ctx context.Context, b *sdmux.Board) error { return c.cmdFlash(ctx, b, args[0]) })
	case "console", "con":
		return c.withBoard(ctx, c.cmdConsole)
	case "doctor":
		return c.cmdDoctor(ctx)
	case "setup":
		return c.cmdSetup(ctx)
	case "gpio":
		return c.withBoard(ctx, func(ctx context.Context, b *sdmux.Board) error { return c.cmdGPIO(ctx, b, args) })
	case "sim":
		return c.cmdSim(ctx, args)
	}
	return usageError(fmt.Sprintf("unknown command %q", cmd))
}

func (c *cli) system() (*sdmux.System, error) {
	if c.simDir != "" {
		return sdmux.Simulator(c.simDir)
	}
	return sdmux.Native(), nil
}

func (c *cli) withBoard(ctx context.Context, fn func(context.Context, *sdmux.Board) error) error {
	sys, err := c.system()
	if err != nil {
		return err
	}
	b, err := sys.Open(ctx, c.board)
	if err != nil {
		return err
	}
	defer b.Close()
	return fn(ctx, b)
}

type versionJSON struct {
	Version  string `json:"version"`            // release tag (v0.1.0) or git describe output
	API      int    `json:"api"`                // command-line contract level (cliAPI)
	Commit   string `json:"commit,omitempty"`   // git commit the binary was built from
	Modified bool   `json:"modified,omitempty"` // built from uncommitted changes
	Go       string `json:"go"`
	OS       string `json:"os"`
	Arch     string `json:"arch"`
}

func versionInfo() versionJSON {
	v := versionJSON{Version: version, API: cliAPI, Go: runtime.Version(), OS: runtime.GOOS, Arch: runtime.GOARCH}
	if commit != "" {
		v.Commit, v.Modified = commit, modified == "true"
		return v
	}
	if bi, ok := debug.ReadBuildInfo(); ok {
		// "go install github.com/bretmlw/sdmux/cmd/sdmux@v0.2.0" records the
		// module version; a build from a checkout records "(devel)".
		if version == "dev" && bi.Main.Version != "" && bi.Main.Version != "(devel)" {
			v.Version = bi.Main.Version
		}
		for _, s := range bi.Settings {
			switch s.Key {
			case "vcs.revision":
				v.Commit = s.Value
			case "vcs.modified":
				v.Modified = s.Value == "true"
			}
		}
	}
	return v
}

func (c *cli) printJSON(v any) error {
	enc := json.NewEncoder(c.stdout)
	enc.SetIndent("", "  ")
	return enc.Encode(v)
}

func (c *cli) cmdList(ctx context.Context) error {
	sys, err := c.system()
	if err != nil {
		return err
	}
	var boards []sdmux.Info
	if c.all {
		boards, err = sys.ListAll(ctx)
	} else {
		boards, err = sys.List(ctx)
	}
	if err != nil {
		return err
	}
	if c.asJSON {
		if boards == nil {
			boards = []sdmux.Info{}
		}
		return c.printJSON(boards)
	}
	if len(boards) == 0 {
		fmt.Fprintln(c.stderr, "no boards found (try: sdmux list --all, sdmux doctor)")
		return nil
	}
	for _, b := range boards {
		reader := "no reader"
		if b.Reader != nil {
			reader = "reader " + b.Reader.Path
		}
		port := b.ConsolePort
		if port == "" {
			port = "(no serial port)"
		}
		fmt.Fprintf(c.stdout, "%-20s %-28s %s\n", b.Serial, port, reader)
		for _, w := range b.Warnings {
			fmt.Fprintf(c.stdout, "%-20s   warning: %s\n", "", w)
		}
	}
	return nil
}

func (c *cli) cmdStatus(ctx context.Context, b *sdmux.Board) error {
	st, err := b.Status(ctx)
	if err != nil {
		return err
	}
	if c.asJSON {
		return c.printJSON(struct {
			Board string `json:"board"`
			sdmux.Status
		}{b.Serial(), st})
	}
	fmt.Fprintf(c.stdout, "board:   %s\n", b.Serial())
	fmt.Fprintf(c.stdout, "console: %s\n", b.Info().ConsolePort)
	fmt.Fprintf(c.stdout, "card on: %s\n", st.Route)
	fmt.Fprintf(c.stdout, "card:    %s\n", map[bool]string{true: "present", false: "socket empty"}[st.CardPresent])
	switch {
	case st.Media != nil:
		fmt.Fprintf(c.stdout, "disk:    %s (%s)\n", st.Media.Path, humanBytes(st.Media.Size))
	case st.Route == sdmux.RouteReader:
		fmt.Fprintln(c.stdout, "disk:    not visible yet")
	}
	fmt.Fprintf(c.stdout, "pins:    %08b (GPIO.7..0)\n", st.Pins)
	return nil
}

func (c *cli) cmdSwitch(ctx context.Context, b *sdmux.Board, r sdmux.Route) error {
	if err := b.SetRoute(ctx, r); err != nil {
		return err
	}
	if !c.asJSON {
		fmt.Fprintf(c.stderr, "card switched to the %s\n", r)
	}
	return nil
}

func (c *cli) cmdWait(ctx context.Context, b *sdmux.Board) error {
	if c.doSw {
		if err := b.SetRoute(ctx, sdmux.RouteReader); err != nil {
			return err
		}
	}
	d, err := b.WaitForMedia(ctx, c.timeout)
	if err != nil {
		return err
	}
	if c.asJSON {
		return c.printJSON(d)
	}
	fmt.Fprintln(c.stdout, d.Path)
	return nil
}

// confirm asks before something that cannot be taken back, unless --yes was
// given. Without a terminal to ask on, it refuses.
func (c *cli) confirm(action, prompt string) error {
	if c.yes {
		return nil
	}
	if !isTerminal(c.stdin) {
		return fmt.Errorf("refusing to %s without confirmation; pass --yes", action)
	}
	fmt.Fprintf(c.stderr, "%s Continue? [y/N] ", prompt)
	var answer string
	fmt.Fscanln(c.stdin, &answer)
	if c.ctx != nil && c.ctx.Err() != nil {
		return c.ctx.Err() // Ctrl-C at the prompt
	}
	if a := strings.ToLower(strings.TrimSpace(answer)); a != "y" && a != "yes" {
		return errors.New("cancelled")
	}
	return nil
}

func (c *cli) cmdFlash(ctx context.Context, b *sdmux.Board, path string) error {
	var img *sdmux.Image
	var err error
	if path == "-" {
		img, err = sdmux.NewImage(c.stdin, -1)
	} else {
		img, err = sdmux.OpenImage(path)
	}
	if err != nil {
		return err
	}
	defer img.Close()

	if err := c.confirm("flash", fmt.Sprintf("This switches the card on board %s to the reader and overwrites it with %s.\n"+
		"The target should be powered off.", b.Serial(), img.Name)); err != nil {
		return err
	}

	pr := newProgress(c.stderr, !c.asJSON && isTerminal(c.stderr), c.asJSON)
	res, err := b.Flash(ctx, img, sdmux.FlashOptions{
		Verify:         c.verify,
		SwitchToTarget: !c.stay,
		MediaTimeout:   c.timeout,
		Unmount:        c.unmount,
		Progress:       pr.update,
	})
	pr.finish()
	if err != nil {
		return err
	}
	if c.asJSON {
		return c.printJSON(struct {
			Board string `json:"board"`
			*sdmux.FlashResult
		}{b.Serial(), res})
	}
	verified := ""
	if res.Verified {
		verified = ", verified"
	}
	fmt.Fprintf(c.stdout, "wrote %s to %s in %s (%s/s%s); card is on the %s\nsha256 %s\n",
		humanBytes(res.ImageSize), res.Disk.Name, res.Duration.Round(time.Second),
		humanBytes(int64(float64(res.ImageSize)/res.Duration.Seconds())), verified, res.Route, res.SHA256)
	return nil
}

func (c *cli) cmdGPIO(ctx context.Context, b *sdmux.Board, args []string) error {
	switch len(args) {
	case 0:
		p, err := b.Pins(ctx)
		if err != nil {
			return err
		}
		names := map[int]string{
			sdmux.PinLEDTX: "TX LED", sdmux.PinLEDRX: "RX LED", sdmux.PinCardDetect: "card detect (low = card)",
			sdmux.PinReaderGPIO: "GL823K GPIO", sdmux.PinSDSwitch: "SD_SW (high = target)",
		}
		for i := 0; i < 7; i++ {
			fmt.Fprintf(c.stdout, "GPIO.%d  %d  %s\n", i, p>>i&1, names[i])
		}
		return nil
	case 2:
		pin, err := strconv.Atoi(args[0])
		if err != nil || pin < 0 || pin > 6 {
			return usageError("pin must be 0-6")
		}
		v, err := strconv.Atoi(args[1])
		if err != nil || (v != 0 && v != 1) {
			return usageError("value must be 0 or 1")
		}
		return b.SetPins(ctx, 1<<pin, uint8(v<<pin))
	}
	return usageError("gpio takes no arguments or PIN VALUE")
}

func (c *cli) cmdSim(ctx context.Context, args []string) error {
	if c.simDir == "" {
		return usageError("sim commands need --sim DIR")
	}
	if len(args) == 0 {
		return usageError("sim needs init or card")
	}
	s, err := sdmux.NewSim(c.simDir)
	if err != nil {
		return err
	}
	switch args[0] {
	case "init":
		size, err := parseSize(c.cardSize)
		if err != nil {
			return usageError(err.Error())
		}
		var boards []sdmux.SimBoard
		for i := 0; i < c.simBoards; i++ {
			boards = append(boards, sdmux.SimBoard{CardSize: size, NoCard: c.noCard})
		}
		if err := s.Reset(boards...); err != nil {
			return err
		}
		fmt.Fprintf(c.stderr, "simulator in %s: %d board(s), %s card(s)\n", c.simDir, len(boards), humanBytes(size))
		return nil
	case "card":
		if len(args) != 2 || (args[1] != "in" && args[1] != "out") {
			return usageError("sim card in|out")
		}
		sys := s.System()
		b, err := sys.Open(ctx, c.board)
		if err != nil {
			return err
		}
		defer b.Close()
		return s.SetCard(b.Serial(), args[1] == "in")
	}
	return usageError("sim needs init or card")
}

func parseSize(s string) (int64, error) {
	mult := int64(1)
	switch {
	case strings.HasSuffix(s, "G"):
		mult, s = 1<<30, strings.TrimSuffix(s, "G")
	case strings.HasSuffix(s, "M"):
		mult, s = 1<<20, strings.TrimSuffix(s, "M")
	}
	n, err := strconv.ParseInt(s, 10, 64)
	if err != nil || n <= 0 {
		return 0, fmt.Errorf("bad size %q (use e.g. 512M or 8G)", s)
	}
	return n * mult, nil
}

func humanBytes(n int64) string {
	const unit = 1024
	if n < unit {
		return fmt.Sprintf("%d B", n)
	}
	div, exp := int64(unit), 0
	for m := n / unit; m >= unit; m /= unit {
		div *= unit
		exp++
	}
	return fmt.Sprintf("%.1f %ciB", float64(n)/float64(div), "KMGTPE"[exp])
}
