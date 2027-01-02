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
#   secure-boot  as other, installed with --secure-boot B and then run with Secure Boot on.
#          The other Debian is a real one on its own partition, with Debian's own signed
#          loaders. With WINDOWS_ISO, Windows is real too: see below.
#   removable    as secure-boot, but the other Debian has only \EFI\BOOT (grub-install
#          --removable), with the same signed shim and GRUB as the converted system's \EFI\debian.
#   again        nothing but an earlier vintner installation, tier B with another machine key.
#   confirm-first  as own, with Secure Boot on: the machine key is confirmed while Debian's own
#          shim and GRUB still start the machine, and only then is vintner installed
#          (docs/secure-boot.md, 8.4)
#
# Otherwise the other systems are stand-ins: a kernel whose command line names it, and which
# has no root, so it prints that line, panics and resets.
#
# WINDOWS_ISO (not used in CI): a Windows 11 installation image. The secure-boot scenario then
# starts Windows PE from it through Microsoft's own boot manager on the ESP, which is 800 MiB
# because Windows PE has to lie on it. Nothing is installed. Needs wimlib-imagex (wimtools).
#
# Needs: root (sudo), qemu-system-x86, qemu-utils, ovmf, mtools, sfdisk, openssl, sbsigntool,
# python3-virt-firmware, a network.
# Usage: ci/shared-esp/run.sh [own|other|secure-boot|removable|again|confirm-first]...   (writes ci/out/shared-esp/results.tsv)
# shellcheck disable=SC2024 # the logs are written by this user into OUT; sudo is for the chroot
set -euo pipefail
cd "$(dirname "$0")/../.."

SCENARIOS=("$@")
[ $# -gt 0 ] || SCENARIOS=(own other secure-boot removable again confirm-first)
has_sb() { [[ " ${SCENARIOS[*]} " == *" secure-boot "* || " ${SCENARIOS[*]} " == *" removable "* ]]; }
has_keys() { has_sb || [[ " ${SCENARIOS[*]} " == *" again "* ]] || [[ " ${SCENARIOS[*]} " == *" confirm-first "* ]]; }
sb_on() { [ "$S" != own ] && [ "$S" != other ]; } # this scenario runs with Secure Boot on
two_debians() { [ "$S" = secure-boot ] || [ "$S" = removable ]; } # the other Debian is a real one
WINDOWS_ISO=${WINDOWS_ISO:-}
has_sb || WINDOWS_ISO=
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
append() { # size-in-MiB type [uuid]: a partition after the last one
	local start
	truncate -s "+$(($1 + 2))M" "$BASE"
	start=$(sfdisk -J "$BASE" | python3 -c 'import json, sys
e = max(p["start"] + p["size"] for p in json.load(sys.stdin)["partitiontable"]["partitions"])
print((e + 2047) // 2048 * 2048)')
	echo "start=$start, size=$1MiB, type=$2${3:+, uuid=$3}" | sfdisk -q --append "$BASE"
}
ROOT_TYPE=4F68BCE3-E8CD-4DB1-96E7-FBCAF984B709
ROOT_PARTUUID=$(part "$ROOT_TYPE" uuid)
if has_sb; then # the other Debian: Debian's cloud image once more, on its own partition
	OTHER_PARTUUID=$(tr '[:lower:]' '[:upper:]' < /proc/sys/kernel/random/uuid)
	append 2943 "$ROOT_TYPE" "$OTHER_PARTUUID"
fi
ESP_NR=$(part C12A7328 number)
ESP_OFF=$(($(part C12A7328 start) * 512))
BS_OFF=$(($(part BC13C2FF start) * 512))
rm -rf "$OUT/stock" && mkdir -p "$OUT/stock"
mcopy -s -n -i "$BASE@@$ESP_OFF" ::/EFI/debian "$OUT/stock/" # Debian's own files, before the ESP is made again
ESP_MB=100
if [ -n "$WINDOWS_ISO" ]; then # no room to grow where it is
	ESP_MB=800
	ESP_PARTUUID=$(part C12A7328 uuid)
	sfdisk -q --delete "$BASE" "$ESP_NR"
	append "$ESP_MB" C12A7328-F81F-11D2-BA4B-00A0C93EC93B "$ESP_PARTUUID"
	ESP_NR=$(part C12A7328 number)
	ESP_OFF=$(($(part C12A7328 start) * 512))
else
	echo ", ${ESP_MB}M" | sfdisk -q -N "$ESP_NR" "$BASE"
fi
mformat -i "$BASE@@$ESP_OFF" -F -T $((ESP_MB * 2048)) -v ESP ::
mformat -i "$BASE@@$BS_OFF" -F -v BOOTSTORAGE ::

LOOP=$(ci/lib/loop-attach.sh "$BASE")
mkdir -p "$MNT"
if has_sb; then
	echo "=== the other Debian ==="
	OTHER_NR=$(sfdisk -J "$BASE" | python3 -c 'import json, sys
print([p["node"][len(p["node"].rstrip("0123456789")):] for p in json.load(sys.stdin)["partitiontable"]["partitions"] if p["uuid"] == sys.argv[1]][0])' "$OTHER_PARTUUID")
	OTHER_UUID=$(cat /proc/sys/kernel/random/uuid)
	STOCK_UUID=$(sudo blkid -s UUID -o value "${LOOP}p1")
	sudo dd if="${LOOP}p1" of="${LOOP}p$OTHER_NR" bs=1M count=2943 conv=sparse status=none
	sudo e2fsck -fy "${LOOP}p$OTHER_NR" >/dev/null || true
	sudo tune2fs -U "$OTHER_UUID" "${LOOP}p$OTHER_NR" >/dev/null
	sudo mount "${LOOP}p$OTHER_NR" "$MNT"
	sudo sed -i "s/$STOCK_UUID/$OTHER_UUID/g; s/${ROOT_PARTUUID,,}/${OTHER_PARTUUID,,}/g" "$MNT/boot/grub/grub.cfg"
	echo "PARTUUID=${OTHER_PARTUUID,,} / ext4 rw 0 1" | sudo tee "$MNT/etc/fstab" >/dev/null
	sudo touch "$MNT/etc/cloud/cloud-init.disabled"
	sudo tee "$MNT/etc/systemd/system/other-debian.service" >/dev/null <<'EOF'
[Unit]
Description=Shared ESP test, the other Debian
After=multi-user.target

[Service]
Type=oneshot
ExecStart=/bin/sh -c 'echo "OTHER-DEBIAN: root=$$(findmnt -no UUID /) sb=$$(od -An -tu1 -j4 -N1 /sys/firmware/efi/efivars/SecureBoot-8be4df61-93ca-11d2-aa0d-00e098032b8c | tr -d " ")" > /dev/ttyS0'
ExecStart=/bin/systemctl --no-block poweroff
EOF
	sudo ln -s /etc/systemd/system/other-debian.service "$MNT/etc/systemd/system/multi-user.target.wants/other-debian.service"
	sudo ln -sf /dev/null "$MNT/etc/systemd/system/serial-getty@ttyS0.service"
	sudo umount "$MNT"
	sed "s/$STOCK_UUID/$OTHER_UUID/" "$OUT/stock/debian/grub.cfg" > "$OUT/other-grub.cfg"
fi
sudo e2fsck -fy "${LOOP}p1" >/dev/null || true
sudo resize2fs "${LOOP}p1" >/dev/null 2>&1
ROOT_UUID=$(sudo blkid -s UUID -o value "${LOOP}p1")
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
for f in shimx64 mmx64 systemd-bootx64; do
	sudo cat "$MNT/root/vp/usr/lib/vintner/payloads/uefi/$f.efi" > "$OUT/$f.efi" # only root may enter /root
done
sudo rm -f "$MNT/etc/resolv.conf"
sudo mv "$MNT/etc/resolv.conf.ci-save" "$MNT/etc/resolv.conf"
sudo rm -f "$MNT/root/vintner-platform.deb"
[ -s "$MNT/etc/machine-id" ] || tr -d - < /proc/sys/kernel/random/uuid | sudo tee "$MNT/etc/machine-id" >/dev/null
sudo touch "$MNT/etc/cloud/cloud-init.disabled"
# The rows read on the console what the services say, also the lines meant for the journal only.
sudo mkdir -p "$MNT/etc/systemd/journald.conf.d"
printf '[Journal]\nMaxLevelConsole=debug\n' | sudo tee "$MNT/etc/systemd/journald.conf.d/console.conf" >/dev/null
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
sb() { od -An -tu1 -j4 -N1 /sys/firmware/efi/efivars/SecureBoot-8be4df61-93ca-11d2-aa0d-00e098032b8c | tr -d ' '; }
entry() { efibootmgr -q -c -d "$esp_disk" -p "$esp_nr" -L "$1" -l "$2"; }
request() { # what a product runs before it installs
	/usr/sbin/vintner secureboot request --password-file /root/mok-password > /tmp/request 2>&1
	echo "REQUEST: exit $? $(grep -oE 'created the machine key|a request for MokManager is written|already; no request was written' /tmp/request | paste -sd,)"
	echo "CERT: $(sha256sum < /etc/vintner/secureboot/cert.der)"
}
# confirm-first: one line of /root/steps for each start before vintner is installed.
step=
if [ -s /root/steps ]; then
	step=$(head -n 1 /root/steps)
	sed -i 1d /root/steps
	current=$(efibootmgr | sed -n 's/^BootCurrent: //p')
	echo "STOCK: root=$(findmnt -no UUID /) sb=$(sb) entry=$(efibootmgr | sed -n "s/^Boot$current\*\? \([^\t]*\)\t.*/\1/p")"
elif grep -q shared_esp=install /proc/cmdline; then
	step=install
	debian=shimx64.efi
	[ -e /boot/efi/EFI/debian/$debian ] || debian=grubx64.efi
	entry "debian" "\\EFI\\debian\\$debian"
	if [ -e /boot/efi/EFI/Microsoft ]; then
		entry "Windows Boot Manager" '\EFI\Microsoft\Boot\bootmgfw.efi'
	else
		entry "Removable path" '\EFI\BOOT\BOOTX64.EFI'
	fi
fi
if [ "$step" = entries ]; then
	entry "Windows Boot Manager" '\EFI\Microsoft\Boot\bootmgfw.efi'
	entry "debian" '\EFI\debian\shimx64.efi'
elif [ "$step" = request ]; then
	request
elif [ "$step" = install ]; then
	[ ! -e /root/steps ] || request
	echo "STOCK-BEFORE: $(stock)"
	mkdir -p /mnt/bs
	mount "$(blkid -t LABEL=BOOTSTORAGE -o device)" /mnt/bs
	read -ra args < /root/install-args
	install=(/usr/sbin/vintner install --disk "$esp_disk" --firmware uefi --target / --esp /boot/efi --boot-storage /mnt/bs
		--payload-dir /root/vp/usr/lib/vintner/payloads --update-initramfs)
	if [ -s /root/root-partuuid ]; then # two systems on the disk: without the name it must refuse
		"${install[@]}" > /tmp/refusal 2>&1
		echo "REFUSAL: exit $? $(grep -m1 refused /tmp/refusal)"
		install+=(--root-partuuid "$(cat /root/root-partuuid)")
	fi
	echo "INSTALL-SB: $(sb)"
	if [ "${#args[@]}" -gt 0 ]; then # Secure Boot is on: without a tier it must refuse, and change nothing
		boot_state() { (cd /boot/efi && find . -type f -print0 | sort -z | xargs -0 sha256sum); find /mnt/bs | sort; stock; efibootmgr; }
		boot_state > /tmp/before
		"${install[@]}" > /tmp/refusal 2>&1
		echo "NO-TIER: exit $? $(grep -m1 'Secure Boot is on' /tmp/refusal)"
		boot_state > /tmp/after
		cmp -s /tmp/before /tmp/after && echo "NO-TIER-CHANGED: nothing"
		install+=("${args[@]}")
	fi
	if [ -e /root/no-variables-first ]; then # as when the installer was started in BIOS mode
		"${install[@]}" --efivars none > /tmp/first 2>&1
		echo "NOT-STARTED: exit $? $(tail -n 3 /tmp/first | grep '^WARNING: ')"
		echo "NOT-STARTED-ENTRIES: $(efibootmgr | grep -c 'Vintner Boot')"
		echo "NOT-STARTED-STOCK: $(stock)"
		install+=(--resume) # what the warning advises
	fi
	"${install[@]}"
	echo "INSTALL-RC: $?"
	echo "CERT-AFTER: $(sha256sum < /etc/vintner/secureboot/cert.der)"
	echo "MOK-REQUEST: $(find /sys/firmware/efi/efivars -name 'MokNew-*' | grep -c .)"
	echo "KEY: $(/usr/sbin/vintner status --json --boot-storage /mnt/bs | tr -d ' \n' | grep -o '"machine_key":[^,]*')"
	umount /mnt/bs
	echo "STOCK-AFTER: $(stock)"
else
	f=/sys/firmware/efi/efivars/LoaderEntrySelected-4a67b082-0a4c-41cf-b6c7-440b29bb8c4f
	[ -r "$f" ] && echo "ENTRY: $(cat "$f" | tail -c +5 | tr -d '\0')"
	echo "SB: $(sb)"
	echo "LOADER: $(cat /sys/firmware/efi/efivars/LoaderInfo-4a67b082-0a4c-41cf-b6c7-440b29bb8c4f | tail -c +5 | tr -d '\0')"
	echo "CURRENT: $(efibootmgr | sed -n 's/^BootCurrent: //p')"
	# One long line, read by the rows: no kernel message (it mounts a file system) may land in it.
	read -r level _ < /proc/sys/kernel/printk
	echo 1 > /proc/sys/kernel/printk
	echo "STATUS: $(/usr/sbin/vintner status --json | tr -d ' \n')"
	sleep 0.2 # until the serial port has it all
	echo "$level" > /proc/sys/kernel/printk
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
After=multi-user.target vintner-bless.service vintner-loader-update.service getty.target serial-getty@ttyS0.service

[Service]
Type=oneshot
ExecStart=/usr/local/sbin/shared-esp

[Install]
WantedBy=multi-user.target
EOF
sudo ln -sf /etc/systemd/system/shared-esp.service "$MNT/etc/systemd/system/multi-user.target.wants/shared-esp.service"
sudo ln -sf /dev/null "$MNT/etc/systemd/system/serial-getty@ttyS0.service"
unmount_all

# --- Secure Boot: keys, and Windows --------------------------------------------------
K=$OUT/keys
SHIM_GUID=605dab50-e046-4300-abb6-3dd810dd8b23
OWNER=bbbbbbbb-cccc-dddd-eeee-ffffffffffff
MOK_PASSWORD=vintner1
if has_keys; then
	mkdir -p "$K"
	for n in pk windows old-machine; do
		openssl req -new -x509 -newkey rsa:2048 -sha256 -days 3650 -nodes -subj "/CN=vintner shared ESP test $n/" \
			-keyout "$K/$n.key" -out "$K/$n.crt" 2>/dev/null
	done
	sbsign --key "$K/old-machine.key" --cert "$K/old-machine.crt" --output "$OUT/old-loader.efi" "$OUT/systemd-bootx64.efi" 2>/dev/null
	sbsign --key "$K/windows.key" --cert "$K/windows.crt" --output "$OUT/windows-signed.efi" "$OUT/windows.efi" 2>/dev/null
	# QEMU hands the installer's kernel straight to the firmware, which has to trust it.
	sbsign --key "$K/windows.key" --cert "$K/windows.crt" --output "$OUT/vmlinuz-signed" "$OUT/vmlinuz" 2>/dev/null
fi
WIN=$OUT/windows
if [ -n "$WINDOWS_ISO" ] && [ ! "$WIN/boot.wim" -nt ci/shared-esp/run.sh ]; then
	echo "=== Windows PE from $WINDOWS_ISO ==="
	mkdir -p "$WIN"
	sudo mount -o loop,ro "$WINDOWS_ISO" "$MNT"
	cp -r --no-preserve=mode "$MNT/efi/microsoft/boot" "$WIN/"
	cp --no-preserve=mode "$MNT/boot/boot.sdi" "$WIN/"
	cp --no-preserve=mode "$MNT/efi/boot/bootx64.efi" "$WIN/bootmgfw.efi"
	wimlib-imagex export "$MNT/sources/boot.wim" 1 "$WIN/part.wim" --boot >/dev/null
	sudo umount "$MNT"
	# Windows PE has no driver for the serial port: it reports on the disk that holds result.tag.
	sed 's/$/\r/' > "$WIN/startnet.cmd" <<'EOF'
@echo off
wpeinit
for /l %%n in (1,1,15) do (
  for %%d in (C D E F G H I) do if exist %%d:\result.tag (
    ver > %%d:\windows.txt
    reg query HKLM\SYSTEM\CurrentControlSet\Control\SecureBoot\State /v UEFISecureBootEnabled >> %%d:\windows.txt
    wpeutil shutdown
    exit
  )
  ping -n 2 127.0.0.1 >nul
)
wpeutil shutdown
EOF
	wimlib-imagex update "$WIN/part.wim" 1 --command="add '$WIN/startnet.cmd' /Windows/System32/startnet.cmd" >/dev/null 2>&1
	mv "$WIN/part.wim" "$WIN/boot.wim"
fi

(cd src && CGO_ENABLED=0 go build -tags vintner_testpoints -o "$OUT/vintner-testpoints" ./cmd/vintner)

CODE_FD=/usr/share/OVMF/OVMF_CODE_4M.fd
VARS_TEMPLATE=/usr/share/OVMF/OVMF_VARS_4M.fd
ACCEL=tcg
[ -w /dev/kvm ] && ACCEL=kvm
machine() { # sets QEMU: the machine of this scenario, without a serial port
	local type=q35,accel=$ACCEL code=$CODE_FD secure=()
	if sb_on; then
		type+=,smm=on code=/usr/share/OVMF/OVMF_CODE_4M.secboot.fd secure=(-global "driver=cfi.pflash01,property=secure,value=on")
	fi
	QEMU=(qemu-system-x86_64 -machine "$type" -m 2048 -smp 2 -nodefaults -display none -monitor none -no-reboot "${secure[@]}"
		-drive "if=pflash,format=raw,unit=0,file=$code,readonly=on" -drive "if=pflash,format=raw,unit=1,file=$OUT/$S-vars.fd"
		-drive "file=$DISK,format=raw,if=virtio")
}
boot() { # name [qemu options]: one start of the machine, until it powers off or resets
	local log=$OUT/$S-$1.log
	shift
	machine
	timeout "${BOOT_TIMEOUT:-600}" "${QEMU[@]}" -serial "file:$log" "$@" || true
	tr -d '\r' < "$log" | sed 's/\x1b\[[0-9;?]*[A-Za-z]//g' > "$log.txt"
}
# Secure Boot on, as on a PC as sold: Microsoft's certificates in db (and the one of the
# Windows stand-in).
secure_boot_on() {
	virt-fw-vars -i "$OUT/$S-vars.fd" -o "$OUT/$S-vars.fd" --enroll-cert "$K/pk.crt" --add-db "$OWNER" "$K/windows.crt" \
		--secure-boot > "$OUT/$S-enroll.txt" 2>&1
}
# The first start after the install: shim starts MokManager, and a person confirms.
confirm_key() {
	machine
	python3 ci/mok-chain/drive.py "$OUT/$S-mokmanager.log" 180 --step "Enroll MOK" "<DN><CR>" --step "View key 0" "<DN><CR>" \
		--step "Enroll the key(s)?" "<DN><CR>" --step "Password" "$MOK_PASSWORD<CR>" --step "Reboot" "<CR>" -- "${QEMU[@]}" -serial stdio
}
# The same prompt answered otherwise, and what starts after it: shim goes on to the loader,
# or the machine is switched off after PROMPT_TIMEOUT and this is the next power-on.
at_the_prompt() { # name [drive.py steps]
	local name=$1 log=$OUT/$S-$1.log
	shift
	machine
	python3 ci/mok-chain/drive.py "$log" "${PROMPT_TIMEOUT:-120}" "$@" -- "${QEMU[@]}" -serial stdio || return
	tr -d '\r' < "$log" | sed 's/\x1b\[[0-9;?]*[A-Za-z]//g' > "$log.txt"
	if ! grep -aq "=== REPORT-END" "$log.txt"; then
		cp "$log" "$OUT/$S-$name-prompt.log"
		boot "$name"
	fi
}
stock_debian() { [ "$(get "$1" STOCK)" = "root=$ROOT_UUID sb=1 entry=debian" ]; }
# The PC still starts its own Debian, and the request can be written (again), with the same key.
still_debian() { # name what-the-command-says
	stock_debian "$1" && [ "$(get "$1" REQUEST)" = "$2" ] && [ "$(get "$1" CERT)" = "$(get request CERT)" ]
}
three_refused() { [ "$rc" = 0 ] && still_debian wrong "exit 0 a request for MokManager is written"; }
switched_off() { # the first start ended at the menu
	[ "$rc" = 0 ] && [ -s "$OUT/$S-off-prompt.log" ] && ! grep -aq "Linux version" "$OUT/$S-off-prompt.log" &&
		still_debian off "exit 0 a request for MokManager is written"
}
esp_untouched() { cmp -s "$OUT/$S-before.txt" "$OUT/$S-prompts.txt" && ! mdir -b -i "$DISK@@$ESP_OFF" ::/EFI/vintner >/dev/null 2>&1; }
key_kept() { # the install used the key that was confirmed, and asks for nothing
	[ "$(get install CERT-AFTER)" = "$(get request CERT)" ] && [ "$(get install MOK-REQUEST)" = 0 ] &&
		[ "$(get install KEY)" = '"machine_key":"enrolled"' ] && key_enrolled
}
# What vintner's printed steps say for a lost request. The first partition in the list is
# boot storage, the second one the ESP.
key_from_disk() {
	machine
	python3 ci/mok-chain/drive.py "$OUT/$S-mokmanager.log" 180 --step "Security Violation" "<CR>" --step "Press any key" " " \
		--step "Enroll key from disk" "<DN><CR>" --step "BOOTSTORAGE" "<DN><CR>" --step "loader/" "<CR>" --step "vintner/" "<DN><DN><DN><DN><CR>" \
		--step "machine-cert.cer" "<DN><CR>" --step "View key 0" "<DN><CR>" --step "Enroll the key(s)?" "<DN><CR>" --step "Reboot" "<CR>" \
		-- "${QEMU[@]}" -serial stdio
}
key_enrolled() { # the machine certificate on the ESP is in shim's MokList
	mcopy -o -n -i "$DISK@@$ESP_OFF" ::/EFI/vintner/machine-cert.cer "$OUT/$S-machine.cer"
	virt-fw-vars -i "$OUT/$S-vars.fd" --output-json "$OUT/$S-vars.json" >/dev/null 2>&1
	python3 - "$OUT/$S-vars.json" "$SHIM_GUID" "$OUT/$S-machine.cer" <<'EOF'
import json, sys
cert = open(sys.argv[3], "rb").read().hex()
sys.exit(not any(v["name"] == "MokList" and v["guid"] == sys.argv[2] and cert in v["data"] for v in json.load(open(sys.argv[1]))["variables"]))
EOF
}
# What a newer vintner-platform package brings: the payloads with another systemd-boot.
# same: the installed one; new: it calls itself "update-two--" (LoaderInfo); hang: it never returns.
packages() { # same|new|hang
	unmount_all
	LOOP=$(ci/lib/loop-attach.sh "$DISK")
	sudo mount "${LOOP}p1" "$MNT"
	sudo rm -rf "$MNT/usr/lib/vintner/payloads"
	sudo mkdir -p "$MNT/usr/lib/vintner"
	sudo cp -r "$MNT/root/vp/usr/lib/vintner/payloads" "$MNT/usr/lib/vintner/"
	case $1 in
		new) sudo python3 ci/lib/change-payloads.py "$MNT/usr/lib/vintner/payloads" loader ;;
		hang) sudo python3 ci/lib/change-payloads.py "$MNT/usr/lib/vintner/payloads" loader-hang ;;
	esac
	unmount_all
}
# The guest's vintner resets the machine at a step of the update (ci/publish-interrupt), or no more.
cut_power_at() { # step, or nothing
	local d=etc/systemd/system/vintner-loader-update.service.d
	LOOP=$(ci/lib/loop-attach.sh "$DISK")
	sudo mount "${LOOP}p1" "$MNT"
	sudo rm -rf "${MNT:?}/$d"
	if [ -n "${1:-}" ]; then
		sudo cp "$OUT/vintner-testpoints" "$MNT/usr/local/sbin/vintner-testpoints"
		sudo mkdir -p "$MNT/$d"
		printf '[Service]\nEnvironment=VINTNER_TEST_INTERRUPT=%s\nExecStart=\nExecStart=/usr/local/sbin/vintner-testpoints loader-update confirm\n' "$1" |
			sudo tee "$MNT/$d/test.conf" >/dev/null
	fi
	unmount_all
}
# The next starts end in a target without multi-user.target, as a product's Safe Mode does, or no more.
safe_mode() { # on|off
	LOOP=$(ci/lib/loop-attach.sh "$DISK")
	sudo mount "${LOOP}p1" "$MNT"
	sudo rm -f "$MNT/etc/systemd/system/default.target"
	if [ "$1" = on ]; then
		printf '[Unit]\nDescription=Safe Mode of the test\nRequires=basic.target\nWants=shared-esp.service\nAfter=basic.target\nAllowIsolate=yes\n' |
			sudo tee "$MNT/etc/systemd/system/default.target" >/dev/null
	fi
	unmount_all
}
says() { grep -aq "vintner loader-update: .*$2" "$OUT/$S-$1.log.txt"; }
own_entry() { # name: started by vintner's own boot entry, and there is no other of vintner's
	grep -q "^NVRAM: Boot$(get "$1" CURRENT)\*\? Vintner Boot	" "$OUT/$S-$1.log.txt" && ! grep -q '^NVRAM: Boot.*(update)' "$OUT/$S-$1.log.txt"
}
was_safe_mode() { ! grep -aq "Reached target multi-user.target" "$OUT/$S-$1.log.txt"; }
started_in_safe_mode() { ! was_safe_mode update1 && ran_vintner update3 && was_safe_mode update3; } # update1: an ordinary start
update_finished() { ran_vintner update3 && says update3 "works and is in place" && [ -z "$(half_written)" ]; }
# Vintner's temporary files on the ESP. mdir also works while the machine runs.
half_written() { mdir -/ -b -i "$DISK@@$ESP_OFF" ::/EFI 2>/dev/null | grep -E '/\.[^/]*-[0-9]+$' | grep -v /next/ || true; }
# The power goes while a file is being written to the ESP: the disk is slowed down, and the
# machine killed as soon as the temporary file is there. It is stopped first, so that the
# file cannot get its real name in between. On a busy host the file can come and go between
# two looks; then the same start is done again from the same disk, which is slower each time.
boot_until_half_written() { # name
	local log=$OUT/$S-$1.log before=$OUT/$S-before-cut pid i iops
	cp --sparse=always "$DISK" "$before.raw"
	cp "$OUT/$S-vars.fd" "$before-vars.fd"
	for iops in "${WRITE_IOPS:-40}" 20 10; do
		cp --sparse=always "$before.raw" "$DISK"
		cp "$before-vars.fd" "$OUT/$S-vars.fd"
		machine
		QEMU[-1]+=,throttling.iops-write=$iops
		"${QEMU[@]}" -serial "file:$log" &
		pid=$!
		HALF=
		for ((i = 0; i < 3000 && ${#HALF} == 0; i++)); do
			kill -0 "$pid" 2>/dev/null || break
			HALF=$(half_written)
			if [ -n "$HALF" ]; then
				kill -STOP "$pid"
				HALF=$(half_written)
				[ -n "$HALF" ] || kill -CONT "$pid"
			fi
			sleep 0.05
		done
		kill -9 "$pid" 2>/dev/null || true
		wait "$pid" 2>/dev/null || true
		[ -z "$HALF" ] || break
		echo "no half-written file seen with $iops writes a second" >&2
	done
	rm -f "$before.raw" "$before-vars.fd"
}
new_loader_stays() { ran_vintner update4 && own_entry update4 && [[ "$(get update4 LOADER)" == update-two--* ]] && says update4 "the next boot tries it once"; }
trial_hangs() { # the firmware started the trial's entry, and no kernel followed
	grep -aq 'BdsDxe: starting .*(update)' "$OUT/$S-update5.log.txt" && ! grep -aq "Linux version" "$OUT/$S-update5.log.txt"
}
bad_loader_given_up() {
	ran_vintner update6 && own_entry update6 && no_trial_left && [[ "$(get update6 LOADER)" == update-two--* ]] &&
		says update6 "did not start this machine" && says update6 "not tried again"
}
no_trial_left() { ! mdir -b -i "$DISK@@$ESP_OFF" ::/EFI/vintner/next >/dev/null 2>&1; }
# The files of the ESP that are not vintner's, with their hashes. FSCK0000.REC is what
# Debian's own fsck.fat makes of clusters that a power cut left without a file.
others() {
	local d=$OUT/esp-read
	rm -rf "$d" && mkdir "$d"
	mcopy -s -n -Q -i "$DISK@@$ESP_OFF" ::/ "$d/" 2>/dev/null || true
	(cd "$d" && find . -type f ! -ipath './EFI/vintner/*' ! -ipath './loader/*' ! -name 'FSCK*.REC' -print0 | sort -z | xargs -0 -r sha256sum)
	rm -rf "$d"
}
# The packages whose scripts write to the ESP or the boot sector; grub-*-bin and grub-common stay.
no_stock_packages() { ! tr ' ' '\n' <<<"$1" | grep -xE 'shim-signed|grub-cloud-amd64|grub-pc|grub-efi-amd64|grub-efi-amd64-signed' >/dev/null; }
get() { sed -n "s/^$2: //p" "$OUT/$S-$1.log.txt" | head -n 1; }
order_starts_with() { # name description: the first entry of BootOrder has this description
	local first
	first=$(sed -n 's/^NVRAM: BootOrder: \([0-9A-F]*\).*/\1/p' "$OUT/$S-$1.log.txt" | tail -n 1)
	grep -q "^NVRAM: Boot$first\*\? $2" "$OUT/$S-$1.log.txt"
}
ran_other() {
	grep -aq "Command line:.*other_os=$2" "$OUT/$S-$1.log.txt" &&
		{ ! sb_on || grep -aq "secureboot: Secure boot enabled" "$OUT/$S-$1.log.txt"; }
}
ran_vintner() {
	[[ "$(get "$1" ENTRY)" == vintner-os-1*.conf ]] && grep -q '"state":"GOOD"' "$OUT/$S-$1.log.txt" || return 1
	! sb_on || { [ "$(get "$1" SB)" = 1 ] && grep -q '"machine_key":"enrolled"' "$OUT/$S-$1.log.txt" && ! grep -aqi "secure_boot=off\|secure boot tier\|MOK list" "$OUT/$S-$1.log.txt"; }
}
started_from_removable_path() {
	grep -aq 'BdsDxe: starting .*\\EFI\\BOOT\\BOOTX64.EFI' "$OUT/$S-fallback.log.txt" && ran_vintner fallback
}
vintner_evidence() { echo "$(get "$1" ENTRY), Secure Boot $(get "$1" SB)"; }

for S in "${SCENARIOS[@]}"; do
	echo "=== $S ==="
	DISK=$OUT/$S.raw
	cp --sparse=always "$BASE" "$DISK"
	# own and other convert the only Debian root on the disk.
	if has_sb && ! two_debians; then sfdisk -q --delete "$DISK" "$OTHER_NR"; fi
	cp "$VARS_TEMPLATE" "$OUT/$S-vars.fd"
	E="$DISK@@$ESP_OFF"
	mmd -i "$E" ::/EFI ::/EFI/BOOT ::/EFI/Microsoft ::/EFI/Microsoft/Boot
	WINDOWS_EFI=$OUT/windows.efi
	! sb_on || WINDOWS_EFI=$OUT/windows-signed.efi
	if [ "$S" = secure-boot ] && [ -n "$WINDOWS_ISO" ]; then
		WINDOWS_EFI=$WIN/bootmgfw.efi
		mcopy -s -i "$E" "$WIN"/boot/* ::/EFI/Microsoft/Boot/
		mmd -i "$E" ::/boot ::/sources
		mcopy -i "$E" "$WIN/boot.sdi" ::/boot/
		mcopy -i "$E" "$WIN/boot.wim" ::/sources/
	else
		echo "stand-in for Windows' boot configuration" | mcopy -i "$E" - ::/EFI/Microsoft/Boot/BCD
	fi
	mcopy -i "$E" "$WINDOWS_EFI" ::/EFI/Microsoft/Boot/bootmgfw.efi
	mcopy -i "$E" "$WINDOWS_EFI" ::/EFI/BOOT/BOOTX64.EFI # Windows Setup puts a copy there
	if [ "$S" = other ]; then # as an unsigned GRUB: grub-install writes no grub.cfg and no shim then
		mmd -i "$E" ::/EFI/debian
		mcopy -i "$E" "$OUT/debian.efi" ::/EFI/debian/grubx64.efi
	else
		mcopy -s -i "$E" "$OUT/stock/debian" ::/EFI/
	fi
	[ "$S" != secure-boot ] || mcopy -o -i "$E" "$OUT/other-grub.cfg" ::/EFI/debian/grub.cfg
	if [ "$S" = removable ]; then # what grub-install --removable writes, and no Windows
		mdeltree -i "$E" ::/EFI/Microsoft
		mcopy -o -i "$E" "$OUT/stock/debian/shimx64.efi" ::/EFI/BOOT/BOOTX64.EFI
		mcopy -i "$E" "$OUT/stock/debian/grubx64.efi" "$OUT/stock/debian/mmx64.efi" "$OUT/stock/debian/BOOTX64.CSV" ::/EFI/BOOT/
		mcopy -i "$E" "$OUT/other-grub.cfg" ::/EFI/BOOT/grub.cfg
	fi
	if [ "$S" = again ]; then
		mdeltree -i "$E" ::/EFI/Microsoft ::/EFI/debian
		mmd -i "$E" ::/EFI/vintner
		for f in vintner/shimx64.efi BOOT/BOOTX64.EFI; do mcopy -o -i "$E" "$OUT/shimx64.efi" "::/EFI/$f"; done
		for d in vintner BOOT; do
			mcopy -i "$E" "$OUT/old-loader.efi" "::/EFI/$d/grubx64.efi"
			mcopy -i "$E" "$OUT/mmx64.efi" "::/EFI/$d/"
		done
	fi
	others > "$OUT/$S-before.txt"
	NEXT='Windows Boot Manager'
	case $S in
		other | secure-boot) NEXT+=$'\ndebian' ;;
		removable | again) NEXT='Removable path' ;;
		confirm-first) NEXT=$'-\n-\n-\n-\n-\n'$NEXT ;; # the starts before the install
	esac
	LOOP=$(ci/lib/loop-attach.sh "$DISK")
	sudo mount "${LOOP}p1" "$MNT"
	printf -- '-\n%s\n' "$NEXT" | sudo tee "$MNT/root/next" >/dev/null
	if two_debians || [ "$S" = again ]; then
		echo "$MOK_PASSWORD" | sudo tee "$MNT/root/mok-password" >/dev/null
		echo "--secure-boot B --mok-password-file /root/mok-password" | sudo tee "$MNT/root/install-args" >/dev/null
		[ "$S" = again ] || echo "$ROOT_PARTUUID" | sudo tee "$MNT/root/root-partuuid" >/dev/null
	elif [ "$S" = confirm-first ]; then
		echo "$MOK_PASSWORD" | sudo tee "$MNT/root/mok-password" >/dev/null
		echo "--secure-boot B" | sudo tee "$MNT/root/install-args" >/dev/null # no password: there is nothing left to ask
		printf 'entries\nrequest\nrequest\nrequest\nrequest\ninstall\n' | sudo tee "$MNT/root/steps" >/dev/null
	else
		echo | sudo tee "$MNT/root/install-args" >/dev/null
	fi
	[ "$S" != other ] || sudo touch "$MNT/root/no-variables-first"
	unmount_all
	packages same

	# The installer runs in a system that UEFI started: QEMU hands its kernel to OVMF.
	KERNEL=$OUT/vmlinuz
	if sb_on; then
		secure_boot_on
		KERNEL=$OUT/vmlinuz-signed
	fi
	direct=(-kernel "$KERNEL" -initrd "$OUT/initrd.img" -append "root=UUID=$ROOT_UUID ro console=ttyS0,115200 shared_esp=install")
	if [ "$S" = confirm-first ]; then
		boot entries "${direct[@]}" # the firmware's boot entries, which a real PC has; then Debian's own loader starts it
		boot request
		check "$S-0d-request" "$(get request STOCK); $(get request REQUEST)" \
			still_debian request "exit 0 created the machine key,a request for MokManager is written"
		at_the_prompt missed --step "Enroll MOK" "<CR>" || true # the first item: Continue boot
		check "$S-0e-prompt-passed-over" "Debian starts: $(get missed STOCK); again: $(get missed REQUEST)" \
			still_debian missed "exit 0 a request for MokManager is written"
		rc=0
		wrong=(--step "Password:" "wrong<CR>" --step "doesn't match" "<CR>") # each one is refused before the next
		at_the_prompt wrong --step "Enroll MOK" "<DN><CR>" --step "View key 0" "<DN><CR>" --step "Enroll the key(s)?" "<DN><CR>" \
			"${wrong[@]}" "${wrong[@]}" "${wrong[@]}" --step "Failed to enroll" "<CR>" --step "Enroll MOK" "<CR>" || rc=$?
		check "$S-0f-wrong-password" "three times, steps: exit $rc; Debian starts: $(get wrong STOCK); again: $(get wrong REQUEST)" \
			three_refused
		rc=0
		PROMPT_TIMEOUT=30 at_the_prompt off --step "Enroll MOK" "" || rc=$?
		check "$S-0f2-switched-off-at-the-prompt" "steps: exit $rc; Debian starts: $(get off STOCK); again: $(get off REQUEST)" \
			switched_off
		others > "$OUT/$S-prompts.txt"
		check "$S-0g-nothing-installed-yet" "the ESP is as before" esp_untouched
		rc=0
		confirm_key || rc=$?
		boot install
		check "$S-0h-confirmed" "MokManager steps: exit $rc; Debian starts: $(get install STOCK); $(get install REQUEST)" \
			still_debian install "exit 0 already; no request was written"
	else
		boot install "${direct[@]}"
	fi
	if two_debians; then
		check "$S-0-refuses-to-guess-the-root" "two Debian systems on the disk, no --root-partuuid: $(get install REFUSAL)" \
			grep -q '^exit [1-9].*refused: L7:.*--root-partuuid' <<<"$(get install REFUSAL)"
	fi
	if sb_on; then
		check "$S-0b-refuses-without-a-tier" "Secure Boot $(get install INSTALL-SB), no --secure-boot: $(get install NO-TIER); changed: $(get install NO-TIER-CHANGED)" \
			[ "$(get install INSTALL-SB) $(get install NO-TIER | cut -d' ' -f1-2) $(get install NO-TIER-CHANGED)" = "1 exit 1 nothing" ]
	fi
	if [ "$S" = other ]; then
		check "$S-0c-warns-when-uefi-does-not-start-it" "without UEFI variables: $(get install NOT-STARTED); vintner entries: $(get install NOT-STARTED-ENTRIES); stock packages: $(get install NOT-STARTED-STOCK)" \
			[ "$(get install NOT-STARTED); $(get install NOT-STARTED-ENTRIES); $(get install NOT-STARTED-STOCK)" = "exit 0 WARNING: this machine does not start the installed system yet.; 0; $(get install STOCK-BEFORE)" ]
	fi
	check "$S-1-install" "exit $(get install INSTALL-RC); $(grep -c . "$OUT/$S-before.txt") files of other systems on a $ESP_MB MiB ESP" \
		[ "$(get install INSTALL-RC)" = 0 ]
	check "$S-2-entry-first" "the vintner entry leads BootOrder: $(sed -n 's/^NVRAM: \(BootOrder.*\)/\1/p' "$OUT/$S-install.log.txt" | tail -n 1)" \
		order_starts_with install "Vintner Boot"
	check "$S-3-stock-packages-purged" "before: $(get install STOCK-BEFORE); after: $(get install STOCK-AFTER)" \
		no_stock_packages "$(get install STOCK-AFTER)"
	others > "$OUT/$S-after.txt"
	if [ "$S" = own ] || [ "$S" = removable ] || [ "$S" = confirm-first ]; then
		grep -v '/EFI/debian/' "$OUT/$S-before.txt" > "$OUT/$S-want.txt"
	elif [ "$S" = again ]; then # EFI/BOOT is vintner's; row 8a says what it has to be
		sed -i '/\/EFI\/BOOT\//d' "$OUT/$S-before.txt" "$OUT/$S-after.txt"
		cp "$OUT/$S-before.txt" "$OUT/$S-want.txt"
	else
		cp "$OUT/$S-before.txt" "$OUT/$S-want.txt"
	fi
	check "$S-4-other-files-unchanged" "differences: $(diff "$OUT/$S-want.txt" "$OUT/$S-after.txt" | grep '^[<>]' | awk '{print $1 $3}' | paste -sd' ')" \
		cmp -s "$OUT/$S-want.txt" "$OUT/$S-after.txt"
	if [ "$S" = secure-boot ]; then
		rc=0
		check "$S-4a-key-pending" "vintner status after the install: $(get install KEY)" [ "$(get install KEY)" = '"machine_key":"pending"' ]
		# The person switches the machine off at MokManager's menu, which loses the request,
		# and then loads the certificate from the ESP. confirm-first types the password.
		machine
		python3 ci/mok-chain/drive.py "$OUT/$S-off.log" 30 --step "Enroll MOK" "" -- "${QEMU[@]}" -serial stdio || rc=$?
		key_from_disk || rc=$?
		check "$S-4b-key-from-disk" "switched off at the menu, then MokManager steps: exit $rc; the machine certificate is in shim's list" key_enrolled
	fi
	if [ "$S" = removable ] || [ "$S" = again ]; then
		rc=0
		confirm_key || rc=$?
		check "$S-4b-key-confirmed" "MokManager steps: exit $rc; the machine certificate is in shim's list" key_enrolled
	fi
	if [ "$S" = confirm-first ]; then
		check "$S-4c-confirmed-key-used" "vintner status after the install: $(get install KEY); requests for MokManager: $(get install MOK-REQUEST)" key_kept
	fi
	boot first
	check "$S-5-vintner-boots" "$(vintner_evidence first)" ran_vintner first
	if [ "$S" = secure-boot ] && [ -n "$WINDOWS_ISO" ]; then
		R=$OUT/$S-result.raw
		truncate -s 0 "$R" && truncate -s 64M "$R"
		echo 'start=1MiB, type=EBD0A0A2-B9E5-4433-87C0-68B6B72699C7' | sfdisk -q --label gpt "$R"
		mformat -i "$R@@1M" -F -T $((62 * 2048)) ::
		echo tag | mcopy -i "$R@@1M" - ::/result.tag
		boot windows -vga std -cpu max -drive "file=$R,format=raw,if=ide"
		windows=$(mtype -i "$R@@1M" ::/windows.txt 2>/dev/null | tr -d '\r' | awk 'NF' | tr -s ' ' | paste -sd' ')
		check "$S-6-windows-still-boots" "a real Windows PE, through its own boot entry: $windows" \
			grep -q 'Microsoft Windows.*UEFISecureBootEnabled REG_DWORD 0x1' <<<"$windows"
	elif [ "$S" != removable ] && [ "$S" != again ]; then
		boot windows
		check "$S-6-windows-still-boots" "through its own boot entry" ran_other windows windows
	fi
	if [ "$S" = again ]; then
		boot fallback
		check "$S-8a-removable-path-starts-the-new-system" "through EFI/BOOT/BOOTX64.EFI: $(vintner_evidence fallback)" started_from_removable_path
	fi
	if [ "$S" != removable ]; then
		boot back
		check "$S-7-vintner-again" "$(vintner_evidence back)" ran_vintner back
	fi
	if two_debians; then
		boot debian
		check "$S-8-other-debian-still-boots" "a real Debian, through its own boot entry: $(get debian OTHER-DEBIAN)" \
			[ "$(get debian OTHER-DEBIAN)" = "root=$OTHER_UUID sb=1" ]
	elif [ "$S" = other ]; then
		boot debian
		check "$S-8-other-debian-still-boots" "through its own boot entry" ran_other debian debian
	fi
	if [ "$S" = removable ]; then
		boot back
		check "$S-7-vintner-again" "$(vintner_evidence back)" ran_vintner back
	fi
	if [ "$S" = own ] || [ "$S" = secure-boot ]; then # docs/loader-update.md
		check "$S-10-loader-up-to-date" "at shutdown, with the installed package: nothing to do" says back "the boot loader is up to date"
		packages new
		boot update1
		check "$S-11-update-prepared" "at shutdown, with a newer package; this boot: $(get update1 LOADER)" says update1 "the next boot tries it once"
		[ "$S" != own ] || safe_mode on
		boot_until_half_written update2a
		check "$S-12a-power-cut-in-a-write" "the trial boot is switched off while it writes: $(echo "$HALF" | paste -sd' ')" [ -n "$HALF" ]
		cut_power_at loader-copy
		boot update2
		check "$S-12-power-cut" "the trial boot is reset while it replaces the old loader" grep -aq "vintner-testpoint: loader-copy" "$OUT/$S-update2.log.txt"
		cut_power_at
		boot update3
		check "$S-13-update-finished" "next power-on: $(get update3 LOADER)" update_finished
		if [ "$S" = own ]; then
			check "$S-13a-was-safe-mode" "that start did not reach multi-user.target" started_in_safe_mode
			safe_mode off
		fi
		packages hang
		boot update4
		check "$S-14-new-loader-stays" "$(get update4 LOADER), through Boot$(get update4 CURRENT)" \
			new_loader_stays
		BOOT_TIMEOUT=30 boot update5
		check "$S-15-bad-loader-hangs" "the trial of a loader that never returns" trial_hangs
		boot update6
		check "$S-16-old-loader-after-it" "next power-on: $(get update6 LOADER), through Boot$(get update6 CURRENT)" \
			bad_loader_given_up
	fi
	others > "$OUT/$S-end.txt"
	[ "$S" != again ] || sed -i '/\/EFI\/BOOT\//d' "$OUT/$S-end.txt"
	check "$S-9-other-files-unchanged-at-the-end" "after all starts" cmp -s "$OUT/$S-want.txt" "$OUT/$S-end.txt"
	rm -f "$DISK"
done

rm -f "$BASE"
if [ "$FAILS" -ne 0 ]; then
	echo "FAIL: $FAILS row(s) failed, see $RESULTS" >&2
	exit 1
fi
echo "all shared ESP rows passed ($RESULTS)"
