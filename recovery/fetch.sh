#!/bin/sh
# SPDX-License-Identifier: GPL-2.0-or-later
# Downloads one file for a build or a test, and tries again when the network or
# the name service is away for a moment.
# Usage: fetch.sh [-x] [-s SHA256] URL FILE
#   -x          the download is .xz: write it decompressed
#   -s SHA256   check the download; a FILE that matches already is kept
# FILE appears only when it is complete, so a broken download is not taken for a
# good one by the next run.
# VINTNER_FETCH_CACHE: a directory that keeps every download with a checksum,
# named by it, for the next build.
set -eu

XZ='' SUM=''
while getopts xs: o; do
	case $o in
		x) XZ=1 ;;
		s) SUM=$OPTARG; [ -n "$SUM" ] || { echo "fetch: empty checksum" >&2; exit 2; } ;;
		*) exit 2 ;;
	esac
done
shift $((OPTIND - 1))
[ $# = 2 ] || { echo "usage: $0 [-x] [-s SHA256] URL FILE" >&2; exit 2; }
URL=$1 FILE=$2
PART=$FILE.part.$$
trap 'rm -f "$PART" "$PART.xz"' EXIT

matches() { [ -f "$1" ] && echo "$SUM  $1" | sha256sum -c --status; }

CACHED=''
if [ -n "$SUM" ]; then
	if matches "$FILE"; then exit 0; fi
	[ -z "${VINTNER_FETCH_CACHE:-}" ] || CACHED=$VINTNER_FETCH_CACHE/$SUM
	if [ -n "$CACHED" ] && matches "$CACHED"; then
		cp "$CACHED" "$PART"
		mv "$PART" "$FILE"
		exit 0
	fi
fi

# A connection that delivers next to nothing for a minute counts as failed too.
curl -sSfL --retry 5 --retry-all-errors --retry-delay "${VINTNER_FETCH_DELAY:-5}" \
	--connect-timeout 30 --speed-limit 1000 --speed-time 60 "$URL" -o "$PART" ||
	{ rc=$?; echo "fetch: cannot download $URL" >&2; exit "$rc"; }
if [ -n "$SUM" ] && ! matches "$PART"; then
	echo "fetch: $URL does not have the SHA256 $SUM" >&2
	exit 1
fi
if [ -n "$CACHED" ]; then
	mkdir -p "$VINTNER_FETCH_CACHE"
	cp "$PART" "$CACHED.$$"
	mv "$CACHED.$$" "$CACHED"
fi
if [ -n "$XZ" ]; then
	mv "$PART" "$PART.xz"
	xz -dc "$PART.xz" > "$PART"
fi
mv "$PART" "$FILE"
