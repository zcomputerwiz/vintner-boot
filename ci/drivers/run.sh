#!/bin/bash
# SPDX-License-Identifier: GPL-2.0-or-later
#
# A driver that DKMS does not build for a new kernel, on an installed machine: what the
# update says, what the next start is, and what vintner status and bless say about it.
# See README.md for the rows.
#
# Requires: what ci/lib/vintner-base.sh does, and network access for the guest (Debian's
# archive: dkms, a compiler and the kernel of today).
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
OUT=ci/out/drivers/$FIRMWARE
ROWS=$OUT/rows.tsv
MNT=$OUT/mnt
mkdir -p "$OUT" "$MNT"
LOOP=""
# shellcheck disable=SC2317 # run by the EXIT trap
cleanup() {
	local rc=$? l
	mountpoint -q "$MNT" && sudo umount "$MNT"
	[ -z "$LOOP" ] || sudo losetup -d "$LOOP"
	if [ "$rc" != 0 ]; then
		for l in "$OUT"/[0-9]*.txt; do
			[ -f "$l" ] && { echo "--- last 60 lines of $l ---"; tail -n 60 "$l" | cut -c1-600; }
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
[ "$FIRMWARE" = bios ] || cp "${CODE_FD/_CODE/_VARS}" "$VARS"

LOOP=$(sudo losetup -f --show -o "$((ROOT_START * 512))" --sizelimit "$((ROOT_SECTORS * 512))" "$DISK")
sudo mount "$LOOP" "$MNT"
sudo touch "$MNT/etc/cloud/cloud-init.disabled"
sudo ln -sf /dev/null "$MNT/etc/systemd/system/serial-getty@ttyS0.service"
printf '[Match]\nType=ether\n[Network]\nDHCP=yes\n' | sudo tee "$MNT/etc/systemd/network/10-test.network" >/dev/null
# The base runs without the hooks; here they do what they do on a real machine.
sudo chmod 0755 "$MNT/etc/kernel/postinst.d/zz-vintner" "$MNT/etc/initramfs/post-update.d/zz-vintner"
# The driver: a module that does nothing, as a *-dkms package would bring it.
sudo mkdir -p "$MNT/usr/src/vintner-test-1.0"
sudo tee "$MNT/usr/src/vintner-test-1.0/dkms.conf" >/dev/null <<'EOF'
PACKAGE_NAME="vintner-test"
PACKAGE_VERSION="1.0"
BUILT_MODULE_NAME[0]="vintner_test"
DEST_MODULE_LOCATION[0]="/updates/dkms"
AUTOINSTALL="yes"
EOF
sudo tee "$MNT/usr/src/vintner-test-1.0/Makefile" >/dev/null <<'EOF'
obj-m := vintner_test.o
all:
	$(MAKE) -C /lib/modules/$(KERNELRELEASE)/build M=$(CURDIR) modules
EOF
sudo tee "$MNT/usr/src/vintner-test-1.0/vintner_test.c" >/dev/null <<'EOF'
#include <linux/module.h>
MODULE_LICENSE("GPL");
MODULE_DESCRIPTION("vintner DKMS test module");
EOF
# The guest expands everything in this script, not this one.
sudo tee "$MNT/usr/local/bin/vintner-lifecycle-report.sh" >/dev/null <<'EOF'
#!/bin/bash
exec > /dev/ttyS0 2>&1
echo 1 > /proc/sys/kernel/printk # no kernel message may land in a line
export DEBIAN_FRONTEND=noninteractive LC_ALL=C
RUNNING=$(uname -r)
SRC=/usr/src/vintner-test-1.0/vintner_test.c
N=$(($(cat /root/start 2>/dev/null || echo 0) + 1))
echo $N > /root/start
report() { echo "STATUS-$1: $(/usr/sbin/vintner status --json | tr -d '\n' | tr -s ' ')"; }
# LABEL COMMAND...: its exit status, and the lines that matter of what it says.
run() {
	local l=$1
	shift
	"$@" > "/root/$l.log" 2>&1
	echo "RC-$l: $?"
	grep -aiE 'vintner|autoinstall|skipped|error' "/root/$l.log" | cut -c1-300 | sed "s/^/LOG-$l: /"
}
install() { apt-get install -y -q --no-install-recommends "$@"; }
echo "RUNNING: $RUNNING"
echo "BLESS: $(systemctl is-active vintner-bless.service)"
journalctl -b -u vintner-bless.service -o cat --no-pager | sed 's/^/BLESS-SAID: /'
case $N in
1)
	for _ in $(seq 60); do getent hosts deb.debian.org > /dev/null && break; sleep 1; done
	apt-get update -q > /root/apt.log 2>&1
	# The security archive lists only its newest kernel: the headers of an image's
	# kernel that is gone from it are in Debian's own snapshot, signed like the archive.
	if ! apt-cache show "linux-headers-$RUNNING" > /dev/null 2>&1; then
		echo "deb [check-valid-until=no signed-by=/usr/share/keyrings/debian-archive-keyring.gpg] https://snapshot.debian.org/archive/debian-security/20261201T000000Z trixie-security main" > /etc/apt/sources.list.d/snapshot.list
		apt-get update -q >> /root/apt.log 2>&1
	fi
	run tools install dkms build-essential "linux-headers-$RUNNING"
	run add dkms add -m vintner-test -v 1.0
	run build dkms install -m vintner-test -v 1.0 -k "$RUNNING"
	report built
	NEW=$(apt-cache show --no-all-versions linux-image-cloud-amd64 | sed -n 's/^Depends: linux-image-\([^ ,]*\).*/\1/p' | head -n 1)
	echo "NEW: $NEW"
	run kernel install "linux-image-$NEW"
	report no-headers
	echo '#error "does not build for this kernel"' >> $SRC
	run headers install "linux-headers-$NEW"
	report build-failed
	;;
2)
	report started-without
	# One more kernel, newer than this one, while the driver does not build: a copy of
	# this one, given to the hooks as its package's postinst does.
	K=9.99.0-cloud-amd64
	cp "/boot/vmlinuz-$RUNNING" "/boot/vmlinuz-$K"
	cp -a "/lib/modules/$RUNNING" "/lib/modules/$K"
	export DEB_MAINT_PARAMS="'configure' ''"
	run hooks run-parts --report --exit-on-error --arg="$K" --arg="/boot/vmlinuz-$K" /etc/kernel/postinst.d
	unset DEB_MAINT_PARAMS
	report no-image
	rm -rf "/boot/vmlinuz-$K" "/lib/modules/$K"
	sed -i '/^#error/d' $SRC
	run repair dpkg --configure -a
	report repaired
	;;
3)
	modprobe vintner_test
	echo "LOADED: $(grep -c '^vintner_test ' /proc/modules)"
	report with-driver
	;;
esac
sleep 0.5 # until the serial port has it all
sync
systemctl poweroff --no-block
EOF
sudo umount "$MNT"
sudo losetup -d "$LOOP"
LOOP=""

ACCEL=tcg
[ -w /dev/kvm ] && ACCEL=kvm
N=0
boot() { # TIMEOUT: one start of the machine, until it switches itself off
	local fw=()
	N=$((N + 1))
	[ "$FIRMWARE" = bios ] || fw=(-drive "if=pflash,format=raw,unit=0,readonly=on,file=$CODE_FD" -drive "if=pflash,format=raw,unit=1,file=$VARS")
	LOG=$OUT/$N.txt
	timeout "$1" qemu-system-x86_64 -machine "q35,accel=$ACCEL" "${fw[@]}" -m 2048 -smp 2 -nodefaults -display none -monitor none \
		-no-reboot -serial "file:$OUT/$N.log" -drive "file=$DISK,format=raw,if=virtio" -nic user,model=virtio-net-pci || true
	tr -d '\r' < "$OUT/$N.log" | sed 's/\x1b\[[0-9;?]*[A-Za-z]//g' > "$LOG"
}
printf 'ID\tStatus\tEvidence\n' > "$ROWS"
FAILED=0
check() { # id evidence command...
	local id=$1 evidence=$2 status=PASS
	shift 2
	"$@" || { status=FAIL; FAILED=$((FAILED + 1)); }
	printf '%s\t%s\t%s\n' "$FIRMWARE-$id" "$status" "$evidence" | tee -a "$ROWS"
}
value() { sed -n "s/^$1: //p" "$LOG" | head -n 1; }
# told LABEL PYTHON: whether that report satisfies an expression. missing is the list of
# (kernel, running, next, reason), OLD and NEW are the two kernels.
told() {
	python3 - "$LOG" "$1" "$2" "$OLD" "$NEW" <<'EOF'
import json, sys
log, label, test, OLD, NEW = sys.argv[1:]
for line in open(log, errors="replace"):
    if line.startswith(f"STATUS-{label}: "):
        s = json.loads(line.split(": ", 1)[1])
        break
else:
    sys.exit(1)
missing = [(d["abi"], d["running"], d["next"], d["reason"]) for d in s["drivers"]["missing"] if d["name"] == "vintner-test"]
newest = s["generations"][0]
booted = [g for g in s["generations"] if g["generation"] == s["booted"]["generation"]][0]
sys.exit(not eval(test))
EOF
}
missing() { # LABEL: the evidence
	python3 - "$LOG" "$1" <<'EOF'
import json, sys
for line in open(sys.argv[1], errors="replace"):
    if line.startswith(f"STATUS-{sys.argv[2]}: "):
        try:
            s = json.loads(line.split(": ", 1)[1])
            print("images " + " ".join(f'{g["generation"]}:{g["state"]}:{g["abi"]}' for g in s["generations"]) + "; "
                  + ("; ".join(d["detail"] + f' (running {d["running"]}, next {d["next"]})' for d in s["drivers"]["missing"]) or "no driver missing"))
        except (ValueError, KeyError) as e:
            print(f"unreadable: {e!r}")
        break
else:
    print("no report")
EOF
}

boot 1500
OLD=$(value RUNNING)
NEW=$(value NEW)
r1() { [ "$(value RC-build)" = 0 ] && [ -n "$NEW" ] && [ "$NEW" != "$OLD" ] && told built 'missing == []'; }
check 1-driver-built "$OLD, next is $NEW; $(missing built)" r1
r2() {
	[ "$(value RC-kernel)" = 0 ] && grep -aq "^LOG-kernel: .*vintner: warning: driver vintner-test 1.0 is missing for kernel $NEW: the headers" "$LOG" &&
		told no-headers 'missing == [(NEW, False, True, "headers")] and newest["abi"] == NEW and newest["state"] == "TRYING"'
}
check 2-kernel-without-headers "apt: $(value RC-kernel); $(missing no-headers)" r2
r3() { [ "$(value RC-headers)" != 0 ] && told build-failed 'missing == [(NEW, False, True, "build_failed")]'; }
check 3-driver-does-not-build "apt: $(value RC-headers); $(missing build-failed)" r3

boot 900
r4() {
	[ "$(value RUNNING)" = "$NEW" ] && [ "$(value BLESS)" = active ] && grep -aq "^BLESS-SAID: driver vintner-test 1.0 is missing for kernel $NEW" "$LOG" &&
		told started-without 'missing == [(NEW, True, True, "build_failed")] and booted["state"] == "GOOD"'
}
check 4-start-without-it-is-good-and-says-so "$(missing started-without)" r4
r5() {
	[ "$(value RC-hooks)" != 0 ] &&
		told no-image '("9.99.0-cloud-amd64", False, False, "build_failed") in missing and newest["abi"] == NEW and not s["restart"]["needed"]'
}
check 5-newer-kernel-got-no-image "hooks: $(value RC-hooks); $(missing no-image)" r5
r6() { [ "$(value RC-repair)" = 0 ] && told repaired 'missing == [] and newest["state"] == "TRYING" and s["restart"]["reasons"] == ["image"]'; }
check 6-repaired "dpkg: $(value RC-repair); $(missing repaired)" r6

boot 600
r7() { [ "$(value LOADED)" = 1 ] && told with-driver 'missing == [] and booted["abi"] == NEW and booted["state"] == "GOOD" and booted == newest'; }
check 7-start-with-it "loaded: $(value LOADED); $(missing with-driver)" r7

rm -f "$DISK" "$BASE_RAW"
if [ "$FAILED" != 0 ]; then
	echo "FAIL: $FAILED row(s) failed, see $ROWS"
	exit 1
fi
echo "PASS: all rows, see $ROWS"
