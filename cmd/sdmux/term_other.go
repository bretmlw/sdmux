//go:build !windows

package main

import "io"

func enableVirtualTerminal(w io.Writer) {}
