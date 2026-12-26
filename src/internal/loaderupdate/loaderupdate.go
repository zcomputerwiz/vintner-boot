// SPDX-License-Identifier: GPL-2.0-or-later

// Package loaderupdate replaces vintner's boot loader files on the ESP with the
// ones of a newer vintner-platform package (docs/loader-update.md).
//
// Stage writes the new files beside the old ones, in \EFI\vintner\next, and asks
// the firmware to start them once (BootNext). The old files stay what BootOrder
// starts. After a healthy boot that came through the new files, Confirm copies
// them over the old ones; after a boot that did not, it gives the update up.
package loaderupdate

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path"
	"path/filepath"

	"github.com/zcomputerwiz/vintner-boot/src/internal/atomicfile"
	"github.com/zcomputerwiz/vintner-boot/src/internal/efivar"
	"github.com/zcomputerwiz/vintner-boot/src/internal/manifest"
	"github.com/zcomputerwiz/vintner-boot/src/internal/payload"
	"github.com/zcomputerwiz/vintner-boot/src/internal/secureboot"
	"github.com/zcomputerwiz/vintner-boot/src/internal/state"
	"github.com/zcomputerwiz/vintner-boot/src/internal/testpoint"
	"github.com/zcomputerwiz/vintner-boot/src/internal/updatestate"
)

// Steps is how many steps Stage has when it prepares an update: signing, writing.
const Steps = 2

const (
	// DefaultStateFile remembers the update between boots.
	DefaultStateFile = "/var/lib/vintner/loader-update.json"
	// Description is the description of the Boot#### entry of an update on trial.
	Description = "Vintner Boot (update)"

	mainDir      = "EFI/vintner"
	nextDir      = "EFI/vintner/next"
	removableDir = "EFI/BOOT"
)

// hit marks a step after which a power cut is tested. Tests replace it.
var hit = testpoint.Hit

// Phases of an update.
const (
	Staged    = "staged"    // the files are being written; nothing asks the firmware to start them
	Armed     = "armed"     // the next boot starts them once
	Promoting = "promoting" // they booted well and are being copied over the old ones
	Done      = "done"      // they are in place; only the trial is left to remove
	Failed    = "failed"    // the boot that was to start them did not come through them
)

// State is the content of the state file.
type State struct {
	Update string            `json:"update"` // identifies the payload's loader files
	Phase  string            `json:"phase"`
	Files  map[string]string `json:"files,omitempty"` // name in \EFI\vintner\next to its SHA-256
}

// Options is what an update works on.
type Options struct {
	ESPDir        string
	EFIVarDir     string
	StateFile     string
	SecureBootDir string
	Tier          string // the manifest's Secure Boot tier
	Payload       *payload.Payload
	Signer        secureboot.Signer
	Verifier      secureboot.Verifier
	Retry         bool                             // stage an update that failed before
	Free          func(dir string) (uint64, error) // free bytes of the file system
	MachineKey    func() (string, error)           // state.MachineKey; tests replace it
	Log           io.Writer
	Progress      func(step int) // called at the start of each of the Steps; can be nil
}

// file is a loader file: its name in \EFI\vintner and in the removable path, and
// the payload file it holds.
type file struct{ name, removable, payload string }

// files lists the loader files of a tier. systemd-boot, which vintner signs, is
// last: a directory whose systemd-boot is the new one is complete.
func files(tier string) []file {
	if tier == "B" {
		return []file{
			{"shimx64.efi", "BOOTX64.EFI", payload.Shim},
			{"mmx64.efi", "mmx64.efi", payload.MokManager},
			{"grubx64.efi", "grubx64.efi", payload.SystemdBoot},
		}
	}
	return []file{{"systemd-bootx64.efi", "BOOTX64.EFI", payload.SystemdBoot}}
}

func entryFile(tier string) string { return `\EFI\vintner\next\` + files(tier)[0].name }

func (o *Options) fill() {
	if o.EFIVarDir == "" {
		o.EFIVarDir = efivar.DefaultDir
	}
	if o.StateFile == "" {
		o.StateFile = DefaultStateFile
	}
	if o.Signer == nil {
		o.Signer = secureboot.SbsignSigner{}
	}
	if o.Verifier == nil {
		o.Verifier = secureboot.SbverifyVerifier{}
	}
	if o.Free == nil {
		o.Free = freeBytes
	}
	if o.MachineKey == nil {
		o.MachineKey = func() (string, error) { return state.MachineKey(o.Tier, o.EFIVarDir, o.SecureBootDir, true) }
	}
	if o.Progress == nil {
		o.Progress = func(int) {}
	}
	if o.Log == nil {
		o.Log = io.Discard
	}
}

func (o *Options) esp(rel string) string { return filepath.Join(o.ESPDir, filepath.FromSlash(rel)) }

func sum(b []byte) string {
	s := sha256.Sum256(b)
	return hex.EncodeToString(s[:])
}

// updateID identifies the loader files of the payload.
func (o *Options) updateID() string {
	h := sha256.New()
	for _, f := range files(o.Tier) {
		fmt.Fprintf(h, "%s %s\n", f.name, o.Payload.Files[f.payload])
	}
	return hex.EncodeToString(h.Sum(nil))
}

// LoadState reads the state file; without one there is no update (nil).
func LoadState(name string) (*State, error) {
	b, err := os.ReadFile(name)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	st := &State{}
	if err := json.Unmarshal(b, st); err != nil {
		return nil, fmt.Errorf("%s: %w", name, err)
	}
	return st, nil
}

func (o *Options) save(st *State) error {
	b, err := json.MarshalIndent(st, "", "  ")
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(o.StateFile), 0o755); err != nil {
		return err
	}
	return atomicfile.Write(o.StateFile, append(b, '\n'), 0o644)
}

// samePE reports whether installed is the program original, which may have been
// signed since: a signature is appended, and changes only the header's checksum
// and the entry that points at it.
func samePE(original, installed []byte) bool {
	if bytes.Equal(original, installed) {
		return true
	}
	if len(original) < 0x40 || len(installed) < len(original) {
		return false
	}
	opt := int(binary.LittleEndian.Uint32(original[0x3c:])) + 24
	if opt < 24 || opt+2 > len(original) {
		return false
	}
	dirs := opt + 96
	if binary.LittleEndian.Uint16(original[opt:]) == 0x20b {
		dirs = opt + 112
	}
	cert := dirs + 4*8
	if cert+8 > len(original) {
		return false
	}
	a, b := bytes.Clone(original), bytes.Clone(installed[:len(original)])
	for _, s := range [][]byte{a, b} {
		clear(s[opt+64 : opt+68])
		clear(s[cert : cert+8])
	}
	return bytes.Equal(a, b)
}

// UpToDate reports whether \EFI\vintner holds the payload's loader files.
func UpToDate(o Options) (bool, error) {
	o.fill()
	for _, f := range files(o.Tier) {
		want, err := os.ReadFile(o.Payload.Path(f.payload))
		if err != nil {
			return false, err
		}
		have, err := os.ReadFile(o.esp(mainDir + "/" + f.name))
		if err != nil {
			return false, fmt.Errorf("vintner's loader on the ESP: %w", err)
		}
		if f.payload == payload.SystemdBoot && manifest.SignedTier(o.Tier) {
			if !samePE(want, have) {
				return false, nil
			}
		} else if !bytes.Equal(want, have) {
			return false, nil
		}
	}
	return true, nil
}

// content is the new loader files, signed where the tier signs.
func (o *Options) content(ctx context.Context) (map[string][]byte, error) {
	out := map[string][]byte{}
	for _, f := range files(o.Tier) {
		src := o.Payload.Path(f.payload)
		if f.payload == payload.SystemdBoot && manifest.SignedTier(o.Tier) {
			tmp, err := os.MkdirTemp("", "vintner-loader")
			if err != nil {
				return nil, err
			}
			defer os.RemoveAll(tmp)
			signed := filepath.Join(tmp, "loader.efi")
			key, cert := filepath.Join(o.SecureBootDir, "key.pem"), filepath.Join(o.SecureBootDir, "cert.pem")
			if err := o.Signer.Sign(ctx, src, signed, key, cert); err != nil {
				return nil, err
			}
			if err := o.Verifier.Verify(ctx, signed, cert); err != nil {
				return nil, fmt.Errorf("the signed loader: %w", err)
			}
			src = signed
		}
		b, err := os.ReadFile(src)
		if err != nil {
			return nil, err
		}
		out[f.name] = b
	}
	return out, nil
}

// removeTrial removes what an update on trial left: BootNext, its boot entry and
// \EFI\vintner\next. Nothing else starts those files.
func (o *Options) removeTrial() error {
	entries, err := efivar.BootEntries(o.EFIVarDir)
	if err != nil {
		return err
	}
	for _, e := range entries {
		if e.Description != Description {
			continue
		}
		if err := efivar.ClearBootNext(o.EFIVarDir, e.Number); err != nil {
			return err
		}
		if err := efivar.DeleteBootEntry(o.EFIVarDir, e.Number); err != nil {
			return err
		}
	}
	return os.RemoveAll(o.esp(nextDir))
}

// Stage prepares the payload's loader files for one trial at the next boot. It
// returns what it did, in words; changed says whether an update is now waiting.
func Stage(ctx context.Context, o Options) (msg string, changed bool, err error) {
	o.fill()
	st, err := LoadState(o.StateFile)
	if err != nil {
		return "", false, err
	}
	id := o.updateID()
	if st != nil && st.Phase == Armed && st.Update == id {
		if waits, err := o.trialIs(efivar.BootNext); err == nil && waits {
			return "the update is ready already: the next boot tries it", true, nil
		}
	}
	if st != nil && (st.Phase == Promoting || st.Phase == Done) {
		return "an update that booted well is not in place yet: the next healthy boot finishes it", false, nil
	}
	ok, err := UpToDate(o)
	if err != nil {
		return "", false, err
	}
	if ok {
		return "the boot loader is up to date", false, nil
	}
	if st != nil && st.Phase == Failed && st.Update == id && !o.Retry {
		return "this update did not start before and is not tried again (--retry does)", false, nil
	}
	if manifest.SignedTier(o.Tier) {
		if key, err := o.MachineKey(); key != state.KeyEnrolled {
			return fmt.Sprintf("not now: the machine key is %s%s", key, because(err)), false, nil
		}
	}
	entries, err := efivar.BootEntries(o.EFIVarDir)
	if err != nil {
		return "", false, err
	}
	own, found := efivar.FindEntry(entries, efivar.VintnerDescription, efivar.VintnerEntryPath(o.Tier))
	if !found {
		return "not now: the firmware has no boot entry for vintner to fall back to (vintner boot-entry creates it)", false, nil
	}
	if err := o.removeTrial(); err != nil {
		return "", false, err
	}
	if n, ok, err := efivar.BootNext(o.EFIVarDir); err != nil {
		return "", false, err
	} else if ok {
		return fmt.Sprintf("not now: the next boot is meant for another entry (BootNext is %04X)", n), false, nil
	}
	dp, err := efivar.ReplaceFile(own.DevicePath, entryFile(o.Tier))
	if err != nil {
		return "", false, err
	}
	o.Progress(1)
	content, err := o.content(ctx)
	if err != nil {
		return "", false, err
	}
	var need, largest uint64
	for _, b := range content {
		need += uint64(len(b))
		largest = max(largest, uint64(len(b)))
	}
	need += largest + 1<<20 // Confirm writes each file beside the one it replaces
	if free, err := o.Free(o.ESPDir); err != nil {
		return "", false, err
	} else if free < need {
		return fmt.Sprintf("not now: the ESP has %d KiB free and the update needs %d KiB", free>>10, need>>10), false, nil
	}

	o.Progress(2)
	st = &State{Update: id, Phase: Staged, Files: map[string]string{}}
	for name, b := range content {
		st.Files[name] = sum(b)
	}
	if err := o.save(st); err != nil {
		return "", false, err
	}
	defer func() {
		if err != nil { // leave the machine as it was
			_ = o.removeTrial()
			_ = os.Remove(o.StateFile)
		}
	}()
	if err := os.MkdirAll(o.esp(nextDir), 0o755); err != nil {
		return "", false, err
	}
	for _, f := range files(o.Tier) {
		if err := atomicfile.Write(o.esp(nextDir+"/"+f.name), content[f.name], 0o644); err != nil {
			return "", false, err
		}
		hit("loader-next-file")
	}
	if err := o.checkNext(st); err != nil {
		return "", false, err
	}
	entry, err := efivar.AddBootEntry(o.EFIVarDir, Description, dp)
	if err != nil {
		return "", false, err
	}
	hit("loader-entry")
	// BootNext first, then the phase: a power cut in between leaves "staged", and
	// Confirm promotes a trial that booted or prepares the update again. The other
	// way round it would give up an update that was never tried.
	if err := efivar.SetBootNext(o.EFIVarDir, entry); err != nil {
		return "", false, err
	}
	hit("loader-bootnext")
	st.Phase = Armed
	if err := o.save(st); err != nil {
		return "", false, err
	}
	hit("loader-armed")
	return fmt.Sprintf("a new boot loader is ready: the next boot tries it once (Boot%04X)", entry), true, nil
}

func because(err error) string {
	if err == nil {
		return ""
	}
	return " (" + err.Error() + ")"
}

// checkNext reads \EFI\vintner\next back.
func (o *Options) checkNext(st *State) error {
	for _, f := range files(o.Tier) {
		b, err := os.ReadFile(o.esp(nextDir + "/" + f.name))
		if err != nil {
			return err
		}
		if sum(b) != st.Files[f.name] {
			return fmt.Errorf("%s/%s on the ESP is not what was written", nextDir, f.name)
		}
	}
	return nil
}

// Check says how far the update is, for products; it changes nothing. It takes the
// payload's files from its MANIFEST (payload.List).
func Check(o Options) (updatestate.Status, error) {
	o.fill()
	none := updatestate.Status{}
	st, err := LoadState(o.StateFile)
	if err != nil {
		return none, err
	}
	id := o.updateID()
	given := updatestate.Status{State: updatestate.Failed, Detail: "the new boot loader did not start this machine: the old one stays"}
	if st != nil {
		via, err := o.trialIs(efivar.BootCurrent)
		if err != nil {
			return none, err
		}
		waits, err := o.trialIs(efivar.BootNext)
		if err != nil {
			return none, err
		}
		switch {
		case st.Phase == Promoting || st.Phase == Done || (via && st.Phase != Failed):
			return updatestate.Status{State: updatestate.Trial, Detail: "the new boot loader started this machine; a healthy boot puts it in place"}, nil
		case st.Phase == Armed && waits && st.Update == id:
			return updatestate.Status{State: updatestate.Trial, Detail: "the next boot tries the new boot loader once", Restart: true}, nil
		case st.Phase == Armed && !waits && st.Update == id: // Confirm has yet to write it down
			return given, nil
		}
	}
	if ok, err := UpToDate(o); err != nil {
		return none, err
	} else if ok {
		return updatestate.Status{State: updatestate.Current}, nil
	}
	if st != nil && st.Phase == Failed && st.Update == id {
		return given, nil
	}
	// What makes Stage say "not now" at every shutdown.
	if manifest.SignedTier(o.Tier) {
		if key, err := o.MachineKey(); key != state.KeyEnrolled {
			return updatestate.Status{State: updatestate.Blocked, Detail: fmt.Sprintf("the machine key is %s%s", key, because(err))}, nil
		}
	}
	entries, err := efivar.BootEntries(o.EFIVarDir)
	if err != nil {
		return none, err
	}
	if _, found := efivar.FindEntry(entries, efivar.VintnerDescription, efivar.VintnerEntryPath(o.Tier)); !found {
		return updatestate.Status{State: updatestate.Blocked, Detail: "the firmware has no boot entry for vintner to fall back to"}, nil
	}
	var need, largest uint64
	for _, f := range files(o.Tier) {
		fi, err := os.Stat(o.Payload.Path(f.payload))
		if err != nil {
			return none, err
		}
		need += uint64(fi.Size())
		largest = max(largest, uint64(fi.Size()))
	}
	need += largest + 1<<20
	if free, err := o.Free(o.ESPDir); err != nil {
		return none, err
	} else if free < need {
		return updatestate.Status{State: updatestate.Blocked, Detail: fmt.Sprintf("the ESP has %d KiB free and the update needs %d KiB", free>>10, need>>10)}, nil
	}
	return updatestate.Status{State: updatestate.Waiting, Detail: "the boot loader is older than the installed package: the next restart tries the new one", Restart: true}, nil
}

// Confirm runs after a healthy boot. It finishes an update that this boot came
// through, and gives up one that it did not.
func Confirm(o Options) (string, error) {
	o.fill()
	st, err := LoadState(o.StateFile)
	if err != nil {
		return "", err
	}
	if st == nil || st.Phase == Failed {
		return "", nil
	}
	if st.Phase == Staged || st.Phase == Armed {
		via, err := o.trialIs(efivar.BootCurrent)
		if err != nil {
			return "", err
		}
		waits, err := o.trialIs(efivar.BootNext)
		if err != nil {
			return "", err
		}
		switch {
		case via:
			if err := o.checkNext(st); err != nil {
				return "", err
			}
			st.Phase = Promoting
			if err := o.save(st); err != nil {
				return "", err
			}
		case waits && st.Phase == Armed:
			return "a new boot loader waits for the next boot", nil // no boot since Stage
		}
	}
	switch st.Phase {
	case Staged: // interrupted before the firmware was asked to try it
		if err := o.removeTrial(); err != nil {
			return "", err
		}
		return "an interrupted boot loader update was removed; it is prepared again at the next shutdown", os.Remove(o.StateFile)
	case Armed:
		if err := o.removeTrial(); err != nil {
			return "", err
		}
		st.Phase, st.Files = Failed, nil
		if err := o.save(st); err != nil {
			return "", err
		}
		return "the new boot loader did not start this machine: the old one stays (vintner loader-update stage --retry tries it again)", nil
	case Promoting:
		if err := o.promote(st); err != nil {
			return "", err
		}
	case Done:
	default:
		return "", fmt.Errorf("%s: unknown phase %q", o.StateFile, st.Phase)
	}
	if err := o.removeTrial(); err != nil {
		return "", err
	}
	hit("loader-removed")
	return "the new boot loader works and is in place", os.Remove(o.StateFile)
}

// trialEntry is the boot entry of the update on trial.
func (o *Options) trialEntry() (uint16, bool, error) {
	entries, err := efivar.BootEntries(o.EFIVarDir)
	if err != nil {
		return 0, false, err
	}
	e, ok := efivar.FindEntry(entries, Description, entryFile(o.Tier))
	return e.Number, ok, nil
}

// trialIs says whether a variable, BootCurrent or BootNext, names that entry.
func (o *Options) trialIs(read func(string) (uint16, bool, error)) (bool, error) {
	n, ok, err := o.trialEntry()
	if err != nil || !ok {
		return false, err
	}
	v, set, err := read(o.EFIVarDir)
	return set && v == n, err
}

// promote copies the files that booted well over the old ones. BootNext keeps
// pointing at them until all are in place, so a power cut anywhere in here leads
// to another boot through them. The phase makes the next boot finish the work.
func (o *Options) promote(st *State) error {
	if err := o.checkNext(st); err != nil {
		return err
	}
	if n, ok, err := o.trialEntry(); err != nil {
		return err
	} else if ok {
		if err := efivar.SetBootNext(o.EFIVarDir, n); err != nil {
			return err
		}
	}
	hit("loader-promote")
	// The removable path first: whether it is vintner's is judged by the old file.
	ours, err := o.removableIsOurs()
	if err != nil {
		return err
	}
	for _, f := range files(o.Tier) {
		if ours {
			if err := o.copyNext(st, f.name, removableDir+"/"+f.removable); err != nil {
				return err
			}
		}
	}
	for _, f := range files(o.Tier) {
		if err := o.copyNext(st, f.name, mainDir+"/"+f.name); err != nil {
			return err
		}
	}
	st.Phase = Done
	if err := o.save(st); err != nil {
		return err
	}
	hit("loader-done")
	return nil
}

func (o *Options) copyNext(st *State, name, rel string) error {
	b, err := os.ReadFile(o.esp(nextDir + "/" + name))
	if err != nil {
		return err
	}
	// The ESP is small, and nothing else would remove what an earlier power cut left.
	if err := atomicfile.RemoveLeftovers(o.esp(rel)); err != nil {
		return err
	}
	if err := atomicfile.Write(o.esp(rel), b, 0o644); err != nil {
		return err
	}
	if back, err := os.ReadFile(o.esp(rel)); err != nil {
		return err
	} else if sum(back) != st.Files[name] {
		return fmt.Errorf("%s on the ESP is not what was written", rel)
	}
	fmt.Fprintf(o.Log, "  wrote %s on the ESP\n", rel)
	hit("loader-copy")
	return nil
}

// removableIsOurs says whether \EFI\BOOT holds vintner's loader. systemd-boot
// decides, not shim: another Debian's removable path can hold the same shim.
func (o *Options) removableIsOurs() (bool, error) {
	all := files(o.Tier)
	f := all[len(all)-1]
	have, err := os.ReadFile(o.esp(removableDir + "/" + f.removable))
	if errors.Is(err, os.ErrNotExist) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	for _, own := range []string{path.Join(mainDir, f.name), path.Join(nextDir, f.name)} {
		b, err := os.ReadFile(o.esp(own))
		if err != nil {
			return false, err
		}
		if bytes.Equal(have, b) {
			return true, nil
		}
	}
	return false, nil
}
