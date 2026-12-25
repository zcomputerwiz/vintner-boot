// SPDX-License-Identifier: GPL-2.0-or-later

package install

import (
	"bytes"
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/zcomputerwiz/vintner-boot/src/internal/efivar"
	"github.com/zcomputerwiz/vintner-boot/src/internal/gpt/gpttest"
	"github.com/zcomputerwiz/vintner-boot/src/internal/grubenv"
	"github.com/zcomputerwiz/vintner-boot/src/internal/manifest"
	"github.com/zcomputerwiz/vintner-boot/src/internal/publish"
	"github.com/zcomputerwiz/vintner-boot/src/internal/publish/publishtest"
)

const rootFS = "4e9f54f3-865b-43fa-8f1c-9e644d3a2b11"

// stockRunner answers dpkg-query and apt-get for RemoveStock and grub-mkimage
// for the core image.
type stockRunner struct {
	*fakeRunner
	installed []string // packages dpkg-query reports as installed
	apt       [][]string
	aptErr    error
}

func (s *stockRunner) Run(ctx context.Context, name string, args ...string) ([]byte, error) {
	if name == "chroot" { // RemoveStock runs apt in the target: chroot <target> <command> ...
		return s.Run(ctx, args[1], args[2:]...)
	}
	switch name {
	case "dpkg-query":
		var b strings.Builder
		for _, p := range s.installed {
			b.WriteString("ii  " + p + "\n")
		}
		return []byte(b.String()), nil
	case "env":
		s.apt = append(s.apt, args)
		if s.aptErr != nil {
			return []byte("E: could not purge"), s.aptErr
		}
		return nil, nil
	}
	return s.fakeRunner.Run(ctx, name, args...)
}

func kernelFiles(t *testing.T, target, abi string, initrd bool) {
	t.Helper()
	os.MkdirAll(filepath.Join(target, "boot"), 0o755)
	os.WriteFile(filepath.Join(target, "boot", "vmlinuz-"+abi), []byte("vmlinuz "+abi), 0o644)
	if initrd {
		os.WriteFile(filepath.Join(target, "boot", "initrd.img-"+abi), []byte("initrd "+abi), 0o644)
	}
	os.MkdirAll(filepath.Join(target, "lib", "modules", abi), 0o755)
	os.WriteFile(filepath.Join(target, "lib", "modules", abi, "modules.dep"), []byte("# dep"), 0o644)
}

func targetForPublish(t *testing.T, target string) {
	t.Helper()
	os.MkdirAll(filepath.Join(target, "etc", "apt", "apt.conf.d"), 0o755)
	os.MkdirAll(filepath.Join(target, "usr", "lib", "systemd", "boot", "efi"), 0o755)
	os.WriteFile(filepath.Join(target, "usr/lib/systemd/boot/efi/linuxx64.efi.stub"), []byte("stub"), 0o644)
	os.WriteFile(filepath.Join(target, "etc", "os-release"), []byte("PRETTY_NAME=\"Debian GNU/Linux 13 (trixie)\"\nID=debian\n"), 0o644)
}

func fullEnv(t *testing.T, fw string) (*env, *stockRunner, FullOptions, *bytes.Buffer) {
	t.Helper()
	e := newEnv(t, fw)
	kernelFiles(t, e.target, "6.12.9-amd64", true)
	targetForPublish(t, e.target)
	sr := &stockRunner{fakeRunner: e.run}
	e.opts.Runner = sr
	var log bytes.Buffer
	e.opts.Log = &log
	f := FullOptions{Options: e.opts}
	f.Publish = publish.Options{
		LockFile:         filepath.Join(e.bs, "publish.lock"),
		PackageQuery:     publishtest.PackageQuery{Pkg: "linux-image-6.12.9-amd64", Ver: "6.12.9-1"},
		UKIBuilder:       publishtest.UKIBuilder{},
		DiskSpaceChecker: publishtest.DiskChecker{Free: 100 << 20},
		Clock:            publishtest.Clock{T: time.Date(2026, 11, 8, 12, 0, 0, 0, time.UTC)},
	}
	f.UKI = publishtest.UKIBuilder{} // the recovery images go through the same fake
	return e, sr, f, &log
}

func TestInstallPublishesGenerationOneBeforeTakingOver(t *testing.T) {
	for _, fw := range []string{"uefi", "bios", "both"} {
		t.Run(fw, func(t *testing.T) {
			e, _, f, log := fullEnv(t, fw)
			os.MkdirAll(filepath.Join(e.target, "etc", "kernel"), 0o755)
			os.WriteFile(filepath.Join(e.target, "etc/kernel/cmdline"), []byte("# the product's options\nquiet splash\n"), 0o644)
			sector0 := make([]byte, 512)
			e.disk.ReadAt(sector0, 0)

			res, err := Install(context.Background(), f)
			if err != nil {
				t.Fatalf("Install: %v\nlog:\n%s", err, log.String())
			}
			m, err := manifest.Load(filepath.Join(e.bs, "vintner/state"))
			if err != nil {
				t.Fatal(err)
			}
			if len(m.Images) != 1 || m.Images[0].Generation != 1 || m.Images[0].State != "TRYING" || m.Images[0].Kernel.ABI != "6.12.9-amd64" || m.NextGeneration != 2 {
				t.Fatalf("images %+v next %d", m.Images, m.NextGeneration)
			}
			want := "root=UUID=" + rootFS + " ro quiet splash vintner.bootstorage=PARTUUID=" + bsUUID
			if m.Images[0].Cmdline != want {
				t.Errorf("command line %q, want %q", m.Images[0].Cmdline, want)
			}
			if res.Manifest.Images[0].Generation != 1 {
				t.Errorf("result manifest %+v", res.Manifest.Images)
			}
			if fw != "bios" {
				if !exists(filepath.Join(e.bs, "EFI/Linux/vintner-os-1+3-0.efi")) {
					t.Error("the UKI of generation 1 is not on boot storage")
				}
			}
			if fw != "uefi" {
				env, err := grubenv.Read(filepath.Join(e.bs, "grub/grubenv"))
				if err != nil {
					t.Fatal(err)
				}
				if v, _ := env.Get("VINTNER_ORDER"); v != "1" {
					t.Errorf("VINTNER_ORDER=%q", v)
				}
				if v, _ := env.Get("VINTNER_T_RA"); v != "xxx" {
					t.Errorf("recovery A tries %q", v)
				}
			}

			// The order of architecture §5: publish first, take over after.
			out := log.String()
			pub := strings.Index(out, "publishing generation 1")
			if pub < 0 {
				t.Fatalf("no publish line:\n%s", out)
			}
			for _, takeover := range []string{"wrote EFI/BOOT/BOOTX64.EFI", "writing core.img"} {
				if i := strings.Index(out, takeover); i >= 0 && i < pub {
					t.Errorf("%q comes before the publish:\n%s", takeover, out)
				}
			}
			if fw != "uefi" {
				after := make([]byte, 512)
				e.disk.ReadAt(after, 0)
				if bytes.Equal(sector0, after) {
					t.Error("the boot sector was not written")
				}
			}
		})
	}
}

func TestAFailureBeforePublishingLeavesBootingAsItWas(t *testing.T) {
	cases := []struct {
		name string
		mod  func(e *env, f *FullOptions)
		step string
	}{
		{"no kernel", func(e *env, f *FullOptions) { os.RemoveAll(filepath.Join(e.target, "boot")) }, "kernel"},
		{"the product names the root", func(e *env, f *FullOptions) {
			os.MkdirAll(filepath.Join(e.target, "etc", "kernel"), 0o755)
			os.WriteFile(filepath.Join(e.target, "etc/kernel/cmdline"), []byte("root=/dev/sda1\n"), 0o644)
		}, "command line"},
		{"publish fails", func(e *env, f *FullOptions) {
			f.Publish.UKIBuilder = failingUKI{}
		}, "publish"},
	}
	for _, c := range cases {
		e, _, f, _ := fullEnv(t, "both")
		c.mod(e, &f)
		sector0 := make([]byte, 512)
		e.disk.ReadAt(sector0, 0)
		_, err := Install(context.Background(), f)
		var se *Error
		if !errors.As(err, &se) || se.Step != c.step {
			t.Errorf("%s: error %v, want step %q", c.name, err, c.step)
			continue
		}
		if len(se.Changed) == 0 {
			t.Errorf("%s: the report lists nothing although boot storage and the ESP were staged", c.name)
		}
		after := make([]byte, 512)
		e.disk.ReadAt(after, 0)
		if !bytes.Equal(sector0, after) {
			t.Errorf("%s: the boot sector changed", c.name)
		}
		if exists(filepath.Join(e.esp, "EFI/BOOT/BOOTX64.EFI")) {
			t.Errorf("%s: BOOTX64.EFI was written before the first generation was published", c.name)
		}
	}
}

func TestInstallRemovesTheStockLoader(t *testing.T) {
	e, sr, f, _ := fullEnv(t, "both")
	sr.installed = []string{"grub-pc", "shim-signed"}
	debianLoader(t, e.esp, rootFS)
	if _, err := Install(context.Background(), f); err != nil {
		t.Fatal(err)
	}
	if exists(filepath.Join(e.esp, "EFI/debian")) {
		t.Error("EFI/debian is still on the ESP")
	}
	if len(sr.apt) != 1 {
		t.Fatalf("apt calls: %v", sr.apt)
	}
	got := strings.Join(sr.apt[0], " ")
	if got != "DEBIAN_FRONTEND=noninteractive apt-get -y --allow-remove-essential purge grub-pc shim-signed" {
		t.Errorf("apt command %q", got)
	}
}

func TestNoStockLoaderNoPurge(t *testing.T) {
	_, sr, f, _ := fullEnv(t, "uefi")
	if _, err := Install(context.Background(), f); err != nil {
		t.Fatal(err)
	}
	if len(sr.apt) != 0 {
		t.Errorf("apt was run: %v", sr.apt)
	}
}

func TestAFailedPurgeLeavesVintnerInstalled(t *testing.T) {
	e, sr, f, _ := fullEnv(t, "uefi")
	sr.installed = []string{"grub-efi-amd64-signed"}
	sr.aptErr = errors.New("exit status 100")
	_, err := Install(context.Background(), f)
	var se *Error
	if !errors.As(err, &se) || se.Step != "stock loaders" {
		t.Fatalf("error %v", err)
	}
	m, lerr := manifest.Load(filepath.Join(e.bs, "vintner/state"))
	if lerr != nil || len(m.Images) != 1 {
		t.Errorf("vintner is not installed after the failed purge: %v", lerr)
	}
	if !exists(filepath.Join(e.esp, "EFI/BOOT/BOOTX64.EFI")) {
		t.Error("the takeover is missing")
	}
}

func TestRemoveStockInAChroot(t *testing.T) {
	sr := &stockRunner{fakeRunner: &fakeRunner{}, installed: []string{"grub-pc"}}
	var calls [][]string
	rr := runnerFunc(func(ctx context.Context, name string, args ...string) ([]byte, error) {
		calls = append(calls, append([]string{name}, args...))
		if name == "chroot" {
			return sr.Run(ctx, args[1], args[2:]...)
		}
		return sr.Run(ctx, name, args...)
	})
	if _, err := RemoveStock(context.Background(), rr, "/mnt/target", "", ""); err != nil {
		t.Fatal(err)
	}
	if len(calls) != 2 || calls[0][0] != "chroot" || calls[0][1] != "/mnt/target" || calls[0][2] != "dpkg-query" || calls[1][0] != "chroot" || calls[1][3] != "DEBIAN_FRONTEND=noninteractive" {
		t.Errorf("calls %v", calls)
	}
}

type runnerFunc func(context.Context, string, ...string) ([]byte, error)

func (f runnerFunc) Run(ctx context.Context, name string, args ...string) ([]byte, error) {
	return f(ctx, name, args...)
}

func TestNewestKernel(t *testing.T) {
	target := t.TempDir()
	kernelFiles(t, target, "6.12.9-amd64", true)
	kernelFiles(t, target, "6.12.10-amd64", true)
	kernelFiles(t, target, "6.13.1-amd64", false) // newer, but no initramfs
	kernelFiles(t, target, "6.12.10-cloud-amd64", true)
	got, err := NewestKernel(target)
	if err != nil {
		t.Fatal(err)
	}
	if got != "6.12.10-cloud-amd64" {
		t.Errorf("newest kernel %q, want 6.12.10-cloud-amd64 (6.12.10 > 6.12.9, and 6.13.1 has no initramfs)", got)
	}
	if _, err := NewestKernel(t.TempDir()); err == nil {
		t.Error("an empty target has a newest kernel")
	}
}

func TestCmdline(t *testing.T) {
	got, err := Cmdline("U", "B", "# comment\n\nquiet   splash\nconsole=ttyS0\n")
	if err != nil {
		t.Fatal(err)
	}
	if want := "root=UUID=U ro quiet splash console=ttyS0 vintner.bootstorage=PARTUUID=B"; got != want {
		t.Errorf("got %q, want %q", got, want)
	}
	for _, bad := range []string{"root=/dev/sda1", "vintner.bootstorage=PARTUUID=x", "ro", "rw quiet"} {
		if _, err := Cmdline("U", "B", bad); err == nil {
			t.Errorf("%q was accepted", bad)
		}
	}
	if got, _ := Cmdline("U", "B", ""); got != "root=UUID=U ro vintner.bootstorage=PARTUUID=B" {
		t.Errorf("empty product options: %q", got)
	}
}

var _ = gpttest.New

// exitCode1 is what dpkg-query returns when some of the names are unknown.
type exitCode1 struct{}

func (exitCode1) Error() string { return "exit status 1" }
func (exitCode1) ExitCode() int { return 1 }

func TestRemoveStockDistinguishesAFailedQueryFromNothingInstalled(t *testing.T) {
	// exit status 1 with no ii lines: nothing installed.
	none := runnerFunc(func(context.Context, string, ...string) ([]byte, error) {
		return []byte("dpkg-query: no packages found matching grub-pc"), exitCode1{}
	})
	if removed, err := RemoveStock(context.Background(), none, "/", "", ""); err != nil || len(removed) != 0 {
		t.Errorf("nothing installed: %v, %v", removed, err)
	}
	// Anything else is a failure, not "nothing to remove".
	for name, err := range map[string]error{
		"no dpkg-query": errors.New("exec: \"dpkg-query\": executable file not found in $PATH"),
		"chroot failed": errors.New("exit status 127"),
	} {
		r := runnerFunc(func(context.Context, string, ...string) ([]byte, error) { return nil, err })
		if _, got := RemoveStock(context.Background(), r, "/", "", ""); got == nil {
			t.Errorf("%s: no error", name)
		}
	}
}

func TestStockLoadersStayWhenVintnerDoesNotStartYet(t *testing.T) {
	// Another system on the ESP: BOOTX64.EFI is left alone, so nothing makes the
	// firmware start vintner and the stock loader must not be removed.
	e, sr, f, log := fullEnv(t, "uefi")
	sr.installed = []string{"grub-efi-amd64"}
	os.MkdirAll(filepath.Join(e.esp, "EFI/Microsoft/Boot"), 0o755)
	os.MkdirAll(filepath.Join(e.esp, "EFI/debian"), 0o755)
	res, err := Install(context.Background(), f)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(res.NotStarted, "does not start vintner on UEFI") {
		t.Errorf("the result does not say so: %q", res.NotStarted)
	}
	if !exists(filepath.Join(e.esp, "EFI/debian")) || len(sr.apt) != 0 {
		t.Errorf("the stock loader was removed although vintner is not what the firmware starts (apt %v)", sr.apt)
	}
	if !strings.Contains(log.String(), "stock loaders were left in place") {
		t.Errorf("the log does not say so:\n%s", log.String())
	}

	// What the command advises: the same again with --resume, started through UEFI.
	f.Options.EFIVarDir = efivarEnv(t, e)
	if res, err = Resume(context.Background(), f); err != nil {
		t.Fatal(err)
	}
	if res.NotStarted != "" || len(sr.apt) != 1 {
		t.Errorf("after --resume with UEFI variables: not started %q, apt %v", res.NotStarted, sr.apt)
	}
}

func TestAFailureAfterPublishingCanBeResumed(t *testing.T) {
	e, sr, f, _ := fullEnv(t, "both")
	sr.installed = []string{"grub-pc"}
	e.opts.Disk = &syncFailsOnce{Disk: e.disk, fail: true}
	f.Options.Disk = e.opts.Disk

	_, err := Install(context.Background(), f)
	var se *Error
	if !errors.As(err, &se) || !se.Resumable || se.Step != "BIOS boot code" {
		t.Fatalf("first run: %v (resumable %v)", err, se != nil && se.Resumable)
	}
	if len(sr.apt) != 0 {
		t.Error("the stock loader was purged although the takeover failed")
	}
	// Installing again is refused: generation 1 is published.
	if _, err := Install(context.Background(), f); err == nil || !strings.Contains(err.Error(), "installed system") {
		t.Fatalf("a second Install: %v", err)
	}

	res, err := Resume(context.Background(), f)
	if err != nil {
		t.Fatalf("Resume: %v", err)
	}
	if res.Manifest.Images[0].Generation != 1 {
		t.Errorf("manifest %+v", res.Manifest.Images)
	}
	if !exists(filepath.Join(e.esp, "EFI/BOOT/BOOTX64.EFI")) {
		t.Error("Resume did not take over the removable path")
	}
	if len(sr.apt) != 1 {
		t.Errorf("Resume did not purge the stock loader: %v", sr.apt)
	}
}

func TestResumeRefusesWhatIsNotAHalfFinishedInstall(t *testing.T) {
	e, _, f, _ := fullEnv(t, "uefi")
	if _, err := Resume(context.Background(), f); err == nil || !strings.Contains(err.Error(), "nothing to resume") {
		t.Errorf("an empty boot storage: %v", err)
	}
	if _, err := Install(context.Background(), f); err != nil {
		t.Fatal(err)
	}
	f.Layout.BootStorage.UUID = "9d11fdb7-c9b6-475f-8336-ebdb5b830355"
	if _, err := Resume(context.Background(), f); err == nil || !strings.Contains(err.Error(), "another layout") {
		t.Errorf("a manifest of another layout: %v", err)
	}
	_ = e
}

// efivarEnv gives the test an efivarfs directory, with another system's entry in it.
func efivarEnv(t *testing.T, e *env) string {
	t.Helper()
	dir := t.TempDir()
	if err := efivar.Set(dir, "Boot0000", efivar.GlobalVariable, efivar.BootAttrs, efivar.LoadOption("Windows Boot Manager", []byte{0x7f, 0xff, 4, 0})); err != nil {
		t.Fatal(err)
	}
	if err := efivar.Set(dir, "BootOrder", efivar.GlobalVariable, efivar.BootAttrs, []byte{0, 0}); err != nil {
		t.Fatal(err)
	}
	e.opts.EFIVarDir = dir
	return dir
}

func TestInstallCreatesTheNVRAMEntryAndPutsItFirst(t *testing.T) {
	e, sr, f, _ := fullEnv(t, "uefi")
	sr.installed = []string{"grub-efi-amd64"}
	dir := efivarEnv(t, e)
	f.Options.EFIVarDir = dir
	if _, err := Install(context.Background(), f); err != nil {
		t.Fatal(err)
	}
	order, _ := efivar.BootOrder(dir)
	if len(order) != 2 || order[0] != 1 || order[1] != 0 {
		t.Fatalf("BootOrder %v: the new entry first, Windows after it", order)
	}
	entries, _ := efivar.BootEntries(dir)
	var found bool
	for _, en := range entries {
		if en.Number == 1 {
			found = true
			want, _ := efivar.DevicePath(efivar.PartitionRef{Number: 2, FirstLBA: 0, Sectors: 1, Signature: espUUID}, `\EFI\vintner\systemd-bootx64.efi`)
			if en.Description != NVRAMDescription || !bytes.Equal(en.DevicePath, want) {
				t.Errorf("entry %q % x, want % x", en.Description, en.DevicePath, want)
			}
		}
	}
	if !found {
		t.Fatal("Boot0001 was not written")
	}
}

func TestNVRAMEntryLetsTheStockLoaderGoEvenWhenAnotherSystemOwnsTheESP(t *testing.T) {
	// R13: BOOTX64.EFI stays alone, but the entry names vintner's own file, so
	// the firmware does start vintner and the stock loader may be removed.
	e, sr, f, _ := fullEnv(t, "uefi")
	sr.installed = []string{"grub-efi-amd64"}
	f.Options.EFIVarDir = efivarEnv(t, e)
	os.MkdirAll(filepath.Join(e.esp, "EFI/Microsoft/Boot"), 0o755)
	os.MkdirAll(filepath.Join(e.esp, "EFI/debian"), 0o755)
	if _, err := Install(context.Background(), f); err != nil {
		t.Fatal(err)
	}
	if exists(filepath.Join(e.esp, "EFI/BOOT/BOOTX64.EFI")) {
		t.Error("BOOTX64.EFI was written although another system uses the ESP")
	}
	if len(sr.apt) != 1 {
		t.Errorf("the stock loader stayed although the NVRAM entry starts vintner (apt %v)", sr.apt)
	}
}

func TestNVRAMVerifyCatchesAReorderedBootOrder(t *testing.T) {
	e, _, _, _ := fullEnv(t, "uefi")
	dir := efivarEnv(t, e)
	d, err := Stage(context.Background(), e.opts)
	if err != nil {
		t.Fatal(err)
	}
	if err := d.Cutover(); err != nil {
		t.Fatal(err)
	}
	if err := d.Verify(); err != nil {
		t.Fatal(err)
	}
	if err := efivar.Set(dir, "BootOrder", efivar.GlobalVariable, efivar.BootAttrs, []byte{0, 0, 1, 0}); err != nil {
		t.Fatal(err)
	}
	if err := d.Verify(); err == nil || !strings.Contains(err.Error(), "BootOrder") {
		t.Fatalf("a BootOrder that no longer starts with vintner passed verification: %v", err)
	}
}

// staleHook adds an initramfs-tools hook that is newer than the initramfs.
func staleHook(t *testing.T, target string) {
	t.Helper()
	hook := filepath.Join(target, "etc/initramfs-tools/hooks/product")
	os.MkdirAll(filepath.Dir(hook), 0o755)
	os.WriteFile(hook, []byte("#!/bin/sh\n"), 0o755)
	old := time.Now().Add(-48 * time.Hour)
	os.Chtimes(filepath.Join(target, "boot/initrd.img-6.12.9-amd64"), old, old)
}

func TestStaleInitramfsIsRefusedBeforeAnythingBootsDifferently(t *testing.T) {
	e, sr, f, _ := fullEnv(t, "both")
	sr.installed = []string{"grub-pc"}
	staleHook(t, e.target)
	sector0 := make([]byte, 512)
	e.disk.ReadAt(sector0, 0)

	_, err := Install(context.Background(), f)
	var se *Error
	if !errors.As(err, &se) || se.Step != "initramfs" || se.Resumable {
		t.Fatalf("got %v, want a non-resumable initramfs refusal", err)
	}
	for _, want := range []string{"stale", "update-initramfs -u -k 6.12.9-amd64", "--update-initramfs"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("the message lacks %q: %v", want, err)
		}
	}
	if m, merr := manifest.Load(filepath.Join(e.bs, "vintner/state")); merr == nil && len(m.Images) > 0 {
		t.Error("generation 1 was published from a stale initramfs")
	}
	if len(sr.apt) != 0 || exists(filepath.Join(e.esp, "EFI/BOOT/BOOTX64.EFI")) {
		t.Error("booting was changed")
	}
	after := make([]byte, 512)
	e.disk.ReadAt(after, 0)
	if !bytes.Equal(sector0, after) {
		t.Error("the boot sector was written")
	}
}

func TestFreshInitramfsPasses(t *testing.T) {
	e, _, f, _ := fullEnv(t, "uefi")
	hook := filepath.Join(e.target, "etc/initramfs-tools/hooks/product")
	os.MkdirAll(filepath.Dir(hook), 0o755)
	os.WriteFile(hook, []byte("#!/bin/sh\n"), 0o755)
	old := time.Now().Add(-48 * time.Hour)
	os.Chtimes(hook, old, old) // the initramfs (just written) is newer
	if _, err := Install(context.Background(), f); err != nil {
		t.Fatal(err)
	}
}

func TestUpdateInitramfsRunsInTheTargetAndThenInstalls(t *testing.T) {
	e, sr, f, log := fullEnv(t, "uefi")
	staleHook(t, e.target)
	var ran []string
	f.Runner = runnerFunc(func(ctx context.Context, name string, args ...string) ([]byte, error) {
		if name == "chroot" && len(args) > 1 && args[1] == "update-initramfs" {
			ran = append([]string{name}, args...)
			p := filepath.Join(e.target, "boot/initrd.img-6.12.9-amd64")
			return nil, os.WriteFile(p, []byte("rebuilt"), 0o644) // now newer than the hook
		}
		return sr.Run(ctx, name, args...)
	})
	f.UpdateInitramfs = true
	if _, err := Install(context.Background(), f); err != nil {
		t.Fatalf("%v\n%s", err, log)
	}
	if len(ran) != 6 || ran[1] != e.target || strings.Join(ran[3:], " ") != "-u -k 6.12.9-amd64" {
		t.Errorf("update-initramfs ran as %v", ran)
	}
}

func TestUpdateInitramfsThatLeavesItStaleFails(t *testing.T) {
	e, sr, f, _ := fullEnv(t, "uefi")
	staleHook(t, e.target)
	f.Runner = runnerFunc(func(ctx context.Context, name string, args ...string) ([]byte, error) {
		if name == "chroot" && len(args) > 1 && args[1] == "update-initramfs" {
			return nil, nil // did nothing
		}
		return sr.Run(ctx, name, args...)
	})
	f.UpdateInitramfs = true
	if _, err := Install(context.Background(), f); err == nil || !strings.Contains(err.Error(), "still stale") {
		t.Fatalf("got %v", err)
	}
}

func setSecureBoot(t *testing.T, dir string, v byte) {
	t.Helper()
	if err := efivar.Set(dir, "SecureBoot", efivar.GlobalVariable, efivar.BootAttrs, []byte{v}); err != nil {
		t.Fatal(err)
	}
}

// Without a tier the loader is unsigned: with Secure Boot on the firmware would
// refuse it, so nothing may be written.
func TestInstallWithoutATierRefusesWhenSecureBootIsOn(t *testing.T) {
	for _, tier := range []string{"", "none"} {
		e, sr, f, _ := fullEnv(t, "uefi")
		sr.installed = []string{"shim-signed", "grub-efi-amd64"}
		f.EFIVarDir = efivarEnv(t, e)
		f.SecureBootTier = tier
		setSecureBoot(t, f.EFIVarDir, 1)
		_, err := Install(context.Background(), f)
		if err == nil || !strings.Contains(err.Error(), "Secure Boot is on") {
			t.Fatalf("tier %q: Install: %v", tier, err)
		}
		if exists(filepath.Join(e.esp, "EFI/vintner")) || exists(filepath.Join(e.bs, "vintner/state")) || len(sr.apt) != 0 {
			t.Errorf("tier %q: a refused installation changed something", tier)
		}
		if entries, _ := efivar.BootEntries(f.EFIVarDir); len(entries) != 1 {
			t.Errorf("tier %q: boot entries %v", tier, entries)
		}
	}
}

// Secure Boot off, and a target for another machine, are not refused.
func TestInstallWithoutATierWhenSecureBootDoesNotMatter(t *testing.T) {
	for name, set := range map[string]func(*FullOptions){
		"off":             func(f *FullOptions) { setSecureBoot(t, f.EFIVarDir, 0) },
		"another machine": func(f *FullOptions) { setSecureBoot(t, f.EFIVarDir, 1); f.NoEFIVars = true },
	} {
		e, _, f, _ := fullEnv(t, "uefi")
		f.EFIVarDir = efivarEnv(t, e)
		set(&f)
		if _, err := Install(context.Background(), f); err != nil {
			t.Errorf("%s: %v", name, err)
		}
	}
}

// Secure Boot turned on between a failed installation and --resume.
func TestResumeWithoutATierRefusesWhenSecureBootIsOn(t *testing.T) {
	e, sr, f, _ := tierBEnv(t)
	f.EFIVarDir = filepath.Join(t.TempDir(), "none")
	if _, err := Install(context.Background(), f); err == nil {
		t.Fatal("Install took over without UEFI variables")
	}
	m, err := manifest.Load(filepath.Join(e.bs, "vintner/state"))
	if err != nil {
		t.Fatal(err)
	}
	m.SecureBootTier = "none"
	d := &deployer{Options: f.Options, m: m, uefi: true}
	d.EFIVarDir = efivarEnv(t, e)
	if err := d.checkEnrolled(); err != nil {
		t.Fatalf("Secure Boot off: %v", err)
	}
	setSecureBoot(t, d.EFIVarDir, 1)
	if err := d.checkEnrolled(); err == nil || !strings.Contains(err.Error(), "Secure Boot is on") {
		t.Fatalf("Secure Boot on: %v", err)
	}
	if len(sr.apt) != 0 {
		t.Error("the stock loader was purged")
	}
}

func TestInstallLeavesTheKeyboardLayoutForRecovery(t *testing.T) {
	e, _, f, _ := fullEnv(t, "both")
	if err := os.MkdirAll(filepath.Join(e.target, "etc/default"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(e.target, "etc/default/keyboard"), []byte("XKBLAYOUT=\"de\"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := Install(context.Background(), f); err != nil {
		t.Fatal(err)
	}
	if got := string(read(t, filepath.Join(e.bs, "vintner/state/recovery-keymap"))); got != "de\n" {
		t.Errorf("recovery-keymap is %q", got)
	}
}
