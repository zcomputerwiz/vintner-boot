# Updating the boot loader

`vintner install` writes the boot loader on the ESP: systemd-boot, and in Secure Boot tier B also Debian's shim and MokManager. A newer `vintner-platform` package brings newer ones in `/usr/lib/vintner/payloads`. `vintner loader-update` moves them to the ESP. No old file is touched until the new ones have started the machine once. On a BIOS machine the boot loader is GRUB: see [BIOS](#bios) at the end. The rest of this page is about UEFI.

## What happens

`vintner-loader-update.service` does it without anybody asking:

1. **At shutdown or restart** it compares the ESP with the installed package. When they differ it writes the new files to `\EFI\vintner\next` (systemd-boot signed with the machine key in tiers A and B), adds the boot entry `Vintner Boot (update)`, which is not in `BootOrder`, and sets the firmware's `BootNext` to it. `BootNext` is used once, whatever comes of it.
2. **The next boot** starts the new files. When it is healthy (`vintner-bless.service` succeeded) the service copies them over the old ones, reads them back, and removes the entry and `\EFI\vintner\next`.
3. **When the new loader does not start**, the machine has to be switched off and on once if it hangs. That boot uses the old files, through `BootOrder`. The service then removes the trial and does not try the same files again. The next package is a new update.

Any boot that takes the trial's turn without going through it counts as a failure: a person who picks Windows in the firmware's menu, or a generation that fails after the new loader started. The old loader stays then, and `vintner loader-update stage --retry` tries again.

A start that does not reach `multi-user.target`, such as a product's Safe Mode, decides the trial like any other: the service belongs to `basic.target`. A start that does not reach `basic.target`, such as the rescue or emergency shell, leaves the trial unconfirmed.

Upgrading `vintner-core` leaves the service running, and starts it when it is new, so the next shutdown already does the work. Versions before this one stopped it at every upgrade, and the update came one restart later.

**Power cuts.** Before the trial has booted well, `BootOrder` leads to the old files, which are untouched. While they are replaced, `BootNext` leads to the new ones, each file is replaced by a rename, and both sets are known to start. The next healthy boot finishes what was interrupted, and removes a half-written temporary file (`.<name>-<number>` next to the file it was for). The unit tests cut the power after every step; `ci/shared-esp` does it twice for real, once in the middle of a write. A cut right after a rename can leave the space of the old file without a name; Debian's `fsck.fat` makes a file `FSCK0000.REC` of it at the next start, in the root of the ESP. Vintner leaves such files alone, because they can hold anybody's data.

## The removable path and other systems

`\EFI\BOOT` is updated only when the systemd-boot in it is vintner's. shim does not decide this, because another Debian can have the same shim there. No other system's file or boot entry is changed.

## When it does nothing

It says why, and tries again at the next shutdown:

- the battery is nearly empty, a UPS shuts the machine down, or the product asks for no update ([`shutdown-updates.md`](shutdown-updates.md));
- the machine key is not enrolled (`machine_key` in [`status.md`](status.md));
- the firmware has no boot entry for vintner, so there is nothing to fall back to (`vintner boot-entry` creates it);
- `BootNext` is set already, for example by a product that restarts into another system;
- the ESP has too little room for the new files, one more copy of the largest, and 1 MiB;
- the last boot was not healthy, or did not come through UEFI.

## Commands

| Command | What it does |
|---|---|
| `vintner loader-update status` | Says whether the boot loader is up to date; changes nothing |
| `vintner loader-update stage [--retry]` | Step 1 now. `--at-shutdown` does nothing unless the system is stopping |
| `vintner loader-update confirm` | Step 2 or 3 |

A product needs to call none of them: `vintner status --json` says how far the update is (`updates.loader`, [`status.md`](status.md)). The state between boots is in `/var/lib/vintner/loader-update.json`.

## Not covered

- `\loader\loader.conf` stays, because it holds the menu timeout.
- A firmware that ignores `BootNext`, or deletes boot entries that are not in `BootOrder`, never tries the update: the old loader stays and the update is given up. Real firmware is WO-0010 6.1.
- A revocation (`dbx`, SBAT) that reaches the firmware before the new loader does.
- `kexec` and soft reboots do not go through the firmware: the update waits for the next real restart.

Tested by `src/internal/loaderupdate` and by rows 10 to 16 of [`ci/shared-esp`](../ci/shared-esp/README.md), with Secure Boot off and with tier B; with Secure Boot off the trial is a start into a target without `multi-user.target`.

## BIOS

**Switched off by default**, until it has passed on a real BIOS PC. The file `/etc/vintner/bios-loader-update` (empty) switches it on, from the next boot on. Without it the service does not run on a BIOS machine, and `stage` says that it is switched off.

A BIOS has no `BootNext`: it always starts the boot sector. So the loader in use tries the new one itself.

- The BIOS Boot Partition has two halves, `a` and `b`. Each has room for one GRUB, and each has its own `grub.cfg` on boot storage: `/grub/grub.cfg` and `/grub/grub-b.cfg`. `vintner install` uses half `a`.
- The last sector of a half is a boot sector that starts the GRUB in it.
- The disk's own boot sector holds the address of the half in use.

What happens:

1. **At shutdown** the new GRUB and its `grub.cfg` are written to the half that is not in use, and read back. Then `VINTNER_LOADER` in `grubenv` names the boot sector of that half.
2. **At the next start** the old GRUB removes `VINTNER_LOADER` from `grubenv` and only then starts that boot sector. If it cannot remove it, it does not start it. The kernel command line says which GRUB started the system (`vintner.loader=a` or `b`).
3. **After a healthy boot through the new one** the address in the disk's boot sector is changed to the new half: 8 bytes, in one write of one sector. Nothing else in that sector changes, and the old GRUB stays in its half until the update after this one.
4. **When the new one hangs**, switching the machine off and on starts the old one, because the request is gone. The update is then given up like one on UEFI; `vintner loader-update stage --retry` tries it again.

While Shift is held at the start, the menu comes from the old GRUB and the trial waits for the next start.

**Machines installed before this existed are left alone.** Their GRUB cannot start another one and does not set `vintner.loader=`, and without that option on the running kernel's command line nothing is written, switched on or not. `vintner install` adds the support to new installations; it changes nothing at a start as long as no update is waiting.

It also does nothing, and says why, when the last boot was not healthy, the next boot is meant for something else (`vintner next-boot`), `grubenv` has no room, the new GRUB does not fit into half of the partition, or the disk's boot sector does not start one of the two halves (another system's loader).

**Power cuts.** The half in use is never written. A cut before step 2 leaves the old GRUB in use, and the update is prepared again. The one write that a cut could spoil is the boot sector in step 3: vintner relies on the disk writing one 512-byte sector whole or not at all, as it does for `grubenv` ([`INTERFACE.md`](../firmware/bios/INTERFACE.md)) and as every installer does for the boot sector.

**Not covered:** the boot code in the disk's boot sector itself (GRUB's `boot.img`, 440 bytes) stays the installed one, because nothing could try a new one. A machine whose disk also starts through UEFI updates the loader of the firmware that started it.

The state between boots is in `/var/lib/vintner/bios-loader-update.json`. Tested by `src/internal/biosloader`, where the disk refuses any write to the half in use and the power is cut after every step, and by [`ci/bios-loader`](../ci/bios-loader/README.md).

### Test on a real BIOS PC

To be done before this is switched on by default. [`real-pc-test.md`](real-pc-test.md) has the same steps for a person who does not know Linux (part 3), after a test of the UEFI and the legacy start. The PC must have been installed with a vintner that has this support: `grep vintner.loader= /proc/cmdline` prints a line. Make two test packages from its `vintner-platform` package with `ci/package/test-update-deb.sh <vintner-platform.deb> <out dir> <kind>`, of the kinds `bios-loader` and `bios-loader-hang`. Have a rescue stick at hand.

1. `touch /etc/vintner/bios-loader-update`, restart. `vintner loader-update status` says "up to date".
2. Install the `bios-loader-hang` package, restart. The screen stays dark: that is the hang. Switch the PC off and on: it starts, `/proc/cmdline` still says `vintner.loader=a`, and `journalctl -b -u vintner-loader-update` says that the old boot loader stays.
3. Install the `bios-loader` package, restart. The PC starts; `/proc/cmdline` says `vintner.loader=b` and the journal says that the new boot loader is in place.
4. Switch off, wait, switch on: `/proc/cmdline` still says `vintner.loader=b`.
5. Install the normal package again, restart twice: `/proc/cmdline` says `vintner.loader=a`.
