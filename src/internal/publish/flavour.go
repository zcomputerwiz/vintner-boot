// SPDX-License-Identifier: GPL-2.0-or-later

package publish

import (
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"

	"github.com/zcomputerwiz/vintner-boot/src/internal/manifest"
)

// The hooks that run Publish on their own, without anybody asking for it.
const (
	HookKernel    = "kernel"    // a kernel package was configured
	HookInitramfs = "initramfs" // an initramfs was built
	HookModules   = "modules"   // DKMS or a headers package changed a kernel's modules
)

// flavourRe finds the flavour in a kernel ABI: what follows the first "-" before a
// letter. "-rc5" in an upstream version is not a flavour.
var flavourRe = regexp.MustCompile(`-([A-Za-z].*)$`)
var rcRe = regexp.MustCompile(`^rc[0-9]+-?`)

// splitABI splits a kernel ABI into version and flavour:
// 6.12.122+deb13-cloud-amd64 is 6.12.122+deb13 and cloud-amd64.
func splitABI(abi string) (version, flavour string) {
	loc := flavourRe.FindStringSubmatchIndex(abi)
	if loc == nil {
		return abi, ""
	}
	version, flavour = abi[:loc[0]], abi[loc[2]:]
	if rc := rcRe.FindString(flavour); rc != "" {
		return version + "~" + strings.TrimSuffix(rc, "-"), flavour[len(rc):]
	}
	return version, flavour
}

// compareVersions orders two version strings as dpkg does: digits by value, "~" before
// the end, the end before letters, letters before everything else.
func compareVersions(a, b string) int {
	digit := func(c byte) bool { return c >= '0' && c <= '9' }
	order := func(s string) int {
		switch {
		case s == "" || digit(s[0]):
			return 0
		case s[0] == '~':
			return -1
		case s[0] >= 'a' && s[0] <= 'z' || s[0] >= 'A' && s[0] <= 'Z':
			return int(s[0])
		}
		return int(s[0]) + 256
	}
	number := func(s string) (num, rest string) {
		n := 0
		for n < len(s) && digit(s[n]) {
			n++
		}
		return strings.TrimLeft(s[:n], "0"), s[n:]
	}
	for a != "" || b != "" {
		for a != "" && !digit(a[0]) || b != "" && !digit(b[0]) {
			if d := order(a) - order(b); d != 0 {
				return d
			}
			a, b = a[1:], b[1:]
		}
		var na, nb string
		na, a = number(a)
		nb, b = number(b)
		if len(na) != len(nb) {
			return len(na) - len(nb)
		}
		if c := strings.Compare(na, nb); c != 0 {
			return c
		}
	}
	return 0
}

// compareABIs orders kernels by version and, for one version, by flavour.
func compareABIs(a, b string) int {
	va, fa := splitABI(a)
	vb, fb := splitABI(b)
	if c := compareVersions(va, vb); c != 0 {
		return c
	}
	return strings.Compare(fa, fb)
}

// installedKernels lists the ABIs of the kernels in <rootDir>/boot.
func installedKernels(rootDir string) []string {
	ents, _ := os.ReadDir(filepath.Join(rootDir, "boot"))
	var abis []string
	for _, e := range ents {
		if abi, ok := strings.CutPrefix(e.Name(), "vmlinuz-"); ok && abi != "" {
			abis = append(abis, abi)
		}
	}
	return abis
}

// defaultImage is the image that boots by default: the newest one that is not bad.
func defaultImage(m *manifest.Manifest) *manifest.Image {
	var def *manifest.Image
	for i := range m.Images {
		img := &m.Images[i]
		if (img.State == "GOOD" || img.State == "TRYING") && (def == nil || img.Generation > def.Generation) {
			def = img
		}
	}
	return def
}

// hookSkips says why a hook's publish for abi is not made, or "" when it is. A new
// generation boots first, and hooks run for every kernel that a package touches, so
// each publish could change what the machine starts. An update must not: not to an
// older kernel, and not to another flavour (standard, cloud, real-time) of the kernel.
//
//   - The flavour that is kept is the one of the image that boots by default, while a
//     kernel of it is installed.
//   - A kernel package of another flavour is published when it is new on this machine:
//     somebody has just installed it to use it. upgrade says that dpkg replaced an
//     earlier version of the same package.
//   - An initramfs or a module change is published for the newest kernel of the flavour.
//     A module change is also published for the kernel that boots by default.
func hookSkips(hook, abi string, upgrade bool, m *manifest.Manifest, rootDir string) string {
	installed := installedKernels(rootDir)
	_, flavour := splitABI(abi)
	sameFlavour := func(f string) []string {
		return slices.DeleteFunc(slices.Clone(installed), func(k string) bool { _, kf := splitABI(k); return kf != f })
	}

	def := defaultImage(m)
	candidates := installed
	if def != nil {
		_, kept := splitABI(def.Kernel.ABI)
		if of := sameFlavour(kept); len(of) > 0 {
			candidates = of
			if flavour != kept && (hook != HookKernel || upgrade || len(sameFlavour(flavour)) > 1 || hasFlavour(m, flavour)) {
				return fmt.Sprintf("this machine starts the %q kernels, and an update does not change that", kept)
			}
		}
	}
	if hook == HookKernel || len(candidates) == 0 {
		return ""
	}
	newest := slices.MaxFunc(candidates, compareABIs)
	if abi == newest || hook == HookModules && def != nil && abi == def.Kernel.ABI {
		return ""
	}
	if hook == HookModules {
		return fmt.Sprintf("it is neither the newest installed kernel (%s) nor the one that boots by default", newest)
	}
	return fmt.Sprintf("it is not the newest installed kernel (%s)", newest)
}

func hasFlavour(m *manifest.Manifest, flavour string) bool {
	return slices.ContainsFunc(m.Images, func(img manifest.Image) bool {
		_, f := splitABI(img.Kernel.ABI)
		return f == flavour
	})
}
