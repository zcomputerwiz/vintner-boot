# Machine-readable status

`vintner status --json` reports the installation and the boot that is running, for products to build on. WO-0010 item 4.5 (D-F) adds it. It is the data behind Windows' "did not start successfully" screen, Last Known Good Configuration and a version list. It reads boot storage read-only, writes nothing and takes no lock, so a product can call it early in boot without waiting behind a publish.

```
vintner status [--json] [--verify]
```

**The images are not read.** They are 300 MB and more, seconds on a hard disk. `status` compares the names and sizes on boot storage with the records, and reads the boot entries, `slot.cfg` and the counters. `contents_checked` is `false` then. With `--verify` it reads every image, `contents_checked` is `true`, and `health` also names an image whose contents are not the published ones (`generation N is damaged: ...`, `invalid recovery image: ...`). A product does not need that at a start. The images of a publish that was interrupted are read in any case, because their contents decide whether the publish is finished. The manifest has no sizes for the files of a BIOS slot, so without `--verify` only a missing file is noticed there. What is still read of the running system is `modules.dep` and the modules that DKMS built, to see whether an image is out of date, and DKMS's own records (`/var/lib/dkms`), to see whether a driver is missing.

Flags: `--boot-storage`, `--state-dir`, `--efivars`, `--cmdline`, `--sig-enforce`, `--secureboot-dir`, `--payload-dir`, `--esp`, `--loader-state-file` (tests and the recovery image; by default boot storage is mounted read-only from `vintner.bootstorage=` on the kernel command line). Without `--json` it prints a short summary for people.

## Exit codes

| Code | Meaning |
|---|---|
| 0 | the report was made. Health findings do not change it: read `healthy` and `health` |
| 1 | an I/O or state error (boot storage, manifest); with `--json`, `{"ok":false,"code":"failed","error":"…"}` |
| 2 | a usage error |
| 3 | not a vintner installation: no valid manifest; `code` is `not-vintner` |

## Fields

`format` is 1. Fields are only ever added within a format.

```
{
  "format": 1,
  "firmware": "both",            // what the installation supports: uefi, bios or both
  "booted_firmware": "uefi",     // what this boot came through
  "secure_boot_tier": "none",
  "secure_boot": false,          // enabled now; null on BIOS
  "machine_key": null,           // tiers A and B: enrolled, pending, missing or unknown
  "modules": {"sig_enforce": false, "out_of_tree": "allowed", "requires_signature": null},
  "drivers": {"missing": [     // drivers that DKMS did not build; usually empty
    {"name": "nvidia-current", "version": "550.163.01", "abi": "6.12.5-amd64",
     "running": false, "next": true, "reason": "headers", "detail": "…"}
  ]},
  "tries": 3,
  "generations": [               // newest first
    {"generation": 3, "state": "TRYING", "stale": false,
     "date": "2026-11-10", "created": "2026-11-10T12:00:00Z",
     "abi": "6.12.5-amd64", "package": "linux-image-6.12.5-amd64", "version": "6.12.5-1",
     "tries_left": 2, "first_good": "…", "last_good": "…",
     "variants": [{"id": "safe", "title": "Advanced Options"}]}
  ],
  "newest_good": 2,              // newest GOOD generation, or null
  "previous_good": 2,            // what "next-boot previous-good" boots, or null
  "recovery": [{"slot": "a", "version": "…"}, {"slot": "b", "version": "…"}],
  "booted": {
    "kind": "generation",        // generation, variant, recovery or unknown
    "generation": 3, "variant": "", "slot": "",
    "failed_attempts": 0,
    "entry": "vintner-os-3.conf",
    "is_newest_good": false,
    "fell_back": false,          // null unless kind is generation or variant
    "fell_back_from": null,
    "fell_back_attempts": null
  },
  "updates": {                   // how far the installed package's parts are
    "recovery": {"state": "waiting", "detail": "…"},
    "loader": {"state": "current"}
  },
  "restart": {"needed": true, "reasons": ["recovery"]},
  "health": [], "healthy": true,
  "contents_checked": false      // true with --verify: the images were read
}
```

- **`booted`** is the image this boot started. `kind` is `variant` for a variant of `generation`, `recovery` for the recovery image (`slot` `a` or `b`, no generation), and `unknown` when the boot did not come from a vintner entry (a foreign entry, or a firmware that does not say).
- **`failed_attempts`** is how many boots of this image failed since it last booted good, **not counting this boot**. It is 0 on the first try of a generation and 2 on the third, so a product shows its "did not start successfully" screen when it is above 0. The loader has counted this boot already and the bless service re-arms the counter only after `boot-complete.target`, so the number is right early in boot, before the display manager starts. It stays right after the bless service has run on UEFI, because `LoaderBootCountPath` keeps the name the entry booted with. On BIOS the counter is whole again after bless (the boot is good), so the number is 0 then. For a variant it is the count of its generation's ordinary image, because a variant counts nothing itself. It is `null` where there is no counter: recovery B, or an entry the loader did not count.
- **`is_newest_good`** is false when this boot is an older generation than the newest `GOOD` one, as after a fallback. A product compares `newest_good` with `booted.generation` for Last Known Good.
- **`fell_back`** is true when a newer generation than the booted one used up its tries without booting good, so the loader went back to this one (WO-0010 4.9). `failed_attempts` is 0 then, because the booted generation was good, so the "did not start successfully" screen reads `fell_back`, `fell_back_from` (the newest generation that failed) and `fell_back_attempts` (the tries it used, `tries` minus its counter; null when the counter is gone). A generation failed when it is not `GOOD` and its counter reads 0, or the manifest already marks it `FAILED` (reconciliation does that, and `vintner bless` runs it). A newer generation that is still `TRYING` with tries left has not failed: it is just not what booted, as when the user picks an older entry from the menu. It stays true until a generation newer than the failed one is published and boots good, and **vintner keeps no record of whether the product has shown its screen**: the product records the generation it showed it for. `fell_back` is null (and the other two null) for a recovery boot or a boot that is not a vintner entry. Fields only ever add to format 1: a vintner without them leaves a product with today's behaviour.
- **`tries_left`** is each generation's counter on boot storage: the `+<left>` of its UEFI file name, or the `x` count of its grubenv counter. 0 is bad. It is `null` where it cannot be read.
- **`machine_key`** says whether the machine key is trusted, for a product that warns the person before a restart ([`secure-boot.md`](secure-boot.md) §8.3). `enrolled`: it is in shim's MOK list (tier B) or the firmware's `db` (tier A). `pending` (tier B): MokManager asks for the one-time password at the next boot. `missing`: neither, so with Secure Boot on nothing vintner signed would start; in tier B `vintner secureboot request` writes a new request. `unknown`: it could not be checked, for example because the variables or the certificate cannot be read (run it as root). `null`: the tier has no machine key. It is read whether Secure Boot is on or off. `enrolled` is not a promise that the next boot works: the files on the ESP and the firmware's revocation list are not checked.
- **`modules.out_of_tree`** says whether out-of-tree modules (DKMS) can load (WO-0010 5.3, [`secure-boot.md`](secure-boot.md) §9). With Secure Boot on the kernel loads only signed modules, and the key decides. In tiers A and B Debian 13's kernel trusts the machine key (through shim's MOK list in B, through `db` in A), so it is `allowed` while DKMS is configured to sign with it (the drop-in `vintner install` wrote, naming the key and the certificate of this installation), and `blocked` when it is not (the drop-in is missing, its key does not belong to its certificate, or the certificate is not the installation's); it is `unknown` for a user who cannot read the key, which is root's. In tier `none` there is no machine key, so it is `blocked`. With Secure Boot off it follows the kernel: `blocked` when the kernel enforces module signatures, `allowed` when the parameter reads back as off, `unknown` when it cannot be read. **`modules.requires_signature`** is `true` when Secure Boot is on (only signed modules load) and `null` otherwise. `reason` says why. The text view prints it.
- **`drivers.missing`** names the drivers that DKMS should have built for a kernel and did not, so that a product can warn **before** the restart. `abi` is the kernel, `running` says that it is the one that runs, and `next` that it is the one that boots next by default. With both false it is a newer kernel of the same kind that is installed but is not what boots: Debian's hooks stop at a driver that does not compile, and then that kernel gets no image. Older kernels are not looked at, and the list is empty in recovery. `detail` is a sentence for people and can change; `reason` is one of these words, and words are only ever added:

  | `reason` | What happened | What helps |
  |---|---|---|
  | `headers` | the kernel's headers are not installed. DKMS then skips every driver and **reports success**, and so does apt | install `linux-headers-<abi>`; better, keep the `linux-headers-…` metapackage beside the `linux-image-…` one |
  | `build_failed` | it was tried and did not compile. The log is `/var/lib/dkms/<name>/<version>/build/make.log`. Packages are left half configured | a newer driver, then `dpkg --configure -a` |
  | `not_built` | neither of these: DKMS was not asked, it tried another kernel since, or the driver says that it does not support this kernel | `dkms autoinstall -k <abi>` says which |

  A driver counts when it is installed for another kernel, or when its configuration asks for every kernel (`AUTOINSTALL`) and names no exceptions. It is **no `health` finding** and does not change `healthy`: the installation is in order, and whether the machine can do without the driver is not for vintner to say. Drivers that do not come through DKMS, such as prebuilt module packages, are not seen. `vintner publish` prints the same sentence as a warning when it publishes a kernel without one of its drivers, and `vintner bless` prints it for the running kernel.
- **`generations[].stale`** is the manifest's flag, which only a publish recomputes. The **`health`** list therefore also has one `generation N is out of date: the module tree of <abi> changed since it was published (...)` line for the newest image of a kernel whose `/lib/modules/<abi>` no longer matches what it recorded (a DKMS build or removal; `--root` names the root to compare, default `/`). `vintner publish --kernel <abi>` publishes an image that records the current tree.
- **`updates`** says how far the recovery image and the boot loader of the installed `vintner-platform` are ([`recovery-update.md`](recovery-update.md), [`loader-update.md`](loader-update.md)). `detail` is a sentence for people and can change; `state` is one of these words, and words are only ever added, so treat one that you do not know as `unknown`:

  | `state` | Recovery image | Boot loader |
  |---|---|---|
  | `current` | both images are the package's | it is the package's |
  | `waiting` | the next shutdown or restart writes one image | the next shutdown or restart prepares it, and the boot after that tries it |
  | `trial` | the first image is new; the backup follows once the new one has started | the next boot tries it, or this boot did and is not confirmed yet |
  | `failed` | not used | it did not start this machine and is not tried again; the old one stays |
  | `blocked` | boot storage is too full | the machine key is not enrolled, the firmware has no boot entry for vintner, or the ESP is too full |
  | `off` | not used | BIOS: updates are switched off, or the loader was installed without support for them |
  | `none` | `vintner-platform` is not installed, or there are no two recovery images | `vintner-platform` is not installed |
  | `unknown` | it could not be found out | the same |

- **`restart`** says whether something waits for a restart. `reasons` holds words of this list, and words are only ever added:

  | Reason | What waits |
  |---|---|
  | `image` | a newer image than the running one boots next, and it has not booted good yet: a kernel, driver or initramfs update |
  | `recovery` | `updates.recovery` is `waiting` |
  | `loader` | `updates.loader` is `waiting`, or `trial` before the boot that tries it |

  A `blocked` or `failed` update is no reason, because a restart does not help. Neither is a newer image that used up its tries, or one that is `GOOD` when somebody chose an older one in the menu. There is no `image` reason on a recovery boot. vintner knows nothing of other packages that want a restart (`/run/reboot-required`): the product adds those.
- **`health`** is the reconciliation's and the health check's findings, the lines `vintner bless` prints. A `LoaderEntryOneShot` that `vintner next-boot` set is not one ([`next-boot.md`](next-boot.md)). The ESP is not scanned for side-loaded files: `bless` does it.

## How the booted image is found

- **UEFI.** `LoaderEntrySelected` names the entry (`vintner-os-3.conf`, `vintner_variant-os-3-safe.conf`, or the same with `.efi` for a generation in layout `separate`; `vintner-recovery-a.efi`). `LoaderBootCountPath` holds the counted name (`vintner-os-3+1-2.conf`: one try left, two done, this boot included), so `failed_attempts` is the done count minus one.
- **BIOS.** `grub.cfg` adds `vintner.image=<dir>` to the command line of every image it boots (`os-3`, `recovery-a`, `recovery-b`), and a variant adds its own `vintner.variant=<id>`. The kernel therefore tells the image even after the bless service cleared `VINTNER_BOOTED`. A loader payload from before the token falls back to `VINTNER_BOOTED`, which names the image until bless. `failed_attempts` is the tries minus the counter's `x` count, minus one while the boot is still unblessed. `ci/bios-trial` rows B23 to B25 prove the token on GRUB.

Existing BIOS installations need a refreshed loader payload to get the token.

## Mounting

For `updates.loader` on UEFI, `status` also mounts the ESP read-only when `vintner-platform` is installed. A failure there gives the state `unknown` and never fails the report.

`status` mounts boot storage read-only on demand, as `publish` mounts it read-write. The kernel cannot hold both at once, and the loser gets EBUSY. Every on-demand mount (`bootstorage.Mount`) therefore retries on EBUSY for up to a minute before it fails (a reader on a slow or loaded machine can hold the mount for many seconds, and the bless at boot must wait for it), so a product that polls `status` during a kernel upgrade does not make the publish fail, and the reverse. A read-only mount (boot storage, and the ESP that `menu-timeout`, `bless` and `status` read) that meets a read-write mount held for good by something else, such as `/boot/efi` in fstab or systemd-gpt-auto's `/efi`, gets EBUSY however long it waits. It then binds that existing mount at its own mount point and remounts the bind read-only: the other mount is not touched and vintner still cannot write through its own (`bootstorage.mountReadOnly`).

The first on-demand mount in a process also moves the process into a private mount namespace (`bootstorage.isolate`), so the mounts exist only as long as the process does. A `vintner status` that is killed (SIGKILL after a timeout) cannot leave `/run/vintner/boot` mounted, which would make every later mount fail with EBUSY for good. Without the privilege to unshare, the mount is made in the current namespace as before.
