// SPDX-License-Identifier: GPL-2.0-or-later

// Package state reconciles the manifest with boot storage and selects images
// for garbage collection (schema/state-machine.md).
package state

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"

	"github.com/zcomputerwiz/vintner-boot/src/internal/bls"
	"github.com/zcomputerwiz/vintner-boot/src/internal/efivar"
	"github.com/zcomputerwiz/vintner-boot/src/internal/grubenv"
	"github.com/zcomputerwiz/vintner-boot/src/internal/manifest"
	"github.com/zcomputerwiz/vintner-boot/src/internal/nextboot"
	"github.com/zcomputerwiz/vintner-boot/src/internal/secureboot"
)

// View describes what is on boot storage.
type View struct {
	// UEFIFiles maps a file name in /EFI/Linux/ to its SHA-256.
	UEFIFiles map[string]string
	// ProfileUKIs maps a file name in /EFI/vintner/ (the multi-profile UKIs of
	// layout "profiles", ADR-0004) to its SHA-256.
	ProfileUKIs map[string]string
	// EntryFiles maps a file name in /loader/entries/ to its SHA-256: the Type #1
	// entries of layout "profiles". LoaderEntries lists the same names.
	EntryFiles map[string]string
	// BIOSDirs maps a slot directory name in /vintner/bios/ (os-<gen>) to its
	// files' SHA-256 by file name.
	BIOSDirs map[string]map[string]string
	// GrubEnv holds the grubenv variables; nil if /grub/grubenv is missing or
	// unreadable, with the reason in GrubEnvErr.
	GrubEnv    *grubenv.Env
	GrubEnvErr error
	// Staging lists the names in /vintner/staging/, files and directories.
	Staging []string
	// LoaderEntries lists file names in /loader/entries/.
	LoaderEntries []string
	// SideLoaded lists paths of side-loaded files in /loader/addons/,
	// /loader/credentials/ or *.extra.d directories.
	SideLoaded []string
	// Quick says that this is a ScanQuick: the hashes of the images are the recorded
	// ones and not those of the contents.
	Quick bool
}

// Scan builds a View from a mounted boot storage directory.
// A missing directory is an empty set, not an error.
func Scan(bootStorage string) (*View, error) { return scan(bootStorage, fileSHA256) }

// Unread is the hash a ScanQuick gives a file that it did not read and that has no
// record, or not the recorded size. It matches no record.
const Unread = "unread"

// smallFile is the size up to which ScanQuick reads a file all the same: the boot
// entries and slot.cfg.
const smallFile = 64 << 10

// ScanQuick is a Scan that does not read the images, which are hundreds of megabytes:
// a program that runs at every start must not take that time on a hard disk. A file
// with the recorded size gets the recorded hash. The manifest has no sizes for the
// files of a BIOS slot, so of those only the presence is checked. The files of STAGED
// images are read: whether such an image is complete depends on their contents
// (Reconcile, rules 1 and 6), and for no other image does Reconcile use a hash.
func ScanQuick(bootStorage string, m *manifest.Manifest) (*View, error) {
	files := recordedFiles(m)
	v, err := scan(bootStorage, func(path string) (string, error) {
		info, err := os.Stat(path)
		if err != nil {
			return "", err
		}
		rel, err := filepath.Rel(bootStorage, path)
		if err != nil {
			return "", err
		}
		dir, name := filepath.Split(rel)
		if e, ok := bls.Parse(name); ok {
			name = e.Stem // without the counter
		}
		r, ok := files[filepath.ToSlash(dir)+name]
		switch {
		case info.Size() <= smallFile || r.read:
			return fileSHA256(path)
		case !ok || (r.size != 0 && r.size != info.Size()):
			return Unread, nil
		}
		return r.sha, nil
	})
	if err != nil {
		return nil, err
	}
	v.Quick = true
	return v, nil
}

// recordedFile is what the manifest says of a file.
type recordedFile struct {
	sha  string
	size int64 // 0: not recorded
	read bool  // the contents matter
}

// recordedFiles maps the images' files, below boot storage and for a UKI without
// counter and suffix, to their records.
func recordedFiles(m *manifest.Manifest) map[string]recordedFile {
	files := map[string]recordedFile{}
	uefi := func(dir, stem string, f *manifest.UEFIFile, read bool) {
		if f != nil {
			files[dir+stem] = recordedFile{f.SHA256, int64(f.Size), read}
		}
	}
	bios := func(dir string, f *manifest.BIOSFiles, read bool) {
		if f != nil {
			files["vintner/bios/"+dir+"/vmlinuz"] = recordedFile{sha: f.Files.Vmlinuz, read: read}
			files["vintner/bios/"+dir+"/initrd.img"] = recordedFile{sha: f.Files.InitrdImg, read: read}
		}
	}
	for _, img := range m.Images {
		staged, stem, dir := img.State == "STAGED", "vintner-os-"+strconv.Itoa(img.Generation), "EFI/Linux/"
		if img.Layout == manifest.LayoutProfiles {
			dir = "EFI/vintner/"
		}
		uefi(dir, stem, img.UEFI, staged)
		for _, vr := range img.Variants {
			uefi("EFI/Linux/", bls.VariantStem(img.Generation, vr.ID), vr.UEFI, staged)
		}
		bios("os-"+strconv.Itoa(img.Generation), img.BIOS, staged)
	}
	for _, rec := range m.Recovery {
		uefi("EFI/Linux/", "vintner-recovery-"+rec.Slot, rec.UEFI, false)
		bios("recovery-"+rec.Slot, rec.BIOS, false)
	}
	return files
}

func scan(bootStorage string, sum func(path string) (string, error)) (*View, error) {
	v := &View{UEFIFiles: map[string]string{}, ProfileUKIs: map[string]string{}, EntryFiles: map[string]string{},
		BIOSDirs: map[string]map[string]string{}}

	efiDir := filepath.Join(bootStorage, "EFI", "Linux")
	entries, err := readDir(efiDir)
	if err != nil {
		return nil, err
	}
	for _, e := range entries {
		if !e.IsDir() {
			if v.UEFIFiles[e.Name()], err = sum(filepath.Join(efiDir, e.Name())); err != nil {
				return nil, err
			}
		}
	}

	profDir := filepath.Join(bootStorage, "EFI", "vintner")
	if entries, err = readDir(profDir); err != nil {
		return nil, err
	}
	for _, e := range entries {
		if !e.IsDir() {
			if v.ProfileUKIs[e.Name()], err = sum(filepath.Join(profDir, e.Name())); err != nil {
				return nil, err
			}
		}
	}

	entriesDir := filepath.Join(bootStorage, "loader", "entries")
	entries, err = readDir(entriesDir)
	if err != nil {
		return nil, err
	}
	for _, e := range entries {
		if !e.IsDir() {
			v.LoaderEntries = append(v.LoaderEntries, e.Name())
			if v.EntryFiles[e.Name()], err = sum(filepath.Join(entriesDir, e.Name())); err != nil {
				return nil, err
			}
		}
	}

	if v.SideLoaded, err = SideLoaded(bootStorage); err != nil {
		return nil, err
	}

	biosDir := filepath.Join(bootStorage, "vintner", "bios")
	if entries, err = readDir(biosDir); err != nil {
		return nil, err
	}
	for _, e := range entries {
		if !e.IsDir() {
			continue
		}
		slot := filepath.Join(biosDir, e.Name())
		files, err := readDir(slot)
		if err != nil {
			return nil, err
		}
		v.BIOSDirs[e.Name()] = map[string]string{}
		for _, f := range files {
			if !f.IsDir() {
				if v.BIOSDirs[e.Name()][f.Name()], err = sum(filepath.Join(slot, f.Name())); err != nil {
					return nil, err
				}
			}
		}
	}

	v.GrubEnv, v.GrubEnvErr = grubenv.Read(filepath.Join(bootStorage, "grub", "grubenv"))

	if entries, err = readDir(filepath.Join(bootStorage, "vintner", "staging")); err != nil {
		return nil, err
	}
	for _, e := range entries {
		v.Staging = append(v.Staging, e.Name())
	}

	sort.Strings(v.LoaderEntries)
	sort.Strings(v.SideLoaded)

	return v, nil
}

func readDir(dir string) ([]os.DirEntry, error) {
	entries, err := os.ReadDir(dir)
	if os.IsNotExist(err) {
		return nil, nil
	}
	return entries, err
}

func fileSHA256(path string) (string, error) {
	f, err := os.Open(path)
	if err != nil {
		return "", err
	}
	defer f.Close()
	h := sha256.New()
	if _, err := io.Copy(h, f); err != nil {
		return "", err
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}

// StagingNames are the staging names of generation g: the UKI and the BIOS
// slot directory, as named in schema/state-machine.md.
func StagingNames(g int) []string {
	return []string{fmt.Sprintf("vintner-os-%d.efi", g), fmt.Sprintf("os-%d", g)}
}

// Action is a boot-storage change Reconcile asks for: removing a staging file
// or directory (rule 2), or finishing the BIOS arming of an image whose files
// are in place (rule 1b).
type Action struct {
	Type       string // "remove_staging", "remove_efi", "remove_profile_uki", "remove_entry" or "arm_bios"
	Name       string // remove_staging: name in /vintner/staging/; remove_efi: name in /EFI/Linux/; remove_profile_uki: in /EFI/vintner/; remove_entry: in /loader/entries/
	Generation int    // arm_bios: the generation to arm
	Tries      int    // arm_bios: counter length, the manifest's tries
}

// String renders a as "<type> <target>", the form the ACTION: lines use.
func (a Action) String() string {
	if a.Type == "arm_bios" {
		return fmt.Sprintf("%s generation %d", a.Type, a.Generation)
	}
	return a.Type + " " + a.Name
}

// Apply carries out a. Arming writes VINTNER_T_<g> and prepends g to
// VINTNER_ORDER in one grubenv write, as the publisher's step 11 does.
func Apply(bootStorage string, a Action) error {
	switch a.Type {
	case "remove_staging":
		return os.RemoveAll(filepath.Join(bootStorage, "vintner", "staging", a.Name))
	case "remove_efi":
		// A variant's UKI that outlived its image: published before the ordinary
		// UKI, so a power cut between the two leaves it alone (WO-0010 4.3).
		return os.Remove(filepath.Join(bootStorage, "EFI", "Linux", a.Name))
	case "remove_profile_uki":
		return os.Remove(filepath.Join(bootStorage, "EFI", "vintner", a.Name))
	case "remove_entry":
		return os.Remove(filepath.Join(bootStorage, "loader", "entries", a.Name))
	case "arm_bios":
		path := filepath.Join(bootStorage, "grub", "grubenv")
		env, err := grubenv.Read(path)
		if err != nil {
			return fmt.Errorf("arm generation %d: %w", a.Generation, err)
		}
		g := strconv.Itoa(a.Generation)
		env.Set("VINTNER_T_"+g, strings.Repeat("x", a.Tries))
		order, _ := env.Get("VINTNER_ORDER")
		env.Set("VINTNER_ORDER", strings.TrimSpace(g+" "+order))
		return grubenv.Write(path, env)
	}
	return fmt.Errorf("unknown action %q", a.Type)
}

// uefiFile returns the file in /EFI/Linux/ for stem, with any counter.
func (v *View) uefiFile(stem string) (bls.Entry, string, bool) {
	for f := range v.UEFIFiles {
		if e, ok := bls.Parse(f); ok && e.Stem == stem {
			return e, f, true
		}
	}
	return bls.Entry{}, "", false
}

// Counted returns the counted entries of ordinary generation g on boot storage:
// its UKI in /EFI/Linux (original layout) and its Type #1 entry in
// /loader/entries (layout "profiles"), whichever there are.
func (v *View) Counted(g int) []bls.Entry {
	stem := "vintner-os-" + strconv.Itoa(g)
	var out []bls.Entry
	for _, f := range sortedKeys(v.UEFIFiles) {
		if e, ok := bls.Parse(f); ok && e.Counted && e.Stem == stem {
			out = append(out, e)
		}
	}
	for _, f := range sortedKeys(v.EntryFiles) {
		if e, ok := bls.ParseConf(f); ok && e.Counted && e.Stem == stem {
			out = append(out, e)
		}
	}
	return out
}

// confFile returns the Type #1 entry in /loader/entries/ for stem, with any counter.
func (v *View) confFile(stem string) (bls.Entry, string, bool) {
	for f := range v.EntryFiles {
		if e, ok := bls.ParseConf(f); ok && e.Stem == stem {
			return e, f, true
		}
	}
	return bls.Entry{}, "", false
}

// profilesPlace reports, for an image of layout "profiles", whether its
// multi-profile UKI and its entry (the counted one, and one per variant) are
// present (any: the image's entry; all: every file) and whether all
// of them match their records.
func (v *View) profilesPlace(img manifest.Image) (any, all, verify bool) {
	stem := "vintner-os-" + strconv.Itoa(img.Generation)
	all, verify = true, img.UEFI != nil
	sha, ukiOK := v.ProfileUKIs[stem+".efi"]
	_, cf, confOK := v.confFile(stem)
	// The counted entry is what makes the image exist, as the counted UKI does in
	// the original layout: the publisher writes it last, so a UKI or variant
	// entries without it are the leftovers of a publish that stopped (rule 2).
	any = confOK
	all = ukiOK && confOK
	verify = verify && ukiOK && confOK && sha == img.UEFI.SHA256 && v.EntryFiles[cf] == img.UEFI.ConfSHA256
	for _, vr := range img.Variants {
		_, f, ok := v.confFile(bls.VariantStem(img.Generation, vr.ID))
		all = all && ok
		verify = verify && ok && v.EntryFiles[f] == vr.ConfSHA256
	}
	return any, all, verify
}

// inPlace reports whether any and all of img's final files are present, and
// whether all of them verify. For BIOS, verifying also needs the generation in
// VINTNER_ORDER and a counter set, as the STAGED to TRYING transition writes.
func (v *View) inPlace(img manifest.Image, uefi, bios bool) (anyPresent, allPresent, verifies, filesVerify bool) {
	allPresent, verifies = true, true
	if uefi && img.Layout == manifest.LayoutProfiles {
		a, all, ok := v.profilesPlace(img)
		anyPresent = anyPresent || a
		allPresent = allPresent && all
		verifies = verifies && ok
	} else if uefi {
		_, f, ok := v.uefiFile("vintner-os-" + strconv.Itoa(img.Generation))
		anyPresent = anyPresent || ok
		allPresent = allPresent && ok
		verifies = verifies && ok && img.UEFI != nil && v.UEFIFiles[f] == img.UEFI.SHA256
		varsPresent, varsVerify := v.variantFiles(img)
		allPresent = allPresent && varsPresent
		verifies = verifies && varsVerify
	}
	if bios {
		files, ok := v.BIOSDirs["os-"+strconv.Itoa(img.Generation)]
		anyPresent = anyPresent || ok
		allPresent = allPresent && ok
		biosFiles := ok && img.BIOS != nil &&
			files["vmlinuz"] == img.BIOS.Files.Vmlinuz &&
			files["initrd.img"] == img.BIOS.Files.InitrdImg &&
			files["slot.cfg"] == img.BIOS.Files.SlotCfg
		filesVerify = biosFiles
		verifies = verifies && biosFiles &&
			v.inOrder(img.Generation) && v.counter(img.Generation) != ""
	}
	return anyPresent, allPresent, verifies, filesVerify
}

// uefiVerifies reports whether img's UKI is in place and matches its record;
// true when the manifest has no UEFI side.
func (v *View) uefiVerifies(img manifest.Image, uefi bool) bool {
	if !uefi {
		return true
	}
	if img.Layout == manifest.LayoutProfiles {
		_, _, ok := v.profilesPlace(img)
		return ok
	}
	_, f, ok := v.uefiFile("vintner-os-" + strconv.Itoa(img.Generation))
	_, varsVerify := v.variantFiles(img)
	return ok && img.UEFI != nil && v.UEFIFiles[f] == img.UEFI.SHA256 && varsVerify
}

// variantFiles reports whether all of img's variant UKIs are on boot storage
// and whether they all match their records (true with no variants).
func (v *View) variantFiles(img manifest.Image) (present, verify bool) {
	present, verify = true, true
	for _, vr := range img.Variants {
		if vr.UEFI == nil {
			continue
		}
		_, f, ok := v.uefiFile(bls.VariantStem(img.Generation, vr.ID))
		present = present && ok
		verify = verify && ok && v.UEFIFiles[f] == vr.UEFI.SHA256
	}
	return present, verify
}

// FilesVerify reports whether all of img's final files are on boot storage and
// match its record: the UKI on UEFI, the slot directory's files on BIOS. It
// does not look at BIOS arming (VINTNER_ORDER and the counter).
func (v *View) FilesVerify(img manifest.Image, uefi, bios bool) bool {
	_, allPresent, _, biosFiles := v.inPlace(img, uefi, bios)
	return allPresent && v.uefiVerifies(img, uefi) && (!bios || biosFiles)
}

// Damaged reports the images whose files are all there and are not the published ones,
// after a Scan. Reconcile takes no notice of it, because nothing repairs such an image
// but the next publish. CheckHealth does the same for the recovery images.
func Damaged(m *manifest.Manifest, v *View) []string {
	uefi := m.Firmware == "uefi" || m.Firmware == "both"
	bios := m.Firmware == "bios" || m.Firmware == "both"
	var out []string
	for _, img := range m.Images {
		if _, all, _, _ := v.inPlace(img, uefi, bios); img.State != "STAGED" && all && !v.FilesVerify(img, uefi, bios) {
			out = append(out, fmt.Sprintf("generation %d is damaged: its files on boot storage are not the published ones", img.Generation))
		}
	}
	return out
}

func (v *View) counter(g int) string {
	if v.GrubEnv == nil {
		return ""
	}
	c, _ := v.GrubEnv.Get("VINTNER_T_" + strconv.Itoa(g))
	return c
}

func (v *View) inOrder(g int) bool {
	if v.GrubEnv == nil {
		return false
	}
	order, _ := v.GrubEnv.Get("VINTNER_ORDER")
	for _, s := range strings.Fields(order) {
		if s == strconv.Itoa(g) {
			return true
		}
	}
	return false
}

// Reconcile applies the rules in schema/state-machine.md "Reconciliation"
// to m in memory. Where the rules are ambiguous it takes the safer reading and
// reports instead of changing anything:
//   - a STAGED record with some or all files in place that do not verify;
//   - a BIOS counter that is unset or malformed, or an unreadable grubenv
//     (only "0" is a counter at zero).
func Reconcile(m *manifest.Manifest, v *View) (actions []Action, reports []string) {
	uefi := m.Firmware == "uefi" || m.Firmware == "both"
	bios := m.Firmware == "bios" || m.Firmware == "both"
	known := map[int]bool{}
	for _, img := range m.Images {
		known[img.Generation] = true
	}

	// Rule 3: vintner-os-* files without a record.
	if uefi {
		profiles := func(g int) bool {
			for _, img := range m.Images {
				if img.Generation == g {
					return img.Layout == manifest.LayoutProfiles
				}
			}
			return false
		}
		for _, f := range sortedKeys(v.ProfileUKIs) {
			if g, ok := bls.IsVintnerOrdinary(strings.TrimSuffix(f, ".efi")); !ok || !known[g] || !profiles(g) {
				reports = append(reports, "untracked uefi file EFI/vintner/"+f)
			}
		}
		for _, f := range sortedKeys(v.EntryFiles) {
			e, ok := bls.ParseConf(f)
			if !ok {
				continue
			}
			if g, ok := bls.IsVintnerOrdinary(e.Stem); ok && !(known[g] && profiles(g)) {
				reports = append(reports, "untracked boot entry "+f)
			} else if g, id, ok := bls.IsVintnerVariant(e.Stem); ok && !(hasVariant(m, g, id) && profiles(g)) {
				reports = append(reports, "untracked boot entry "+f)
			}
		}
		for _, f := range sortedKeys(v.UEFIFiles) {
			if e, ok := bls.Parse(f); ok {
				if g, ok := bls.IsVintnerOrdinary(e.Stem); ok && !known[g] {
					reports = append(reports, "untracked uefi file "+f)
				}
				if g, id, ok := bls.IsVintnerVariant(e.Stem); ok && !hasVariant(m, g, id) {
					reports = append(reports, "untracked uefi file "+f)
				}
			}
		}
	}
	if bios {
		for _, d := range sortedKeys(v.BIOSDirs) {
			if g, err := strconv.Atoi(strings.TrimPrefix(d, "os-")); err == nil && strings.HasPrefix(d, "os-") && !known[g] {
				reports = append(reports, "untracked bios directory "+d)
			}
		}
		if v.GrubEnv == nil {
			reports = append(reports, fmt.Sprintf("grubenv unreadable, BIOS counters not checked: %v", v.GrubEnvErr))
		}
	}

	staging := map[string]bool{}
	for _, s := range v.Staging {
		staging[s] = true
	}
	images := []manifest.Image{}
	for _, img := range m.Images {
		g := img.Generation
		armed := false
		anyPresent, allPresent, verifies, biosFilesVerify := v.inPlace(img, uefi, bios)
		switch {
		case img.State == "STAGED" && verifies: // rule 1
			img.State = "TRYING"
		case img.State == "STAGED" && bios && biosFilesVerify && allPresent && v.GrubEnv != nil &&
			!v.inOrder(g) && v.counter(g) == "" && v.uefiVerifies(img, uefi): // rule 1b
			actions = append(actions, Action{Type: "arm_bios", Generation: g, Tries: m.Tries})
			img.State, armed = "TRYING", true
		case img.State == "STAGED" && !anyPresent: // rule 2
			for _, s := range StagingNames(g) {
				if staging[s] {
					actions = append(actions, Action{Type: "remove_staging", Name: s})
				}
			}
			if uefi && img.Layout == manifest.LayoutProfiles {
				// A publish that stopped before its counted entry: the UKI and the
				// variants' entries are in place, the image is not.
				if f := fmt.Sprintf("vintner-os-%d.efi", g); v.ProfileUKIs[f] != "" {
					actions = append(actions, Action{Type: "remove_profile_uki", Name: f})
				}
				for _, vr := range img.Variants {
					if _, f, ok := v.confFile(bls.VariantStem(g, vr.ID)); ok {
						actions = append(actions, Action{Type: "remove_entry", Name: f})
					}
				}
			}
			for _, vr := range img.Variants {
				if s := bls.VariantStem(g, vr.ID) + ".efi"; staging[s] {
					actions = append(actions, Action{Type: "remove_staging", Name: s})
				}
				if uefi && img.Layout != manifest.LayoutProfiles {
					if _, f, ok := v.uefiFile(bls.VariantStem(g, vr.ID)); ok {
						actions = append(actions, Action{Type: "remove_efi", Name: f})
					}
				}
			}
			continue
		case img.State == "STAGED":
			reports = append(reports, fmt.Sprintf("generation %d is STAGED and in place but does not verify", g))
		case !allPresent: // rule 4
			reports = append(reports, fmt.Sprintf("missing files for generation %d", g))
		}
		if !armed && (img.State == "TRYING" || img.State == "GOOD") { // rule 5
			if img.Layout == manifest.LayoutProfiles {
				// The counter of this layout is on the image's entry, not on a UKI.
				if e, _, ok := v.confFile("vintner-os-" + strconv.Itoa(g)); uefi && ok && e.Bad() {
					img.State = "FAILED"
				}
			} else if e, _, ok := v.uefiFile("vintner-os-" + strconv.Itoa(g)); uefi && ok && e.Bad() {
				img.State = "FAILED"
			}
			if c := v.counter(g); bios && v.GrubEnv != nil {
				switch {
				case c == "0":
					img.State = "FAILED"
				case strings.Trim(c, "x") != "" || c == "":
					reports = append(reports, fmt.Sprintf("generation %d has BIOS counter %q", g, c))
				}
			}
		}
		images = append(images, img)
	}
	m.Images = images
	return actions, reports
}

// hasVariant reports whether the manifest records variant id of generation g.
func hasVariant(m *manifest.Manifest, g int, id string) bool {
	for _, img := range m.Images {
		if img.Generation != g {
			continue
		}
		for _, vr := range img.Variants {
			if vr.ID == id {
				return true
			}
		}
	}
	return false
}

func sortedKeys[V any](m map[string]V) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return keys
}

// Keep applies the keep rules in schema/state-machine.md "Garbage collection"
// and returns the generations to keep (ascending) and to remove, in removal
// order: FAILED first, then the oldest. Recovery records are not in m.Images.
func Keep(m *manifest.Manifest) (keep, remove []int, overBudget bool) {
	newest := append([]manifest.Image(nil), m.Images...)
	sort.Slice(newest, func(i, j int) bool { return newest[i].Generation > newest[j].Generation })

	kept := map[int]bool{}
	baseABI := ""
	for _, img := range newest { // rule 1
		if img.State == "GOOD" && !img.Stale {
			kept[img.Generation], baseABI = true, img.Kernel.ABI
			break
		}
	}
	if baseABI == "" {
		// No GOOD image is fresh (every one's module tree changed, WO-0010 5.3). The
		// newest still names the kernel whose fallback matters: a GOOD image of
		// another kernel must stay, because a stale image of the same kernel runs
		// with the same modules and is no fallback from a broken module.
		for _, img := range newest {
			if img.State == "GOOD" {
				baseABI = img.Kernel.ABI
				break
			}
		}
	}
	for _, img := range newest { // rule 2
		if baseABI != "" && img.State == "GOOD" && img.Kernel.ABI != baseABI {
			kept[img.Generation] = true
			break
		}
	}
	if len(newest) > 0 && newest[0].State == "TRYING" { // rule 3
		kept[newest[0].Generation] = true
	}
	overBudget = len(kept) > m.Retain
	// Rule 4, newest first; FAILED images last, since they go first.
	for _, failed := range []bool{false, true} {
		for _, img := range newest {
			if len(kept) < m.Retain && (img.State == "FAILED") == failed {
				kept[img.Generation] = true
			}
		}
	}

	for i := len(newest) - 1; i >= 0; i-- {
		if g := newest[i].Generation; kept[g] {
			keep = append(keep, g)
		}
	}
	for _, failed := range []bool{true, false} {
		for i := len(newest) - 1; i >= 0; i-- {
			if img := newest[i]; !kept[img.Generation] && (img.State == "FAILED") == failed {
				remove = append(remove, img.Generation)
			}
		}
	}
	return keep, remove, overBudget
}

// What the firmware or shim knows of the machine key (MachineKey).
const (
	KeyEnrolled = "enrolled" // trusted: in shim's MOK list (tier B) or the firmware's db (tier A)
	KeyPending  = "pending"  // tier B: MokManager asks a person to confirm it at the next boot
	KeyMissing  = "missing"  // neither: with Secure Boot on, nothing vintner signed would start
	KeyUnknown  = "unknown"  // it could not be checked; the error says why
)

// MachineKey says whether the machine certificate is enrolled where the tier
// needs it. It is empty for a tier without a machine key. The error is set only
// with KeyUnknown.
func MachineKey(tier, efivarsDir, secureBootDir string, isUEFI bool) (string, error) {
	if !manifest.SignedTier(tier) {
		return "", nil
	}
	if !isUEFI {
		return KeyUnknown, errors.New("this boot did not come through UEFI")
	}
	dir, mokVarDir := efivarsDir, ""
	if dir == "" || dir == efivar.DefaultDir {
		dir, mokVarDir = efivar.DefaultDir, secureboot.DefaultMOKVarDir
	}
	cert := filepath.Join(secureBootDir, "cert.der")
	der, err := os.ReadFile(cert)
	if err != nil {
		return KeyUnknown, fmt.Errorf("the machine certificate cannot be read: %w", err)
	}
	if tier == "A" {
		ok, err := secureboot.CertEnrolled(dir, cert)
		switch {
		case err != nil:
			return KeyUnknown, fmt.Errorf("cannot read the firmware's db: %w", err)
		case ok:
			return KeyEnrolled, nil
		}
		return KeyMissing, nil
	}
	ok, err := secureboot.MOKEnrolled(dir, mokVarDir, der)
	if err != nil {
		return KeyUnknown, fmt.Errorf("cannot read the MOK list: %w", err)
	}
	if ok {
		return KeyEnrolled, nil
	}
	pending, err := secureboot.MOKRequested(dir, der)
	switch {
	case err != nil:
		return KeyUnknown, fmt.Errorf("cannot read the request for MokManager: %w", err)
	case pending:
		return KeyPending, nil
	}
	return KeyMissing, nil
}

// mokReport is the health finding about tier B's enrollment, empty when the
// machine certificate is in shim's MOK list.
func mokReport(efivarsDir, secureBootDir string) string {
	st, err := MachineKey("B", efivarsDir, secureBootDir, true)
	switch st {
	case KeyEnrolled:
		return ""
	case KeyPending:
		return "secure boot tier B: the machine certificate is not in the MOK list yet; a request is pending: confirm it in MokManager at the next boot"
	case KeyMissing:
		return "secure boot tier B: the machine certificate is not in shim's MOK list (MokListRT): with Secure Boot on, nothing vintner signed would start; vintner secureboot request writes a new request for MokManager"
	}
	return fmt.Sprintf("secure boot tier B: %v", err)
}

// CheckHealth performs health checks for vintner bless (the health service):
//   - Verifies Secure Boot firmware state if the manifest specifies tier A or B and running on UEFI.
//   - In tier B, verifies that the machine certificate is in shim's MOK list.
//   - Reports when LoaderEntryDefault, LoaderConfigTimeout, or LoaderEntryOneShot is set in efivars.
//     A LoaderEntryOneShot that vintner next-boot made (WO-0010 4.4) is not reported.
//   - Verifies the machine certificate on disk against manifest.signing.cert_sha256 if configured.
//   - Verifies that recovery images on boot storage exist and match the manifest.
//   - Reports foreign entries in /EFI/Linux/ and /loader/entries/.
//   - Reports unlisted vintner-* files on boot storage.
//   - Reports side-loaded files in /loader/addons/, /loader/credentials/ or *.extra.d directories.
func CheckHealth(m *manifest.Manifest, v *View, efivarsDir, secureBootDir string, isUEFI bool) []string {
	var reports []string

	uefi := m.Firmware == "uefi" || m.Firmware == "both"
	bios := m.Firmware == "bios" || m.Firmware == "both"

	if isUEFI {
		dir := efivarsDir
		if dir == "" {
			dir = efivar.DefaultDir
		}
		if manifest.SignedTier(m.SecureBootTier) {
			if !efivar.SecureBootEnabled(dir) {
				reports = append(reports, "secure_boot=off")
			}
		}
		if m.SecureBootTier == "B" {
			if r := mokReport(efivarsDir, secureBootDir); r != "" {
				reports = append(reports, r)
			}
		}
		if _, val, err := efivar.GetString(dir, "LoaderEntryDefault", efivar.LoaderInfo); err == nil && val != "" {
			reports = append(reports, fmt.Sprintf("LoaderEntryDefault is set: %s", val))
		}
		if _, val, err := efivar.GetString(dir, "LoaderConfigTimeout", efivar.LoaderInfo); err == nil && val != "" {
			reports = append(reports, fmt.Sprintf("LoaderConfigTimeout is set: %s", val))
		}
		if _, val, err := efivar.GetString(dir, "LoaderEntryOneShot", efivar.LoaderInfo); err == nil && val != "" && !nextboot.Ours(val) {
			reports = append(reports, fmt.Sprintf("LoaderEntryOneShot is set: %s", val))
		}
		if uefi {
			if r, err := efivar.BootOrderReport(dir, efivar.VintnerEntryPath(m.SecureBootTier)); errors.Is(err, fs.ErrNotExist) {
				// no efivarfs here: nothing to report
			} else if err != nil {
				reports = append(reports, fmt.Sprintf("cannot read the NVRAM boot entries: %v", err))
			} else if r != "" {
				reports = append(reports, r)
			}
		}
	}

	if m.Signing != nil && m.Signing.CertSHA256 != "" {
		certPath := filepath.Join(secureBootDir, "cert.pem")
		fp, err := secureboot.CertSHA256(certPath)
		if err != nil {
			reports = append(reports, fmt.Sprintf("secureboot certificate unreadable: %v", err))
		} else if fp != m.Signing.CertSHA256 {
			reports = append(reports, fmt.Sprintf("secureboot certificate mismatch: disk %s, manifest %s", fp, m.Signing.CertSHA256))
		}
	}

	if v != nil {
		for _, rec := range m.Recovery {
			slotName := rec.Slot
			if uefi && rec.UEFI != nil {
				_, f, ok := v.uefiFile("vintner-recovery-" + slotName)
				if !ok {
					reports = append(reports, fmt.Sprintf("invalid recovery image: missing uefi file for slot %s", slotName))
				} else if v.UEFIFiles[f] != rec.UEFI.SHA256 {
					reports = append(reports, fmt.Sprintf("invalid recovery image: hash mismatch for slot %s", slotName))
				}
			}
			if bios && rec.BIOS != nil {
				slotDir := "recovery-" + slotName
				files, ok := v.BIOSDirs[slotDir]
				if !ok {
					reports = append(reports, fmt.Sprintf("invalid recovery image: missing bios directory for slot %s", slotName))
				} else {
					if files["vmlinuz"] != rec.BIOS.Files.Vmlinuz ||
						files["initrd.img"] != rec.BIOS.Files.InitrdImg ||
						files["slot.cfg"] != rec.BIOS.Files.SlotCfg {
						reports = append(reports, fmt.Sprintf("invalid recovery image: file mismatch for slot %s", slotName))
					}
				}
			}
		}

		// Side-loaded files (Threat Model T6)
		for _, sf := range v.SideLoaded {
			reports = append(reports, fmt.Sprintf("side-loaded file: %s", sf))
		}

		// Foreign entries in /loader/entries/ (Threat Model T5, Architecture §4.1)
		// The entries of layout "profiles" (ADR-0004) are ours: Reconcile reports the
		// ones no record owns ("untracked boot entry"), as it does for a UKI.
		for _, le := range v.LoaderEntries {
			if e, ok := bls.ParseConf(le); ok {
				if _, ours := bls.IsVintnerOrdinary(e.Stem); ours {
					continue
				}
				if _, _, ours := bls.IsVintnerVariant(e.Stem); ours {
					continue
				}
			}
			reports = append(reports, fmt.Sprintf("foreign entry in /loader/entries: %s", le))
		}

		// Known sets for checking boot storage files
		knownRecovery := make(map[string]bool, len(m.Recovery))
		for _, rec := range m.Recovery {
			knownRecovery[rec.Slot] = true
		}

		// Foreign and unlisted entries in /EFI/Linux/ (Threat Model T5, Architecture §4.1)
		if uefi {
			for _, f := range sortedKeys(v.UEFIFiles) {
				if parsed, ok := bls.Parse(f); ok && !parsed.Counted {
					if _, _, isVar := bls.IsVintnerVariant(parsed.Stem); isVar {
						// An unrecorded variant file is reported by Reconcile
						// ("untracked uefi file"), as an unrecorded ordinary image is.
						continue
					}
				}
				if !strings.HasPrefix(f, "vintner-") {
					reports = append(reports, fmt.Sprintf("foreign entry in /EFI/Linux: %s", f))
					continue
				}
				parsed, ok := bls.Parse(f)
				if !ok {
					reports = append(reports, fmt.Sprintf("unlisted vintner file: %s", f))
					continue
				}
				if _, isOrd := bls.IsVintnerOrdinary(parsed.Stem); isOrd {
					// Ordinary vintner-os-* without a record is reported by Reconcile Rule 3 ("untracked uefi file ...")
					continue
				} else if slot, isRec := bls.IsVintnerRecovery(parsed.Stem); isRec {
					if !knownRecovery[slot] {
						reports = append(reports, fmt.Sprintf("unlisted vintner file: %s", f))
					}
				} else {
					reports = append(reports, fmt.Sprintf("unlisted vintner file: %s", f))
				}
			}
		}

		// Unlisted and foreign entries in /vintner/bios/
		if bios {
			for _, d := range sortedKeys(v.BIOSDirs) {
				if strings.HasPrefix(d, "os-") {
					// Ordinary os-<gen> without a record is reported by Reconcile Rule 3 ("untracked bios directory ...")
					continue
				} else if strings.HasPrefix(d, "recovery-") {
					slot := strings.TrimPrefix(d, "recovery-")
					if !knownRecovery[slot] {
						reports = append(reports, fmt.Sprintf("unlisted bios directory: %s", d))
					}
				} else {
					reports = append(reports, fmt.Sprintf("foreign entry in /vintner/bios: %s", d))
				}
			}
		}
	}

	return reports
}

// SideLoaded lists the side-loaded files under root, a mounted boot storage
// partition or ESP: files in /EFI/Linux/*.extra.d, /loader/entries/*.extra.d,
// /loader/addons/ and /loader/credentials/ (threat model T6). The paths are
// relative to root with forward slashes. A missing directory is empty.
func SideLoaded(root string) ([]string, error) {
	var out []string
	for _, parent := range []string{filepath.Join("EFI", "Linux"), filepath.Join("loader", "entries")} {
		entries, err := readDir(filepath.Join(root, parent))
		if err != nil {
			return nil, err
		}
		for _, e := range entries {
			if !e.IsDir() || !strings.HasSuffix(e.Name(), ".extra.d") {
				continue
			}
			files, err := readDir(filepath.Join(root, parent, e.Name()))
			if err != nil {
				return nil, err
			}
			for _, f := range files {
				if !f.IsDir() {
					out = append(out, filepath.ToSlash(filepath.Join(parent, e.Name(), f.Name())))
				}
			}
		}
	}
	for _, dir := range []string{"addons", "credentials"} {
		entries, err := readDir(filepath.Join(root, "loader", dir))
		if err != nil {
			return nil, err
		}
		for _, e := range entries {
			if !e.IsDir() {
				out = append(out, filepath.ToSlash(filepath.Join("loader", dir, e.Name())))
			}
		}
	}
	return out, nil
}

// AddESP adds the side-loaded files found on the mounted ESP at root to the
// view, each path prefixed with "ESP:" so a report names the partition.
func (v *View) AddESP(root string) error {
	files, err := SideLoaded(root)
	if err != nil {
		return err
	}
	for _, f := range files {
		v.SideLoaded = append(v.SideLoaded, "ESP:"+f)
	}
	sort.Strings(v.SideLoaded)
	return nil
}

// MachineIDReport compares the machine ID of the running system with the one
// the manifest recorded at install (threat model T12: a cloned or swapped disk).
// Two disks that carry the same root UUID make the root selection ambiguous, so
// the booted system may not be the one this boot storage was installed for. The
// report is empty when they agree, and when the running machine ID is not an
// ID yet (a first boot has not made one): there is nothing to compare.
func MachineIDReport(m *manifest.Manifest, running string) string {
	running = strings.TrimSpace(running)
	if len(running) != 32 || running == m.MachineID {
		return ""
	}
	return fmt.Sprintf("machine ID mismatch: the running system is %s, the manifest was installed for %s (the root may belong to another disk)", running, m.MachineID)
}
