#!/bin/sh
# Tests install.sh against a local copy of a release (see serve.py).
#   sh install/test/test.sh <version> <port>
# It installs, then checks that a wrong checksum, an unknown CPU and a
# missing release each fail with a clear message and install nothing.
set -eu

version="$1"
port="$2"
here=$(cd "$(dirname "$0")" && pwd)
script="$here/../install.sh"
base="http://127.0.0.1:$port"
work=$(mktemp -d)
trap 'rm -rf "$work"' EXIT
failures=0

# A snapshot isn't signed, so most cases run with cosign off the PATH.
full_path="$PATH"
cosign_bin=$(command -v cosign || true)
if [ -n "$cosign_bin" ]; then
	PATH=$(printf '%s' "$PATH" | tr ':' '\n' | while read -r d; do [ -x "$d/cosign" ] || printf '%s:' "$d"; done)
	PATH="${PATH%:}"
fi

ok() { printf 'ok   %s\n' "$1"; }
bad() { printf 'FAIL %s\n' "$1"; failures=$((failures + 1)); }

# expect_fail NAME TEXT -- runs the rest, wants a non-zero exit and TEXT in the output.
expect_fail() {
	name="$1"
	text="$2"
	shift 3
	if out=$("$@" 2>&1); then
		bad "$name: it succeeded"
		printf '%s\n' "$out"
	elif printf '%s' "$out" | grep -q "$text"; then
		ok "$name"
	else
		bad "$name: no \"$text\" in the output"
		printf '%s\n' "$out"
	fi
}

# 1. The latest version, found through the redirect, into a folder not on PATH.
out=$(CM_DOWNLOAD_URL="$base" CM_INSTALL_DIR="$work/bin" sh "$script" 2>&1) || { bad "install: $out"; }
if "$work/bin/countermark" version | grep -q "countermark $version"; then ok "install latest ($version)"; else bad "install latest"; fi
if printf '%s' "$out" | grep -q "isn't on your PATH" && printf '%s' "$out" | grep -q "export PATH=\"$work/bin:\$PATH\""; then ok "prints the PATH line"; else bad "PATH line"; printf '%s\n' "$out"; fi
if printf '%s' "$out" | grep -q "checksum matches"; then ok "checks the checksum"; else bad "checksum line"; fi

# 2. A pinned version, into a folder on PATH: no PATH line.
out=$(PATH="$work/pinned:$PATH" CM_VERSION="v$version" CM_DOWNLOAD_URL="$base" CM_INSTALL_DIR="$work/pinned" sh "$script" 2>&1) || bad "pinned: $out"
if [ -x "$work/pinned/countermark" ] && ! printf '%s' "$out" | grep -q "isn't on your PATH"; then ok "CM_VERSION and CM_INSTALL_DIR"; else bad "pinned install"; printf '%s\n' "$out"; fi

# 3. A wrong checksum installs nothing.
expect_fail "wrong checksum" "doesn't match checksums.txt" -- env CM_VERSION="$version" CM_DOWNLOAD_URL="$base/bad" CM_INSTALL_DIR="$work/badsum" sh "$script"
if [ -e "$work/badsum/countermark" ]; then bad "wrong checksum installed a binary"; fi
expect_fail "no checksum line" "checksums.txt has no line for" -- env CM_VERSION="$version" CM_DOWNLOAD_URL="$base/short" CM_INSTALL_DIR="$work/nosum" sh "$script"
if [ -e "$work/nosum/countermark" ]; then bad "a missing checksum installed a binary"; fi

# 4. An unknown CPU, set and detected.
expect_fail "unsupported CPU (CM_ARCH)" "no countermark build for the riscv64 CPU" -- env CM_ARCH=riscv64 CM_VERSION="$version" CM_DOWNLOAD_URL="$base" CM_INSTALL_DIR="$work/arch" sh "$script"
mkdir -p "$work/shim"
cat >"$work/shim/uname" <<'SHIM'
#!/bin/sh
if [ "${1:-}" = "-m" ]; then echo i686; else command -p uname "$@"; fi
SHIM
chmod +x "$work/shim/uname"
expect_fail "unsupported CPU (detected)" "no countermark build for the i686 CPU" -- env PATH="$work/shim:$PATH" CM_VERSION="$version" CM_DOWNLOAD_URL="$base" CM_INSTALL_DIR="$work/arch" sh "$script"

# 5. A version that doesn't exist.
expect_fail "missing version" "couldn't download" -- env CM_VERSION=9.9.9 CM_DOWNLOAD_URL="$base" CM_INSTALL_DIR="$work/none" sh "$script"

# 6. With cosign installed, an unsigned release installs nothing.
if [ -n "$cosign_bin" ]; then
	expect_fail "cosign, no signature" "no signature to check" -- env PATH="$full_path" CM_VERSION="$version" CM_DOWNLOAD_URL="$base" CM_INSTALL_DIR="$work/unsigned" sh "$script"
	if [ -e "$work/unsigned/countermark" ]; then bad "an unsigned release was installed"; fi
fi

if [ "$failures" -ne 0 ]; then
	printf '%d failed\n' "$failures"
	exit 1
fi
printf 'all passed\n'
