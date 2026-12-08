package main

import (
	"encoding/json"
	"fmt"
	"io"
	"time"

	"github.com/bretmlw/sdmux"
	"golang.org/x/term"
)

func isTerminal(f any) bool {
	if fd, ok := f.(interface{ Fd() uintptr }); ok {
		return term.IsTerminal(int(fd.Fd()))
	}
	return false
}

// progress prints flash progress: a redrawn line on a terminal, one JSON
// object per line with --json, otherwise one line per phase and per 10%.
type progress struct {
	w       io.Writer
	tty     bool
	json    bool
	phase   sdmux.Phase
	start   time.Time
	last    time.Time
	lastPct int64
	drawn   bool
}

func newProgress(w io.Writer, tty, asJSON bool) *progress {
	return &progress{w: w, tty: tty && !asJSON, json: asJSON}
}

// progressJSON is one --json progress line on stderr. Part of the
// command-line contract (cliAPI).
type progressJSON struct {
	Phase sdmux.Phase `json:"phase"`
	Bytes int64       `json:"bytes"`
	Total int64       `json:"total"` // -1 while unknown (compressed image)
	Disk  string      `json:"disk,omitempty"`
}

// updateJSON writes a line on every phase change, then at most one a second
// while writing or verifying, plus the final one of each.
func (p *progress) updateJSON(u sdmux.Progress) {
	now := time.Now()
	if u.Phase == p.phase && u.Bytes != u.Total && now.Sub(p.last) < time.Second {
		return
	}
	p.phase, p.last = u.Phase, now
	line := progressJSON{Phase: u.Phase, Bytes: u.Bytes, Total: u.Total}
	if u.Disk != nil {
		line.Disk = u.Disk.Path
	}
	_ = json.NewEncoder(p.w).Encode(line)
}

var phaseText = map[sdmux.Phase]string{
	sdmux.PhaseSwitching: "switching the card to the reader",
	sdmux.PhaseWaiting:   "waiting for the card to appear",
	sdmux.PhasePreparing: "unmounting and opening the card",
	sdmux.PhaseWriting:   "writing",
	sdmux.PhaseSyncing:   "flushing to the card",
	sdmux.PhaseVerifying: "verifying",
	sdmux.PhaseReturning: "switching the card back to the target",
}

func (p *progress) update(u sdmux.Progress) {
	if p.json {
		p.updateJSON(u)
		return
	}
	now := time.Now()
	if u.Phase != p.phase {
		if p.drawn {
			fmt.Fprintln(p.w)
			p.drawn = false
		}
		p.phase, p.start, p.lastPct = u.Phase, now, -1
		if u.Phase == sdmux.PhaseDone {
			return
		}
		if u.Phase == sdmux.PhasePreparing && u.Disk != nil {
			fmt.Fprintf(p.w, "%s (%s, %s)\n", phaseText[u.Phase], u.Disk.Path, humanBytes(u.Disk.Size))
		} else if u.Phase != sdmux.PhaseWriting && u.Phase != sdmux.PhaseVerifying {
			fmt.Fprintln(p.w, phaseText[u.Phase])
		}
	}
	if u.Phase != sdmux.PhaseWriting && u.Phase != sdmux.PhaseVerifying {
		return
	}
	elapsed := now.Sub(p.start).Seconds()
	rate := 0.0
	if elapsed > 0 {
		rate = float64(u.Bytes) / elapsed
	}
	line := fmt.Sprintf("%-9s %10s", phaseText[u.Phase], humanBytes(u.Bytes))
	pct := int64(-1)
	if u.Total > 0 {
		pct = u.Bytes * 100 / u.Total
		line += fmt.Sprintf(" / %s  %3d%%", humanBytes(u.Total), pct)
		if rate > 0 && u.Bytes < u.Total {
			eta := time.Duration(float64(u.Total-u.Bytes) / rate * float64(time.Second))
			line += "  ETA " + eta.Round(time.Second).String()
		}
	}
	if rate > 0 {
		line += fmt.Sprintf("  %s/s", humanBytes(int64(rate)))
	}
	if p.tty {
		if now.Sub(p.last) < 200*time.Millisecond && u.Bytes != u.Total {
			return
		}
		p.last = now
		fmt.Fprintf(p.w, "\r%-78s", line)
		p.drawn = true
		return
	}
	// Not a terminal: a line every 10% (or every 256 MiB when the size is unknown).
	step := pct / 10
	if pct < 0 {
		step = u.Bytes / (256 << 20)
	}
	if step != p.lastPct {
		p.lastPct = step
		fmt.Fprintln(p.w, line)
	}
}

func (p *progress) finish() {
	if p.drawn {
		fmt.Fprintln(p.w)
		p.drawn = false
	}
}
