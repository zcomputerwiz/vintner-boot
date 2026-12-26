// SPDX-License-Identifier: GPL-2.0-or-later

package main

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/zcomputerwiz/vintner-boot/src/internal/efivar"
	"github.com/zcomputerwiz/vintner-boot/src/internal/payload"
	"github.com/zcomputerwiz/vintner-boot/src/internal/payload/payloadtest"
	"github.com/zcomputerwiz/vintner-boot/src/internal/status"
)

// The words that products read (docs/status.md): the reason "image" while a newer
// image than the running one waits, and what a package brought that is not in place.
func TestStatusRestartForANewImage(t *testing.T) {
	for _, c := range []struct {
		name, firmware, booted string
		want                   bool
	}{
		{"the image before the new one runs", "uefi", "vintner-os-2+3.efi", true},
		{"the new image runs", "uefi", "vintner-os-3+2-1.efi", false},
		{"a variant of the new image runs", "uefi", "vintner_variant-os-3-safe.efi", false},
		{"recovery runs", "uefi", "vintner-recovery-a+3.efi", false},
		{"not a vintner entry", "uefi", "windows.conf", false},
		{"the image before the new one runs", "bios", "vintner.image=os-2", true},
		{"the new image runs", "bios", "vintner.image=os-3", false},
	} {
		bs, ev := nextBootEnv(t, c.firmware)
		cmdline := "root=UUID=x ro "
		if c.firmware == "uefi" {
			setLoader(t, ev, "LoaderEntrySelected", c.booted)
		} else {
			cmdline += c.booted
		}
		r := runStatusJSON(t, bs, ev, cmdline)
		if got := slices.Contains(r.Restart.Reasons, "image"); got != c.want || r.Restart.Needed != c.want {
			t.Errorf("%s: %s: restart %+v, want %v", c.firmware, c.name, r.Restart, c.want)
		}
		if r.Updates.Recovery.State != "none" || r.Updates.Loader.State != "none" {
			t.Errorf("without vintner-platform: %+v", r.Updates)
		}
	}

	// The new image used up its tries: a restart starts the same image again.
	bs, ev := nextBootEnv(t, "uefi")
	efi := filepath.Join(bs, "EFI", "Linux")
	if err := os.Rename(filepath.Join(efi, "vintner-os-3+2-1.efi"), filepath.Join(efi, "vintner-os-3+0-3.efi")); err != nil {
		t.Fatal(err)
	}
	setLoader(t, ev, "LoaderEntrySelected", "vintner-os-2+3.efi")
	if r := runStatusJSON(t, bs, ev, "root=UUID=x ro"); r.Restart.Needed || r.Restart.Reasons == nil {
		t.Errorf("after a fallback: %+v", r.Restart)
	}
}

func TestStatusUpdatesOfThePackage(t *testing.T) {
	bs, ev := nextBootEnv(t, "uefi")
	setLoader(t, ev, "LoaderEntrySelected", "vintner-os-3+2-1.efi")
	esp := t.TempDir()
	dir := payloadtest.Write(t, map[string][]byte{payload.RecoveryVer: []byte("v9\n")})
	if err := os.MkdirAll(filepath.Join(esp, "EFI/vintner"), 0o755); err != nil {
		t.Fatal(err)
	}
	loader := filepath.Join(esp, "EFI/vintner/systemd-bootx64.efi")
	run := func(args ...string) (status.Report, string) {
		t.Helper()
		var out, errb, text bytes.Buffer
		args = append([]string{"--boot-storage", bs, "--efivars", ev, "--cmdline", "/dev/null", "--esp", esp, "--payload-dir", dir,
			"--loader-state-file", filepath.Join(bs, "none.json")}, args...)
		if code := runStatus(append(args, "--json"), &out, &errb); code != statusOK {
			t.Fatalf("exit %d: %s%s", code, out.String(), errb.String())
		}
		if code := runStatus(args, &text, &errb); code != statusOK {
			t.Fatalf("exit %d: %s", code, errb.String())
		}
		var r status.Report
		if err := json.Unmarshal(out.Bytes(), &r); err != nil {
			t.Fatal(err)
		}
		return r, text.String()
	}

	// No loader on the ESP: the report is still made.
	r, _ := run()
	if r.Updates.Loader.State != "unknown" || r.Updates.Loader.Detail == "" {
		t.Errorf("without a loader: %+v", r.Updates.Loader)
	}
	if r.Updates.Recovery.State != "waiting" || !slices.Equal(r.Restart.Reasons, []string{"recovery"}) {
		t.Errorf("recovery: %+v, %+v", r.Updates.Recovery, r.Restart)
	}

	// The installed loader is another one; the firmware has vintner's boot entry.
	if err := os.WriteFile(loader, []byte("old"), 0o644); err != nil {
		t.Fatal(err)
	}
	dp, err := efivar.DevicePath(efivar.PartitionRef{Number: 1, FirstLBA: 2048, Sectors: 2048, Signature: "b558256e-e822-4787-9bd2-c4c47dfb54d9"}, efivar.VintnerEntryPath("none"))
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := efivar.SetFirstBootEntry(ev, efivar.VintnerDescription, dp); err != nil {
		t.Fatal(err)
	}
	r, text := run()
	if r.Updates.Loader.State != "waiting" || !slices.Equal(r.Restart.Reasons, []string{"recovery", "loader"}) || !r.Restart.Needed {
		t.Errorf("an older loader: %+v, %+v", r.Updates.Loader, r.Restart)
	}
	if !strings.Contains(text, "update of the boot loader: waiting (") || !strings.Contains(text, "restart needed: recovery, loader\n") {
		t.Errorf("text:\n%s", text)
	}

	if err := os.WriteFile(loader, payloadtest.Content(payload.SystemdBoot), 0o644); err != nil {
		t.Fatal(err)
	}
	if r, _ = run(); r.Updates.Loader.State != "current" || !slices.Equal(r.Restart.Reasons, []string{"recovery"}) {
		t.Errorf("the package's loader: %+v, %+v", r.Updates.Loader, r.Restart)
	}
}

// BIOS loader updates are off by default, and the report says so.
func TestStatusBIOSLoaderUpdatesAreOff(t *testing.T) {
	old := biosEnableFile
	biosEnableFile = filepath.Join(t.TempDir(), "bios-loader-update")
	defer func() { biosEnableFile = old }()
	a := updatesArgs{payloads: payloadtest.Write(t, nil), cmdline: "ro vintner.loader=a"}
	for range 2 {
		s, err := loaderStatus(a, nil, nil)
		if err != nil || s.State != "off" || s.Restart {
			t.Errorf("%+v, %v", s, err)
		}
		// Switched on, on a machine whose loader was installed without the support.
		a.cmdline = "ro"
		if err := os.WriteFile(biosEnableFile, nil, 0o644); err != nil {
			t.Fatal(err)
		}
	}
}
