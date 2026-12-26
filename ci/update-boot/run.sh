#!/bin/bash
# SPDX-License-Identifier: GPL-2.0-or-later
#
# Boots that only install updates, in systemd's offline update mode, on an installed
# machine (docs/update-boots.md): such a boot costs the image no try and does not mark
# it GOOD, and an update that hangs still ends in recovery. Then such boots install newer
# versions of vintner-core, with power cuts, and the last release. See README.md for the rows.
#
# Requires: what ci/lib/vintner-base.sh does; the packages of ci/package/build-debs.sh
# (VINTNER_DEBS, default ci/out/vintner-debs).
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
PRODUCT_UNIT="[Unit]
Description=Install the product's updates
DefaultDependencies=no
Requires=sysinit.target
After=sysinit.target system-update-pre.target
Before=system-update.target shutdown.target
[Service]
Type=oneshot
ExecStart=/usr/local/bin/product-update"
sudo tee "$MNT/etc/systemd/system/product-update.service" >/dev/null <<<"$PRODUCT_UNIT"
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
		-no-reboot -serial "file:$OUT/$N.log" -chardev "file,id=dbg,path=$OUT/$N.dbg" -device isa-debugcon,iobase=0xe9,chardev=dbg -drive "file=$DISK,format=raw,if=virtio" || true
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

# 3. The product installs newer versions of vintner-core itself, on a fresh disk.
(cd src && CGO_ENABLED=0 go build -tags vintner_testpoints -o "../$OUT/vintner-testpoints" ./cmd/vintner)
CORE=$(compgen -G "${VINTNER_DEBS:-ci/out/vintner-debs}/vintner-core_*.deb" | head -n 1)
V1=$(dpkg-deb -f "$CORE" Version)
cp --sparse=always "$BASE_RAW" "$DISK"
[ "$FIRMWARE" = bios ] || cp "${CODE_FD/_CODE/_VARS}" "$VARS"
LOOP=$(sudo losetup -f --show -o "$((ROOT_START * 512))" --sizelimit "$((ROOT_SECTORS * 512))" "$DISK")
sudo mount "$LOOP" "$MNT"
for n in 2 3 4 6; do # the package under test, with a higher version and the power cuts built in
	rm -rf "$OUT/core"
	dpkg-deb -R "$CORE" "$OUT/core"
	sed -i "s/^Version: .*/&+update$n/" "$OUT/core/DEBIAN/control"
	install -m 0755 "$OUT/vintner-testpoints" "$OUT/core/usr/sbin/vintner"
	dpkg-deb --root-owner-group -b "$OUT/core" "$OUT/core$n.deb" >/dev/null
	sudo cp "$OUT/core$n.deb" "$MNT/root/"
done
rm -rf "$OUT/core" # the last release
dpkg-deb -R "$CORE" "$OUT/core"
sed -i "s/^Version: .*/Version: 0~previous/" "$OUT/core/DEBIAN/control"
PREVIOUS=$(ci/lib/previous-release.sh "$OUT/core" "$OUT/previous")
dpkg-deb --root-owner-group -b "$OUT/core" "$OUT/core5.deb" >/dev/null
sudo cp "$OUT/core5.deb" "$MNT/root/"
sudo touch "$MNT/etc/cloud/cloud-init.disabled"
sudo ln -sf /dev/null "$MNT/etc/systemd/system/serial-getty@ttyS0.service"
sudo chmod 0755 "$MNT/etc/kernel/postinst.d/zz-vintner" "$MNT/etc/initramfs/post-update.d/zz-vintner"
sudo tee "$MNT/root/report" >/dev/null <<'EOF'
echo "$1: bless=$(systemctl is-active vintner-bless.service) update-boot=$(systemctl is-active vintner-update-boot.service)"
echo "VERSION: $(dpkg-query -W -f '${Version} ${db:Status-Status}' vintner-core)"
# One long line, read by the rows: no kernel message (it mounts a file system) may land in it.
read -r level _ < /proc/sys/kernel/printk
echo 1 > /proc/sys/kernel/printk
echo "STATUS: $(/usr/sbin/vintner status --json | tr -d ' \n')"
sleep 0.2 # until the serial port has it all
echo "$level" > /proc/sys/kernel/printk
EOF
[ "$FIRMWARE" = bios ] || sudo touch "$MNT/root/no-boot-entry"
# An ordinary start: it finishes what a power cut left, and asks for the next update.
sudo tee "$MNT/usr/local/bin/vintner-lifecycle-report.sh" >/dev/null <<'EOF'
#!/bin/bash
exec > /dev/ttyS0 2>&1
# The fresh firmware settings have no entry for vintner, which the health report would say.
if [ -e /root/no-boot-entry ]; then
	/usr/sbin/vintner boot-entry --disk /dev/vda && rm /root/no-boot-entry
fi
. /root/report ORDINARY
if [ -n "$(dpkg --audit)" ]; then
	DEBIAN_FRONTEND=noninteractive dpkg --configure -a
	echo "FINISHED: $?"
	echo "LEFT: $(dpkg --audit | wc -l)"
	. /root/report AFTERWARDS
fi
[ ! -e /root/ask ] || ln -s /var/lib/product-updates /system-update
rm -f /root/ask
sync
systemctl poweroff --no-block
EOF
sudo tee "$MNT/usr/local/bin/product-update" >/dev/null <<'EOF'
#!/bin/bash
exec > /dev/ttyS0 2>&1
export DEBIAN_FRONTEND=noninteractive LC_ALL=C
rm /system-update
sync
case $(cat /root/do) in
	3) VINTNER_TEST_INTERRUPT=renamed dpkg -i /root/core3.deb ;;
	4)
		dpkg --unpack /root/core4.deb
		echo "UPDATE: cut after unpacking"
		sleep 0.2
		echo b > /proc/sysrq-trigger
		sleep 60
		;;
	*) dpkg -i "/root/core$(cat /root/do).deb" ;;
esac
echo "INSTALLED: $?"
. /root/report UPDATE
sync
systemctl poweroff --no-block
EOF
sudo chmod 0755 "$MNT/usr/local/bin/product-update"
sudo tee "$MNT/etc/systemd/system/product-update.service" >/dev/null <<<"$PRODUCT_UNIT"
sudo mkdir -p "$MNT/etc/systemd/system/system-update.target.wants"
sudo ln -s ../product-update.service "$MNT/etc/systemd/system/system-update.target.wants/product-update.service"
sudo umount "$MNT"
sudo losetup -d "$LOOP"
LOOP=""

ask() { # core package: the next start asks for it
	LOOP=$(sudo losetup -f --show -o "$((ROOT_START * 512))" --sizelimit "$((ROOT_SECTORS * 512))" "$DISK")
	sudo mount "$LOOP" "$MNT"
	echo "$1" | sudo tee "$MNT/root/do" "$MNT/root/ask" >/dev/null
	sudo umount "$MNT"
	sudo losetup -d "$LOOP"
	LOOP=""
}
recovery_sum() { # everything that no package may touch: recovery, the boot loaders and their settings
	{
		mcopy -n -s -i "$BS" ::/EFI/Linux "$OUT/state-r$N" && cat "$OUT/state-r$N"/vintner-recovery-*
		for s in a b; do for f in vmlinuz initrd.img slot.cfg; do mcopy -n -i "$BS" "::/vintner/bios/recovery-$s/$f" -; done; done
		mcopy -n -i "$BS" ::/grub/grub.cfg -
		for f in EFI/BOOT/BOOTX64.EFI EFI/vintner/systemd-bootx64.efi loader/loader.conf; do mcopy -n -i "$DISK@@$ESP_OFFSET" "::/$f" -; done
	} | sha256sum
}
# told WORD PYTHON: whether the last status that followed the line "WORD: ..." satisfies an expression over it
told() {
	python3 - "$LOG" "$1" "$2" <<'EOF'
import json, sys
found = None
seen = False
for line in open(sys.argv[1], errors="replace"):
    if line.startswith(sys.argv[2] + ": bless="):
        seen = True
    elif seen and line.startswith("STATUS: "):
        found, seen = json.loads(line[8:]), False
if found is None:
    sys.exit(1)
s = found
states = {g["generation"]: g["state"] for g in s["generations"]}
sys.exit(not eval(sys.argv[3], {"s": s, "states": states, "booted": s["booted"]["generation"], "reasons": s.get("restart", {}).get("reasons")}))
EOF
}
brief() { grep -aoE '"booted":\{"kind":"[a-z]*","generation":[0-9]*' "$LOG" | tail -n 1; grep -aoE '"restart":\{[^}]*\}' "$LOG" | tail -n 1; }
seen() { grep -aqxF "$1" "$LOG"; }

ask 2
boot
KEPT=$(recovery_sum)
r8a() { told ORDINARY 'states == {1: "GOOD"} and booted == 1 and s["healthy"] and not s["restart"]["needed"]'; }
check 8a-before-the-update "$V1; $(brief | paste -sd' ')" r8a
boot
r8() {
	seen "INSTALLED: 0" && seen "UPDATE: bless=inactive update-boot=active" && seen "VERSION: $V1+update2 installed" && [ "$(tries)" = 3 ] &&
		told UPDATE 'states == {1: "GOOD", 2: "TRYING"} and booted == 1 and "image" in reasons'
}
check 8-installed-in-an-update-boot "one new image, the old one has $(tries) tries; $(brief | paste -sd' ')" r8
ask 3
boot
r9() { seen "ORDINARY: bless=active update-boot=inactive" && told ORDINARY 'states == {1: "GOOD", 2: "GOOD"} and booted == 2 and not s["restart"]["needed"]'; }
check 9-new-image-is-good "$(brief | paste -sd' ')" r9

# The power goes while the new image is being put in place.
boot
r10() { grep -aq "vintner-testpoint: renamed" "$OUT/$N.dbg" "$LOG" && ! grep -aq '^INSTALLED: ' "$LOG"; }
check 10-power-cut-in-the-publish "reset at the testpoint renamed" r10
ask 4
boot
r11() {
	seen "ORDINARY: bless=active update-boot=inactive" && seen "FINISHED: 0" && seen "LEFT: 0" && seen "VERSION: $V1+update3 installed" &&
		told ORDINARY 'booted in (2, 3) and states[booted] == "GOOD"' && told AFTERWARDS 'states[booted] == "GOOD" and list(states.values()).count("TRYING") <= 1'
}
check 11-next-start-finishes-it "$(grep -aE '^(FINISHED|VERSION): ' "$LOG" | paste -sd' '); $(brief | paste -sd' ')" r11

# The power goes between the unpacking and the configuring of the package.
boot
r12() { seen "UPDATE: cut after unpacking" && ! grep -aq '^INSTALLED: ' "$LOG"; }
check 12-power-cut-after-unpacking "reset with the package half installed" r12
boot
r13() {
	seen "ORDINARY: bless=active update-boot=inactive" && seen "VERSION: $V1+update4 unpacked" && seen "FINISHED: 0" && seen "LEFT: 0" &&
		seen "VERSION: $V1+update4 installed" && told AFTERWARDS 'states[booted] == "GOOD" and states[max(states)] == "TRYING" and reasons == ["image"]'
}
check 13-next-start-finishes-it "$(grep -aE '^(FINISHED|VERSION): ' "$LOG" | paste -sd' '); $(brief | paste -sd' ')" r13
ask 5
boot
r14() { seen "ORDINARY: bless=active update-boot=inactive" && told ORDINARY 'booted == max(states) and states[booted] == "GOOD" and "TRYING" not in states.values() and s["healthy"]'; }
check 14-newest-image-is-good "$(brief | paste -sd' ')" r14
r15() { [ "$(recovery_sum)" = "$KEPT" ]; }
check 15-loaders-and-recovery-untouched "byte for byte the same after all of it" r15

# 4. The last release is put back over the version under test, and has to work with the
# state that it left. Then the version under test comes again.
boot
r16() { seen "INSTALLED: 0" && seen "VERSION: 0~previous installed" && told UPDATE 'states[booted] == "GOOD" and states[max(states)] == "TRYING"'; }
check 16-last-release-put-back "$PREVIOUS published an image; $(brief | paste -sd' ')" r16
ask 6
boot
r17() { seen "VERSION: 0~previous installed" && grep -aq '^ORDINARY: bless=active ' "$LOG" && told ORDINARY 'booted == max(states) and states[booted] == "GOOD" and s["healthy"]'; }
check 17-its-image-is-good "$(brief | paste -sd' ')" r17
boot
r18() { seen "INSTALLED: 0" && seen "VERSION: $V1+update6 installed" && told UPDATE 'states[booted] == "GOOD" and states[max(states)] == "TRYING"'; }
check 18-updated-again "$(brief | paste -sd' ')" r18
boot
r19() { seen "ORDINARY: bless=active update-boot=inactive" && told ORDINARY 'booted == max(states) and states[booted] == "GOOD" and s["healthy"]' && [ "$(recovery_sum)" = "$KEPT" ]; }
check 19-newest-image-is-good "loaders and recovery still the same; $(brief | paste -sd' ')" r19

rm -f "$DISK" "$BASE_RAW" "$OUT"/core[0-9].deb
rm -rf "$OUT/core" "$OUT/previous"
if [ "$FAILED" != 0 ]; then
	echo "FAIL: $FAILED row(s) failed, see $ROWS"
	exit 1
fi
echo "PASS: all rows, see $ROWS"
