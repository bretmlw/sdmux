package main

import (
	"bytes"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/bretmlw/sdmux"
)

// newSim creates a simulator holding the given boards and returns its directory.
func newSim(t *testing.T, boards ...sdmux.SimBoard) string {
	t.Helper()
	dir := t.TempDir()
	s, err := sdmux.NewSim(dir)
	if err != nil {
		t.Fatal(err)
	}
	for i := range boards {
		if boards[i].CardSize == 0 {
			boards[i].CardSize = 64 << 20
		}
		if boards[i].MediaDelay == 0 {
			boards[i].MediaDelay = 5 * time.Millisecond
		}
	}
	if err := s.Reset(boards...); err != nil {
		t.Fatal(err)
	}
	return dir
}

func wantRoute(t *testing.T, sim, want string) {
	t.Helper()
	if r := runCLI(t, sim, "status"); !strings.Contains(r.stdout, "card on: "+want) {
		t.Errorf("card should be on the %s: %+v", want, r)
	}
}

func TestDoctorIsReadOnlyByDefault(t *testing.T) {
	sim := newSim(t, sdmux.SimBoard{})
	r := runCLI(t, sim, "doctor")
	if r.code != 0 || strings.Contains(r.stdout, "Switch test") {
		t.Errorf("doctor: %+v", r)
	}
	wantRoute(t, sim, "target")
}

func TestDoctorDeadCP2102N(t *testing.T) {
	sim := newSim(t, sdmux.SimBoard{NoBridge: true})
	r := runCLI(t, sim, "doctor")
	if r.code != exitNotFound {
		t.Errorf("exit code %d: %+v", r.code, r)
	}
	for _, want := range []string{
		"Possible board with no CP2102N",
		"hub:     1a86:8091",
		"reader:  05e3:0751",
		"the CP2102N is not",
		"USB devices this computer can see:",
	} {
		if !strings.Contains(r.stdout, want) {
			t.Errorf("output lacks %q:\n%s", want, r.stdout)
		}
	}
}

func TestDoctorHubOnly(t *testing.T) {
	sim := newSim(t, sdmux.SimBoard{NoBridge: true, NoReader: true})
	r := runCLI(t, sim, "doctor")
	if r.code != exitNotFound || !strings.Contains(r.stdout, "Only the hub is on USB") {
		t.Errorf("%+v", r)
	}
}

// A dead CP2102N on a second board must still be mentioned next to a good one,
// without failing the good one's checks.
func TestDoctorGoodBoardAndDeadBoard(t *testing.T) {
	sim := newSim(t, sdmux.SimBoard{}, sdmux.SimBoard{NoBridge: true})
	r := runCLI(t, sim, "doctor")
	if r.code != 0 || !strings.Contains(r.stdout, "Possible board with no CP2102N") {
		t.Errorf("%+v", r)
	}
}

func TestDoctorSwitch(t *testing.T) {
	sim := newSim(t, sdmux.SimBoard{})
	r := runCLI(t, sim, "doctor", "--switch", "--yes")
	if r.code != 0 {
		t.Fatalf("%+v", r)
	}
	for _, want := range []string{
		"card started on the target",
		"ok   to reader:",
		"ok   disk:",
		"ok   route held:",
		"ok   to target:",
		"ok   disk gone:",
		"ok   restored:",
	} {
		if !strings.Contains(r.stdout, want) {
			t.Errorf("output lacks %q:\n%s", want, r.stdout)
		}
	}
	wantRoute(t, sim, "target")
}

func TestDoctorSwitchNeedsConfirmation(t *testing.T) {
	sim := newSim(t, sdmux.SimBoard{})
	r := runCLI(t, sim, "doctor", "--switch")
	if r.code != exitErr || !strings.Contains(r.stderr, "--yes") || strings.Contains(r.stdout, "Switch test") {
		t.Errorf("%+v", r)
	}
	wantRoute(t, sim, "target")
}

func TestDoctorSwitchRestoresReader(t *testing.T) {
	sim := newSim(t, sdmux.SimBoard{})
	if r := runCLI(t, sim, "wait", "--switch", "--timeout", "5s"); r.code != 0 {
		t.Fatal(r)
	}
	r := runCLI(t, sim, "doctor", "--switch", "--yes")
	if r.code != 0 || !strings.Contains(r.stdout, "card is on the reader") {
		t.Errorf("%+v", r)
	}
	wantRoute(t, sim, "reader")
}

func TestDoctorSwitchNoCard(t *testing.T) {
	sim := newSim(t, sdmux.SimBoard{NoCard: true})
	r := runCLI(t, sim, "doctor", "--switch", "--yes", "--timeout", "300ms")
	if r.code != 0 || !strings.Contains(r.stdout, "--   disk:") || !strings.Contains(r.stdout, "insert a card") {
		t.Errorf("%+v", r)
	}
	wantRoute(t, sim, "target")
}

// Every failure must still leave the card where it started.
func TestDoctorSwitchFailures(t *testing.T) {
	cases := map[string]struct {
		board sdmux.SimBoard
		want  string
	}{
		"disk never appears": {sdmux.SimBoard{MediaDelay: time.Hour}, "FAIL disk:"},
		"reader missing":     {sdmux.SimBoard{NoReader: true}, "FAIL disk:"},
		"route falls back":   {sdmux.SimBoard{RouteRevertAfter: 600 * time.Millisecond}, "FAIL"},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			sim := newSim(t, tc.board)
			r := runCLI(t, sim, "doctor", "--switch", "--yes", "--timeout", "300ms")
			if r.code != exitErr || !strings.Contains(r.stdout, tc.want) || !strings.Contains(r.stderr, "some checks failed") {
				t.Errorf("%+v", r)
			}
			wantRoute(t, sim, "target")
		})
	}
}

func TestDoctorSwitchRefusesWrongChip(t *testing.T) {
	sim := newSim(t, sdmux.SimBoard{PartNumber: 0x02})
	r := runCLI(t, sim, "doctor", "--switch", "--yes")
	if r.code != exitErr || !strings.Contains(r.stderr, "not switching") || strings.Contains(r.stdout, "Switch test") {
		t.Errorf("%+v", r)
	}
}

func TestDoctorSwitchTwoBoardsNeedsSerial(t *testing.T) {
	sim := newSim(t, sdmux.SimBoard{}, sdmux.SimBoard{})
	if r := runCLI(t, sim, "doctor", "--switch", "--yes"); r.code != exitNotFound || strings.Contains(r.stdout, "Switch test") {
		t.Errorf("no serial: %+v", r)
	}
	if r := runCLI(t, sim, "doctor", "--switch", "--yes", "-b", "SIM0002"); r.code != 0 || !strings.Contains(r.stdout, "board SIM0002") {
		t.Errorf("with serial: %+v", r)
	}
}

func TestDoctorSwitchBoardBusy(t *testing.T) {
	dir := t.TempDir()
	s, err := sdmux.NewSim(dir)
	if err != nil {
		t.Fatal(err)
	}
	b, err := s.System().Open(t.Context(), "")
	if err != nil {
		t.Fatal(err)
	}
	defer b.Close()
	if err := b.TryLock(); err != nil {
		t.Fatal(err)
	}
	if r := runCLI(t, dir, "doctor", "--switch", "--yes"); r.code != exitBusy || strings.Contains(r.stdout, "Switch test") {
		t.Errorf("%+v", r)
	}
}

// testSetup returns a linuxSetup rooted in a temp dir, recording udevadm calls.
func testSetup(t *testing.T) (linuxSetup, *[]string) {
	t.Helper()
	var calls []string
	return linuxSetup{
		rulesDir: t.TempDir(),
		run: func(name string, args ...string) error {
			calls = append(calls, name+" "+strings.Join(args, " "))
			return nil
		},
		userName: "alice",
		hasGroup: func(g string) bool { return g == "plugdev" || g == "dialout" },
		inGroup:  func(u, g string) bool { return false },
	}, &calls
}

func testCLI() (*cli, *bytes.Buffer, *bytes.Buffer) {
	var out, errb bytes.Buffer
	return &cli{stdin: strings.NewReader(""), stdout: &out, stderr: &errb}, &out, &errb
}

func TestSetupInstallsRule(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("Unix file modes; the udev rule is only installed on Linux")
	}
	s, calls := testSetup(t)
	c, out, _ := testCLI()
	if err := c.setupLinux(s); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(s.rulesDir, sdmux.LinuxUdevRulesFile)
	got, err := os.ReadFile(path)
	if err != nil || string(got) != sdmux.LinuxUdevRules() {
		t.Fatalf("rule file: %v\n%s", err, got)
	}
	if fi, _ := os.Stat(path); fi.Mode().Perm() != 0o644 {
		t.Errorf("mode %v", fi.Mode())
	}
	if entries, _ := os.ReadDir(s.rulesDir); len(entries) != 1 {
		t.Errorf("left files behind: %v", entries)
	}
	if len(*calls) != 2 || !strings.Contains((*calls)[0], "--reload") || !strings.Contains((*calls)[1], "idVendor=10c4") {
		t.Errorf("udevadm calls: %q", *calls)
	}
	if !strings.Contains(out.String(), "sudo usermod -aG plugdev,dialout alice") {
		t.Errorf("group advice:\n%s", out)
	}
	if strings.Contains(out.String(), "usermod -aG plugdev,dialout,disk") {
		t.Error("must not advise joining the disk group by default")
	}
}

func TestSetupRerunChangesNothing(t *testing.T) {
	s, _ := testSetup(t)
	c, out, _ := testCLI()
	if err := c.setupLinux(s); err != nil {
		t.Fatal(err)
	}
	out.Reset()
	if err := c.setupLinux(s); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out.String(), "already up to date") {
		t.Errorf("%s", out)
	}
	if entries, _ := os.ReadDir(s.rulesDir); len(entries) != 1 {
		t.Errorf("rerun left extra files: %v", entries)
	}
}

// A rule with local edits must never be silently overwritten.
func TestSetupKeepsEditedRule(t *testing.T) {
	s, _ := testSetup(t)
	path := filepath.Join(s.rulesDir, sdmux.LinuxUdevRulesFile)
	const edited = "# my edits\n"
	if err := os.WriteFile(path, []byte(edited), 0o644); err != nil {
		t.Fatal(err)
	}
	c, _, _ := testCLI()
	if err := c.setupLinux(s); err == nil || !strings.Contains(err.Error(), "--yes") {
		t.Fatalf("without --yes: %v", err)
	}
	if got, _ := os.ReadFile(path); string(got) != edited {
		t.Fatalf("overwritten without --yes: %s", got)
	}

	c, _, _ = testCLI()
	c.yes = true
	if err := c.setupLinux(s); err != nil {
		t.Fatal(err)
	}
	if got, _ := os.ReadFile(path); string(got) != sdmux.LinuxUdevRules() {
		t.Errorf("not replaced: %s", got)
	}
	if got, _ := os.ReadFile(path + ".bak"); string(got) != edited {
		t.Errorf("backup: %s", got)
	}
}

func TestSetupNeedsPermission(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("Unix file modes; the udev rule is only installed on Linux")
	}
	if os.Geteuid() == 0 {
		t.Skip("root can write anywhere")
	}
	s, calls := testSetup(t)
	os.Chmod(s.rulesDir, 0o555)
	defer os.Chmod(s.rulesDir, 0o755)
	c, _, _ := testCLI()
	err := c.setupLinux(s)
	if !errors.Is(err, sdmux.ErrPermission) || !strings.Contains(err.Error(), "sudo") {
		t.Errorf("error: %v", err)
	}
	if len(*calls) != 0 {
		t.Errorf("reloaded udev after failing: %q", *calls)
	}
}

func TestSetupReloadFailureIsOnlyAWarning(t *testing.T) {
	s, _ := testSetup(t)
	s.run = func(string, ...string) error { return errors.New("no udevadm") }
	c, _, errb := testCLI()
	if err := c.setupLinux(s); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(errb.String(), "Replug the board") {
		t.Errorf("%s", errb)
	}
}

func TestSetupGroupAdvice(t *testing.T) {
	t.Run("arch uses uucp and has no plugdev", func(t *testing.T) {
		s, _ := testSetup(t)
		s.hasGroup = func(g string) bool { return g == "uucp" }
		c, out, _ := testCLI()
		if err := c.setupLinux(s); err != nil {
			t.Fatal(err)
		}
		for _, want := range []string{"groupadd --system plugdev", "usermod -aG plugdev,uucp alice"} {
			if !strings.Contains(out.String(), want) {
				t.Errorf("lacks %q:\n%s", want, out)
			}
		}
	})
	t.Run("already in both", func(t *testing.T) {
		s, _ := testSetup(t)
		s.inGroup = func(u, g string) bool { return true }
		c, out, _ := testCLI()
		if err := c.setupLinux(s); err != nil {
			t.Fatal(err)
		}
		if strings.Contains(out.String(), "usermod") || !strings.Contains(out.String(), "already in plugdev and dialout") {
			t.Errorf("%s", out)
		}
	})
	t.Run("user unknown", func(t *testing.T) {
		s, _ := testSetup(t)
		s.userName = ""
		c, out, _ := testCLI()
		if err := c.setupLinux(s); err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(out.String(), `usermod -aG plugdev,dialout "$USER"`) {
			t.Errorf("%s", out)
		}
	})
}

func TestSetupPrint(t *testing.T) {
	r := runCLI(t, t.TempDir(), "setup", "--print")
	if r.code != 0 || r.stdout != sdmux.LinuxUdevRules() || !strings.Contains(r.stdout, `ATTR{idVendor}=="10c4"`) {
		t.Errorf("%+v", r)
	}
}
