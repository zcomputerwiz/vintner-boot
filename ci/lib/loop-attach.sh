#!/usr/bin/env bash
# SPDX-License-Identifier: GPL-2.0-or-later
# Attaches a partitioned disk image to a loop device, waits until every
# partition can be read, and prints the device.
#
#   LOOP=$(ci/lib/loop-attach.sh [-r] IMAGE)
#
# "losetup -P" returns before udev has probed the new device. Until then a
# partition's node can be missing, and blkid on it exits 2 without a message.
# A node left from another device can also carry the name; its number differs.
set -euo pipefail

image=${*: -1}
want=$(sudo sfdisk -d "$image" | grep -c 'start=' || true)
if [ "$want" = 0 ]; then
	echo "loop-attach: $image has no partitions" >&2
	exit 1
fi

dev=$(sudo losetup -P -f --show "$@")
name=${dev#/dev/}
for _ in $(seq 50); do
	sudo udevadm settle 2>/dev/null || true
	have=0
	for p in "/sys/class/block/$name/$name"p*; do
		if [ "$(stat -c %Hr:%Lr "/dev/${p##*/}" 2>/dev/null)" = "$(cat "$p/dev" 2>/dev/null)" ] &&
			sudo dd "if=/dev/${p##*/}" of=/dev/null bs=512 count=1 status=none 2>/dev/null; then
			have=$((have + 1))
		fi
	done
	if [ "$have" = "$want" ]; then
		echo "$dev"
		exit 0
	fi
	sleep 0.2
done
echo "loop-attach: only $have of $want partitions of $image are ready on $dev" >&2
sudo losetup -d "$dev" || true
exit 1
