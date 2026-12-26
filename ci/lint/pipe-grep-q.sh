#!/usr/bin/env bash
# SPDX-License-Identifier: GPL-2.0-or-later
# Refuses "command | grep -q" in shell scripts. grep -q exits at the first
# match; the command before it then dies of SIGPIPE if it still has output, and
# under pipefail a line that is there reads as missing. It depends on timing.
# "command | grep PATTERN >/dev/null" reads its input to the end.
set -euo pipefail
cd "${1:-$(dirname "$0")/../..}"

if git grep -nE '(^|[^|])\|[[:space:]]*(sudo )?grep ([^|]*[[:space:]])?(-[a-zA-Z]*q|--quiet)' -- '*.sh' ':!ci/lint/pipe-grep-q.sh'; then
	echo 'FAIL: "| grep -q" can miss a line that is there; use "| grep PATTERN >/dev/null"' >&2
	exit 1
fi
echo "ok: no script pipes into grep -q"
