# Boots that only install updates

`run.sh uefi | bios` starts an installed machine in systemd's offline update mode, as [`docs/update-boots.md`](../../docs/update-boots.md) describes. A small service stands in for the product's updater.

| Row | What must happen |
|---|---|
| 1 | An ordinary start is good and has all its tries. `vintner-update-boot.service` does not run in it. It asks for updates |
| 2 | The update start: `vintner-update-boot.service` ran before the product's service, `vintner-bless.service` did not run, and the image has all three tries |
| 3 | The manifest is byte for byte the same after it: the image was not marked as good again |
| 4 | The next start is an ordinary one |
| 5 | An update that hangs before it takes its request away, first start: the try is given back |
| 6 | The same update at the next three starts: two tries, one, none |
| 7 | The start after that is recovery A |
| 8a | A fresh machine: one image, `GOOD`, and no restart needed |
| 8 | An update start installs a newer `vintner-core` with `dpkg -i`. There is exactly one new image, `TRYING`; the running one keeps its three tries; `vintner status --json` asks for a restart with the reason `image` |
| 9 | The next start runs the new image, which becomes `GOOD`, and no restart is needed any more |
| 10 | The next update: a reset while the new image is put in place |
| 11 | The start after it is good, and `dpkg --configure -a` finishes the installation |
| 12 | Another update: a reset between unpacking and configuring the package |
| 13 | The start after it is good with the unpacked `vintner`, `dpkg --configure -a` finishes, and the new image waits for a restart |
| 14 | It starts and is good, and the health report is empty |
| 15 | The boot loaders, their settings and both recovery images are byte for byte as before row 8 |
| 16 | The last release ([`ci/previous-release`](../previous-release)) is installed over the version under test. It reads the state that this version left and publishes an image |
| 17 | That image starts, and the last release marks it `GOOD` and reports no problem |
| 18 | The version under test is installed again and publishes an image |
| 19 | That image is good too, and the files of row 15 are still the same |

Without the service row 2 fails with two tries left. If every update start got its try back, rows 6 and 7 would fail: the machine would start the hanging update for ever.

Results: `ci/out/update-boot/<firmware>/rows.tsv`; the console of each start is in `<n>.txt`.
