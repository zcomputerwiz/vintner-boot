// SPDX-License-Identifier: GPL-2.0-or-later

// Package recoveryupdate replaces the recovery images on boot storage with the
// one of a newer vintner-platform package (docs/recovery-update.md).
//
// Nothing starts a recovery image to try it: it is what a machine falls back to.
// So the two slots take turns. Slot A, which boots first, gets the new version
// while slot B keeps the old one. A recovery image that starts records its
// version, and only a version that has started this machine is written to the
// second slot too. One run writes at most one slot, and only while the other is
// intact.
package recoveryupdate

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"

	"github.com/zcomputerwiz/vintner-boot/src/internal/atomicfile"
	"github.com/zcomputerwiz/vintner-boot/src/internal/bls"
	"github.com/zcomputerwiz/vintner-boot/src/internal/efivar"
	"github.com/zcomputerwiz/vintner-boot/src/internal/grubenv"
	"github.com/zcomputerwiz/vintner-boot/src/internal/manifest"
	"github.com/zcomputerwiz/vintner-boot/src/internal/nextboot"
	"github.com/zcomputerwiz/vintner-boot/src/internal/payload"
	"github.com/zcomputerwiz/vintner-boot/src/internal/publish"
	"github.com/zcomputerwiz/vintner-boot/src/internal/secureboot"
	"github.com/zcomputerwiz/vintner-boot/src/internal/state"
	"github.com/zcomputerwiz/vintner-boot/src/internal/testpoint"
	"github.com/zcomputerwiz/vintner-boot/src/internal/uki"
	"github.com/zcomputerwiz/vintner-boot/src/internal/updatestate"
)

// Steps is how many steps Stage has when it writes a slot: building the image,
// writing it, putting it in place.
const Steps = 3

const (
	// VersionFile holds the version of a recovery image, inside that image.
	VersionFile = "/etc/vintner/version"

	stateDir = "vintner/state"
	nextDir  = "vintner/recovery-next" // files being written; no loader looks there
	margin   = 4 << 20
)

// hit marks a step after which a power cut is tested. Tests replace it.
var hit = testpoint.Hit

var biosFiles = []string{"vmlinuz", "initrd.img", "slot.cfg"}

// Options is what an update works on.
type Options struct {
	BootStorageDir string
	EFIVarDir      string
	SecureBootDir  string
	Payload        *payload.Payload
	UKI            interface {
		Build(ctx context.Context, req publish.UKIRequest) error
	}
	Verifier secureboot.Verifier
	Free     func(dir string) (uint64, error) // free bytes of the file system
	View     *state.View                      // Check only: boot storage as scanned, so that nothing is hashed twice
	Quick    bool                             // Stage only: read no image unless one is due (state.ScanQuick)
	Checked  func()                           // Stage only: called when it has read both images and they are in order; can be nil
	Progress func(step int)                   // called at the start of each of the Steps; can be nil
}

func (o *Options) fill() {
	if o.EFIVarDir == "" {
		o.EFIVarDir = efivar.DefaultDir
	}
	if o.UKI == nil {
		o.UKI = publish.RealUKIBuilder{}
	}
	if o.Verifier == nil {
		o.Verifier = secureboot.SbverifyVerifier{}
	}
	if o.Progress == nil {
		o.Progress = func(int) {}
	}
	if o.Checked == nil {
		o.Checked = func() {}
	}
	if o.Free == nil {
		o.Free = publish.RealDiskSpaceChecker{}.FreeBytes
	}
}

func (o *Options) bs(rel string) string {
	return filepath.Join(o.BootStorageDir, filepath.FromSlash(rel))
}

func sum(b []byte) string {
	s := sha256.Sum256(b)
	return hex.EncodeToString(s[:])
}

func startedFile(slot string) string { return stateDir + "/recovery-" + slot + "-started" }

// RecordStart is what a recovery image does once its early checks passed: it
// leaves its version on boot storage. versionFile is VersionFile; without one
// (not a recovery image) there is nothing to record.
func RecordStart(bootStorage, slot, versionFile string) error {
	b, err := os.ReadFile(versionFile)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	return atomicfile.Write(filepath.Join(bootStorage, filepath.FromSlash(startedFile(slot))), b, 0o644)
}

// started says whether a recovery image of this version has started this machine.
func (o *Options) started(version string) bool {
	for _, slot := range []string{"a", "b"} {
		if b, err := os.ReadFile(o.bs(startedFile(slot))); err == nil && strings.TrimSpace(string(b)) == version {
			return true
		}
	}
	return false
}

// KeyboardFile is Debian's keyboard setting.
const KeyboardFile = "/etc/default/keyboard"

// KeymapFile is where, on boot storage, a recovery image finds the keyboard layout.
// It needs it for the passphrase of an encrypted root, so before it can read KeyboardFile.
const KeymapFile = stateDir + "/recovery-keymap"

// Keymap is the keyboard layout that a file like KeyboardFile sets, as
// recovery/initramfs/keymap takes it: LAYOUT or LAYOUT-VARIANT, with commas between
// several. It is "" when the file is missing or sets none.
func Keymap(file string) (string, error) {
	b, err := os.ReadFile(file)
	if errors.Is(err, os.ErrNotExist) {
		return "", nil
	}
	if err != nil {
		return "", err
	}
	set := map[string]string{}
	for _, l := range strings.Split(string(b), "\n") { // shell assignments
		if k, v, ok := strings.Cut(strings.TrimSpace(l), "="); ok {
			set[k] = strings.Trim(v, `"' `)
		}
	}
	layouts, variants := strings.Split(set["XKBLAYOUT"], ","), strings.Split(set["XKBVARIANT"], ",")
	var names []string
	for i, n := range layouts {
		n = strings.TrimSpace(n)
		if i < len(variants) && strings.TrimSpace(variants[i]) != "" {
			n += "-" + strings.TrimSpace(variants[i])
		}
		if keymapRe.MatchString(n) {
			names = append(names, n)
		}
	}
	return strings.Join(names, ","), nil
}

var keymapRe = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_-]*$`)

// UpdateKeymap leaves the keyboard layout that keyboardFile sets on boot storage. It
// returns the layout when it changed, and "" when there is nothing to do.
func UpdateKeymap(bootStorage, keyboardFile string) (string, error) {
	k, err := Keymap(keyboardFile)
	if err != nil || k == "" {
		return "", err
	}
	p := filepath.Join(bootStorage, filepath.FromSlash(KeymapFile))
	if have, err := os.ReadFile(p); err == nil && string(have) == k+"\n" {
		return "", nil
	}
	return k, atomicfile.Write(p, []byte(k+"\n"), 0o644)
}

func (o *Options) version() (string, error) {
	b, err := os.ReadFile(o.Payload.Path(payload.RecoveryVer))
	if err != nil {
		return "", err
	}
	v := strings.TrimSpace(string(b))
	if v == "" {
		return "", errors.New("the payload's recovery version is empty")
	}
	return v, nil
}

func record(m *manifest.Manifest, slot string) *manifest.Recovery {
	for i := range m.Recovery {
		if m.Recovery[i].Slot == slot {
			return &m.Recovery[i]
		}
	}
	return nil
}

// intact says whether a slot holds what the manifest records.
func (o *Options) intact(r *manifest.Recovery) bool {
	same := func(name, want string) bool {
		if o.View != nil {
			if dir := filepath.Base(filepath.Dir(name)); dir != "Linux" {
				return o.View.BIOSDirs[dir][filepath.Base(name)] == want
			}
			return o.View.UEFIFiles[filepath.Base(name)] == want
		}
		b, err := os.ReadFile(name)
		return err == nil && sum(b) == want
	}
	if r.UEFI != nil {
		name, err := bls.Find(o.bs("EFI/Linux"), "vintner-recovery-"+r.Slot)
		if err != nil || !same(filepath.Join(o.bs("EFI/Linux"), filepath.Base(name)), r.UEFI.SHA256) {
			return false
		}
	}
	if r.BIOS != nil {
		dir := o.bs("vintner/bios/recovery-" + r.Slot)
		for i, want := range []string{r.BIOS.Files.Vmlinuz, r.BIOS.Files.InitrdImg, r.BIOS.Files.SlotCfg} {
			if !same(filepath.Join(dir, biosFiles[i]), want) {
				return false
			}
		}
	}
	return r.UEFI != nil || r.BIOS != nil
}

// plan names the slot to write, or "" and why there is none, in a word of
// updatestate and in words for people.
func (o *Options) plan(m *manifest.Manifest, version string) (slot, word, why string) {
	a, b := record(m, "a"), record(m, "b")
	if a == nil || b == nil {
		return "", updatestate.None, "this installation has no two recovery images: nothing to update"
	}
	aOK, bOK := o.intact(a), o.intact(b)
	switch {
	case !aOK: // B is the one to keep, or there is nothing to lose
		return "a", "", ""
	case !bOK:
		return "b", "", ""
	case a.Version == version && b.Version == version:
		return "", updatestate.Current, "the recovery images are up to date"
	case a.Version == version:
		if o.started(version) {
			return "b", "", ""
		}
		return "", updatestate.Trial, "the recovery image is up to date; the backup keeps the version before it until this one has started once"
	case b.Version == version && !o.started(version):
		return "", updatestate.Trial, "not now: the backup has this version already, and it has not started yet"
	}
	return "a", "", ""
}

// Status says how the recovery images compare with the payload.
func Status(o Options, m *manifest.Manifest) (string, error) {
	o.fill()
	v, err := o.version()
	if err != nil {
		return "", err
	}
	slot, _, why := o.plan(m, v)
	if slot == "" {
		return why, nil
	}
	return o.due(m, slot, v), nil
}

// due says in words why a slot is to be written.
func (o *Options) due(m *manifest.Manifest, slot, v string) string {
	r := record(m, slot)
	if !o.intact(r) {
		return fmt.Sprintf("recovery image %s is damaged: the next shutdown writes it again", slot)
	}
	return fmt.Sprintf("recovery image %s is %s and the package has %s: the next shutdown updates it", slot, r.Version, v)
}

// Check is Status in a form for products. It takes the payload's files from its
// MANIFEST (payload.List) and does not read them.
func Check(o Options, m *manifest.Manifest) (updatestate.Status, error) {
	o.fill()
	v, err := o.version()
	if err != nil {
		return updatestate.Status{}, err
	}
	slot, word, why := o.plan(m, v)
	if slot == "" {
		return updatestate.Status{State: word, Detail: why}, nil
	}
	// The room that Stage asks for, as near as it can be known without the image.
	size := int64(margin)
	r := record(m, slot)
	for _, name := range []string{payload.RecoveryKern, payload.RecoveryInit} {
		st, err := os.Stat(o.Payload.Path(name))
		if err != nil {
			return updatestate.Status{}, err
		}
		if r.UEFI != nil {
			size += st.Size()
		}
		if r.BIOS != nil {
			size += st.Size()
		}
	}
	if free, err := o.Free(o.BootStorageDir); err != nil {
		return updatestate.Status{}, err
	} else if free < uint64(size) {
		return updatestate.Status{State: updatestate.Blocked, Detail: fmt.Sprintf("boot storage has %d MiB free and the update needs %d MiB", free>>20, size>>20)}, nil
	}
	return updatestate.Status{State: updatestate.Waiting, Detail: o.due(m, slot, v), Restart: true}, nil
}

// asked says whether somebody asked for the recovery image at the next boot. It
// then has to be the one that is there, not one that never started.
func (o *Options) asked() bool {
	if _, v, err := efivar.GetString(o.EFIVarDir, "LoaderEntryOneShot", efivar.LoaderInfo); err == nil && strings.HasPrefix(v, "vintner-recovery-") {
		return true
	}
	env, err := grubenv.Read(o.bs("grub/grubenv"))
	if err != nil {
		return false
	}
	v, _ := env.Get(nextboot.GrubVar)
	return v == nextboot.BIOSValue(nextboot.Target{Kind: nextboot.Recovery})
}

// Stage writes the payload's recovery image to one slot, when one is due. It
// returns what it did, in words. The caller holds the publish lock.
func Stage(ctx context.Context, o Options, m *manifest.Manifest) (string, error) {
	o.fill()
	if err := o.tidy(); err != nil {
		return "", err
	}
	v, err := o.version()
	if err != nil {
		return "", err
	}
	if o.Quick {
		if o.View, err = state.ScanQuick(o.BootStorageDir, m); err != nil {
			return "", err
		}
		slot, _, why := o.plan(m, v)
		if slot == "" {
			return why, nil
		}
		// One is due. What is written, and which slot may be, rests on the contents.
		o.View = nil
		if o.Payload, err = payload.Open(o.Payload.Dir); err != nil {
			return "", err
		}
	}
	slot, _, why := o.plan(m, v)
	if slot == "" {
		o.Checked()
		return why, nil
	}
	if o.asked() {
		return "not now: the next boot is meant for the recovery image", nil
	}
	o.Progress(1)
	tmp, err := os.MkdirTemp("", "vintner-recovery")
	if err != nil {
		return "", err
	}
	defer os.RemoveAll(tmp)

	// Everything is prepared first; the slot is touched when nothing is left to fail
	// but the writing itself.
	r := record(m, slot)
	next := manifest.Recovery{Slot: slot, Version: v}
	content := map[string][]byte{} // below nextDir
	if r.UEFI != nil {
		b, err := o.build(ctx, tmp, m, slot, v)
		if err != nil {
			return "", err
		}
		content["uki.efi"] = b
		next.UEFI = &manifest.UEFIFile{Entry: r.UEFI.Entry, SHA256: sum(b), Size: len(b), Signed: r.UEFI.Signed}
	}
	if r.BIOS != nil {
		cfg, err := o.slotCfg(slot)
		if err != nil {
			return "", err
		}
		kernel, err := os.ReadFile(o.Payload.Path(payload.RecoveryKern))
		if err != nil {
			return "", err
		}
		initrd, err := os.ReadFile(o.Payload.Path(payload.RecoveryInit))
		if err != nil {
			return "", err
		}
		content["bios/vmlinuz"], content["bios/initrd.img"], content["bios/slot.cfg"] = kernel, initrd, cfg
		next.BIOS = &manifest.BIOSFiles{Dir: r.BIOS.Dir, Files: manifest.BIOSFilesMap{Vmlinuz: sum(kernel), InitrdImg: sum(initrd), SlotCfg: sum(cfg)}}
	}
	need := uint64(margin)
	for _, b := range content {
		need += uint64(len(b))
	}
	if free, err := o.Free(o.BootStorageDir); err != nil {
		return "", err
	} else if free < need {
		return fmt.Sprintf("not now: boot storage has %d MiB free and the update needs %d MiB", free>>20, need>>20), nil
	}
	o.Progress(2)
	if err := o.write(content); err != nil {
		_ = os.RemoveAll(o.bs(nextDir))
		return "", err
	}
	hit("recovery-written")
	o.Progress(3)
	if r.BIOS != nil {
		if err := o.swapBIOS(slot, m.Tries); err != nil {
			return "", err
		}
	}
	if r.UEFI != nil {
		if err := o.swapUEFI(slot, m.Tries); err != nil {
			return "", err
		}
	}
	hit("recovery-swapped")
	old := r.Version
	*r = next
	if err := manifest.Save(o.bs(stateDir), m); err != nil {
		return "", err
	}
	hit("recovery-recorded")
	if err := os.RemoveAll(o.bs(nextDir)); err != nil {
		return "", err
	}
	o.Checked()
	if old == v {
		return fmt.Sprintf("recovery image %s was damaged and is written again (%s)", slot, v), nil
	}
	return fmt.Sprintf("recovery image %s is now %s (it was %s)", slot, v, old), nil
}

// tidy removes what an interrupted run left. A BIOS slot that was moved away and
// not yet replaced goes back: its slot.cfg holds the product's settings.
func (o *Options) tidy() error {
	for _, slot := range []string{"a", "b"} {
		dir, old := o.bs("vintner/bios/recovery-"+slot), o.bs(nextDir+"/old-"+slot)
		if _, err := os.Stat(dir); !errors.Is(err, os.ErrNotExist) {
			continue
		}
		if _, err := os.Stat(old); err != nil {
			continue
		}
		if err := bls.RenameSync(old, dir); err != nil {
			return err
		}
	}
	return os.RemoveAll(o.bs(nextDir))
}

func (o *Options) write(content map[string][]byte) error {
	for name, b := range content {
		p := o.bs(nextDir + "/" + name)
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			return err
		}
		if err := atomicfile.Write(p, b, 0o644); err != nil {
			return err
		}
		if back, err := os.ReadFile(p); err != nil {
			return err
		} else if !bytes.Equal(back, b) {
			return fmt.Errorf("%s/%s on boot storage is not what was written", nextDir, name)
		}
	}
	return nil
}

// swapBIOS puts the new directory in the place of the slot's. Between the two
// renames the slot is missing, and GRUB goes on to the other one.
func (o *Options) swapBIOS(slot string, tries int) error {
	dir := o.bs("vintner/bios/recovery-" + slot)
	if _, err := os.Stat(dir); err == nil {
		if err := bls.RenameSync(dir, o.bs(nextDir+"/old-"+slot)); err != nil {
			return err
		}
	}
	hit("recovery-bios-away")
	if err := bls.RenameSync(o.bs(nextDir+"/bios"), dir); err != nil {
		return err
	}
	if slot != "a" {
		return nil
	}
	hit("recovery-bios-in")
	name := o.bs("grub/grubenv")
	env, err := grubenv.Read(name)
	if err != nil {
		return err
	}
	env.Set("VINTNER_T_RA", strings.Repeat("x", tries))
	return grubenv.Write(name, env)
}

// swapUEFI renames the new image over the slot's. A has all its tries again.
func (o *Options) swapUEFI(slot string, tries int) error {
	dir, stem := o.bs("EFI/Linux"), "vintner-recovery-"+slot
	name := stem + ".efi"
	if slot == "a" {
		name = fmt.Sprintf("%s+%d-0.efi", stem, tries)
		// The old image takes the name first, so that the rename replaces it and
		// there are never two images of one slot.
		if _, err := bls.Find(dir, stem); err == nil {
			if err := bls.Rearm(dir, stem, tries); err != nil {
				return err
			}
		}
	}
	return bls.RenameSync(o.bs(nextDir+"/uki.efi"), filepath.Join(dir, name))
}

func other(slot string) string {
	if slot == "a" {
		return "b"
	}
	return "a"
}

const backup = " (backup)" // what the installer puts after recovery B's title

// forSlot turns the title and command line of one slot into the other's.
func forSlot(slot, title, cmdline string) (string, string) {
	title = strings.TrimSuffix(title, backup)
	if slot == "b" {
		title += backup
	}
	return title, strings.Replace(cmdline, "vintner.recovery="+other(slot), "vintner.recovery="+slot, 1)
}

func isSlot(cmdline, slot string) bool {
	for _, w := range strings.Fields(cmdline) {
		if w == "vintner.recovery="+slot {
			return true
		}
	}
	return false
}

// build makes the UKI. Its title and command line are the slot's own, which the
// installer chose; a slot that cannot be read takes the other's. With a machine
// key they are taken only from an image that key signed: boot storage is not
// protected, and what is put in here gets signed.
func (o *Options) build(ctx context.Context, tmp string, m *manifest.Manifest, slot, version string) ([]byte, error) {
	signed := manifest.SignedTier(m.SecureBootTier)
	key, cert := "", ""
	if signed {
		key, cert = filepath.Join(o.SecureBootDir, "key.pem"), filepath.Join(o.SecureBootDir, "cert.pem")
	}
	read := func(from string) (title, cmdline string, err error) {
		stem := "vintner-recovery-" + from
		name, err := bls.Find(o.bs("EFI/Linux"), stem)
		if err != nil {
			return "", "", err
		}
		// A copy, so that what is verified is what is read.
		b, err := os.ReadFile(filepath.Join(o.bs("EFI/Linux"), filepath.Base(name)))
		if err != nil {
			return "", "", err
		}
		p := filepath.Join(tmp, "old-"+from+".efi")
		if err := os.WriteFile(p, b, 0o600); err != nil {
			return "", "", err
		}
		if signed {
			if err := o.Verifier.Verify(ctx, p, cert); err != nil {
				return "", "", err
			}
		}
		info, err := uki.Read(p)
		if err != nil {
			return "", "", err
		}
		cmdline = strings.TrimSpace(string(info.Cmdline))
		if !isSlot(cmdline, from) || info.OSRelease["IMAGE_ID"] != stem {
			return "", "", fmt.Errorf("%s is not a recovery image of slot %s", filepath.Base(name), from)
		}
		return info.OSRelease["PRETTY_NAME"], cmdline, nil
	}
	title, cmdline, err := read(slot)
	if err != nil {
		t, c, err2 := read(other(slot))
		if err2 != nil {
			return nil, fmt.Errorf("no recovery image to take the settings from: %w", errors.Join(err, err2))
		}
		title, cmdline = forSlot(slot, t, c)
	}
	osrel, out := filepath.Join(tmp, "osrel"), filepath.Join(tmp, "uki.efi")
	if err := os.WriteFile(osrel, []byte(publish.RecoveryOSRelease(slot, version, title)), 0o600); err != nil {
		return nil, err
	}
	if err := o.UKI.Build(ctx, publish.UKIRequest{
		LinuxPath: o.Payload.Path(payload.RecoveryKern), InitrdPath: o.Payload.Path(payload.RecoveryInit),
		StubPath: o.Payload.Path(payload.Stub), OSReleasePath: osrel, Cmdline: cmdline, OutputPath: out,
		SecureBootKey: key, SecureBootCert: cert,
	}); err != nil {
		return nil, err
	}
	if signed {
		if err := o.Verifier.Verify(ctx, out, cert); err != nil {
			return nil, fmt.Errorf("the signed recovery image: %w", err)
		}
	}
	return os.ReadFile(out)
}

// slotCfg is the slot's slot.cfg, its command line and title for GRUB, as it is;
// a slot without a usable one takes the other's.
func (o *Options) slotCfg(slot string) ([]byte, error) {
	read := func(from string) (string, error) {
		b, err := os.ReadFile(o.bs("vintner/bios/recovery-" + from + "/slot.cfg"))
		if err != nil {
			return "", err
		}
		if !strings.HasPrefix(string(b), "set vintner_cmdline=") || !strings.HasSuffix(string(b), "\n") ||
			!strings.Contains(string(b), "vintner.recovery="+from+" ") {
			return "", fmt.Errorf("the slot.cfg of recovery %s is not one of vintner's", from)
		}
		return string(b), nil
	}
	cfg, err := read(slot)
	if err == nil {
		return []byte(cfg), nil
	}
	cfg, err2 := read(other(slot))
	if err2 != nil {
		return nil, fmt.Errorf("no recovery image to take the settings from: %w", errors.Join(err, err2))
	}
	lines := strings.Split(strings.TrimSuffix(cfg, "\n"), "\n")
	for i, l := range lines {
		if strings.HasPrefix(l, "set vintner_title=") && strings.HasSuffix(l, `"`) {
			t, _ := forSlot(slot, strings.TrimSuffix(l, `"`), "")
			lines[i] = t + `"`
		} else {
			_, lines[i] = forSlot(slot, "", l)
		}
	}
	return []byte(strings.Join(lines, "\n") + "\n"), nil
}
