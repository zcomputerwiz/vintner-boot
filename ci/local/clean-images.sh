#!/bin/bash
# SPDX-License-Identifier: GPL-2.0-or-later
#
# Deletes the disk images the QEMU suites leave under ci/out/ (6 GiB raw files
# each, 10 to 30 GiB per suite). Logs, results tables, the image cache
# (ci/out/cache) and the .deb cache (ci/out/debs) are kept.
#
# Usage: ci/local/clean-images.sh [--older-than DAYS] [--dry-run]
#   --older-than DAYS  only images not modified for DAYS days (default: all)
#   --dry-run          list what would go and how much space it holds
#
# Refuses to run while a QEMU is running or anything is mounted under ci/out/,
# because a suite is then using its images. ci/local/run-all.sh calls this
# logic itself for each job that passes; use this script for what is left
# (failed jobs, runs by hand, older runs). See docs/local-testing.md.
set -euo pipefail

DAYS="" DRY=no
while [ $# -gt 0 ]; do
	case $1 in
		--older-than) [ $# -ge 2 ] || { echo "--older-than needs DAYS" >&2; exit 2; }; DAYS=$2; shift 2 ;;
		--dry-run) DRY=yes; shift ;;
		-h | --help) sed -n '/^# Usage:/,/^#$/p' "$0" | sed 's/^# \{0,1\}//'; exit 0 ;;
		*) echo "unknown option: $1" >&2; exit 2 ;;
	esac
done
case "$DAYS" in '' | *[!0-9]*) [ -z "$DAYS" ] || { echo "--older-than takes whole days" >&2; exit 2; } ;; esac

root=$(cd "$(dirname "$0")/../.." && pwd)
out=$root/ci/out
[ -d "$out" ] || { echo "nothing to clean: $out does not exist"; exit 0; }

if pgrep -f 'qemu-system-' >/dev/null 2>&1; then
	echo "a QEMU is running; not deleting images it may be using" >&2
	exit 1
fi
if findmnt -rn -o TARGET | grep "^$out/" >/dev/null; then
	echo "something is mounted under $out; unmount it first (see docs/local-testing.md)" >&2
	exit 1
fi

args=(-type f \( -name '*.raw' -o -name '*.img' -o -name '*.qcow2' \))
[ -z "$DAYS" ] || args+=(-mtime "+$DAYS")
# ci/out/cache holds the downloaded base images, kept to avoid downloading them again.
mapfile -t files < <(find "$out" -path "$out/cache" -prune -o "${args[@]}" -print)
if [ "${#files[@]}" -eq 0 ]; then echo "no disk images to delete"; exit 0; fi

kb=$(du -skc -- "${files[@]}" | tail -n 1 | cut -f1)
if [ "$DRY" = yes ]; then
	printf '%s\n' "${files[@]}"
	echo "would delete ${#files[@]} image(s), $((kb / 1024)) MiB allocated"
	exit 0
fi
rm -f -- "${files[@]}"
echo "deleted ${#files[@]} image(s), $((kb / 1024)) MiB allocated"
