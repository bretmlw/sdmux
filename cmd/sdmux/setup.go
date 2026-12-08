package main

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"os/user"
	"path/filepath"
	"runtime"
	"slices"
	"strings"

	"github.com/bretmlw/sdmux"
)

// linuxSetup is what installing the udev rule touches, so tests can replace it.
type linuxSetup struct {
	rulesDir string
	run      func(name string, args ...string) error
	// userName is who the group advice is for; "" if unknown.
	userName string
	hasGroup func(group string) bool
	inGroup  func(userName, group string) bool
}

func hostLinuxSetup() linuxSetup {
	return linuxSetup{
		rulesDir: "/etc/udev/rules.d",
		run: func(name string, args ...string) error {
			out, err := exec.Command(name, args...).CombinedOutput()
			if err != nil {
				return fmt.Errorf("%s %s: %w: %s", name, strings.Join(args, " "), err, strings.TrimSpace(string(out)))
			}
			return nil
		},
		userName: os.Getenv("SUDO_USER"),
		hasGroup: func(group string) bool {
			_, err := user.LookupGroup(group)
			return err == nil
		},
		inGroup: func(userName, group string) bool {
			u, err := user.Lookup(userName)
			if err != nil {
				return false
			}
			g, err := user.LookupGroup(group)
			if err != nil {
				return false
			}
			ids, err := u.GroupIds()
			return err == nil && slices.Contains(ids, g.Gid)
		},
	}
}

// cmdSetup installs what this OS needs to use a board without being root.
func (c *cli) cmdSetup(ctx context.Context) error {
	if c.printRules {
		fmt.Fprint(c.stdout, sdmux.LinuxUdevRules())
		return nil
	}
	switch runtime.GOOS {
	case "linux":
		return c.setupLinux(hostLinuxSetup())
	case "darwin":
		fmt.Fprintln(c.stdout, "Nothing to install on macOS: the built-in CP210x driver is enough.\n"+
			"Flashing needs sudo.")
		return nil
	case "windows":
		fmt.Fprintln(c.stdout, "On Windows, switching the card needs Silicon Labs' CP210xRuntime.dll next to\n"+
			"sdmux.exe, and the CP210x VCP driver (Windows Update normally installs it).\n"+
			"Flashing needs an Administrator prompt.")
		return nil
	}
	return sdmux.ErrUnsupported
}

// setupLinux installs the udev rule, reloads udev and says what is left to do.
// It does not change group memberships: that is the administrator's call, and
// the "disk" group in particular gives write access to every disk.
func (c *cli) setupLinux(s linuxSetup) error {
	path := filepath.Join(s.rulesDir, sdmux.LinuxUdevRulesFile)
	rules := sdmux.LinuxUdevRules()
	current, err := os.ReadFile(path)
	switch {
	case err == nil && string(current) == rules:
		fmt.Fprintf(c.stdout, "%s is already up to date\n", path)
	case err != nil && !errors.Is(err, os.ErrNotExist):
		return fmt.Errorf("reading %s: %w", path, err)
	default:
		backup := ""
		if err == nil {
			// It may hold local edits, such as the reader rule filled in.
			backup = path + ".bak"
			if err := c.confirm("replace "+path, fmt.Sprintf("%s differs from this version's rule (it may have local edits).\n"+
				"It will be kept as %s.", path, backup)); err != nil {
				return err
			}
		}
		if err := writeRules(path, backup, current, rules); err != nil {
			return err
		}
		fmt.Fprintf(c.stdout, "installed %s\n", path)
		if backup != "" {
			fmt.Fprintf(c.stdout, "previous version kept as %s\n", backup)
		}
	}

	if err := s.reloadUdev(); err != nil {
		fmt.Fprintf(c.stderr, "warning: could not reload udev (%v)\nReplug the board, or reboot, for the rule to take effect.\n", err)
	} else {
		fmt.Fprintln(c.stdout, "reloaded udev; a board that is already plugged in has the new rule")
	}
	s.printGroupAdvice(c)
	return nil
}

func (s linuxSetup) reloadUdev() error {
	if err := s.run("udevadm", "control", "--reload"); err != nil {
		return err
	}
	return s.run("udevadm", "trigger", "--subsystem-match=usb", "--attr-match=idVendor=10c4")
}

// writeRules replaces path atomically. current is the old content, saved to
// backup first if backup is not empty.
func writeRules(path, backup string, current []byte, rules string) error {
	denied := func(err error) error {
		if errors.Is(err, os.ErrPermission) {
			return fmt.Errorf("%w: cannot write %s; run this with sudo", sdmux.ErrPermission, path)
		}
		return fmt.Errorf("writing %s: %w", path, err)
	}
	if backup != "" {
		if err := os.WriteFile(backup, current, 0o644); err != nil {
			return denied(err)
		}
	}
	// The temporary name does not end in .rules, so udev never reads it.
	tmp, err := os.CreateTemp(filepath.Dir(path), ".sdmux-rules-*")
	if err != nil {
		return denied(err)
	}
	defer os.Remove(tmp.Name())
	_, err = tmp.WriteString(rules)
	if err == nil {
		err = tmp.Chmod(0o644)
	}
	if cerr := tmp.Close(); err == nil {
		err = cerr
	}
	if err == nil {
		err = os.Rename(tmp.Name(), path)
	}
	if err != nil {
		return denied(err)
	}
	return nil
}

// printGroupAdvice says which groups are still needed. The rule's uaccess tag
// covers the user at the local seat; plugdev is for everyone else, such as
// users logged in over SSH.
func (s linuxSetup) printGroupAdvice(c *cli) {
	out := c.stdout
	console := "dialout"
	if !s.hasGroup(console) && s.hasGroup("uucp") {
		console = "uucp" // Arch and its derivatives
	}
	who := s.userName
	if who == "" {
		who = `"$USER"`
	}
	var missing []string
	for _, g := range []string{"plugdev", console} {
		if s.userName == "" || !s.inGroup(s.userName, g) {
			missing = append(missing, g)
		}
	}
	fmt.Fprintln(out)
	if len(missing) == 0 {
		fmt.Fprintf(out, "%s is already in plugdev and %s.\n", who, console)
	} else {
		fmt.Fprintln(out, "To switch the card from any login and open the console, run these, then log in again:")
		newGroup := !s.hasGroup("plugdev")
		if newGroup {
			fmt.Fprintln(out, "  sudo groupadd --system plugdev")
		}
		fmt.Fprintf(out, "  sudo usermod -aG %s %s\n", strings.Join(missing, ","), who)
		if newGroup {
			// udev resolves group names when it loads the rules.
			fmt.Fprintln(out, "  sudo sdmux setup        # again, so udev picks up the new group")
		}
	}
	fmt.Fprintln(out, "\nFlashing needs sudo, or the disk group, which gives write access to every disk\non this computer.")
}
