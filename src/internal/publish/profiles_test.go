// SPDX-License-Identifier: GPL-2.0-or-later

package publish

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/zcomputerwiz/vintner-boot/src/internal/manifest"
	"github.com/zcomputerwiz/vintner-boot/src/internal/state"
	"github.com/zcomputerwiz/vintner-boot/src/internal/uki"
)

// profileBuilder is mockUKIBuilder that also builds multi-profile UKIs the way
// ukify 257 lays them out: the shared sections, then a .profile for the ordinary
// boot, then a .profile and .cmdline for each variant.
type profileBuilder struct {
	unsupported error
}

func (profileBuilder) Build(ctx context.Context, req UKIRequest) error {
	osrel, _ := os.ReadFile(req.OSReleasePath)
	initrd, _ := os.ReadFile(req.InitrdPath)
	s := []testSection{{".osrel", osrel}, {".cmdline", []byte(req.Cmdline)}, {".uname", []byte(req.Uname)}, {".initrd", initrd}}
	if len(req.Profiles) > 0 {
		s = append(s, testSection{".profile", []byte("ID=main\n")})
		for _, p := range req.Profiles {
			s = append(s, testSection{".profile", []byte("ID=" + p.ID + "\nTITLE=" + p.Title + "\n")}, testSection{".cmdline", []byte(p.Cmdline)})
		}
	}
	return writeTestPESections(req.OutputPath, s)
}

func (b profileBuilder) SupportsProfiles(ctx context.Context) error { return b.unsupported }

func profileOpts(rootDir, bs string, m *manifest.Manifest, abi string, b UKIBuilder, stderr *bytes.Buffer) Options {
	o := variantOpts(rootDir, bs, m, abi, 100<<20, stderr)
	o.UKIBuilder = b
	o.Layout = LayoutProfiles
	return o
}

func TestPublishProfilesLayout(t *testing.T) {
	for _, fw := range []string{"uefi", "both"} {
		t.Run(fw, func(t *testing.T) {
			rootDir, bs, m := setupTestEnv(t, fw)
			setupKernelFiles(t, rootDir, "abi-2")
			writeVariant(t, rootDir, "safe", "title=Safe Mode\ntokens=wexmode=safe nomodeset\n")
			writeVariant(t, rootDir, "netw", "title=Safe Mode with Networking\ntokens=wexmode=safenet\n")

			var stderr bytes.Buffer
			if _, err := Publish(context.Background(), profileOpts(rootDir, bs, m, "abi-2", profileBuilder{}, &stderr)); err != nil {
				t.Fatal(err)
			}
			if stderr.Len() != 0 {
				t.Errorf("stderr: %s", stderr.String())
			}
			mf, err := manifest.Load(filepath.Join(bs, "vintner", "state"))
			if err != nil {
				t.Fatal(err)
			}
			img := mf.Images[len(mf.Images)-1]
			if img.Layout != LayoutProfiles || img.State != "TRYING" || len(img.Variants) != 2 || img.UEFI.ConfSHA256 == "" {
				t.Fatalf("image: %+v", img)
			}
			for i, v := range img.Variants {
				if v.Profile != i+1 || v.UEFI != nil || v.ConfSHA256 == "" {
					t.Errorf("variant %s: %+v", v.ID, v)
				}
			}

			// One UKI with the variants as profiles, and none of the original layout's files.
			ukiPath := filepath.Join(bs, "EFI", "vintner", "vintner-os-2.efi")
			info, err := uki.Read(ukiPath)
			if err != nil {
				t.Fatal(err)
			}
			if len(info.Profiles) != 3 || string(info.Cmdline) != img.Cmdline {
				t.Fatalf("profiles %d, cmdline %q", len(info.Profiles), info.Cmdline)
			}
			for i, v := range img.Variants {
				if string(info.Profiles[i+1].Cmdline) != v.Cmdline {
					t.Errorf("profile %d cmdline %q, want %q", i+1, info.Profiles[i+1].Cmdline, v.Cmdline)
				}
			}
			des, _ := os.ReadDir(filepath.Join(bs, "EFI", "Linux"))
			for _, de := range des {
				if strings.HasPrefix(de.Name(), "vintner-os-2") || strings.HasPrefix(de.Name(), "vintner_variant-os-2") {
					t.Errorf("%s is in /EFI/Linux", de.Name())
				}
			}

			// The entries: the counted one points at the UKI, the variants' at their profile.
			entDir := filepath.Join(bs, "loader", "entries")
			ord, err := os.ReadFile(filepath.Join(entDir, "vintner-os-2+3-0.conf"))
			if err != nil {
				t.Fatal(err)
			}
			if got := string(ord); !strings.Contains(got, "sort-key vintner-os\nversion 2\nefi /EFI/vintner/vintner-os-2.efi\n") || strings.Contains(got, "options") {
				t.Errorf("ordinary entry:\n%s", got)
			}
			for i, id := range []string{"netw", "safe"} {
				data, err := os.ReadFile(filepath.Join(entDir, "vintner_variant-os-2-"+id+".conf"))
				if err != nil {
					t.Fatal(err)
				}
				want := fmt.Sprintf("version 2~%s\nefi /EFI/vintner/vintner-os-2.efi\noptions @%d\n", id, i+1)
				if !strings.Contains(string(data), want) || !strings.Contains(string(data), "title ") || !strings.Contains(string(data), ": "+img.Variants[i].Title+"\n") {
					t.Errorf("variant %s entry:\n%s", id, data)
				}
			}

			// What was written is what the manifest records: reconcile finds the image in place.
			v, err := state.Scan(bs)
			if err != nil {
				t.Fatal(err)
			}
			if !v.FilesVerify(img, true, fw == "both") {
				t.Errorf("the published files do not verify against the record")
			}

			// A second publish with nothing changed does nothing.
			res, err := Publish(context.Background(), profileOpts(rootDir, bs, m, "abi-2", profileBuilder{}, &bytes.Buffer{}))
			if err != nil || !res.Unchanged {
				t.Errorf("second publish: %+v, %v", res, err)
			}
		})
	}
}

// With no variants the layout still has one UKI and a counted entry.
func TestPublishProfilesLayoutWithoutVariants(t *testing.T) {
	rootDir, bs, m := setupTestEnv(t, "uefi")
	setupKernelFiles(t, rootDir, "abi-2")
	if _, err := Publish(context.Background(), profileOpts(rootDir, bs, m, "abi-2", profileBuilder{}, &bytes.Buffer{})); err != nil {
		t.Fatal(err)
	}
	for _, f := range []string{"EFI/vintner/vintner-os-2.efi", "loader/entries/vintner-os-2+3-0.conf"} {
		if _, err := os.Stat(filepath.Join(bs, f)); err != nil {
			t.Error(err)
		}
	}
}

// Below systemd 257, or with a builder that cannot, the publisher says so and
// publishes the original layout (ADR-0004).
func TestPublishProfilesFallsBack(t *testing.T) {
	for name, b := range map[string]UKIBuilder{
		"old ukify":          profileBuilder{unsupported: errors.New("ukify is systemd 256, multi-profile UKIs need 257")},
		"no profile support": mockUKIBuilder{},
	} {
		t.Run(name, func(t *testing.T) {
			rootDir, bs, m := setupTestEnv(t, "uefi")
			setupKernelFiles(t, rootDir, "abi-2")
			writeVariant(t, rootDir, "safe", "title=Safe Mode\ntokens=wexmode=safe\n")
			var stderr bytes.Buffer
			if _, err := Publish(context.Background(), profileOpts(rootDir, bs, m, "abi-2", b, &stderr)); err != nil {
				t.Fatal(err)
			}
			if !strings.Contains(stderr.String(), "publishing one UKI per variant") {
				t.Errorf("no message: %q", stderr.String())
			}
			mf, _ := manifest.Load(filepath.Join(bs, "vintner", "state"))
			if img := mf.Images[len(mf.Images)-1]; img.Layout != "" || img.Variants[0].UEFI == nil {
				t.Errorf("not the original layout: %+v", img)
			}
			for _, f := range []string{"EFI/Linux/vintner-os-2+3-0.efi", "EFI/Linux/vintner_variant-os-2-safe.efi"} {
				if _, err := os.Stat(filepath.Join(bs, f)); err != nil {
					t.Error(err)
				}
			}
			if _, err := os.Stat(filepath.Join(bs, "EFI", "vintner")); !os.IsNotExist(err) {
				t.Errorf("/EFI/vintner exists: %v", err)
			}
		})
	}
}

// Changing the layout is a change: the same kernel is published again, in the new layout.
func TestPublishLayoutChangeMakesANewGeneration(t *testing.T) {
	rootDir, bs, m := setupTestEnv(t, "uefi")
	setupKernelFiles(t, rootDir, "abi-2")
	o := profileOpts(rootDir, bs, m, "abi-2", profileBuilder{}, &bytes.Buffer{})
	o.Layout = LayoutSeparate
	if _, err := Publish(context.Background(), o); err != nil {
		t.Fatal(err)
	}
	res, err := Publish(context.Background(), profileOpts(rootDir, bs, m, "abi-2", profileBuilder{}, &bytes.Buffer{}))
	if err != nil || res.Unchanged || res.Generation != 3 {
		t.Fatalf("%+v, %v", res, err)
	}
}

// The default is not a change: a machine whose newest image is in the original
// layout gets no new generation from an upgrade of vintner alone, and moves to the
// profiles layout with the next kernel.
func TestPublishDefaultLayoutKeepsAnUnchangedImage(t *testing.T) {
	rootDir, bs, m := setupTestEnv(t, "uefi")
	setupKernelFiles(t, rootDir, "abi-2")
	publish := func(abi, layout string) *Result {
		t.Helper()
		o := profileOpts(rootDir, bs, m, abi, profileBuilder{}, &bytes.Buffer{})
		o.Layout = layout
		res, err := Publish(context.Background(), o)
		if err != nil {
			t.Fatal(err)
		}
		return res
	}
	publish("abi-2", LayoutSeparate)
	if res := publish("abi-2", ""); !res.Unchanged || res.Generation != 2 {
		t.Fatalf("the default layout alone published: %+v", res)
	}
	setupKernelFiles(t, rootDir, "abi-3")
	if res := publish("abi-3", ""); res.Unchanged || res.Generation != 3 {
		t.Fatalf("a new kernel: %+v", res)
	}
	mf, err := manifest.Load(filepath.Join(bs, "vintner", "state"))
	if err != nil {
		t.Fatal(err)
	}
	for _, img := range mf.Images {
		if want := map[int]string{2: "", 3: LayoutProfiles}[img.Generation]; img.Generation > 1 && img.Layout != want {
			t.Errorf("generation %d: layout %q, want %q", img.Generation, img.Layout, want)
		}
	}
}

func TestPublishUnknownLayout(t *testing.T) {
	rootDir, bs, m := setupTestEnv(t, "uefi")
	setupKernelFiles(t, rootDir, "abi-2")
	o := profileOpts(rootDir, bs, m, "abi-2", profileBuilder{}, &bytes.Buffer{})
	o.Layout = "other"
	if _, err := Publish(context.Background(), o); err == nil || !strings.Contains(err.Error(), "unknown layout") {
		t.Errorf("err = %v", err)
	}
}

// The hooks run vintner publish without a flag: the layout is profiles unless
// /etc/vintner/layout says separate, the flag wins, and anything else is refused
// rather than guessed at.
func TestPublishLayoutFile(t *testing.T) {
	for _, tt := range []struct {
		file, flag string
		profiles   bool
		wantErr    bool
	}{
		{"", "", true, false},
		{"\n", "", true, false},
		{"profiles\n", "", true, false},
		{"separate\n", "", false, false},
		{"separate\n", "profiles", true, false},
		{"profiles\n", "separate", false, false},
		{"profiles\n", "other", false, true},
		{"other\n", "", false, true},
	} {
		rootDir, bs, m := setupTestEnv(t, "uefi")
		setupKernelFiles(t, rootDir, "abi-2")
		if tt.file != "" {
			if err := os.MkdirAll(filepath.Join(rootDir, "etc", "vintner"), 0o755); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(rootDir, LayoutFile), []byte(tt.file), 0o644); err != nil {
				t.Fatal(err)
			}
		}
		o := profileOpts(rootDir, bs, m, "abi-2", profileBuilder{}, &bytes.Buffer{})
		o.Layout = tt.flag
		_, err := Publish(context.Background(), o)
		if (err != nil) != tt.wantErr {
			t.Errorf("%+v: err = %v", tt, err)
			continue
		}
		if err == nil {
			_, statErr := os.Stat(filepath.Join(bs, "EFI", "vintner", "vintner-os-2.efi"))
			if (statErr == nil) != tt.profiles {
				t.Errorf("%+v: profiles layout = %v", tt, statErr == nil)
			}
		}
	}
}

func TestSystemdMajor(t *testing.T) {
	for in, want := range map[string]int{"ukify 257 (257.13-1~deb13u1)\n": 257, "systemd 257 (257.13)": 257, "systemd 256 (256.7)": 256} {
		if got, err := systemdMajor(in); err != nil || got != want {
			t.Errorf("%q: %d, %v", in, got, err)
		}
	}
	for _, in := range []string{"", "ukify", "other 1.0", "systemd x"} {
		if _, err := systemdMajor(in); err == nil {
			t.Errorf("%q accepted", in)
		}
	}
}

// With a real ukify (systemd 257 or newer) and its stub, the profiles come out as
// profiles 1 to n in the order given, with their own command lines, and profile 0
// keeps the ordinary one. Skipped where those are not installed.
func TestRealUKIBuilderProfiles(t *testing.T) {
	b := RealUKIBuilder{}
	if err := b.SupportsProfiles(context.Background()); err != nil {
		t.Skipf("no ukify with profiles: %v", err)
	}
	stub := "/usr/lib/systemd/boot/efi/linuxx64.efi.stub"
	if _, err := os.Stat(stub); err != nil {
		t.Skip("no stub")
	}
	dir := t.TempDir()
	for f, data := range map[string]string{"kernel": "not a kernel", "initrd": "x", "osrel": "ID=debian\nIMAGE_ID=vintner-os\nIMAGE_VERSION=7\nPRETTY_NAME=\"T\"\n"} {
		if err := os.WriteFile(filepath.Join(dir, f), []byte(data), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	out := filepath.Join(dir, "uki.efi")
	err := b.Build(context.Background(), UKIRequest{
		LinuxPath: filepath.Join(dir, "kernel"), InitrdPath: filepath.Join(dir, "initrd"), StubPath: stub,
		OSReleasePath: filepath.Join(dir, "osrel"), Cmdline: "base ro", Uname: "6.1", OutputPath: out,
		Profiles: []UKIProfile{{ID: "safe", Title: "Safe Mode", Cmdline: "base ro safe=1"}, {ID: "video", Title: "Basic video", Cmdline: "base ro nomodeset"}},
	})
	if err != nil {
		t.Fatal(err)
	}
	info, err := uki.Read(out)
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	for _, p := range info.Profiles {
		got = append(got, string(p.Cmdline))
	}
	want := []string{"base ro", "base ro safe=1", "base ro nomodeset"}
	if strings.Join(got, "|") != strings.Join(want, "|") {
		t.Errorf("profile command lines = %q, want %q", got, want)
	}
	if left, _ := filepath.Glob(filepath.Join(dir, "profiles-*")); len(left) != 0 {
		t.Errorf("temporary profile files left: %v", left)
	}
}
