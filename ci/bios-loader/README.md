# BIOS boot loader updates

`run.sh` updates GRUB on an installed BIOS machine as [`docs/loader-update.md`](../../docs/loader-update.md#bios) describes. Shutdowns are normal ones, resets are real, and a hang is a machine that writes nothing more until it is switched off.

The newer packages are the package under test with a GRUB and `grub.cfg` that say something else on the serial console, one that works and one whose first sector never returns (`ci/lib/change-payloads.py`, kinds `bios-loader` and `bios-loader-hang`).

"Unchanged" below compares every byte: of the half of the BIOS Boot Partition in use, of the boot sector and of the `grub.cfg` in use.

| Row | What must happen |
|---|---|
| 1 | A newer package, updates not switched on: the service does not run, nothing changed |
| 2 | Switched on, same package: nothing to do. The loader in use is found equal to one built again |
| 3 | Newer package: the shutdown writes the free half only. The loader in use is unchanged |
| 4 | The old loader starts the new one, which hangs; the machine is switched off |
| 5 | The next power-on comes through the old loader, unchanged. The update is given up and not tried again |
| 6 | A reset after the new loader was written and before anything asks for it |
| 7 | The next start uses the old loader; the update is removed and prepared again |
| 8 | The new loader starts the system; a reset before it is put in place |
| 9 | The next start uses the old loader and puts the new one in place. In the boot sector only the 8 bytes of the address changed |
| 10 | The new loader starts by itself |
| 11 | The next update goes into the other half; a reset between the request and the note that it was made |
| 12 | It is tried and put in place; the loader before it is unchanged |
| 13 | It starts by itself, this time through the menu (`vintner menu-timeout 1`), which passes on the half as well |
| 14 | A machine whose loader was installed before this support: left alone, although switched on |
| 15 | The report for the test on a real PC (`ci/hardware/collect.sh`), made in row 13's start: every part is there, and the host name is not |
| 16 | The boot code and the whole BIOS Boot Partition are erased: the same disk still starts through UEFI, and the report from there is right as well |

Not covered: a real BIOS ([`docs/loader-update.md`](../../docs/loader-update.md#test-on-a-real-bios-pc)). SeaBIOS starts the new loader through the same calls, but only a real one shows its own faults.
