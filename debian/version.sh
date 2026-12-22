#!/bin/sh
# SPDX-License-Identifier: GPL-2.0-or-later
# Prints the version of the binary packages. It grows with every commit, so apt offers
# a newer build as an upgrade: <changelog version>+git<commit time, UTC>.<commit>, and
# .dirty when tracked files were changed. The commit comes from debian/source-commit in
# a `git archive`, else from git. VINTNER_VERSION replaces the whole version.
set -eu
cd "$(dirname "$0")/.."
if [ -n "${VINTNER_VERSION:-}" ]; then
	echo "$VINTNER_VERSION"
	exit 0
fi
base=$(dpkg-parsechangelog -S Version)
# The checkout may belong to another user, as in a container.
vcs() { git -c "safe.directory=*" "$@" 2>/dev/null; }
time='' commit='' dirty=''
read -r time commit < debian/source-commit || true
case $time in
*Format*) # not an archive; a git repository further up is not this source
	time='' commit=''
	if prefix=$(vcs rev-parse --show-prefix) && [ -z "$prefix" ]; then
		time=$(vcs log -1 --format=%ct) commit=$(vcs log -1 --format=%H)
		vcs diff --quiet HEAD -- || dirty=.dirty
	fi
	;;
esac
if [ -z "$time" ] || [ -z "$commit" ]; then
	echo "debian/version.sh: no commit found, so the packages get version $base and apt sees no upgrade; set VINTNER_VERSION" >&2
	echo "$base"
	exit 0
fi
echo "$base+git$(date -u -d "@$time" +%Y%m%d%H%M%S).$(printf %.8s "$commit")$dirty"
