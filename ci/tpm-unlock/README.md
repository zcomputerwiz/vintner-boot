# TPM unlock on the profiles layout

`run.sh` checks which boots of the `profiles` layout ([ADR-0004](../../docs/adr/0004-multi-profile-uki-and-type1-counter.md)) a TPM policy would unlock a LUKS disk for. It uses Debian 13's own systemd-boot, stub, `ukify`, `systemd-cryptenroll` and `cryptsetup`, OVMF with Secure Boot, and an emulated TPM 2.0 (`swtpm`). It needs no root.

**vintner has no TPM auto-unlock.** It is a v1 non-goal (`docs/architecture.md`), vintner signs no PCR values, and nothing here changes that. The test shows what a policy would have to bind if auto-unlock is ever added.

Three LUKS2 disks are enrolled once, in an ordinary boot of generation 1 with Secure Boot on. Each has a passphrase and one TPM policy:

- **11**: PCR 11 must have a value signed by the image builder's key (`ukify --pcr-private-key`). A new generation needs no new enrolment.
- **11+12**: also, PCR 12 must be what it was at enrolment, which is zero in an ordinary boot.
- **7+11+12**: also, PCR 7 must be the same: Secure Boot on, with the same keys.

## Results (2026-12-21, KVM)

| Row | Boot | 11 | 11+12 | 7+11+12 |
|---|---|---|---|---|
| U1, U2 | ordinary boot of generation 1 | unlocks | unlocks | unlocks |
| U3 | ordinary boot of generation 2, never enrolled | unlocks | unlocks | unlocks |
| U2 after-initrd | generation 1, after the initrd phase has ended | refused | refused | refused |
| U4 | Safe Mode of generation 2 | **unlocks** | refused | refused |
| U5 | a recovery image, given generation 2's PCR signature | refused | refused | refused |
| U6 | a generation whose PCR values another key signed, with its own signature or generation 2's | refused | refused | refused |
| U7 | the disk with another TPM | refused | refused | refused |
| U8 | `options` in the `.conf` replaced by a command line, Secure Boot on: the command line is ignored | **unlocks** | refused | refused |
| U9 | the same, Secure Boot off: the command line is used | **unlocks** | refused | refused |
| U10 | another system, Secure Boot off, that extends PCR 11 with the digests of generation 2's image | **unlocks** | **unlocks** | refused |

The passphrase opens every disk in every row.

What follows from it:

- **PCR 11 alone is not enough.** `ukify` 257 signs the PCR 11 value of every profile, so Safe Mode unlocks too (U4), and so does an attacker's command line when Secure Boot is off (U9).
- **PCR 11 and 12 are not enough without PCR 7.** Everything PCR 11 is made of lies unencrypted on boot storage, so a system that the stub did not start can extend PCR 11 to the same value (U10).
- With PCR 7, 11 and 12, only an ordinary boot of a signed generation unlocks. Safe Mode and recovery ask for the passphrase.
- `systemd-cryptenroll` warns for PCR 12 that the policy is "effectively unenforced", because the PCR is zero. It is enforced: U4, U8 and U9 are refused.

## Not covered

- Hardware TPMs and firmware, whose PCR 7 may change with a firmware or key update.
- vintner's own recovery image: U5 uses a stand-in with the same kind of image and the tools to try.
- A shell in the ordinary initramfs, for example after a failed root mount. It runs in the phase in which the disk unlocks, so the policy does not keep it out.
- Rollback: an older signed generation still unlocks, which fallback needs.
- Debian's own initramfs. The test calls `cryptsetup` from its own small one.
