# Vintner BGRT Plymouth Theme

The Plymouth theme that keeps the firmware's BGRT logo through kernel and userspace start-up (architecture §4 "Graphics", WP-009, and WO-0008).

## Overview

Modern UEFI platforms draw an OEM boot logo on screen during early firmware POST and register the image and its coordinates in the ACPI Boot Graphics Resource Table (BGRT).

This theme implements the Plymouth `two-step` module configured for seamless BGRT preservation:
1. **UEFI with BGRT:** When `/sys/firmware/acpi/bgrt/image` is available, Plymouth retains the OEM firmware logo directly from the framebuffer without flickering or redrawing, and positions the spinner animation at `VerticalAlignment=0.7` beneath the logo.
2. **BIOS / Non-BGRT Fallback:** On SeaBIOS, legacy BIOS, or virtual machines where BGRT is absent, Plymouth loads `bgrt-fallback.png` and centers it at the golden ratio (vertical 38.2%), matching the standard UEFI/Microsoft boot logo geometry.
3. **Password & Decryption Prompts:** Disk encryption (LUKS) passphrase prompts use `entry.png`, `lock.png`, `bullet.png`, and `capslock.png`. For legibility against unknown OEM artwork, password prompts clear the firmware logo (`DialogClearsFirmwareBackground=true`); the splash returns afterwards.

## Files and Directory Layout

Target installation path on Debian systems: `/usr/share/plymouth/themes/vintner-bgrt/`

| File | Description |
|---|---|
| `vintner-bgrt.plymouth` | Theme definition file (two-step plugin configuration) |
| `bgrt-fallback.png` | Fallback boot logo (256x256 RGBA) when ACPI BGRT is unavailable |
| `watermark.png` | Subtle branding watermark displayed at bottom center |
| `throbber-*.png` | The moving spinner (frames 0001 to 0030, one turn takes 2 seconds) |
| `progress-*.png` | The progress bar (0001 is empty, 0049 is full) |
| `32/`, `64/` | Spinner, bar and watermark for small and large screens |
| `draw.py` | Draws the spinner and the bar in the three sizes |
| `entry.png` | Password input box background |
| `lock.png` | Encryption lock symbol for password prompts |
| `bullet.png` | Password character mask bullet |
| `capslock.png` | Caps Lock active warning indicator |
| `keyboard.png` | Keyboard indicator symbol |
| `keymap-render.png` | Keymap preview / reference layout |

## The progress bar

The bar shows how far the start is, as well as that can be known. systemd tells Plymouth about each unit, and Plymouth keeps a record of when each one came (`/var/lib/plymouth/boot-duration`). In the next start it moves the bar towards the place where the same unit was last time, and by time in between. When a start hangs, the bar nearly stops.

- The first start after an installation has no record. The bar then counts on 60 seconds.
- The record is on the root file system, so the part of a start before that is mounted is counted by time too.
- The record is written when Plymouth is asked to quit (`plymouth quit`) after `plymouth-read-write.service` ran. A product that ends `plymouthd` in another way gets a bar that only counts time.
- `ProgressFunction=linear` and `ShowAnimationPercent=1.0` belong together: with Plymouth's defaults the bar runs ahead, and a fraction above 1 would ask for a picture that does not exist.

Shutdown shows the spinner without a bar.

## Sizes

The theme has three sizes of the spinner, the bar and the watermark. The initramfs hook looks at the screen when it runs (`/sys/class/drm`; the panel of a laptop first) and puts one size into the initramfs: `32/` below 1000 lines, the theme's own folder below 1400 and for an unknown screen, `64/` above. On screens with more than 192 dots per inch Plymouth doubles every picture, and the hook counts half the lines. Another monitor gets its size with the next rebuild of the initramfs. Shutdown always shows the middle size.

## Package Installation & Configuration

The `vintner-core` package automatically deploys:
1. Theme assets to `/usr/share/plymouth/themes/vintner-bgrt/` via `debian/vintner-core.install`.
2. The early initramfs hook `/usr/share/initramfs-tools/hooks/plymouth-vintner`, which includes the theme assets and the KMS DRM drivers (`simpledrm`, `bochs-drm`, `virtio-gpu`) in the initramfs.

The package does not ship `/etc/plymouth/plymouthd.conf`: Debian's `plymouth` owns that conffile (see `docs/packaging.md`). `vintner install --plymouth-theme` (WO-0010 3.2) will set `Theme=vintner-bgrt`, `ShowDelay=0` and `DeviceTimeout=8` as an administrator edit; until it exists, set them by hand.

To rebuild the initramfs after package installation:

```sh
# Update initramfs so theme and DRM drivers are included in early userspace.
# An upgrade of vintner-core does not do this: a changed theme shows after the next rebuild.
update-initramfs -u
```

## Kernel Command-Line Parameters

For flicker-free splash operation, normal UKI or BIOS boot entries should include:

```text
quiet loglevel=3 splash vt.global_cursor_default=0
```

`quiet` alone still lets the kernel's error messages through to the screen, and some PCs print one at every start that means nothing to their user, such as `x86/cpu: SGX disabled or unsupported by BIOS.` `loglevel=3` keeps those off the screen too. It must come after `quiet`, which sets the level itself. Critical messages and a kernel panic still show, and everything is in the log (`journalctl -k -b`).

Serial console output (e.g. `console=ttyS0,115200`) remains functional for automated logging and failure diagnosis while suppressing console noise on the graphical display (`console=tty0`).
