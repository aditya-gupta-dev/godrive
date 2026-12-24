#!/bin/sh
# Installs godrive on Linux, macOS and FreeBSD, or updates it. For Windows, use
# install.ps1. No administrator rights are needed.
#
#   curl -fsSL https://raw.githubusercontent.com/aditya-gupta-dev/godrive/main/install.sh | sh
#
# Optional settings:
#   GODRIVE_VERSION      a version such as v0.1.1 (default: the newest)
#   GODRIVE_INSTALL_DIR  where to put it (default: ~/.local/bin)
set -eu

repo=aditya-gupta-dev/godrive

fail() {
	echo "install: $*" >&2
	exit 1
}

has() { command -v "$1" >/dev/null 2>&1; }

# fetch NAME FILE downloads one file of the release.
fetch() {
	if [ -n "$version" ]; then
		url=https://github.com/$repo/releases/download/$version/$1
	else
		url=https://github.com/$repo/releases/latest/download/$1
	fi
	if has curl; then
		curl -fsSL -o "$2" "$url" 2>/dev/null && return
	elif has wget; then
		wget -qO "$2" "$url" 2>/dev/null && return
	fi
	# GitHub's own tool can also reach private repositories.
	if has gh; then
		# $version is left unquoted so that it disappears when empty.
		gh release download $version --repo "$repo" --pattern "$1" --output "$2" --clobber && return
	fi
	fail "could not download $url"
}

checksum() {
	if has sha256sum; then
		sha256sum "$1" | cut -d ' ' -f 1
	elif has shasum; then
		shasum -a 256 "$1" | cut -d ' ' -f 1
	elif has sha256; then
		sha256 -q "$1"
	else
		fail "sha256sum, shasum or sha256 is needed to check the download"
	fi
}

# Everything runs from here, so a script that was cut off does nothing.
main() {
	version=${GODRIVE_VERSION:-}
	dir=${GODRIVE_INSTALL_DIR:-$HOME/.local/bin}

	case $(uname -s) in
	Linux) os=linux ;;
	Darwin) os=darwin ;;
	FreeBSD) os=freebsd ;;
	MINGW* | MSYS* | CYGWIN*) fail "on Windows, run install.ps1 in PowerShell instead" ;;
	*) fail "there is no ready-made godrive for $(uname -s)" ;;
	esac
	case $(uname -m) in
	x86_64 | amd64) arch=amd64 ;;
	aarch64 | arm64) arch=arm64 ;;
	armv6* | armv7* | armv8l) arch=arm ;;
	*) fail "there is no ready-made godrive for $(uname -m) processors" ;;
	esac
	name=godrive_${os}_$arch

	mkdir -p "$dir"
	# Inside the target folder, so that the last step is a simple rename.
	tmp=$(mktemp -d "$dir/.godrive.XXXXXX")
	trap 'rm -rf "$tmp"' EXIT
	trap 'exit 1' HUP INT TERM

	echo "Downloading $name..."
	fetch "$name" "$tmp/godrive"
	fetch checksums.txt "$tmp/checksums.txt"
	want=$(awk -v name="$name" '$2 == name { print $1 }' "$tmp/checksums.txt")
	got=$(checksum "$tmp/godrive")
	if [ -z "$want" ] || [ "$got" != "$want" ]; then
		fail "the download is damaged; nothing was installed"
	fi

	chmod 755 "$tmp/godrive"
	installed=$("$tmp/godrive" version) || fail "the downloaded program does not run on this computer"
	mv -f "$tmp/godrive" "$dir/godrive"
	echo "Installed $installed in $dir"

	found=$(command -v godrive || true)
	case :$PATH: in
	*":$dir:"*)
		if [ "$found" != "$dir/godrive" ]; then
			echo "Note: typing godrive runs another copy, $found. Remove it to use this one."
		else
			echo "Run: godrive"
		fi
		;;
	*)
		echo "To run it by typing godrive, add this folder to your PATH:"
		case ${SHELL:-} in
		*/fish) echo "  fish_add_path '$dir'" ;;
		*/zsh) echo "  echo 'export PATH=\"$dir:\$PATH\"' >> ~/.zshrc   # then open a new terminal" ;;
		*/bash) echo "  echo 'export PATH=\"$dir:\$PATH\"' >> ~/.bashrc   # then open a new terminal" ;;
		*) echo "  export PATH=\"$dir:\$PATH\"" ;;
		esac
		;;
	esac
}

main
