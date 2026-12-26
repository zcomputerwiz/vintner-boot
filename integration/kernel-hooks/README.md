# Kernel Hooks

Hooks installed into Debian's `/etc/kernel/postinst.d/zz-vintner` that trigger the publisher (`vintner publish --hook kernel --kernel "$1"`, architecture §6). Thin POSIX `sh` shims, per the ADR-0002 recommendation (§16).

## Which kernel a hook publishes

A new generation boots first, and hooks run for every kernel that a package touches, so without a rule the last hook to run would decide what the machine starts. Debian has several flavours of one kernel version (`amd64`, `cloud-amd64`, `rt-amd64`), and one `apt upgrade` updates all that are installed. So every hook passes `--hook kernel`, `--hook initramfs` or `--hook modules`, and `vintner publish` leaves out what would change the flavour or go back to an older kernel (`src/internal/publish/flavour.go`):

- **The flavour that is kept** is the one of the image that boots by default: the newest generation that is not `FAILED`, so a machine that fell back from a flavour that does not start stays on the one that does. It is kept while a kernel of it is installed.
- **A kernel package** of that flavour is published. One of another flavour is published only when it is new on the machine (no other kernel and no image of the flavour, and not an upgrade of the same package): somebody has just installed it to use it.
- **An initramfs** is published for the newest installed kernel of the flavour. **A module change** is published for that one, and for the kernel that boots by default.
- **`vintner publish --kernel <abi>` without `--hook`** is somebody's own wish: it makes that kernel the one that boots by default, with a new generation even when the kernel has an unchanged image that another one hides. The flavour is kept from then on.

A hook that publishes nothing says so, with the command that starts that kernel. The other flavour stays installed, and an image it already has stays on boot storage until garbage collection, but it gets no new one from updates.

## Why No `postrm.d` Hook

There is intentionally no hook installed in `/etc/kernel/postrm.d`.

Published images are copies on boot storage, so removing a kernel package does not remove its image, and there is nothing for a removal hook to do. The next `vintner publish` flags an image whose module tree is gone as `stale` (step 12), and garbage collection (step 13) then keeps a `GOOD` image of a different ABI as the fallback (`schema/state-machine.md`). The `APT::NeverAutoRemove` list (step 14) keeps `apt autoremove` from removing the kernels of retained images in the first place.

## DKMS (WO-0010 5.3)

A DKMS build changes the module tree of a kernel that already has an image, and `vintner publish` treats that as a change: it publishes a new generation that records the tree ([`docs/secure-boot.md`](../../docs/secure-boot.md) §9.3). Three things make publish run:

- **A new kernel.** `/etc/kernel/postinst.d/dkms` runs before `initramfs-tools` and `zz-vintner` (`run-parts` order), so the modules exist when `zz-vintner` publishes.
- **`dkms install`, `remove`, `unbuild`, `uninstall`.** `integration/dkms/vintner-publish.conf` is a DKMS `framework.conf.d` drop-in with `post_transaction`, which runs `integration/dkms/dkms-post-transaction <kernelver>`. It does nothing while a kernel package's `prerm` or `postrm` runs, publishes only for the newest installed kernel of the flavour that boots and for the kernel that boots by default already ("Which kernel a hook publishes"), and never fails DKMS: a failed publish is reported on stderr, and the health report shows the image as out of date.
- **A linux-headers package.** DKMS builds with `dkms autoinstall` there, and dkms 3.2.2 does not run `post_transaction` after `autoinstall`. `integration/header-hooks/zz-vintner` is installed as `/etc/kernel/header_postinst.d/zz-vintner`, which `linux-run-hooks` runs after DKMS's own hook in that directory. It runs the same script, so it never fails the headers package and publishes for the same kernels only.
