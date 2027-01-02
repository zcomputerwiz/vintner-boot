#!/bin/bash
# SPDX-License-Identifier: GPL-2.0-or-later
#
# Updates of the recovery images on an installed machine (docs/recovery-update.md):
# vintner-recovery-update.service writes the image of a newer package at a real
# shutdown, a real reset interrupts it, both recovery images really start, and the
# backup gets the new version only after that. On UEFI with Secure Boot on (tier A),
# so an image that is not signed right does not start. See README.md for the rows.
#
# Requires: what ci/lib/vintner-base.sh does, and for uefi the Secure Boot
# build of the OVMF 4M firmware and virt-fw-vars.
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
OUT=ci/out/recovery-update/$FIRMWARE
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

INSTALL_ARGS=""
[ "$FIRMWARE" = bios ] || INSTALL_ARGS="--secure-boot A --secure-boot-enrolled"
VINTNER_LAYOUT="" VINTNER_INSTALL_ARGS=$INSTALL_ARGS ./ci/lib/vintner-base.sh "$FIRMWARE" "$OUT"
# shellcheck source=/dev/null # written by vintner-base.sh
. "$OUT/base.env"
(cd src && CGO_ENABLED=0 go build -tags vintner_testpoints -o "../$OUT/vintner-testpoints" ./cmd/vintner)

DISK=$OUT/test.raw
VARS=$OUT/test-vars.fd
cp --sparse=always "$BASE_RAW" "$DISK"
if [ "$FIRMWARE" = uefi ]; then
	# Secure Boot on, with the machine key in the firmware's db.
	openssl req -new -x509 -newkey rsa:2048 -nodes -days 3650 -subj "/CN=test PK" -keyout "$OUT/pk.key" -out "$OUT/pk.crt" 2>/dev/null
	owner=8be4df61-93ca-11d2-aa0d-00e098032b8c
	virt-fw-vars --input /usr/share/OVMF/OVMF_VARS_4M.fd --output "$VARS" --set-pk "$owner" "$OUT/pk.crt" \
		--add-kek "$owner" "$OUT/pk.crt" --add-db "$owner" "$OUT/machine-sb/cert.pem" --sb >/dev/null 2>&1
fi

root_mount() {
	LOOP=$(sudo losetup -f --show -o "$((ROOT_START * 512))" --sizelimit "$((ROOT_SECTORS * 512))" "$DISK")
	sudo mount "$LOOP" "$MNT"
}
root_umount() {
	sudo umount "$MNT"
	sudo losetup -d "$LOOP"
	LOOP=""
}

# The machine gets a newer vintner-platform: the same recovery image, whose version
# file says "update-two".
root_mount
P=$MNT/usr/lib/vintner/payloads
sudo mkdir -p "$MNT/usr/lib/vintner"
rm -rf "$OUT/platform"
dpkg-deb -x "$(compgen -G "${VINTNER_DEBS:-ci/out/vintner-debs}/vintner-platform_*.deb" | head -n 1)" "$OUT/platform"
V1=$(cat "$OUT/platform/usr/lib/vintner/payloads/recovery/version")
V2=update-two
python3 ci/lib/change-payloads.py "$OUT/platform/usr/lib/vintner/payloads" recovery
sudo cp "$(compgen -G "${VINTNER_DEBS:-ci/out/vintner-debs}/vintner-core_*.deb" | head -n 1)" "$MNT/root/core.deb"
sudo cp -r "$OUT/platform/usr/lib/vintner/payloads" "$P"
sudo cp "$OUT/vintner-testpoints" "$MNT/usr/local/sbin/vintner-testpoints"
sudo touch "$MNT/etc/cloud/cloud-init.disabled"
# The rows read on the console what the services say, also the lines meant for the journal only.
sudo mkdir -p "$MNT/etc/systemd/journald.conf.d"
printf '[Journal]\nMaxLevelConsole=debug\n' | sudo tee "$MNT/etc/systemd/journald.conf.d/console.conf" >/dev/null
# The report of vintner-base.sh switches the machine off without stopping units.
sudo tee "$MNT/usr/local/bin/vintner-lifecycle-report.sh" >/dev/null <<'EOF'
#!/bin/bash
exec > /dev/ttyS0 2>&1
echo "=== REPORT-BEGIN"
echo "SERVICE: $(systemctl is-active vintner-recovery-update.service)"
# One long line, read by the rows: no kernel message (it mounts a file system) may land in it.
read -r level _ < /proc/sys/kernel/printk
echo 1 > /proc/sys/kernel/printk
sectors() { awk '{ print $3 }' /sys/block/vda/stat; }
before=$(sectors)
echo "STATUS: $(/usr/sbin/vintner status --json | tr -d ' \n')"
echo "STATUS-READ: $((($(sectors) - before) / 2048))"
sleep 0.2 # until the serial port has it all
echo "$level" > /proc/sys/kernel/printk
echo "SB: $(od -An -tu1 -j4 -N1 /sys/firmware/efi/efivars/SecureBoot-8be4df61-93ca-11d2-aa0d-00e098032b8c 2>/dev/null | tr -d ' ')"
if [ ! -e /etc/systemd/journald.conf.d/console.conf ]; then # what the last shutdown wrote to the journal
	journalctl -b -1 -u vintner-recovery-update.service -o cat --no-pager | sed -n 's/^vintner recovery-update: /JOURNAL: /p'
fi
if [ -e /root/ask ]; then
	rm /root/ask
	/usr/sbin/vintner next-boot recovery
fi
if [ -e /root/low ]; then # a battery at 7 %, where the kernel shows the real ones
	mount -t tmpfs tmpfs /sys/class/power_supply
	mkdir /sys/class/power_supply/BAT0
	cd /sys/class/power_supply/BAT0 && echo Battery > type && echo Discharging > status && echo 7 > capacity
	cd /
	echo "BATTERY: $(cat /sys/class/power_supply/BAT0/capacity)"
fi
if [ -e /root/upgrade ]; then # vintner-core is upgraded from a version without the two units
	systemctl stop vintner-loader-update.service vintner-recovery-update.service
	dpkg -i /root/core.deb
	echo "AFTER-UPGRADE: $(systemctl is-active vintner-bless.service vintner-loader-update.service vintner-recovery-update.service | paste -sd ' ')"
fi
if [ -e /root/watch ]; then # what a shutdown screen can see
	systemd-run --quiet --unit=watch -p DefaultDependencies=no -p StandardOutput=tty -p TTYPath=/dev/ttyS0 /usr/local/bin/watch-update
fi
sync
echo "=== REPORT-END"
systemctl poweroff --no-block
EOF
sudo tee "$MNT/usr/local/bin/watch-update" >/dev/null <<'EOF'
#!/bin/bash
last=
while :; do
	now=$(cat /run/vintner/update.json 2>/dev/null)
	[ "$now" = "$last" ] || echo "SCREEN: ${now:-gone}"
	last=$now
	sleep 0.01
done
EOF
sudo chmod 0755 "$MNT/usr/local/bin/watch-update"
# Somebody sets a German keyboard after the install. The recovery images get to know it.
printf 'XKBMODEL="pc105"\nXKBLAYOUT="de"\nXKBVARIANT="nodeadkeys"\n' | sudo tee "$MNT/etc/default/keyboard" >/dev/null
# A login prompt that starts on the console cuts off everyone who writes to it.
sudo ln -sf /dev/null "$MNT/etc/systemd/system/serial-getty@ttyS0.service"
sudo sed -i 's/^After=.*/& vintner-recovery-update.service/' "$MNT/etc/systemd/system/vintner-lifecycle-report.service"
root_umount

ACCEL=tcg
[ -w /dev/kvm ] && ACCEL=kvm
N=0
boot() { # one start of the machine, until it switches itself off or resets
	local fw=(-machine "q35,accel=$ACCEL")
	N=$((N + 1))
	if [ "$FIRMWARE" = uefi ]; then
		fw=(-machine "q35,smm=on,accel=$ACCEL" -global "driver=cfi.pflash01,property=secure,value=on"
			-drive "if=pflash,format=raw,unit=0,readonly=on,file=/usr/share/OVMF/OVMF_CODE_4M.secboot.fd"
			-drive "if=pflash,format=raw,unit=1,file=$VARS")
	fi
	LOG=$OUT/$N.txt
	timeout 180 qemu-system-x86_64 "${fw[@]}" -m 2048 -smp 2 -nodefaults -display none -monitor none -no-reboot \
		-serial "file:$OUT/$N.log" -chardev "file,id=dbg,path=$OUT/$N.dbg" -device isa-debugcon,iobase=0xe9,chardev=dbg \
		-drive "file=$DISK,format=raw,if=virtio" || true
	tr -d '\r' < "$OUT/$N.log" | sed 's/\x1b\[[0-9;?]*[A-Za-z]//g' > "$LOG"
}
prepare() { # [ask] [cut] ...: what the next start of the system does
	local d=$MNT/etc/systemd/system/vintner-recovery-update.service.d w
	root_mount
	sudo rm -rf "$d" "$MNT/root/low" "$MNT/root/watch" "$MNT/root/upgrade"
	for w; do
		case $w in
			quiet) sudo rm "$MNT/etc/systemd/journald.conf.d/console.conf" ;; # as on a real machine
			ask | low | watch | upgrade) sudo touch "$MNT/root/$w" ;;
			cut)
				sudo mkdir -p "$d"
				printf '[Service]\nEnvironment=VINTNER_TEST_INTERRUPT=%s\nExecStop=\nExecStop=/usr/local/sbin/vintner-testpoints recovery-update stage --at-shutdown\n' "$CUT" |
					sudo tee "$d/test.conf" >/dev/null
				;;
		esac
	done
	root_umount
}
BS="$DISK@@$BS_OFFSET"
slot_sum() { # a|b: a hash over everything of a slot, for both firmwares
	{
		mcopy -n -i "$BS" "::/EFI/Linux/vintner-recovery-$1*.efi" -
		for f in vmlinuz initrd.img slot.cfg; do mcopy -n -i "$BS" "::/vintner/bios/recovery-$1/$f" -; done
	} 2>/dev/null | sha256sum
}
says() { grep -aqF "vintner recovery-update: $1" "$LOG"; }
os_booted() { grep -aq '^STATUS: .*"kind":"generation"' "$LOG" && { [ "$FIRMWARE" = bios ] || grep -aqx 'SB: 1' "$LOG"; }; }
versions() { grep -aqF "\"recovery\":[{\"slot\":\"a\",\"version\":\"$1\"},{\"slot\":\"b\",\"version\":\"$2\"}]" "$LOG"; }
recovery_ran() { # slot version
	grep -aqx "vintner recovery $2" "$LOG" && grep -aq "VINTNER-RECOVERY-TEST root=mounted ro=yes" "$LOG" && grep -aq "VINTNER-RECOVERY-REARM slot=$1 ok" "$LOG"
}
printf 'ID\tStatus\tEvidence\n' > "$ROWS"
FAILED=0
check() { # id evidence command...
	local id=$1 evidence=$2 status=PASS
	shift 2
	"$@" || { status=FAIL; FAILED=$((FAILED + 1)); }
	printf '%s\t%s\t%s\n' "$FIRMWARE-$id" "$status" "$evidence" | tee -a "$ROWS"
}
line() { grep -aoE 'vintner recovery-update: .*' "$LOG" | grep -v 'keyboard layout' | head -n 1 || true; }

# 1. Somebody asks for the recovery image: it is not replaced under their hands.
prepare ask
boot
r1() { os_booted && grep -aqx 'SERVICE: active' "$LOG" && versions "$V1" "$V1" && says "not now: the next boot is meant for the recovery image"; }
check 1-not-while-asked-for "$(line)" r1
LOADER=current
[ "$FIRMWARE" = uefi ] || LOADER=off
told() { # state of the recovery update, reasons for a restart: what a product reads
	grep -a '^STATUS: ' "$LOG" | grep -aF "\"updates\":{\"recovery\":{\"state\":\"$1\"" | grep -aF "\"loader\":{\"state\":\"$LOADER\"" | grep -aF "$2" >/dev/null
}
check 1b-product-is-told "the recovery image waits for a restart" told waiting '"restart":{"needed":true,"reasons":["recovery"]}'
# In all, the images on boot storage are more than 100 MB.
status_read() { grep -a '^STATUS-READ: ' "$LOG" | tr -dc 0-9; }
r1c() { [ -n "$(status_read)" ] && [ "$(status_read)" -lt 40 ]; }
check 1c-status-reads-no-image "$(status_read) MB read" r1c
keymap() { mtype -i "$BS" ::/vintner/state/recovery-keymap 2>/dev/null || true; }
r1a() { says "recovery uses the keyboard layout de-nodeadkeys now" && [ "$(keymap)" = de-nodeadkeys ]; }
check 1a-keyboard-layout-passed-on "on boot storage: $(keymap)" r1a
boot
check 2-installed-recovery-starts "recovery A, version $V1" recovery_ran a "$V1"
check 2b-recovery-uses-the-layout "$(grep -a '^keyboard: ' "$LOG" | head -n 1)" grep -aqx "keyboard: de-nodeadkeys" "$LOG"

# 2. The update, cut by a reset at its most delicate step, and finished later.
B_BEFORE=$(slot_sum b)
A_BEFORE=$(slot_sum a)
prepare low
boot
r2a() { os_booted && grep -aqx 'BATTERY: 7' "$LOG" && says "not now: the battery is nearly empty (7%)" && [ "$(slot_sum a)" = "$A_BEFORE" ]; }
check 2a-waits-on-low-battery "$(line)" r2a
CUT=recovery-swapped
[ "$FIRMWARE" = uefi ] || CUT=recovery-bios-away
prepare cut
boot
r3() { os_booted && grep -aq "vintner-testpoint: $CUT" "$OUT/$N.dbg" "$LOG" && [ "$(slot_sum b)" = "$B_BEFORE" ]; }
check 3-power-cut "reset at $CUT; the backup is untouched" r3
prepare watch upgrade
boot
r4() { os_booted && says "recovery image a is now $V2 (it was $V1)" && [ "$(slot_sum b)" = "$B_BEFORE" ]; }
check 4-update-finished "$(line)" r4
ACTIVE="active active active"
[ "$FIRMWARE" = uefi ] || ACTIVE="active inactive active" # no ESP, no loader update
check 4b-active-after-upgrade "$(grep -a '^AFTER-UPGRADE: ' "$LOG")" grep -aqx "AFTER-UPGRADE: $ACTIVE" "$LOG"
r4a() { grep -aq 'SCREEN: {"format":1,"update":"recovery","step":[123],"steps":3}' "$LOG" && [ "$(grep -a 'SCREEN: ' "$LOG" | tail -n 1)" = "SCREEN: gone" ]; }
check 4a-progress-is-visible "$(grep -a 'SCREEN: ' "$LOG" | tr '\n' ' ')" r4a

# 3. The backup waits until the new version has started.
prepare ask
boot
r5() { os_booted && versions "$V2" "$V1" && says "the recovery image is up to date; the backup keeps the version before it"; }
check 5-backup-waits "$(line)" r5
check 5b-product-is-told "no restart helps the backup" told trial '"restart":{"needed":false,"reasons":[]}'
boot
check 6-new-recovery-starts "recovery A, version $V2" recovery_ran a "$V2"
boot
r7() { os_booted && says "recovery image b is now $V2 (it was $V1)"; }
check 7-backup-follows "$(line)" r7

# 4. Recovery A is lost: the new backup starts, and A is written again.
mdel -i "$BS" '::/EFI/Linux/vintner-recovery-a*.efi'
mdeltree -i "$BS" ::/vintner/bios/recovery-a
prepare ask
boot
r8() { os_booted && versions "$V2" "$V2"; }
check 8-both-new "the manifest has $V2 for both" r8
boot
check 9-new-backup-starts "recovery B, version $V2" recovery_ran b "$V2"
boot
r10() { os_booted && says "recovery image a was damaged and is written again ($V2)"; }
check 10-lost-image-written-again "$(line)" r10
prepare ask
boot
r11() { os_booted && says "the recovery images are up to date"; }
check 11-up-to-date "$(line)" r11
check 11b-product-is-told "all in place" told current '"restart":{"needed":false,"reasons":[]}'
boot
check 12-rewritten-recovery-starts "recovery A, version $V2" recovery_ran a "$V2"

# 5. The backup is damaged and as large as before. Most shutdowns do not read it; one a
# week does.
FILE=::/EFI/Linux/vintner-recovery-b.efi
[ "$FIRMWARE" = uefi ] || FILE=::/vintner/bios/recovery-b/initrd.img
mcopy -n -i "$BS" "$FILE" "$OUT/flip"
printf '\xff\x00\xff\x00' | dd of="$OUT/flip" bs=1 seek="$(($(stat -c %s "$OUT/flip") / 2))" conv=notrunc status=none
B_BEFORE=$(slot_sum b)
mcopy -o -i "$BS" "$OUT/flip" "$FILE"
rm "$OUT/flip"
B_DAMAGED=$(slot_sum b)
prepare quiet
boot
r13() { os_booted && [ "$B_DAMAGED" != "$B_BEFORE" ] && ! grep -aqE "vintner (recovery|loader)-update: " "$LOG" && [ "$(slot_sum b)" = "$B_DAMAGED" ]; }
check 13-usual-shutdown-reads-no-image "on the console: $(line)" r13
root_mount
CHECKED=$(sudo cat "$MNT/var/lib/vintner/recovery-checked")
echo 2020-01-01T00:00:00Z | sudo tee "$MNT/var/lib/vintner/recovery-checked" >/dev/null
root_umount
boot
r14() { os_booted && [ -n "$CHECKED" ] && says "recovery image b was damaged and is written again ($V2)"; }
check 13a-the-journal-has-it "$(grep -a "^JOURNAL: " "$LOG" | tail -n 1)" grep -aqx "JOURNAL: the recovery images are up to date" "$LOG"
check 14-weekly-check-repairs "$(line); the check before was at $CHECKED" r14

rm -f "$DISK" "$BASE_RAW"
if [ "$FAILED" != 0 ]; then
	echo "FAIL: $FAILED row(s) failed, see $ROWS"
	exit 1
fi
echo "PASS: all rows, see $ROWS"
