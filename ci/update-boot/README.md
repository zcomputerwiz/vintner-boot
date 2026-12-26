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

Without the service row 2 fails with two tries left. If every update start got its try back, rows 6 and 7 would fail: the machine would start the hanging update for ever.

Results: `ci/out/update-boot/<firmware>/rows.tsv`; the console of each start is in `<n>.txt`.
