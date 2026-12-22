#!/bin/bash
# SPDX-License-Identifier: GPL-2.0-or-later
# An ESP that other systems use (R13; examples/disk-layouts, layout 4): `vintner
# install` runs inside a Debian 13 guest that OVMF started, with real UEFI variables,
# on a 100 MiB ESP that also holds Windows' files. See README.md for the rows.
#
#   own    EFI/debian is the stock loader of the system that is converted
#   other  EFI/debian belongs to another Debian (its grub.cfg names another filesystem),
#          and the converted system has shim-signed installed, whose removal script runs
#          grub-install when it finds EFI/debian
#
# The other systems are stand-ins: a kernel whose command line names it, and which has no
# root, so it prints that line, panics and resets.
#
# Needs: root (sudo), qemu-system-x86, qemu-utils, ovmf, mtools, sfdisk, a network.
# Usage: ci/shared-esp/run.sh [own|other]...   (writes ci/out/shared-esp/results.tsv)
# shellcheck disable=SC2024 # the logs are written by this user into OUT; sudo is for the chroot
set -euo pipefail
cd "$(dirname "$0")/../.."

SCENARIOS=("$@")
[ $# -gt 0 ] || SCENARIOS=(own other)
OUT=ci/out/shared-esp
mkdir -p "$OUT"
OUT=$(cd "$OUT" && pwd)
PKG_DIR=${VINTNER_DEBS:-ci/out/vintner-debs}
BASE=$OUT/base.raw
MNT=$OUT/mnt
RESULTS=$OUT/results.tsv
FAILS=0
LOOP=""
export MTOOLS_SKIP_CHECK=1
printf 'row\tresult\tevidence\n' > "$RESULTS"

record() { # row PASS|FAIL evidence
	printf '%s\t%s\t%s\n' "$1" "$2" "$3" | tee -a "$RESULTS"
	[ "$2" = PASS ] || FAILS=$((FAILS + 1))
}
check() { # row evidence command...: PASS when the command succeeds
	local row=$1 ev=$2
	shift 2
	if "$@"; then record "$row" PASS "$ev"; else record "$row" FAIL "$ev"; fi
}

unmount_all() {
	local m p real
	if mountpoint -q "$MNT"; then
		# Processes left in the chroot keep its mounts busy: stop them first.
		real=$(realpath "$MNT")
		for p in /proc/[0-9]*; do
			if [ "$(sudo readlink "$p/root" 2>/dev/null)" = "$real" ]; then sudo kill "${p#/proc/}" 2>/dev/null || true; fi
		done
		sleep 1
		for m in dev/pts dev proc; do
			if mountpoint -q "$MNT/$m"; then sudo umount "$MNT/$m" || sudo umount -l "$MNT/$m"; fi
		done
		sudo umount "$MNT"
	fi
	if [ -n "$LOOP" ]; then
		sudo losetup -d "$LOOP" || true
		LOOP=""
	fi
}
trap unmount_all EXIT

# --- The packages -----------------------------------------------------------
TREE_NOW=$(ci/package/build-debs.sh --tree)
have_debs() { compgen -G "$PKG_DIR/vintner-core_*.deb" >/dev/null && compgen -G "$PKG_DIR/vintner-platform_*.deb" >/dev/null; }
if [ -z "${VINTNER_DEBS:-}" ] && { ! have_debs || [ "$(cat "$PKG_DIR/SOURCE_TREE" 2>/dev/null)" != "$TREE_NOW" ]; }; then
	ci/package/build-debs.sh "$PKG_DIR"
fi
have_debs || { echo "no vintner .deb in $PKG_DIR" >&2; exit 1; }
CORE_DEB=$(realpath "$(compgen -G "$PKG_DIR/vintner-core_*.deb" | head -n 1)")
PLATFORM_DEB=$(realpath "$(compgen -G "$PKG_DIR/vintner-platform_*.deb" | head -n 1)")

# --- The disk: Debian's cloud image, its ESP cut to 100 MiB, boot storage added ----
echo "=== preparing the disk ==="
./ci/lib/fetch-image.sh
IMAGE=$(compgen -G "ci/out/cache/debian-13-genericcloud-amd64-*.qcow2" | head -n 1)
rm -f "$BASE"
qemu-img convert -O raw "$IMAGE" "$BASE"
truncate -s +2G "$BASE"
echo ", +" | sfdisk -q -N 1 "$BASE"
truncate -s +1200M "$BASE"
echo ', 1100M, BC13C2FF-59E6-4262-A352-B275FD6F7172' | sfdisk -q --append "$BASE"
part() { # type field: a field of the partition with this type
	sfdisk -J "$BASE" | python3 -c 'import json, sys
for p in json.load(sys.stdin)["partitiontable"]["partitions"]:
    if p["type"].upper().startswith(sys.argv[1]):
        print(p["node"][len(p["node"].rstrip("0123456789")):] if sys.argv[2] == "number" else p[sys.argv[2]])' "$1" "$2"
}
ESP_NR=$(part C12A7328 number)
ESP_OFF=$(($(part C12A7328 start) * 512))
BS_OFF=$(($(part BC13C2FF start) * 512))
rm -rf "$OUT/stock" && mkdir -p "$OUT/stock"
mcopy -s -n -i "$BASE@@$ESP_OFF" ::/EFI/debian "$OUT/stock/" # Debian's own files, before the ESP is made again
echo ", 100M" | sfdisk -q -N "$ESP_NR" "$BASE"
mformat -i "$BASE@@$ESP_OFF" -F -T $((100 * 2048)) -v ESP ::
mformat -i "$BASE@@$BS_OFF" -F -v BOOTSTORAGE ::

LOOP=$(sudo losetup -P -f --show "$BASE")
sudo e2fsck -fy "${LOOP}p1" >/dev/null || true
sudo resize2fs "${LOOP}p1" >/dev/null 2>&1
ROOT_UUID=$(sudo blkid -s UUID -o value "${LOOP}p1")
mkdir -p "$MNT"
sudo mount "${LOOP}p1" "$MNT"

echo "=== installing packages in the guest ==="
sudo cp "$CORE_DEB" "$MNT/root/vintner-core.deb"
sudo cp "$PLATFORM_DEB" "$MNT/root/vintner-platform.deb"
for m in proc dev dev/pts; do
	sudo mount --bind "/$m" "$MNT/$m"
	sudo mount --make-rslave "$MNT/$m" # nothing under the guest root may propagate back to the host
done
sudo mv "$MNT/etc/resolv.conf" "$MNT/etc/resolv.conf.ci-save"
sudo cp --dereference /etc/resolv.conf "$MNT/etc/resolv.conf"
sudo chroot "$MNT" env DEBIAN_FRONTEND=noninteractive LC_ALL=C sh -c \
	'apt-get update && apt-get install -y --no-install-recommends /root/vintner-core.deb efibootmgr shim-signed' > "$OUT/packages.log" 2>&1 \
	|| { tail -n 30 "$OUT/packages.log" >&2; exit 1; }
sudo chroot "$MNT" dpkg-deb -x /root/vintner-platform.deb /root/vp
sudo rm -f "$MNT/etc/resolv.conf"
sudo mv "$MNT/etc/resolv.conf.ci-save" "$MNT/etc/resolv.conf"
sudo rm -f "$MNT/root/vintner-platform.deb"
[ -s "$MNT/etc/machine-id" ] || tr -d - < /proc/sys/kernel/random/uuid | sudo tee "$MNT/etc/machine-id" >/dev/null
sudo touch "$MNT/etc/cloud/cloud-init.disabled"
echo "console=ttyS0,115200" | sudo tee "$MNT/etc/kernel/cmdline" >/dev/null

# The stand-ins, built with the guest's own ukify and kernel.
KERNEL=$(sudo sh -c "ls '$MNT'/boot/vmlinuz-*" | sort -V | tail -n 1)
ABI=${KERNEL##*/vmlinuz-}
for id in windows debian; do
	sudo chroot "$MNT" ukify build --linux="/boot/vmlinuz-$ABI" --cmdline="console=ttyS0,115200 panic=-1 other_os=$id" \
		--os-release="ID=$id" --output="/root/$id.efi" >/dev/null
	sudo cat "$MNT/root/$id.efi" > "$OUT/$id.efi"
	sudo rm "$MNT/root/$id.efi"
done
sudo cat "$KERNEL" > "$OUT/vmlinuz"
sudo cat "$MNT/boot/initrd.img-$ABI" > "$OUT/initrd.img"

# What the guest does: `shared_esp=install` on the command line installs vintner; any
# other boot reports. /root/next names the boot entry the next start is to use (BootNext).
sudo tee "$MNT/usr/local/sbin/shared-esp" >/dev/null <<'EOF'
#!/bin/bash
exec > /dev/ttyS0 2>&1
echo "=== REPORT-BEGIN"
mountpoint -q /sys/firmware/efi/efivars || mount -t efivarfs efivarfs /sys/firmware/efi/efivars
stock() { dpkg-query -W -f='${db:Status-Abbrev} ${Package}\n' 'grub-*' 'shim-signed' 2>/dev/null | awk '$1=="ii"{print $2}' | paste -sd' '; }
esp_disk=/dev/$(lsblk -no PKNAME "$(findmnt -no SOURCE /boot/efi)")
esp_nr=$(cat "/sys/class/block/$(basename "$(findmnt -no SOURCE /boot/efi)")/partition")
if grep -q shared_esp=install /proc/cmdline; then
	efibootmgr -q -c -d "$esp_disk" -p "$esp_nr" -L "debian" -l '\EFI\debian\shimx64.efi'
	efibootmgr -q -c -d "$esp_disk" -p "$esp_nr" -L "Windows Boot Manager" -l '\EFI\Microsoft\Boot\bootmgfw.efi'
	echo "STOCK-BEFORE: $(stock)"
	mkdir -p /mnt/bs
	mount "$(blkid -t LABEL=BOOTSTORAGE -o device)" /mnt/bs
	/usr/sbin/vintner install --disk "$esp_disk" --firmware uefi --target / --esp /boot/efi --boot-storage /mnt/bs \
		--payload-dir /root/vp/usr/lib/vintner/payloads --update-initramfs
	echo "INSTALL-RC: $?"
	umount /mnt/bs
	echo "STOCK-AFTER: $(stock)"
else
	f=/sys/firmware/efi/efivars/LoaderEntrySelected-4a67b082-0a4c-41cf-b6c7-440b29bb8c4f
	[ -r "$f" ] && echo "ENTRY: $(cat "$f" | tail -c +5 | tr -d '\0')"
	systemctl start vintner-bless.service
	echo "STATUS: $(/usr/sbin/vintner status --json | tr -d ' \n')"
fi
if [ -s /root/next ]; then
	want=$(head -n 1 /root/next)
	sed -i 1d /root/next
	nr=$(efibootmgr | sed -n "s/^Boot\([0-9A-F]\{4\}\)\*\? $want\t.*/\1/p" | head -n 1)
	[ "$want" = - ] || efibootmgr -q -n "$nr"
	echo "NEXT: $want ${nr:-}"
fi
efibootmgr | sed 's/^/NVRAM: /'
sync
echo "=== REPORT-END"
systemctl poweroff
EOF
sudo chmod 0755 "$MNT/usr/local/sbin/shared-esp"
sudo tee "$MNT/etc/systemd/system/shared-esp.service" >/dev/null <<'EOF'
[Unit]
Description=Shared ESP test
After=multi-user.target vintner-bless.service getty.target serial-getty@ttyS0.service

[Service]
Type=oneshot
ExecStart=/usr/local/sbin/shared-esp

[Install]
WantedBy=multi-user.target
EOF
sudo ln -sf /etc/systemd/system/shared-esp.service "$MNT/etc/systemd/system/multi-user.target.wants/shared-esp.service"
sudo ln -sf /dev/null "$MNT/etc/systemd/system/serial-getty@ttyS0.service"
unmount_all

CODE_FD=/usr/share/OVMF/OVMF_CODE_4M.fd
VARS_TEMPLATE=/usr/share/OVMF/OVMF_VARS_4M.fd
ACCEL=tcg
[ -w /dev/kvm ] && ACCEL=kvm
boot() { # name [qemu options]: one start of the machine, until it powers off or resets
	local log=$OUT/$S-$1.log
	shift
	timeout 600 qemu-system-x86_64 -machine "q35,accel=$ACCEL" -m 2048 -smp 2 -nodefaults -display none \
		-monitor none -serial "file:$log" -no-reboot \
		-drive "if=pflash,format=raw,unit=0,file=$CODE_FD,readonly=on" -drive "if=pflash,format=raw,unit=1,file=$OUT/$S-vars.fd" \
		-drive "file=$DISK,format=raw,if=virtio" "$@" || true
	tr -d '\r' < "$log" | sed 's/\x1b\[[0-9;?]*[A-Za-z]//g' > "$log.txt"
}
# The files of the ESP that are not vintner's, with their hashes.
others() {
	local d=$OUT/esp-read
	rm -rf "$d" && mkdir "$d"
	mcopy -s -n -Q -i "$DISK@@$ESP_OFF" ::/ "$d/" 2>/dev/null || true
	(cd "$d" && find . -type f ! -ipath './EFI/vintner/*' ! -ipath './loader/*' -print0 | sort -z | xargs -0 -r sha256sum)
	rm -rf "$d"
}
# The packages whose scripts write to the ESP or the boot sector; grub-*-bin and grub-common stay.
no_stock_packages() { ! tr ' ' '\n' <<<"$1" | grep -qxE 'shim-signed|grub-cloud-amd64|grub-pc|grub-efi-amd64|grub-efi-amd64-signed'; }
get() { sed -n "s/^$2: //p" "$OUT/$S-$1.log.txt" | head -n 1; }
order_starts_with() { # name description: the first entry of BootOrder has this description
	local first
	first=$(sed -n 's/^NVRAM: BootOrder: \([0-9A-F]*\).*/\1/p' "$OUT/$S-$1.log.txt" | tail -n 1)
	grep -q "^NVRAM: Boot$first\*\? $2" "$OUT/$S-$1.log.txt"
}
ran_other() { grep -aq "Command line:.*other_os=$2" "$OUT/$S-$1.log.txt"; }
ran_vintner() { [[ "$(get "$1" ENTRY)" == vintner-os-1*.conf ]] && grep -q '"state":"GOOD"' "$OUT/$S-$1.log.txt"; }

for S in "${SCENARIOS[@]}"; do
	echo "=== $S ==="
	DISK=$OUT/$S.raw
	cp --sparse=always "$BASE" "$DISK"
	cp "$VARS_TEMPLATE" "$OUT/$S-vars.fd"
	E="$DISK@@$ESP_OFF"
	mmd -i "$E" ::/EFI ::/EFI/BOOT ::/EFI/Microsoft ::/EFI/Microsoft/Boot
	mcopy -i "$E" "$OUT/windows.efi" ::/EFI/Microsoft/Boot/bootmgfw.efi
	echo "stand-in for Windows' boot configuration" | mcopy -i "$E" - ::/EFI/Microsoft/Boot/BCD
	mcopy -i "$E" "$OUT/windows.efi" ::/EFI/BOOT/BOOTX64.EFI # Windows Setup puts a copy there
	mcopy -s -i "$E" "$OUT/stock/debian" ::/EFI/
	if [ "$S" = other ]; then
		mcopy -o -i "$E" "$OUT/debian.efi" ::/EFI/debian/shimx64.efi
		# shellcheck disable=SC2016 # $prefix is GRUB's
		printf 'search.fs_uuid 11111111-2222-4333-8444-555555555555 root \nset prefix=($root)'"'/boot/grub'"'\nconfigfile $prefix/grub.cfg\n' \
			| mcopy -o -i "$E" - ::/EFI/debian/grub.cfg
	fi
	others > "$OUT/$S-before.txt"
	NEXT='Windows Boot Manager'
	[ "$S" = own ] || NEXT+=$'\ndebian'
	LOOP=$(sudo losetup -P -f --show "$DISK")
	sudo mount "${LOOP}p1" "$MNT"
	printf -- '-\n%s\n' "$NEXT" | sudo tee "$MNT/root/next" >/dev/null
	unmount_all

	# The installer runs in a system that UEFI started: QEMU hands its kernel to OVMF.
	boot install -kernel "$OUT/vmlinuz" -initrd "$OUT/initrd.img" -append "root=UUID=$ROOT_UUID ro console=ttyS0,115200 shared_esp=install"
	check "$S-1-install" "exit $(get install INSTALL-RC); $(grep -c . "$OUT/$S-before.txt") files of other systems on a 100 MiB ESP" \
		[ "$(get install INSTALL-RC)" = 0 ]
	check "$S-2-entry-first" "the vintner entry leads BootOrder: $(sed -n 's/^NVRAM: \(BootOrder.*\)/\1/p' "$OUT/$S-install.log.txt" | tail -n 1)" \
		order_starts_with install "Vintner Boot"
	check "$S-3-stock-packages-purged" "before: $(get install STOCK-BEFORE); after: $(get install STOCK-AFTER)" \
		no_stock_packages "$(get install STOCK-AFTER)"
	others > "$OUT/$S-after.txt"
	if [ "$S" = own ]; then
		grep -v '/EFI/debian/' "$OUT/$S-before.txt" > "$OUT/$S-want.txt"
	else
		cp "$OUT/$S-before.txt" "$OUT/$S-want.txt"
	fi
	check "$S-4-other-files-unchanged" "differences: $(diff "$OUT/$S-want.txt" "$OUT/$S-after.txt" | grep '^[<>]' | awk '{print $1 $3}' | paste -sd' ')" \
		cmp -s "$OUT/$S-want.txt" "$OUT/$S-after.txt"
	boot first
	check "$S-5-vintner-boots" "$(get first ENTRY)" ran_vintner first
	boot windows
	check "$S-6-windows-still-boots" "through its own boot entry" ran_other windows windows
	boot back
	check "$S-7-vintner-again" "$(get back ENTRY)" ran_vintner back
	if [ "$S" = other ]; then
		boot debian
		check "$S-8-other-debian-still-boots" "through its own boot entry" ran_other debian debian
	fi
	others > "$OUT/$S-end.txt"
	check "$S-9-other-files-unchanged-at-the-end" "after all starts" cmp -s "$OUT/$S-want.txt" "$OUT/$S-end.txt"
	rm -f "$DISK"
done

rm -f "$BASE"
if [ "$FAILS" -ne 0 ]; then
	echo "FAIL: $FAILS row(s) failed, see $RESULTS" >&2
	exit 1
fi
echo "all shared ESP rows passed ($RESULTS)"
