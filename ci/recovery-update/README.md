# Recovery image updates

`run.sh uefi | bios` updates the recovery images of an installed machine as [`docs/recovery-update.md`](../../docs/recovery-update.md) describes. On UEFI Secure Boot is on, with the machine key in `db` (tier A). The disk has both firmwares' files, so each run also replaces the other's.

The newer package is the package under test with another recovery version (`ci/lib/change-payloads.py`). Shutdowns are normal ones, and every start of a recovery image is a real one that checks itself and records its version.

| Row | What must happen |
|---|---|
| 1 | Somebody asked for recovery at the next boot: the shutdown leaves the images alone. The service was started by the boot |
| 1b, 5b, 11b | `vintner status --json` tells a product the state of the update and whether a restart helps: `waiting`, `trial`, `current` ([`docs/status.md`](../../docs/status.md)) |
| 1c | `vintner status` reads less than 40 MB from the disk; the images on boot storage are more than 100 |
| 1a | The keyboard layout, which was set after the install, is on boot storage since that shutdown |
| 2 | The installed recovery A starts |
| 2b | It uses that layout |
| 2a | On a battery at 7 % the update waits, and recovery A is byte for byte the same |
| 3 | A reset in the middle of the update (UEFI: the new image is in place and not recorded; BIOS: slot A is missing); the backup is byte for byte the same |
| 4 | The next shutdown finishes it, and the backup is still the same |
| 4a | Another process sees `/run/vintner/update.json` during it, and sees it disappear ([`docs/shutdown-updates.md`](../../docs/shutdown-updates.md)) |
| 4b | In the same start `vintner-core` was upgraded, from a version without the two units of the updates: they and `vintner-bless.service` are active (on BIOS without the loader's, which is for UEFI only), so row 4 needs no further restart |
| 5 | The backup waits, because the new version has not started |
| 6 | The new recovery A starts |
| 7 | The next shutdown gives the backup the new version |
| 8 | The manifest has the new version for both |
| 9 | Recovery A was deleted: the new backup starts |
| 10 | The shutdown after it writes recovery A again, with the backup's settings |
| 11 | Everything is up to date |
| 12 | The rewritten recovery A starts |
| 13 | A few bytes in the middle of the backup are changed: a usual shutdown does not read it and leaves it. With journald's own settings nothing of it is on the console |
| 13a | The journal says that the images are up to date |
| 14 | The last check is made to look old: the next shutdown reads the images and writes the backup again. The console says so, with journald's own settings |

Results: `ci/out/recovery-update/<firmware>/rows.tsv`; the console of each start is in `<n>.txt`.
