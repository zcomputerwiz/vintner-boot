# Updating the recovery images

A machine has two recovery images on boot storage: recovery A, which starts when every ordinary image has failed, and recovery B, the backup. `vintner install` writes both. A newer `vintner-platform` package brings a newer recovery kernel and initramfs in `/usr/lib/vintner/payloads/recovery`, and `vintner recovery-update` moves them to boot storage (architecture §8, "Recovery freshness").

## What happens

Nothing starts a recovery image only to try it: it would put a person into a rescue shell. So the two slots take turns, and there is always one that is older than the newest package or that has started on this machine.

`vintner-recovery-update.service` does this at shutdown or restart, one slot at a time:

1. **Recovery A gets the new version.** The backup keeps the one it has. A also gets all its boot tries back.
2. **The backup follows once that version has started here.** A recovery image that starts and finds boot storage records its version there. The next shutdown of the ordinary system then writes the same version to the backup.

On most machines recovery never starts, so the backup keeps an older version. That is intended. The new recovery A has not been proven there, and if it does not start in three tries, the backup does.

The version of a recovery image is the build date and a hash of what is in it. Two builds of the same package release with the same content have the same version, and nothing is written. A release with a new date in `debian/changelog` has a new version even when the content is the same.

## What protects the images

- A slot is written only while the other one is intact. If the backup is damaged, it is written first. If recovery A is damaged, it is written again from the package.
- **How damage is noticed.** A slot that is missing, or whose UEFI image has another size, is seen at the next shutdown. Damage that leaves the size as it was is seen when the images are read as a whole. A shutdown does that before it writes anything, and otherwise once a week (`/var/lib/vintner/recovery-checked` has the time of the last one that found both in order): it takes seconds on a hard disk, and most shutdowns have nothing to update. `vintner recovery-update stage` and `status` without `--at-shutdown`, and `vintner status --verify`, always read them.
- The new files are written and read back in `/vintner/recovery-next`, where no loader looks, and then renamed into place. On BIOS a slot is a directory: between two renames it is missing, and GRUB goes on to the other slot.
- **Power cuts.** The other slot is untouched at every step. The next shutdown finishes the update. Until then `vintner reconcile` and the health report can call the slot invalid, because its record is written last.
- **Settings.** The title and the kernel options that the product chose at install (`--recovery-title`, `--recovery-cmdline-a`, `--recovery-cmdline-b`) are taken over from the slot, or from the other one when the slot is damaged. In Secure Boot tiers A and B they are taken only from an image that the machine key signed, because boot storage is not protected and the new image gets signed. Both images are signed with the machine key, so nothing has to be confirmed again.

## The keyboard layout

Recovery needs the keyboard layout when it asks for the passphrase of an encrypted root, and it cannot read the system's settings before that. So `vintner install`, and then `vintner recovery-update stage` at every shutdown, copy the layout of `/etc/default/keyboard` (`XKBLAYOUT`, `XKBVARIANT`) to `/vintner/state/recovery-keymap` on boot storage when it differs. It is only a name; the layouts themselves are in the recovery image. A product that keeps its keyboard setting elsewhere has to write that file too, as Debian's own tools do, or set `vintner.keymap=` ([`recovery/BUILDING.md`](../recovery/BUILDING.md)).

Boot storage is not protected, so somebody with access to the disk can change the name. That gives them another layout, and nothing else. Recovery images built before this feature do not read the file.

## When it does nothing

It says why, and tries again at the next shutdown:

- the battery is nearly empty, a UPS shuts the machine down, or the product asks for no update ([`shutdown-updates.md`](shutdown-updates.md));
- the next boot is meant for the recovery image (`vintner next-boot recovery`): it is not replaced by one that has not started yet;
- the backup has the new version already and it has not started yet, which happens after a damaged backup was replaced;
- boot storage has too little room for one more recovery image and 4 MiB;
- the last boot was not healthy (`vintner-bless.service` failed): the next one may need recovery.

If both images are damaged there are no settings to take over, and the command fails and says so.

## Commands

| Command | What it does |
|---|---|
| `vintner recovery-update status` | Says whether the images are up to date and what is due; changes nothing |
| `vintner recovery-update stage` | Writes the slot that is due now. `--at-shutdown` does nothing unless the system is stopping |

A product needs to call neither. `vintner status --json` has the versions of both images (`recovery`) and says how far the update is (`updates.recovery`, [`status.md`](status.md)). The version that started is in `/vintner/state/recovery-a-started` and `recovery-b-started` on boot storage; recovery images built before this feature do not write it.

Upgrading `vintner-core` leaves the service running, and starts it when it is new, so the next shutdown already does the work. Versions before this one stopped it at every upgrade, and the update came one restart later.

## Not covered

- A newer `systemd-stub` in an otherwise unchanged recovery image, when only the build machine's copy is newer: the version covers the stub that `recovery/build.sh` downloads.
- Changes to the product's title or options after the install.

Tested by `src/internal/recoveryupdate` and by [`ci/recovery-update`](../ci/recovery-update/README.md), on BIOS and on UEFI with Secure Boot on.
