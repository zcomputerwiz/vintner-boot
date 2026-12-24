// SPDX-License-Identifier: GPL-2.0-or-later

package install

import (
	"bytes"
	"errors"
	"os"
	"path/filepath"
	"regexp"
	"strings"
)

// grub-install writes \EFI\debian\grub.cfg, whose first command finds the filesystem
// with that system's /boot/grub: "search.fs_uuid <uuid> root ...".
var grubSearchRe = regexp.MustCompile(`(?m)^\s*search\.fs_uuid\s+(\S+)`)

// otherDebian says whether \EFI\debian on the ESP is, or may be, the start files of a
// Debian other than the target: every Debian uses that directory name. It returns why,
// in words, or "" when the directory is absent or is the target's, which is then the
// stock loader to replace. Only these prove that it is the target's:
//
//   - its grub.cfg names the target's root or a filesystem in the target's fstab (a
//     separate /boot). grub-install writes that file beside the signed GRUB;
//   - without one that names a filesystem, one of its images is the target's own
//     /boot/grub/x86_64-efi/core.efi. grub-install keeps that copy of an unsigned GRUB,
//     which has the path to its configuration built in, by partition number.
//
// In doubt the directory is somebody else's: a system that does not start any more is
// worse than a directory too many.
func otherDebian(espDir, target, rootFSUUID string) (string, error) {
	dir := filepath.Join(espDir, "EFI", "debian")
	files, err := os.ReadDir(dir)
	if errors.Is(err, os.ErrNotExist) {
		return "", nil
	}
	if err != nil {
		return "", err
	}
	id, own, err := grubCfgNames(dir, target, rootFSUUID)
	if err != nil || own {
		return "", err
	}
	if id != "" {
		return "it belongs to another Debian (its grub.cfg names filesystem " + id + ")", nil
	}
	for _, f := range files {
		if !f.Type().IsRegular() || !strings.EqualFold(filepath.Ext(f.Name()), ".efi") {
			continue
		}
		b, err := os.ReadFile(filepath.Join(dir, f.Name()))
		if err != nil {
			return "", err
		}
		if own, err := isTargetsCoreEFI(target, b); err != nil || own {
			return "", err
		}
	}
	return "it may belong to another Debian (nothing in it shows that it is this system's)", nil
}

// grubCfgNames returns the filesystem that the grub.cfg in a directory of the ESP names,
// "" when there is none, and whether that filesystem is the target's.
func grubCfgNames(dir, target, rootFSUUID string) (id string, own bool, err error) {
	cfg, err := os.ReadFile(filepath.Join(dir, "grub.cfg"))
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return "", false, err
	}
	m := grubSearchRe.FindSubmatch(cfg)
	if m == nil {
		return "", false, nil
	}
	id = strings.Trim(string(m[1]), `"'`)
	own, err = targetHasFS(target, rootFSUUID, id)
	return id, own, err
}

// isTargetsCoreEFI says whether a loader is the unsigned GRUB that the target's own
// grub-install made, which keeps a copy in /boot/grub.
func isTargetsCoreEFI(target string, loader []byte) (bool, error) {
	core, err := os.ReadFile(filepath.Join(target, "boot", "grub", "x86_64-efi", "core.efi"))
	if errors.Is(err, os.ErrNotExist) {
		return false, nil
	}
	return err == nil && len(core) > 0 && bytes.Equal(core, loader), err
}

// targetHasFS says whether the filesystem is the target's root or in its fstab.
func targetHasFS(target, rootFSUUID, id string) (bool, error) {
	if strings.EqualFold(id, rootFSUUID) {
		return true, nil
	}
	fstab, err := os.ReadFile(filepath.Join(target, "etc", "fstab"))
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return false, err
	}
	for _, line := range strings.Split(string(fstab), "\n") {
		f := strings.Fields(line)
		if len(f) == 0 {
			continue
		}
		spec := strings.ReplaceAll(f[0], `"`, "")
		if strings.EqualFold(spec, "UUID="+id) || strings.EqualFold(spec, "/dev/disk/by-uuid/"+id) {
			return true, nil
		}
	}
	return false, nil
}

// withoutESP wraps a command so that it sees an empty /boot/efi in the target, in a mount
// namespace of its own. shim-signed's removal script runs grub-install when it finds
// EFI/debian there, which would write over another Debian's loader and put a boot entry
// for it first.
func withoutESP(target, name string, args []string) (string, []string) {
	dir := filepath.Join(target, "boot", "efi")
	if st, err := os.Stat(dir); err != nil || !st.IsDir() {
		return name, args // nothing for the script to find
	}
	const script = `mount -t tmpfs tmpfs "$1" && shift && exec "$@"`
	return "unshare", append([]string{"--mount", "--", "sh", "-c", script, "sh", dir, name}, args...)
}
