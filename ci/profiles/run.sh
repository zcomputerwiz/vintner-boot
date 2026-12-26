#!/bin/bash
# The multi-profile layout of ADR-0004 on a real kernel and Debian's systemd-boot
# 257, installed through the real publisher, bless service and next-boot (UEFI).
#
#   ci/profiles/run.sh
#
# Requires what ci/publish/run.sh requires.
set -euo pipefail

FIRMWARE=uefi
cd "$(dirname "$0")/../.."

OUT="ci/out/profiles"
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

VINTNER_BIN="$OUT/vintner"
[ -f "$VINTNER_BIN" ] || (cd src && CGO_ENABLED=0 go build -o "../$VINTNER_BIN" ./cmd/vintner)

# --- the golden disk: os-1 GOOD (original layout), then the default layout ---
PREP_RAW="$OUT/prep.raw"
PREP_VARS="$OUT/prep-vars.fd"
cp --sparse=always "$BASE_RAW" "$PREP_RAW"
cp "$BASE_VARS" "$PREP_VARS"

echo "Prep 1: install systemd-ukify and systemd-boot-efi..."
SEED=$(make_seed "prep-install" "DEBIAN_FRONTEND=noninteractive apt-get -y install systemd-ukify systemd-boot-efi && apt-mark hold linux-image-cloud-amd64 linux-image-$KERNEL_ABI")
run_qemu "$PREP_RAW" "$SEED" "$OUT/prep-install.log" 600 "$PREP_VARS"
grep -q "=== OP EXIT: 0 ===" "$OUT/prep-install.log" || { echo "prep install failed" >&2; exit 1; }

echo "Prep 2: this build's vintner, the hooks, the layout and one variant..."
LOOP=$(ci/lib/loop-attach.sh "$PREP_RAW")
sudo mount "${LOOP}p1" "$MNT"
sudo cp "$VINTNER_BIN" "$MNT/usr/sbin/vintner"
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
SEED=$(make_seed "prep-bless" "true")
run_qemu "$PREP_RAW" "$SEED" "$OUT/prep-bless.log" 180 "$PREP_VARS"

# snap <disk> <name>: what is on boot storage, as JSON, for evaluate
snap() {
	python3 ci/profiles/inspector.py snap --disk "$1" --offset "$BS_OFFSET" --vintner-bin "$VINTNER_BIN" --out "$OUT/snap-$2.json"
}
# boot <case> <disk> <vars> <name> [command]: one boot, then the snapshot after it
boot() {
	local seed
	seed=$(make_seed "$1-$4" "${5:-true}")
	run_qemu "$2" "$seed" "$OUT/$1-$4.log" "${BOOT_TIMEOUT:-180}" "$3"
	snap "$2" "$1-$4"
}
newcase() { # name: a copy of the golden disk
	cp --sparse=always "$PREP_RAW" "$OUT/$1.raw"
	cp "$PREP_VARS" "$OUT/$1-vars.fd"
}
snap "$PREP_RAW" prep

# --- L1: publish, boot, bless, a variant boot and back ------------------------
newcase L1
D="$OUT/L1.raw"; V="$OUT/L1-vars.fd"
# shellcheck disable=SC2016 # the guest expands it
boot L1 "$D" "$V" op 'set -e
echo "# profiles" >> /etc/initramfs-tools/conf.d/vintner-test
update-initramfs -u -k "$(uname -r)"'
grep -q "=== OP EXIT: 0 ===" "$OUT/L1-op.log" || { tr -d '\r' < "$OUT/L1-op.log" | tail -n 40 >&2; exit 1; }
boot L1 "$D" "$V" b1
boot L1 "$D" "$V" opv 'vintner next-boot variant safe --generation 2'
grep -q "=== OP EXIT: 0 ===" "$OUT/L1-opv.log" || { tr -d '\r' < "$OUT/L1-opv.log" | tail -n 40 >&2; exit 1; }
boot L1 "$D" "$V" b2
boot L1 "$D" "$V" b3

# --- L2: a broken candidate in this layout falls back to os-1 -----------------
newcase L2
D="$OUT/L2.raw"; V="$OUT/L2-vars.fd"
# shellcheck disable=SC2016 # the guest expands it
boot L2 "$D" "$V" op 'set -e
cat <<'"'"'SH'"'"' > /etc/initramfs-tools/scripts/init-top/break-test
#!/bin/sh
PREREQ=""
prereqs() { echo "$PREREQ"; }
case $1 in prereqs) prereqs; exit 0;; esac
echo c > /proc/sysrq-trigger
SH
chmod +x /etc/initramfs-tools/scripts/init-top/break-test
update-initramfs -u -k "$(uname -r)"
rm -f /etc/initramfs-tools/scripts/init-top/break-test'
grep -q "=== OP EXIT: 0 ===" "$OUT/L2-op.log" || { tr -d '\r' < "$OUT/L2-op.log" | tail -n 40 >&2; exit 1; }
for B in b1 b2 b3; do
	RUN_QEMU_STOP_ON="Kernel panic - not syncing" BOOT_TIMEOUT=120 boot L2 "$D" "$V" "$B"
done
boot L2 "$D" "$V" b4
boot L2 "$D" "$V" b5

printf "ID\tCase\tStatus\tEvidence\n" > "$RESULTS"
python3 ci/profiles/inspector.py evaluate --out "$OUT" --results-file "$RESULTS"
echo "=== results ==="
cat "$RESULTS"
! awk -F'\t' 'NR > 1 && $3 != "PASS"' "$RESULTS" | grep . >/dev/null
