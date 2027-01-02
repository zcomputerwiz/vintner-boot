#!/bin/bash
# SPDX-License-Identifier: GPL-2.0-or-later
#
# Turns an unpacked vintner-core package into the one of the last release: its binary
# and the files that its own debian/vintner-core.install names. The scripts of the
# package stay, because building the whole old package would need its recovery image.
#
# Usage: ci/lib/previous-release.sh <unpacked package> <work directory>
set -euo pipefail
[ $# = 2 ] || {
	echo "Usage: $0 <unpacked package> <work directory>" >&2
	exit 1
}
PKG=$(realpath "$1")
mkdir -p "$2"
WORK=$(realpath "$2")
cd "$(dirname "$0")/../.."
REF=$(grep -v '^#' ci/previous-release | head -n 1)
git cat-file -e "$REF^{commit}" 2>/dev/null || git fetch -q --depth=1 origin "$REF"
rm -rf "$WORK/src"
mkdir "$WORK/src"
git archive "$REF" | tar -x -C "$WORK/src"
(cd "$WORK/src/src" && CGO_ENABLED=0 go build -trimpath -buildvcs=false -o "$WORK/src/debian/build/vintner" ./cmd/vintner)

# What the new package installs goes, then what the old one installed comes.
install_map() { # tree command
	local from to f
	while read -r from to; do
		case $from in '' | '#'*) continue ;; esac
		for f in "$1"/$from; do "$2" "$f" "$PKG/${to%/}/$(basename "$f")"; done
	done < "$1/debian/vintner-core.install"
}
# A line of the list can name a folder (the sizes of the boot screen's pictures).
gone() { rm -rf "${2:?}"; }
put() {
	local f
	while IFS= read -r -d '' f; do
		install -D -m "$([ -x "$f" ] && echo 0755 || echo 0644)" "$f" "$2${f#"$1"}"
	done < <(find "$1" -type f -print0)
}
install_map . gone
install_map "$WORK/src" put
echo "$REF"
