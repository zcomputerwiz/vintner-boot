#!/bin/bash
# Smoke test for recovery/out (run recovery/build.sh first): boots the recovery
# image as a UKI under OVMF and as kernel+initrd under SeaBIOS, with and without
# a root disk, and checks it reports the root mounted read-only, leaves the root
# byte-identical and writes logs to boot storage. Without vintner.root= it takes
# the root from the manifest on boot storage. Then it builds LVM-on-LUKS and
# md RAID1 roots with the recovery shell and checks those the same way, also with
# the passphrase typed on a keyboard with another layout than the US one. No root
# needed.
set -euo pipefail
cd "$(dirname "$0")/../.."

OUT=recovery/out
T=$OUT/smoke
ROOT=$OUT/root
CODE=/usr/share/OVMF/OVMF_CODE_4M.fd
VARS=/usr/share/OVMF/OVMF_VARS_4M.fd
UUID=6f1c7a52-3b0e-4d8f-9a61-2c4e5d7b8a90
export MTOOLS_SKIP_CHECK=1
rm -rf "$T" && mkdir -p "$T/rootfs/etc"
ACCEL=tcg
[ -w /dev/kvm ] && ACCEL=kvm

echo "vintner recovery smoke test root" > "$T/rootfs/etc/hostname"
mkfs.ext4 -q -F -U "$UUID" -d "$T/rootfs" "$T/root.img" 64M
ROOT_SUM=$(sha256sum < "$T/root.img")

gpt_fat() { # image size type-guid: one FAT partition, prints its byte offset
	truncate -s "$2" "$1"
	printf 'label: gpt\ntype=%s\n' "$3" | sfdisk -q --wipe always "$1"
	local off=$(( $(sfdisk -J "$1" | python3 -c 'import json,sys; print(json.load(sys.stdin)["partitiontable"]["partitions"][0]["start"])') * 512 ))
	mformat -i "$1@@$off" -F ::
	echo "$off"
}
BS_OFF=$(gpt_fat "$T/bootstorage.img" 64M BC13C2FF-59E6-4262-A352-B275FD6F7172)
mmd -i "$T/bootstorage.img@@$BS_OFF" ::/vintner

esp_with_uki() { # cmdline: ESP disk whose removable-media loader is a test UKI
	python3 "$ROOT/usr/lib/systemd/ukify" build --linux="$OUT/vmlinuz" --initrd="$OUT/initrd.img" \
		--stub="$ROOT/usr/lib/systemd/boot/efi/linuxx64.efi.stub" --cmdline="$1" \
		--output="$T/test.efi" >/dev/null 2>&1
	local off
	off=$(gpt_fat "$T/esp.img" 64M C12A7328-F81F-11D2-BA4B-00A0C93EC93B)
	mmd -i "$T/esp.img@@$off" ::/EFI ::/EFI/BOOT
	mcopy -i "$T/esp.img@@$off" "$T/test.efi" ::/EFI/BOOT/BOOTX64.EFI
}

run() { # name firmware(uefi|bios) cmdline extra-disks...
	local fw=$2 cmdline=$3 log=$T/$1.log
	shift 3
	local q=(qemu-system-x86_64 -machine "q35,accel=$ACCEL" -m 1024 -nodefaults -display none
		-monitor none -serial "file:$log" -no-reboot)
	if [ "$fw" = uefi ]; then
		esp_with_uki "$cmdline"
		cp "$VARS" "$T/vars.fd" && chmod u+w "$T/vars.fd"
		q+=(-drive "if=pflash,format=raw,unit=0,file=$CODE,readonly=on"
			-drive "if=pflash,format=raw,unit=1,file=$T/vars.fd" -drive "file=$T/esp.img,format=raw,if=virtio")
	else
		q+=(-kernel "$OUT/vmlinuz" -initrd "$OUT/initrd.img" -append "$cmdline")
	fi
	local d
	for d in "$@"; do q+=(-drive "file=$d,format=raw,if=virtio"); done
	timeout 300 "${q[@]}" </dev/null >/dev/null 2>&1 || true
	grep -ao -m1 'VINTNER-RECOVERY-TEST .*' "$log" | tr -d '\r' | sed 's/^VINTNER-RECOVERY-TEST //' || echo "no result"
}

fail=0
check() { # name actual expected-regex
	local r=PASS
	echo "$2" | grep -E "$3" >/dev/null || { r=FAIL; fail=1; }
	printf '%-14s %-4s %s\n' "$1" "$r" "$2"
}
TEST="console=ttyS0 vintner.recovery_test=1"
WITH_ROOT="$TEST vintner.root=UUID=$UUID"

check uefi-no-root "$(run uefi-no-root uefi "$TEST")" '^root=absent '
check uefi-root "$(run uefi-root uefi "$WITH_ROOT" "$T/root.img")" '^root=mounted ro=yes '
check bios-no-root "$(run bios-no-root bios "$TEST")" '^root=absent '
check bios-root "$(run bios-root bios "$WITH_ROOT" "$T/root.img")" '^root=mounted ro=yes '
check bios-logs "$(run bios-logs bios "$WITH_ROOT" "$T/root.img" "$T/bootstorage.img")" 'logs=/dev/vd[a-z][0-9]+:/vintner/recovery-logs/'
check logs-on-disk "$(mdir -b -i "$T/bootstorage.img@@$BS_OFF" ::/vintner/recovery-logs 2>/dev/null | head -1)" 'recovery-logs/'
# Root from the manifest on boot storage, as the UEFI recovery UKIs need: they
# are shared, so their command line names no root.
manifest() { # seq uuid: one manifest copy whose line 2 is the SHA-256 of line 1
	local j="{\"format\":1,\"seq\":$1,\"root\":{\"partuuid\":\"0a1b2c3d-0000-4000-8000-000000000001\",\"uuid\":\"$2\"}}"
	printf '%s\n%s\n' "$j" "$(printf '%s' "$j" | sha256sum | cut -d' ' -f1)"
}
bs_with() { # image manifest-a manifest-b: boot storage holding those two copies
	local off
	off=$(gpt_fat "$1" 64M BC13C2FF-59E6-4262-A352-B275FD6F7172)
	mmd -i "$1@@$off" ::/vintner ::/vintner/state
	printf '%s\n' "$2" > "$T/manifest-a" && mcopy -i "$1@@$off" "$T/manifest-a" ::/vintner/state/manifest-a
	printf '%s\n' "$3" > "$T/manifest-b" && mcopy -i "$1@@$off" "$T/manifest-b" ::/vintner/state/manifest-b
}
OTHER=0e9d8c7b-6a5f-4e3d-8c2b-1a0f9e8d7c6b
# a names the root; b has a higher seq but a broken hash, so a is used.
bs_with "$T/bs-hash.img" "$(manifest 1 "$UUID")" "$(manifest 2 "$OTHER" | sed '2s/^./x/')"
check manifest-root "$(run manifest-root uefi "$TEST" "$T/root.img" "$T/bs-hash.img")" '^root=mounted ro=yes '
# Both valid: the higher seq is used, and the root it names does not exist.
bs_with "$T/bs-seq.img" "$(manifest 1 "$UUID")" "$(manifest 2 "$OTHER")"
check manifest-seq "$(run manifest-seq bios "$TEST" "$T/root.img" "$T/bs-seq.img")" '^root=failed '
check root-unchanged "$(sha256sum < "$T/root.img")" "^${ROOT_SUM%% *}"

# --- LVM on LUKS, and md RAID1 ----------------------------------------------
# The host has no device-mapper, so the recovery shell on ttyS0 builds these
# disks itself. ttyS0 is a pair of FIFOs that this script reads and writes.
serial() { # name cmdline disks...: boots under SeaBIOS in the background
	local name=$1 cmdline=$2 d
	# shellcheck disable=SC2086 # QEMU_EXTRA is several words
	shift 2
	rm -f "$T/$name".{in,out} "$T/$name-keys".{in,out}
	mkfifo "$T/$name.in" "$T/$name.out" "$T/$name-keys.in"
	ln -s /dev/null "$T/$name-keys.out"
	local q=(qemu-system-x86_64 -machine "q35,accel=$ACCEL" -m 1024 -nodefaults -display none -monitor "pipe:$T/$name-keys"
		${QEMU_EXTRA:+$QEMU_EXTRA} -vga std -serial "pipe:$T/$name" -no-reboot -kernel "$OUT/vmlinuz" -initrd "$OUT/initrd.img" -append "$cmdline")
	for d in "$@"; do q+=(-drive "file=$d,format=raw,if=virtio"); done
	timeout 600 "${q[@]}" </dev/null >/dev/null 2>&1 &
	cat "$T/$name.out" > "$T/$name.log" &
}
await() { # name pattern: waits up to 5 minutes for pattern on ttyS0
	for _ in $(seq 600); do
		tr -d '\r' < "$T/$1.log" | grep -a "$2" >/dev/null && return 0
		sleep 0.5
	done
	echo "$1: timed out waiting for '$2'" >&2
	return 1
}
press() { # name key...: QEMU's names of keys, which are those of the US layout
	local name=$1 k
	shift
	for k; do
		echo "sendkey $k" > "$T/$name-keys.in"
		sleep 0.3
	done
}
say() { printf '%s\n' "$2" > "$T/$1.in"; }
result() { tr -d '\r' < "$T/$1.log" | grep -ao -m1 'VINTNER-RECOVERY-TEST .*' | sed 's/^VINTNER-RECOVERY-TEST //' || echo "no result"; }

LVM_UUID=2b7c1e9a-5d34-4f6e-8a21-c0d9e8f7a6b5
MD_UUID=9e8d7c6b-5a49-4382-a1b0-c9d8e7f6a5b4
# Two more passphrases, for the keyboard layouts: "Zy@" and an a with two dots; "a" and the
# Cyrillic letter on the Q key. Octal, because the serial shell is no place for UTF-8.
DE_PW='Zy@\303\244'
RU_PW='a\320\271'
truncate -s 128M "$T/luks.img" "$T/md1.img" "$T/md2.img"
serial provision "console=ttyS0" "$T/luks.img" "$T/md1.img" "$T/md2.img"
await provision 'root: absent'
# The quoted markers keep the echoed command line from matching. The shell runs
# busybox applets before PATH, and busybox has its own mke2fs.
say provision "printf pw | cryptsetup luksFormat -q --pbkdf pbkdf2 --pbkdf-force-iterations 1000 --key-file=- /dev/vda \
&& printf pw > /k && printf '$DE_PW' > /k1 && printf '$RU_PW' > /k2 \
&& for k in /k1 /k2; do cryptsetup luksAddKey -q --pbkdf pbkdf2 --pbkdf-force-iterations 1000 --key-file=/k /dev/vda \$k || break; done \
&& printf pw | cryptsetup open --key-file=- /dev/vda c && lvm pvcreate -q /dev/mapper/c && lvm vgcreate -q vg /dev/mapper/c \
&& lvm lvcreate -q -y -L 32m -n root vg && /usr/sbin/mke2fs -q -t ext4 -U $LVM_UUID /dev/mapper/vg-root \
&& mdadm --create /dev/md0 --run -q --level=1 --raid-devices=2 --metadata=1.2 /dev/vdb /dev/vdc \
&& /usr/sbin/mke2fs -q -t ext4 -U $MD_UUID /dev/md0 && sync && echo 'PROVISION''-OK'; poweroff -f"
await provision 'PROVISION-OK' || true
wait
check provision "$(tr -d '\r' < "$T/provision.log" | grep -ac 'PROVISION-OK')" '^1$'
SUMS=$(cat "$T/luks.img" "$T/md1.img" "$T/md2.img" | sha256sum)

serial lvm-luks "$TEST vintner.root=UUID=$LVM_UUID" "$T/luks.img"
await lvm-luks 'Passphrase for /dev/vda' && say lvm-luks pw
await lvm-luks 'VINTNER-RECOVERY-TEST' || true
wait
check lvm-on-luks "$(result lvm-luks)" '^root=mounted ro=yes '

# The same root, with the passphrase typed on the machine's keyboard. The layout comes
# from boot storage, where the installed system leaves it.
keyboard() { # name keymap cmdline keys...
	local name=$1 keymap=$2 cmdline=$3 off
	shift 3
	bs_with "$T/bs-$name.img" "$(manifest 1 "$LVM_UUID")" "$(manifest 2 "$LVM_UUID")"
	off=$(($(sfdisk -J "$T/bs-$name.img" | python3 -c 'import json,sys; print(json.load(sys.stdin)["partitiontable"]["partitions"][0]["start"])') * 512))
	echo "$keymap" | mcopy -i "$T/bs-$name.img@@$off" - ::/vintner/state/recovery-keymap
	serial "$name" "$TEST $cmdline" "$T/luks.img" "$T/bs-$name.img"
	await "$name" 'Passphrase for /dev/vda' && sleep 1 && press "$name" "$@"
	await "$name" 'VINTNER-RECOVERY-TEST' || true
	wait
}
GERMAN=(shift-y z alt_r-q apostrophe ret) # what a German types for Zy@ and the a with dots
keyboard keymap-de de "" "${GERMAN[@]}"
check keymap-de "$(result keymap-de)" '^root=mounted ro=yes '
# The command line comes first; a layout that is not there leaves the US one.
keyboard keymap-unknown de vintner.keymap=zz "${GERMAN[@]}"
check keymap-unknown "$(result keymap-unknown) $(tr -d '\r' < "$T/keymap-unknown.log" | grep -ao -m1 'keyboard: no layout zz here')" '^root=failed .*no layout zz here$'
# Starts with US letters, and Alt+Shift switches. On a USB keyboard, for a change.
QEMU_EXTRA="-device qemu-xhci -device usb-kbd" keyboard keymap-ru us,ru "" a alt-shift q ret
check keymap-ru "$(result keymap-ru)" '^root=mounted ro=yes '

# Another disk is there at once, and the installed system's disks come later: boot storage
# 3 s after the recovery has seen the first disk, and the root 3 s after that.
bs_with "$T/bs-late.img" "$(manifest 1 "$UUID")" "$(manifest 2 "$UUID")"
truncate -s 64M "$T/other-disk.img"
QEMU_EXTRA="-device virtio-scsi-pci -drive if=none,id=bs,format=raw,file=$T/bs-late.img -drive if=none,id=root,format=raw,file=$T/root.img" \
	serial late-disks "$TEST" "$T/other-disk.img"
await late-disks '^vintner recovery '
for d in bs root; do
	sleep 3
	# Opened for both ways, so that this does not wait for a machine that is off already.
	echo "device_add scsi-hd,drive=$d" 1<> "$T/late-disks-keys.in"
done
await late-disks 'VINTNER-RECOVERY-TEST' || true
wait
check late-disks "$(result late-disks)" '^root=mounted ro=yes .*logs=/dev/sd'

serial md "$TEST vintner.root=UUID=$MD_UUID" "$T/md1.img" "$T/md2.img"
await md 'VINTNER-RECOVERY-TEST' || true
wait
check md-raid1 "$(result md)" '^root=mounted ro=yes '
check layers-unchanged "$(cat "$T/luks.img" "$T/md1.img" "$T/md2.img" | sha256sum)" "^${SUMS%% *}"
exit $fail
