// SPDX-License-Identifier: GPL-2.0-or-later

package main

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/zcomputerwiz/vintner-boot/src/internal/efivar"
	"github.com/zcomputerwiz/vintner-boot/src/internal/grubenv"
	"github.com/zcomputerwiz/vintner-boot/src/internal/manifest"
)

// updateBootMachine is a machine whose loader has just counted a boot of
// generation 3: name is the entry's file (UEFI), or the counter's value (BIOS).
type updateBootMachine struct {
	t                          *testing.T
	uefi                       bool
	bootStorage, efivars, root string
}

func newUpdateBootMachine(t *testing.T, uefi bool, state, name string) *updateBootMachine {
	t.Helper()
	m := loadExampleManifest(t)
	const zero = "e3b0c44298fc1c149afbf4c8996fb92427ae41e4649b934ca495991b7852b855"
	files := manifest.BIOSFilesMap{Vmlinuz: zero, InitrdImg: zero, SlotCfg: zero}
	for i := range m.Images {
		if m.Images[i].Generation == 3 {
			m.Images[i].State = state
		}
		if !uefi {
			m.Images[i].UEFI = nil
			m.Images[i].BIOS = &manifest.BIOSFiles{Dir: fmt.Sprintf("/vintner/bios/os-%d", m.Images[i].Generation), Files: files}
		}
	}
	if !uefi {
		m.Firmware = "bios"
		for i := range m.Recovery {
			m.Recovery[i].UEFI = nil
			m.Recovery[i].BIOS = &manifest.BIOSFiles{Dir: "/vintner/bios/recovery-" + m.Recovery[i].Slot, Files: files}
		}
	}
	u := &updateBootMachine{t: t, uefi: uefi, root: t.TempDir()}
	u.bootStorage, u.efivars = setupTestEnv(t, uefi, &m)
	u.count(name)
	return u
}

func (u *updateBootMachine) dir(name string) string {
	if strings.HasSuffix(name, ".conf") {
		return filepath.Join(u.bootStorage, "loader", "entries")
	}
	return filepath.Join(u.bootStorage, "EFI", "Linux")
}

// count puts the counter in the state a loader leaves it in at the start.
func (u *updateBootMachine) count(name string) {
	u.t.Helper()
	if u.uefi {
		dir := u.dir(name)
		os.RemoveAll(dir)
		if err := os.MkdirAll(dir, 0o755); err != nil {
			u.t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, name), []byte("entry"), 0o644); err != nil {
			u.t.Fatal(err)
		}
		if err := efivar.SetString(u.efivars, "LoaderBootCountPath", efivar.LoaderInfo, 0, `\EFI\Linux\`+name); err != nil {
			u.t.Fatal(err)
		}
		return
	}
	path := filepath.Join(u.bootStorage, "grub", "grubenv")
	env, err := grubenv.Read(path)
	if err != nil {
		u.t.Fatal(err)
	}
	env.Set("VINTNER_BOOTED", "3")
	env.Set("VINTNER_T_3", name)
	if err := grubenv.Write(path, env); err != nil {
		u.t.Fatal(err)
	}
}

// counter is what the loader finds at the next start.
func (u *updateBootMachine) counter(like string) string {
	u.t.Helper()
	if u.uefi {
		entries, err := os.ReadDir(u.dir(like))
		if err != nil || len(entries) != 1 {
			u.t.Fatalf("entries %v, %v", entries, err)
		}
		return entries[0].Name()
	}
	env, err := grubenv.Read(filepath.Join(u.bootStorage, "grub", "grubenv"))
	if err != nil {
		u.t.Fatal(err)
	}
	left, _ := env.Get("VINTNER_T_3")
	if v, ok := env.Get("VINTNER_BOOTED"); ok {
		left += " booted " + v
	}
	return left
}

func (u *updateBootMachine) bless(args ...string) string {
	u.t.Helper()
	return strings.Join(blessOutput(u.t, append([]string{"--boot-storage", u.bootStorage, "--efivars", u.efivars, "--root", u.root}, args...)), "\n")
}

func TestUpdateBootGetsItsTryBack(t *testing.T) {
	for _, tc := range []struct {
		name, state, counted, want string
		uefi                       bool
	}{
		{"separate", "GOOD", "vintner-os-3+2-1.efi", "vintner-os-3+3-0.efi", true},
		{"profiles", "GOOD", "vintner-os-3+2-1.conf", "vintner-os-3+3-0.conf", true},
		// Only the try of this boot: the failed one before it stays counted.
		{"after a failed boot", "TRYING", "vintner-os-3+1-2.efi", "vintner-os-3+2-1.efi", true},
		{"last try", "TRYING", "vintner-os-3+0-3.efi", "vintner-os-3+1-2.efi", true},
		{"failed image", "FAILED", "vintner-os-3+0-3.efi", "vintner-os-3+0-3.efi", true},
		// Chosen in the menu with no try left: systemd-boot took none.
		{"no try left before", "GOOD", "vintner-os-3+0-4.efi", "vintner-os-3+0-4.efi", true},
		{"recovery", "GOOD", "vintner-recovery-a+2-1.efi", "vintner-recovery-a+2-1.efi", true},
		{"bios", "GOOD", "xx", "xxx", false},
		{"bios after a failed boot", "TRYING", "x", "xx", false},
		{"bios last try", "TRYING", "0", "x", false},
		{"bios failed image", "FAILED", "0", "0 booted 3", false},
		{"bios full counter", "GOOD", "xxx", "xxx booted 3", false},
		{"bios broken counter", "GOOD", "yes", "yes booted 3", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			u := newUpdateBootMachine(t, tc.uefi, tc.state, tc.counted)
			sDir := filepath.Join(u.bootStorage, "vintner", "state")
			before := treeHash(t, sDir)
			out := u.bless("--update-boot")
			if got := u.counter(tc.counted); got != tc.want {
				t.Errorf("counter %q, want %q (%s)", got, tc.want, out)
			}
			if treeHash(t, sDir) != before {
				t.Error("the update boot changed the manifest")
			}
			// Once per boot, however often it runs.
			out = u.bless("--update-boot")
			if got := u.counter(tc.counted); got != tc.want {
				t.Errorf("second run: counter %q, want %q (%s)", got, tc.want, out)
			}
			if strings.Contains(out, "costs") {
				t.Errorf("the second run says that the boot costs a try: %s", out)
			}
		})
	}
}

// An update that hangs is started again at every switch-on. Its tries must run
// out, or the machine never gets to recovery.
func TestUpdateBootThatHangsRunsOutOfTries(t *testing.T) {
	for _, tc := range []struct {
		uefi   bool
		counts []string // what the loader makes of the counter before it at each start
		after  []string
		good   string
	}{
		{true, []string{"vintner-os-3+2-1.efi", "vintner-os-3+2-1.efi", "vintner-os-3+1-2.efi", "vintner-os-3+0-3.efi"},
			[]string{"vintner-os-3+3-0.efi", "vintner-os-3+2-1.efi", "vintner-os-3+1-2.efi", "vintner-os-3+0-3.efi"}, "vintner-os-3+3-0.efi"},
		{false, []string{"xx", "xx", "x", "0"}, []string{"xxx", "xx booted 3", "x booted 3", "0 booted 3"}, "xxx"},
	} {
		t.Run(fmt.Sprintf("uefi=%v", tc.uefi), func(t *testing.T) {
			u := newUpdateBootMachine(t, tc.uefi, "GOOD", tc.counts[0])
			for i, c := range tc.counts {
				u.count(c)
				out := u.bless("--update-boot")
				if got := u.counter(c); got != tc.after[i] {
					t.Fatalf("start %d: counter %q, want %q (%s)", i+1, got, tc.after[i], out)
				}
			}
			// After a good boot the next update boot is free again.
			u.count(tc.counts[0])
			u.bless()
			if got := u.counter(tc.counts[0]); got != tc.good {
				t.Fatalf("good boot: counter %q, want %q", got, tc.good)
			}
			u.count(tc.counts[0])
			if out := u.bless("--update-boot"); u.counter(tc.counts[0]) != tc.after[0] {
				t.Errorf("update boot after a good boot: counter %q, want %q (%s)", u.counter(tc.counts[0]), tc.after[0], out)
			}
		})
	}
}
