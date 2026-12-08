package sdmux

import _ "embed"

// LinuxUdevRulesFile is the name to install LinuxUdevRules under, in
// /etc/udev/rules.d.
const LinuxUdevRulesFile = "60-sdmux.rules"

//go:embed udev/60-sdmux.rules
var linuxUdevRules string

// LinuxUdevRules returns the udev rules that let normal users switch the card
// on Linux and keep the CP2102N out of USB autosuspend (docs/PLATFORMS.md).
func LinuxUdevRules() string { return linuxUdevRules }
