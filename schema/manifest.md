# Installation manifest

The manifest records every boot image on one installation and its state. The publisher, the bless service, the health service and the recovery image read and write it. All of them use the same `vintner` binary (ADR-0002).

The firmware and boot loaders never read the manifest. Boot selection depends only on the files on boot storage and the boot counters in their names or in `grubenv` (architecture §4.1, ADR-0003). The manifest is not covered by any signature. A tampered manifest can mislead reporting and garbage collection, but it cannot make an unsigned image boot (threat model T1, T2).

## Storage

The manifest lives on the boot storage partition, so that recovery can read it without the Debian root:

```text
/vintner/state/manifest-a
/vintner/state/manifest-b
```

Each file is exactly two lines:

1. the manifest as one line of compact JSON, matching [`manifest.schema.json`](manifest.schema.json);
2. the lowercase hex SHA-256 of the bytes of line 1, excluding its newline.

A copy is **valid** if it has both lines, the hash matches, and the JSON parses and validates.

**Reading:** read both copies and use the valid one with the higher `seq`. If neither is valid, the installation is damaged. The health service reports it, the publisher refuses to publish, and recovery offers to rebuild the manifest from the files on boot storage.

**A field that the reader does not know:** a copy with one is not valid for a program that writes the manifest, because the field would be lost. `vintner status`, `vintner next-boot` and `vintner bless --recovery` write no manifest and ignore the field, because they also run from a recovery image, which can be much older than the installed vintner. A change that these three could get wrong by ignoring it needs a new `format`.

**Adding a field:** an installed vintner that is taken back to the version before must still find a valid copy. A new field may therefore be written only one stable release after the first one that can read it.

**Writing:** every change goes to the copy that does *not* hold the current highest valid `seq`. It is written with `seq` + 1, using these steps:

1. truncate and write the file;
2. `fsync` the file;
3. `fsync` the `/vintner/state` directory.

The copy holding the current state is never written. A power cut therefore leaves either the old state or the new one, never neither (R08). FAT gives no atomic rename-over, which is why two copies are used instead of a rename.

## Fields

The schema is authoritative. This table explains the intent.

| Field | Meaning |
|---|---|
| `format` | Manifest format version, currently `1` |
| `seq` | Write sequence number; see Storage |
| `installation_id` | UUID chosen at installation |
| `machine_id` | `/etc/machine-id` of the installed system, used to detect a cloned or swapped root (threat model T12) |
| `firmware` | `uefi`, `bios`, or `both` for mixed-firmware lab disks (architecture §5) |
| `secure_boot_tier` | `A`, `B`, `C` or `none` (architecture §8) |
| `signing` | Present and required in tiers `A` and `B`, forbidden in tier `none`. Object with `cert_sha256` (SHA-256 fingerprint of the machine certificate, 64 lowercase hex) |
| `root` | Root filesystem identity: GPT `partuuid` and filesystem `uuid` |
| `boot_storage` | `partuuid` of the boot storage partition. The publisher also puts it on every image's kernel command line as `vintner.bootstorage=PARTUUID=<partuuid>`, so the services can find and mount boot storage (architecture §5, D4) |
| `esp` | Optional. `partuuid` of the EFI System Partition. `vintner bless` mounts it read-only by this identity (it does not rely on `/boot/efi`) and reports side-loaded files there (threat model T6). The installer writes it on UEFI installs |
| `tries` | Boot counter value used for new and re-armed images (default 3) |
| `retain` | Number of ordinary images kept (default 3, architecture §5 image budget) |
| `next_generation` | The generation the next published image gets. It only ever increases (ADR-0003) |
| `images` | Ordinary images; see below |
| `recovery` | Recovery images `a` and `b`; see below |

An ordinary image record:

| Field | Meaning |
|---|---|
| `generation` | Publish generation, also its `IMAGE_VERSION` and file name stem (ADR-0003) |
| `state` | `STAGED`, `TRYING`, `GOOD` or `FAILED`; see [state-machine.md](state-machine.md) |
| `stale` | `true` when the installed module tree no longer matches `module_tree` (architecture §6.1). Not a state: a stale image keeps its state but does not count as the known-good fallback for R04. A DKMS build or removal makes the newest image of its kernel stale, and the next publish (run by DKMS's `post_transaction`, WO-0010 5.3) publishes a new generation that records the current tree, unless the newest image never booted good, which then records the tree itself |
| `kernel` | `abi` (for example `6.12.43+deb13-amd64`) and the Debian `package` and `version` it came from |
| `module_tree` | `kernel_sha256` (SHA-256 of `/boot/vmlinuz-<abi>` at publish time; it identifies the build and with it the module signing key), `modules_dep_sha256` (SHA-256 of `/lib/modules/<abi>/modules.dep`) and `dkms_sha256` (SHA-256 of the sorted list of `<path> <sha256>` lines for every file under `/lib/modules/<abi>/updates/dkms`, or of the empty string) |
| `cmdline` | Kernel command line embedded in the UKI or written to the BIOS `slot.cfg` |
| `layout` | Optional. Absent for the original UEFI layout, `separate` in `/etc/vintner/layout` (one counted UKI in `/EFI/Linux`, and one more uncounted UKI per variant). `profiles`, the default for new images, is the layout of [ADR-0004](../docs/adr/0004-multi-profile-uki-and-type1-counter.md): one uncounted multi-profile UKI `/EFI/vintner/vintner-os-<generation>.efi`, a counted Type #1 entry `/loader/entries/vintner-os-<generation>+<left>-<done>.conf` for the image, and an uncounted entry `/loader/entries/vintner_variant-os-<generation>-<id>.conf` per variant. It needs `uefi`. A manifest with this field is refused by a vintner that does not know it (unknown fields are an error), so an older vintner never misreads it |
| `uefi` | Present when `firmware` is `uefi` or `both`. `entry` is the file name stem `vintner-os-<generation>`, without counter or `.efi`; the counter changes on every boot, so the file is found by stem. `sha256` and `size` describe the UKI (in layout `profiles`, the multi-profile UKI, whose profile 0 is the ordinary boot). `conf_sha256` is the SHA-256 of the image's Type #1 entry, present exactly in layout `profiles` (the entry's content never changes; only its name carries the counter). `signed` is a boolean (true in tiers `A` and `B`, forbidden in tier `none`) |
| `bios` | Present when `firmware` is `bios` or `both`. `dir` is `/vintner/bios/os-<generation>`; `files` maps `vmlinuz`, `initrd.img` and `slot.cfg` to their SHA-256 |
| `variants` | Optional. The extra boot entries published with the image ([`docs/variants.md`](../docs/variants.md), WO-0010 4.3), each with `id`, `title`, `cmdline` (the image's command line, the product's tokens and `vintner.variant=<id>`) and, when `firmware` is `uefi` or `both`, `uefi` for its UKI: `entry` is the stem `vintner_variant-os-<generation>-<id>`, which has no counter. On BIOS the command line is in the image's `slot.cfg`, whose hash `bios` records. In layout `profiles` a variant has no `uefi` and no UKI of its own: `profile` (1 to 255, unique in the image; profile 0 is the ordinary boot) is its profile in the image's UKI, which its entry selects with `options @<profile>`, and `conf_sha256` is the hash of that entry. Both are forbidden in the original layout |
| `created` | When the image was staged (RFC 3339, UTC) |
| `first_good`, `last_good` | When the bless service first and last marked it good; `null` until then |

A recovery record has `slot` (`a` or `b`), `version` (its `IMAGE_VERSION`), and the same `uefi`/`bios` file descriptions with stems `vintner-recovery-a` / `vintner-recovery-b` and directories `/vintner/bios/recovery-a` / `-b`.

## Rebuilding

Recovery and `vintner manifest rebuild` reconstruct a manifest from boot storage when both copies are invalid. They do this by reading each vintner UKI's `.osrel` and `.uname` sections, or each BIOS slot's `slot.cfg` and the version string in its `vmlinuz` header. Fields that cannot be recovered from the files are reset to `null`: `module_tree` and the good timestamps. Every rebuilt ordinary image gets state `TRYING`, so nothing is trusted as GOOD until it boots again.
