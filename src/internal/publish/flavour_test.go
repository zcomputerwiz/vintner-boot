// SPDX-License-Identifier: GPL-2.0-or-later

package publish

import (
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/zcomputerwiz/vintner-boot/src/internal/manifest"
)

func TestSplitABI(t *testing.T) {
	for abi, want := range map[string][2]string{
		"6.12.122+deb13-amd64":         {"6.12.122+deb13", "amd64"},
		"6.12.122+deb13-cloud-amd64":   {"6.12.122+deb13", "cloud-amd64"},
		"6.12.122+deb13+1-rt-amd64":    {"6.12.122+deb13+1", "rt-amd64"},
		"6.1.0-28-amd64":               {"6.1.0-28", "amd64"},
		"6.18~rc4+deb14-amd64":         {"6.18~rc4+deb14", "amd64"},
		"6.18.0-rc4-custom":            {"6.18.0~rc4", "custom"},
		"6.18.0-rc4":                   {"6.18.0~rc4", ""},
		"6.18.0":                       {"6.18.0", ""},
		"6.12.122+deb13-rt-amd64-mine": {"6.12.122+deb13", "rt-amd64-mine"},
	} {
		if v, f := splitABI(abi); v != want[0] || f != want[1] {
			t.Errorf("splitABI(%q) = %q, %q; want %q", abi, v, f, want)
		}
	}
}

func TestCompareABIs(t *testing.T) {
	sorted := []string{
		"6.1.0-28-amd64",
		"6.12.9+deb13-amd64",
		"6.12.9+deb13+1-amd64",
		"6.12.10+deb13-amd64",
		"6.12.10+deb13-cloud-amd64",
		"6.12.10+deb13-rt-amd64",
		"6.12.11+deb13-amd64",
		"6.18~rc4+deb14-amd64",
		"6.18.1+deb14-amd64",
	}
	for i, a := range sorted {
		for j, b := range sorted {
			if c := compareABIs(a, b); c < 0 != (i < j) || c > 0 != (i > j) {
				t.Errorf("compareABIs(%s, %s) = %d", a, b, c)
			}
		}
	}
}

const (
	std117, std122     = "6.12.117+deb13-amd64", "6.12.122+deb13-amd64"
	cloud117, cloud122 = "6.12.117+deb13-cloud-amd64", "6.12.122+deb13-cloud-amd64"
	rt117, rt122       = "6.12.117+deb13-rt-amd64", "6.12.122+deb13-rt-amd64"
)

func TestHookSkips(t *testing.T) {
	type img struct{ abi, state string }
	for _, c := range []struct {
		name, hook, abi string
		upgrade         bool
		installed       []string
		images          []img // generation 1, 2, ...
		publishes       bool
	}{
		// A kernel update.
		{"update of the flavour that boots", HookKernel, std122, false, []string{std117, rt117, std122}, []img{{rt117, "GOOD"}, {std117, "GOOD"}}, true},
		{"update of the other flavour", HookKernel, rt122, false, []string{std117, rt117, std122, rt122}, []img{{rt117, "GOOD"}, {std117, "GOOD"}}, false},
		{"update of the other flavour, whose images are gone", HookKernel, rt122, false, []string{std117, rt117, rt122}, []img{{std117, "GOOD"}}, false},
		{"rebuild of the other flavour under the same ABI", HookKernel, rt117, true, []string{std117, rt117}, []img{{std117, "GOOD"}}, false},
		{"only an image is left of the other flavour", HookKernel, rt122, false, []string{std117, rt122}, []img{{rt117, "GOOD"}, {std117, "GOOD"}}, false},
		// What somebody chose.
		{"a flavour that is new here", HookKernel, rt122, false, []string{std117, rt122}, []img{{std117, "GOOD"}}, true},
		{"the flavour that boots is not installed any more", HookKernel, rt122, false, []string{rt117, rt122}, []img{{rt117, "GOOD"}, {std117, "GOOD"}}, true},
		{"an older kernel of the flavour that boots", HookKernel, std117, false, []string{std117, std122}, []img{{std122, "GOOD"}}, true},
		// A flavour that did not start does not count as the one that boots.
		{"the machine fell back: its flavour", HookKernel, std122, false, []string{std117, rt117, std122}, []img{{std117, "GOOD"}, {rt117, "FAILED"}}, true},
		{"the machine fell back: the bad flavour", HookKernel, rt122, false, []string{std117, rt117, rt122}, []img{{std117, "GOOD"}, {rt117, "FAILED"}}, false},
		{"no image", HookKernel, std122, false, []string{std122}, nil, true},
		// An initramfs.
		{"initramfs of the newest kernel", HookInitramfs, std122, false, []string{std117, std122}, []img{{std117, "GOOD"}}, true},
		{"initramfs of an older kernel", HookInitramfs, std117, false, []string{std117, std122}, []img{{std117, "GOOD"}}, false},
		{"initramfs beside a flavour that sorts above it", HookInitramfs, std122, false, []string{std122, cloud122}, []img{{std122, "GOOD"}}, true},
		{"initramfs of a flavour that sorts above the one that boots", HookInitramfs, cloud122, false, []string{std122, cloud122}, []img{{std122, "GOOD"}}, false},
		{"initramfs, no image: the newest of all", HookInitramfs, cloud122, false, []string{std122, cloud122}, nil, true},
		{"initramfs, no image: not the newest", HookInitramfs, std122, false, []string{std122, cloud122}, nil, false},
		// A module change.
		{"modules of the newest kernel", HookModules, std122, false, []string{std117, std122}, []img{{std117, "GOOD"}}, true},
		{"modules of an older kernel", HookModules, std117, false, []string{std117, std122}, []img{{std117, "GOOD"}, {std122, "GOOD"}}, false},
		{"modules of an older kernel that boots", HookModules, std117, false, []string{std117, std122}, []img{{std117, "GOOD"}}, true},
		{"modules beside a flavour that sorts above it", HookModules, std122, false, []string{std117, std122, cloud122}, []img{{std122, "GOOD"}}, true},
		{"modules of a flavour that sorts above the one that boots", HookModules, cloud122, false, []string{std122, cloud117, cloud122}, []img{{std122, "GOOD"}}, false},
	} {
		t.Run(c.name, func(t *testing.T) {
			root := t.TempDir()
			for _, k := range c.installed {
				setupKernelFiles(t, root, k)
			}
			m := &manifest.Manifest{}
			for i, im := range c.images {
				m.Images = append(m.Images, manifest.Image{Generation: i + 1, State: im.state, Kernel: manifest.Kernel{ABI: im.abi}})
			}
			if why := hookSkips(c.hook, c.abi, c.upgrade, m, root); (why == "") != c.publishes {
				t.Errorf("publishes = %v (%s), want %v", why == "", why, c.publishes)
			}
		})
	}
}

// bootsNext returns the kernel that the manifest's images make the default.
func (e *dkmsEnv) bootsNext(t *testing.T) string {
	t.Helper()
	return defaultImage(e.manifest(t)).Kernel.ABI
}

// run is one call of vintner publish, by a hook or (hook "") by somebody.
func (e *dkmsEnv) run(t *testing.T, hook, abi string) *Result {
	t.Helper()
	e.opts.Hook, e.opts.KernelABI = hook, abi
	return e.publish(t)
}

// Two flavours are installed, and each update brings both, in the order apt likes:
// the machine keeps starting the flavour it started before.
func TestAnUpdateOfTwoFlavoursKeepsTheOneThatBoots(t *testing.T) {
	std, rt := modABI, modABI+"-rt"
	newer := func(abi string) string { return "7" + abi[1:] }
	for _, order := range [][]string{{newer(std), newer(rt)}, {newer(rt), newer(std)}} {
		e := newDKMSEnv(t)
		e.bless(t, 2)

		// Somebody installs the other flavour to use it.
		setupKernelFiles(t, e.rootDir, rt)
		e.run(t, HookKernel, rt)
		if got := e.bootsNext(t); got != rt {
			t.Fatalf("after installing %s the default is %s", rt, got)
		}
		// and changes back: its image exists already, and has not changed.
		if res := e.run(t, HookKernel, std); !res.Unchanged {
			t.Errorf("a hook made generation %d for the flavour that does not boot", res.Generation)
		}
		if res := e.run(t, "", std); res.Unchanged || e.bootsNext(t) != std {
			t.Fatalf("publish --kernel %s by hand: %+v, default %s\n%s", std, res, e.bootsNext(t), e.out)
		}
		if res := e.run(t, "", std); !res.Unchanged {
			t.Errorf("a second publish by hand made generation %d", res.Generation)
		}

		// The update, with the hooks that Debian runs: per package the initramfs and the
		// kernel, and later an initramfs for the kernel that sorts last.
		for _, abi := range order {
			setupKernelFiles(t, e.rootDir, abi)
			e.run(t, HookKernel, abi)
			e.run(t, HookKernel, abi)
		}
		e.run(t, HookInitramfs, newer(rt))
		e.run(t, HookModules, newer(rt))
		if got := e.bootsNext(t); got != newer(std) {
			t.Errorf("update in the order %v: the default is %s, want %s", order, got, newer(std))
		}
		if slices.ContainsFunc(e.manifest(t).Images, func(i manifest.Image) bool { return i.Kernel.ABI == newer(rt) }) {
			t.Errorf("update in the order %v: an image of %s was published", order, newer(rt))
		}
	}
}

func TestSkippedHookSaysHowToStartTheKernel(t *testing.T) {
	e := newDKMSEnv(t)
	rt := modABI + "-rt"
	setupKernelFiles(t, e.rootDir, rt)
	before := snapshotDir(t, filepath.Join(e.bootStorageDir, "vintner"))
	e.run(t, HookInitramfs, rt)
	if want := "vintner publish --kernel " + rt; !strings.Contains(e.out.String(), want) {
		t.Errorf("output %q does not name %q", e.out, want)
	}
	after := snapshotDir(t, filepath.Join(e.bootStorageDir, "vintner"))
	if len(before) != len(after) {
		t.Errorf("a skipped publish changed boot storage: %d files, then %d", len(before), len(after))
	}
}
