// SPDX-License-Identifier: GPL-2.0-or-later

package install

import (
	"errors"
	"os"
	"path/filepath"
	"regexp"
	"strings"
)

// grub-install writes \EFI\debian\grub.cfg, whose first command finds the filesystem
// with that system's /boot/grub: "search.fs_uuid <uuid> root ...".
var grubSearchRe = regexp.MustCompile(`(?m)^\s*search\.fs_uuid\s+(\S+)`)

// otherDebian says whether \EFI\debian on the ESP belongs to a Debian other than the
// target: every Debian uses that directory name. It returns the UUID of the filesystem
// its grub.cfg names when that is neither the target's root nor a filesystem in the
// target's fstab (a separate /boot). It returns "" when the directory is the target's,
// is absent, or does not say whose it is; then it is the stock loader to replace.
func otherDebian(espDir, target, rootFSUUID string) (string, error) {
	b, err := os.ReadFile(filepath.Join(espDir, "EFI", "debian", "grub.cfg"))
	if errors.Is(err, os.ErrNotExist) {
		return "", nil
	}
	if err != nil {
		return "", err
	}
	m := grubSearchRe.FindSubmatch(b)
	if m == nil {
		return "", nil
	}
	id := strings.Trim(string(m[1]), `"'`)
	if strings.EqualFold(id, rootFSUUID) {
		return "", nil
	}
	fstab, err := os.ReadFile(filepath.Join(target, "etc", "fstab"))
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return "", err
	}
	for _, line := range strings.Split(string(fstab), "\n") {
		f := strings.Fields(line)
		if len(f) == 0 {
			continue
		}
		spec := strings.ReplaceAll(f[0], `"`, "")
		if strings.EqualFold(spec, "UUID="+id) || strings.EqualFold(spec, "/dev/disk/by-uuid/"+id) {
			return "", nil
		}
	}
	return id, nil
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
