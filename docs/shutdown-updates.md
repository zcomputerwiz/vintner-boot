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

The line that each service prints ends with the time its steps took, for example `[0.8 s]`. A recovery update writes one image of about 25 MB, twice that on a disk that starts on both firmwares. The limits in the units, 180 and 90 seconds, are there to end an update on a failing disk, not the time to expect.

If somebody holds the power button all the same, nothing is lost: see "Power cuts" in both pages.

## When an update waits

At a shutdown, both services do nothing, and say why, when

- the machine runs on batteries, all of them below 20 %, with no other supply online and none of them charging or full;
- a UPS is shutting the machine down: `/etc/killpower` (NUT's usual `POWERDOWNFLAG`) or `/etc/apcupsd/powerfail` exists;
- `/run/vintner/skip-update` exists. A product creates it when it knows better, for example when `upower` shuts the machine down for a UPS on USB, which vintner cannot see. It counts for this shutdown only.

The next shutdown tries again. What the battery reports and vintner cannot read does not stop an update. `vintner loader-update stage` and `vintner recovery-update stage` without `--at-shutdown` do not look at any of this.

Tested by `src/internal/shutdownupdate` and by rows 2a and 4a of [`ci/recovery-update`](../ci/recovery-update/README.md).
