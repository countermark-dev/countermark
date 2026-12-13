#!/bin/sh
# Installs countermark, tests for data agents.
#
#   curl -fsSL https://countermark.sh/install.sh | sh
#
# What it does: finds your OS and CPU, downloads the matching release
# archive and checksums.txt from GitHub, checks the archive's SHA-256, checks
# the signature on checksums.txt if cosign is installed, and puts the
# countermark binary in ~/.local/bin. It never uses sudo and never runs
# anything it downloads except the installed binary's version check.
#
# Settings, all optional:
#   CM_VERSION       a version to install, like 0.1.0 (default: the latest)
#   CM_INSTALL_DIR   where to put the binary (default: ~/.local/bin)
#   CM_ARCH          the CPU build to get, amd64 or arm64 (default: detected)
#   CM_DOWNLOAD_URL  where releases are (default: GitHub), for mirrors
#
# The source of this script is install/install.sh in the countermark repository.

set -eu

REPO="countermark-dev/countermark"
BASE_URL="${CM_DOWNLOAD_URL:-https://github.com/$REPO/releases}"
BASE_URL="${BASE_URL%/}"
INSTALL_DIR="${CM_INSTALL_DIR:-$HOME/.local/bin}"
# The release workflow that signs checksums.txt, for cosign.
SIGNER="^https://github.com/$REPO/\.github/workflows/release\.yml@refs/tags/v"
ISSUER="https://token.actions.githubusercontent.com"

say() { printf '%s\n' "$*"; }

fail() {
	printf 'countermark install failed: %s\n' "$1" >&2
	if [ -n "${2:-}" ]; then
		printf '  %s\n' "$2" >&2
	fi
	exit 1
}

has() { command -v "$1" >/dev/null 2>&1; }

# download URL FILE
download() {
	if has curl; then
		curl -fsSL --proto '=https,http' --retry 3 -o "$2" "$1" || return 1
	elif has wget; then
		wget -q -O "$2" "$1" || return 1
	else
		fail "neither curl nor wget is installed." "Install one of them and run this again."
	fi
}

# latest_version prints the newest release's version, from the URL that
# releases/latest redirects to (.../releases/tag/v0.1.0).
latest_version() {
	url=""
	if has curl; then
		url=$(curl -sSI -o /dev/null -w '%{redirect_url}' "$BASE_URL/latest" 2>/dev/null) || url=""
	elif has wget; then
		url=$(wget -S --spider "$BASE_URL/latest" 2>&1 | sed -n 's/^ *[Ll]ocation: *//p' | tail -n 1 | tr -d '\r') || url=""
	else
		fail "neither curl nor wget is installed." "Install one of them and run this again."
	fi
	case "$url" in
	*/tag/v*) printf '%s\n' "${url##*/tag/v}" ;;
	*) return 1 ;;
	esac
}

detect_os() {
	case "$(uname -s)" in
	Linux) printf 'linux\n' ;;
	Darwin) printf 'darwin\n' ;;
	MINGW* | MSYS* | CYGWIN*) fail "this script is for Linux and macOS." "On Windows, run in PowerShell: irm https://countermark.sh/install.ps1 | iex" ;;
	*) fail "there's no countermark build for $(uname -s)." "Builds are for Linux, macOS and Windows. See https://countermark.sh/download" ;;
	esac
}

detect_arch() {
	if [ -n "${CM_ARCH:-}" ]; then
		m="$CM_ARCH"
	else
		m=$(uname -m)
		# A shell under Rosetta says x86_64 on an Apple silicon Mac.
		if [ "$m" = "x86_64" ] && [ "$(uname -s)" = "Darwin" ] && [ "$(sysctl -n hw.optional.arm64 2>/dev/null || true)" = "1" ]; then
			m=arm64
		fi
	fi
	case "$m" in
	x86_64 | amd64) printf 'amd64\n' ;;
	aarch64 | arm64) printf 'arm64\n' ;;
	*) fail "there's no countermark build for the $m CPU." "Builds are for amd64 (x86_64) and arm64. See https://countermark.sh/download" ;;
	esac
}

sha256_of() {
	if has sha256sum; then
		sha256sum "$1" | cut -d ' ' -f 1
	elif has shasum; then
		shasum -a 256 "$1" | cut -d ' ' -f 1
	elif has openssl; then
		openssl dgst -sha256 "$1" | sed 's/^.*= *//'
	else
		fail "can't check the download: no sha256sum, shasum or openssl." "Install one of them and run this again."
	fi
}

main() {
	os=$(detect_os)
	arch=$(detect_arch)
	has tar || fail "tar isn't installed." "Install tar and run this again."

	version="${CM_VERSION:-}"
	version="${version#v}"
	if [ -z "$version" ]; then
		version=$(latest_version) || fail "couldn't find the latest release at $BASE_URL/latest." "If there is no release yet, see https://countermark.sh/download. Otherwise check your network, or pick a version: CM_VERSION=0.1.0"
	fi

	archive="countermark_${version}_${os}_${arch}.tar.gz"
	url="$BASE_URL/download/v$version"

	tmp=$(mktemp -d 2>/dev/null || mktemp -d -t countermark)
	trap 'rm -rf "$tmp"' EXIT
	trap 'exit 130' INT TERM

	say "Installing countermark $version for $os/$arch"
	download "$url/checksums.txt" "$tmp/checksums.txt" || fail "couldn't download $url/checksums.txt." "Check that version $version exists: https://github.com/$REPO/releases"
	download "$url/$archive" "$tmp/$archive" || fail "couldn't download $url/$archive." "Check that version $version has a build for $os/$arch."

	if has cosign; then
		download "$url/checksums.txt.sigstore.json" "$tmp/checksums.txt.sigstore.json" ||
			fail "cosign is installed, but the release has no signature to check (checksums.txt.sigstore.json)." "Nothing was installed."
		cosign verify-blob --bundle "$tmp/checksums.txt.sigstore.json" \
			--certificate-identity-regexp "$SIGNER" --certificate-oidc-issuer "$ISSUER" \
			"$tmp/checksums.txt" >/dev/null 2>&1 ||
			fail "the signature on checksums.txt doesn't check out." "Nothing was installed. Please report it: https://countermark.sh/security"
		say "  signature checked with cosign"
	fi

	want=$(awk -v f="$archive" '$2 == f || $2 == "*" f { print $1 }' "$tmp/checksums.txt")
	[ -n "$want" ] || fail "checksums.txt has no line for $archive." "Nothing was installed."
	got=$(sha256_of "$tmp/$archive")
	[ "$got" = "$want" ] || fail "the checksum of $archive doesn't match checksums.txt." "Nothing was installed. Try again; if it happens again, please report it: https://countermark.sh/security"
	say "  checksum matches"

	tar -xzf "$tmp/$archive" -C "$tmp" countermark || fail "couldn't unpack $archive."
	mkdir -p "$INSTALL_DIR" || fail "couldn't make $INSTALL_DIR." "Pick another folder: CM_INSTALL_DIR=/some/dir"
	# Write next to the target, then rename, so a running copy isn't broken.
	cp "$tmp/countermark" "$INSTALL_DIR/.countermark.new" || fail "couldn't write to $INSTALL_DIR." "Pick another folder: CM_INSTALL_DIR=/some/dir"
	chmod 755 "$INSTALL_DIR/.countermark.new"
	mv -f "$INSTALL_DIR/.countermark.new" "$INSTALL_DIR/countermark" || fail "couldn't write $INSTALL_DIR/countermark."

	"$INSTALL_DIR/countermark" version >/dev/null 2>&1 || fail "the installed countermark doesn't run on this machine." "Please report it: https://countermark.sh/community"

	say "Installed $INSTALL_DIR/countermark"
	case ":$PATH:" in
	*":$INSTALL_DIR:"*) ;;
	*)
		say ""
		say "$INSTALL_DIR isn't on your PATH. Add this line to your shell's startup file (~/.profile, ~/.bashrc or ~/.zshrc):"
		say "  export PATH=\"$INSTALL_DIR:\$PATH\""
		;;
	esac
	say ""
	say "Next: countermark demo"
}

main "$@"
