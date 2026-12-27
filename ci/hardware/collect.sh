#!/bin/bash
# SPDX-License-Identifier: GPL-2.0-or-later
#
# Writes down how this PC started, for the test on a real PC (docs/real-pc-test.md):
#
#   sudo bash collect.sh [-o FILE] NOTE...
#
# Each run adds one report to the end of FILE (default: vintner-report.txt beside this
# script, so on the USB stick it was started from). NOTE says which step it belongs to.
# It changes nothing else. Left out: serial numbers, network addresses, the host name.
#
# Every part stands alone: a command that is missing or fails says so, and the rest goes on.
set -u
FILE=$(dirname "$(realpath "$0")")/vintner-report.txt
if [ "${1:-}" = -o ]; then
	FILE=${2:?-o needs a file name}
	shift 2
fi
[ $# -gt 0 ] || { sed -n 's/^#   sudo/usage: sudo/p' "$0" >&2; exit 2; }
[ "$(id -u)" = 0 ] || { echo "Please start it with sudo in front." >&2; exit 1; }
NOTE=$*
VARS=/sys/firmware/efi/efivars
LOADER=4a67b082-0a4c-41cf-b6c7-440b29bb8c4f
GLOBAL=8be4df61-93ca-11d2-aa0d-00e098032b8c

part() { # title command...
	local rc=0
	printf '\n--- %s\n' "$1"
	shift
	"$@" 2>&1 || rc=$?
	[ "$rc" = 0 ] || echo "(exit $rc)"
}
# Network addresses, as the kernel and efibootmgr write them.
mask() { sed -E 's/([0-9A-Fa-f]{2}[:-]){5}[0-9A-Fa-f]{2}/(address)/g; s/MAC\([^)]*\)/MAC(address)/g'; }

pc() {
	local f
	for f in sys_vendor product_name product_version board_vendor board_name bios_vendor bios_version bios_date; do
		echo "$f: $(cat /sys/class/dmi/id/$f 2>/dev/null)"
	done
	grep -m1 'model name' /proc/cpuinfo
	grep MemTotal /proc/meminfo
}
versions() {
	dpkg-query -W -f='${Package} ${Version} ${db:Status-Abbrev}\n' vintner-core vintner-platform systemd 'linux-image-[0-9]*' 2>/dev/null | grep ' ii'
	uname -r
	cat /proc/cmdline
}
# efivarfs files cannot be read from the middle: from the start, through a pipe.
# shellcheck disable=SC2002
byte() { if [ -e "$VARS/$1" ]; then cat "$VARS/$1" | od -An -tu1 -j4 -N1 | tr -d ' \n'; else echo "not known to this firmware"; fi; }
# shellcheck disable=SC2002
text() { cat "$VARS/$1" 2>/dev/null | tail -c +5 | tr -d '\0'; }
firmware() {
	local v
	if [ ! -d /sys/firmware/efi ]; then
		echo "started by: BIOS (legacy)"
		return
	fi
	echo "started by: UEFI, $(cat /sys/firmware/efi/fw_platform_size) bit"
	echo "Secure Boot: $(byte SecureBoot-$GLOBAL), setup mode: $(byte SetupMode-$GLOBAL)"
	for v in LoaderInfo LoaderFirmwareInfo LoaderFirmwareType LoaderImageIdentifier LoaderEntrySelected LoaderBootCountPath \
		LoaderEntryOneShot LoaderConfigTimeoutOneShot LoaderTimeInitUSec LoaderTimeMenuUSec LoaderTimeExecUSec StubInfo; do
		if [ -e "$VARS/$v-$LOADER" ]; then echo "$v: $(text "$v-$LOADER")"; else echo "$v: not set"; fi
	done
	echo "certificates in db:"
	grep -aoE '(Microsoft|Windows)[ A-Za-z]* (PCA|CA) 20[0-9]{2}' "$VARS"/db-* 2>/dev/null | sort -u | sed 's/^/  /'
}
# Entries of other makers can hold a serial number in their name: only their number is written.
entries() {
	command -v efibootmgr >/dev/null || { echo "efibootmgr is not installed"; return; }
	efibootmgr -v | sed -E '/^Boot[0-9A-F]{4}/{/\\EFI\\/I!s/^(Boot[0-9A-F]{4}\*?).*/\1 (not a file on the disk)/}'
}
disks() {
	local d
	lsblk -o NAME,TYPE,SIZE,ROTA,PHY-SEC,LOG-SEC,TRAN,MODEL,FSTYPE,PARTTYPENAME
	for d in $(lsblk -dnro NAME,TYPE | awk '$2 == "disk" {print $1}'); do
		[ "$(blkid -p -s PTTYPE -o value "/dev/$d" 2>/dev/null)" = gpt ] || continue
		echo "/dev/$d, where the BIOS boot sector looks for the loader: $(od -An -tu8 -j92 -N8 "/dev/$d" | tr -d ' ')"
		echo "/dev/$d, the old-style partition table:"
		od -An -tx1 -j446 -N66 "/dev/$d"
	done
}
tree() { # device: its files, from where it is mounted or from a mount that only this script sees
	local at
	[ -b "$1" ] || { echo "$1 is not there"; return 1; }
	at=$(findmnt -nro TARGET -S "$1" | head -n 1)
	if [ -z "$at" ]; then
		at=$(mktemp -d)
		mount -t vfat -o ro "$1" "$at" || return
	fi
	df -h "$at" | tail -n 1
	(cd "$at" && find . -type f -printf '%10s %TY-%Tm-%Td %TH:%TM %p\n' | sort -k4 | head -n 200)
	[ ! -f "$at/grub/grubenv" ] || { echo "grubenv:"; grep -av '^#' "$at/grub/grubenv"; }
	[ ! -d "$at/vintner/recovery-logs" ] || tail -n 3 "$at"/vintner/recovery-logs/*/{root,rearm}.txt 2>/dev/null
}
export -f tree
boot_storage() {
	local u
	u=$(sed -n 's/.*vintner\.bootstorage=PARTUUID=\([^ ]*\).*/\1/p' /proc/cmdline)
	[ -n "$u" ] || { echo "the command line names no boot storage"; return 1; }
	# shellcheck disable=SC2016
	unshare -m bash -c 'tree "$1"' sh "$(realpath "/dev/disk/by-partuuid/${u,,}")"
}
esp() {
	local d
	for d in $(lsblk -nro PATH,PARTTYPE | awk 'tolower($2) == "c12a7328-f81f-11d2-ba4b-00a0c93ec93b" {print $1}'); do
		echo "$d"
		# shellcheck disable=SC2016
		unshare -m bash -c 'tree "$1"' sh "$d"
	done
}
updates() {
	vintner loader-update status
	vintner recovery-update status
	tail -n +1 /var/lib/vintner/*.json 2>/dev/null
	ls -l /etc/vintner
}
times() {
	systemd-analyze time
	systemctl show -p Id,ActiveState,Result,ExecMainStartTimestampMonotonic,ExecMainExitTimestampMonotonic vintner-bless.service
	systemd-analyze critical-chain vintner-bless.service
	systemd-analyze blame | head -n 20
	echo "running for: $(cut -d' ' -f1 /proc/uptime) s"
}
journal() {
	journalctl --no-hostname -o short-monotonic -b -u 'vintner-*' -u boot-complete.target -u system-update.target -n 150 --no-pager
	echo "earlier starts, the last 8:"
	journalctl --list-boots --no-pager | tail -n 9
	echo "how the start before this one ended:"
	journalctl --no-hostname -o short-monotonic -b -1 -k -n 5 --no-pager
	journalctl --no-hostname -o short-monotonic -b -1 -u 'vintner-*' -n 40 --no-pager
}
watchdogs() {
	local w f
	for w in /sys/class/watchdog/watchdog*; do
		[ -e "$w" ] || { echo "none"; return; }
		echo "$(basename "$w"):$(for f in identity state timeout bootstatus nowayout; do printf ' %s=%s' $f "$(cat "$w/$f" 2>/dev/null)"; done)"
	done
	systemctl show -p RuntimeWatchdogUSec -p RebootWatchdogUSec
}
screen() {
	local c
	cat /proc/fb
	for c in /sys/class/drm/card*-*; do
		[ -e "$c/status" ] && echo "$(basename "$c"): $(cat "$c/status") $(head -n 1 "$c/modes")"
	done
	if [ -e /sys/firmware/acpi/bgrt/image ]; then echo "the firmware left its logo"; else echo "no logo from the firmware"; fi
}
kernel() {
	journalctl --no-hostname -o short-monotonic -b -k -p warning -n 80 --no-pager
	echo "chosen lines:"
	journalctl --no-hostname -o short-monotonic -b -k --no-pager |
		grep -iE 'efi: |secure ?boot|lockdown|integrity: |iTCO|watchdog|ata[0-9.]+: |sd [0-9:]+ |EXT4-fs|simpledrm|fb0|i915|Freeing initrd|Run /init' | head -n 100
}

report() {
	printf '\n==================== %s\n' "$NOTE"
	date -u '+%Y-%m-%d %H:%M UTC'
	part "PC" pc
	part "versions" versions
	part "firmware" firmware
	[ ! -d /sys/firmware/efi ] || part "boot entries of the firmware" entries
	part "vintner status" vintner status --json
	part "updates of boot loader and recovery" updates
	part "disks" disks
	part "boot storage" boot_storage
	part "EFI System Partition" esp
	part "how long it took" times
	part "journal of vintner" journal
	part "services that failed" systemctl --failed --no-legend --plain
	part "watchdog" watchdogs
	part "screen" screen
	part "kernel" kernel
	printf '\n==================== end of: %s\n' "$NOTE"
}
report | mask >> "$FILE" || { echo "NOT written: $FILE" >&2; exit 1; }
sync
echo "Written: \"$NOTE\", in $FILE ($(grep -ac '^==================== end of: ' "$FILE") reports so far)"
