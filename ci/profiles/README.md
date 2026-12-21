# Multi-profile layout on a real kernel (ADR-0004)

Installs vintner on the shared Debian base disk (`ci/lib/vintner-base.sh`), generation 1 in the original layout, then removes `/etc/vintner/layout` so that the default, `profiles`, applies (the upgrade path), adds one variant, `safe`, and runs the layout through the real publisher (the initramfs hook), systemd-boot 257 from Debian, the bless service and `vintner next-boot`. UEFI only: the layout does not exist on BIOS.

```bash
recovery/build.sh && ci/profiles/run.sh
```

CI runs it as `profiles-uefi`. `ci/multi-profile` proves the loader side on synthetic UKIs; this row proves vintner's side of it on a real one.

| ID | Case | Expected |
|---|---|---|
| P1 | L1 | After the operation boot generation 2 is `TRYING`, `layout: profiles`, with variant `safe` as profile 1; `/EFI/vintner` holds exactly `vintner-os-2.efi` (the recorded SHA-256), `/loader/entries` exactly `vintner-os-2+3-0.conf` and `vintner_variant-os-2-safe.conf`, each with the recorded `conf_sha256` |
| P2 | L1 | `/EFI/Linux` is exactly what it was before: os-1 and recovery, nothing of generation 2 |
| P3 | L1 | Boot 1 selects `vintner-os-2.conf` (no `vintner.variant=` on its command line); bless re-arms the **entry** (`+3-0.conf`) and generation 2 is `GOOD` |
| P4 | L1 | After `vintner next-boot variant safe --generation 2` the next boot selects `vintner_variant-os-2-safe.conf` with `vintner.variant=safe`, and changes nothing: the same entry names and hashes, generation 2 still `GOOD` with the same `last_good` (D-D) |
| P5 | L1 | The boot after that is the ordinary entry again (the one-shot is spent) |
| P6 | L2 | A candidate that panics in the initramfs is counted on its entry: after tries 1, 2, 3 the entry is `+2-1`, `+1-2`, `+0-3`, and the variant entry never gets a counter |
| P7 | L2 | Boot 4 and 5 are os-1 (the original layout), `GOOD`; recovery never runs |
| P8 | L2 | Generation 2 is `FAILED` with its entry at `+0-3.conf`, and nothing about it changes on boot 5 |

Mixed layouts are part of the test: os-1 is in the original layout, generation 2 in `profiles`.
