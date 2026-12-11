#!/usr/bin/env bash
# Builds countermark from the source next to this action and packs it the
# way a release does: countermark_<version>_<os>_<arch>.<ext> and
# checksums.txt. A runner downloads the whole repository for an action, so
# no token is needed to read the source.
set -euo pipefail

root="$(cd "$GITHUB_ACTION_PATH/../../.." && pwd)"
case "$RUNNER_OS" in
Linux) os=linux ext=tar.gz exe=countermark ;;
macOS) os=darwin ext=tar.gz exe=countermark ;;
Windows) os=windows ext=zip exe=countermark.exe ;;
*) echo "::error::$RUNNER_OS runners aren't supported." && exit 1 ;;
esac
case "$RUNNER_ARCH" in
X64) arch=amd64 ;;
ARM64) arch=arm64 ;;
*) echo "::error::$RUNNER_ARCH runners aren't supported." && exit 1 ;;
esac

version=0.0.1-snapshot
out="$RUNNER_TEMP/countermark-snapshot"
rm -rf "$out"
mkdir -p "$out/pkg"
(cd "$root" && CGO_ENABLED=0 go build -trimpath \
	-ldflags "-s -w -X main.version=$version -X main.commit=${CM_COMMIT:-}" \
	-o "$out/pkg/$exe" ./cmd/countermark)

archive="countermark_${version}_${os}_${arch}.${ext}"
if [ "$ext" = zip ]; then
	pwsh -NoProfile -Command "Compress-Archive -Path '$(cygpath -w "$out/pkg/$exe")' -DestinationPath '$(cygpath -w "$out/$archive")'"
else
	tar -czf "$out/$archive" -C "$out/pkg" "$exe"
fi
rm -rf "$out/pkg"
(cd "$out" && { sha256sum "$archive" 2>/dev/null || shasum -a 256 "$archive"; } >checksums.txt)
echo "Built $archive from ${CM_COMMIT:-this commit}."
echo "dir=$out" >>"$GITHUB_OUTPUT"
