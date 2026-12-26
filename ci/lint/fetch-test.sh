#!/usr/bin/env bash
# SPDX-License-Identifier: GPL-2.0-or-later
# Tests recovery/fetch.sh against a local server that fails at first, and
# refuses downloads from the Debian archive that do not go through it.
# Needs: curl, xz, python3. No root, no network.
set -euo pipefail
cd "$(dirname "$0")/../.."

bad=0
# shellcheck disable=SC2016
if git grep -nE 'curl .*(\$MIRROR|\$\{?BASE_URL)' -- '*.sh' ':!ci/lifecycle' ':!ci/lint/fetch-test.sh'; then
	echo "FAIL: download with recovery/fetch.sh, which tries again and leaves no broken file" >&2
	bad=1
fi

T=$(mktemp -d)
SERVER=''
trap '[ -z "$SERVER" ] || kill "$SERVER" 2>/dev/null; rm -rf "$T"' EXIT
mkdir "$T/www"
echo "a package" > "$T/www/good.deb"
echo "Package: x" | xz > "$T/www/Packages.xz"
echo "not xz" > "$T/www/broken.xz"
SUM=$(sha256sum "$T/www/good.deb" | cut -d' ' -f1)

# Picks a free port now, but answers only after a second, and then with an error
# to the first two requests for every path.
cat > "$T/server.py" <<'PY'
import collections, http.server, os, sys, time
os.chdir(sys.argv[1])
seen = collections.Counter()
class H(http.server.SimpleHTTPRequestHandler):
    def do_GET(self):
        seen[self.path] += 1
        if seen[self.path] <= 2:
            self.send_error(503)
        else:
            super().do_GET()
    def log_message(self, *a):
        pass
s = http.server.HTTPServer(("127.0.0.1", 0), H, bind_and_activate=False)
s.server_bind()
with open(sys.argv[2] + ".new", "w") as f:
    f.write(str(s.server_address[1]))
os.rename(sys.argv[2] + ".new", sys.argv[2])
time.sleep(1)
s.server_activate()
s.serve_forever()
PY
python3 -I "$T/server.py" "$T/www" "$T/port" &
SERVER=$!
for _ in $(seq 100); do [ -f "$T/port" ] && break; sleep 0.1; done
URL=http://127.0.0.1:$(cat "$T/port")
export VINTNER_FETCH_DELAY=1 no_proxy=127.0.0.1

check() { # NAME WANT-EXIT(0|1) COMMAND...
	local name=$1 want=$2 rc=0
	shift 2
	"$@" 2> "$T/err" || rc=1
	if [ "$rc" = "$want" ]; then echo "ok: $name"; else echo "FAIL: $name (exit $rc)"; cat "$T/err"; bad=1; fi
}
F="sh recovery/fetch.sh"
# shellcheck disable=SC2086
{
	check "a server that refuses, then errs, then answers" 0 $F -s "$SUM" "$URL/good.deb" "$T/a.deb"
	check "the file is the one served" 0 cmp "$T/a.deb" "$T/www/good.deb"
	check "an .xz is written decompressed" 0 $F -x "$URL/Packages.xz" "$T/Packages"
	check "its content" 0 grep -qx "Package: x" "$T/Packages"
	check "a broken .xz fails" 1 $F -x "$URL/broken.xz" "$T/broken"
	check "and leaves no file" 1 test -e "$T/broken"
	check "a wrong checksum fails" 1 $F -s "${SUM/[0-9a-f]/x}" "$URL/good.deb" "$T/wrong.deb"
	check "and leaves no file" 1 test -e "$T/wrong.deb"
	check "a file that is not there fails" 1 $F "$URL/none" "$T/none"
	check "and leaves no file" 1 test -e "$T/none"
	echo "cut off" > "$T/b.deb"
	check "a damaged file from before is replaced" 0 $F -s "$SUM" "$URL/good.deb" "$T/b.deb"
	check "by the right one" 0 cmp "$T/b.deb" "$T/www/good.deb"
	export VINTNER_FETCH_CACHE="$T/cache"
	check "a download goes into the cache" 0 $F -s "$SUM" "$URL/good.deb" "$T/c.deb"
	kill "$SERVER"; wait "$SERVER" 2>/dev/null || true; SERVER=''
	check "a file that matches needs no network" 0 $F -s "$SUM" "$URL/good.deb" "$T/a.deb"
	check "nor does one in the cache" 0 $F -s "$SUM" "$URL/good.deb" "$T/d.deb"
	check "the cached file" 0 cmp "$T/d.deb" "$T/www/good.deb"
	echo "damaged" > "$T/cache/$SUM"
	check "a damaged cache entry is not used" 1 $F -s "$SUM" "$URL/good.deb" "$T/e.deb"
}
check "nothing is left over" 1 compgen -G "$T/*.part*"
exit $bad
