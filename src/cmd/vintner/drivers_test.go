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

	"github.com/zcomputerwiz/vintner-boot/src/internal/status"
)

// driverRoot is a system with the kernels abis and the driver "display", which DKMS
// built for the kernels built only. None has its headers.
func driverRoot(t *testing.T, abis, built []string) string {
	t.Helper()
	root := t.TempDir()
	put := func(path string) {
		p := filepath.Join(root, filepath.FromSlash(path))
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte("AUTOINSTALL=yes\n"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	for _, k := range abis {
		put("boot/vmlinuz-" + k)
	}
	put("usr/src/display-1.0/dkms.conf")
	dir := filepath.Join(root, "var/lib/dkms/display")
	if err := os.MkdirAll(filepath.Join(dir, "1.0"), 0o755); err != nil {
		t.Fatal(err)
	}
	links := map[string]string{"1.0/source": "/usr/src/display-1.0"}
	for _, k := range built {
		put("var/lib/dkms/display/1.0/" + k + "/x86_64/module/display.ko")
		links["kernel-"+k+"-x86_64"] = "1.0/" + k + "/x86_64"
	}
	for l, target := range links {
		if err := os.Symlink(target, filepath.Join(dir, l)); err != nil {
			t.Fatal(err)
		}
	}
	return root
}

const (
	abi3 = "6.12.48+deb13-amd64" // generation 3 of the example, TRYING
	abi2 = "6.12.43+deb13-amd64" // generation 2, GOOD
)

func TestStatusNamesDriversThatAreMissing(t *testing.T) {
	cases := []struct {
		name   string
		booted string
		abis   []string
		built  []string
		want   []string // abi, running, next
	}{
		{"built for both", "vintner-os-2.efi", []string{abi2, abi3}, []string{abi2, abi3}, nil},
		{"the next start would be without it", "vintner-os-2.efi", []string{abi2, abi3}, []string{abi2}, []string{abi3 + " false true"}},
		{"the running kernel is without it", "vintner-os-3.efi", []string{abi2, abi3}, []string{abi2}, []string{abi3 + " true true"}},
		// Debian's hooks stop at a driver that does not build: the kernel gets no image.
		{"a newer kernel got no image", "vintner-os-3.efi", []string{abi2, abi3, "6.12.99+deb13-amd64", "6.13.1+deb13-cloud-amd64"}, []string{abi2, abi3},
			[]string{"6.12.99+deb13-amd64 false false"}},
		{"an older kernel is not looked at", "vintner-os-3.efi", []string{abi2, abi3}, []string{abi3}, nil},
		{"recovery runs", "vintner-recovery-b.efi", []string{abi3}, nil, nil},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			bs, ev := nextBootEnv(t, "uefi")
			setLoader(t, ev, "LoaderEntrySelected", c.booted)
			args := []string{"--boot-storage", bs, "--efivars", ev, "--cmdline", "/nonexistent", "--root", driverRoot(t, c.abis, c.built)}
			var out, errb bytes.Buffer
			if code := runStatus(append([]string{"--json"}, args...), &out, &errb); code != statusOK {
				t.Fatal(code, errb.String())
			}
			if !strings.Contains(out.String(), `"missing": [`) {
				t.Errorf("drivers.missing is not a list:\n%s", out.String())
			}
			var r status.Report
			if err := json.Unmarshal(out.Bytes(), &r); err != nil {
				t.Fatal(err)
			}
			var got []string
			for _, d := range r.Drivers.Missing {
				b, _ := json.Marshal([]bool{d.Running, d.Next})
				got = append(got, d.ABI+" "+strings.NewReplacer("[", "", "]", "", ",", " ").Replace(string(b)))
				if d.Name != "display" || d.Version != "1.0" || d.Reason != "headers" {
					t.Errorf("%+v", d)
				}
			}
			if !slices.Equal(got, c.want) {
				t.Errorf("got %q, want %q", got, c.want)
			}
			if strings.Contains(strings.Join(r.Health, "\n"), "display") {
				t.Errorf("a missing driver is no health finding: %q", r.Health)
			}
			out.Reset()
			if code := runStatus(args, &out, &errb); code != statusOK {
				t.Fatal(code, errb.String())
			}
			if n := strings.Count(out.String(), "driver display 1.0 is missing for kernel "); n != len(c.want) {
				t.Errorf("the text names %d:\n%s", n, out.String())
			}
		})
	}
}

// bless says it too, and the boot is good all the same.
func TestBlessNamesDriversThatAreMissing(t *testing.T) {
	for _, built := range [][]string{{abi2}, {abi2, abi3}} {
		bs, ev := nextBootEnv(t, "uefi")
		setLoader(t, ev, "LoaderEntrySelected", "vintner-os-3.efi")
		setLoader(t, ev, "LoaderBootCountPath", `\EFI\Linux\vintner-os-3+2-1.efi`)
		lines := blessOutput(t, []string{"--boot-storage", bs, "--efivars", ev, "--esp", t.TempDir(), "--root", driverRoot(t, []string{abi2, abi3}, built)})
		want := "driver display 1.0 is missing for kernel " + abi3 + ": the headers of this kernel are not installed (linux-headers-" + abi3 + ")"
		if hasLine(lines, want) != (len(built) == 1) {
			t.Errorf("built for %v, printed:\n%s", built, strings.Join(lines, "\n"))
		}
		if img := getManifestGen(t, filepath.Join(bs, "vintner", "state"), 3); img.State != "GOOD" {
			t.Errorf("generation 3 is %s", img.State)
		}
	}
}
