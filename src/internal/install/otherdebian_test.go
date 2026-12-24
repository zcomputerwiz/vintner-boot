// SPDX-License-Identifier: GPL-2.0-or-later

package install

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/zcomputerwiz/vintner-boot/src/internal/payload"
	"github.com/zcomputerwiz/vintner-boot/src/internal/payload/payloadtest"
)

const otherFS = "11111111-2222-4333-8444-555555555555"

// debianLoader puts a Debian loader on the ESP whose grub.cfg names a filesystem, as
// grub-install writes it.
func debianLoader(t *testing.T, esp, fs string) string {
	t.Helper()
	dir := filepath.Join(esp, "EFI/debian")
	os.MkdirAll(dir, 0o755)
	os.WriteFile(filepath.Join(dir, "shimx64.efi"), []byte("shim"), 0o644)
	cfg := "search.fs_uuid " + fs + " root \nset prefix=($root)'/boot/grub'\nconfigfile $prefix/grub.cfg\n"
	if err := os.WriteFile(filepath.Join(dir, "grub.cfg"), []byte(cfg), 0o644); err != nil {
		t.Fatal(err)
	}
	return dir
}

func TestAnotherDebiansLoaderStays(t *testing.T) {
	e, sr, f, log := fullEnv(t, "uefi")
	sr.installed = []string{"shim-signed"}
	f.Options.EFIVarDir = efivarEnv(t, e)
	os.MkdirAll(filepath.Join(e.target, "boot/efi"), 0o755)
	os.MkdirAll(filepath.Join(e.esp, "EFI/BOOT"), 0o755)
	os.WriteFile(filepath.Join(e.esp, "EFI/BOOT/BOOTX64.EFI"), []byte("the other Debian's"), 0o644)
	dir := debianLoader(t, e.esp, otherFS)
	var purge []string
	f.Runner = runnerFunc(func(ctx context.Context, name string, args ...string) ([]byte, error) {
		if name == "unshare" {
			purge = args
			return nil, nil
		}
		return sr.Run(ctx, name, args...)
	})
	if _, err := Install(context.Background(), f); err != nil {
		t.Fatal(err)
	}
	if string(read(t, filepath.Join(dir, "shimx64.efi"))) != "shim" {
		t.Error("the other Debian's loader was changed")
	}
	if string(read(t, filepath.Join(e.esp, "EFI/BOOT/BOOTX64.EFI"))) != "the other Debian's" {
		t.Error("BOOTX64.EFI was replaced although another Debian uses the ESP")
	}
	if !strings.Contains(log.String(), "belongs to another Debian (its grub.cfg names filesystem "+otherFS) {
		t.Errorf("the log does not say why EFI/debian stayed:\n%s", log)
	}
	// The packages go, but where their scripts cannot see the ESP.
	got := strings.Join(purge, " ")
	if len(sr.apt) != 0 || !strings.Contains(got, "mount -t tmpfs") || !strings.Contains(got, filepath.Join(e.target, "boot/efi")+" chroot "+e.target+" env") || !strings.HasSuffix(got, "purge shim-signed") {
		t.Errorf("the purge ran as %q, and beside the ESP as %v", got, sr.apt)
	}
}

func TestTheTargetsOwnDebianLoaderIsRemoved(t *testing.T) {
	const bootFS = "22222222-2222-4333-8444-555555555555"
	for name, c := range map[string]struct{ fs, fstab string }{
		"root filesystem":        {strings.ToUpper(rootFS), ""},
		"separate /boot":         {bootFS, "# boot\nUUID=" + bootFS + " /boot ext4 defaults 0 2\n"},
		"separate /boot, a path": {bootFS, "/dev/disk/by-uuid/" + bootFS + " /boot ext4 defaults 0 2\n"},
	} {
		t.Run(name, func(t *testing.T) {
			e, sr, f, _ := fullEnv(t, "uefi")
			sr.installed = []string{"shim-signed"}
			os.WriteFile(filepath.Join(e.target, "etc/fstab"), []byte(c.fstab), 0o644)
			dir := debianLoader(t, e.esp, c.fs)
			if _, err := Install(context.Background(), f); err != nil {
				t.Fatal(err)
			}
			if exists(dir) || len(sr.apt) != 1 {
				t.Errorf("the target's own stock loader stayed (EFI/debian %v, apt %v)", exists(dir), sr.apt)
			}
			if !exists(filepath.Join(e.esp, "EFI/BOOT/BOOTX64.EFI")) {
				t.Error("the removable path was not taken over")
			}
		})
	}
}

// An unsigned GRUB has no grub.cfg on the ESP and names no filesystem: the path in the
// image starts with a partition number.
func TestADebianLoaderWithoutAGrubCfgStaysUnlessItIsTheTargets(t *testing.T) {
	const image = "GRUB (,gpt3)/boot/grub"
	for name, c := range map[string]struct {
		core string // the target's /boot/grub/x86_64-efi/core.efi
		cfg  string // \EFI\debian\grub.cfg
		own  bool
	}{
		"a new system":                       {},
		"a system with another GRUB":         {core: "GRUB (,gpt5)/boot/grub"},
		"a grub.cfg that names no one":       {cfg: "configfile /grub/grub.cfg\n"},
		"the target's":                       {core: image, own: true},
		"the target's, with a mute grub.cfg": {core: image, cfg: "configfile /grub/grub.cfg\n", own: true},
	} {
		for _, variables := range []bool{true, false} { // false: the installer was started in BIOS mode
			t.Run(fmt.Sprintf("%s, UEFI variables %v", name, variables), func(t *testing.T) {
				e, sr, f, log := fullEnv(t, "uefi")
				sr.installed = []string{"shim-signed"}
				hidden := false // the packages were purged where their scripts cannot see the ESP
				os.MkdirAll(filepath.Join(e.target, "boot/efi"), 0o755)
				f.Runner = runnerFunc(func(ctx context.Context, name string, args ...string) ([]byte, error) {
					if name == "unshare" {
						hidden = true
						return nil, nil
					}
					return sr.Run(ctx, name, args...)
				})
				if variables {
					f.Options.EFIVarDir = efivarEnv(t, e)
				}
				grub, removable := filepath.Join(e.esp, "EFI/debian/grubx64.efi"), filepath.Join(e.esp, "EFI/BOOT/BOOTX64.EFI")
				write := func(file, content string) {
					if content == "" {
						return
					}
					os.MkdirAll(filepath.Dir(file), 0o755)
					if err := os.WriteFile(file, []byte(content), 0o644); err != nil {
						t.Fatal(err)
					}
				}
				write(grub, image)
				write(removable, image)
				write(filepath.Join(e.esp, "EFI/debian/grub.cfg"), c.cfg)
				write(filepath.Join(e.target, "boot/grub/x86_64-efi/core.efi"), c.core)
				res, err := Install(context.Background(), f)
				if err != nil {
					t.Fatal(err)
				}
				if c.own {
					if exists(filepath.Dir(grub)) || string(read(t, removable)) == image || res.NotStarted != "" || hidden || len(sr.apt) != 1 {
						t.Errorf("the target's own stock loader was not replaced:\n%s", log)
					}
					return
				}
				if !exists(grub) || string(read(t, grub)) != image || string(read(t, removable)) != image {
					t.Errorf("another Debian's start files were changed:\n%s", log)
				}
				// Without variables nothing starts vintner through UEFI, and the packages stay.
				if hidden != variables || len(sr.apt) != 0 {
					t.Errorf("purged with the ESP hidden: %v, in its sight: %v", hidden, sr.apt)
				}
				if started := res.NotStarted == ""; started != variables {
					t.Errorf("NotStarted = %q", res.NotStarted)
				}
			})
		}
	}
}

// Debian's signed shim and GRUB are the same files in every Debian, and vintner's shim is
// that one: only the grub.cfg beside them says whose \EFI\BOOT is (grub-install
// --removable and --force-extra-removable write it).
func TestTheSignedLoaderInTheRemovablePathStaysUnlessItIsTheTargets(t *testing.T) {
	shim := string(payloadtest.Content(payload.Shim))
	cfg := func(fs string) string { return "search.fs_uuid " + fs + " root \n" }
	for name, c := range map[string]struct {
		boot, debian map[string]string // the files of \EFI\BOOT and \EFI\debian
		own          bool
	}{
		"another Debian's, alone": {
			boot: map[string]string{"BOOTX64.EFI": shim, "grubx64.efi": "signed GRUB", "grub.cfg": cfg(otherFS)}},
		"another Debian's, beside the target's": {
			boot:   map[string]string{"BOOTX64.EFI": shim, "grubx64.efi": "signed GRUB", "grub.cfg": cfg(otherFS)},
			debian: map[string]string{"shimx64.efi": shim, "grubx64.efi": "signed GRUB", "grub.cfg": cfg(rootFS)}},
		"nothing says whose": {
			boot: map[string]string{"BOOTX64.EFI": shim, "grubx64.efi": "signed GRUB"}},
		"another GRUB beside the target's": {
			boot:   map[string]string{"BOOTX64.EFI": shim, "grubx64.efi": "another GRUB"},
			debian: map[string]string{"shimx64.efi": shim, "grubx64.efi": "signed GRUB", "grub.cfg": cfg(rootFS)}},
		"the target's, alone": {
			boot: map[string]string{"BOOTX64.EFI": shim, "grubx64.efi": "signed GRUB", "grub.cfg": cfg(rootFS)}, own: true},
		"the target's, without a grub.cfg": {
			boot:   map[string]string{"BOOTX64.EFI": shim, "grubx64.efi": "signed GRUB"},
			debian: map[string]string{"shimx64.efi": shim, "grubx64.efi": "signed GRUB", "grub.cfg": cfg(rootFS)}, own: true},
	} {
		for _, tier := range []string{"none", "B"} {
			t.Run(name+", tier "+tier, func(t *testing.T) {
				e, _, f, _ := fullEnv(t, "uefi")
				if tier == "B" {
					e, _, f, _ = tierBEnv(t)
				}
				for dir, files := range map[string]map[string]string{"EFI/BOOT": c.boot, "EFI/debian": c.debian} {
					for n, content := range files {
						os.MkdirAll(filepath.Join(e.esp, dir), 0o755)
						if err := os.WriteFile(filepath.Join(e.esp, dir, n), []byte(content), 0o644); err != nil {
							t.Fatal(err)
						}
					}
				}
				if _, err := Install(context.Background(), f); err != nil {
					t.Fatal(err)
				}
				same := true
				for n, content := range c.boot {
					same = same && string(read(t, filepath.Join(e.esp, "EFI/BOOT", n))) == content
				}
				if same == c.own {
					t.Errorf("EFI/BOOT unchanged: %v, the target's own: %v", same, c.own)
				}
			})
		}
	}
}
