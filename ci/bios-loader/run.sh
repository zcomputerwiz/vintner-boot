#!/bin/bash
# SPDX-License-Identifier: GPL-2.0-or-later
#
# Updates of GRUB on an installed BIOS machine (docs/loader-update.md, "BIOS"):
# vintner-loader-update.service writes the loader of a newer package to the free
# half of the BIOS Boot Partition at a real shutdown, the old loader really starts
# it once, and only a healthy boot puts it in place. A loader that hangs, resets in
# the middle, and a machine installed without the support. See README.md for the rows.
#
# Requires: what ci/lib/vintner-base.sh does.
set -euo pipefail
cd "$(dirname "$0")/../.."
OUT=ci/out/bios-loader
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

VINTNER_LAYOUT="" ./ci/lib/vintner-base.sh bios "$OUT"
# shellcheck source=/dev/null # written by vintner-base.sh
. "$OUT/base.env"
(cd src && CGO_ENABLED=0 go build -tags vintner_testpoints -o "../$OUT/vintner-testpoints" ./cmd/vintner)
DISK=$OUT/test.raw
cp --sparse=always "$BASE_RAW" "$DISK"
HALF=$((BIOS_BOOT_SECTORS / 2))

root_mount() {
	LOOP=$(sudo losetup -f --show -o "$((ROOT_START * 512))" --sizelimit "$((ROOT_SECTORS * 512))" "$DISK")
	sudo mount "$LOOP" "$MNT"
}
root_umount() {
	sudo umount "$MNT"
	sudo losetup -d "$LOOP"
	LOOP=""
}
# Three packages: the installed one, one whose GRUB works and one whose GRUB hangs.
DEB=$(compgen -G "${VINTNER_DEBS:-ci/out/vintner-debs}/vintner-platform_*.deb" | head -n 1)
for kind in same bios-loader bios-loader-hang; do
	rm -rf "$OUT/p-$kind"
	dpkg-deb -x "$DEB" "$OUT/p-$kind"
	[ "$kind" = same ] || python3 ci/lib/change-payloads.py "$OUT/p-$kind/usr/lib/vintner/payloads" "$kind"
done
root_mount
sudo cp "$OUT/vintner-testpoints" "$MNT/usr/local/sbin/vintner-testpoints"
sudo cp ci/hardware/collect.sh "$MNT/root/collect.sh"
echo not-in-the-report | sudo tee "$MNT/etc/hostname" >/dev/null
sudo touch "$MNT/etc/cloud/cloud-init.disabled"
# The rows read on the console what the services say, also the lines meant for the journal only.
sudo mkdir -p "$MNT/etc/systemd/journald.conf.d"
printf '[Journal]\nMaxLevelConsole=debug\n' | sudo tee "$MNT/etc/systemd/journald.conf.d/console.conf" >/dev/null
sudo tee "$MNT/usr/local/bin/vintner-lifecycle-report.sh" >/dev/null <<'EOF'
#!/bin/bash
exec > /dev/ttyS0 2>&1
echo "=== REPORT-BEGIN"
echo "SERVICE: $(systemctl is-active vintner-loader-update.service)"
echo "HOST: $(uname -n)"
echo "LOADER: $(grep -o 'vintner.loader=.' /proc/cmdline || echo none)"
echo "STATE: $(tr -d ' \n' < /var/lib/vintner/bios-loader-update.json 2>/dev/null || echo none)"
if [ -e /root/menu ]; then vintner menu-timeout 1; fi
if [ -e /root/collect ]; then
	rm /root/collect
	bash /root/collect.sh -o /root/report.txt a test
fi
sync
echo "=== REPORT-END"
systemctl poweroff --no-block
EOF
sudo ln -sf /dev/null "$MNT/etc/systemd/system/serial-getty@ttyS0.service"
sudo sed -i 's/^After=.*/& vintner-loader-update.service/' "$MNT/etc/systemd/system/vintner-lifecycle-report.service"
root_umount

ACCEL=tcg
[ -w /dev/kvm ] && ACCEL=kvm
N=0
HANG_SECONDS=20
boot() { # [hang|uefi]: one start, until the machine switches itself off or resets, or is switched off because it hangs
	N=$((N + 1))
	LOG=$OUT/$N.txt
	rm -f "$OUT/$N.log"
	local uefi=() machine="q35,accel=$ACCEL"
	if [ "${1:-}" = uefi ]; then
		cp /usr/share/OVMF/OVMF_VARS_4M.fd "$OUT/vars.fd"
		# The firmware that knows Secure Boot, without keys: it is off.
		machine=$machine,smm=on
		uefi=(-global "driver=cfi.pflash01,property=secure,value=on"
			-drive "if=pflash,format=raw,unit=0,file=/usr/share/OVMF/OVMF_CODE_4M.secboot.fd,readonly=on" -drive "if=pflash,format=raw,unit=1,file=$OUT/vars.fd")
	fi
	timeout 180 qemu-system-x86_64 -machine "$machine" -m 2048 -smp 2 -nodefaults -display none -monitor none -no-reboot "${uefi[@]}" \
		-serial "file:$OUT/$N.log" -chardev "file,id=dbg,path=$OUT/$N.dbg" -device isa-debugcon,iobase=0xe9,chardev=dbg \
		-drive "file=$DISK,format=raw,if=virtio" &
	local qemu=$!
	HUNG=no
	if [ "${1:-}" = hang ]; then
		for _ in $(seq 300); do
			grep -aqs "vintner: trying a new boot loader" "$OUT/$N.log" && break
			sleep 0.2
		done
		local before
		sleep 2
		before=$(stat -c %s "$OUT/$N.log")
		sleep "$HANG_SECONDS"
		if kill -0 "$qemu" 2>/dev/null && [ "$(stat -c %s "$OUT/$N.log")" = "$before" ]; then HUNG=yes; fi
		kill "$qemu" 2>/dev/null || true
	fi
	wait "$qemu" || true
	tr -d '\r' < "$OUT/$N.log" | sed 's/\x1b\[[0-9;?]*[A-Za-z]//g' > "$LOG"
}
prepare() { # [on] [menu] [same|bios-loader|bios-loader-hang] [stage-cut=<point>] [confirm-cut=<point>]: for the next start
	local d=$MNT/etc/systemd/system/vintner-loader-update.service.d w
	root_mount
	sudo rm -rf "$d"
	for w; do
		case $w in
			menu) sudo touch "$MNT/root/menu" ;;
			on) sudo mkdir -p "$MNT/etc/vintner" && sudo touch "$MNT/etc/vintner/bios-loader-update" ;;
			same | bios-loader | bios-loader-hang)
				sudo rm -rf "$MNT/usr/lib/vintner/payloads"
				sudo mkdir -p "$MNT/usr/lib/vintner"
				sudo cp -r "$OUT/p-$w/usr/lib/vintner/payloads" "$MNT/usr/lib/vintner/payloads"
				;;
			stage-cut=* | confirm-cut=*)
				sudo mkdir -p "$d"
				{
					printf '[Service]\nEnvironment=VINTNER_TEST_INTERRUPT=%s\n' "${w#*=}"
					case $w in
						stage*) printf 'ExecStop=\nExecStop=/usr/local/sbin/vintner-testpoints loader-update stage --at-shutdown\n' ;;
						*) printf 'ExecStart=\nExecStart=/usr/local/sbin/vintner-testpoints loader-update confirm\n' ;;
					esac
				} | sudo tee "$d/test.conf" >/dev/null
				;;
		esac
	done
	root_umount
}
ask_for_report() {
	root_mount
	sudo touch "$MNT/root/collect"
	root_umount
}
part() { dd if="$DISK" bs=512 skip="$1" count="$2" status=none | sha256sum | cut -c1-16; }
half_a() { part "$BIOS_BOOT_START" "$HALF"; }
half_b() { part "$((BIOS_BOOT_START + HALF))" "$HALF"; }
boot_sector() { part 0 1; }
# The boot sector without the 8 bytes of the address, and the GPT behind it.
boot_sector_rest() { { dd if="$DISK" bs=1 count=92 status=none; dd if="$DISK" bs=1 skip=100 count=17308 status=none; } | sha256sum | cut -c1-16; }
address() { od -An -tu8 -j92 -N8 "$DISK" | tr -d ' '; }
config() { mcopy -n -i "$DISK@@$BS_OFFSET" ::/grub/grub.cfg - | sha256sum | cut -c1-16; }

says() { grep -aqF "vintner loader-update: $1" "$LOG"; }
line() { grep -aoE 'vintner loader-update: .*' "$LOG" | head -n 2 | tr '\n' ' ' || true; }
came_through() { grep -aqx "LOADER: vintner.loader=$1" "$LOG"; }
tried() { grep -aq "vintner: trying a new boot loader" "$LOG"; }
new_grub() { grep -aq "update-two: trying os-1" "$LOG"; }
cut_at() { grep -aq "vintner-testpoint: $1" "$OUT/$N.dbg" "$LOG"; }
printf 'ID\tStatus\tEvidence\n' > "$ROWS"
FAILED=0
check() { # id evidence command...
	local id=$1 evidence=$2 status=PASS
	shift 2
	"$@" || { status=FAIL; FAILED=$((FAILED + 1)); }
	printf 'bios-loader-%s\t%s\t%s\n' "$id" "$status" "$evidence" | tee -a "$ROWS"
}
A=$(half_a) B=$(half_b) S=$(boot_sector) R=$(boot_sector_rest) C=$(config)
old_untouched() { [ "$(half_a)" = "$A" ] && [ "$(boot_sector)" = "$S" ] && [ "$(config)" = "$C" ]; }

# 1. As installed: a newer package is there, and nothing happens.
prepare bios-loader
boot
r1() { came_through a && grep -aqx 'SERVICE: inactive' "$LOG" && old_untouched && [ "$(half_b)" = "$B" ]; }
check 1-off-by-default "newer package, not switched on: the service is inactive, both halves and the boot sector are unchanged" r1
prepare on same
boot
r2() { came_through a && says "the boot loader is up to date" && old_untouched && [ "$(half_b)" = "$B" ]; }
check 2-up-to-date "$(line)" r2

# 2. A loader that hangs.
prepare bios-loader-hang
boot
r3() { came_through a && says "a new boot loader is ready: the next boot tries it once (half b)" && old_untouched && [ "$(half_b)" != "$B" ]; }
check 3-written-to-the-free-half "$(line); the loader in use, its grub.cfg and the boot sector are unchanged" r3
boot hang
r4() { tried && [ "$HUNG" = yes ] && old_untouched; }
check 4-new-loader-hangs "no output for $HANG_SECONDS s after the old loader started it; switched off" r4
boot
r5() { came_through a && ! tried && says "the new boot loader did not start this machine: the old one stays" && says "this update did not start before and is not tried again" && old_untouched; }
check 5-off-and-on-brings-the-old-one-back "$(line)" r5

# 3. A loader that works, with resets while it is written and while it is put in place.
prepare bios-loader stage-cut=bios-loader-core
boot
r6() { came_through a && cut_at bios-loader-core && old_untouched; }
check 6-power-cut-while-writing "reset after the new loader was written, before anything asks for it" r6
prepare
boot
r7() { came_through a && ! tried && says "an interrupted boot loader update was removed" && says "a new boot loader is ready" && old_untouched; }
check 7-prepared-again "$(line)" r7
prepare confirm-cut=bios-loader-promoting
boot
r8() { tried && new_grub && cut_at bios-loader-promoting && old_untouched; }
check 8-new-loader-starts-the-system "GRUB of the newer package started os-1; reset before it is put in place" r8
prepare
boot
r9() { came_through a && ! tried && says "the new boot loader works and is in place" && [ "$(half_a)" = "$A" ] && [ "$(address)" = "$((BIOS_BOOT_START + HALF))" ] && [ "$(boot_sector_rest)" = "$R" ]; }
check 9-put-in-place "$(line); only the address in the boot sector changed" r9
boot
r10() { came_through b && ! tried && new_grub && says "the boot loader is up to date" && [ "$(half_a)" = "$A" ]; }
check 10-starts-by-itself "$(line)" r10

# 4. The next update goes into the other half.
B=$(half_b)
prepare same stage-cut=bios-loader-request
boot
r11() { came_through b && cut_at bios-loader-request && [ "$(half_b)" = "$B" ] && [ "$(address)" = "$((BIOS_BOOT_START + HALF))" ]; }
check 11-power-cut-after-the-request "reset between the request and the note that it was made" r11
prepare menu
boot
r12() { tried && ! new_grub && came_through a && says "the new boot loader works and is in place" && [ "$(half_b)" = "$B" ] && [ "$(address)" = "$BIOS_BOOT_START" ]; }
check 12-second-update "$(line)" r12
ask_for_report
boot
r13() { came_through a && mtype -i "$DISK@@$BS_OFFSET" ::/grub/grubenv | grep -ax 'VINTNER_TIMEOUT=1' >/dev/null && ! tried && ! new_grub && says "the boot loader is up to date" && [ "$(boot_sector)" = "$S" ]; }
check 13-starts-by-itself "$(line)" r13

# The report for the test on a real PC (ci/hardware/collect.sh), made in that start.
report() {
	root_mount
	# shellcheck disable=SC2024 # the report is to be ours
	sudo cat "$MNT/root/report.txt" > "$OUT/report.txt"
	root_umount
}
has() { grep -qF -- "$1" "$OUT/report.txt" || { echo "the report lacks: $1"; return 1; }; }
common() { # what a report holds whatever started the PC, and the host name, which it must not hold
	has '"generation": 1' && has '"state": "GOOD"' && has './vintner/state/manifest-a' && has './EFI/vintner/vintner-os-1.efi' &&
		has 'Bless the current vintner boot' && grep -qE '^ExecMainExitTimestampMonotonic=[1-9]' "$OUT/report.txt" && has '==================== end of: a test' &&
		grep -aqx "HOST: not-in-the-report" "$LOG" && ! grep -qF not-in-the-report "$OUT/report.txt"
}
report
r15() { common && has 'started by: BIOS (legacy)' && has 'vintner.loader=a' && has 'VINTNER_ORDER=1' && has "looks for the loader: $BIOS_BOOT_START"; }
check 15-report-on-bios "$(grep -c '^--- ' "$OUT/report.txt") parts" r15

# 5. A machine whose loader was installed before the support: core.img without the
# line that names the half, and without the module that starts another loader.
UUID=$(blkid -p -O "$BS_OFFSET" -s UUID -o value "$DISK")
root_mount
# shellcheck disable=SC2016 # for the shell in the chroot, and for GRUB
sudo chroot "$MNT" sh -ec 'cd /usr/lib/vintner/payloads/bios
	printf "search --no-floppy --fs-uuid --set=root %s\nset prefix=(\$root)/grub\n" "$1" > /root/early.cfg
	grub-mkimage -O i386-pc -d i386-pc -p /grub -c /root/early.cfg -o /root/old-core.img $(sed "s/ chain\$//" core-modules.txt)' sh "$UUID"
sudo cat "$MNT/root/old-core.img" | tee "$OUT/old-core.img" >/dev/null
root_umount
python3 - "$DISK" "$OUT/old-core.img" "$BIOS_BOOT_START" <<'EOF'
import struct, sys
disk, image, start = sys.argv[1], sys.argv[2], int(sys.argv[3])
core = bytearray(open(image, "rb").read())
core += bytes(-len(core) % 512)
struct.pack_into("<QH", core, 0x1F4, start + 1, len(core) // 512 - 1)
with open(disk, "r+b") as f:
    f.seek(start * 512)
    f.write(core)
EOF
A=$(half_a) B=$(half_b)
prepare on bios-loader
boot
r14() { grep -aqx 'LOADER: none' "$LOG" && says "the boot loader of this machine was installed without support for updates and is left alone" && old_untouched && [ "$(half_b)" = "$B" ]; }
check 14-installed-without-the-support "$(line)" r14

# 6. Nothing of the BIOS loader is left. The way back in docs/real-pc-test.md: UEFI, which
# this installation supports as well, still starts the same system.
dd if=/dev/zero of="$DISK" bs=1 count=440 conv=notrunc status=none
dd if=/dev/zero of="$DISK" bs=512 seek="$BIOS_BOOT_START" count="$BIOS_BOOT_SECTORS" conv=notrunc status=none
ask_for_report
boot uefi
report
r16() { common && grep -aqx 'LOADER: none' "$LOG" && has 'started by: UEFI, 64 bit' && has 'Secure Boot: 0, setup mode: 1' && has 'LoaderEntrySelected: vintner-os-1.conf' && [ "$(grep -c '^==================== end of: ' "$OUT/report.txt")" = 2 ]; }
check 16-uefi-starts-it-without-the-bios-loader "$(grep -a '^LoaderInfo: ' "$OUT/report.txt"), generation 1 is good" r16

rm -rf "$DISK" "$BASE_RAW" "$OUT"/p-*

if [ "$FAILED" != 0 ]; then
	echo "FAIL: $FAILED row(s) failed, see $ROWS"
	exit 1
fi
echo "PASS: all rows"
