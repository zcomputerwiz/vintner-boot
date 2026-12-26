// SPDX-License-Identifier: GPL-2.0-or-later

package bls

import (
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
)

type Entry struct {
	Stem    string
	Counted bool
	Left    int
	Done    int
	// Ext is ".efi" for a Type #2 entry (a UKI in /EFI/Linux) and ".conf" for a
	// Type #1 entry (/loader/entries). The zero value means ".efi".
	Ext string
}

// Extensions of the two kinds of boot entry file (ADR-0004).
const (
	extEFI  = ".efi"
	extConf = ".conf"
)

func (e Entry) ext() string {
	if e.Ext == "" {
		return extEFI
	}
	return e.Ext
}

// Parse extracts the stem and boot counter from a filename matching <stem>[+LEFT[-DONE]].efi.
func Parse(filename string) (Entry, bool) {
	return parseExt(filename, extEFI)
}

// ParseConf is Parse for a Type #1 entry, <stem>[+LEFT[-DONE]].conf (ADR-0004):
// the counter is on the entry file, not on the UKI it points to.
func ParseConf(filename string) (Entry, bool) {
	return parseExt(filename, extConf)
}

// ParseAny is Parse or ParseConf, whichever the extension says: an entry ID as
// systemd-boot reports it is the file name of a UKI (.efi) or of a Type #1 entry
// (.conf).
func ParseAny(filename string) (Entry, bool) {
	if e, ok := Parse(filename); ok {
		return e, true
	}
	return ParseConf(filename)
}

func parseExt(filename, want string) (Entry, bool) {
	ext := filepath.Ext(filename)
	if !strings.EqualFold(ext, want) {
		return Entry{}, false
	}
	e, ok := parseBase(filename[:len(filename)-len(ext)])
	if ok && want == extConf {
		e.Ext = extConf
	}
	return e, ok
}

func parseBase(base string) (Entry, bool) {

	lastPlus := strings.LastIndexByte(base, '+')
	if lastPlus == -1 {
		return Entry{Stem: base}, true
	}

	counterPart := base[lastPlus+1:]

	leftStr := counterPart
	doneStr := ""

	dashIdx := strings.IndexByte(counterPart, '-')
	if dashIdx != -1 {
		leftStr = counterPart[:dashIdx]
		doneStr = counterPart[dashIdx+1:]
	}

	left, err := strconv.ParseUint(leftStr, 10, 64)
	if err != nil || left > 2147483647 {
		return Entry{Stem: base}, true
	}

	var done uint64
	if dashIdx != -1 {
		done, err = strconv.ParseUint(doneStr, 10, 64)
		if err != nil || done > 2147483647 {
			return Entry{Stem: base}, true
		}
	}

	return Entry{
		Stem:    base[:lastPlus],
		Counted: true,
		Left:    int(left),
		Done:    int(done),
	}, true
}

func (e Entry) Name() string {
	if !e.Counted {
		return e.Stem + e.ext()
	}
	return fmt.Sprintf("%s+%d-%d%s", e.Stem, e.Left, e.Done, e.ext())
}

func (e Entry) Bad() bool {
	return e.Counted && e.Left == 0
}

func IsVintnerOrdinary(stem string) (gen int, ok bool) {
	const prefix = "vintner-os-"
	if !strings.HasPrefix(stem, prefix) {
		return 0, false
	}
	digits := stem[len(prefix):]
	val, err := strconv.ParseUint(digits, 10, 31)
	// Only the canonical spelling names a generation: "vintner-os-01" is not
	// generation 1, or a foreign file could pass as a recorded image.
	if err != nil || strconv.FormatUint(val, 10) != digits {
		return 0, false
	}
	return int(val), true
}

func IsVintnerRecovery(stem string) (slot string, ok bool) {
	const prefix = "vintner-recovery-"
	if !strings.HasPrefix(stem, prefix) {
		return "", false
	}
	slot = stem[len(prefix):]
	if slot == "a" || slot == "b" {
		return slot, true
	}
	return "", false
}

func Find(dir, stem string) (string, error) { return find(dir, stem, extEFI) }

// FindConf is Find for Type #1 entries in dir (/loader/entries).
func FindConf(dir, stem string) (string, error) { return find(dir, stem, extConf) }

func find(dir, stem, ext string) (string, error) {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return "", err
	}

	var matched []string
	for _, e := range entries {
		if e.IsDir() {
			continue
		}
		if parsed, ok := parseExt(e.Name(), ext); ok {
			if parsed.Stem == stem {
				matched = append(matched, e.Name())
			}
		}
	}

	if len(matched) == 0 {
		return "", fmt.Errorf("no entry found for stem %q", stem)
	}
	if len(matched) > 1 {
		return "", fmt.Errorf("multiple entries found for stem %q", stem)
	}
	return matched[0], nil
}

// syncPath fsyncs the file or directory at path.
func syncPath(path string) error {
	f, err := os.Open(path)
	if err != nil {
		return err
	}
	defer f.Close()
	return f.Sync()
}

// RenameSync renames oldpath to newpath and makes the rename durable. On vfat,
// rename(2) writes the new directory entry with start cluster 0 and size 0;
// the real values reach the disk only when the renamed inode itself is
// written back, so syncing the parent directories alone leaves an empty file
// or a directory pointing at the root after a power cut. Even with the
// renamed inode and both parents fsynced, WO-0007 found the old entry's
// removal still unwritten after a cut, leaving two entries sharing clusters,
// so all filesystems are synced as well.
func RenameSync(oldpath, newpath string) error {
	if err := os.Rename(oldpath, newpath); err != nil {
		return err
	}
	for _, p := range []string{newpath, filepath.Dir(newpath), filepath.Dir(oldpath)} {
		if err := syncPath(p); err != nil {
			return err
		}
	}
	syscall.Sync() // the standard library has no syncfs(2)
	return nil
}

func Rearm(dir, stem string, tries int) error { return rearm(dir, stem, tries, extEFI) }

// RearmConf is Rearm for a Type #1 entry in dir: the counter is renamed on the
// .conf file (ADR-0004).
func RearmConf(dir, stem string, tries int) error { return rearm(dir, stem, tries, extConf) }

func rearm(dir, stem string, tries int, ext string) error {
	if slot, ok := IsVintnerRecovery(stem); ok && slot == "b" {
		return fmt.Errorf("recovery B never carries a counter")
	}
	if _, _, isVariant := IsVintnerVariant(stem); isVariant {
		return fmt.Errorf("a variant never carries a counter")
	}

	match, err := find(dir, stem, ext)
	if err != nil {
		return err
	}

	parsed, _ := parseExt(match, ext)
	if parsed.Counted && parsed.Left == tries && parsed.Done == 0 {
		return nil
	}

	newName := fmt.Sprintf("%s+%d-0%s", stem, tries, ext)
	if match == newName {
		return nil
	}

	return RenameSync(filepath.Join(dir, match), filepath.Join(dir, newName))
}

// Refund finds the rename that gives an entry the try of this boot back. counted
// is the file name in LoaderBootCountPath, which has the try taken off already:
// vintner-os-3+2-1.efi goes back to vintner-os-3+3-0.efi. Both names are "" when
// there is nothing to give back: the file no longer has that name (the try is back
// already, or the image was re-armed), or the loader took no try. That is so for an
// image without a try left, where systemd-boot only counts up: it has more boots
// behind it than tries.
func Refund(dir, counted string, tries int) (from, to string, err error) {
	e, ok := ParseAny(counted)
	if !ok || !e.Counted || e.Done < 1 || e.Left >= tries || (e.Left == 0 && e.Done > tries) {
		return "", "", nil
	}
	name, err := find(dir, e.Stem, e.ext())
	if err != nil || !strings.EqualFold(name, counted) {
		return "", "", err
	}
	e.Left++
	e.Done--
	return name, e.Name(), nil
}

func SetBad(dir, stem string) error { return setBad(dir, stem, extEFI) }

// SetBadConf is SetBad for a Type #1 entry in dir (ADR-0004).
func SetBadConf(dir, stem string) error { return setBad(dir, stem, extConf) }

func setBad(dir, stem, ext string) error {
	if slot, ok := IsVintnerRecovery(stem); ok && slot == "b" {
		return fmt.Errorf("recovery B never carries a counter")
	}
	if _, _, isVariant := IsVintnerVariant(stem); isVariant {
		return fmt.Errorf("a variant never carries a counter")
	}

	match, err := find(dir, stem, ext)
	if err != nil {
		return err
	}

	parsed, _ := parseExt(match, ext)

	newName := fmt.Sprintf("%s+0-%d%s", stem, parsed.Done, ext)
	if match == newName {
		return nil
	}

	return RenameSync(filepath.Join(dir, match), filepath.Join(dir, newName))
}

// VariantPrefix starts the stem of a variant's UKI (WO-0010 4.3). It must not
// start with "vintner-": loader.conf's "default vintner-*" would select a
// variant, which has no counter and so never becomes bad (D-C), and with every
// ordinary image bad it would boot for ever instead of recovery.
const VariantPrefix = "vintner_variant-os-"

// VariantStem is the stem of variant id of generation gen: no boot counter.
func VariantStem(gen int, id string) string {
	return fmt.Sprintf("%s%d-%s", VariantPrefix, gen, id)
}

// IsVintnerVariant parses a stem made by VariantStem.
func IsVintnerVariant(stem string) (gen int, id string, ok bool) {
	rest, found := strings.CutPrefix(stem, VariantPrefix)
	if !found {
		return 0, "", false
	}
	digits, id, found := strings.Cut(rest, "-")
	if !found || id == "" {
		return 0, "", false
	}
	val, err := strconv.ParseUint(digits, 10, 31)
	if err != nil || strconv.FormatUint(val, 10) != digits {
		return 0, "", false
	}
	return int(val), id, true
}
