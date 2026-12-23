#!/usr/bin/python3
# SPDX-License-Identifier: GPL-2.0-or-later
"""Makes an unpacked payload directory of vintner-platform look like a newer one.

change-payloads.py <payload dir> <kind>...

loader       systemd-boot calls itself "update-two--" (LoaderInfo) and works
loader-hang  the same, and its entry point never returns
recovery     the recovery image has the version "update-two"
bios-loader  GRUB says "update-two: trying ..." on the serial console, and works
bios-loader-hang  the same, and its first sector never returns

For tests of loader-update and recovery-update only. MANIFEST is adapted.
"""
import hashlib, re, struct, sys

LOADER, VERSION, INITRD = "uefi/systemd-bootx64.efi", "recovery/version", "recovery/initrd.img"


def loader(data, hang):
    data = bytearray(data)
    old, new = "systemd-boot ".encode("utf-16-le"), "update-two-- ".encode("utf-16-le")
    if new not in data:
        assert old in data
        data = data.replace(old, new)
    if hang:  # the entry point becomes an endless loop
        pe = struct.unpack_from("<I", data, 0x3C)[0]
        entry = struct.unpack_from("<I", data, pe + 24 + 16)[0]
        table = pe + 24 + struct.unpack_from("<H", data, pe + 20)[0]
        for i in range(struct.unpack_from("<H", data, pe + 6)[0]):
            size, va, _, raw = struct.unpack_from("<IIII", data, table + 40 * i + 8)
            if va <= entry < va + size:
                data[raw + entry - va:raw + entry - va + 2] = b"\xeb\xfe"
                break
        else:
            sys.exit("no section holds the entry point")
    return bytes(data)


def grub(read, hang):
    """GRUB's payload files: another program and another grub.cfg."""
    kernel, cfg, diskboot = read("bios/i386-pc/kernel.img"), read("bios/grub.cfg"), read("bios/i386-pc/diskboot.img")
    if b"update-two" not in cfg:
        assert b"Welcome to GRUB!" in kernel and b"vintner: trying $1" in cfg
        kernel = kernel.replace(b"Welcome to GRUB!", b"Welcome to TWO!!")
        cfg = cfg.replace(b"vintner: trying $1", b"update-two: trying $1")
    if hang:
        diskboot = b"\xeb\xfe" + diskboot[2:]
    return {"bios/i386-pc/kernel.img": kernel, "bios/grub.cfg": cfg, "bios/i386-pc/diskboot.img": diskboot}


def cpio(name, content):
    """A newc archive with one file. The kernel unpacks it after the one before it."""
    def member(name, content, mode):
        n = name.encode() + b"\0"
        head = b"070701" + b"".join(b"%08X" % v for v in (1, mode, 0, 0, 1, 0, len(content), 0, 0, 0, 0, len(n), 0))
        out = head + n
        out += b"\0" * (-len(out) % 4) + content
        return out + b"\0" * (-len(out) % 4)
    return member(name, content, 0o100644) + member("TRAILER!!!", b"", 0)


def main():
    root, kinds = sys.argv[1], sys.argv[2:]
    if not kinds or set(kinds) - {"loader", "loader-hang", "recovery", "bios-loader", "bios-loader-hang"}:
        sys.exit(__doc__)
    read = lambda name: open(f"{root}/{name}", "rb").read()
    new = {}
    if "loader" in kinds or "loader-hang" in kinds:
        new[LOADER] = loader(read(LOADER), "loader-hang" in kinds)
    if "bios-loader" in kinds or "bios-loader-hang" in kinds:
        new.update(grub(read, "bios-loader-hang" in kinds))
    if "recovery" in kinds:
        new[VERSION] = b"update-two\n"
        initrd = read(INITRD)
        new[INITRD] = initrd + b"\0" * (-len(initrd) % 4) + cpio("etc/vintner/version", new[VERSION])
    manifest = open(f"{root}/MANIFEST").read()
    for name, data in new.items():
        open(f"{root}/{name}", "wb").write(data)
        manifest, n = re.subn(rf"(?m)^[0-9a-f]{{64}}(  (?:\./)?{re.escape(name)})$", hashlib.sha256(data).hexdigest() + r"\1", manifest)
        assert n == 1, name
    open(f"{root}/MANIFEST", "w").write(manifest)


main()
