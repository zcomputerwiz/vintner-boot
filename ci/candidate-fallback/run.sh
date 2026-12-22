#!/bin/bash
# Candidate fallback integration test on an installed vintner system (WO-0006).
#
# Tests that a bad candidate image falls back to the known-good image after
# bounded attempts, on both UEFI and BIOS, across panic, health failure,
# hang and early kill.
#
# Deliverables:
#   ci/candidate-fallback/run.sh uefi [separate|profiles] | bios
#   ci/candidate-fallback/README.md
#
# Requires: root via sudo, KVM, loop devices with partition scanning,
# mtools, qemu-system-x86, qemu-utils, cloud-image-utils, sfdisk, python3,
# python3-virt-firmware, golang-go.
set -euo pipefail

# The UEFI layout (ADR-0004) is `separate` unless named; BIOS has one layout.
LAYOUT="${2:-separate}"
case "$#:${1:-}:$LAYOUT" in
	1:uefi:* | 1:bios:* | 2:uefi:separate | 2:uefi:profiles) ;;
	*)
		echo "Usage: $0 uefi [separate|profiles] | bios" >&2
		exit 1
		;;
esac

FIRMWARE="$1"
cd "$(dirname "$0")/../.."

OUT="ci/out/candidate-fallback/$FIRMWARE"
[ "$LAYOUT" = separate ] || OUT="$OUT-$LAYOUT"
MNT="$OUT/mnt"
RESULTS="$OUT/results.tsv"
BOOTS_SUMMARY="$OUT/boots-summary.txt"
export MTOOLS_SKIP_CHECK=1

mkdir -p "$OUT" "$MNT"
: > "$BOOTS_SUMMARY"

# --- Cleanup handler --------------------------------------------------------
LOOP=""
cleanup() {
	local rc=$?
	if [ -n "${MNT:-}" ] && mountpoint -q "$MNT"; then
		sudo umount "$MNT" || true
	fi
	if [ -n "${LOOP:-}" ]; then
		sudo losetup -d "$LOOP" || true
	fi
	if [ "$rc" != 0 ]; then
		echo "=== Failure: dumping last 60 lines of each boot log ==="
		for l in "$OUT"/*.log; do
			[ -f "$l" ] && { echo "--- last 60 lines of $l ---"; tr -d '\r' < "$l" | tail -n 60; }
		done
	fi
}
trap cleanup EXIT

# --- 1. Base image build via shared library ---------------------------------
VINTNER_LAYOUT="$LAYOUT" ./ci/lib/vintner-base.sh "$FIRMWARE" "$OUT"
# shellcheck source=/dev/null # written by vintner-base.sh
. "$OUT/base.env"
# shellcheck source=ci/lib/vintner-qemu.sh
. ci/lib/vintner-qemu.sh

VINTNER_BIN="$OUT/vintner" # the binary of the vintner-core package, extracted by vintner-base.sh

# read_disk <disk> <name>: one host read of boot storage (§3), saved as $OUT/<name>.json and listings.
read_disk() {
	python3 ci/candidate-fallback/inspector.py read \
		--disk "$1" \
		--bs-offset "$BS_OFFSET" \
		--vintner-bin "$VINTNER_BIN" \
		--root "$ROOT" \
		--out-prefix "$OUT/$2"
}


# --- 2. Prepare golden test disk (Setup §2) ----------------------------------
echo "=================================================================="
echo "=== Preparing golden test disk for candidate fallback ($FIRMWARE) ==="
echo "=================================================================="

PREP_RAW="$OUT/prep.raw"
PREP_VARS=""
cp --sparse=always "$BASE_RAW" "$PREP_RAW"
if [ "$FIRMWARE" = "uefi" ]; then
	PREP_VARS="$OUT/prep-vars.fd"
	# shellcheck disable=SC2153
	cp "$BASE_VARS" "$PREP_VARS"
fi

# 2a. Install systemd-ukify and systemd-boot-efi in guest via apt-get
echo "Booting preparation step 1: install systemd-ukify and systemd-boot-efi..."
PREP_INSTALL_CMD="DEBIAN_FRONTEND=noninteractive apt-get -y install systemd-ukify systemd-boot-efi && apt-mark hold linux-image-cloud-amd64 linux-image-$KERNEL_ABI"
PREP_INSTALL_SEED=$(make_seed "prep-install" "$PREP_INSTALL_CMD")
run_qemu "$PREP_RAW" "$PREP_INSTALL_SEED" "$OUT/prep-install.log" 600 "$PREP_VARS"

if ! grep -q "=== OP EXIT: 0 ===" "$OUT/prep-install.log"; then
	echo "ERROR: Preparation package install failed:" >&2
	tr -d '\r' < "$OUT/prep-install.log" | tail -n 40 >&2
	exit 1
fi

# 2b. Arm the two hooks that the package ships (vintner-base.sh leaves them off, so
# that installing packages in the prep step above publishes nothing)
echo "Arming the vintner kernel and initramfs hooks in the guest..."
LOOP=$(sudo losetup -P -f --show "$PREP_RAW")
sudo mount "${LOOP}p1" "$MNT"
sudo chmod 0755 "$MNT/etc/kernel/postinst.d/zz-vintner" "$MNT/etc/initramfs/post-update.d/zz-vintner"
sudo umount "$MNT"
sudo losetup -d "$LOOP"
LOOP=""

# 2c. Boot once so that os-1 is blessed GOOD
echo "Booting preparation step 2: boot once to bless os-1..."
PREP_BLESS_SEED=$(make_seed "prep-bless" "true")
run_qemu "$PREP_RAW" "$PREP_BLESS_SEED" "$OUT/prep-bless.log" 180 "$PREP_VARS"

# 2d. Check that prepared disk has exactly one image, os-1, GOOD, and nothing under /vintner/staging/
python3 ci/candidate-fallback/inspector.py verify-prep \
	--disk "$PREP_RAW" \
	--bs-offset "$BS_OFFSET" \
	--vintner-bin "$VINTNER_BIN"

PREPARED_RAW="$OUT/prepared.raw"
PREPARED_VARS=""
cp --sparse=always "$PREP_RAW" "$PREPARED_RAW"
if [ "$FIRMWARE" = "uefi" ]; then
	PREPARED_VARS="$OUT/prepared-vars.fd"
	cp "$PREP_VARS" "$PREPARED_VARS"
fi

printf "ID\tCase\tStatus\tEvidence\n" > "$RESULTS"

# Dummy seed for plain test boots
TEST_BOOT_SEED=$(make_seed "test-boot" "true")

# --- 3. Case Definitions and Execution ---------------------------------------

CASES=("G0" "B1" "B2" "B3" "B4" "B5")

for CASE in "${CASES[@]}"; do
	echo "=================================================================="
	echo "=== Running Case $CASE ($FIRMWARE) ==="
	echo "=================================================================="

	CASE_DISK="$OUT/${CASE}.raw"
	CASE_VARS=""
	cp --sparse=always "$PREPARED_RAW" "$CASE_DISK"
	if [ "$FIRMWARE" = "uefi" ]; then
		CASE_VARS="$OUT/${CASE}-vars.fd"
		cp "$PREPARED_VARS" "$CASE_VARS"
	fi

	# Nothing from an earlier run may stand in for this run's evidence
	rm -f "$OUT/${CASE}"-read-* "$OUT/${CASE}"-boot*-meta.json "$OUT/${CASE}"-boot*.log

	# os-1's record before the operation boot is the H6 baseline
	read_disk "$CASE_DISK" "${CASE}-read-pre"

	# Determine guest operation script for this case (§2)
	case "$CASE" in
		G0)
			OP_SCRIPT=$(cat <<'EOF'
set -e
cat <<'SH' > /etc/initramfs-tools/conf.d/vintner-test
# harmless control file
SH
update-initramfs -u -k "$(uname -r)"
rm -f /etc/initramfs-tools/conf.d/vintner-test
EOF
)
			;;
		B1)
			OP_SCRIPT=$(cat <<'EOF'
set -e
cat <<'SH' > /etc/initramfs-tools/scripts/init-top/break-test
#!/bin/sh
PREREQ=""
prereqs() { echo "$PREREQ"; }
case $1 in prereqs) prereqs; exit 0;; esac
echo c > /proc/sysrq-trigger
SH
chmod +x /etc/initramfs-tools/scripts/init-top/break-test
update-initramfs -u -k "$(uname -r)"
rm -f /etc/initramfs-tools/scripts/init-top/break-test
EOF
)
			;;
		B2)
			OP_SCRIPT=$(cat <<'EOF'
set -e
cat <<'SH' > /etc/systemd/system/vintner-test-health.service
[Unit]
ConditionPathExists=/run/vintner-test-break
Before=boot-complete.target

[Service]
Type=oneshot
ExecStart=/bin/false

[Install]
RequiredBy=boot-complete.target
SH
mkdir -p /etc/systemd/system/boot-complete.target.requires
ln -sf /etc/systemd/system/vintner-test-health.service /etc/systemd/system/boot-complete.target.requires/vintner-test-health.service

cat <<'SH' > /etc/initramfs-tools/scripts/init-bottom/break-test
#!/bin/sh
PREREQ=""
prereqs() { echo "$PREREQ"; }
case $1 in prereqs) prereqs; exit 0;; esac
: > /run/vintner-test-break
SH
chmod +x /etc/initramfs-tools/scripts/init-bottom/break-test
update-initramfs -u -k "$(uname -r)"
rm -f /etc/initramfs-tools/scripts/init-bottom/break-test
EOF
)
			;;
		B3)
			OP_SCRIPT=$(cat <<'EOF'
set -e
cat <<'SH' > /etc/initramfs-tools/scripts/init-top/break-test
#!/bin/sh
PREREQ=""
prereqs() { echo "$PREREQ"; }
case $1 in prereqs) prereqs; exit 0;; esac
while :; do
  sleep infinity 2>/dev/null || sleep 86400
done
SH
chmod +x /etc/initramfs-tools/scripts/init-top/break-test
update-initramfs -u -k "$(uname -r)"
rm -f /etc/initramfs-tools/scripts/init-top/break-test
EOF
)
			;;
		B5)
			# WO-0010 4.2: an option that stops the boot, set with vintner cmdline. The
			# new generation carries it and the initramfs cannot mount the root with it; the
			# previous GOOD image does not carry it.
			OP_SCRIPT=$(cat <<'EOF'
set -e
/usr/sbin/vintner cmdline set rootfstype=vintnertestnofs
EOF
)
			;;
		B4)
			OP_SCRIPT=$(cat <<'EOF'
set -e
cat <<'SH' > /etc/initramfs-tools/conf.d/vintner-test
# harmless control file
SH
update-initramfs -u -k "$(uname -r)"
rm -f /etc/initramfs-tools/conf.d/vintner-test
EOF
)
			;;
	esac

	echo "Booting $CASE Operation Boot: publishing candidate generation 2..."
	OP_SEED=$(make_seed "${CASE}-op" "$OP_SCRIPT")
	run_qemu "$CASE_DISK" "$OP_SEED" "$OUT/${CASE}-op.log" 600 "$CASE_VARS"

	if ! grep -q "=== OP EXIT: 0 ===" "$OUT/${CASE}-op.log"; then
		echo "ERROR: Case $CASE operation failed:" >&2
		tr -d '\r' < "$OUT/${CASE}-op.log" | tail -n 40 >&2
		exit 1
	fi

	# Read after the operation boot: the evaluator checks gen 2 TRYING and os-1 GOOD here,
	# and it is the previous read for identifying boot 1
	read_disk "$CASE_DISK" "${CASE}-read-op"

	# Boot 1 to 6
	for B in 1 2 3 4 5 6; do
		BOOT_LOG="$OUT/${CASE}-boot${B}.log"
		META_JSON="$OUT/${CASE}-boot${B}-meta.json"
		KILL_FLAG=()
		if [ "$CASE" = "B4" ] && [ "$B" -le 3 ]; then
			KILL_FLAG=("--kill-on-cmdline")
		fi
		# B1 panics in the initramfs and then hangs: stop once the panic is printed.
		STOP_FLAG=()
		if [ "$CASE" = "B1" ] || [ "$CASE" = "B5" ]; then STOP_FLAG=(--stop-on "Kernel panic - not syncing"); fi

		echo "Booting $CASE Boot $B..."
		VARS_ARG=()
		CODE_ARG=()
		if [ "$FIRMWARE" = "uefi" ]; then
			VARS_ARG=("--vars" "$CASE_VARS")
			CODE_ARG=("--code-fd" "$CODE_FD")
		fi

		python3 ci/candidate-fallback/inspector.py run-boot \
			--firmware "$FIRMWARE" \
			--disk "$CASE_DISK" \
			--seed "$TEST_BOOT_SEED" \
			--log "$BOOT_LOG" \
			--case "$CASE" \
			--boot-num "$B" \
			"${VARS_ARG[@]}" \
			"${CODE_ARG[@]}" \
			--timeout 120 \
			"${KILL_FLAG[@]}" \
			"${STOP_FLAG[@]}" \
			--meta-out "$META_JSON"

		read_disk "$CASE_DISK" "${CASE}-read-boot${B}"
	done
done

python3 ci/candidate-fallback/inspector.py evaluate \
	--firmware "$FIRMWARE" \
	--layout "$LAYOUT" \
	--out-dir "$OUT" \
	--results-file "$RESULTS"

# WO-0010 4.2, C1: the option that vintner cmdline set is on the command line of generation 2
# (built into its UKI) and not on generation 1's: the fallback image keeps the line it had
# (R04, no in-place overwrite). The manifest records each image's line; it is read after the
# operation boot and again after the sixth boot, when generation 1 has been running.
c1=PASS c1_ev=""
for r in B5-read-op B5-read-boot6; do
	for g in 1 2; do
		has=$(python3 -c 'import json,sys; print("yes" if "rootfstype=vintnertestnofs" in json.load(open(sys.argv[1]))["images"][sys.argv[2]]["cmdline"].split() else "no")' "$OUT/$r.json" "$g" 2>/dev/null || echo error)
		c1_ev="$c1_ev $r:gen$g=$has"
		if { [ "$g" = 2 ] && [ "$has" != yes ]; } || { [ "$g" = 1 ] && [ "$has" != no ]; }; then c1=FAIL; fi
	done
done
printf "C1\tB5\t%s\toption on generation 2's command line only:%s\n" "$c1" "$c1_ev" >> "$RESULTS"

echo "=================================================================="
echo "=== Test Results ($FIRMWARE) ==="
echo "=================================================================="
cat "$RESULTS"

echo "=== versions.txt ==="
cat "$VERSIONS"

# Every expected row must be present with its status: a check that never ran is a FAIL.
EXPECTED="H1:G0:PASS H9:G0:PASS H8:all:PASS C1:B5:PASS"
for c in B1 B2 B3 B4 B5; do
	for h in H2 H3 H4 H5 H6 H9; do
		EXPECTED="$EXPECTED $h:$c:PASS"
	done
	EXPECTED="$EXPECTED H7:$c:OBSERVED"
done
BAD=$(awk -F'\t' 'NR > 1 && $3 != "PASS" && $3 != "OBSERVED" {print $1 ":" $2 ":" $3}' "$RESULTS" | paste -sd ' ')
MISSING=""
for row in $EXPECTED; do
	awk -F'\t' -v r="$row" '($1 ":" $2 ":" $3) == r {f = 1} END {exit !f}' "$RESULTS" || MISSING="$MISSING $row"
done
if [ -n "$BAD" ] || [ -n "$MISSING" ]; then
	echo "ERROR: Candidate fallback test failed on checks: ${BAD:-none}; missing or not as expected:${MISSING:- none}" >&2
	exit 1
fi

echo "All $FIRMWARE candidate fallback checks passed successfully."
