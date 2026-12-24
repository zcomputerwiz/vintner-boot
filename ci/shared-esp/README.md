# An ESP that other systems use

`run.sh` proves that `vintner install` can share an ESP (R13; [layout 4](../../examples/disk-layouts/README.md)): other systems' files stay as they are, and those systems still start.

The installer runs inside a Debian 13 guest that OVMF started, so it writes real UEFI boot entries. The ESP is 100 MiB, the size Windows Setup makes. It holds `\EFI\Microsoft\Boot`, a `\EFI\BOOT\BOOTX64.EFI` from Windows and `\EFI\debian`, and the firmware has a boot entry for each system. The disk is a virtio disk. Secure Boot is off in `own` and `other`.

| Scenario | `\EFI\debian` is |
|---|---|
| `own` | the stock loader of the system that is converted |
| `other` | another Debian's with an unsigned GRUB: only `grubx64.efi`, no `grub.cfg` that says whose it is. The converted system has `shim-signed` installed, whose removal script runs `grub-install` when it finds `\EFI\debian` |
| `secure-boot` | a real second Debian's, on its own partition, with Debian's own signed shim and GRUB; its `grub.cfg` names a filesystem that the converted system does not have. Secure Boot is on from the start with Microsoft's certificates in `db`, as on a PC as sold; vintner is installed with `--secure-boot B` and the machine key is loaded in MokManager |
| `removable` | the stock loader of the system that is converted, signed. The other Debian is the real one of `secure-boot`, but has only `\EFI\BOOT`, as `grub-install --removable` makes it: the same shim and GRUB, byte for byte, and a `grub.cfg` that names its own filesystem. There is no Windows. Secure Boot and tier B as in `secure-boot` |
| `again` | absent, and there is no other system. An earlier vintner installation, tier B, left `\EFI\vintner` and `\EFI\BOOT`, signed with another machine key |
| `confirm-first` | the stock loader of the system that is converted, as in `own`: Debian's own signed shim and GRUB, which start the machine until vintner is installed. Secure Boot is on from the start. The machine key is confirmed first, and `vintner install --secure-boot B` runs after that ([`docs/secure-boot.md`](../../docs/secure-boot.md) §8.4) |

| Row | Pass when |
|---|---|
| 0 | `secure-boot` and `removable`: with two Debian systems on the disk and no `--root-partuuid`, `vintner install` refuses (L7) |
| 0b | All with Secure Boot: with Secure Boot on and no `--secure-boot`, `vintner install` refuses, and the ESP, boot storage, packages and boot entries are unchanged |
| 0c | `other` only: a first `vintner install` without UEFI variables, as when the installer was started in BIOS mode, exits 0, makes no boot entry, keeps the stock packages and ends with a warning. The rows after it test what the warning advises: the same command with `--resume`, now with UEFI variables |
| 0d | `confirm-first` only, as the rows to 0h: started by its own shim and GRUB with Secure Boot on, `vintner secureboot request` makes the key and writes the request |
| 0e | The person chooses Continue boot in MokManager: Debian starts, and the same key is requested again |
| 0f | The same after a wrong password three times |
| 0f2 | The same after the machine was switched off at the menu |
| 0g | Until then nothing on the ESP has changed |
| 0h | The person confirms: Debian starts, and the command says the certificate is in shim's list already |
| 1 | `vintner install` exits 0 |
| 2 | `BootOrder` starts with the vintner entry |
| 3 | the converted system's stock loader packages are purged |
| 4 | every file that is not vintner's has the same hash as before (`own`, `removable` and `confirm-first`: except `\EFI\debian`, which is gone) |
| 4a | `secure-boot` only: `vintner status` says the machine key is `pending`; in rows 5 and 7 it says `enrolled` |
| 4b | `secure-boot` only: the machine is switched off at MokManager's menu, which loses the request. The person then loads the certificate from the ESP, as vintner's printed steps say, and it is in shim's list. (`removable`, `again`, `confirm-first` and [`ci/secure-boot-b`](../secure-boot-b/README.md) type the password) |
| 4c | `confirm-first` only: the installation kept the key that was confirmed, wrote no request, and `vintner status` says `enrolled` |
| 5 | the next start boots generation 1, and it is blessed `GOOD`; `secure-boot`: with Secure Boot on and no health report about it |
| 6 | Not `removable` or `again`: Windows' boot entry starts Windows' loader |
| 7 | the start after that boots vintner again |
| 8 | `other`: the other Debian's boot entry starts its loader; `secure-boot` and `removable`: that Debian boots from its own root with Secure Boot on |
| 8a | `again` only: `\EFI\BOOT\BOOTX64.EFI`, which firmware uses that lost its boot entries, starts the new installation with Secure Boot on |
| 9 | as row 4, after all the starts |
| 10 | `own` and `secure-boot` only, as the rows to 16 ([`docs/loader-update.md`](../../docs/loader-update.md)): at shutdown, with the installed package, the boot loader is up to date |
| 11 | With a newer package, the shutdown prepares the trial of its boot loader |
| 12a | The machine is switched off while it writes the new loader to the ESP: a temporary file is left there |
| 12 | (`own`: a start like Safe Mode, without `multi-user.target`, as row 13) The machine is reset while the new loader replaces the old one |
| 13 | The next boot finishes the update, and no temporary file is left on the ESP |
| 14 | The boot after it starts the new loader through vintner's own entry, and nothing of the trial is left |
| 15 | A package whose loader never returns: its trial hangs |
| 16 | The next power-on starts the loader that works; the bad one is removed and not tried again |

**Stand-ins.** In `own` and `other`, Windows and the other Debian are kernels whose command line names the system; they have no root, so they print that line and reset. What the row proves is which file the firmware starts and that nothing changed it. In `secure-boot` the other Debian is real, and Windows is a stand-in signed with a test key that is in `db`, unless there is an ISO.

**A real Windows, locally.** With `WINDOWS_ISO=<a Windows 11 installation image>`, `secure-boot` starts Windows PE from that image through Microsoft's own signed boot manager on the shared ESP. Windows PE itself reports that Secure Boot is on. The ESP is 800 MiB then, because Windows PE has to lie on it. Nothing is installed and nothing from the image is in this repository, so CI does not run this. Last run 2026-12-22 with Windows 11 build 26100.9457: all rows PASS.

Not covered: an installed Windows (which can put its own entry first again; `vintner bless` reports that and `vintner boot-entry` repairs it), BitLocker, real firmware, and tier A on a shared ESP. QEMU starts the kernel that runs the installer directly, so it is signed with a test key in `db` and does not come through shim.

Run it with `ci/shared-esp/run.sh`, or one scenario with `ci/shared-esp/run.sh other`. Results are in `ci/out/shared-esp/results.tsv`.
