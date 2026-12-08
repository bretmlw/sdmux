#!/bin/sh
# Cross-compile the sdmux CLI for every supported platform into dist/, with a
# VERSION file, SHA256SUMS and (for a clean tree) the library source.
#   ./build-release.sh [version]
# Release builds are made from a tagged, committed tree (git tag v0.1.0), so
# the version names the exact source. See docs/RELEASES.md.
set -e
cd "$(dirname "$0")"
VERSION=${1:-$(git describe --tags --always --dirty 2>/dev/null || echo dev)}
COMMIT=$(git rev-parse HEAD 2>/dev/null || true)
# Modified means tracked files differ from the commit; untracked files
# (build outputs) do not count.
MODIFIED=false
[ -n "$(git status --porcelain --untracked-files=no -- . 2>/dev/null)" ] && MODIFIED=true
rm -rf dist && mkdir dist
for target in linux/amd64 linux/arm64 linux/arm linux/riscv64 darwin/amd64 darwin/arm64 windows/amd64 windows/arm64; do
	os=${target%/*}
	arch=${target#*/}
	out=dist/sdmux-$os-$arch
	[ "$os" = windows ] && out=$out.exe
	# GOARM=6 so the 32-bit ARM build also runs on ARMv6 (Pi Zero and Pi 1).
	CGO_ENABLED=0 GOOS=$os GOARCH=$arch GOARM=6 go build -trimpath -ldflags "-s -w -X main.version=$VERSION -X main.commit=$COMMIT -X main.modified=$MODIFIED" -o "$out" ./cmd/sdmux
	echo "$out"
done
echo "$VERSION" > dist/VERSION

# The library source at the same commit, for Go programs that import
# github.com/bretmlw/sdmux. git archive only sees committed files, so skip it for a
# build with uncommitted changes rather than ship source that does not match.
case "$VERSION" in
*-dirty | dev) echo "uncommitted changes: no source archive (commit and tag first)" ;;
*)
	git archive --format=tar.gz --prefix="sdmux-$VERSION/" -o "dist/sdmux-src-$VERSION.tar.gz" HEAD
	echo "dist/sdmux-src-$VERSION.tar.gz"
	;;
esac

(cd dist && sha256sum sdmux-* VERSION > SHA256SUMS)
echo "dist/SHA256SUMS"
cat <<'EOF'

Windows users also need CP210xRuntime.dll (from Silicon Labs' CP210x
software, matching the architecture) next to sdmux.exe; see docs/PLATFORMS.md.
EOF
