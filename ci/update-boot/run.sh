#!/bin/bash
# SPDX-License-Identifier: GPL-2.0-or-later
#
# Boots that only install updates, in systemd's offline update mode, on an installed
# machine (docs/update-boots.md): such a boot costs the image no try and does not mark
# it GOOD, and an update that hangs still ends in recovery. See README.md for the rows.
#
# Requires: what ci/lib/vintner-base.sh does.
set -euo pipefail
case "$#:${1:-}" in
	1:uefi | 1:bios) ;;
	*)
		echo "Usage: $0 uefi | bios" >&2
		exit 1
		;;
esac
FIRMWARE=$1
cd "$(dirname "$0")/../.."
OUT=ci/out/update-boot/$FIRMWARE
ROWS=$OUT/rows.tsv
MNT=$OUT/mnt
export MTOOLS_SKIP_CHECK=1
mkdir -p "$OUT" "$MNT"
LOOP=""
# shellcheck disable=SC2317 # run by the EXIT trap
cleanup() {
	local rc=$? l
	mountpoint -q "$MNT" && sudo umount "$MNT"
	[ -z "$LOOP" ] || sudo losetup -d "$LOOP"
	if [ "$rc" != 0 ]; then
		for l in "$OUT"/[0-9]*.txt; do
			[ -f "$l" ] && { echo "--- last 40 lines of $l ---"; tail -n 40 "$l"; }
		done
	fi
}
trap cleanup EXIT

VINTNER_LAYOUT="" ./ci/lib/vintner-base.sh "$FIRMWARE" "$OUT"
# shellcheck source=/dev/null # written by vintner-base.sh
. "$OUT/base.env"
DISK=$OUT/test.raw
VARS=$OUT/test-vars.fd
cp --sparse=always "$BASE_RAW" "$DISK"
# Fresh firmware settings: those of the base name its disks at other places, and the
# firmware would start its shell before a disk it does not know.
[ "$FIRMWARE" = bios ] || cp "${CODE_FD/_CODE/_VARS}" "$VARS"

LOOP=$(sudo losetup -f --show -o "$((ROOT_START * 512))" --sizelimit "$((ROOT_SECTORS * 512))" "$DISK")
sudo mount "$LOOP" "$MNT"
sudo touch "$MNT/etc/cloud/cloud-init.disabled"
# A login prompt that starts on the console cuts off everyone who writes to it.
sudo ln -sf /dev/null "$MNT/etc/systemd/system/serial-getty@ttyS0.service"
# An ordinary start: a report, and it asks for updates as a product does.
sudo tee "$MNT/usr/local/bin/vintner-lifecycle-report.sh" >/dev/null <<'EOF'
#!/bin/bash
exec > /dev/ttyS0 2>&1
echo "ORDINARY: bless=$(systemctl is-active vintner-bless.service) update-boot=$(systemctl is-active vintner-update-boot.service)"
ln -s /var/lib/product-updates /system-update
sync
systemctl poweroff --no-block
EOF
# The product's update service. With /root/hang it never gets as far as taking the
# request away: the machine is switched off under it.
sudo tee "$MNT/usr/local/bin/product-update" >/dev/null <<'EOF'
#!/bin/bash
exec > /dev/ttyS0 2>&1
echo "UPDATE: bless=$(systemctl is-active vintner-bless.service) update-boot=$(systemctl is-active vintner-update-boot.service)"
if [ -e /root/hang ]; then
	echo "UPDATE: hangs"
	sync
	echo o > /proc/sysrq-trigger
	sleep 60
fi
rm /system-update
echo "UPDATE: done"
sync
systemctl poweroff --no-block
EOF
sudo chmod 0755 "$MNT/usr/local/bin/product-update"
sudo tee "$MNT/etc/systemd/system/product-update.service" >/dev/null <<'EOF'
[Unit]
Description=Install the product's updates
DefaultDependencies=no
Requires=sysinit.target
After=sysinit.target system-update-pre.target
Before=system-update.target shutdown.target
[Service]
Type=oneshot
ExecStart=/usr/local/bin/product-update
EOF
sudo mkdir -p "$MNT/etc/systemd/system/system-update.target.wants"
sudo ln -s ../product-update.service "$MNT/etc/systemd/system/system-update.target.wants/product-update.service"
sudo umount "$MNT"
sudo losetup -d "$LOOP"
LOOP=""

ACCEL=tcg
[ -w /dev/kvm ] && ACCEL=kvm
N=0
boot() { # one start of the machine, until it switches itself off
	local fw=()
	N=$((N + 1))
	[ "$FIRMWARE" = bios ] || fw=(-drive "if=pflash,format=raw,unit=0,readonly=on,file=$CODE_FD" -drive "if=pflash,format=raw,unit=1,file=$VARS")
	LOG=$OUT/$N.txt
	timeout 180 qemu-system-x86_64 -machine "q35,accel=$ACCEL" "${fw[@]}" -m 2048 -smp 2 -nodefaults -display none -monitor none \
		-no-reboot -serial "file:$OUT/$N.log" -drive "file=$DISK,format=raw,if=virtio" || true
	tr -d '\r' < "$OUT/$N.log" | sed 's/\x1b\[[0-9;?]*[A-Za-z]//g' > "$LOG"
}
hang() { # on|off
	LOOP=$(sudo losetup -f --show -o "$((ROOT_START * 512))" --sizelimit "$((ROOT_SECTORS * 512))" "$DISK")
	sudo mount "$LOOP" "$MNT"
	if [ "$1" = on ]; then sudo touch "$MNT/root/hang"; else sudo rm -f "$MNT/root/hang"; fi
	sudo umount "$MNT"
	sudo losetup -d "$LOOP"
	LOOP=""
}
BS="$DISK@@$BS_OFFSET"
tries() { # how many tries the loader finds for generation 1
	local v
	if [ "$FIRMWARE" = uefi ]; then
		mdir -b -i "$BS" ::/loader/entries | sed -n 's/.*vintner-os-1+\([0-9]*\)-[0-9]*\.conf$/\1/p'
		return
	fi
	v=$(mtype -i "$BS" ::/grub/grubenv | sed -n 's/^VINTNER_T_1=//p')
	[ "$v" = 0 ] && v=
	echo "${#v}"
}
state_sum() { mcopy -n -s -i "$BS" ::/vintner/state "$OUT/state-$N" && cat "$OUT/state-$N"/* | sha256sum; }
printf 'ID\tStatus\tEvidence\n' > "$ROWS"
FAILED=0
check() { # id evidence command...
	local id=$1 evidence=$2 status=PASS
	shift 2
	"$@" || { status=FAIL; FAILED=$((FAILED + 1)); }
	printf '%s\t%s\t%s\n' "$FIRMWARE-$id" "$status" "$evidence" | tee -a "$ROWS"
}
rm -rf "$OUT"/state-*
said() { grep -aoE 'vintner bless: update boot: .*' "$LOG" | head -n 1 || true; }
ordinary() { grep -aqx 'ORDINARY: bless=active update-boot=inactive' "$LOG" && [ "$(tries)" = 3 ]; }
updated() { grep -aqx 'UPDATE: bless=inactive update-boot=active' "$LOG" && grep -aqx "UPDATE: $1" "$LOG" && [ "$(tries)" = "$2" ]; }

# 1. An ordinary start, then a boot that installs updates.
boot
check 1-ordinary-start "$(grep -a '^ORDINARY: ' "$LOG"); $(tries) tries" ordinary
BEFORE=$(state_sum)
boot
check 2-update-boot-costs-no-try "$(said); $(tries) tries" updated "done" 3
r3() { [ "$(state_sum)" = "$BEFORE" ]; }
check 3-update-boot-is-not-a-good-boot "the manifest is byte for byte the same" r3
boot
check 4-ordinary-start-after-it "$(grep -a '^ORDINARY: ' "$LOG"); $(tries) tries" ordinary

# 2. The update hangs before it takes its request away, at every start.
hang on
boot
check 5-hanging-update-first-start "$(said); $(tries) tries" updated hangs 3
for left in 2 1 0; do
	boot
	check "6-hanging-update-$left-left" "$(said); $(tries) tries" updated hangs "$left"
done
boot
r7() { grep -aq "VINTNER-RECOVERY-REARM slot=a ok" "$LOG"; }
check 7-recovery-starts "$(grep -a 'VINTNER-RECOVERY-REARM' "$LOG" | head -n 1)" r7

rm -f "$DISK" "$BASE_RAW"
if [ "$FAILED" != 0 ]; then
	echo "FAIL: $FAILED row(s) failed, see $ROWS"
	exit 1
fi
echo "PASS: all rows, see $ROWS"
