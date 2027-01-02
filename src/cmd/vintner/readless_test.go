// SPDX-License-Identifier: GPL-2.0-or-later

package main

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/zcomputerwiz/vintner-boot/src/internal/grubenv"
	"github.com/zcomputerwiz/vintner-boot/src/internal/manifest"
	"github.com/zcomputerwiz/vintner-boot/src/internal/payload"
	"github.com/zcomputerwiz/vintner-boot/src/internal/payload/payloadtest"
	"github.com/zcomputerwiz/vintner-boot/src/internal/status"
)

const (
	imageSize = 48 << 20
	fewBytes  = 5 << 20 // what a command may read that is to read no image
)

// bytesRead is how much this process reads during f.
func bytesRead(t *testing.T, f func()) int64 {
	t.Helper()
	count := func() int64 {
		b, err := os.ReadFile("/proc/self/io")
		if err != nil {
			t.Skip(err)
		}
		for _, l := range strings.Split(string(b), "\n") {
			if v, ok := strings.CutPrefix(l, "rchar: "); ok {
				n, err := strconv.ParseInt(v, 10, 64)
				if err != nil {
					t.Fatal(err)
				}
				return n
			}
		}
		t.Skip("no rchar")
		return 0
	}
	before := count()
	f()
	return count() - before
}

// largeImages gives the installation of nextBootEnv images of a real size, with their
// records: 7 files on UEFI and 10 on BIOS. Nothing is written, the files have holes.
func largeImages(t *testing.T, bs string) (files []string) {
	t.Helper()
	sDir := filepath.Join(bs, "vintner", "state")
	m, err := manifest.Load(sDir)
	if err != nil {
		t.Fatal(err)
	}
	h := sha256.New()
	if _, err := io.CopyN(h, zeros{}, imageSize); err != nil {
		t.Fatal(err)
	}
	sum := hex.EncodeToString(h.Sum(nil))
	uefi := func(f *manifest.UEFIFile) {
		if f != nil {
			f.SHA256, f.Size = sum, imageSize
		}
	}
	bios := func(f *manifest.BIOSFiles) {
		if f != nil {
			f.Files.Vmlinuz, f.Files.InitrdImg = sum, sum
			files = append(files, filepath.Join(bs, f.Dir, "vmlinuz"), filepath.Join(bs, f.Dir, "initrd.img"))
			if err := os.WriteFile(filepath.Join(bs, f.Dir, "slot.cfg"), nil, 0o644); err != nil {
				t.Fatal(err)
			}
		}
	}
	for i := range m.Images {
		uefi(m.Images[i].UEFI)
		bios(m.Images[i].BIOS)
		for j := range m.Images[i].Variants {
			uefi(m.Images[i].Variants[j].UEFI)
		}
	}
	for i := range m.Recovery {
		uefi(m.Recovery[i].UEFI)
		bios(m.Recovery[i].BIOS)
	}
	if err := manifest.Save(sDir, m); err != nil {
		t.Fatal(err)
	}
	ukis, _ := filepath.Glob(filepath.Join(bs, "EFI", "Linux", "*.efi"))
	files = append(files, ukis...)
	for _, f := range files {
		if err := os.WriteFile(f, nil, 0o644); err != nil {
			t.Fatal(err)
		}
		if err := os.Truncate(f, imageSize); err != nil {
			t.Fatal(err)
		}
	}
	return files
}

type zeros struct{}

func (zeros) Read(p []byte) (int, error) { clear(p); return len(p), nil }

// flip changes one byte and not the size.
func flip(t *testing.T, pattern string) {
	t.Helper()
	names, _ := filepath.Glob(pattern)
	if len(names) != 1 {
		t.Fatalf("%s: %q", pattern, names)
	}
	f, err := os.OpenFile(names[0], os.O_WRONLY, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	if _, err := f.WriteAt([]byte{1}, imageSize/2); err != nil {
		t.Fatal(err)
	}
}

// A product calls status before its logon screen, and bless runs at every start: on a
// hard disk neither has the time to read the images. status --verify does.
func TestStatusAndBlessReadNoImage(t *testing.T) {
	for _, firmware := range []string{"uefi", "bios"} {
		t.Run(firmware, func(t *testing.T) {
			bs, ev := nextBootEnv(t, firmware)
			files := largeImages(t, bs)
			root := kernelRoot(t, bs)
			get := func(args ...string) (r status.Report, n int64) {
				t.Helper()
				var out, errb bytes.Buffer
				n = bytesRead(t, func() {
					args = append([]string{"--json", "--boot-storage", bs, "--efivars", ev, "--cmdline", "/dev/null", "--root", root,
						"--payload-dir", filepath.Join(bs, "none")}, args...)
					if code := runStatus(args, &out, &errb); code != statusOK {
						t.Fatalf("exit %d: %s%s", code, out.String(), errb.String())
					}
				})
				if err := json.Unmarshal(out.Bytes(), &r); err != nil {
					t.Fatal(err)
				}
				return r, n
			}
			images := func(r status.Report) (out []string) { // findings about contents
				for _, h := range r.Health {
					if strings.Contains(h, "damaged") || strings.Contains(h, "invalid recovery") {
						out = append(out, h)
					}
				}
				return out
			}
			all := int64(len(files)) * imageSize
			if r, n := get(); n > fewBytes || r.ContentsChecked || len(images(r)) != 0 {
				t.Errorf("status read %d bytes, contents_checked %v, %q", n, r.ContentsChecked, r.Health)
			}
			if r, n := get("--verify"); n < all || !r.ContentsChecked || len(images(r)) != 0 {
				t.Errorf("status --verify read %d bytes of %d, contents_checked %v, %q", n, all, r.ContentsChecked, r.Health)
			}

			want := []string{"generation 2 is damaged: its files on boot storage are not the published ones"}
			if firmware == "uefi" {
				flip(t, filepath.Join(bs, "EFI/Linux/vintner-os-2*"))
				flip(t, filepath.Join(bs, "EFI/Linux/vintner-recovery-a*"))
				want = append(want, "invalid recovery image: hash mismatch for slot a")
			} else {
				flip(t, filepath.Join(bs, "vintner/bios/os-2/vmlinuz"))
				flip(t, filepath.Join(bs, "vintner/bios/recovery-a/initrd.img"))
				want = append(want, "invalid recovery image: file mismatch for slot a")
			}
			if r, _ := get("--verify"); !slices.Equal(images(r), want) {
				t.Errorf("damaged: %q, want %q", images(r), want)
			}
			if firmware == "uefi" { // the wrong size is seen without reading
				if err := os.Truncate(filepath.Join(bs, "EFI/Linux/vintner-recovery-b.efi"), imageSize-1); err != nil {
					t.Fatal(err)
				}
				if r, n := get(); n > fewBytes || !slices.Equal(images(r), []string{"invalid recovery image: hash mismatch for slot b"}) {
					t.Errorf("wrong size: read %d bytes, %q", n, images(r))
				}
				setLoader(t, ev, "LoaderBootCountPath", `\EFI\Linux\vintner-os-2+2-1.efi`)
			} else {
				setBooted(t, bs, "2")
			}
			if n := bytesRead(t, func() {
				blessOutput(t, []string{"--boot-storage", bs, "--efivars", ev, "--esp", t.TempDir(), "--root", root})
			}); n > fewBytes {
				t.Errorf("bless read %d bytes", n)
			}
			if g := getManifestGen(t, filepath.Join(bs, "vintner", "state"), 2); g.LastGood == nil || time.Since(must(time.Parse(time.RFC3339, *g.LastGood))) > time.Hour {
				t.Errorf("not blessed: %+v", g)
			}
		})
	}
}

// kernelRoot is a system with the kernels of the images: they too are large.
func kernelRoot(t *testing.T, bs string) string {
	t.Helper()
	root := t.TempDir()
	m, err := manifest.Load(filepath.Join(bs, "vintner", "state"))
	if err != nil {
		t.Fatal(err)
	}
	for _, img := range m.Images {
		for name, size := range map[string]int64{"boot/vmlinuz-" + img.Kernel.ABI: imageSize, "lib/modules/" + img.Kernel.ABI + "/modules.dep": 10} {
			p := filepath.Join(root, name)
			if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(p, nil, 0o644); err != nil {
				t.Fatal(err)
			}
			if err := os.Truncate(p, size); err != nil {
				t.Fatal(err)
			}
		}
	}
	return root
}

func must(t time.Time, err error) time.Time {
	if err != nil {
		panic(err)
	}
	return t
}

// Most shutdowns have nothing to update, and must not read the images and the package
// to find that out. Once a week they do.
func TestShutdownReadsNoImage(t *testing.T) {
	defer func(f func() bool, r string) { systemStopping, updateRoot = f, r }(systemStopping, updateRoot)
	systemStopping, updateRoot = func() bool { return true }, t.TempDir()
	bs, ev := nextBootEnv(t, "uefi")
	largeImages(t, bs)
	m, err := manifest.Load(filepath.Join(bs, "vintner", "state"))
	if err != nil {
		t.Fatal(err)
	}
	for i := range m.Recovery {
		m.Recovery[i].Version = "v9"
	}
	if err := manifest.Save(filepath.Join(bs, "vintner", "state"), m); err != nil {
		t.Fatal(err)
	}
	pay := payloadtest.Write(t, map[string][]byte{payload.RecoveryVer: []byte("v9\n"), payload.RecoveryInit: make([]byte, imageSize)})
	esp := t.TempDir()
	if err := os.MkdirAll(filepath.Join(esp, "EFI/vintner"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(esp, "EFI/vintner/systemd-bootx64.efi"), payloadtest.Content(payload.SystemdBoot), 0o644); err != nil {
		t.Fatal(err)
	}
	checked := filepath.Join(t.TempDir(), "vintner", "checked")
	run := func(cmd func([]string, io.Writer, io.Writer) int, want string, args ...string) int64 {
		t.Helper()
		var out, errb bytes.Buffer
		return bytesRead(t, func() {
			args = append([]string{"stage", "--at-shutdown", "--boot-storage", bs, "--efivars", ev, "--payload-dir", pay}, args...)
			if rc := cmd(args, &out, &errb); rc != 0 || !strings.HasPrefix(out.String(), "<7>") || !strings.Contains(out.String(), want) {
				t.Errorf("exit %d, %q %q", rc, out.String(), errb.String())
			}
		})
	}
	recovery := func() int64 {
		t.Helper()
		return run(runRecoveryUpdate, "the recovery images are up to date", "--checked-file", checked, "--keyboard-file", "/nonexistent")
	}
	if n := recovery(); n < 3*imageSize {
		t.Errorf("the first shutdown read %d bytes, less than both images and the package", n)
	}
	if n := recovery(); n > fewBytes {
		t.Errorf("the second shutdown read %d bytes", n)
	}
	if err := writeRecoveryChecked(checked, time.Now().Add(-recoveryCheckEvery)); err != nil {
		t.Fatal(err)
	}
	if n := recovery(); n < 3*imageSize {
		t.Errorf("after a week a shutdown read %d bytes", n)
	}
	if recoveryCheckDue(checked, time.Now()) {
		t.Error("the check is due again at once")
	}
	if n := run(runLoaderUpdate, "the boot loader is up to date", "--esp", esp, "--state-file", filepath.Join(bs, "none.json")); n > fewBytes {
		t.Errorf("loader-update read %d bytes", n)
	}
}

func TestRecoveryCheckDue(t *testing.T) {
	now := time.Date(2026, 12, 26, 12, 0, 0, 0, time.UTC)
	for _, c := range []struct {
		content string
		want    bool
	}{
		{"2026-12-26T11:00:00Z\n", false},
		{"2026-12-19T12:00:01Z\n", false},
		{"2026-12-19T12:00:00Z\n", true},
		{"2027-01-01T00:00:00Z\n", true}, // the clock was wrong
		{"", true},
		{"rubbish", true},
	} {
		f := filepath.Join(t.TempDir(), "checked")
		if err := os.WriteFile(f, []byte(c.content), 0o644); err != nil {
			t.Fatal(err)
		}
		if got := recoveryCheckDue(f, now); got != c.want {
			t.Errorf("%q: %v", c.content, got)
		}
	}
	if !recoveryCheckDue("/nonexistent", now) {
		t.Error("never checked")
	}
}

func setBooted(t *testing.T, bs, gen string) {
	t.Helper()
	p := filepath.Join(bs, "grub", "grubenv")
	env, err := grubenv.Read(p)
	if err != nil {
		t.Fatal(err)
	}
	env.Set("VINTNER_BOOTED", gen)
	if err := grubenv.Write(p, env); err != nil {
		t.Fatal(err)
	}
}
