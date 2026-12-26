# Boots that only install updates

A product can install packages with nothing else running: it asks for systemd's offline update mode ([`systemd.offline-updates(7)`](https://www.freedesktop.org/software/systemd/man/257/systemd.offline-updates.html)) by making the link `/system-update` and restarts. The next start goes to `system-update.target` in place of the desktop, the product's update service does its work there, and the machine restarts again.

Such a start never reaches `boot-complete.target`, so `vintner-bless.service` does not run in it. The boot loader took a try from the image all the same. `vintner-update-boot.service` gives it back.

## What the service does

It runs `vintner bless --update-boot` in every start that goes to `system-update.target`:

- The try of **this** start goes back to the image. A failed start before it stays counted.
- The image is **not** marked `GOOD`, and nothing else in the manifest changes. Installing packages shows nothing about whether the desktop starts.
- An image that is `FAILED` stays without a try, also when somebody chose it in the menu.
- In a variant ([`variants.md`](variants.md)), where nothing was counted, nothing changes.
- **Only one update start between two good ones gets its try back.** An update that hangs before it takes `/system-update` away starts again at every switch-on. The first of these starts is free and the next ones cost a try each, so with the usual three tries the fifth start is the next image or recovery. The mark for this is `/var/lib/vintner/update-boot`; the next good start removes it.

If the service itself fails, the update goes on, and the start costs a try.

## What a product's update service must do

- Order itself after `system-update-pre.target`, as the systemd page says. `vintner-update-boot.service` is finished then. This matters: installing a kernel looks at the counters too, and an image without a try left is recorded as `FAILED`.
- Remove `/system-update` **first**, before it changes anything. A power cut during the update then leads to an ordinary start and not to the same update again.
- Restart when it is done, also after an error.

After a power cut the packages can be half installed. The next start works all the same: the images that were there are not touched until the new one is complete. In that start the product runs `dpkg --configure -a`, which also publishes the image that was cut off, and it finds the restart for it in `vintner status --json` (`restart`, [`status.md`](status.md)).

A product that needs two update starts in a row can have them: the second one costs a try, and the good start after it gives all of them back.

## Packages changed from the recovery image

A product's recovery can change packages of the installed system in a chroot, for example to remove the last update. The hooks of the packages run there too, but `vintner publish` does nothing when the running kernel was started as a recovery image (`vintner.recovery=` on its command line): it says so and exits 0, so that no package fails.

The images on boot storage stay as they were. They hold the kernel and the initramfs from before the change, so:

- Remove no kernel, no headers and no DKMS package this way. The image that starts next would not find its modules.
- After the next good start the product runs `vintner publish --hook initramfs --kernel <version>` once for each installed kernel. It publishes a new image for the newest one of the flavour that boots when its initramfs differs, and does nothing otherwise. Without `--hook` it would make the kernel it is given the one that boots by default.

Tested by `src/cmd/vintner` (`TestUpdateBoot…`) and by [`ci/update-boot`](../ci/update-boot/README.md), on UEFI and BIOS.
