# Drivers that DKMS did not build

`run.sh uefi | bios` updates the kernel of an installed machine from Debian's archive while a driver (a module that does nothing, added with `dkms add`) cannot be built for it. [`docs/status.md`](../../docs/status.md) describes `drivers.missing`.

| Row | What must happen |
|---|---|
| 1 | The driver is built for the running kernel, and none is missing |
| 2 | Debian's newest kernel is installed without its headers. DKMS skips the driver, and apt succeeds. The new kernel boots next. vintner warns in apt's output, and the status names the driver with the reason `headers` |
| 3 | The headers come, and the driver does not compile: apt fails, and the reason is `build_failed` |
| 4 | The new kernel starts without the driver. The start is good, `vintner bless` names the driver in the journal, and the status says that the running kernel has none |
| 5 | A still newer kernel (a copy, given to `/etc/kernel/postinst.d` as its package does) while the driver does not build: the hooks stop, there is no image of that kernel, and the status names the driver for it |
| 6 | The driver is repaired and `dpkg --configure -a` finishes: none is missing, and a new image waits for a restart |
| 7 | That image starts, the driver loads, and the start is good |

The guest needs network access. Results: `ci/out/drivers/<firmware>/rows.tsv`; the console of each start is in `<n>.txt`.
