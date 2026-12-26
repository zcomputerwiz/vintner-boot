#!/bin/bash
# SPDX-License-Identifier: GPL-2.0-or-later
#
# Rows N1 to N4 of ci/secure-boot-b, sourced by `run.sh nvidia` after T1 to T3
# (the machine key is enrolled, Secure Boot is enforced): a real vendor driver.
# The guest moves to Debian's generic kernel, installs Debian's nvidia-driver, and
# then gets a kernel update, as `apt upgrade` gives it. QEMU has no NVIDIA card: the
# driver's own "No NVIDIA GPU found" shows that the kernel accepted the module's
# signature and ran it. Whether a card works is for real hardware.
# Not in the GitHub workflow: it depends on what Debian's archive holds today, and
# downloads NVIDIA's non-free driver from there. See README.md.

# The guest expands these scripts, not this one.
IFS= read -r -d '' GUEST_NV <<'EOS' || true
apt_run() { # LABEL PACKAGES...
  local l=$1; shift
  apt-get install -y -q --no-install-recommends "$@" > /tmp/apt-$l.log 2>&1; P "$l-APT-RC: $?"
  grep -a -i -E 'vintner|dkms|error|fail|sign|autoinstall|published|nvidia.*(build|install)' /tmp/apt-$l.log | cut -c1-300 | sed "s/^/$l-LOG: /" > /dev/ttyS0
  apt-get clean
  P "$l-HALF: $(dpkg --audit | tr '\n' ' ')"
  P "$l-DF: $(df -h --output=avail / | tail -1 | tr -d ' ')"
}
# Every nvidia module of kernel $1: how many, and how many carry another signer.
signers() {
  local n=0 bad=0 f s
  for f in $(find /lib/modules/$1/updates -name 'nvidia*.ko*'); do
    n=$((n+1)); s=$(modinfo -F signer "$f"); case "$s" in *"vintner machine"*) ;; *) bad=$((bad+1)); P "BAD-SIGNER: $f '$s'";; esac
  done
  P "SIGNED-$2: $n modules, $bad not signed by the machine key"
}
# The kernel checks a module's signature before anything else, so a module that fails
# for another reason (no card, a symbol of a module that is not loaded) was accepted.
nvtest() {
  local d=/lib/modules/$ABI/updates f e n=0 refused=0
  dmesg -C
  modprobe nvidia > /tmp/nv.log 2>&1; P "NV-MODPROBE: rc=$? $(tr '\n' ' ' < /tmp/nv.log)"
  P "NV-DMESG: $(dmesg | grep -m1 -i 'No NVIDIA GPU found')"
  for f in $(find $d -name 'nvidia*.ko*'); do
    e=$(insmod "$f" 2>&1); n=$((n+1)); P "NV-INSMOD: ${f##*/}: ${e:-loaded}"
    case "$e" in *[Kk]ey*|*"not permitted"*) refused=$((refused+1));; esac
  done
  P "NV-ACCEPTED: $n tried, $refused refused"
  # Control: the same driver with its signature stripped must be refused.
  f=$(find $d -name 'nvidia*.ko*' | grep -v -E 'modeset|drm|uvm|peermem' | head -1)
  rm -f /tmp/nv.ko; case "$f" in *.xz) xz -dc "$f" > /tmp/nv.ko;; *) cp "$f" /tmp/nv.ko;; esac
  strip --strip-debug /tmp/nv.ko
  P "NV-STRIPPED: signer='$(modinfo -F signer /tmp/nv.ko)' $(insmod /tmp/nv.ko 2>&1)"
  dmesg | grep -i -E 'nvidia|NVRM|module verification|rejected' | head -20 | cut -c1-200 | sed 's/^/NV-KLOG: /' > /dev/ttyS0
}
EOS
IFS= read -r -d '' GUEST_N1 <<'EOS' || true
chmod a+x /etc/kernel/postinst.d/zz-vintner /etc/initramfs/post-update.d/zz-vintner
echo 'deb [signed-by=/usr/share/keyrings/debian-archive-keyring.gpg] https://deb.debian.org/debian trixie main contrib non-free non-free-firmware' > /etc/apt/sources.list.d/nonfree.list
apt-get update -q > /tmp/up.log 2>&1; P "UPDATE-RC: $?"
# NEW: what Debian's metapackage installs today. OLD: the newest other generic kernel
# that still has its headers in the archive, so that a driver can be built for it.
NEW=$(apt-cache show --no-all-versions linux-image-amd64 | sed -n 's/^Depends: linux-image-\([^ ,]*\).*/\1/p' | head -1)
OLD=$(apt-cache pkgnames linux-headers-6 | grep -E '^linux-headers-[0-9.]+\+deb[0-9]+-amd64$' | sed 's/^linux-headers-//' | grep -vx "$NEW" | sort -V | while read -r k; do apt-cache show "linux-image-$k" > /dev/null 2>&1 && dpkg --compare-versions "$k" lt "$NEW" && dpkg --compare-versions "$k" gt "${ABI%%+*}" && echo "$k"; done | tail -1)
P "KERNELS: OLD=$OLD NEW=$NEW"
[ -n "$OLD" ] && apt_run IMG "linux-image-$OLD"
vstat POST
EOS
IFS= read -r -d '' GUEST_N2 <<'EOS' || true
P "RUNNING: $ABI"
common
vstat PRE
apt_run HDR "linux-headers-$ABI"
apt_run NV nvidia-driver
P "NV-VERSION: $(dpkg-query -W -f='${Version}' nvidia-kernel-dkms)"
P "DKMS: $(dkms status | tr '\n' ';')"
sed 's/^/POSTTX: /' /var/lib/dkms/post_transaction.log > /dev/ttyS0 2>&1
signers "$ABI" OLD
vstat POST
EOS
IFS= read -r -d '' GUEST_N3 <<'EOS' || true
P "RUNNING: $ABI"
common
vstat PRE
nvtest
apt-get update -q > /tmp/up.log 2>&1; P "UPDATE-RC: $?"
apt_run UP linux-image-amd64 linux-headers-amd64
P "DKMS: $(dkms status | tr '\n' ';')"
NEW=$(dpkg-query -W -f='${Depends}' linux-image-amd64 | sed 's/^linux-image-\([^ ,]*\).*/\1/')
signers "$NEW" NEW
P "INSTALLED: $NEW, beside $(ls /boot/vmlinuz-* | sed 's,.*/vmlinuz-,,' | tr '\n' ' ')"
vstat POST
EOS
IFS= read -r -d '' GUEST_N4 <<'EOS' || true
P "RUNNING: $ABI"
common
vstat PRE
nvtest
# apt gave the image's cloud flavour the same update, and that name sorts above the
# generic one. A module change of the kernel that boots by default is published all
# the same: without that the image that boots next stays recorded as out of date.
P "SORTS-LAST: $(ls /boot/vmlinuz-* | sed 's,.*/vmlinuz-,,' | sort -V | tail -1)"
dkms uninstall "$(dkms status | grep -F "$ABI" | head -1 | cut -d, -f1)" -k "$ABI" > /tmp/un.log 2>&1; P "UNINSTALL-RC: $?"
sed 's/^/UN-LOG: /' /tmp/un.log > /dev/ttyS0
vstat UN
EOS

nv_boot() { # ROW TIMEOUT SCRIPT
	local seed
	seed=$(make_seed "$1" "$GUEST_LIB
$GUEST_NV
$3")
	boot_sb "$OUT/$1.log" "$2" "$VARS" "$seed" || true
}
nf() { field "$OUT/$1.log" "$2"; }
newest_gen() { nf "$1" "$2-GENS" | tr ';' '\n' | sort -t: -k1,1nr | head -1; } # LOG PHASE: N:STATE:fresh|stale:ABI
# The boot of LOG is the image that the boot before it published last, and it is healthy.
started_it() { # LOG "N:...:ABI"
	[ "$(nf "$1" SB-STATE)" = 1 ] && [ "$(nf "$1" RUNNING)" = "${2##*:}" ] && [ "$(nf "$1" BLESS_ACTIVE)" = active ] \
		&& [[ "$(nf "$1" LOADER_ENTRY_SELECTED)" == "vintner-os-${2%%:*}"* ]] && ! nf "$1" PRE-HEALTH | grep 'out of date' >/dev/null
}
nv_accepted() { # LOG: the driver ran, no module was refused, and the unsigned control was
	nf "$1" NV-DMESG | grep 'No NVIDIA GPU found' >/dev/null && nf "$1" NV-ACCEPTED | grep -E '^[1-9][0-9]* tried, 0 refused$' >/dev/null \
		&& nf "$1" NV-STRIPPED | grep "^signer='' .*Key was rejected" >/dev/null
}
nv_row() { # NAME CONDITION-RC EVIDENCE
	if [ "$2" = 0 ]; then row "$1" PASS "$3"; else row "$1" FAIL "$3"; fi
}

nv_boot N1 1200 "$GUEST_N1"
g1=$(newest_gen N1 POST)
old=$(nf N1 KERNELS | sed 's/^OLD=\([^ ]*\) .*/\1/') new=$(nf N1 KERNELS | sed 's/.* NEW=//')
[ "$(nf N1 IMG-APT-RC)" = 0 ] && [ -n "$old" ] && [[ "$g1" == *":fresh:$old" ]] && rc=0 || rc=1
nv_row N1-generic-kernel "$rc" "old=$old new=$new; image=$g1"

nv_boot N2 2400 "$GUEST_N2"
g2=$(newest_gen N2 POST)
started_it N2 "$g1" && [ "$(nf N2 HDR-APT-RC)$(nf N2 NV-APT-RC)" = 00 ] && [ -z "$(nf N2 NV-HALF)" ] \
	&& nf N2 SIGNED-OLD | grep -E '^[1-9][0-9]* modules, 0 not' >/dev/null && [[ "$g2" == *":fresh:$old" ]] && [ "$g2" != "$g1" ] \
	&& ! nf N2 POST-HEALTH | grep 'out of date' >/dev/null && rc=0 || rc=1
nv_row N2-nvidia-driver-installed "$rc" "ran=$(nf N2 RUNNING); driver=$(nf N2 NV-VERSION); $(nf N2 SIGNED-OLD); image=$g2; health=$(nf N2 POST-HEALTH)"

nv_boot N3 2400 "$GUEST_N3"
g3=$(newest_gen N3 POST)
started_it N3 "$g2" && nv_accepted N3 && rc=0 || rc=1
nv_row N3-driver-runs-with-secure-boot "$rc" "ran=$(nf N3 RUNNING) entry=$(nf N3 LOADER_ENTRY_SELECTED); $(nf N3 NV-DMESG); $(nf N3 NV-ACCEPTED); unsigned: $(nf N3 NV-STRIPPED)"
[ "$(nf N3 UP-APT-RC)" = 0 ] && [ -z "$(nf N3 UP-HALF)" ] && [[ "$(nf N3 INSTALLED)" == "$new,"* ]] \
	&& nf N3 SIGNED-NEW | grep -E '^[1-9][0-9]* modules, 0 not' >/dev/null && [[ "$g3" == *":fresh:$new" ]] \
	&& ! nf N3 POST-HEALTH | grep 'out of date' >/dev/null && rc=0 || rc=1
nv_row N3b-kernel-update-rebuilds-it "$rc" "kernel=$(nf N3 INSTALLED); $(nf N3 SIGNED-NEW); images=$(nf N3 POST-GENS); health=$(nf N3 POST-HEALTH)"

nv_boot N4 900 "$GUEST_N4"
started_it N4 "$g3" && nv_accepted N4 && rc=0 || rc=1
nv_row N4-driver-runs-on-the-new-kernel "$rc" "ran=$(nf N4 RUNNING) entry=$(nf N4 LOADER_ENTRY_SELECTED); $(nf N4 NV-DMESG); $(nf N4 NV-ACCEPTED); unsigned: $(nf N4 NV-STRIPPED); health=$(nf N4 PRE-HEALTH)"
g4=$(newest_gen N4 UN)
[ "$(nf N4 UNINSTALL-RC)" = 0 ] && [ "$(nf N4 SORTS-LAST)" != "$new" ] && [[ "$g4" == *":fresh:$new" ]] && [ "${g4%%:*}" -gt "${g3%%:*}" ] \
	&& ! nf N4 UN-HEALTH | grep 'out of date' >/dev/null && rc=0 || rc=1
nv_row N4b-change-beside-another-flavour "$rc" "changed=$new; sorts last=$(nf N4 SORTS-LAST); images=$(nf N4 UN-GENS); health=$(nf N4 UN-HEALTH)"
