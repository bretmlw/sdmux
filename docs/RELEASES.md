# Releases, versions and compatibility

How `sdmux` is versioned, what a caller may rely on, and how to take an update safely.

## Versions

- A release is a git tag `vMAJOR.MINOR.PATCH` on https://github.com/bretmlw/sdmux (Go module `github.com/bretmlw/sdmux`).
- Pushing the tag runs the release workflow (`.github/workflows/release.yml`). It runs the tests, then `./build-release.sh`, and attaches everything in `dist/` to a GitHub release:

  | File | What |
  |---|---|
  | `sdmux-<os>-<arch>[.exe]` | the CLI for each platform |
  | `sdmux-src-<version>.tar.gz` | the library source at the same commit, for Go programs |
  | `VERSION` | the version string |
  | `SHA256SUMS` | checksums of the above |

- The binary reports its version: `sdmux version` (text) or `sdmux version --json`:

  ```json
  {"version": "v0.2.0", "api": 1, "commit": "…", "go": "go1.27.3", "os": "linux", "arch": "arm64"}
  ```

  `modified: true` means it was built from uncommitted changes and is not a release. A binary from `go install …@vX.Y.Z` reports that version; one built from a checkout reports `dev`.
- Every release has an entry in [../CHANGELOG.md](../CHANGELOG.md). Changes that can break a caller are listed under **Breaking**.

## What a caller can rely on

There are three separate contracts.

### 1. The command-line contract (`api`)

Programs that run the CLI rely on:
- command names and what they do;
- flags;
- exit codes (0 ok, 1 error, 2 usage, 3 not found or ambiguous, 4 busy, 5 permission);
- the JSON on stdout with `--json` (`list`, `status`, `wait`, `flash`, `version`; see [JSON.md](JSON.md));
- the command aliases listed in the README;
- the JSON lines on stderr with `--json`: errors, as `{"error", "kind", "exit"}`, and flash progress, as `{"phase", "bytes", "total", "disk"}`;
- the error `kind` names and progress `phase` names.

`api` (in `sdmux version --json`, `cliAPI` in `cmd/sdmux/main.go`) is the level of this contract.
- **It goes up by one for any change that can break a caller:** something removed or renamed, a field whose meaning or type changes, a changed exit code, a command that now does something different.
- **Additions leave it alone:** new commands, flags, JSON fields, error kinds or phases.

So callers must:
- ignore JSON fields they don't know;
- treat an unknown error `kind` as a generic error and fall back to the exit code;
- treat an unknown `phase` as display-only.

### 2. The Go library API

Semantic versioning:
- **Patch releases** never change the API.
- **While the version is 0.x**, a minor release may break the API, and says so under **Breaking** in the changelog.
- **From 1.0**, only a major release may break it.
- **Error values** (`ErrNotFound` and the rest) are part of the API: matching them with `errors.Is` keeps working.

### 3. Hardware behaviour

What the software assumes about the board is in [HARDWARE.md](HARDWARE.md): pins, polarities, hub ports, USB IDs and timings.
- If a future board revision changes any of it, HARDWARE.md documents both revisions and how to tell them apart, and the library handles both.
- Today there is one revision (v0.1). Boards are identified by the CP2102N's factory serial number.

## Deprecation

Before something is removed or changed incompatibly:
1. It's marked deprecated in the changelog, and keeps working for at least one more minor release.
2. Then it's removed in a release that bumps `api` (for the CLI) or the minor version (for the 0.x library), listed under **Breaking**.

## Taking an update (for callers)

1. **Pin an exact version.** Record the version and the SHA-256 of the binary or source tarball you use. Never update in the middle of a test run, and never fetch "latest" automatically.
2. **Check at startup.** Run `sdmux version --json`, and refuse to run with a clear message if `api` isn't the level you were written for. A library user pins the source version instead.
3. **Log the version with every run,** together with the board serial and the image SHA-256 from the flash result. That way any result can be traced to the exact software.
4. **To move to a new version:**
   1. Read the changelog entries between your pinned version and the new one.
   2. If `api` is unchanged and nothing is listed under **Breaking**, bump the pin.
   3. Otherwise, update the calling code first.
   4. Before rolling it out to every bench host, run your own tests against the simulator (`--sim DIR`, or `sdmux.Simulator`).
   5. Then run one real `sdmux doctor --switch` and one flash with `--verify` on a scratch card.
5. **Roll back** by putting the previous pinned binary back; releases never change the card or board configuration.

## Making a release (for the maintainer)

1. Update CHANGELOG.md. Move "Unreleased" to the new version, and list anything that breaks a caller under **Breaking**. If the CLI contract broke, bump `cliAPI`.
2. Run `go test -race ./...` and `go vet` for linux, darwin and windows.
3. Commit, then `git tag -a vX.Y.Z -m vX.Y.Z` and `git push origin main vX.Y.Z`.
4. The release workflow builds and publishes the release. Check that its `VERSION` has no `-dirty` and that the source tarball is there.
5. Never delete or move a published tag; Go's module proxy and checksum database keep the first version they saw. Fix mistakes with a new patch release.
