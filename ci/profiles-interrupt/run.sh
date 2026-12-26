#!/bin/bash
# SPDX-License-Identifier: GPL-2.0-or-later
#
# A power cut at each durable step of a publish and of a garbage collection in the
# multi-profile layout of ADR-0004 (UEFI), on a real kernel and Debian's systemd-boot.
#
#   ci/profiles-interrupt/run.sh
#
# The mechanism is ci/publish-interrupt's: a build tagged vintner_testpoints resets
# the machine (sysrq b) at the named point when VINTNER_TEST_INTERRUPT names it.
set -euo pipefail

FIRMWARE=uefi
cd "$(dirname "$0")/../.."

OUT="ci/out/profiles-interrupt"
MNT="$OUT/mnt"
RESULTS="$OUT/results.tsv"
export MTOOLS_SKIP_CHECK=1
mkdir -p "$OUT" "$MNT"

LOOP=""
cleanup() {
	local rc=$?
	if [ -n "${MNT:-}" ] && mountpoint -q "$MNT"; then sudo umount "$MNT" || true; fi
	if [ -n "${LOOP:-}" ]; then sudo losetup -d "$LOOP" || true; fi
	if [ "$rc" != 0 ]; then
		echo "=== Failure: the last 60 lines of each boot log ==="
		for l in "$OUT"/*.log; do
			[ -f "$l" ] && { echo "--- $l ---"; tr -d '\r' < "$l" | tail -n 60; }
		done
	fi
}
trap cleanup EXIT

./ci/lib/vintner-base.sh "$FIRMWARE" "$OUT"
# shellcheck source=/dev/null # written by vintner-base.sh
. "$OUT/base.env"
# shellcheck source=ci/lib/vintner-qemu.sh
. ci/lib/vintner-qemu.sh

TAGGED_BIN="$OUT/vintner-tagged"
DEFAULT_BIN="$OUT/vintner-default"
(cd src && CGO_ENABLED=0 go build -tags vintner_testpoints -o "../$TAGGED_BIN" ./cmd/vintner)
(cd src && CGO_ENABLED=0 go build -o "../$DEFAULT_BIN" ./cmd/vintner)

# The default build carries no testpoint, and the tagged one carries the new ones.
POINTS=(profiles-uki-renamed profiles-variants-written renamed trying-recorded gc-profile-entries-removed gc-files-removed gc-record-removed)
if grep -a -q -F -e VINTNER_TEST_INTERRUPT -e vintner-testpoint "$DEFAULT_BIN"; then
	echo "FAIL: the default binary contains testpoint strings" >&2; exit 1
fi
for tp in "${POINTS[@]}"; do
	if grep -a -q -F "$tp" "$DEFAULT_BIN"; then echo "FAIL: the default binary contains '$tp'" >&2; exit 1; fi
	if ! grep -a -q -F "$tp" "$TAGGED_BIN"; then echo "FAIL: the tagged binary lacks '$tp'" >&2; exit 1; fi
done

# --- the golden disk: os-1 GOOD (original layout), then the default layout, the tagged binary ---
PREP_RAW="$OUT/prep.raw"
PREP_VARS="$OUT/prep-vars.fd"
cp --sparse=always "$BASE_RAW" "$PREP_RAW"
cp "$BASE_VARS" "$PREP_VARS"

echo "Prep 1: install systemd-ukify and systemd-boot-efi..."
SEED=$(make_seed "prep-install" "DEBIAN_FRONTEND=noninteractive apt-get -y install systemd-ukify systemd-boot-efi && apt-mark hold linux-image-cloud-amd64 linux-image-$KERNEL_ABI")
run_qemu "$PREP_RAW" "$SEED" "$OUT/prep-install.log" 600 "$PREP_VARS"
grep -q "=== OP EXIT: 0 ===" "$OUT/prep-install.log" || { echo "prep install failed" >&2; exit 1; }

echo "Prep 2: the tagged vintner, the hooks, the layout and one variant..."
LOOP=$(ci/lib/loop-attach.sh "$PREP_RAW")
sudo mount "${LOOP}p1" "$MNT"
sudo cp "$TAGGED_BIN" "$MNT/usr/sbin/vintner"
sudo chmod 0755 "$MNT/usr/sbin/vintner"
sudo ln -sf /usr/sbin/vintner "$MNT/usr/bin/vintner"
sudo chmod 0755 "$MNT/etc/kernel/postinst.d/zz-vintner" "$MNT/etc/initramfs/post-update.d/zz-vintner"
sudo mkdir -p "$MNT/etc/vintner/variants.d"
sudo rm "$MNT/etc/vintner/layout" # it said "separate": from here on the default applies
printf 'title=Safe Mode\ntokens=wexmode=safe\n' | sudo tee "$MNT/etc/vintner/variants.d/safe.conf" > /dev/null
sudo umount "$MNT"
sudo losetup -d "$LOOP"
LOOP=""

echo "Prep 3: boot once so that os-1 is blessed GOOD..."
run_qemu "$PREP_RAW" "$(make_seed "prep-bless" "true")" "$OUT/prep-bless.log" 180 "$PREP_VARS"

snap() { # disk name
	python3 ci/profiles/inspector.py snap --disk "$1" --offset "$BS_OFFSET" --vintner-bin "$TAGGED_BIN" --out "$OUT/snap-$2.json"
}
# boot <case> <disk> <vars> <name> [command]: one boot, then the snapshot after it
boot() {
	local seed
	seed=$(make_seed "$1-$4" "${5:-true}")
	run_qemu "$2" "$seed" "$OUT/$1-$4.log" "${BOOT_TIMEOUT:-180}" "$3"
	snap "$2" "$1-$4"
}
# publish_round <disk> <vars> <tag>: a publish that completes, then the boot that blesses it
publish_round() {
	# shellcheck disable=SC2016 # the guest expands it
	boot "$3" "$1" "$2" op 'set -e
echo "# '"$3"'" > /etc/initramfs-tools/conf.d/vintner-case
update-initramfs -u -k "$(uname -r)"'
	grep -q "=== OP EXIT: 0 ===" "$OUT/$3-op.log" || { tr -d '\r' < "$OUT/$3-op.log" | tail -n 40 >&2; exit 1; }
	boot "$3" "$1" "$2" bless
}

# --- the garbage-collection disk: generations 1 (original layout), 2, 3, 4 (profiles), all GOOD ---
GC_RAW="$OUT/gc-prep.raw"
GC_VARS="$OUT/gc-prep-vars.fd"
cp --sparse=always "$PREP_RAW" "$GC_RAW"
cp "$PREP_VARS" "$GC_VARS"
for r in 1 2 3; do publish_round "$GC_RAW" "$GC_VARS" "gcprep$r"; done
snap "$GC_RAW" gcprep
python3 ci/profiles-interrupt/inspector.py verify-gc --snap "$OUT/snap-gcprep.json"
snap "$PREP_RAW" prep

# run_case <case> <testpoint> <golden disk> <golden vars> <golden snapshot>
run_case() {
	local c="$1" tp="$2"
	cp --sparse=always "$3" "$OUT/$c.raw"
	cp "$4" "$OUT/$c-vars.fd"
	local d="$OUT/$c.raw" v="$OUT/$c-vars.fd"
	cp "$OUT/snap-$5.json" "$OUT/snap-$c-pre.json"
	echo "=== $c: power cut at $tp ==="
	# The cut: QEMU exits with the machine. The debug console keeps the line the serial console may lose.
	RUN_QEMU_DEBUGCON=1 BOOT_TIMEOUT=120 boot "$c" "$d" "$v" op "set -e
systemctl stop serial-getty@ttyS0.service 2>/dev/null || true
echo '# $c' > /etc/initramfs-tools/conf.d/vintner-case
VINTNER_TEST_INTERRUPT='$tp' update-initramfs -u -k \"\$(uname -r)\" 2>&1 | tee /dev/ttyS0"
	boot "$c" "$d" "$v" b1
	# shellcheck disable=SC2016 # the guest expands it
	boot "$c" "$d" "$v" rop 'set -e
echo "# recovery publish" >> /etc/initramfs-tools/conf.d/vintner-case
update-initramfs -u -k "$(uname -r)" 2>&1 | tee /dev/ttyS0'
	boot "$c" "$d" "$v" b2
	python3 ci/profiles-interrupt/inspector.py evaluate --out "$OUT" --case "$c" --testpoint "$tp" --results-file "$RESULTS"
}

printf "ID\tCase\tStatus\tEvidence\n" > "$RESULTS"
run_case Q1 profiles-uki-renamed "$PREP_RAW" "$PREP_VARS" prep
run_case Q2 profiles-variants-written "$PREP_RAW" "$PREP_VARS" prep
run_case Q3 renamed "$PREP_RAW" "$PREP_VARS" prep
run_case Q4 trying-recorded "$PREP_RAW" "$PREP_VARS" prep
run_case Q5 gc-profile-entries-removed "$GC_RAW" "$GC_VARS" gcprep
run_case Q6 gc-files-removed "$GC_RAW" "$GC_VARS" gcprep
run_case Q7 gc-record-removed "$GC_RAW" "$GC_VARS" gcprep

echo "=== results ==="
cat "$RESULTS"
! awk -F'\t' 'NR > 1 && $3 != "PASS"' "$RESULTS" | grep . >/dev/null
