#!/bin/bash
# SPDX-License-Identifier: GPL-2.0-or-later
#
# Updates of the recovery images on an installed machine (docs/recovery-update.md):
# vintner-recovery-update.service writes the image of a newer package at a real
# shutdown, a real reset interrupts it, both recovery images really start, and the
# backup gets the new version only after that. On UEFI with Secure Boot on (tier A),
# so an image that is not signed right does not start. See README.md for the rows.
#
# Requires: what ci/lib/vintner-base.sh does, cpio, and for uefi the Secure Boot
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
# file says "update-two". A second archive after the first replaces the file.
root_mount
P=$MNT/usr/lib/vintner/payloads
sudo mkdir -p "$MNT/usr/lib/vintner"
rm -rf "$OUT/platform" "$OUT/extra"
dpkg-deb -x "$(compgen -G "${VINTNER_DEBS:-ci/out/vintner-debs}/vintner-platform_*.deb" | head -n 1)" "$OUT/platform"
V1=$(cat "$OUT/platform/usr/lib/vintner/payloads/recovery/version")
V2=update-two
mkdir -p "$OUT/extra/etc/vintner"
echo "$V2" | tee "$OUT/extra/etc/vintner/version" > "$OUT/platform/usr/lib/vintner/payloads/recovery/version"
I=$OUT/platform/usr/lib/vintner/payloads/recovery/initrd.img
truncate -s %4 "$I"
(cd "$OUT/extra" && printf 'etc/vintner/version\n' | cpio -o -H newc --quiet) >> "$I"
python3 - "$OUT/platform/usr/lib/vintner/payloads" <<'EOF'
import hashlib, re, sys
root = sys.argv[1]
text = open(f"{root}/MANIFEST").read()
for name in ("recovery/version", "recovery/initrd.img"):
    h = hashlib.sha256(open(f"{root}/{name}", "rb").read()).hexdigest()
    text, n = re.subn(rf"(?m)^[0-9a-f]{{64}}(  (?:\./)?{re.escape(name)})$", h + r"\1", text)
    assert n == 1, name
open(f"{root}/MANIFEST", "w").write(text)
EOF
sudo cp -r "$OUT/platform/usr/lib/vintner/payloads" "$P"
sudo cp "$OUT/vintner-testpoints" "$MNT/usr/local/sbin/vintner-testpoints"
sudo touch "$MNT/etc/cloud/cloud-init.disabled"
# The report of vintner-base.sh switches the machine off without stopping units.
sudo tee "$MNT/usr/local/bin/vintner-lifecycle-report.sh" >/dev/null <<'EOF'
#!/bin/bash
exec > /dev/ttyS0 2>&1
echo "=== REPORT-BEGIN"
echo "SERVICE: $(systemctl is-active vintner-recovery-update.service)"
echo "STATUS: $(/usr/sbin/vintner status --json | tr -d ' \n')"
echo "SB: $(od -An -tu1 -j4 -N1 /sys/firmware/efi/efivars/SecureBoot-8be4df61-93ca-11d2-aa0d-00e098032b8c 2>/dev/null | tr -d ' ')"
if [ -e /root/ask ]; then
	rm /root/ask
	/usr/sbin/vintner next-boot recovery
fi
sync
echo "=== REPORT-END"
systemctl poweroff --no-block
EOF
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
prepare() { # [ask] [cut]: what the next start of the system does
	local d=$MNT/etc/systemd/system/vintner-recovery-update.service.d w
	root_mount
	sudo rm -rf "$d"
	for w; do
		case $w in
			ask) sudo touch "$MNT/root/ask" ;;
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
line() { grep -aoE 'vintner recovery-update: .*' "$LOG" | head -n 1 || true; }

# 1. Somebody asks for the recovery image: it is not replaced under their hands.
prepare ask
boot
r1() { os_booted && grep -aqx 'SERVICE: active' "$LOG" && versions "$V1" "$V1" && says "not now: the next boot is meant for the recovery image"; }
check 1-not-while-asked-for "$(line)" r1
boot
check 2-installed-recovery-starts "recovery A, version $V1" recovery_ran a "$V1"

# 2. The update, cut by a reset at its most delicate step, and finished later.
B_BEFORE=$(slot_sum b)
CUT=recovery-swapped
[ "$FIRMWARE" = uefi ] || CUT=recovery-bios-away
prepare cut
boot
r3() { os_booted && grep -aq "vintner-testpoint: $CUT" "$OUT/$N.dbg" "$LOG" && [ "$(slot_sum b)" = "$B_BEFORE" ]; }
check 3-power-cut "reset at $CUT; the backup is untouched" r3
prepare
boot
r4() { os_booted && says "recovery image a is now $V2 (it was $V1)" && [ "$(slot_sum b)" = "$B_BEFORE" ]; }
check 4-update-finished "$(line)" r4

# 3. The backup waits until the new version has started.
prepare ask
boot
r5() { os_booted && versions "$V2" "$V1" && says "the recovery image is up to date; the backup keeps the version before it"; }
check 5-backup-waits "$(line)" r5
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
boot
check 12-rewritten-recovery-starts "recovery A, version $V2" recovery_ran a "$V2"

rm -f "$DISK" "$BASE_RAW"
if [ "$FAILED" != 0 ]; then
	echo "FAIL: $FAILED row(s) failed, see $ROWS"
	exit 1
fi
echo "PASS: all rows, see $ROWS"
