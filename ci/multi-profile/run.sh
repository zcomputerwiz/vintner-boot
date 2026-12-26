#!/bin/bash
# SPIKE (WO-0010 follow-up, multi-profile UKI). Proves on Debian 13's own
# systemd-boot and stub whether one uncounted multi-profile UKI per generation,
# with the boot counter on a Type #1 entry (.conf), keeps the vintner selection
# policy and keeps a variant boot from spending a try (D-D). Same tools and
# harness as ci/selection-policy/run.sh. No root.
set -euo pipefail
cd "$(dirname "$0")/../.."

OUT=ci/out/multi-profile
ROOT=$OUT/root
MIRROR=https://deb.debian.org/debian
CODE=/usr/share/OVMF/OVMF_CODE_4M.fd
VARS=/usr/share/OVMF/OVMF_VARS_4M.fd
LOADER_GUID=4a67b082-0a4c-41cf-b6c7-440b29bb8c4f
export MTOOLS_SKIP_CHECK=1
mkdir -p "$OUT/debs" "$ROOT"
: > "$OUT/versions.txt"
# --- Debian trixie packages, unpacked without apt or root -------------------
[ -s "$OUT/Packages" ] || sh recovery/fetch.sh -x "$MIRROR/dists/trixie/main/binary-amd64/Packages.xz" "$OUT/Packages"
field() { # package field
	awk -v p="$1" -v f="$2:" '$1=="Package:"{cur=$2} cur==p && $1==f{sub(/^[^ ]+ /,""); print; exit}' "$OUT/Packages"
}
fetch() {
	local fn
	fn=$(field "$1" Filename)
	[ -n "$fn" ] || { echo "no $1 in trixie" >&2; exit 1; }
	sh recovery/fetch.sh -s "$(field "$1" SHA256)" "$MIRROR/$fn" "$OUT/debs/${fn##*/}"
	dpkg-deb -x "$OUT/debs/${fn##*/}" "$ROOT"
	echo "$1 $(field "$1" Version)" >> "$OUT/versions.txt"
}
kernel_pkg=$(field linux-image-amd64 Depends | sed 's/ .*//; s/,$//')
for p in systemd-boot-efi systemd-ukify busybox-static "$kernel_pkg"; do fetch "$p"; done
KERNEL=$(ls "$ROOT"/boot/vmlinuz-*)
STUB=$ROOT/usr/lib/systemd/boot/efi/linuxx64.efi.stub
SDBOOT=$ROOT/usr/lib/systemd/boot/efi/systemd-bootx64.efi
first() { local f; for f; do [ -e "$f" ] && { echo "$f"; return; }; done; return 1; }
UKIFY=$(first "$ROOT"/usr/lib/systemd/ukify "$ROOT"/usr/bin/ukify)
BUSYBOX=$(first "$ROOT"/usr/bin/busybox "$ROOT"/bin/busybox)

# --- test initramfs: print the test id and what the loader and stub told it ---
rm -rf "$OUT/initrd" && mkdir -p "$OUT/initrd"/{bin,proc,dev,sys}
cp "$BUSYBOX" "$OUT/initrd/bin/busybox"
cat > "$OUT/initrd/init" <<'INIT'
#!/bin/busybox sh
/bin/busybox mount -t proc proc /proc
/bin/busybox mount -t devtmpfs dev /dev
/bin/busybox mount -t sysfs sys /sys
/bin/busybox mount -t efivarfs efivarfs /sys/firmware/efi/efivars 2>/dev/null
arg() { /bin/busybox sed -n "s/.*vintner.$1=\([^ ]*\).*/\1/p" /proc/cmdline; }
echo "VINTNER-TEST-BOOTED id=$(arg test_id)" > /dev/ttyS0
for v in /sys/firmware/efi/efivars/LoaderBootCountPath-* /sys/firmware/efi/efivars/LoaderEntrySelected-* /sys/firmware/efi/efivars/StubProfile-*; do
	[ -e "$v" ] && echo "EFIVAR $(/bin/busybox basename "$v" | /bin/busybox sed 's/-.*//')=$(/bin/busybox tail -c +5 "$v" | /bin/busybox tr -d '\000')" > /dev/ttyS0
done
for n in 4 11 12; do
	f=/sys/class/tpm/tpm0/pcr-sha256/$n
	[ -e "$f" ] && echo "PCR$n=$(/bin/busybox cat "$f")" > /dev/ttyS0
done
if [ "$(arg test_action)" = reboot ]; then /bin/busybox reboot -f; fi
/bin/busybox poweroff -f
INIT
chmod +x "$OUT/initrd/init"
(cd "$OUT/initrd" && find . | cpio -o -H newc --owner=0:0 --quiet | gzip -9) > "$OUT/initrd.img"

# --- UKIs ---------------------------------------------------------------------
# A multi-profile UKI: profile 0 is the ordinary boot (no ID), profile 1 is the
# variant "safe", which only overrides .cmdline and shares kernel and initrd.
CMD() { echo "console=ttyS0 panic=-1 vintner.test_id=$1 vintner.test_action=$2"; }
mp() { # name test_id action [first-profile-id]  -> uki-<name>.efi with profiles 0 and 1
	local n=$1 osrel=$OUT/osrel-$1
	printf 'ID=debian\nIMAGE_ID=vintner-os\nIMAGE_VERSION=%s\nPRETTY_NAME="Test OS %s"\n' "$n" "$n" > "$osrel"
	printf 'ID=safe\nTITLE=Safe Mode\n' > "$OUT/profile-safe"
	python3 "$UKIFY" build --cmdline="$(CMD "$2-safe" poweroff)" --profile="@$OUT/profile-safe" --output="$OUT/profile-$n.efi" >/dev/null
	python3 "$UKIFY" build --linux="$KERNEL" --initrd="$OUT/initrd.img" --stub="$STUB" --os-release="@$osrel" \
		--cmdline="$(CMD "$2" "$3")" --join-profile="$OUT/profile-$n.efi" --output="$OUT/uki-$n.efi" >/dev/null
}
single() { # a plain UKI as today's recovery images
	local osrel=$OUT/osrel-$1
	printf 'ID=debian\nIMAGE_ID=%s\nIMAGE_VERSION=%s\nPRETTY_NAME="%s"\n' "$4" "$5" "$1" > "$osrel"
	python3 "$UKIFY" build --linux="$KERNEL" --initrd="$OUT/initrd.img" --stub="$STUB" --os-release="@$osrel" \
		--output="$OUT/uki-$1.efi" --cmdline="$(CMD "$2" "$3")" >/dev/null
}
mp 1 os-1 poweroff
mp 1fail os-1 reboot
mp 2 os-2 poweroff
mp 2fail os-2 reboot
single ra ra poweroff vintner-recovery-a 20261015
single rb rb poweroff vintner-recovery-b 20261015

# --- disk ---------------------------------------------------------------------
IMG=$OUT/disk.img
conf() { # file-name-on-disk, title, version, efi, [options]
	printf 'title %s\nsort-key vintner-os\nversion %s\nefi %s\n' "$2" "$3" "$4" > "$OUT/conf.tmp"
	[ -z "${5:-}" ] || printf 'options %s\n' "$5" >> "$OUT/conf.tmp"
	mcopy -o -i "$XBL" "$OUT/conf.tmp" "::/loader/entries/$1"
}
new_disk() {
	rm -f "$IMG" && truncate -s 400M "$IMG"
	printf 'label: gpt\nsize=64MiB, type=C12A7328-F81F-11D2-BA4B-00A0C93EC93B\ntype=BC13C2FF-59E6-4262-A352-B275FD6F7172\n' | sfdisk -q "$IMG"
	ESP="$IMG@@$(( $(sfdisk -J "$IMG" | python3 -c 'import json,sys; print(json.load(sys.stdin)["partitiontable"]["partitions"][0]["start"])') * 512 ))"
	XBL="$IMG@@$(( $(sfdisk -J "$IMG" | python3 -c 'import json,sys; print(json.load(sys.stdin)["partitiontable"]["partitions"][1]["start"])') * 512 ))"
	mformat -i "$ESP" -F -v ESP ::
	mformat -i "$XBL" -F -v XBOOTLDR ::
	mmd -i "$ESP" ::/EFI ::/EFI/BOOT ::/EFI/vintner ::/loader
	mmd -i "$XBL" ::/EFI ::/EFI/Linux ::/EFI/vintner ::/loader ::/loader/entries
	mcopy -i "$ESP" "$SDBOOT" ::/EFI/BOOT/BOOTX64.EFI
	mcopy -i "$ESP" "$SDBOOT" ::/EFI/vintner/systemd-bootx64.efi
	mcopy -i "$ESP" firmware/uefi/loader.conf ::/loader/loader.conf
}
put_uki() { mcopy -i "$XBL" "$OUT/uki-$1.efi" "::/EFI/vintner/$2"; }       # uncounted multi-profile UKI
put_rec() { mcopy -i "$XBL" "$OUT/uki-$1.efi" "::/EFI/Linux/$2"; }         # counted recovery UKI, as today
listing() { { mdir -b -i "$XBL" ::/loader/entries; mdir -b -i "$XBL" ::/EFI/Linux; mdir -b -i "$XBL" ::/EFI/vintner; } 2>/dev/null | sed 's|.*/||' | sort | tr '\n' ' '; }
gen() { # generation, conf name (with counter), uki source name
	put_uki "$3" "vintner-os-$1.efi"
	conf "$2" "Test OS $1" "$1" "/EFI/vintner/vintner-os-$1.efi"
}
var() { # generation: the uncounted variant entry, same UKI, profile 1
	conf "vintner_variant-os-$1-safe.conf" "Test OS $1: Safe Mode" "$1~safe" "/EFI/vintner/vintner-os-$1.efi" "@1"
}
recovery() { put_rec ra vintner-recovery-a+3.efi; put_rec rb vintner-recovery-b.efi; }
new_vars() { # [name value]...: LoaderInfo string variables (UTF-16LE, NUL-terminated)
	cp "$VARS" "$OUT/vars.fd" && chmod u+w "$OUT/vars.fd"
	[ $# -gt 0 ] || return 0
	python3 - "$LOADER_GUID" "$@" > "$OUT/vars.json" <<'EOF'
import json, sys
guid, kv = sys.argv[1], sys.argv[2:]
print(json.dumps({"version": 2, "variables": [
    {"name": kv[i], "guid": guid, "attr": 7, "data": (kv[i + 1] + "\0").encode("utf-16-le").hex()}
    for i in range(0, len(kv), 2)]}))
EOF
	virt-fw-vars -i "$OUT/vars.fd" -o "$OUT/vars.fd" --set-json "$OUT/vars.json" >/dev/null
}

ACCEL=tcg
[ -w /dev/kvm ] && ACCEL=kvm
BOOT_TIMEOUT=300
QEMU_SB=()
boot() { # one boot; prints the test id that booted, or NONE. With QMP=1, QMP commands come from stdin.
	local log=$OUT/$SCEN-boot$1.log in=/dev/null qmp=() tpm=()
	if [ "${TPM:-}" = 1 ]; then # an emulated TPM 2.0 with fresh state; it ends with QEMU's connection
		rm -rf "$TPMDIR/state" "$TPMDIR/sock" && mkdir -p "$TPMDIR/state"
		swtpm socket --tpm2 --tpmstate "dir=$TPMDIR/state" --ctrl "type=unixio,path=$TPMDIR/sock" --terminate --daemon >/dev/null
		tpm=(-chardev "socket,id=tpmc,path=$TPMDIR/sock" -tpmdev "emulator,id=tpm0,chardev=tpmc" -device "tpm-crb,tpmdev=tpm0")
	fi
	[ "${QMP:-}" = 1 ] && in=/dev/stdin qmp=(-qmp stdio)
	timeout "$BOOT_TIMEOUT" qemu-system-x86_64 -machine "q35,accel=$ACCEL,smm=on" -m 512 -nodefaults -display none \
		-monitor none -serial "file:$log" -no-reboot "${QEMU_SB[@]}" "${qmp[@]}" "${tpm[@]}" \
		-drive "if=pflash,format=raw,unit=0,file=$CODE,readonly=on" \
		-drive "if=pflash,format=raw,unit=1,file=$OUT/vars.fd" \
		-drive "file=$IMG,format=raw,if=virtio" <"$in" >/dev/null 2>&1 || true
	grep -ao -m1 'VINTNER-TEST-BOOTED id=[A-Za-z0-9-]*' "$log" | sed 's/.*id=//' || echo NONE
}

fail=0
SUMMARY=$OUT/summary.tsv
printf 'scenario\tbooted\tentries and files afterwards\tresult\n' > "$SUMMARY"
scenario() { # name expected-ids(space separated) [OBSERVE]
	SCEN=$1
	local got="" i=1
	for _ in $2; do got="$got $(boot $i)"; i=$((i + 1)); done
	got=${got# }
	local result=PASS
	if [ "${3:-}" = OBSERVE ]; then result=OBSERVED
	elif [ "$got" != "$2" ]; then result=FAIL; fail=1; fi
	printf '%s\t%s\t%s\t%s\n' "$SCEN" "$got" "$(listing)" "$result" | tee -a "$SUMMARY"
}
echo
fail=0
S1() { new_disk; gen 2 vintner-os-2+3.conf 2; gen 1 vintner-os-1.conf 1; recovery; new_vars "$@"; }

S1
scenario P1-order-and-count "os-2"
new_disk; gen 2 vintner-os-2+1-2.conf 2fail; gen 1 vintner-os-1.conf 1; recovery; new_vars
scenario P2-failing-candidate "os-2 os-1"
new_disk; gen 1 vintner-os-1+3.conf 1fail; recovery; new_vars
scenario P3-good-image-fails-repeatedly "os-1 os-1 os-1 ra"
new_disk; gen 2 vintner-os-2+0-3.conf 2; gen 1 vintner-os-1+0-3.conf 1; var 2; var 1; recovery; new_vars
scenario P4-variants-of-bad-images-do-not-beat-recovery "ra"
S1 LoaderEntryOneShot 'vintner_variant-os-2-safe*'; var 2
before=$(listing)
scenario P5-variant-boot-runs-profile-1-and-spends-nothing "os-2-safe"
[ "$(listing)" = "$before" ] || { echo "P5: the variant boot changed the entries: '$before' became '$(listing)'" >&2; fail=1; }
S1; var 2; var 1
scenario P6-variants-are-never-the-default "os-2"

# The profile numbers are the contract: a menu entry for profile 1 launched through
# the loader, and the stub applying @1 to the right profile, is P5. P7 shows how the
# menu lists the entries (observation).
S1 LoaderConfigTimeoutOneShot 30; var 2; var 1
SCEN=P7-menu-order
QMP=1 boot 1 < <(echo '{"execute":"qmp_capabilities"}'; sleep 10; printf '{"execute":"input-send-event","arguments":{"events":[{"type":"key","data":{"down":true,"key":{"type":"qcode","data":"ret"}}}]}}\n'; sleep 120) > /dev/null
order=$(sed 's/\x1b\[[0-9;]*[A-Za-z]//g' "$OUT/$SCEN-boot1.log" | tr -d '\r' | { grep -aoE 'Test OS [0-9](: Safe Mode)?|^ *r[ab]$' || true; } | awk '!seen[$0]++' | paste -sd ',')
printf '%s\t%s\t%s\tOBSERVED\n' "$SCEN" "$order" "$(listing)" | tee -a "$SUMMARY"

# --- TPM: what a policy bound to PCR 11 or 12 sees ----------------------------
# The stub measures the sections of the profile it runs into PCR 11, and a profile
# other than 0 into PCR 12. swtpm wants a short socket path, so its files are not in $OUT.
TPMDIR=$(mktemp -d)
trap 'rm -rf "$TPMDIR"' EXIT
pcr() { tr -d '\r' < "$OUT/$1-boot1.log" | sed -n "s/^PCR$2=//p" | head -n 1; }
expect11() { # uki profile: PCR 11 computed from the file: name and content of each section the profile uses
	python3 - "$OUT/uki-$1.efi" "$2" <<'EOF'
import hashlib, sys
import pefile
pe, want = pefile.PE(sys.argv[1]), int(sys.argv[2])
order = [".linux", ".osrel", ".cmdline", ".initrd", ".ucode", ".splash", ".dtb", ".uname", ".sbat", ".pcrpkey", ".profile"]
base, prof, n = {}, {}, -1
for s in pe.sections:
    name = s.Name.rstrip(b"\0").decode()
    if name == ".profile":
        n += 1
    if name in order:
        data = s.get_data()[:s.Misc_VirtualSize]
        if n <= 0:
            base[name] = data
        if n == want and n > 0:
            prof[name] = data
use, pcr = {**base, **prof}, bytes(32)
for name in order:
    if name in use:
        for d in (name.encode() + b"\0", use[name]):
            pcr = hashlib.sha256(pcr + hashlib.sha256(d).digest()).digest()
print(pcr.hex().upper())
EOF
}
tpmcheck() { # scenario evidence ok
	local result=PASS
	[ "$3" = yes ] || { result=FAIL; fail=1; }
	printf '%s\t%s\t%s\t%s\n' "$1" "$2" "-" "$result" | tee -a "$SUMMARY"
}
ZERO=$(printf '0%.0s' {1..64})
TPM=1
S1; var 2
scenario P10-tpm-ordinary-boot "os-2"
new_disk; gen 1 vintner-os-1+3.conf 1; var 1; recovery; new_vars
scenario P11-tpm-ordinary-boot-other-generation "os-1"
S1 LoaderEntryOneShot 'vintner_variant-os-2-safe*'; var 2
scenario P12-tpm-variant-boot "os-2-safe"
S1 LoaderEntryOneShot 'vintner_variant-os-1-safe*'; var 1
scenario P13-tpm-variant-boot-other-generation "os-1-safe"
TPM=
O2=P10-tpm-ordinary-boot O1=P11-tpm-ordinary-boot-other-generation V2=P12-tpm-variant-boot V1=P13-tpm-variant-boot-other-generation
for x in $O2 $O1 $V2 $V1; do echo "$x: PCR4=$(pcr "$x" 4) PCR11=$(pcr "$x" 11) PCR12=$(pcr "$x" 12)"; done | tee "$OUT/pcrs.txt"
echo "PCR 11 computed from uki-2: ordinary $(expect11 2 0), variant $(expect11 2 1)" | tee -a "$OUT/pcrs.txt"
ok=no; [ "$(pcr $O2 12)$(pcr $O1 12)" != "$ZERO$ZERO" ] || ok=yes
tpmcheck P14-ordinary-boot-leaves-pcr12-zero "$(pcr $O2 12)" "$ok"
ok=no; v=$(pcr $V2 12)
if [ -n "$v" ] && [ "$v" != "$ZERO" ] && [ "$v" = "$(pcr $V1 12)" ]; then ok=yes; fi
tpmcheck P15-variant-changes-pcr12-alike-in-every-generation "$v" "$ok"
ok=no; [ "$(pcr $O2 11) $(pcr $V2 11)" != "$(expect11 2 0) $(expect11 2 1)" ] || ok=yes
tpmcheck P16-pcr11-follows-from-the-profile-sections "$(pcr $O2 11)" "$ok"

# --- Secure Boot: the whole multi-profile UKI is signed once -----------------
SB=$OUT/sb
mkdir -p "$SB"
openssl req -new -x509 -newkey rsa:2048 -sha256 -days 30 -nodes -subj "/CN=vintner multi-profile test key" \
	-keyout "$SB/test.key" -out "$SB/test.crt" 2>/dev/null
G=bbbbbbbb-cccc-dddd-eeee-ffffffffffff
virt-fw-vars -i "$VARS" -o "$SB/vars.fd" --set-pk "$G" "$SB/test.crt" --add-kek "$G" "$SB/test.crt" \
	--add-db "$G" "$SB/test.crt" --secure-boot >/dev/null
sign() { sbsign --key "$SB/test.key" --cert "$SB/test.crt" --output "$2" "$1" >/dev/null 2>&1; }
sign "$SDBOOT" "$SB/systemd-bootx64.efi"
for u in 1 2; do sign "$OUT/uki-$u.efi" "$OUT/uki-$u-signed.efi"; done
sign "$OUT/uki-ra.efi" "$OUT/uki-ra-signed.efi"; sign "$OUT/uki-rb.efi" "$OUT/uki-rb-signed.efi"
SDBOOT=$SB/systemd-bootx64.efi
CODE=/usr/share/OVMF/OVMF_CODE_4M.secboot.fd
VARS=$SB/vars.fd
QEMU_SB=(-global "driver=cfi.pflash01,property=secure,value=on")
sgen() { gen "$1" "$2" "$1-signed"; }
sgen_all() { new_disk; sgen 2 vintner-os-2+3.conf; sgen 1 vintner-os-1.conf; var 2; put_rec ra-signed vintner-recovery-a+3.efi; put_rec rb-signed vintner-recovery-b.efi; new_vars "$@"; }
sgen_all
scenario P8-secure-boot-signed-multi-profile "os-2"
sgen_all LoaderEntryOneShot 'vintner_variant-os-2-safe*'
before=$(listing)
scenario P9-secure-boot-variant-profile "os-2-safe"
[ "$(listing)" = "$before" ] || { echo "P9: the variant boot changed the entries" >&2; fail=1; }

echo "trixie packages:"; cat "$OUT/versions.txt"
exit $fail
