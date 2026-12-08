package main

import (
	"bytes"
	"compress/gzip"
	"context"
	"encoding/json"
	"math/rand"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

type result struct {
	code           int
	stdout, stderr string
}

func runCLI(t *testing.T, sim string, args ...string) result {
	t.Helper()
	var out, errb bytes.Buffer
	code := run(context.Background(), append([]string{"--sim", sim}, args...), strings.NewReader(""), &out, &errb)
	return result{code, out.String(), errb.String()}
}

func TestCLI(t *testing.T) {
	sim := t.TempDir()
	if r := runCLI(t, sim, "sim", "init", "--card-size", "64M"); r.code != 0 {
		t.Fatalf("sim init: %+v", r)
	}

	r := runCLI(t, sim, "list", "--json")
	var boards []map[string]any
	if r.code != 0 || json.Unmarshal([]byte(r.stdout), &boards) != nil || len(boards) != 1 || boards[0]["serial"] != "SIM0001" {
		t.Fatalf("list: %+v", r)
	}

	r = runCLI(t, sim, "status")
	if r.code != 0 || !strings.Contains(r.stdout, "card on: target") {
		t.Errorf("status: %+v", r)
	}

	img := filepath.Join(t.TempDir(), "test.img")
	data := bytes.Repeat([]byte("sdmux test image "), 100_000)
	os.WriteFile(img, data, 0o644)

	// Without --yes and without a terminal it must refuse.
	if r := runCLI(t, sim, "flash", img); r.code != 1 || !strings.Contains(r.stderr, "--yes") {
		t.Errorf("flash without --yes: %+v", r)
	}
	r = runCLI(t, sim, "flash", img, "--yes", "--verify", "--json")
	var fr map[string]any
	if r.code != 0 || json.Unmarshal([]byte(r.stdout), &fr) != nil || fr["verified"] != true || fr["route"] != "target" {
		t.Fatalf("flash: %+v", r)
	}
	card, _ := os.ReadFile(filepath.Join(sim, "SIM0001.img"))
	if !bytes.Equal(card[:len(data)], data) {
		t.Error("card does not hold the image")
	}

	if r := runCLI(t, sim, "reader"); r.code != 0 {
		t.Errorf("reader: %+v", r)
	}
	r = runCLI(t, sim, "wait", "--timeout", "5s")
	if r.code != 0 || !strings.HasSuffix(strings.TrimSpace(r.stdout), "SIM0001.img") {
		t.Errorf("wait: %+v", r)
	}
	r = runCLI(t, sim, "gpio")
	if r.code != 0 || !strings.Contains(r.stdout, "GPIO.5  0  SD_SW") || !strings.Contains(r.stdout, "GPIO.3  0  card detect") {
		t.Errorf("gpio: %+v", r)
	}
	if r := runCLI(t, sim, "target"); r.code != 0 {
		t.Errorf("target: %+v", r)
	}

	if r := runCLI(t, sim, "sim", "card", "out"); r.code != 0 {
		t.Errorf("sim card out: %+v", r)
	}
	r = runCLI(t, sim, "wait", "--switch", "--timeout", "300ms")
	if r.code != 1 || !strings.Contains(r.stderr, "empty socket") {
		t.Errorf("wait without a card: %+v", r)
	}

	if r := runCLI(t, sim, "doctor"); r.code != 0 || !strings.Contains(r.stdout, "ok   part number:") {
		t.Errorf("doctor: %+v", r)
	}
	if r := runCLI(t, sim, "-b", "nope", "status"); r.code != exitNotFound {
		t.Errorf("unknown board: %+v", r)
	}
	if r := runCLI(t, sim, "frobnicate"); r.code != exitUsage {
		t.Errorf("unknown command: %+v", r)
	}
}

// The version command's JSON is what callers check before relying on the
// command-line contract.
func TestVersionJSON(t *testing.T) {
	r := runCLI(t, t.TempDir(), "version", "--json")
	var v struct {
		Version string `json:"version"`
		API     int    `json:"api"`
		OS      string `json:"os"`
	}
	if r.code != 0 || json.Unmarshal([]byte(r.stdout), &v) != nil || v.API != cliAPI || v.Version == "" || v.OS == "" {
		t.Fatalf("version --json: %+v (parsed %+v)", r, v)
	}
	if r := runCLI(t, t.TempDir(), "version"); r.code != 0 || !strings.HasPrefix(r.stdout, "sdmux ") {
		t.Fatalf("version: %+v", r)
	}
}

// With --json, errors and flash progress are JSON lines on stderr, so a
// calling program never parses English.
func TestJSONStderr(t *testing.T) {
	sim := t.TempDir()
	if r := runCLI(t, sim, "sim", "init", "--card-size", "8M"); r.code != 0 {
		t.Fatalf("sim init: %+v", r)
	}
	r := runCLI(t, sim, "status", "--json", "-b", "NOPE")
	var e jsonError
	if r.code != exitNotFound || json.Unmarshal([]byte(r.stderr), &e) != nil || e.Kind != "not_found" || e.Exit != exitNotFound || e.Error == "" {
		t.Fatalf("not found: %+v (parsed %+v)", r, e)
	}
	if r := runCLI(t, sim, "--json", "--bogus"); r.code != exitUsage || !strings.Contains(r.stderr, `"kind":"usage"`) {
		t.Fatalf("usage: %+v", r)
	}

	img := filepath.Join(t.TempDir(), "img")
	if err := os.WriteFile(img, bytes.Repeat([]byte{0xA5}, 1<<20), 0o644); err != nil {
		t.Fatal(err)
	}
	r = runCLI(t, sim, "flash", "--json", "-y", "--verify", img)
	if r.code != 0 {
		t.Fatalf("flash: %+v", r)
	}
	seen := map[string]bool{}
	for _, line := range strings.Split(strings.TrimSpace(r.stderr), "\n") {
		var p progressJSON
		if err := json.Unmarshal([]byte(line), &p); err != nil || p.Phase == "" {
			t.Fatalf("stderr line is not progress JSON: %q", line)
		}
		seen[string(p.Phase)] = true
	}
	for _, ph := range []string{"switching", "writing", "verifying", "returning", "done"} {
		if !seen[ph] {
			t.Errorf("no %q progress line in %q", ph, r.stderr)
		}
	}
}

// A truncated compressed image must fail the flash: exit 1, kind bad_image,
// no result on stdout. It used to be written as far as it went and reported
// as verified.
func TestFlashTruncatedImage(t *testing.T) {
	sim := t.TempDir()
	if r := runCLI(t, sim, "sim", "init", "--card-size", "16M"); r.code != 0 {
		t.Fatalf("sim init: %+v", r)
	}
	var gz bytes.Buffer
	zw := gzip.NewWriter(&gz)
	data := make([]byte, 6<<20)
	rand.New(rand.NewSource(1)).Read(data)
	zw.Write(data)
	zw.Close()
	img := filepath.Join(t.TempDir(), "truncated.img.gz")
	if err := os.WriteFile(img, gz.Bytes()[:gz.Len()*2/3], 0o644); err != nil {
		t.Fatal(err)
	}

	r := runCLI(t, sim, "flash", "-y", "--verify", img)
	if r.code != exitErr || r.stdout != "" || !strings.Contains(r.stderr, "truncated") {
		t.Errorf("flash of a truncated image: %+v", r)
	}

	r = runCLI(t, sim, "flash", "-y", "--verify", "--json", img)
	lines := strings.Split(strings.TrimSpace(r.stderr), "\n")
	var e jsonError
	if r.code != exitErr || r.stdout != "" || json.Unmarshal([]byte(lines[len(lines)-1]), &e) != nil || e.Kind != "bad_image" || e.Exit != exitErr {
		t.Errorf("flash --json of a truncated image: code %d, stdout %q, last stderr line %q", r.code, r.stdout, lines[len(lines)-1])
	}
	// The card stays on the reader, with nothing where a partition table goes.
	if r := runCLI(t, sim, "status"); !strings.Contains(r.stdout, "card on: reader") {
		t.Errorf("status after the failed flash: %+v", r)
	}
	card, _ := os.ReadFile(filepath.Join(sim, "SIM0001.img"))
	if len(card) < 1<<20 || !bytes.Equal(card[:1<<20], make([]byte, 1<<20)) {
		t.Error("the failed flash left data in the first MiB of the card")
	}
}

// Stopping a wait is "canceled", not "no_media" (which callers retry).
func TestWaitCancelledKind(t *testing.T) {
	sim := t.TempDir()
	if r := runCLI(t, sim, "sim", "init", "--card-size", "8M"); r.code != 0 {
		t.Fatalf("sim init: %+v", r)
	}
	if r := runCLI(t, sim, "sim", "card", "out"); r.code != 0 {
		t.Fatalf("sim card out: %+v", r)
	}
	ctx, cancel := context.WithCancel(context.Background())
	time.AfterFunc(100*time.Millisecond, cancel)
	var out, errb bytes.Buffer
	code := run(ctx, []string{"--sim", sim, "--json", "wait", "--switch", "--timeout", "30s"}, strings.NewReader(""), &out, &errb)
	var e jsonError
	if code != exitErr || json.Unmarshal(errb.Bytes(), &e) != nil || e.Kind != "canceled" {
		t.Errorf("cancelled wait: code %d, stderr %q", code, errb.String())
	}
	if r := runCLI(t, sim, "--json", "wait", "--timeout", "200ms"); !strings.Contains(r.stderr, `"kind":"no_media"`) {
		t.Errorf("timed-out wait: %+v", r)
	}
}
