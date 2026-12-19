# Multi-profile UKI spike

`run.sh` proves on Debian 13's own systemd-boot and stub that one **uncounted multi-profile UKI per generation**, with the boot counter on a **Type #1 entry** (`.conf`), keeps the vintner selection policy and keeps a variant boot from spending a try (decision D-D, [`docs/variants.md`](../../docs/variants.md)). It is the feasibility test for the design that replaces one extra full UKI per variant by a profile inside the generation's UKI (about 144 MiB less per generation on UEFI). It reuses the tools of [`ci/selection-policy`](../selection-policy/README.md): packages from deb.debian.org, `ukify` and the stub of the same release, OVMF, no root.

## Layout under test

On the boot storage (XBOOTLDR) partition:

| Path | Role |
|---|---|
| `/EFI/vintner/vintner-os-<gen>.efi` | the generation's UKI, **no counter**. Profile 0 is the ordinary boot; profile 1 is the variant `safe`, which overrides only `.cmdline` (`ukify --join-profile`) |
| `/loader/entries/vintner-os-<gen>+<left>-<done>.conf` | the ordinary entry: `efi /EFI/vintner/vintner-os-<gen>.efi`. systemd-boot counts it by renaming the `.conf`, and `vintner bless` removes the counter from that name |
| `/loader/entries/vintner_variant-os-<gen>-safe.conf` | the variant entry, **no counter**: same `efi` line plus `options @1`, which the stub takes as the profile selector. Its ID does not start with `vintner-`, so `default vintner-*` never selects it |
| `/EFI/Linux/vintner-recovery-{a,b}+….efi` | recovery images, unchanged: ordinary counted UKIs |

## Results (2026-11-30, KVM)

Debian packages: `systemd-boot-efi 257.13-1~deb13u1`, `systemd-ukify 257.13-1~deb13u1`, `busybox-static 1:1.37.0-6+b9`, `linux-image-6.12.117+deb13-amd64`.

| Scenario | What it shows | Result |
|---|---|---|
| P1 order and count | the newest generation boots from its `.conf`; the counter is spent on the `.conf` name (`+3` becomes `+2-1`), the UKI file is untouched | PASS |
| P2 failing candidate | a generation that reboots uses its tries, then the older generation boots (`+0-3`) | PASS |
| P3 good image fails repeatedly | `os-1` three times, then recovery A | PASS |
| P4 variants of bad images | with every ordinary entry bad, recovery A boots, not an uncounted variant | PASS |
| P5 variant boot spends nothing | `LoaderEntryOneShot=vintner_variant-os-2-safe*` boots profile 1 (`os-2-safe`), and no entry name changes: the ordinary `.conf` keeps `+3` | PASS |
| P6 variants are never the default | `os-2` boots with both variants present | PASS |
| P7 menu order | observed: each generation, then its `Safe Mode` entry, then the next older generation | OBSERVED |
| P8 Secure Boot, signed multi-profile UKI | systemd-boot and the UKI signed once; the ordinary entry boots | PASS |
| P9 Secure Boot, variant profile | `options @1` selects profile 1 on a signed UKI; no entry name changes | PASS |

Not covered here (static review only, see the design note): PCR 11 and 12 measurements of profiles (a nonzero profile is measured into PCR 12), the TPM unlock policy, and FAT durability of the `.conf` rename.
