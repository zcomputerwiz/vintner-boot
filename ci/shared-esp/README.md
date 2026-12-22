# An ESP that other systems use

`run.sh` proves that `vintner install` can share an ESP (R13; [layout 4](../../examples/disk-layouts/README.md)): other systems' files stay as they are, and those systems still start.

The installer runs inside a Debian 13 guest that OVMF started, so it writes real UEFI boot entries. The ESP is 100 MiB, the size Windows Setup makes. It holds `\EFI\Microsoft\Boot`, a `\EFI\BOOT\BOOTX64.EFI` from Windows and `\EFI\debian`, and the firmware has a boot entry for each system. The disk is a virtio disk, and Secure Boot is off.

| Scenario | `\EFI\debian` is |
|---|---|
| `own` | the stock loader of the system that is converted |
| `other` | another Debian's: its `grub.cfg` names a filesystem that the converted system does not have. The converted system has `shim-signed` installed, whose removal script runs `grub-install` when it finds `\EFI\debian` |

| Row | Pass when |
|---|---|
| 1 | `vintner install` exits 0 |
| 2 | `BootOrder` starts with the vintner entry |
| 3 | the converted system's stock loader packages are purged |
| 4 | every file that is not vintner's has the same hash as before (`own`: except `\EFI\debian`, which is gone) |
| 5 | the next start boots generation 1, and it is blessed `GOOD` |
| 6 | Windows' boot entry starts Windows' loader |
| 7 | the start after that boots vintner again |
| 8 | `other` only: the other Debian's boot entry starts its loader |
| 9 | as row 4, after all the starts |

**Stand-ins.** Windows and the other Debian are kernels whose command line names the system; they have no root, so they print that line and reset. What the row proves is which file the firmware starts and that nothing changed it. Not covered: a real Windows (which can put its own entry first again; `vintner bless` reports that and `vintner boot-entry` repairs it), real firmware, and Secure Boot on a shared ESP.

Run it with `ci/shared-esp/run.sh`, or one scenario with `ci/shared-esp/run.sh other`. Results are in `ci/out/shared-esp/results.tsv`.
