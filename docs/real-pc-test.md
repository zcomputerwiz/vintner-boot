# The test on a real PC

Everything vintner does has run in virtual machines only. This page is the test on a real PC (WO-0010 6.1), written for a person who does not know Linux. A product puts its own name and the name of its USB stick into it.

**The PC must hold nothing that is still needed.** Setup erases the disk.

There are three parts. Each one is useful alone, and you can stop after any step.

| Part | What it shows | What can go wrong |
|---|---|---|
| 1. UEFI | Start, menu key, recovery, power cuts, a new boot loader | An update of the boot loader hangs on purpose: off and on again |
| 2. Legacy start | The same PC started the old way (BIOS) | The PC does not start this way: change the setting back |
| 3. New BIOS boot loader | The one part that has never run on a real PC | See [Getting the PC back](#getting-the-pc-back). **Ask before you start this part** |

## For the person who prepares the stick

- [`ci/hardware/collect.sh`](../ci/hardware/collect.sh), and four folders with one package each: `loader`, `loader-hang`, `bios-loader` and `bios-loader-hang`. Each package is made with `ci/package/test-update-deb.sh <vintner-platform.deb> <folder> <kind>` from the `vintner-platform` package that Setup installs. That package itself goes into a fifth folder, `normal`.
- The stick needs a part that the installed system can write to: the report is written beside `collect.sh`. `-o FILE` names another place.
- `collect.sh` only reads. It leaves out serial numbers, network addresses and the name of the PC. The file still says which PC model it is, and lists the files of the boot partitions.
- With Secure Boot on, vintner signs the test boot loaders of part 1 with the key of that PC, like every update.

## Before you start

You need the USB stick, a phone for photos, a clock with seconds, and about two hours.

**Stop, take a photo and ask** when

- the PC does not start two times in a row, although you switched it off and on,
- the screen asks a question that is not on this page,
- a line begins with `NOT written` or `dpkg: error`.

**Switching off** below means: hold the power button until the PC is off (about 5 seconds, sometimes 10), then wait 10 seconds.

**Typing a command.** Put the stick in, open the folder on the stick, and open a terminal window in that folder. Type the line exactly as it is here, then press Enter. `sudo` asks for your password the first time; nothing shows while you type it.

**The report.** After many steps you type a line like this one:

```
sudo bash collect.sh 1 first start
```

It works for up to a minute, and then says `Written: "1 first start", in …/vintner-report.txt (1 reports so far)`. The number grows by one each time. Everything goes into that one file, so in the end you hand over one file and your photos.

Write down on paper, for each step: **what you saw**, and the **seconds** where the step asks for them.

## Part 1: UEFI

**Step 0. Look at the firmware settings.** Switch the PC on and press the key for its settings (often F2, F1, F10, Esc or Del). Take a photo of each page. Look for `Secure Boot`, and for `Legacy`, `CSM` or `Boot Mode`. Change nothing. Then install from the stick as usual, and write down **how many minutes Setup takes**.

**Step 1. First start.** When you see the desktop for the first time:

```
sudo bash collect.sh 1 first start
```

**Step 2. Start with a clock.** Shut the PC down normally and wait 10 seconds. Switch it on and count the seconds until the logon screen. A film with the phone is best. Write down everything that appears before it: the maker's logo, a black screen, text, flicker. Then:

```
sudo bash collect.sh 2 cold start
```

**Step 3. The menu key.** Restart, and press F8 again and again from the moment the screen goes dark. A menu with the name of the system should appear. If the maker's own menu appears instead, or none, write that down and try the space bar. Press Enter on the first line. Then:

```
sudo bash collect.sh 3 menu key
```

**Step 4. Recovery.** Take the stick out after typing this:

```
sudo vintner next-boot recovery
```

Restart. The recovery starts instead of the desktop. It should not say that the system was not found. If it shows a command line, there is a line with `root: mounted (read-only: yes)`. Type a few letters: do they appear? Take a photo. Switch off, switch on: the desktop comes back by itself. Put the stick in:

```
sudo bash collect.sh 4 after recovery
```

**Step 5. A start that is cut off.** Restart. When the picture of the starting system shows, switch off. Switch on, let it start:

```
sudo bash collect.sh 5 after a cut start
```

**Step 6. A crash.** Save everything first. This line stops the PC at once, on purpose:

```
sync; echo c | sudo tee /proc/sysrq-trigger
```

The picture freezes or the screen goes dark. Do nothing for 3 minutes. Write down whether the PC restarts by itself, and after how many seconds. If not, switch off and on. Then:

```
sudo bash collect.sh 6 after a crash
```

**Step 7. A new boot loader.** Type the first line, then restart. The PC starts as always:

```
sudo dpkg -i loader/*.deb
sudo bash collect.sh 7a new boot loader
```

Restart once more:

```
sudo bash collect.sh 7b new boot loader, second start
```

**Step 8. A boot loader that hangs.** Type the first line, then restart:

```
sudo dpkg -i loader-hang/*.deb
```

The PC now stops before the system starts: the screen stays dark or shows the maker's logo. **That is right.** Wait 6 minutes and write down whether it restarts by itself. If not, switch off and on. It must start as always now. Then:

```
sudo bash collect.sh 8 after the hang
```

**Step 9. Back to normal.** `dpkg` says that it is downgrading; that is right. Type the first line, restart **two times**, then the second line:

```
sudo dpkg -i normal/*.deb
sudo bash collect.sh 9 back to normal
```

Part 1 is done. Hand over the file and the photos.

## Part 2: the legacy start

Only when step 0 showed a setting like `Legacy`, `CSM` or `Boot Mode`. Setup installed both ways to start, so nothing is installed again.

**Step 10. Change the setting.** In the firmware settings, switch Secure Boot off, and switch the legacy start on; choose `Legacy only` or `Legacy first` when there is a choice. Take a photo **before and after**. Save and restart.

If the PC says that it finds nothing to start (`No bootable device`, `Operating System not found`), take a photo, change the settings back as in your first photo, and stop here. That is a result too.

**Step 11. First legacy start.** Then:

```
sudo bash collect.sh 11 legacy start
grep -c vintner.loader=a /proc/cmdline
```

The second line must answer `1`. If it answers `0`, the PC still started through UEFI: look at the settings again.

**Step 12. With a clock**, as step 2, then `sudo bash collect.sh 12 legacy cold start`.

**Step 13. The menu key.** It is **Shift** here: hold it from the moment you switch on until the menu appears. Press Enter on the first line. Then `sudo bash collect.sh 13 legacy menu key`.

**Step 14. Recovery and a start that is cut off**, as steps 4 and 5, then `sudo bash collect.sh 14 legacy recovery and cut start`.

Part 2 is done. Hand over the file. **Do not go on before somebody has looked at it and said yes.**

## Part 3: a new BIOS boot loader

This is switched off on every PC, and the first step switches it on for this one only. Read [Getting the PC back](#getting-the-pc-back) first.

**Step 15. Switch it on.** Type the first line, restart, then the others. The last one must say `the boot loader is up to date`:

```
sudo touch /etc/vintner/bios-loader-update
sudo bash collect.sh 15 switched on
sudo vintner loader-update status
```

**Step 16. A boot loader that hangs.** Type the first line, then restart:

```
sudo dpkg -i bios-loader-hang/*.deb
```

The screen stays dark. **That is right.** Wait one minute, then switch off and on. **It must start as always now.** If it does not, switch off and on once more; if that does not help either, stop: [Getting the PC back](#getting-the-pc-back). When it has started:

```
sudo bash collect.sh 16 after the legacy hang
```

**Step 17. A boot loader that works.** Type the first line, then restart. The PC starts as always:

```
sudo dpkg -i bios-loader/*.deb
sudo bash collect.sh 17a new legacy boot loader
```

Now shut down normally, wait 10 seconds, and switch on:

```
sudo bash collect.sh 17b new legacy boot loader, second start
grep -c vintner.loader=b /proc/cmdline
```

The last line must answer `1`: the PC starts with the new boot loader.

**Step 18. Back to normal.** Type the first line, restart **two times**, then the others. The last line must answer `1`:

```
sudo dpkg -i normal/*.deb
sudo bash collect.sh 18 legacy back to normal
grep -c vintner.loader=a /proc/cmdline
```

**Step 19. Switch it off again**, and hand over the file:

```
sudo rm /etc/vintner/bios-loader-update
```

## Getting the PC back

Try these in this order.

1. **Switch off, wait 10 seconds, switch on.** A new boot loader is started once only. After that the old one is used again, which was not changed.
2. **Change the firmware settings back to UEFI**, as in your first photo. This takes about 2 minutes. The PC then starts as in part 1: the UEFI boot loader is another file on another part of the disk, and part 3 does not touch it.
3. **Run Setup from the stick again.** It erases the disk and takes as long as it did in step 0. The firmware can always start the stick, because nothing in this test changes the firmware itself. The maker's boot menu (often F12, F9 or Esc) lets you choose it.

## What the reports show

For the person who reads the file.

| Step | Look for |
|---|---|
| 1, 2, 12 | `systemd-analyze time`, `ExecMainStartTimestampMonotonic` of the bless, `LoaderTimeInitUSec` and `LoaderTimeExecUSec`. On UEFI the firmware resets a PC whose kernel does not take over within 5 minutes |
| 1 | `certificates in db`, `LoaderFirmwareInfo`, `PHY-SEC` of the disk (4096: the disk writes eight 512-byte sectors at a time), `iTCO` under `watchdog` |
| 3, 13 | the person's note; real firmware decides how early a key counts ([`menu-key.md`](menu-key.md)) |
| 4, 14 | under `boot storage`: `root=mounted` and the re-arm of recovery A in `vintner/recovery-logs` |
| 5, 14 | `failed_attempts` 1 on UEFI (`LoaderBootCountPath`), and `tries_left` 3 again. Nothing is left of a rename that was cut off |
| 6 | whether the PC restarts by itself: the chipset's watchdog ([`architecture.md`](architecture.md) §12, risk 6) |
| 7a, 7b | `the new boot loader works and is in place`; in 7b `LoaderInfo` begins with `update-two--`. If it says that the new one did not start this machine, the firmware ignored `BootNext` or deleted the entry |
| 8 | `did not start this machine: the old one stays`; whether the firmware's own 5-minute limit ended the hang |
| 11 | `started by: BIOS (legacy)`. If the PC did not start: the old-style partition table, whose entry some firmware wants to be marked active |
| 13 to 14 | `grubenv`: `VINTNER_T_1=xxx` after a good start, so GRUB could write through this BIOS |
| 16 | `the new boot loader did not start this machine: the old one stays` |
| 17a, 17b | `the new boot loader works and is in place`; the address of the loader changed by half the partition |
| 18 | the address is the first one again |

Steps 15 to 18 are the condition for switching on updates of the BIOS boot loader by default ([`loader-update.md`](loader-update.md#test-on-a-real-bios-pc)). Many PCs of about 2010 to 2020 start the old way through a part of their UEFI firmware (CSM). That is what most people with a legacy start have, but it is not the same as a PC that has only a BIOS.

`collect.sh` and the second way back are tested by rows 15 and 16 of [`ci/bios-loader`](../ci/bios-loader/README.md): the script on a BIOS and on a UEFI start, and the UEFI start of a disk whose BIOS boot loader was erased.
