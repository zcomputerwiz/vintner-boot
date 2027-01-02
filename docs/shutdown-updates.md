# Updates at shutdown

Two services change boot files while the system stops: `vintner-recovery-update.service` ([`recovery-update.md`](recovery-update.md)) and after it `vintner-loader-update.service` ([`loader-update.md`](loader-update.md)). Most shutdowns have nothing to update, and find that out from the records without reading an image; once a week the recovery images are read and checked. Installing packages in a start of its own is another matter: [`update-boots.md`](update-boots.md). This page is for a product that shows a shutdown screen or decides about power.

## Progress

While an update is being prepared or written, `/run/vintner/update.json` exists. The file is replaced as a whole at every step and removed at the end, also after an error:

```json
{"format":1,"update":"recovery","step":2,"steps":3}
```

- `update` is `recovery` or `loader`. One shutdown can have both, one after the other.
- `step` counts from 1 to `steps`. The steps do not take equally long, so it is no percentage. For `recovery`: build and sign the image, write it, put it in place. For `loader`: sign (UEFI) or build (BIOS), write.
- There is no text to show: the wording and its language are the product's.
- A process that is killed cannot remove the file. `/run` is empty after a restart.

A reader has to keep running during the shutdown, as Plymouth does, and must not wait for the file: it appears only when there is something to do.

A service that changed something says so on the console, and the line ends with the time its steps took, for example `[0.8 s]`. An error is written there too. Everything else, such as "the recovery images are up to date" at most shutdowns or why an update waits, is for the journal only (`journalctl -b -1 -u vintner-recovery-update -u vintner-loader-update`). To have those lines on the console too, set `MaxLevelConsole=debug` in `journald.conf`. A recovery update writes one image of about 25 MB, twice that on a disk that starts on both firmwares. The limits in the units, 180 and 90 seconds, are there to end an update on a failing disk, not the time to expect.

If somebody holds the power button all the same, nothing is lost: see "Power cuts" in both pages.

## The weekly check

Once a week a shutdown reads the recovery images and the installed package as a whole, also when there is nothing to update ([`recovery-update.md`](recovery-update.md), "How damage is noticed"). The first shutdown after an installation does it too.

- **What a person sees.** The shutdown takes a little longer, with no message and no `/run/vintner/update.json`, because nothing is being changed. A disk that starts on both firmwares has about 130 MB to read, one for a single firmware about 80: one or two seconds on a hard disk that reads 100 MB a second, several on a slower or busy one. A damaged image is written again right away, and that is an update with its steps and its file.
- **When it waits.** In the cases below, like an update: a laptop on a nearly empty battery does not do it. On a battery with 20 % or more it does. A laptop that is only ever switched off on battery would otherwise never be checked.
- **Never at the end of a start that only installs updates** ([`update-boots.md`](update-boots.md)): neither service runs in such a start. The shutdown before it can be the one with the check.

## When an update waits

At a shutdown, both services do nothing, and say why in the journal, when

- the machine runs on batteries, all of them below 20 %, with no other supply online and none of them charging or full;
- a UPS is shutting the machine down: `/etc/killpower` (NUT's usual `POWERDOWNFLAG`) or `/etc/apcupsd/powerfail` exists;
- `/run/vintner/skip-update` exists. A product creates it when it knows better, for example when `upower` shuts the machine down for a UPS on USB, which vintner cannot see. It counts for this shutdown only.

The next shutdown tries again. What the battery reports and vintner cannot read does not stop an update. `vintner loader-update stage` and `vintner recovery-update stage` without `--at-shutdown` do not look at any of this.

Tested by `src/internal/shutdownupdate` and by rows 2a and 4a of [`ci/recovery-update`](../ci/recovery-update/README.md).
