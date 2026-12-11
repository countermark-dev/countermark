#!/bin/sh
# Checks the binary for each target in dist/ against release/sizes.txt, and
# fails if one has grown more than 15% since its size was recorded.
#
#   sh release/check-sizes.sh            check (run after a snapshot build)
#   sh release/check-sizes.sh --record   write the current sizes as the new record
set -eu

here=$(cd "$(dirname "$0")" && pwd)
record="$here/sizes.txt"
dist="${DIST:-$here/../dist}"
limit=15

sizes() {
	for d in "$dist"/countermark_*_*; do
		[ -d "$d" ] || continue
		name=$(basename "$d")
		set -- "${name#countermark_}"
		target=$(printf '%s' "$1" | cut -d _ -f 1-2)
		bin="$d/countermark"
		[ -f "$bin" ] || bin="$d/countermark.exe"
		[ -f "$bin" ] || continue
		printf '%s %s\n' "$target" "$(wc -c <"$bin" | tr -d ' ')"
	done | sort
}

if [ "${1:-}" = "--record" ]; then
	{
		printf '# Binary size in bytes per target, from a snapshot build. CI fails when\n'
		printf '# one grows more than %s%%. Update with: sh release/check-sizes.sh --record\n' "$limit"
		sizes
	} >"$record"
	cat "$record"
	exit 0
fi

[ -f "$record" ] || { echo "no $record yet: run with --record" >&2; exit 1; }
now=$(sizes)
[ -n "$now" ] || { echo "no binaries in $dist: run a snapshot build first" >&2; exit 1; }

fail=0
printf '%-16s %12s %12s %8s\n' target recorded now change
printf '%s\n' "$now" | while read -r target size; do
	was=$(awk -v t="$target" '$1 == t { print $2 }' "$record")
	if [ -z "$was" ]; then
		printf '%-16s %12s %12s %8s\n' "$target" "-" "$size" "new"
		continue
	fi
	pct=$(awk -v a="$was" -v b="$size" 'BEGIN { printf "%+.1f", (b - a) * 100 / a }')
	printf '%-16s %12s %12s %7s%%\n' "$target" "$was" "$size" "$pct"
	if awk -v a="$was" -v b="$size" -v l="$limit" 'BEGIN { exit !(b > a * (1 + l / 100)) }'; then
		echo "  $target grew more than $limit%. If that's expected, record the new sizes: sh release/check-sizes.sh --record" >&2
		exit 1
	fi
done || fail=1
exit "$fail"
