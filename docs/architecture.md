# vintner-boot — Debian Boot Platform Implementation Plan

**Status:** Architecture baseline, revision 1.5 (October 16, 2026; see §17 for the change log)  
**Target:** Debian 13 (Trixie) onward, x86-64 UEFI and legacy BIOS  
**Primary objective:** Windows-like installation/boot/recovery reliability without coupling the machine's boot platform to routine Debian package upgrades.  
**Naming:** the project is `vintner-boot`; Debian packages, boot entries, ESP directories and NVRAM labels use the `vintner` prefix.

## 1. Executive decision (ADR-001)

Create a **new project repository (`vintner-boot`) and Debian integration packages**. Do not begin with a deep ReactOS FreeLoader fork or a novel bootloader. Use **systemd-boot for UEFI**, **minimal, statically configured GRUB 2 for BIOS** in the first release, and abstract platform boot policy from both. Evaluate **Limine** as a replacement for BIOS GRUB (and eventually a shared firmware loader) only after boot-attempt semantics, signed-image handling, and crash consistency meet the same acceptance tests. Reuse ReactOS FreeLoader as a reference for BGRT/framebuffer features, not as the first production loader. Normal startup uses **one Debian kernel + its initramfs**, not a LinuxBoot → kexec → Debian two-kernel path. A separate independently maintained recovery Linux image is selected only when necessary.

This recommendation prioritizes reliable unattended rollback over theoretical common-loader elegance. The architecture must not depend on the upstream loaders remaining unmodified across Debian upgrades, and must not require writing custom firmware-level storage or EFI parsing code for the first product release.

## 2. Mission, scope, and definition of success

- Install automatically, detecting BIOS vs UEFI and preserving other operating systems where applicable.
- Boot the chosen Debian system without a visible menu in healthy normal use; expose a recovery menu when needed.
- Normal Debian package/kernel updates never replace, remove, or silently reconfigure the platform bootloader or the recovery environment.
- New kernels and matching initramfs images are published as **new, immutable/versioned artifacts**. A known-good image is retained until a candidate is verified and blessed.
- A boot that never reaches configured health criteria must not be marked successful. A finite number of attempts leads to a prior working image, then recovery; platform reset/watchdog behavior is explicitly tested.
- Independent recovery boots even with the Debian root filesystem missing, unmountable, or corrupted, provided boot storage and hardware still function.
- UEFI Secure Boot can be enforced through a demonstrable chain of trust; do not claim BIOS is equally secure without hardware-rooted verified boot.
- All update and recovery transitions are reproducible in QEMU and instrumented for power-cut testing.

**Non-goals for v1:** a new Linux kernel, general multiboot discovery, network package updates from early userspace, custom GUI bootloader, TPM auto-unlock, complete atomic `apt` OS rollback, custom filesystem readers, arbitrary root-file-system scan, replacing systemd, or reproducing Microsoft proprietary components.

## 3. Requirements and prioritization

### P0 — absolute requirements (release blockers)

| ID | Requirement | Concrete acceptance |
|---|---|---|
| R01 | Supported Debian installation | Unattended installation on fresh UEFI/GPT and BIOS/GPT VMs; coexisting EFI entries not destroyed; an existing ESP is reused without resizing. With Secure Boot enforced, unattended installation is required only on Secure Boot tier A (§8) |
| R02 | Bootstrap autonomy | Loader and recovery have project-owned paths and are not managed by normal Debian kernel package hooks |
| R03 | Normal update interoperability | `apt upgrade`, `apt full-upgrade`, `dpkg-reconfigure` kernel, `update-initramfs -u` stage valid images without changing protected loader/recovery hashes |
| R04 | Bootable version retention | At least one known-good kernel+initramfs+matching module tree retained, with no in-place overwrite of the active artifact; the manifest records each image's module-tree identity, and a retained image whose module tree changed or disappeared is reported and not selected silently (§6.1) |
| R05 | Failure recovery | Exhausted trial count returns to known-good; a missing or broken root can boot recovery |
| R06 | Recovery independence | Independent kernel/initramfs/driver set, not generated from the currently installed Debian kernel |
| R07 | Trust verification | On UEFI Secure Boot test systems, unsigned/altered loader, UKI, and recovery image rejected; keys and chain documented |
| R08 | Crash consistency | Power-loss injection cannot leave both active and fallback images invalid or erase the recovery route |
| R09 | Deterministic selection | System selects configured root/image by stable identity and does not indiscriminately boot an arbitrary detected OS; foreign entries in the shared BLS directories and a persisted menu-default override are detected and reported (§4.1) |
| R10 | Boot visibility | On success, no boot menu and no avoidable text; on failure, errors available on console/serial and via recovery logs |
| R11 | Key ownership | Signing private keys are not embedded in loader, initramfs, writable ESP or boot storage; signing/update threat model recorded |
| R12 | Supportable build | Pinned upstream references, reproducible CI artifacts, source license inventory, signed release process |
| R13 | Alternate loader recovery | Backup EFI boot route/removable media guidance (UEFI) and BIOS boot-sector repair procedure; `\EFI\BOOT\BOOTX64.EFI` is written only when no other operating system uses the ESP |
| R14 | Bounded retry semantics | Explicit trial/good/bad/recovery states on **both** firmware backends; power cycles and hung systems included; BIOS trial state lives only on storage GRUB can write (§4) |

### P1 — desirable for initial stable release

- A single high-level configuration schema and common status/reporting commands across BIOS/UEFI.
- Consistent OEM-logo splash on UEFI using BGRT plus Plymouth; predictable fallback on BIOS/headless machines.
- Opt-in host-specific initramfs optimization, with general-purpose rescue image preserved.
- Automatic diagnosis of broken kernel, root UUID mismatch, failed filesystem checks, and exhausted boot attempts.
- Manual rollback and one-shot recovery invocation from running Debian.
- Accessibility of boot menu, serial console support, key-press menu override.

### P2 — later expansion

- Whole-system A/B root slots or transactional Btrfs snapshots, including coordinated kernel/root rollback.
- dm-verity authenticated root images and TPM2 measurements/sealing with key rotation/recovery.
- Network repair, remote diagnostics, firmware update workflow, optional WinRE-like graphical recovery.
- Common Limine backend or dedicated frontend if it demonstrably reduces code and remains secure.
- Automated TPM/watchdog-assisted hang recovery and anti-rollback policies.

## 4. Boot architecture

```
UEFI firmware ---------------------- BIOS firmware
       |                                  |
 project-controlled systemd-boot     project-controlled GRUB 2
       |                                  |
 BLS Type #2 UKI entries            fixed/controlled BIOS Linux entries
       |                                  |
       +----------- OS choice ------------+
                     |
     +---------------+----------------+
     |                                |
 Normal Debian kernel + initramfs     Recovery kernel + independent initramfs
     |                                |
 root verification / mount           local diagnostics / repair / restore
     |
 switch_root to Debian root
     |
 systemd boot-complete checks -> bless selected image
```

**UEFI:** signed UKIs built with `ukify`, on the **boot storage partition**, an XBOOTLDR partition (§5): one multi-profile UKI per generation in `/EFI/vintner/`, started by counted Type #1 entries in `/loader/entries/` ([ADR-0004](adr/0004-multi-profile-uki-and-type1-counter.md); the original layout, one counted UKI per image in `/EFI/Linux/`, remains as `separate`), and the recovery UKIs in `/EFI/Linux/`. `systemd-boot` reads entries from both the ESP and XBOOTLDR, so the ESP only needs to hold the loader and can be an existing small (Windows-created) ESP. `systemd-boot` implements UAPI Boot Loader Specification Type #2 entry discovery and boot-counting/automatic fallback. Maintain an independently bootable recovery UKI. The project owns installation path (`\EFI\vintner\`) and update policy, even if the binary originally came from a Debian package.

**BIOS:** conventional `bzImage` and initramfs in versioned slots, with GRUB 2 in a stable location, a minimal non-generative config, and a tested `grubenv`-driven trial/fallback policy (RAUC supplies working reference patterns). BIOS/GPT requires a BIOS Boot Partition, or BIOS/MBR a suitable boot-embedding strategy. The BIOS disk layout should not rely on UEFI-only UKIs. Keep recovery kernel and initramfs in a separate boot-storage location accessible without Debian root. **The slots, recovery images and `grubenv` live on the plain, unencrypted boot storage partition, never on the Debian root:** GRUB writes its environment block only on a plain disk (no LVM or RAID), on a non-checksumming filesystem (no Btrfs or ZFS) and without encryption, so a `grubenv` on a LUKS, LVM or Btrfs root would silently disable BIOS boot counting.

**Health and blessing:** health checks are systemd units ordered `Before=boot-complete.target` and pulled in by it (`RequiredBy=`/`WantedBy=` per check). Once `boot-complete.target` is reached, a `vintner` bless service records the boot as good in the manifest and re-arms the booted image's boot counter. On UEFI it renames the entry file back to `+N-0`, finding it through the `LoaderBootCountPath` EFI variable. On BIOS it resets the slot's counter in `grubenv`. Every ordinary image therefore stays counted for life, and an image that fails N consecutive boots falls back even if it was GOOD before ([ADR-0003](adr/0003-uefi-entry-naming-and-boot-counting.md)). Upstream `systemd-bless-boot.service` is masked, because it removes the counter. Both backends share one definition of "successful boot". How a product adds its own checks: [`health-checks.md`](health-checks.md).

**Normal early userspace:** reuse Debian kernel and ordinary initramfs plumbing. Only add a small root-selector and health/identity metadata reader if necessary. No separate Linux kernel or `kexec` in the common path.

**Recovery:** a separately built, project-signed UKI on UEFI; separate Linux kernel/initramfs artifacts on BIOS. Can mount Debian read-only, inspect damaged filesystems, inspect published boot images, revert selection, and perform offline repairs with explicit consent. Recovery boot does not depend on the target OS's `/usr`, package database, modules, or fstab.

**Graphics:** `systemd-stub`/firmware splash may render early image; Plymouth handles continuing kernel/initramfs/userland animation and unlock prompts. Try OEM BGRT logo preservation. Boot-manager spinner is optional: once firmware hands over to a Linux kernel the boot manager cannot keep animating on its own. A short discontinuity is an acceptable v1 tradeoff if the framebuffer remains stable.

The kernel's early framebuffer, and Plymouth until a GPU driver loads, keep whatever display mode the loader leaves. systemd-boot's `console-mode` defaults to `keep`, so with the menu hidden the firmware's mode and its logo stay on screen, but some firmware starts EFI applications in a low-resolution mode. Switching to the panel's native mode clears the firmware logo, so a loader that switches must redraw the logo or the screen flashes. Native resolution against logo continuity is decided in phase 6 from measurements. On BIOS, the static GRUB configuration hands the kernel VGA text mode, so Plymouth has no framebuffer until a GPU driver loads; a VBE linear framebuffer (`insmod vbe`, `gfxpayload=keep`) is the alternative.

### 4.1 systemd-boot selection policy

systemd-boot has no project-private entry directory: it always scans the shared `/loader/entries/` and `/EFI/Linux/` directories on the ESP and XBOOTLDR. Any UKI or Type #1 entry written there by another tool or operating system becomes bootable and may sort above ours. Selection is therefore pinned by configuration and verified at runtime:

- `loader.conf`: `default vintner-*`, `timeout 0` (never `menu-disabled`, which also blocks the key-press menu), `editor no`, `auto-entries no`.
- Upstream orders entries that have reached zero tries ("bad") after all non-bad entries. Entry IDs and the UKI `.osrel` fields (ID, version, sort key) are chosen so that every non-bad ordinary entry sorts above recovery A, and recovery A above recovery B, while all of them match `default`. When every ordinary entry is bad, recovery is the first match and boots without user input. Upstream does not document the all-bad case. The systemd 257 source defines it: bad entries sort last and `default` takes the first match ([ADR-0003](adr/0003-uefi-entry-naming-and-boot-counting.md)). It remains a CI acceptance test (§10), not an assumption. The exact names and field values are in ADR-0003.
- A choice made with the menu's default key is persisted in the `LoaderEntryDefault` EFI variable and overrides `loader.conf`. The health service reports a set `LoaderEntryDefault` and any foreign entry in the shared directories; it does not delete foreign files.
- One-shot recovery (`set_recovery_next_boot`) uses `LoaderEntryOneShot`.
- Product variants (extra entries with extra command-line tokens, for example Safe Mode) have no boot counter and a file name that does not match `default vintner-*`, so they are never selected on their own; a boot of one changes no boot state ([`variants.md`](variants.md), ADR-0003).

## 5. Installer and disk ownership

Suggested single-disk x86-64 GPT layout for new installations:

| Partition | Role | Initial recommendation |
|---|---|---|
| BIOS Boot | Small unformatted GRUB embed area | ~2 MiB; used only on BIOS/GPT |
| ESP | UEFI loader only (`\EFI\vintner\`) | New installs: 512 MiB FAT32. Existing ESP: reused as-is, never resized |
| Boot storage (XBOOTLDR) | Normal UKIs and recovery UKIs (UEFI); kernel+initramfs slots, recovery images and `grubenv` (BIOS) | **Required.** GPT type `bc13c2ff-59e6-4262-a352-b275fd6f7172` (MBR type `0xEA`); FAT32, plain, unencrypted; size from the image budget below (default 2 GiB) |
| Debian root | Standard Debian filesystem | ext4 in v1; optional Btrfs later |
| Data | Optional separate persistent state | `/home` or `/var` policy decided at install |

**Mounting boot storage.** Boot storage is never in fstab and has no permanent mount point (decision D4). As with the Windows system partitions, nothing on the running system sees it in normal use. The vintner services (publisher, bless, health, reconcile) mount it on demand at `/run/vintner/boot` inside their own mount namespace (`PrivateMounts=yes`), with `nosuid,nodev,noexec,umask=0077,flush`. They mount it read-only unless they write, and unmount it when done. They find it through `vintner.bootstorage=PARTUUID=<partuuid>` on the kernel command line of every vintner image, which is the same value as the manifest's `boot_storage.partuuid`. `systemd-gpt-auto-generator` would mount an XBOOTLDR partition at `/boot`, but it skips a populated `/boot`, which Debian's always is. A CI check must confirm this.

**Image budget.** Boot storage must hold, without garbage collection: N ordinary images (default 3: candidate, current good, previous good), two recovery images (A and B, §8), one image of staging headroom, and a 20% margin. With placeholder sizes of 150 MiB per ordinary UKI or slot and 300 MiB per recovery image this is about 1.5 GiB, hence the 2 GiB default. WP-002 replaces the placeholders with measured sizes. Garbage collection runs after a publish records its generation, so the room check comes first. When room is short, publish removes the generations a collection would remove after this publish (never the running one), then checks again; a publish that then still lacks room fails with "insufficient room on boot storage" and leaves what a collection leaves. Generations that are still TRYING are never removed, so several publishes before one reboot can still fill the store.

For mixed-firmware lab testing, one GPT can contain a BIOS Boot Partition, an ESP and the boot storage partition; both firmware backends then share the same boot storage. For production BIOS-only installations, the ESP is not required. In-place conversions must never repartition or resize an existing Windows ESP without explicit approval. Preserve EFI boot entries. Supply external USB recovery as a separate-disk failure contingency.

Partition labels are for humans; boot configuration should use stable UUID/PARTUUIDs or explicitly resolved device identities. A disk replacement or clone must not accidentally select the wrong root.

Installer choice: **Debian Installer preseed with late commands and custom installer package**, then investigate an installer component/u-deb for native integration. Before disabling the stock GRUB installer, confirm the project loader and recovery are successfully installed; on errors, retain an ordinary Debian boot path and report installation incomplete. Document preseed variables but don't assume generic `grub-installer/skip` is sufficient across all d-i versions without an end-to-end test. Because `vintner-platform` conflicts with the stock loader packages (below), the order is fixed: deploy and verify the project loader and recovery from the installer, then remove the stock loader packages, then verify the project loader again, then install the `vintner` packages. If either verification fails, the `vintner` packages are not installed and the stock GRUB path remains. Removing the stock loader packages needs two precautions, both found by the package lifecycle test (`ci/lifecycle/packages/`, findings 1 and 2):

- Remove the stock loader's ESP directory (`\EFI\debian`) and its boot entry first. Otherwise `shim-signed`'s removal script runs `grub-install` on an EFI-booted system, and with `grub2/force_efi_extra_removable` set, as on Debian's cloud images, that replaces `\EFI\BOOT\BOOTX64.EFI` and the next boot is Debian's GRUB.
- Purge with `--allow-remove-essential`: `grub-efi-amd64-signed` is `Protected: yes`, and apt otherwise refuses the whole removal.

Debian package boundaries (v1):

- `vintner-core`: common boot metadata schema, manifest validation, state model, CLI and API; the publisher (kernel/initramfs hooks, image build/verify/sign, atomic staging and garbage collection); health checks and the bless service for both firmware backends.
- `vintner-platform` (`amd64`, because the payloads are x86 objects): **inert** platform payloads (systemd-boot and the stub, GRUB boot sector and modules from which the installer builds the core image, the recovery kernel and initramfs from which it assembles the recovery UKIs; shim follows with Secure Boot (WO-0010 Phase 5), `docs/packaging.md`) installed under `/usr/lib/vintner/payloads/`. Installing or upgrading this package never touches the ESP, boot storage or NVRAM; only an explicit, signed `vintner platform-update` deploys a payload. This is the ownership mechanism: APT delivers, the operator deploys.
- `vintner-installer`: guided/automated installation integration, partition setup, firmware probe, boot entry registration; later also a udeb.
- The recovery image is a separately versioned **build target** in this repository, shipped inside `vintner-platform`, not a runtime package of its own.

Splitting `vintner-core` further (separate publisher, health or per-firmware packages) is deferred until a concrete installation needs one part without the others.

Package manager interactions: avoid competing GRUB EFI/systemd-boot/shim maintainer-script installation paths that target our ESP entries. Merely running `apt-mark hold` or mounting ESP read-only is not a complete ownership mechanism. Use project-owned directories and boot NVRAM identifiers, lifecycle tests, and a dedicated publication workflow. APT may update the userspace publisher itself, but it must not replace platform binaries except by an explicit signed platform update. The Debian 13 package relations are:

| Debian package | Relation | Reason |
|---|---|---|
| `systemd-boot-efi`, `systemd-boot-efi-amd64-signed` | Payload source at build time (`vintner-platform`) | Loader and `systemd-stub` binaries only, no maintainer-script installation; a Debian-signed build exists in Trixie (257.13-1~deb13u1) |
| `systemd-ukify` | `Depends` (`vintner-core`) | UKI generation |
| `grub-pc-bin` | Payload source at build time (`vintner-platform`) | GRUB BIOS modules and tools without the auto-install scripts of `grub-pc` |
| `systemd-boot` | `Conflicts` (`vintner-platform`) | Its postinst runs `bootctl install` or `bootctl update` whenever an ESP is found, may install shim as `\EFI\BOOT\BOOTX64.EFI` with a new EFI boot entry, and runs `kernel-install add`. Neither kernel-install `layout=other` nor masking `systemd-boot-update.service` prevents this (`ci/lifecycle/systemd-boot-hooks/results.md`). The re-arm model does not need `systemd-bless-boot` from this package (ADR-0003) |
| `grub-pc`, `grub-efi-amd64` | `Conflicts` (`vintner-platform`) | Maintainer scripts run `grub-install` and the kernel hooks run `update-grub` |
| `grub-common` | `Recommends` (`vintner-platform`); `vintner install` on BIOS needs its `grub-mkimage` and refuses, naming the package, when it is missing | It ships GRUB's tools and no maintainer script that writes boot state. `update-grub` and the kernel hooks `/etc/kernel/postinst.d/zz-update-grub` and `postrm.d/zz-update-grub` are in `grub2-common`, which `grub-pc` and `grub-efi-amd64` depend on and which the `Conflicts` above therefore keep out. Installing `grub-common` for `grub-mkimage` brings no `update-grub` (checked on Debian 13, grub 2.12-9+deb13u2, and by `ci/package/install-test.sh` rows E). A `grub2-common` that someone installs on its own would run `update-grub` on every kernel change and write `/boot/grub/grub.cfg` on the Debian root, which vintner never reads (BIOS boots the static `grub.cfg` on boot storage); it is not a `Conflicts` because a live system may carry it. A UEFI-only machine needs `grub-common` for nothing, which is why it is a `Recommends` and not a `Depends`: a UEFI-only product leaves it out with `--no-install-recommends`. apt's default also installs what `grub-common` itself recommends, `os-prober`, which does nothing without `update-grub` |
| `shim-signed` | `Conflicts` (`vintner-platform`); shim binary taken from the pinned `.deb` at payload build time | Its maintainer scripts run `grub-install` on EFI-booted systems, its removal script too while `\EFI\debian` exists (`ci/lifecycle/packages/`, X0) |
| `grub-cloud-amd64`, `grub-efi-ia32`, `grub-coreboot`, `grub-xen`, `grub-ieee1275`, `refind` | `Conflicts` (`vintner-platform`) | Their maintainer scripts run `grub-install` or `update-grub` (rEFInd: `efibootmgr`); found by the package survey in `ci/lifecycle/` |
| kernel-install | `vintner-core` sets `layout=other` | Keeps kernel-install's built-in loader-entry and UKI plugins from writing to `$BOOT`; verified by the lifecycle test |

Every other package whose maintainer scripts call `grub-install`, `update-grub`, `bootctl install`/`update` or `efibootmgr` is listed by the package survey (`ci/lifecycle/find-boot-writers.sh`, rerun against each Debian release) and exercised by the lifecycle test (§10), which installs, upgrades and removes each such package and asserts the loader, recovery and NVRAM state are unchanged.

## 6. Boot image publishing protocol

States (semantic, shared across firmware): `GOOD`, `STAGED`, `TRYING`, `FAILED`, `RECOVERY`. A new candidate is never visible as selectable until its complete contents have been written, verified, signed and synchronized.

1. Debian creates a new `vmlinuz-<ABI>` and matching initramfs; publisher is triggered by relevant kernel **and** initramfs hooks. Queue or coalesce updates so repeated/overlapping invocations do not race.
2. Resolve and record the exact kernel ABI and module tree, including the module-tree identity defined in §6.1. Validate the root identity and boot arguments.
3. Create an immutable, versioned UKI (UEFI) or complete kernel+initramfs slot (BIOS). Write to a staging location, check signature or hashes, size, dependency metadata, and on-disk readback as appropriate.
4. Flush files and directory metadata in a documented order. Publish by a same-filesystem atomic rename or a state-record commit; validate behavior under FAT filesystem limitations and abrupt power loss.
5. Set candidate as trial with a finite number of attempts (initial default: 3, configurable). Existing good entry and independent recovery are unaffected.
6. Boot manager consumes one attempt on every boot of a counted image, which is every ordinary image and recovery A. When `boot-complete.target` is reached (all health checks passed, §4), the bless service marks the image `GOOD` in the manifest and re-arms its counter.
7. Exhausted attempts, on a candidate or on a previously `GOOD` image, select the next newest image that is not bad; repeated failure of all ordinary entries selects recovery (or a visible recovery choice if hardware cannot reliably reboot unattended). On UEFI this follows from the sort order in §4.1; on BIOS from the static GRUB config reading `grubenv`.
8. Garbage-collect old images only after at least one independently boot-tested good image remains; never garbage-collect recovery in the OS image publisher. The kernel packages of every retained image are protected from `apt autoremove` (written to an `APT::NeverAutoRemove` list) and released when the image is collected.

Kernel rollback here is **not full Debian root rollback**. A broken `/usr`, critical package migration, or incompatible `/lib/modules` state could remain broken after selecting an old kernel. Release notes and test results must make this explicit. For true whole-OS rollback, expand to A/B root slots or an atomic snapshot/update system, always pairing root image and kernel ABI.

Use `kernel-install` where its conventions fit, and Debian's `/etc/kernel/postinst.d`, `/etc/kernel/postrm.d`, `/etc/initramfs/post-update.d` hooks. Hook ordering, kernel removals, `dpkg` interruptions, initramfs-only upgrades, and DKMS updates must be in CI. Avoid allowing an old Debian kernel package post-removal to remove the sole last-good artifact.

### 6.1 Module-tree coherence

A UKI or BIOS slot contains the kernel and initramfs, but after `switch_root` the kernel loads further modules from `/lib/modules/<ABI>` on the mutable root. In Debian 13 the ABI name is the upstream version plus `+deb13` (for example `6.12.43+deb13`), so most kernel uploads get their own module directory. The tree of a retained image can still change in place:

- DKMS writes rebuilt modules into `/lib/modules/<ABI>/updates/dkms`.
- A new Debian revision of the same upstream version can reuse the ABI name.
- `/lib/firmware` is updated in place by firmware packages.
- `apt autoremove` or a manual purge removes the module tree of a kernel the publisher still treats as `GOOD`.

Under Secure Boot this is worse than a version mismatch: since 2023 Debian signs modules with an ephemeral per-build key embedded in that build's kernel, so an older kernel cannot load modules from a different build at all.

A DKMS build, rebuild or removal is the case this section is for, and since WO-0010 5.3 it is handled rather than only flagged: `vintner publish` compares the tree as well as the kernel and initramfs, so a rebuild publishes a new generation (a counted trial that records the new tree), DKMS's `post_transaction` hook and a `header_postinst.d` hook make publish run, and the health report names an image whose tree changed ([`secure-boot.md`](secure-boot.md) §9.3). The earlier image of the same kernel still loads the same modules, so it is no fallback from a module that breaks the boot.

v1 rule: the manifest records a module-tree identity for each image (the SHA-256 of the kernel image, which identifies the build and its module signing key, plus hashes of `modules.dep` and the DKMS modules; see `schema/manifest.md`). The publisher pins retained kernel packages (§6 step 8). At boot and on every publish, an image whose recorded identity no longer matches the installed tree is reported as stale and no longer counts as the known-good fallback required by R04; garbage collection must then keep a `GOOD` image of a different ABI. Fallback across a changed tree is therefore only guaranteed between different ABIs. A per-image module snapshot (for example an EROFS image of the tree mounted by an initramfs hook) is the v2 option if same-ABI fallback proves necessary.

## 7. Project-by-project adoption decisions

| Project | Confirmed relevant feature | Decision / exact reuse |
|---|---|---|
| **systemd-boot** | UEFI loader, BLS Type #2 UKIs, boot counting, EFI boot-loader interface, XBOOTLDR support | **Adopt UEFI v1**; binary taken from `systemd-boot-efi`/`systemd-boot-efi-amd64-signed` and kept project-controlled in `\EFI\vintner\`; use boot-count/entry semantics with the selection policy in §4.1 |
| **systemd kernel-install / ukify / systemd-stub** | Extensible installation plugins, UKI generation, EFI stub, signing pipeline | **Adopt**, with Debian-specific publisher and explicit artifact verification |
| **Debian initramfs-tools** | Standard Debian kernel and root setup plus update hooks | **Adopt first**, avoid new early-userspace stack prematurely |
| **dracut** | Host-only dependency-focused image generation, modular early init | **Evaluate opt-in** after compatibility tests; do not make a fragile host-only image the sole recovery path |
| **GRUB 2** | Mature BIOS x86 loading, configurable environment blocks | **Adopt BIOS v1** in minimal static form, built from `grub-pc-bin` (not `grub-pc`); `grubenv` on the boot storage partition only; derive trial/fallback from RAUC GRUB examples |
| **Limine** | BIOS+UEFI Linux and EFI protocols; BGRT option; measured and config-hash boot enforcement | **Prototype candidate** for replacing BIOS GRUB; upstream config hash tied to loader conflicts with changing signed config and must be addressed |
| **ReactOS FreeLoader** | BIOS Linux loader, UEFI GOP/BGRT graphics, menu UI | **Study, don't fork for v1**; UEFI Linux dispatcher is absent; NT-specific code and ReactOS build coupling add cost |
| **LiberNT** (ReactOS fork) | FreeLoader with EDID-based GOP mode selection, BGRT redraw after a mode change, a path for GOP without a linear framebuffer, and a BIOS VBE framebuffer handoff | **Graphics reference only**: no UEFI Linux handoff and no boot counting; the video files are GPL-2.0-or-later, some new files GPL-3.0-or-later |
| **ReactOS GOP spinner PR #8831** | Reference for kernel-side GOP animation and handoff | **Design reference only**; closed unmerged, requires ReactOS kernel facilities |
| **SYSLINUX/EXTLINUX** | Compact BIOS Linux loader/config | **Reference or fallback only**; fewer advantages than GRUB on broad boot/media/recovery support |
| **LinuxBoot** | Boot Linux as firmware/early loader | **Architectural reference**; BIOS/UEFI PC firmware replacement is unnecessary and highly hardware-dependent |
| **Heads** | Independent verification/recovery Linux, TPM and signed boot manifests | **Security/recovery reference**; not a drop-in generic PC loader |
| **Petitboot** | Kernel-backed discovery service/UI and kexec selection | **Recovery discovery reference**; reject two-kernel ordinary boot |
| **u-root** | One-binary Go initramfs and boot utilities | **Alternative recovery prototype** if smaller/static recovery tooling is preferable; audit runtime size and kexec assumptions |
| **U-Boot** | Verified-image manifest design and bootcount/fallback logic | **Policy/reference only** on ordinary x86 PCs; do not port whole U-Boot firmware stack |
| **RAUC** | Formal slot state/health API, EFI/GRUB/custom backends | **Adopt concepts and likely v2 implementation** if moving to full root A/B; v1 can implement a smaller backend |
| **systemd-sysupdate** | Coordinated versioned partition/file updates | **Evaluate v2** for image-managed OS; it is not a generic drop-in replacement for APT on a mutable Debian root |
| **BLS / Automatic Boot Assessment** | Type #1/#2 entries and tries-left/done filename conventions; successful boot workflow | **Adopt as UEFI source of truth**, define equivalent BIOS state operations; do not claim all bootloaders support it automatically |
| **shim / Debian Secure Boot** | Signed bootstrap, embedded distro trust, MOK | **Adopt as trust reference/integration option**; shim binary taken from the pinned `shim-signed` `.deb` at payload build time, the package itself is not installed (§5); fully verify the signed next-stage and `LoadImage()` semantics; MOK is not the same as firmware `db` |
| **Plymouth** | Kernel/userspace animated splash and unlock UI | **Adopt**, favor supported BGRT-style theme over custom bootloader animation |
| **dm-verity** | Kernel block-integrity verification for read-only root filesystem | **Optional v2** with signed root hash and read-only system images; not directly compatible with unrestricted writable root |

**Licensing:** this repository is licensed under the GPL-2.0 (`LICENSE`); project code is GPL-2.0-or-later (ADR-0002). Limine is BSD-2-Clause, ReactOS/FreeLoader is GPL-2.0 family, GRUB is GPL-3.0-or-later, systemd is mostly LGPL-2.1-or-later, and other dependencies carry distinct licenses. Platform payloads built from upstream sources (for example a GRUB core image) are shipped with that upstream's license and corresponding-source obligations. Copying GPL-3.0 code into a project file makes that file GPL-3.0-or-later. Reference algorithms/designs freely where permitted; if code is copied, comply with copyright and license obligations and record it in the `third_party/` inventory.

## 8. Security architecture and explicit constraints

- **UEFI chain:** firmware trust database → signed loader (possibly through Debian shim) → trusted UKI/recovery image → optional authenticated root. Test image-loading trust **end to end**, not only firmware acceptance of first executable.
- **MOK constraint:** a key trusted by shim/MOK is not necessarily accepted by an arbitrary UEFI firmware `LoadImage()` call. Use a supported, tested chain or provision custom certificate in firmware `db` for controlled pilot hardware. Turnkey Secure Boot on arbitrary factory-key-only machines requires a separately validated signing/distribution strategy. Do not silently disable Secure Boot.
- **Secure Boot tiers (R01 vs R07):** UKIs built on the machine must be signed by a key enrolled in MOK or the firmware `db`. MOK enrollment requires a person to confirm it at the console in MokManager on the next boot, so a fully unattended installation with Secure Boot is impossible on machines that only carry factory keys. The project therefore supports three explicit tiers, and each installation records which tier it is in:
  - **Tier A — pre-enrolled key:** the project or site key is already in `db` (or MOK) before installation, as in lab and pilot fleets. Full chain, unattended installation.
  - **Tier B — interactive MOK enrollment:** installation is unattended up to one console confirmation in MokManager on first boot. Full chain once enrolled.
  - **Tier C — distribution-signed only:** Debian-signed shim, systemd-boot and kernel with Type #1 entries and no local signing key. No enrollment, but the initramfs and command line are not authenticated; this tier is documented as reduced assurance and never described as an equivalent chain. The publisher emits Type #1 entries instead of UKIs in this tier, and whether the chain verifies end to end under Debian's shim is part of risk 1 (§12).
- **Microsoft CA transition:** the Microsoft Corporation UEFI CA 2011, which signs shim, expired on June 27, 2026. Since October 2025 new shims are signed with both the 2011 and 2023 CAs; Debian 13 carries `shim-signed` 1.51~1+deb13u1 (shim 16.1). Expiry does not invalidate already-signed binaries, but machines with only one of the CAs in `db`, and SBAT/DBX revocations, are test-matrix rows (§10), not assumptions.
- **Kernel module signatures:** Debian signs kernel modules with an ephemeral per-build key embedded in that build's kernel. Under Secure Boot (lockdown) a kernel cannot load modules from another build, which is why §6.1 treats module-tree identity as part of each image.
- **Signing key storage:** keep keys off ESP. Unattended signing from mutable Debian root is operationally convenient but trusts that root; hardware-backed or offline signing is a later higher-assurance choice.
- **Recovery freshness:** protected does not mean permanently unpatched. Recovery receives *separate* signed updates with its own A/B backup and an independent rescue path. Implemented by `vintner recovery-update` ([`recovery-update.md`](recovery-update.md)).
- **BIOS trust limit:** ordinary BIOS offers no firmware Secure Boot root of trust; file hashes stored on writable media do not establish tamper resistance. Treat BIOS as reliability-first unless equipped with a separate hardware trust arrangement.
- **Metadata threat model:** unsigned configuration must not alter a verified root/hash target or bypass enforcement. Untrusted disk labels, paths, and operator-selected recovery features need explicit handling.
- **FAT/ESP:** read-only normal mount limits accidental writes, not root malware; evaluate power loss and metadata integrity rather than calling FAT renames fully transactional.
- **Encryption:** first release may support LUKS root via established initramfs utilities. Recovery unlocking requires explicit user action unless a defensible TPM policy is designed; don't put unsealed secrets in ESP.
- **Root integrity:** UEFI Secure Boot of a UKI does not authenticate a mutable Debian root filesystem; use dm-verity later for full chain and document the difference.

## 9. Phases and exit gates

| Phase | Deliverables | Exit gate |
|---|---|---|
| **0 — upstream baselines** | Pinned Debian 13, systemd-boot, GRUB, Limine, FreeLoader references; license/SBOM notes; QEMU/OVMF/SeaBIOS harness | Reproducible ordinary Debian boot under both firmwares; upstream behavior recorded |
| **1 — independent boot platform** | Project-owned boot paths; hidden UEFI/BIOS menus; minimal recovery image (shell, read-only root mount, logs; the full WP-006 toolset follows later); scripted installation in QEMU (Debian Installer integration is phase 5) | Fresh installation and deliberately corrupted Debian root can still select recovery; ordinary package ops, including the §5 package-relation lifecycle test, leave loader+recovery hashes unchanged |
| **2 — versioned image publication** | UKI generator + BIOS kernel/initrd slots, exclusive lock, image verifier, postinst/initramfs adapters | Kernel upgrade and initramfs-only regeneration create a bootable candidate, preserving known-good |
| **3 — trial, blessing, fallback** | Cross-backend slot API; UEFI BLS counter; GRUB env trial logic; health gate | Inject failed kernel, incomplete boot, forced power cycle and hung boot; correct fallback after bounded attempts |
| **4 — Secure Boot/robustness** | Controlled key enrollment, signed chain, recovery signing, revocation plan; power-cut tests | Tampered images rejected; 100% of scripted publication interruption points preserve bootable fallback/recovery in tested configurations |
| **5 — installer and compatibility** | Debian Installer preseed integration, upgrade audits, BIOS/GPT+UEFI/GPT + existing ESP test cases, documentation | Installer fully configures system, upgrade matrix passes without modifying platform infrastructure |
| **6 — graphics and performance** | Plymouth BGRT theme, early framebuffer behavior, rescue accessibility, boot timings | No avoidable menu/console flash on reference UEFI GPUs; cold-boot timing and failure UX documented |
| **7 — transactional OS (optional)** | RAUC or sysupdate evaluation, dual root slots/snapshots, dm-verity optional | Deliberately broken entire Debian userspace rolls back to previous root+kernel pair |

**Gate priority:** 1 → 2 → 3 before splash polishing. If BIOS/UEFI parity becomes a blocker, ship UEFI as a supported release first and classify BIOS as experimental until phase 3 passes, rather than weakening rollback guarantees.

## 10. Test plan and CI matrix

Matrix axes:

- Firmware: OVMF UEFI without Secure Boot, OVMF UEFI with Secure Boot, SeaBIOS legacy BIOS. Secure Boot variable stores: `db` with only the Microsoft UEFI CA 2011, only the 2023 CA, both, and a project test key; SBAT and DBX revocation levels current and one step ahead. Test keys are enrolled into OVMF variable stores with `virt-fw-vars` (`python3-virt-firmware`).
- Distribution: Debian 13 is the blocking lane; Debian testing (currently forky) runs as a non-blocking lane to catch upcoming changes early: `.github/workflows/qemu-testing.yml` runs the product path (`ci/install/run.sh`, `SUITE=testing`) on pushes to main, weekly and on request, with `continue-on-error`. Only that row runs there; the other rows stay on Debian 13.
- Storage: GPT ESP + BIOS Boot Partition + boot storage, MBR BIOS (if supported), existing small Windows ESP (100–300 MiB) plus a new boot storage partition, single disk and two disks.
- Root: ext4/plain first; LUKS, LVM, Btrfs and Secure Boot combinations behind distinct tested features. BIOS trial state must keep working on a LUKS, LVM or Btrfs root because `grubenv` never lives there.
- Kernel lifecycle: new ABI install, same ABI initramfs rebuild, same-ABI Debian revision, old kernel removal, `apt autoremove` with retained images, DKMS rebuild (module-tree identity changes), APT interrupted mid-transaction, disk full.
- Package lifecycle (§5): install, upgrade and remove each conflicting or adjacent package (`systemd-boot`, `grub-pc`, `grub-efi-amd64`, `shim-signed`, `systemd-ukify`, `dracut`) and assert loader, recovery and NVRAM hashes are unchanged and nothing is written to the ESP or boot storage outside the publisher.
- Selection policy (§4.1): all ordinary entries bad → recovery boots without input; foreign UKI or Type #1 entry placed in `/EFI/Linux/` or `/loader/entries/` → not selected and reported; stale `LoaderEntryDefault` → reported; key-press menu still reachable with `timeout 0`.
- Failure injection: candidate missing, hash mismatch, broken command line, malformed image, missing modules, root absent, filesystem damaged, before/after metadata commits, reboot/power cut during publication, repeated crash, permanent hang with/without watchdog.
- Recovery: menu invocation, automatic fallback, mount root read-only, stage prior known-good, recovery independently boots if `/usr` unavailable.
- Security: signed/untrusted UKI, revoked certificate simulation, MOK-vs-db trust behavior, each Secure Boot tier (§8), tampered fallback, unsigned config changes, image downgrade/rollback policy, malicious disk labels/paths.
- Graphics: Intel/AMD/NVIDIA-relevant modes, firmware BGRT present/absent, GOP simple framebuffer to KMS transition, encrypted root prompt, serial/headless fallback. The firmware's GOP mode against the monitor's EDID-preferred mode: resolution of the early framebuffer and whether the logo survives a mode change. GOP without a linear framebuffer (`PixelBltOnly`), where Linux has no early framebuffer. On BIOS, VGA text against a VBE linear framebuffer.

CI should record serial logs, QEMU exit reason, UEFI variables, BLS entry changes, GRUB environment state, root selection, image hashes, and mounted root identity. Add deterministic filesystem image fault-injection harnesses. CI runs QEMU with KVM where the runner exposes `/dev/kvm` and falls back to TCG with longer timeouts otherwise. No hardware experiments until virtual no-loss upgrade/recovery tests pass.

## 11. Repository outline

```text
vintner-boot/
├── debian/                     # Debian source packaging only: control, rules, changelog, *.install
├── docs/
│   ├── architecture.md
│   ├── security-threat-model.md
│   ├── accepted-platforms.md
│   └── adr/
├── third_party/                # pinned refs/manifest and license inventory, not unchecked copies
├── schema/                     # manifest, configuration and state-machine definitions shared by host and recovery
├── src/                        # core tool: CLI, publisher, health, backend interface (layout set by ADR-0002)
├── firmware/
│   ├── uefi/                   # loader.conf, entry naming and sort policy (§4.1)
│   ├── bios/                   # static grub.cfg and grubenv interface
│   └── experimental-limine/
├── integration/                # files installed onto Debian systems
│   ├── kernel-hooks/
│   ├── initramfs-hooks/
│   ├── systemd-units/
│   └── installer/
├── recovery/                   # recovery image build target
│   ├── kernel-config/
│   ├── initramfs/
│   ├── tools/
│   └── tests/
├── graphics/
│   └── plymouth-theme/
├── ci/
│   ├── qemu-ovmf/
│   ├── qemu-seabios/
│   └── fault-injection/
└── examples/
    ├── disk-layouts/
    └── configs/
```

A top-level `debian/` directory is reserved by Debian tooling (`dpkg-buildpackage`, `gbp`) for the source package's `control`, `rules` and related files, so it holds packaging only; files installed onto target systems live under `integration/`. The former `policy/`, `image-builder/` and `update/` trees are merged into `schema/` (language-neutral definitions) and `src/` (one code base for the CLI, publisher, platform updater and health checks), because they share the state model and are built together.

Backend interface (semantics, not final API signatures): `list_images`, `publish_candidate`, `set_trial(image, tries)`, `get_booted_image`, `mark_good`, `mark_bad`, `set_recovery_next_boot`, `get_platform_health`. Represent logical `GOOD`/`TRYING` states at this layer; let systemd-boot and GRUB implement their own persistent formats. Recovery is separately protected from normal publisher access.

## 12. Key risks / decisions still to verify

1. **UEFI Secure Boot with Debian shim and custom images:** actual downstream trust policy must be tested under the shipping Debian 13 shim/systemd-boot binary combination (`systemd-boot-efi-amd64-signed` loaded by `shim-signed` 1.51~1+deb13u1), for each tier in §8. MOK does not automatically guarantee generic EFI image acceptance. Pin a lab test matrix, including the 2011/2023 Microsoft CA combinations, before any release claim. For tier B in QEMU this is answered: `ci/mok-chain` shows on these binaries that shim and systemd-boot accept a machine-signed loader and UKI when, and only when, the machine certificate is in the MOK list, with either Microsoft CA in `db` (`docs/secure-boot.md` §8). Real firmware and tier C are still open.
2. **Limine updater conflict:** config hash embedded into loader could force loader resigning for each changing kernel path/hash. A static fixed-slot config and separate signed manifest may work, but is a design change requiring analysis. No Limine trial-counter protocol equivalent to systemd-boot's is assumed.
3. **GRUB BIOS state robustness:** the write location is now fixed (boot storage partition, §4). The trial and fallback logic in `firmware/bios/grub.cfg` passes `ci/bios-trial` on Debian's GRUB 2.12-9+deb13u2. A 1 KiB block torn across its two 512-byte sectors loads without error and mixes any variable that straddles them, so `firmware/bios/INTERFACE.md` keeps every variable in the first sector. Power cuts on real hardware, including whether its sector writes are atomic, are still unverified.
4. **Kernel/module coherence:** prior kernel rollback with mutable root may fail after `apt` removes modules or DKMS, a same-ABI revision or firmware updates change the tree in place; §6.1 limits v1 to detection, package pinning and different-ABI fallback. Per-image module snapshots or full root snapshots/slots are the upgrade path.
5. **Recovery longevity:** independent recovery on same disk does not survive complete disk failure; offer external rescue media and documented firmware-entry reconstruction.
6. **Unattended reboot on hang:** boot counter cannot advance if a hung machine never restarts; watch the availability of watchdogs and document fallback limitations. Measured by the Wine Explorer integration on 2026-11-12 (Debian kernel 6.12.116, systemd 257.13, OVMF 2025.02-8+deb13u1, `RuntimeWatchdogSec=0`), on QEMU q35 only: the chipset's TCO watchdog (`iTCO_wdt`) is fed by the kernel from early boot, and once the kernel hangs or panics (even with `kernel.panic=0`) the OVMF VM is reset after 45–60 s, so the try is spent and the counter advances. Under SeaBIOS a panic was still waiting after 75 s, and stopping the timer made a UEFI panic wait longer than 120 s. So a hang falls back by itself only where the platform's watchdog is running at boot; vintner does not arm one, and real hardware, whose firmware may leave the TCO halted, is unverified. Do not rely on it: a machine that never restarts needs the user's power button.
7. **Windows dual boot:** some firmware resets boot order or Windows servicing adjusts ESP entries; never overwrite `\EFI\Microsoft\Boot` or automatic Windows boot entries. Firmware/NVRAM resilience tests required.
8. **Boot platform safety vs freezes:** immutable baseline avoids accidental changes but may accumulate vulnerabilities and revocations. Signed, rollback-safe, intentionally invoked platform updates are required.
9. **Shared BLS namespace:** systemd-boot scans `/loader/entries/` and `/EFI/Linux/` on the ESP and XBOOTLDR for every installed OS and tool, and only one `loader.conf` exists per ESP. Another systemd-boot-based OS on the same ESP would contend for `loader.conf`; v1 detects and reports this rather than supporting it.
10. **Undocumented all-bad behaviour:** upstream documents that bad entries sort after non-bad ones, but not what happens when every entry matching `default` is bad. The recovery-on-exhaustion design in §4.1 holds only while its CI test (`ci/selection-policy`, run by `qemu-tests.yml`) passes on the pinned systemd-boot version. It passed on 257.13-1~deb13u1 and must be re-run on every loader payload update.

## 13. Immediate engineering work packages

- **WP-001:** build reproducible Debian 13 images and QEMU/OVMF+SeaBIOS test harness, including OVMF variable stores for the Secure Boot rows in §10; capture baseline GRUB and systemd-boot results.
- **WP-002:** define signed image manifest schema (including module-tree identity, §6.1), explicit partition layout constraints and measured image budget (§5), the `loader.conf` and entry naming/sort policy (§4.1), and backend-independent state machine. Produce architecture decision records, including ADR-0002 (implementation language, §16).
- **WP-003:** prototype UEFI UKI publication with systemd-boot counting and recovery UKI; demonstrate failure fallback, including the all-bad → recovery case, without modifying installed Debian root.
- **WP-004:** prototype BIOS minimal GRUB config and grubenv trial/fallback on the boot storage partition; verify known-good kernel modules retained.
- **WP-005:** implement Debian postinst/postrm/initramfs hooks, lock, coalescing and publish transaction; write the package-relation lifecycle tests from §5.
- **WP-006:** build independent recovery Linux image with root diagnostics, rollback command, and logging; verify unavailable `/usr` case. A minimal version (shell, read-only root mount, logs) is delivered first for phase 1.
- **WP-007:** installer integration in Debian Installer and upgrade lifecycle audit; verify no cross-package overwrites on ESP.
- **WP-008:** Secure Boot test matrix, threat model, key provisioning procedure, and recovery revocation rehearsal.
- **WP-009:** BGRT/Plymouth polish, boot metrics, accessible recovery UX.
- **WP-010:** isolated Limine experiment against baseline: BIOS/UEFI boot, secure configuration update lifecycle, fallback, and recovery. Promote only if parity is shown.

## 14. Source index (upstream references)

- ReactOS FreeLoader code: https://github.com/reactos/reactos/tree/master/boot/freeldr/freeldr ; BGRT: https://github.com/reactos/reactos/blob/master/boot/freeldr/freeldr/arch/uefi/uefivid.c ; experimental spinner https://github.com/reactos/reactos/pull/8831
- LiberNT FreeLoader graphics, at commit `75498be`: GOP mode selection from EDID, BGRT validation, rotation and redraw: https://github.com/ahmedarif193/LiberNT/blob/75498be9ebfb92369a57ba29315b9b57f2e8bb60/boot/freeldr/freeldr/arch/uefi/uefivid.c ; framebuffer console: https://github.com/ahmedarif193/LiberNT/blob/75498be9ebfb92369a57ba29315b9b57f2e8bb60/boot/freeldr/freeldr/arch/vidfb.c ; BIOS VBE linear framebuffer: https://github.com/ahmedarif193/LiberNT/blob/75498be9ebfb92369a57ba29315b9b57f2e8bb60/boot/freeldr/freeldr/arch/i386/pc/pcvideo.c
- Limine v12 usage/security: https://github.com/limine-bootloader/limine/blob/v12.x/USAGE.md ; configuration: https://github.com/limine-bootloader/limine/blob/v12.x/CONFIG.md
- systemd-boot: https://manpages.debian.org/trixie/systemd-boot/systemd-boot.7.en.html
- Automatic boot assessment: https://github.com/systemd/systemd/blob/main/docs/AUTOMATIC_BOOT_ASSESSMENT.md
- Boot Loader Specification: https://uapi-group.org/specifications/specs/boot_loader_specification/
- kernel-install Debian 13: https://manpages.debian.org/trixie/systemd/kernel-install.8.en.html
- Debian UKI: https://wiki.debian.org/UKI
- Debian Secure Boot: https://wiki.debian.org/SecureBoot
- Debian kernel hooks: https://kernel-team.pages.debian.net/kernel-handbook/ch-update-hooks.html
- Debian Installer Trixie preseed: https://www.debian.org/releases/trixie/amd64/apbs04.en.html (pinned to `trixie`; the `stable` alias moves when Debian 14 is released)
- Debian Plymouth: https://wiki.debian.org/plymouth
- dracut hostonly: https://github.com/dracut-ng/dracut/blob/main/man/dracut.8.adoc
- Petitboot: https://open-power.github.io/petitboot/overview.html
- LinuxBoot overview: https://book.linuxboot.org/
- Heads architecture: https://github.com/linuxboot/heads/blob/master/doc/architecture.md
- u-root: https://github.com/u-root/u-root
- U-Boot verified boot: https://docs.u-boot.org/en/latest/usage/fit/verified-boot.html
- U-Boot bootcount: https://docs.u-boot.org/en/v2026.04/api/bootcount.html
- RAUC integration: https://github.com/rauc/rauc/blob/master/docs/integration.rst
- RAUC GRUB example: https://github.com/rauc/rauc/blob/master/docs/examples.rst
- systemd-sysupdate: https://github.com/systemd/systemd/blob/main/man/systemd-sysupdate.xml
- dm-verity: https://docs.kernel.org/admin-guide/device-mapper/verity.html
- systemd-boot `loader.conf` (Debian 13): https://manpages.debian.org/trixie/systemd-boot/loader.conf.5.en.html
- Discoverable Partitions Specification (XBOOTLDR type): https://uapi-group.org/specifications/specs/discoverable_partitions_specification/
- Debian 13 `systemd-boot` file list: https://packages.debian.org/trixie/amd64/systemd-boot/filelist
- Debian `systemd-boot-efi-amd64-signed`: https://packages.debian.org/search?keywords=systemd-boot-efi-amd64-signed&searchon=names&suite=all&section=all
- Debian `shim-signed` changelog (Trixie): https://tracker.debian.org/media/packages/s/shim-signed/changelog-1.511deb13u1
- GRUB environment block: https://www.gnu.org/software/grub/manual/grub/html_node/Environment-block.html
- Debian ephemeral module signing key announcement: https://lists.reproducible-builds.org/pipermail/rb-general/2023-September/003079.html
- Microsoft 2011 Secure Boot CA expiry: https://www.redhat.com/en/blog/expiration-secure-boot-signing-certificates-2026

## 15. Final go/no-go decision

The project's first release should be judged on unattended installation, autonomous recovery, image publication, and resistance to routine Debian updates—not whether it uses a single bootloader for both firmware families or perfectly imitates the Windows dots. **Go** if phases 0–5 satisfy the acceptance gates. **No-go** if kernel updates can invalidate recovery, if Secure Boot trust is unverified, if boot counting is only simulated in userspace, or if an interrupted update can erase the last good boot path.

## 16. Decisions

| ID | Decision | Outcome |
|---|---|---|
| ADR-0002 | Implementation language and license | Go, standard library only, one static `vintner` binary shared with the recovery image; POSIX `sh` hook shims; GPL-2.0-or-later ([ADR-0002](adr/0002-implementation-language.md)) |
| ADR-0003 | Entry naming and boot counting | Names and `.osrel` fields fixed; every ordinary image stays counted and is re-armed after each good boot ([ADR-0003](adr/0003-uefi-entry-naming-and-boot-counting.md)) |
| D1 | Recovery console authentication | None in v1, valid only while nothing unlocks the disk automatically ([threat model](security-threat-model.md) T9) |
| D2 | Tier A key model | Per-machine signing keys; no shared site signing key on machines (threat model T3) |
| D3 | Image anti-rollback | None in v1 beyond SBAT; documented (threat model T2) |
| D4 | Boot storage mount | On demand only, at `/run/vintner/boot` in the vintner services' own mount namespace; never in fstab; found by `vintner.bootstorage=PARTUUID=` on the kernel command line (§5) |

## 17. Change log

**Revision 2.10 (November 2026)** — WO-0010 5.3, out-of-tree modules. Measured on Debian 13's 6.12 kernel in QEMU: with Secure Boot on, a module signed with the machine key loads in tier B (shim's MOK list, `.machine` keyring) **and in tier A** (the module check falls back to the `.platform` keyring, which holds `db`), so the work order's "tier A cannot load DKMS modules" is withdrawn ([`secure-boot.md`](secure-boot.md) §9.1). `vintner install` writes the DKMS drop-in that signs with the machine key; `vintner publish` treats a changed module tree as a change (§6.1); the health report and `vintner status` name out-of-date images and report the module state per tier.

**Revision 2.9 (November 2026)** — WO-0010 5.2, second part: tier B is implemented. `vintner install --secure-boot B` installs Debian's shim and MokManager from `vintner-platform`'s payload and writes the request for MokManager; `vintner secureboot request` writes it alone; the publisher signs as in tier A, and the health service reports a certificate that is not in the MOK list. The owner decided both questions of [`secure-boot.md`](secure-boot.md) §8.9 as proposed. `ci/secure-boot-b` proves the installed system in QEMU.

**Revision 2.8 (November 2026)** — WO-0010 5.2, first part: the tier B design ([`secure-boot.md`](secure-boot.md) §8) and `ci/mok-chain`, which proves its chain in QEMU; §12 risk 1 records the result.

**Revision 2.7 (November 2026)** — `vintner-platform` now has `Recommends: grub-common`, so a default install has the `grub-mkimage` that `vintner install` needs on BIOS (§5 table; `ci/package/install-test.sh` rows E).

**Revision 2.6 (November 2026)** — WO-0010 Phase 4 note: §12 risk 6 records the watchdog behaviour measured on QEMU (OVMF resets a hung kernel after 45–60 s through the TCO watchdog; SeaBIOS does not), as measured on that VM only, not a guarantee.

**Revision 2.5 (November 2026)** — WO-0010 Phase 4 note: architecture §5 records where `update-grub` and its kernel hooks come from (`grub2-common`, not `grub-common`), so `grub-common` for `grub-mkimage` is safe and needs no `Conflicts`.

**Revision 2.4 (November 2026)** — WO-0010 4.6: [`health-checks.md`](health-checks.md) is the contract for a product's own checks: units `Before=` and `RequiredBy=boot-complete.target`, the Windows last-known-good rule, first-boot setup, variant boots, short descriptions on serial.

**Revision 2.3 (November 2026)** — WO-0010 4.7 fix: a read-only mount of boot storage or the ESP that another holder has mounted read-write no longer fails with EBUSY; vintner binds the existing mount read-only (found by Wine Explorer: `vintner menu-timeout` failed on every install whose ESP is mounted rw, [`status.md`](status.md)).

**Revision 2.2 (November 2026)** — WO-0010 4.7:

- §3 P1 and §4.1: `vintner menu-timeout [--json] [<seconds>]` shows or sets how long the menu is shown at every boot (0 to 3600, 0 hidden as installed). UEFI keeps it in the `timeout` line of the ESP's `loader.conf`, BIOS in the grubenv variable `VINTNER_TIMEOUT`, which `grub.cfg` honours after a pending `next-boot` request. Setting it removes a `LoaderConfigTimeout` that the menu keys wrote ([`menu-timeout.md`](menu-timeout.md)).

**Revision 2.1 (November 2026)** — WO-0010 4.2:

- §3 P1 kernel command line (D-B): `/etc/kernel/cmdline` is read at every publish and composes the new image's line (`root=… ro <options> vintner.bootstorage=…`), replacing what the earlier line carried; without the file the earlier line is carried forward. The file may not name `root=`, `ro`/`rw` or `vintner.*`. `vintner cmdline show|set [--json]` edits it and publishes a generation for the running kernel, so a bad option is a `TRYING` image that falls back ([`cmdline.md`](cmdline.md)). `ci/candidate-fallback` B5 and C1 show the fallback.

**Revision 2.0 (November 2026)** — WO-0010 4.8:

- §3 P1 menu key: F8 (or any key) on UEFI, Shift on BIOS, where GRUB cannot see F8 without a delay. No boot delay is added (R10). `ci/selection-policy` S21 and `ci/bios-trial` B26 hold both ([`menu-key.md`](menu-key.md)).

**Revision 1.9 (November 2026)** — WO-0010 4.5:

- §3 P1 "common status/reporting commands": `vintner status [--json]` reports each generation (state, date, ABI, variants, tries left), the booted image and its failed attempts (not counting this boot), newest and previous GOOD, health, tier, firmware and whether out-of-tree modules can load. Read-only, no lock, readable early in boot. On BIOS `grub.cfg` adds `vintner.image=<dir>` to every image it boots, so the booted image is known after bless ([`status.md`](status.md)).

**Revision 1.8 (November 2026)** — WO-0010 4.9:

- §3 P1: `/etc/vintner/product.conf` (`name=`) replaces the installed `PRETTY_NAME` in the title of every ordinary and variant entry on both firmwares; `/etc/os-release` is untouched. Read at every publish, no file means `PRETTY_NAME` ([`product.md`](product.md)).

**Revision 1.7 (November 2026)** — WO-0010 4.4:

- §3 P1 and §11 `set_recovery_next_boot`: `vintner next-boot recovery | previous-good | generation <n> | variant <id> | menu | clear` sets one request for the next boot, through `LoaderEntryOneShot` and `LoaderConfigTimeoutOneShot` on UEFI and the grubenv variable `VINTNER_NEXT` on BIOS. It restarts nothing. The request is consumed by the loader, counts like the boot it is, and is not a health finding ([`next-boot.md`](next-boot.md)).

**Revision 1.6 (November 2026)** — WO-0010 4.3 and 4.1:

- §4.1 names in menus: ordinary entries show the product's name and the publish date, recovery shows "Recovery Console" and "Recovery Console (backup)" or the product's `--recovery-title`, and both loaders show the same text with no "vintner" in it (ADR-0003 table).
- §4.1 and ADR-0003 record the product variants: no counter, a name outside `default vintner-*`, a sort position directly after their generation, and no boot-state change when one boots.

**Revision 1.5 (October 16, 2026)** — from a review of LiberNT, a ReactOS fork:

- LiberNT added to §7 as a graphics reference; nothing in it changes boot selection, counting or recovery.
- §4 "Graphics" records the display-mode tradeoff for phase 6 and the BIOS text-mode handoff.
- §10 graphics tests add the EDID-preferred mode, GOP without a linear framebuffer, and the BIOS VBE framebuffer.

**Revision 1.4 (October 15, 2026)** — from the package lifecycle test (`ci/lifecycle/packages/`):

- The installer removes `\EFI\debian` and its boot entry before it purges the stock loader packages, purges with `--allow-remove-essential`, and verifies the project loader again afterwards (§5).

**Revision 1.3 (October 15, 2026)** — decisions recorded:

- Boot storage is mounted only on demand, privately, by the vintner services (D4, §5).

**Revision 1.2 (October 14, 2026)** — decisions recorded:

- `systemd-boot` is now a `Conflicts` of `vintner-platform`: its postinst takes over the ESP and NVRAM even with `layout=other` (§5).
- Accepted ADR-0002 (Go, GPL-2.0-or-later) and ADR-0003 (entry naming; re-arm boot counting). Updated §4 "Health and blessing", the `systemd-boot` row in §5 and §6 steps 6 and 7 to the re-arm model.
- Recorded threat model decisions D1 to D3 and replaced the open decisions table with the decisions taken (§16).

**Revision 1.1 (October 14, 2026)** — amendments from the plan review:

- Named the project `vintner-boot` and the package/entry prefix `vintner`.
- Required: made Debian package relations explicit (§5), including masking `systemd-boot-update.service`, conflicting with `grub-pc`, `grub-efi-amd64` and `shim-signed`, and setting kernel-install `layout=other`.
- Required: added the systemd-boot selection policy (§4.1) and the all-bad → recovery acceptance test.
- Required: replaced the optional boot/recovery storage with a mandatory XBOOTLDR boot storage partition and an image budget, so an existing small ESP is never resized (§5).
- Required: fixed the BIOS `grubenv` location to plain, unencrypted boot storage (§4).
- Required: added Secure Boot tiers, the Microsoft 2011 CA expiry and Debian's ephemeral module signing key (§8).
- Required: added module-tree coherence rules (§6.1).
- Suggested: reserved top-level `debian/` for packaging and merged `policy/`, `image-builder/` and `update/` into `schema/` and `src/` (§11); reduced v1 to three packages with an inert payload package (§5); moved a minimal recovery image into phase 1 and Debian Installer integration to phase 5 (§9); restricted writes to `\EFI\BOOT\BOOTX64.EFI` (R13); tied health checks to `boot-complete.target` (§4); pinned the preseed reference to `trixie` and added a non-blocking Debian testing lane (§10, §14); added OVMF Secure Boot variable stores via `virt-fw-vars` and KVM/TCG handling (§10); corrected the licensing note (§7).
