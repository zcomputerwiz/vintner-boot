// SPDX-License-Identifier: GPL-2.0-or-later

package publish

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// fakeDpkgQuery puts a dpkg-query on PATH that answers -S only for paths in owned.
func fakeDpkgQuery(t *testing.T, owned map[string]string) {
	t.Helper()
	dir := t.TempDir()
	script := "#!/bin/sh\ncase \"$1\" in\n-W) echo -n 7.3.5-1; exit 0 ;;\n-S)\ncase \"$2\" in\n"
	for p, pkg := range owned {
		script += p + ") echo '" + pkg + ": " + p + "'; exit 0 ;;\n"
	}
	script += "esac; echo 'dpkg-query: no path found matching pattern '\"$2\" >&2; exit 1 ;;\nesac\nexit 2\n"
	if err := os.WriteFile(filepath.Join(dir, "dpkg-query"), []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
}

// Debian 13 packages /boot/vmlinuz-<abi>; Debian testing packages /usr/lib/modules/<abi>/vmlinuz
// and makes the /boot copy at install time. Both must give the kernel package.
func TestPackageAndVersionFindsTheKernelPackageWhereverItShipsTheImage(t *testing.T) {
	for _, tc := range []struct{ name, owned string }{
		{"boot path owned (Debian 13)", "/boot/vmlinuz-7.3.5+deb14-cloud-amd64"},
		{"modules path owned (Debian testing)", "/usr/lib/modules/7.3.5+deb14-cloud-amd64/vmlinuz"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			fakeDpkgQuery(t, map[string]string{tc.owned: "linux-image-7.3.5+deb14-cloud-amd64"})
			pkg, ver, err := RealPackageQuery{}.PackageAndVersion("/boot/vmlinuz-7.3.5+deb14-cloud-amd64")
			if err != nil {
				t.Fatal(err)
			}
			if pkg != "linux-image-7.3.5+deb14-cloud-amd64" || ver != "7.3.5-1" {
				t.Errorf("got %q %q", pkg, ver)
			}
		})
	}
}

func TestPackageAndVersionReportsTheBootPathWhenNothingOwnsTheKernel(t *testing.T) {
	fakeDpkgQuery(t, nil)
	_, _, err := RealPackageQuery{}.PackageAndVersion("/boot/vmlinuz-6.12.1-amd64")
	if err == nil || !strings.Contains(err.Error(), "dpkg-query -S /boot/vmlinuz-6.12.1-amd64") {
		t.Errorf("error %v does not name the /boot path", err)
	}
}
