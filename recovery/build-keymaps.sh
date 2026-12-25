#!/bin/bash
# SPDX-License-Identifier: GPL-2.0-or-later
# Usage: recovery/build-keymaps.sh ROOT OUTDIR
#
# Makes the keyboard layouts of the recovery image from Debian's (xkb-data), for
# recovery/build.sh. ROOT holds the unpacked packages. In OUTDIR:
#   keymaps.tar.xz  one file per layout, in the format of busybox loadkmap; the name is
#                   LAYOUT or LAYOUT-VARIANT as in /etc/default/keyboard (de, de-nodeadkeys)
#   keymaps.list    the names; "us+" behind a layout without Latin letters, which is
#                   built with the US one in front: Alt+Shift switches between them
# Needs: perl, xz. No root, no console.
set -euo pipefail
ROOT=$(realpath "$1")
OUTDIR=$2
T=$(mktemp -d)
trap 'rm -rf "$T"' EXIT
export ROOT T LC_ALL=C

one() { # "LAYOUT [VARIANT]"
	local layout variant name xkb=$ROOT/usr/share/X11/xkb lib=$ROOT/usr/lib/x86_64-linux-gnu mark="" letters
	read -r layout variant <<<"$1"
	name=$layout${variant:+-$variant}
	[[ $name =~ ^[A-Za-z0-9_-]+$ ]] || { echo "keyboard layout with an odd name: $name" >&2; return 1; }
	# Its warnings are about symbols that a console does not have.
	compile() { perl "$ROOT/usr/bin/ckbcomp" "-I$xkb" "$@" > "$T/$name.txt" 2> "$T/$name.err" || { cat "$T/$name.err" >&2; return 1; }; }
	compile -layout "$layout" -variant "$variant" || return 1
	# Letters a to z without a modifier. Some Latin layouts lack a few of them.
	letters=$(sed -n 's/^\(plain \)\?keycode *[0-9]* = +\?U+00\(6[1-9a-f]\|7[0-9a]\)\( .*\)\?$/\2/p' "$T/$name.txt" | sort -u | wc -l)
	if [ "$letters" -lt 18 ]; then
		mark=" us+"
		compile -layout "us,$layout" -variant ",$variant" -option grp:alt_shift_toggle || return 1
	fi
	# trixie's own loader and libraries: the build host can be older.
	"$lib/ld-linux-x86-64.so.2" --library-path "$lib" "$ROOT/usr/bin/loadkeys" -b -u "$T/$name.txt" > "$T/maps/$name" 2> "$T/$name.err" ||
		{ cat "$T/$name.err" >&2; return 1; }
	[ "$(head -c 7 "$T/maps/$name")" = bkeymap ] || { echo "no keymap for $name" >&2; return 1; }
	echo "$name$mark" > "$T/list/$name"
}
export -f one

mkdir "$T/maps" "$T/list"
# "custom" is a name for a file that the user writes.
awk '/^! layout/ {s = 1; next} /^! variant/ {s = 2; next} /^!/ {s = 0}
	s == 1 && NF && $1 != "custom" {print $1}
	s == 2 && NF {sub(/:$/, "", $2); print $2, $1}' "$ROOT/usr/share/X11/xkb/rules/base.lst" > "$T/names"
# shellcheck disable=SC2016 # expands in the inner shell
xargs -a "$T/names" -d '\n' -P "$(nproc)" -I{} bash -c 'one "$1"' _ {} || { echo "error: a keyboard layout could not be built" >&2; exit 1; }
[ "$(find "$T/maps" -type f | wc -l)" = "$(sort -u "$T/names" | wc -l)" ] || { echo "error: keyboard layouts are missing" >&2; exit 1; }
find "$T/list" -type f -print0 | sort -z | xargs -0 cat > "$OUTDIR/keymaps.list"
find "$T/maps" -type f -printf '%f\n' | sort |
	tar -C "$T/maps" --mtime=@0 --mode=0644 --owner=0 --group=0 --numeric-owner --format=ustar -cf - -T - |
	xz -6 --check=crc32 -T1 > "$OUTDIR/keymaps.tar.xz"
