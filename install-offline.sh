#!/bin/sh
# Builds godrive from this folder and installs it, without using the network. For
# Linux, macOS and FreeBSD; on Windows, use install-offline.ps1.
#
#   sh install-offline.sh
#
# Needs Go, and godrive's dependencies in Go's module cache. To put them there,
# run this once while online:  go mod download
#
# Optional setting:
#   GODRIVE_INSTALL_DIR  where to put it (default: ~/.local/bin)
set -eu

fail() {
	echo "install: $*" >&2
	exit 1
}

dir=${GODRIVE_INSTALL_DIR:-$HOME/.local/bin}
mkdir -p "$dir"
dir=$(cd "$dir" && pwd)

cd "$(dirname "$0")"
[ -f go.mod ] && [ -f main.go ] || fail "run this from a copy of godrive's source code"
command -v go >/dev/null 2>&1 || fail "Go is not installed; get it from https://go.dev/dl"

# Inside the target folder, so that the last step is a simple rename.
tmp=$(mktemp -d "$dir/.godrive.XXXXXX")
trap 'rm -rf "$tmp"' EXIT
trap 'exit 1' HUP INT TERM

echo "Building godrive..."
export GOPROXY=off CGO_ENABLED=0
unset GOOS GOARCH # always build for this computer
go build -trimpath -ldflags="-s -w" -o "$tmp/godrive" . ||
	fail "the build failed. If dependencies or a newer Go are missing, run this once while online: go mod download"

installed=$("$tmp/godrive" version)
mv -f "$tmp/godrive" "$dir/godrive"
echo "Installed $installed in $dir"

case :$PATH: in
*":$dir:"*)
	found=$(command -v godrive || true)
	if [ "$found" != "$dir/godrive" ]; then
		echo "Note: typing godrive runs another copy, $found. Remove it to use this one."
	else
		echo "Run: godrive"
	fi
	;;
*) echo "To run it by typing godrive, add $dir to your PATH." ;;
esac
