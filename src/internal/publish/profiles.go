// SPDX-License-Identifier: GPL-2.0-or-later

package publish

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"

	"github.com/zcomputerwiz/vintner-boot/src/internal/atomicfile"
	"github.com/zcomputerwiz/vintner-boot/src/internal/bls"
	"github.com/zcomputerwiz/vintner-boot/src/internal/manifest"
	"github.com/zcomputerwiz/vintner-boot/src/internal/testpoint"
)

// The multi-profile layout of ADR-0004: one UKI per generation with a profile
// per variant, and Type #1 entries that point at it and carry the boot counter.

// LayoutProfiles is the value of Options.Layout that publishes in that layout,
// the default.
const LayoutProfiles = manifest.LayoutProfiles

// LayoutSeparate is the value of Options.Layout that keeps the original layout of
// ADR-0003, one counted UKI per generation and one more UKI per variant. The
// manifest records that layout as "" (Image.Layout), as it always has.
const LayoutSeparate = "separate"

// LayoutFile is where the product (or the installer) chooses a layout for the
// hooks and services that run `vintner publish` without a flag: one word,
// "profiles" or "separate". The --layout flag wins; without either, and with an
// empty file, the layout is "profiles".
const LayoutFile = "etc/vintner/layout"

// ValidLayout says whether s names a UEFI layout.
func ValidLayout(s string) bool { return s == LayoutProfiles || s == LayoutSeparate }

// chooseLayout returns the layout to publish in, and whether the product chose it
// (by flag or file) rather than getting the default.
func chooseLayout(flag, rootDir string) (layout string, chosen bool, err error) {
	layout = flag
	if layout == "" {
		data, err := os.ReadFile(filepath.Join(rootDir, LayoutFile))
		if err != nil && !errors.Is(err, os.ErrNotExist) {
			return "", false, fmt.Errorf("read /%s: %w", LayoutFile, err)
		}
		layout = strings.TrimSpace(string(data))
	}
	if layout == "" {
		return LayoutProfiles, false, nil
	}
	if !ValidLayout(layout) {
		return "", false, fmt.Errorf("unknown layout %q (%q or %q)", layout, LayoutProfiles, LayoutSeparate)
	}
	return layout, true, nil
}

// minProfilesSystemd is the first systemd (ukify and the stub) with profiles.
const minProfilesSystemd = 257

// UKIProfile is a profile of a multi-profile UKI: a variant that overrides only
// the command line. Profile n (from 1) is the n-th in UKIRequest.Profiles;
// profile 0 is the ordinary boot.
type UKIProfile struct {
	ID      string
	Title   string
	Cmdline string
}

// ProfileBuilder is implemented by a UKIBuilder that can build multi-profile
// UKIs. SupportsProfiles returns an error saying why it cannot (a ukify older
// than systemd 257); the publisher then keeps the original layout.
type ProfileBuilder interface {
	SupportsProfiles(ctx context.Context) error
}

func findUkify() (string, error) {
	for _, p := range []string{"/usr/bin/ukify", "/usr/lib/systemd/ukify"} {
		if _, err := os.Stat(p); err == nil {
			return p, nil
		}
	}
	p, err := exec.LookPath("ukify")
	if err != nil {
		return "", errors.New("ukify not found")
	}
	return p, nil
}

// systemdMajor reads the major version from the output of "ukify --version",
// "ukify 257 (257.13-1~deb13u1)" (older ones say "systemd").
func systemdMajor(out string) (int, error) {
	f := strings.Fields(out)
	if len(f) < 2 || (f[0] != "ukify" && f[0] != "systemd") {
		return 0, fmt.Errorf("unexpected ukify --version output %q", strings.TrimSpace(out))
	}
	n, err := strconv.Atoi(f[1])
	if err != nil {
		return 0, fmt.Errorf("unexpected ukify --version output %q", strings.TrimSpace(out))
	}
	return n, nil
}

// SupportsProfiles checks that ukify is systemd 257 or newer.
func (RealUKIBuilder) SupportsProfiles(ctx context.Context) error {
	path, err := findUkify()
	if err != nil {
		return err
	}
	out, err := exec.CommandContext(ctx, path, "--version").Output()
	if err != nil {
		return fmt.Errorf("ukify --version: %w", err)
	}
	n, err := systemdMajor(string(out))
	if err != nil {
		return err
	}
	if n < minProfilesSystemd {
		return fmt.Errorf("ukify is systemd %d, multi-profile UKIs need %d", n, minProfilesSystemd)
	}
	return nil
}

// buildProfiles runs ukify once per profile (a UKI of the profile's .profile and
// .cmdline sections only) and returns the files to join into the main UKI with
// --join-profile, in profile order. dir must exist and is the caller's to remove.
func buildProfiles(ctx context.Context, ukifyPath, dir string, profiles []UKIProfile) ([]string, error) {
	var files []string
	for i, p := range profiles {
		meta := filepath.Join(dir, fmt.Sprintf("profile-%d", i+1))
		if err := os.WriteFile(meta, []byte("ID="+p.ID+"\nTITLE="+p.Title+"\n"), 0o644); err != nil {
			return nil, err
		}
		out := filepath.Join(dir, fmt.Sprintf("profile-%d.efi", i+1))
		cmd := exec.CommandContext(ctx, ukifyPath, "build", "--cmdline="+p.Cmdline, "--profile=@"+meta, "--output="+out)
		var errBuf bytes.Buffer
		cmd.Stderr = &errBuf
		if err := cmd.Run(); err != nil {
			return nil, fmt.Errorf("ukify build of profile %s failed: %w: %s", p.ID, err, errBuf.String())
		}
		files = append(files, out)
	}
	return files, nil
}

// entryConf is the text of a Type #1 entry for generation g: the menu title,
// the sort key and version that order it like a UKI of ADR-0003, and the UKI it
// starts. options selects a profile ("@<n>") and is empty for the ordinary boot.
func entryConf(title, version, efi, options string) string {
	s := fmt.Sprintf("title %s\nsort-key vintner-os\nversion %s\nefi %s\n", title, version, efi)
	if options != "" {
		s += "options " + options + "\n"
	}
	return s
}

func textSHA256(s string) string {
	h := sha256.Sum256([]byte(s))
	return hex.EncodeToString(h[:])
}

// profileEFIPath is the UKI of a generation in layout "profiles", as a Type #1
// entry's efi line names it.
func profileEFIPath(g int) string {
	return fmt.Sprintf("/EFI/vintner/vintner-os-%d.efi", g)
}

// imageUKIFile is the path of the UKI of img on boot storage, with its counter
// if it has one (layout "").
func imageUKIFile(bootStorageDir string, img *manifest.Image) (string, error) {
	if img.Layout == manifest.LayoutProfiles {
		p := filepath.Join(bootStorageDir, "EFI", "vintner", fmt.Sprintf("vintner-os-%d.efi", img.Generation))
		_, err := os.Stat(p)
		return p, err
	}
	efiDir := filepath.Join(bootStorageDir, "EFI", "Linux")
	f, err := bls.Find(efiDir, fmt.Sprintf("vintner-os-%d", img.Generation))
	if err != nil {
		return "", err
	}
	return filepath.Join(efiDir, f), nil
}

// profileEntry is one Type #1 entry to write: its file name and content.
type profileEntry struct {
	name string
	text string
}

// publishProfileFiles puts a generation's files in place, in an order that is
// safe to interrupt: the multi-profile UKI, then the variants' entries, then the
// ordinary entry with the counter. Until that last entry exists the image does
// not (it has no entry to boot, and reconciliation removes the rest), so a power
// cut at any point leaves either nothing the loader can list or the whole image.
func publishProfileFiles(bootStorageDir, stagedUKI string, g int, variantEntries []profileEntry, ordinary profileEntry) error {
	profDir := filepath.Join(bootStorageDir, "EFI", "vintner")
	entDir := filepath.Join(bootStorageDir, "loader", "entries")
	for _, d := range []string{profDir, entDir} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			return fmt.Errorf("create %s: %w", d, err)
		}
	}
	if err := bls.RenameSync(stagedUKI, filepath.Join(profDir, fmt.Sprintf("vintner-os-%d.efi", g))); err != nil {
		return fmt.Errorf("publish rename UKI: %w", err)
	}
	testpoint.Hit("profiles-uki-renamed")
	for _, e := range variantEntries {
		if err := atomicfile.Write(filepath.Join(entDir, e.name), []byte(e.text), 0o644); err != nil {
			return fmt.Errorf("publish entry %s: %w", e.name, err)
		}
	}
	testpoint.Hit("profiles-variants-written")
	// The counted entry is the commit: until it exists the generation is not bootable.
	if err := atomicfile.Write(filepath.Join(entDir, ordinary.name), []byte(ordinary.text), 0o644); err != nil {
		return fmt.Errorf("publish entry %s: %w", ordinary.name, err)
	}
	return nil
}
