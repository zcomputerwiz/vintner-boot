# Power cuts in the multi-profile layout (ADR-0004)

A power cut at each durable step of a publish and of a garbage collection in the `profiles` layout, UEFI, on a real kernel and Debian's systemd-boot 257. `ci/publish-interrupt` does the same for the original layout and has the method: a build tagged `vintner_testpoints` resets the machine (sysrq `b`) at the point named in `VINTNER_TEST_INTERRUPT`, and the debug console (port 0xe9) keeps the testpoint line the serial console can lose.

```bash
recovery/build.sh && ci/profiles-interrupt/run.sh
```

CI runs it as `profiles-interrupt-uefi`.

## Cases

| Case | Testpoint | State of generation 2 (or the collected one) after the cut |
|---|---|---|
| Q1 | `profiles-uki-renamed` | the UKI is in `/EFI/vintner`, no entry yet: not bootable |
| Q2 | `profiles-variants-written` | UKI and variant entries, no counted entry: not bootable (`default vintner-*` ignores the variants) |
| Q3 | `renamed` | the counted entry exists, the manifest still says `STAGED` |
| Q4 | `trying-recorded` | complete, recorded `TRYING` |
| Q5 | `gc-profile-entries-removed` | collection of generation 2 (profiles): its entries are gone, its UKI and record are not |
| Q6 | `gc-files-removed` | files gone, record present |
| Q7 | `gc-record-removed` | record gone |

Q1 to Q4 start from os-1 (original layout) as the only image; Q5 to Q7 from generations 1 (original layout), 2, 3 and 4 (profiles), all `GOOD`, so the next publish collects 1 and 2.

Each case: the operation boot (a publish with the cut), boot 1 (nothing), a recovery publish that completes, boot 2.

## Checks

| ID | Expected |
|---|---|
| R1 | the testpoint line is in the operation boot's logs and the operation did not finish |
| R2 | boot 1 is an ordinary generation (never recovery) and it is blessed `GOOD` |
| R3 | the recovery publish prints `published generation <n>` |
| R4 | boot 2 selects `vintner-os-<n>.conf`; generation `<n>` is `GOOD`, layout `profiles`, its entry re-armed `+3-0` |
| R5 | boot storage holds no file that no record owns (UKI, entry or variant entry of a generation the manifest lacks), and the files of every `GOOD` or `TRYING` image |
| R6 | every image that was `GOOD` before the case is still `GOOD`, or was collected and the publish printed `vintner publish: removed generation <g>` |
| R7 | after the recovery publish `vintner status` reports nothing untracked, unlisted, foreign or missing (boot 1 may report what the cut left) |
| R8 | no boot ran recovery |

What it does not model: a drive losing its write cache or tearing a sector (see `ci/publish-interrupt/README.md`, "Fidelity of the power cut").
