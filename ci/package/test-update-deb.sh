#!/bin/bash
# SPDX-License-Identifier: GPL-2.0-or-later
#
# Makes a vintner-platform package that is newer than the given one and differs in the
# loader or the recovery image, to test an update on an installed machine
# (docs/loader-update.md, docs/recovery-update.md):
#
#   ci/package/test-update-deb.sh <vintner-platform.deb> <out dir> <kind>...
#
# Kinds: loader, loader-hang, recovery, bios-loader, bios-loader-hang
# (ci/lib/change-payloads.py). The version gets
# "+test.<kinds>.<seconds since 1970>", so a later one is an update of an earlier one of
# the same kinds; dpkg -i also takes them in any other order. Never ship such a package.
set -euo pipefail
[ $# -ge 3 ] || { sed -n 's/^#   /usage: /p' "$0" >&2; exit 2; }
DEB=$1 OUT=$2
shift 2
W=$(mktemp -d)
trap 'rm -rf "$W"' EXIT
dpkg-deb -R "$DEB" "$W/p"
python3 "$(dirname "$0")/../lib/change-payloads.py" "$W/p/usr/lib/vintner/payloads" "$@"
KINDS=$(IFS=.; echo "$*" | tr -d -)
VERSION=$(dpkg-deb -f "$DEB" Version)+test.$KINDS.$(date +%s)
sed -i "s/^Version: .*/Version: $VERSION/" "$W/p/DEBIAN/control"
(cd "$W/p" && find . -path ./DEBIAN -prune -o -type f -printf '%P\0' | LC_ALL=C sort -z | xargs -0 md5sum > DEBIAN/md5sums)
mkdir -p "$OUT"
dpkg-deb --root-owner-group -b "$W/p" "$OUT/vintner-platform_${VERSION}_amd64.deb"
