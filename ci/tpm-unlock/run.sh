#!/bin/bash
# SPDX-License-Identifier: GPL-2.0-or-later
#
# Which boots of the profiles layout (ADR-0004) would a TPM policy unlock a LUKS disk for?
# Debian 13's own systemd-boot, stub, ukify, systemd-cryptenroll and cryptsetup, OVMF with
# Secure Boot, and an emulated TPM 2.0. vintner has no TPM auto-unlock (a v1 non-goal);
# this only measures what a policy sees. No root. See README.md for the rows.
# Usage: ci/tpm-unlock/run.sh   (writes ci/out/tpm-unlock/results.tsv)
set -euo pipefail
cd "$(dirname "$0")/../.."

# Removals use fixed paths below the repository, never a variable.
rm -rf ci/out/tpm-unlock/root ci/out/tpm-unlock/sys ci/out/tpm-unlock/logs
OUT=$PWD/ci/out/tpm-unlock
ROOT=$OUT/root # loader, stub, ukify, kernel
SYS=$OUT/sys   # what goes into the test initramfs
MIRROR=https://deb.debian.org/debian
CODE=/usr/share/OVMF/OVMF_CODE_4M.secboot.fd
VARS=/usr/share/OVMF/OVMF_VARS_4M.fd
LOADER_GUID=4a67b082-0a4c-41cf-b6c7-440b29bb8c4f
export MTOOLS_SKIP_CHECK=1
mkdir -p "$OUT/debs" "$OUT/logs" "$ROOT" "$SYS"/{usr/lib,usr/lib64,usr/bin,usr/sbin,proc,sys,dev,run/systemd,tmp,etc}
: > "$OUT/versions.txt"
RES=$OUT/results.tsv
: > "$RES"

# --- Debian trixie packages, unpacked without apt or root -------------------
[ -s "$OUT/Packages" ] || curl -sSfL "$MIRROR/dists/trixie/main/binary-amd64/Packages.xz" | xz -dc > "$OUT/Packages"
field() { # package field
	awk -v p="$1" -v f="$2:" '$1=="Package:"{cur=$2} cur==p && $1==f{sub(/^[^ ]+ /,""); print; exit}' "$OUT/Packages"
}
fetch() { # directory package...
	local d=$1 p fn
	shift
	for p; do
		fn=$(field "$p" Filename)
		[ -n "$fn" ] || { echo "no $p in trixie" >&2; exit 1; }
		[ -f "$OUT/debs/${fn##*/}" ] || { curl -sSfL "$MIRROR/$fn" -o "$OUT/debs/part" && mv "$OUT/debs/part" "$OUT/debs/${fn##*/}"; }
		dpkg-deb --fsys-tarfile "$OUT/debs/${fn##*/}" | tar -x --keep-directory-symlink --no-same-owner -C "$d"
		echo "$p $(field "$p" Version)" >> "$OUT/versions.txt"
	done
}
for l in bin sbin lib lib64; do ln -s "usr/$l" "$SYS/$l"; done
kernel_pkg=$(field linux-image-amd64 Depends | sed 's/ .*//; s/,$//')
fetch "$ROOT" systemd-boot-efi systemd-ukify "$kernel_pkg"
fetch "$SYS" busybox-static systemd systemd-cryptsetup cryptsetup-bin libsystemd-shared libcryptsetup12 libc6 libssl3t64 \
	libtss2-esys-3.0.2-0t64 libtss2-mu-4.0.1-0t64 libtss2-rc0t64 libtss2-sys1t64 libtss2-tctildr0t64 libtss2-tcti-device0t64 \
	libacl1 libblkid1 libcap2 libcrypt1 libmount1 libpam0g libseccomp2 libselinux1 zlib1g libzstd1 libaudit1 \
	libpcre2-8-0 libcap-ng0 libpopt0 libuuid1 libdevmapper1.02.1 libjson-c5 libudev1 libgcc-s1
KERNEL=$(ls "$ROOT"/boot/vmlinuz-*)
KVER=${KERNEL##*/vmlinuz-}
STUB=$ROOT/usr/lib/systemd/boot/efi/linuxx64.efi.stub
UKIFY=$ROOT/usr/bin/ukify
[ -e "$UKIFY" ] || UKIFY=$ROOT/usr/lib/systemd/ukify

# systemd-measure signs the PCR 11 values for ukify; it runs with trixie's own libraries, whatever the host has.
mkdir -p "$OUT/tools"
L=$SYS/usr/lib/x86_64-linux-gnu
cat > "$OUT/tools/systemd-measure" <<EOF
#!/bin/sh
exec "$L/ld-linux-x86-64.so.2" --library-path "$L:$L/systemd" "$SYS/usr/lib/systemd/systemd-measure" "\$@"
EOF
chmod +x "$OUT/tools/systemd-measure"

# --- the initramfs: the same bytes in every image, so only the image and the boot differ -------
# What a boot does comes from /dev/vdb, which is not measured.
MODBASE=$ROOT
[ -d "$ROOT/lib/modules" ] || MODBASE=$ROOT/usr
depmod -b "$MODBASE" "$KVER"
D=$SYS/usr/lib/modules/$KVER
mkdir -p "$D"
cp "$MODBASE/lib/modules/$KVER"/modules.{order,builtin,builtin.modinfo} "$D/"
MODS="efivarfs virtio_pci virtio_blk dm-crypt xts algif_skcipher aesni-intel"
for m in $(for x in $MODS; do modprobe -d "$MODBASE" -S "$KVER" --show-depends "$x" 2>/dev/null || true; done | awk '$1=="insmod"{print $2}' | sort -u); do
	case $m in *.xz) xz -dc "$m" > "$D/$(basename "$m" .xz)" ;; *) cp "$m" "$D/" ;; esac
done
depmod -b "$SYS" "$KVER"
{ cat <<INIT1; cat <<'INIT2'; } > "$SYS/init"
#!/usr/bin/busybox sh
MODS="$MODS"
INIT1
/usr/bin/busybox --install -s /usr/bin
export PATH=/usr/bin:/usr/sbin
mount -t proc proc /proc
mount -t devtmpfs dev /dev
mount -t sysfs sys /sys
exec > /dev/ttyS0 2>&1
for m in $MODS; do modprobe $m 2>/dev/null; done
mount -t efivarfs efivarfs /sys/firmware/efi/efivars
ID=$(sed -n 's/.*vintner.test_id=\([^ ]*\).*/\1/p' /proc/cmdline)
echo "VINTNER-TEST-BOOTED id=$ID"
cp /.extra/tpm2-pcr-signature.json /run/systemd/ 2>/dev/null
i=0; while [ ! -b /dev/vde ] && [ $i -lt 50 ]; do sleep 0.2; i=$((i + 1)); done
POLICIES="vdc:11 vdd:11+12 vde:7+11+12"
phase() { /usr/lib/systemd/systemd-pcrextend "$1"; }
pcrs() { for n in 7 11 12; do echo "PCR$n=$(cat /sys/class/tpm/tpm0/pcr-sha256/$n)"; done; }
try() { # label device how cryptsetup-arguments...
	l=$1 d=$2 how=$3; shift 3
	if cryptsetup open "$@" /dev/$d t && [ "$(dd if=/dev/mapper/t bs=6 count=1 2>/dev/null)" = SECRET ]; then r=unlocked; else r=refused; fi
	[ ! -e /dev/mapper/t ] || cryptsetup close t
	echo "RESULT $l $how $r"
}
unlock() { # when: the TPM alone, then the passphrase, for each policy
	pcrs
	for p in $POLICIES; do
		try "$1 ${p#*:}" ${p%%:*} tpm --token-only --token-type systemd-tpm2
		try "$1 ${p#*:}" ${p%%:*} passphrase --disable-external-tokens --key-file /tmp/pw
	done
}
extend() { # sha256: TPM2_PCR_Extend of PCR 11, as any program that talks to the TPM can send it
	printf "$(echo "80020000004100000182""0000000b""00000009""40000009""0000""00""0000""00000001""000b""$1" | sed 's/../\\x&/g')" > /dev/tpmrm0
}
printf 'correct horse' > /tmp/pw
dd if=/dev/vdb bs=4096 count=16 2>/dev/null | tr -d '\000' > /tmp/job
. /tmp/job
echo JOB-DONE
poweroff -f
INIT2
chmod +x "$SYS/init"
(cd "$SYS" && find . -path ./usr/share -prune -o -path ./usr/lib/udev -prune -o -print | cpio -o -H newc --owner=0:0 --quiet | gzip -6) > "$OUT/initrd.img"

# --- keys and images ----------------------------------------------------------
K=$OUT/keys
mkdir -p "$K"
for n in pcr foreign; do
	openssl genrsa -out "$K/$n.key" 2048 2>/dev/null
	openssl rsa -in "$K/$n.key" -pubout -out "$K/$n.pub" 2>/dev/null
done
openssl req -new -x509 -newkey rsa:2048 -sha256 -days 30 -nodes -subj "/CN=vintner tpm-unlock test key" \
	-keyout "$K/sb.key" -out "$K/sb.crt" 2>/dev/null
G=bbbbbbbb-cccc-dddd-eeee-ffffffffffff
virt-fw-vars -i "$VARS" -o "$K/vars.fd" --set-pk "$G" "$K/sb.crt" --add-kek "$G" "$K/sb.crt" \
	--add-db "$G" "$K/sb.crt" --secure-boot >/dev/null
sign() { sbsign --key "$K/sb.key" --cert "$K/sb.crt" --output "$2" "$1" >/dev/null 2>&1; }
SDBOOT=$OUT/systemd-bootx64.efi
sign "$ROOT/usr/lib/systemd/boot/efi/systemd-bootx64.efi" "$SDBOOT"
CMD() { echo "console=ttyS0 panic=-1 vintner.test_id=$1"; }
uki() { # name image-id version pcr-key|- [safe]: signed for Secure Boot, and with a key also for PCR 11
	local pcr=() join=()
	[ "$4" = - ] || pcr=(--tools="$OUT/tools" --pcr-private-key="$K/$4.key" --pcr-public-key="$K/$4.pub" --phases=enter-initrd --pcr-banks=sha256)
	printf 'ID=debian\nIMAGE_ID=%s\nIMAGE_VERSION=%s\nPRETTY_NAME="%s"\n' "$2" "$3" "$1" > "$OUT/osrel"
	if [ "${5:-}" = safe ]; then
		printf 'ID=safe\nTITLE=Safe Mode\n' > "$OUT/profile-safe"
		python3 "$UKIFY" build --cmdline="$(CMD "$1-safe")" --profile="@$OUT/profile-safe" --output="$OUT/profile.efi" >/dev/null
		join=(--join-profile="$OUT/profile.efi")
	fi
	python3 "$UKIFY" build --linux="$KERNEL" --initrd="$OUT/initrd.img" --stub="$STUB" --os-release="@$OUT/osrel" \
		--cmdline="$(CMD "$1")" "${pcr[@]}" "${join[@]}" --output="$OUT/unsigned.efi" >/dev/null 2>"$OUT/logs/ukify.log" || { cat "$OUT/logs/ukify.log" >&2; exit 1; }
	sign "$OUT/unsigned.efi" "$OUT/uki-$1.efi"
}
uki os-1 vintner-os 1 pcr safe
uki os-2 vintner-os 2 pcr safe
uki os-3 vintner-os 3 foreign safe
uki ra vintner-recovery-a 20261015 -
python3 - "$OUT/uki-os-2.efi" "$OUT" <<'EOF'
# From os-2 as it lies on the disk, readable by anyone: the PCR 11 signature of its ordinary
# profile, and the digests its stub extends PCR 11 with, then the initrd phase.
import hashlib, sys
import pefile
pe, out = pefile.PE(sys.argv[1]), sys.argv[2]
order = [".linux", ".osrel", ".cmdline", ".initrd", ".ucode", ".splash", ".dtb", ".uname", ".sbat", ".pcrpkey", ".profile"]
base, n = {}, 0
for s in pe.sections:
    name = s.Name.rstrip(b"\0").decode()
    n += name == ".profile"
    if n <= 1:
        base[name] = s.get_data()[:s.Misc_VirtualSize]
open(out + "/os-2.pcrsig", "wb").write(base[".pcrsig"])
d = [hashlib.sha256(x).hexdigest() for k in order if k in base for x in (k.encode() + b"\0", base[k])]
open(out + "/os-2.digests", "w").write(" ".join(d + [hashlib.sha256(b"enter-initrd").hexdigest()]))
EOF

# --- disks, firmware variables, one boot -------------------------------------------
IMG=$OUT/disk.img
conf() { # file name, generation, [options]
	printf 'title Test OS %s\nsort-key vintner-os\nversion %s\nefi /EFI/vintner/vintner-os-%s.efi\n' "$2" "$2" "$2" > "$OUT/conf.tmp"
	[ -z "${3:-}" ] || printf 'options %s\n' "$3" >> "$OUT/conf.tmp"
	mcopy -o -i "$XBL" "$OUT/conf.tmp" "::/loader/entries/$1"
}
new_disk() { # generation...: an image, its ordinary entry and its Safe Mode entry each; and recovery A
	local g
	truncate -s 0 "$IMG" && truncate -s 900M "$IMG"
	printf 'label: gpt\nstart=1MiB, size=64MiB, type=C12A7328-F81F-11D2-BA4B-00A0C93EC93B\nstart=65MiB, type=BC13C2FF-59E6-4262-A352-B275FD6F7172\n' | sfdisk -q "$IMG"
	ESP="$IMG@@1M"
	XBL="$IMG@@65M"
	mformat -i "$ESP" -F -v ESP ::
	mformat -i "$XBL" -F -v XBOOTLDR ::
	mmd -i "$ESP" ::/EFI ::/EFI/BOOT ::/loader
	mmd -i "$XBL" ::/EFI ::/EFI/Linux ::/EFI/vintner ::/loader ::/loader/entries
	mcopy -i "$ESP" "$SDBOOT" ::/EFI/BOOT/BOOTX64.EFI
	mcopy -i "$ESP" firmware/uefi/loader.conf ::/loader/loader.conf
	for g; do
		mcopy -i "$XBL" "$OUT/uki-os-$g.efi" "::/EFI/vintner/vintner-os-$g.efi"
		conf "vintner-os-$g+3.conf" "$g"
		conf "vintner_variant-os-$g-safe.conf" "$g" "@1"
	done
	mcopy -i "$XBL" "$OUT/uki-ra.efi" ::/EFI/Linux/vintner-recovery-a+3.efi
}
new_vars() { # sb|nosb [one-shot entry]
	if [ "$1" = sb ]; then cp "$K/vars.fd" "$OUT/vars.fd"; else cp "$VARS" "$OUT/vars.fd"; fi
	chmod u+w "$OUT/vars.fd"
	[ -n "${2:-}" ] || return 0
	python3 -c 'import json,sys; print(json.dumps({"version": 2, "variables": [{"name": "LoaderEntryOneShot", "guid": sys.argv[1], "attr": 7, "data": (sys.argv[2] + "\0").encode("utf-16-le").hex()}]}))' \
		"$LOADER_GUID" "$2" > "$OUT/vars.json"
	virt-fw-vars -i "$OUT/vars.fd" -o "$OUT/vars.fd" --set-json "$OUT/vars.json" >/dev/null
}
ACCEL=tcg
[ -w /dev/kvm ] && ACCEL=kvm
rm -rf /tmp/vintner-tpm-unlock # swtpm wants a short socket path
TPMDIR=/tmp/vintner-tpm-unlock
trap 'rm -rf /tmp/vintner-tpm-unlock' EXIT
LUKS="$OUT/luks-11.img $OUT/luks-11-12.img $OUT/luks-7-11-12.img"
boot() { # scenario tpm-state job [qemu arguments]
	local log=$OUT/logs/$1.log state=$TPMDIR/$2 job=$3 name=$1 d drives=()
	shift 3
	printf '%s\n' "$job" > "$OUT/job.img" && truncate -s 64K "$OUT/job.img"
	mkdir -p "$state"
	swtpm socket --tpm2 --tpmstate "dir=$state" --ctrl "type=unixio,path=$TPMDIR/sock" --terminate --daemon >/dev/null
	for d in $LUKS; do drives+=(-drive "file=$d,format=raw,if=virtio"); done
	timeout 300 qemu-system-x86_64 -machine "q35,accel=$ACCEL,smm=on" -cpu max -m 1024 -nodefaults -display none \
		-monitor none -serial "file:$log" -no-reboot -global driver=cfi.pflash01,property=secure,value=on \
		-chardev "socket,id=tpmc,path=$TPMDIR/sock" -tpmdev emulator,id=tpm0,chardev=tpmc -device tpm-crb,tpmdev=tpm0 \
		-drive "if=pflash,format=raw,unit=0,file=$CODE,readonly=on" \
		-drive "if=pflash,format=raw,unit=1,file=$OUT/vars.fd" \
		-drive "file=$IMG,format=raw,if=virtio" -drive "file=$OUT/job.img,format=raw,if=virtio" "${drives[@]}" "$@" \
		</dev/null >/dev/null 2>"$OUT/logs/$name-qemu.log" || true
}

fail=0
row() { # name evidence ok|bad
	local r=PASS
	[ "$3" = ok ] || { r=FAIL; fail=1; }
	printf '%s\t%s\t%s\n' "$1" "$2" "$r" | tee -a "$RES"
}
check() { # scenario when booted-id want-11 want-11+12 want-7+11+12: the passphrase must work every time
	local log=$OUT/logs/$1.log id got want ok=ok p
	id=$(tr -d '\r' < "$log" | grep -ao -m1 'VINTNER-TEST-BOOTED id=[A-Za-z0-9-]*' | sed 's/.*id=//' || true)
	got="booted=${id:-NONE}" want="booted=$3"
	for p in "11 $4" "11+12 $5" "7+11+12 $6"; do
		got="$got ${p% *}:$(tr -d '\r' < "$log" | sed -n "s/^RESULT $2 ${p% *} tpm //p" | head -n 1)"
		want="$want ${p% *}:${p#* }"
		[ "$(tr -d '\r' < "$log" | sed -n "s/^RESULT $2 ${p% *} passphrase //p" | head -n 1)" = unlocked ] || { got="$got(passphrase fails)"; ok=bad; }
	done
	[ "$got" = "$want" ] || ok=bad
	row "$1-$2" "$got" "$ok"
}
U=unlocked R=refused
OSSIG="cat > /run/systemd/tpm2-pcr-signature.json <<'SIG'
$(cat "$OUT/os-2.pcrsig")
SIG"

# --- the enrolment, once, in an ordinary boot of generation 1 --------------------
for d in $LUKS; do truncate -s 0 "$d" && truncate -s 32M "$d"; done
new_disk 1; new_vars sb
boot U1-enrol tpm "phase enter-initrd
cat > /tmp/pub <<'PUB'
$(cat "$K/pcr.pub")
PUB
for p in \$POLICIES; do
	d=/dev/\${p%%:*} pcrs=
	case \${p#*:} in 11+12) pcrs=12 ;; 7+11+12) pcrs=7+12 ;; esac
	cryptsetup luksFormat -q --type luks2 --pbkdf pbkdf2 --pbkdf-force-iterations 1000 --key-file /tmp/pw \$d &&
	cryptsetup open --key-file /tmp/pw \$d t && printf SECRET | dd of=/dev/mapper/t conv=fsync 2>/dev/null && cryptsetup close t &&
	systemd-cryptenroll --unlock-key-file=/tmp/pw --tpm2-device=/dev/tpmrm0 --tpm2-pcrs=\"\$pcrs\" \
		--tpm2-public-key=/tmp/pub --tpm2-public-key-pcrs=11 \$d || echo ENROL-FAILED
done
unlock enrolled"
check U1-enrol enrolled os-1 $U $U $U

# --- boots that should unlock ------------------------------------------------------
new_disk 1; new_vars sb
boot U2-ordinary tpm "phase enter-initrd; unlock initrd; phase leave-initrd; unlock after-initrd"
check U2-ordinary initrd os-1 $U $U $U
check U2-ordinary after-initrd os-1 $R $R $R
new_disk 1 2; new_vars sb
boot U3-updated tpm "phase enter-initrd; unlock initrd"
check U3-updated initrd os-2 $U $U $U

# --- boots a policy should refuse -----------------------------------------------------
new_disk 1 2; new_vars sb 'vintner_variant-os-2-safe*'
boot U4-safe-mode tpm "phase enter-initrd; unlock initrd"
check U4-safe-mode initrd os-2-safe $U $R $R
new_disk; new_vars sb
boot U5-recovery tpm "$OSSIG
phase enter-initrd; unlock initrd"
check U5-recovery initrd ra $R $R $R
new_disk 3; new_vars sb
boot U6-foreign-pcr-key tpm "phase enter-initrd; unlock own-signature
$OSSIG
unlock os-2-signature"
check U6-foreign-pcr-key own-signature os-3 $R $R $R
check U6-foreign-pcr-key os-2-signature os-3 $R $R $R
new_disk 2; new_vars sb
boot U7-other-tpm other "phase enter-initrd; unlock initrd"
check U7-other-tpm initrd os-2 $R $R $R

# --- an edited .conf: 'options' with a command line instead of a profile number ---------
new_disk 2; conf vintner-os-2+3.conf 2 "$(CMD edited)"; new_vars sb
boot U8-edited-options-secure-boot tpm "phase enter-initrd; unlock initrd"
# The stub ignores the command line, but systemd-boot has already measured it into PCR 12.
check U8-edited-options-secure-boot initrd os-2 $U $R $R
new_disk 2; conf vintner-os-2+3.conf 2 "$(CMD edited)"; new_vars nosb
boot U9-edited-options-no-secure-boot tpm "phase enter-initrd; unlock initrd"
check U9-edited-options-no-secure-boot initrd edited $U $R $R

# --- someone else's system, Secure Boot off, that extends PCR 11 as os-2's stub would -----
new_disk; new_vars nosb
boot U10-forged-pcr11 tpm "$OSSIG
unlock before
for d in $(cat "$OUT/os-2.digests"); do extend \$d; done
unlock forged" -kernel "$KERNEL" -initrd "$OUT/initrd.img" -append "$(CMD attacker)"
check U10-forged-pcr11 before attacker $R $R $R
check U10-forged-pcr11 forged attacker $U $U $R

echo "trixie packages:"; cat "$OUT/versions.txt"
exit $fail
