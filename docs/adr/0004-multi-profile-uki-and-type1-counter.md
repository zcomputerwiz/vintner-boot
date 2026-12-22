# ADR-0004: one multi-profile UKI per generation, counted on a Type #1 entry

- **Status:** Accepted and implemented; the default since 2026-12-21. `/etc/vintner/layout` containing `separate` keeps the original layout ([`docs/variants.md`](../variants.md)).
- **Date:** 2026-12-19
- **Amends:** [ADR-0003](0003-uefi-entry-naming-and-boot-counting.md) (variants, and where the counter lives); [`docs/variants.md`](../variants.md)
- **Evidence:** [`ci/multi-profile`](../../ci/multi-profile/README.md), run on Debian 13's systemd-boot 257.13 and `ukify`; a static review against the systemd v257 sources by the WineExplorer Orchestrator session and Codex

## Context

On UEFI every generation is a full UKI, and every variant (Safe Mode, basic video, boot logging; [`docs/variants.md`](../variants.md)) is another full UKI with the same kernel and initramfs and a different command line. On firmware `both` one generation takes about 433 MiB: the UKI, one UKI per variant, and the BIOS slot (WO-0010 image-budget measurements). The variants carry nothing the ordinary UKI lacks except a command line.

systemd 257 can hold several **profiles** in one UKI. Profile 0 is the base; another profile overrides only the sections it names, so a variant profile carries only `.cmdline` and shares the kernel and initramfs. systemd-boot lists each profile as its own menu entry.

The obstacle is decision D-D ([`docs/variants.md`](../variants.md)): booting a variant must neither spend nor earn a try. Today that holds because a variant is its own file with no counter in its name. systemd-boot keeps the counter in the **file name** and spends it before it starts the image, whatever profile is chosen, so every profile of one counted UKI shares one counter. A variant boot of a counted multi-profile UKI would spend a try of the ordinary image.

Two ways around that were considered:

1. **Refund the try in `vintner bless`**: when the command line has `vintner.variant=`, rename the file back (`+2-1` to `+3`). Rejected. A crash or power cut between the spend and the refund loses a try; a counter at zero saturates (`+0` becomes `+0-(N+1)`), so the inverse can grant a try that was never there; bless and the health service both run in a variant boot, so the refund needs serialising; the evidence for it (`LoaderBootCountPath`, `vintner.variant=`) is not authenticated, and without Secure Boot a menu editor can add `vintner.variant=`; reconcile would have to defer destructive cleanup during the refund. The invariant could not hold on every variant boot (a panic or an initramfs failure before bless spends a try).
2. **Put the counter somewhere else than the UKI's name.** Accepted.

## Decision

Each generation is **one UKI with no counter**, stored outside `/EFI/Linux`, and **Type #1 boot entries** (`.conf` files) point at it. The counter lives on the `.conf` name.

On the boot storage (XBOOTLDR) partition:

| Path | Role |
|---|---|
| `/EFI/vintner/vintner-os-<gen>.efi` | the generation's UKI, no counter, signed once after all profiles are assembled. Profile 0 is the ordinary boot. Each variant is a further profile whose `.cmdline` is the ordinary command line, the product's tokens and `vintner.variant=<id>` |
| `/loader/entries/vintner-os-<gen>+<left>-<done>.conf` | the ordinary entry: `title`, `sort-key vintner-os`, `version <gen>`, `efi /EFI/vintner/vintner-os-<gen>.efi`. systemd-boot counts it by renaming the `.conf`; `vintner bless` re-arms it (option B of ADR-0003) by renaming the `.conf` |
| `/loader/entries/vintner_variant-os-<gen>-<id>.conf` | one per variant, **no counter**: `title`, `sort-key vintner-os`, `version <gen>~<id>`, the same `efi` line, and `options @<n>`, where `<n>` is the variant's profile number |
| `/EFI/Linux/vintner-recovery-{a,b}…efi` | recovery images, **unchanged**: ordinary counted UKIs |

The UKI and its `.conf` files must be on the same file system (a Type #1 `efi` path is relative to the partition that holds the entry). A variant's profile number is part of the manifest contract: the manifest records it per variant.

What this keeps and what it changes:

- **D-C and D-D hold with no refund and no crash window.** The variant entry has no counter, so a variant boot renames nothing. Only the ordinary entry's `.conf` carries a counter, and only a boot of profile 0 through it spends a try. The `ci/multi-profile` scenarios P4, P5 and P9 prove this on Debian's systemd-boot, with and without Secure Boot.
- **Selection policy is unchanged.** `default vintner-*` still selects the first non-bad ordinary entry, then recovery A, then recovery B. The variant entry's ID does not start with `vintner-` (`vintner_variant-…`), as in ADR-0003, so a variant is never the default and never beats recovery (P4, P6). The ID of a Type #1 entry is the file name without `.conf` and without the counter, as for a UKI.
- **Menu order is unchanged:** each generation, then its variants, then the next older generation (P7).
- **Secure Boot.** The stub applies `@<n>` as the profile selector before Secure Boot's command-line restriction, so it works on a signed UKI. All real parameters live in the signed profile's `.cmdline`; nothing is read from the `options` line except `@<n>`. Renaming the UKI or the `.conf` does not touch the signature; changing any profile means signing again. The `.conf` files are not signed: an attacker who can write boot storage could already add or delete UKIs, and can now also point a `.conf` at a different UKI that is signed. That is the same trust boundary as threat T5 and the threat model is amended to say so.
- **Recovery** stays as it is, so the all-bad case (recovery A without input) is unchanged and needs no new proof beyond P3 and P4.

## Consequences

- **Size.** A UEFI generation drops by one full UKI per variant: about 144 MiB with one variant, from 433.5 to about 289 MiB on firmware `both`. The BIOS slot is not affected.
- **Code that today reads or renames the UKI's file name moves to the `.conf`:** the publisher (builds the profiles with `ukify --join-profile`, writes the UKI, then the variant and ordinary `.conf` files in an order that is safe to interrupt), `vintner bless` and the health service (the `LoaderBootCountPath` points at a `.conf` under `/loader/entries`), reconcile and garbage collection (a generation's files are the UKI and its `.conf` files), install, `status`, and the manifest (`uefi` gets the UKI path and hash, `entries` the `.conf` names, each variant its profile number).
- **PCR 12.** The stub measures a nonzero profile selector into PCR 12. Checked with an emulated TPM (`ci/multi-profile` P10 to P16): an ordinary boot leaves PCR 12 at zero, as in the original layout, and a variant boot changes it to one value that is the same for that profile number in every generation. A policy bound to PCR 12 at zero therefore does not unlock in a variant. PCR 4 covers the whole signed image, all profiles; PCR 11 measures the effective sections of the chosen profile. `ukify` 257 regenerates `.pcrsig` per assembled profile. Whether recovery profiles may auto-unlock is a policy decision, not a mechanism.
- **`ukify` and systemd-boot 257 are required.** The publisher checks the version and, below it, keeps publishing one UKI per variant as today. Existing generations stay valid: the manifest records which layout an image uses, and reconcile, bless and garbage collection handle both until the last old generation is collected.
- **FAT.** A `.conf` rename is a directory-entry change like the UKI rename it replaces; bless uses a no-replace rename with a parent-directory sync and `syncfs`, as upstream does. Exact `fsck.fat` outcomes after an interrupted rename are not yet tested.
- **Safe Mode count.** Counting Safe Mode boots per generation, for a product to use, is kept outside the ESP and deduplicated per boot. It is information only; it changes no state.
- **Verified by `ci/multi-profile` (P1 to P16)** on Debian's own binaries, PCR 11 and 12 values included. Unlocking a LUKS disk with a TPM policy is checked by `ci/tpm-unlock` with an emulated TPM: only a policy on PCR 7, 11 and 12 together keeps out Safe Mode, an edited `.conf` and a forged PCR 11. **Not verified:** FAT durability, and any hardware, TPMs included.

## Implementation steps

Each step is its own pull request with its own QEMU rows; no P0 guarantee changes without one.

1. Manifest and schema: layout field, UKI and `.conf` names, variant profile numbers (`schema/manifest.md`); reconcile and garbage collection know both layouts.
2. Publisher: `ukify` version check, multi-profile build, ordered and interruptible write of the UKI, then the `.conf` files.
3. Bless, health and `status`: re-arm and read the counter on the `.conf`; variant boots change nothing.
4. Install and recovery paths; `docs/variants.md`, ADR-0003 amendment text, threat model.
5. QEMU rows in the publish, interrupt, candidate-fallback and bless lanes for the new layout, including interruption at each write and the last-try case.
