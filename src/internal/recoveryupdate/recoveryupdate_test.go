// SPDX-License-Identifier: GPL-2.0-or-later

package recoveryupdate

import (
	"bytes"
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/zcomputerwiz/vintner-boot/src/internal/bls"
	"github.com/zcomputerwiz/vintner-boot/src/internal/grubenv"
	"github.com/zcomputerwiz/vintner-boot/src/internal/manifest"
	"github.com/zcomputerwiz/vintner-boot/src/internal/payload"
	"github.com/zcomputerwiz/vintner-boot/src/internal/payload/payloadtest"
	"github.com/zcomputerwiz/vintner-boot/src/internal/publish"
	"github.com/zcomputerwiz/vintner-boot/src/internal/state"
	"github.com/zcomputerwiz/vintner-boot/src/internal/uki"
)

const seal = "SIGNED-BY-THE-MACHINE-KEY"

// pe is the smallest PE file with these sections.
func pe(sections ...[2]string) []byte {
	b := make([]byte, 0x40)
	copy(b, "MZ")
	binary.LittleEndian.PutUint32(b[0x3c:], 0x40)
	b = append(b, "PE\x00\x00"...)
	h := make([]byte, 20)
	binary.LittleEndian.PutUint16(h, 0x8664)
	binary.LittleEndian.PutUint16(h[2:], uint16(len(sections)))
	b = append(b, h...)
	at := len(b) + 40*len(sections)
	var data []byte
	for _, s := range sections {
		sh := make([]byte, 40)
		copy(sh, s[0])
		binary.LittleEndian.PutUint32(sh[8:], uint32(len(s[1])))
		binary.LittleEndian.PutUint32(sh[16:], uint32(len(s[1])))
		binary.LittleEndian.PutUint32(sh[20:], uint32(at+len(data)))
		b, data = append(b, sh...), append(data, s[1]...)
	}
	return append(b, data...)
}

type fakeUKI struct{}

func (fakeUKI) Build(_ context.Context, r publish.UKIRequest) error {
	read := func(p string) string { b, _ := os.ReadFile(p); return string(b) }
	b := pe([2]string{".osrel", read(r.OSReleasePath)}, [2]string{".cmdline", r.Cmdline},
		[2]string{".linux", read(r.LinuxPath)}, [2]string{".initrd", read(r.InitrdPath)})
	if r.SecureBootKey != "" {
		b = append(b, seal...)
	}
	return os.WriteFile(r.OutputPath, b, 0o600)
}

type fakeVerifier struct{}

func (fakeVerifier) Verify(_ context.Context, p, _ string) error {
	if b, err := os.ReadFile(p); err != nil || !bytes.HasSuffix(b, []byte(seal)) {
		return fmt.Errorf("%s is not signed (%v)", p, err)
	}
	return nil
}

type machine struct {
	t        *testing.T
	dir      string
	firmware string
	tier     string
}

func pay(t *testing.T, version string) *payload.Payload {
	t.Helper()
	p, err := payload.Open(payloadtest.Write(t, map[string][]byte{
		payload.RecoveryVer: []byte(version + "\n"), payload.RecoveryKern: []byte("kernel " + version), payload.RecoveryInit: []byte("initrd " + version)}))
	if err != nil {
		t.Fatal(err)
	}
	return p
}

func cmdlineOf(slot string) string {
	return "console=tty0 vintner.recovery=" + slot + " vintner.bootstorage=PARTUUID=x only_" + slot + "=1"
}

func titleOf(slot string) string {
	if slot == "b" {
		return "Rescue $5 (backup)"
	}
	return "Rescue $5"
}

// install makes boot storage as vintner install leaves it, with version v1.
func install(t *testing.T, firmware, tier string) *machine {
	t.Helper()
	x := &machine{t, t.TempDir(), firmware, tier}
	for _, d := range []string{"EFI/Linux", "vintner/state", "vintner/bios/recovery-a", "vintner/bios/recovery-b", "grub"} {
		if err := os.MkdirAll(x.p(d), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	const u = "11111111-2222-3333-4444-555555555555"
	m := &manifest.Manifest{Format: 1, Seq: 1, InstallationID: u, MachineID: strings.Repeat("a", 32), Firmware: firmware, SecureBootTier: tier,
		Root: manifest.Root{PartUUID: u, UUID: u}, BootStorage: manifest.BootStorage{PartUUID: u}, Tries: 3, Retain: 3, NextGeneration: 1,
		Images: []manifest.Image{}}
	if manifest.SignedTier(tier) {
		m.Signing = &manifest.Signing{CertSHA256: strings.Repeat("b", 64)}
	}
	p := pay(t, "v1")
	for _, slot := range []string{"a", "b"} {
		r := manifest.Recovery{Slot: slot, Version: "v1"}
		if firmware != "bios" {
			os.WriteFile(x.p("osrel"), []byte(publish.RecoveryOSRelease(slot, "v1", titleOf(slot))), 0o600)
			name := x.p("EFI/Linux/vintner-recovery-" + map[string]string{"a": "a+3-0", "b": "b"}[slot] + ".efi")
			req := publish.UKIRequest{LinuxPath: p.Path(payload.RecoveryKern), InitrdPath: p.Path(payload.RecoveryInit), OSReleasePath: x.p("osrel"), Cmdline: cmdlineOf(slot), OutputPath: name}
			if m.Signing != nil {
				req.SecureBootKey = "key"
			}
			if err := (fakeUKI{}).Build(context.Background(), req); err != nil {
				t.Fatal(err)
			}
			os.Remove(x.p("osrel"))
			b, _ := os.ReadFile(name)
			r.UEFI = &manifest.UEFIFile{Entry: "vintner-recovery-" + slot, SHA256: sum(b), Size: len(b)}
		}
		if firmware != "uefi" {
			dir := "vintner/bios/recovery-" + slot
			files := [][]byte{[]byte("kernel v1"), []byte("initrd v1"), []byte("set vintner_cmdline=" + publish.GrubQuote(cmdlineOf(slot)) + "\nset vintner_title=" + publish.GrubQuote(titleOf(slot)) + "\n")}
			for i, f := range biosFiles {
				os.WriteFile(x.p(dir+"/"+f), files[i], 0o644)
			}
			r.BIOS = &manifest.BIOSFiles{Dir: "/" + dir, Files: manifest.BIOSFilesMap{Vmlinuz: sum(files[0]), InitrdImg: sum(files[1]), SlotCfg: sum(files[2])}}
		}
		m.Recovery = append(m.Recovery, r)
	}
	env := &grubenv.Env{}
	env.Set("VINTNER_T_RA", "x") // two tries are used up
	if err := grubenv.Create(x.p("grub/grubenv"), env); err != nil {
		t.Fatal(err)
	}
	if err := m.Validate(); err != nil {
		t.Fatal(err)
	}
	if err := manifest.Save(x.p("vintner/state"), m); err != nil {
		t.Fatal(err)
	}
	return x
}

func (x *machine) p(rel string) string { return filepath.Join(x.dir, filepath.FromSlash(rel)) }

func (x *machine) options(p *payload.Payload) Options {
	return Options{BootStorageDir: x.dir, EFIVarDir: x.p("efivars"), SecureBootDir: "/sb", Payload: p, UKI: fakeUKI{}, Verifier: fakeVerifier{},
		Free: func(string) (uint64, error) { return 1 << 30, nil }}
}

func (x *machine) stage(p *payload.Payload) (string, error) {
	x.t.Helper()
	m, err := manifest.Load(x.p("vintner/state"))
	if err != nil {
		x.t.Fatal(err)
	}
	return Stage(context.Background(), x.options(p), m)
}

// starts is the version each loader would start from a slot, or an error for a
// slot that would not start: missing, or with parts of two versions.
func (x *machine) starts(slot string) (string, error) {
	var got []string
	if x.firmware != "bios" {
		name, err := bls.Find(x.p("EFI/Linux"), "vintner-recovery-"+slot)
		if err != nil {
			return "", err
		}
		if x.tier != "none" {
			if err := (fakeVerifier{}).Verify(context.Background(), x.p("EFI/Linux/"+name), ""); err != nil {
				return "", err
			}
		}
		info, err := uki.Read(x.p("EFI/Linux/" + name))
		if err != nil {
			return "", err
		}
		b, _ := os.ReadFile(x.p("EFI/Linux/" + name))
		v := info.Version()
		if !bytes.Contains(b, []byte("kernel "+v)) || !bytes.Contains(b, []byte("initrd "+v)) {
			return "", errors.New("mixed UKI")
		}
		if string(info.Cmdline) != cmdlineOf(slot) || info.OSRelease["PRETTY_NAME"] != titleOf(slot) {
			return "", fmt.Errorf("settings lost: %q %q", info.Cmdline, info.OSRelease["PRETTY_NAME"])
		}
		got = append(got, v)
	}
	if x.firmware != "uefi" {
		var f [3]string
		for i, n := range biosFiles {
			b, err := os.ReadFile(x.p("vintner/bios/recovery-" + slot + "/" + n))
			if err != nil {
				return "", err
			}
			f[i] = string(b)
		}
		v := strings.TrimPrefix(f[0], "kernel ")
		if f[1] != "initrd "+v || !strings.Contains(f[2], cmdlineOf(slot)) || !strings.Contains(f[2], publish.GrubQuote(titleOf(slot))) {
			return "", fmt.Errorf("mixed slot: %q", f)
		}
		got = append(got, v)
	}
	if len(got) == 2 && got[0] != got[1] {
		return "", fmt.Errorf("UEFI has %s and BIOS %s", got[0], got[1])
	}
	return got[0], nil
}

func (x *machine) want(when, a, b string) {
	x.t.Helper()
	m, err := manifest.Load(x.p("vintner/state"))
	if err != nil {
		x.t.Fatal(err)
	}
	o := x.options(nil)
	for slot, v := range map[string]string{"a": a, "b": b} {
		got, err := x.starts(slot)
		if err != nil || got != v {
			x.t.Errorf("%s: slot %s starts %q (%v), want %s", when, slot, got, err, v)
		}
		if r := record(m, slot); r.Version != v || !o.intact(r) {
			x.t.Errorf("%s: the manifest has %s for slot %s, intact %v", when, r.Version, slot, o.intact(r))
		}
	}
	if _, err := os.Stat(x.p(nextDir)); !errors.Is(err, os.ErrNotExist) {
		x.t.Errorf("%s: %s is left", when, nextDir)
	}
}

// check compares what a product is told, from the files and from a scan of them.
func (x *machine) check(p *payload.Payload, want string, restart bool) {
	x.t.Helper()
	m, err := manifest.Load(x.p("vintner/state"))
	if err != nil {
		x.t.Fatal(err)
	}
	v, err := state.Scan(x.dir)
	if err != nil {
		x.t.Fatal(err)
	}
	for _, view := range []*state.View{nil, v} {
		o := x.options(p)
		o.View = view
		if s, err := Check(o, m); err != nil || s.State != want || s.Restart != restart {
			x.t.Errorf("Check: %+v, %v; want %s, restart %v", s, err, want, restart)
		}
	}
}

func (x *machine) recoveryStarts(slot, version string) {
	x.t.Helper()
	f := filepath.Join(x.t.TempDir(), "version")
	os.WriteFile(f, []byte(version+"\n"), 0o644)
	if err := RecordStart(x.dir, slot, f); err != nil {
		x.t.Fatal(err)
	}
}

func each(t *testing.T, f func(t *testing.T, firmware, tier string)) {
	for _, c := range [][2]string{{"uefi", "none"}, {"uefi", "B"}, {"bios", "none"}, {"both", "A"}} {
		t.Run(c[0]+"-"+c[1], func(t *testing.T) { f(t, c[0], c[1]) })
	}
}

func TestSlotsTakeTurns(t *testing.T) {
	each(t, func(t *testing.T, firmware, tier string) {
		x := install(t, firmware, tier)
		v1, v2, v3, v4 := pay(t, "v1"), pay(t, "v2"), pay(t, "v3"), pay(t, "v4")
		step := func(p *payload.Payload, msg, a, b string) {
			t.Helper()
			got, err := x.stage(p)
			if err != nil || !strings.Contains(got, msg) {
				t.Fatalf("%q (%v), want %q", got, err, msg)
			}
			x.want(msg, a, b)
		}
		word := func(p *payload.Payload, want string, restart bool) {
			t.Helper()
			x.check(p, want, restart)
		}
		word(v1, "current", false)
		word(v2, "waiting", true)
		if firmware != "bios" { // the counter starts afresh with the new image
			os.Rename(x.p("EFI/Linux/vintner-recovery-a+3-0.efi"), x.p("EFI/Linux/vintner-recovery-a+0-3.efi"))
		}
		step(v1, "up to date", "v1", "v1")
		step(v2, "image a is now v2 (it was v1)", "v2", "v1")
		if firmware != "bios" {
			if _, err := os.Stat(x.p("EFI/Linux/vintner-recovery-a+3-0.efi")); err != nil {
				t.Error(err)
			}
		}
		if firmware != "uefi" {
			env, err := grubenv.Read(x.p("grub/grubenv"))
			if err != nil {
				t.Fatal(err)
			}
			if v, _ := env.Get("VINTNER_T_RA"); v != "xxx" {
				t.Errorf("recovery A has the tries %q", v)
			}
		}
		step(v2, "until this one has started once", "v2", "v1")
		word(v2, "trial", false)
		step(v3, "image a is now v3", "v3", "v1") // v2 never started: the backup stays
		x.recoveryStarts("a", "v3")
		word(v3, "waiting", true)
		step(v3, "image b is now v3 (it was v1)", "v3", "v3")
		step(v3, "up to date", "v3", "v3")
		step(v4, "image a is now v4", "v4", "v3")
		x.recoveryStarts("b", "v3") // the old backup started, not v4
		step(v4, "until this one has started once", "v4", "v3")
	})
}

// A power cut after any step: slot B is untouched and starts, and the next
// shutdown finishes the update with the settings of slot A kept.
func TestPowerCut(t *testing.T) {
	defer func(f func(string)) { hit = f }(hit)
	each(t, func(t *testing.T, firmware, tier string) {
		cuts := 0
		for n := 1; ; n++ {
			x := install(t, firmware, tier)
			count, at := 0, ""
			hit = func(name string) {
				if count++; count == n {
					at = name
					panic("power cut")
				}
			}
			func() {
				defer func() { _ = recover() }()
				if _, err := x.stage(pay(t, "v2")); err != nil {
					t.Fatal(err)
				}
			}()
			hit = func(string) {}
			if at == "" {
				break
			}
			cuts++
			if v, err := x.starts("b"); err != nil || v != "v1" {
				t.Errorf("cut at %s: the backup starts %q (%v)", at, v, err)
			}
			if v, err := x.starts("a"); err != nil && firmware == "uefi" {
				t.Errorf("cut at %s: slot a starts %q (%v)", at, v, err)
			}
			if msg, err := x.stage(pay(t, "v2")); err != nil {
				t.Errorf("cut at %s: %q %v", at, msg, err)
			}
			x.want("after a cut at "+at, "v2", "v1")
		}
		if want := map[string]int{"uefi": 3, "bios": 5, "both": 5}[firmware]; cuts != want {
			t.Errorf("%d steps were cut, want %d", cuts, want)
		}
	})
}

func TestDamagedSlots(t *testing.T) {
	each(t, func(t *testing.T, firmware, tier string) {
		x := install(t, firmware, tier)
		damageSlot(x, "b") // A works: the backup comes first, although A is old
		if msg, err := x.stage(pay(t, "v2")); err != nil || !strings.Contains(msg, "image b is now v2") {
			t.Fatalf("%q %v", msg, err)
		}
		if v, err := x.starts("a"); err != nil || v != "v1" {
			t.Errorf("slot a starts %q (%v)", v, err)
		}
		// Both would be new and untried: A waits until the backup has started.
		if msg, err := x.stage(pay(t, "v2")); err != nil || !strings.Contains(msg, "has not started yet") {
			t.Errorf("%q %v", msg, err)
		}
		x.recoveryStarts("b", "v2")
		if msg, err := x.stage(pay(t, "v2")); err != nil || !strings.Contains(msg, "image a is now v2") {
			t.Errorf("%q %v", msg, err)
		}

		x = install(t, firmware, tier)
		damageSlot(x, "a")
		damageSlot(x, "b")
		if msg, err := x.stage(pay(t, "v2")); err == nil || !strings.Contains(err.Error(), "settings") {
			t.Errorf("both damaged: %q %v", msg, err)
		}
	})
}

// A slot that takes the other's settings names itself, not the other.
func TestSettingsFromTheOtherSlot(t *testing.T) {
	x := install(t, "both", "none")
	name := x.p("EFI/Linux/vintner-recovery-a+3-0.efi")
	os.WriteFile(name, []byte("rubbish"), 0o644)
	os.WriteFile(x.p("vintner/bios/recovery-a/slot.cfg"), nil, 0o644)
	if msg, err := x.stage(pay(t, "v2")); err != nil {
		t.Fatalf("%q %v", msg, err)
	}
	want := strings.Replace(cmdlineOf("b"), "recovery=b", "recovery=a", 1)
	info, err := uki.Read(name)
	if err != nil || string(info.Cmdline) != want || info.OSRelease["PRETTY_NAME"] != "Rescue $5" || info.SortKey() != "vintner-recovery-a" {
		t.Errorf("%v %q %v", err, info.Cmdline, info.OSRelease)
	}
	cfg, _ := os.ReadFile(x.p("vintner/bios/recovery-a/slot.cfg"))
	if string(cfg) != "set vintner_cmdline="+publish.GrubQuote(want)+"\nset vintner_title="+publish.GrubQuote("Rescue $5")+"\n" {
		t.Errorf("slot.cfg: %s", cfg)
	}
}

// Boot storage is not protected. A command line that somebody put there, with a
// manifest that agrees, must not come back signed with the machine key.
func TestForeignSettingsAreNotSigned(t *testing.T) {
	x := install(t, "uefi", "A")
	m, _ := manifest.Load(x.p("vintner/state"))
	evil := pe([2]string{".osrel", publish.RecoveryOSRelease("a", "v1", "Rescue")}, [2]string{".cmdline", cmdlineOf("a") + " rdinit=/evil"})
	os.WriteFile(x.p("EFI/Linux/vintner-recovery-a+3-0.efi"), evil, 0o644)
	record(m, "a").UEFI.SHA256, record(m, "a").UEFI.Size = sum(evil), len(evil)
	if err := manifest.Save(x.p("vintner/state"), m); err != nil {
		t.Fatal(err)
	}
	if msg, err := x.stage(pay(t, "v2")); err != nil {
		t.Fatalf("%q %v", msg, err)
	}
	b, _ := os.ReadFile(x.p("EFI/Linux/vintner-recovery-a+3-0.efi"))
	if bytes.Contains(b, []byte("evil")) || !bytes.HasSuffix(b, []byte(seal)) {
		t.Error("the foreign command line was signed")
	}
}

func TestNotNow(t *testing.T) {
	x := install(t, "bios", "none")
	env, _ := grubenv.Read(x.p("grub/grubenv"))
	env.Set("VINTNER_NEXT", "recovery")
	if err := grubenv.Write(x.p("grub/grubenv"), env); err != nil {
		t.Fatal(err)
	}
	if msg, err := x.stage(pay(t, "v2")); err != nil || !strings.Contains(msg, "meant for the recovery image") {
		t.Errorf("%q %v", msg, err)
	}
	x.want("asked for", "v1", "v1")

	x = install(t, "uefi", "none")
	os.MkdirAll(x.p("efivars"), 0o755)
	v := []byte{7, 0, 0, 0}
	for _, c := range "vintner-recovery-*\x00" {
		v = append(v, byte(c), 0)
	}
	os.WriteFile(x.p("efivars/LoaderEntryOneShot-4a67b082-0a4c-41cf-b6c7-440b29bb8c4f"), v, 0o644)
	if msg, err := x.stage(pay(t, "v2")); err != nil || !strings.Contains(msg, "meant for the recovery image") {
		t.Errorf("%q %v", msg, err)
	}
	x.want("asked for", "v1", "v1")

	x = install(t, "uefi", "none")
	o := x.options(pay(t, "v2"))
	o.Free = func(string) (uint64, error) { return 4 << 20, nil }
	m, _ := manifest.Load(x.p("vintner/state"))
	if msg, err := Stage(context.Background(), o, m); err != nil || !strings.Contains(msg, "free") {
		t.Errorf("%q %v", msg, err)
	}
	x.want("no room", "v1", "v1")
	if s, err := Check(o, m); err != nil || s.State != "blocked" || s.Restart {
		t.Errorf("Check without room: %+v %v", s, err)
	}
}

func TestRecordStartOutsideARecoveryImage(t *testing.T) {
	dir := t.TempDir()
	if err := RecordStart(dir, "a", filepath.Join(dir, "none")); err != nil {
		t.Error(err)
	}
	if e, _ := os.ReadDir(dir); len(e) != 0 {
		t.Error("something was written")
	}
}

func TestKeymap(t *testing.T) {
	f := filepath.Join(t.TempDir(), "keyboard")
	if k, err := Keymap(f); k != "" || err != nil {
		t.Errorf("no file: %q, %v", k, err)
	}
	for content, want := range map[string]string{
		"# KEYBOARD CONFIGURATION FILE\n\nXKBMODEL=\"pc105\"\nXKBLAYOUT=\"de\"\nXKBVARIANT=\"\"\nXKBOPTIONS=\"\"\n": "de",
		"XKBLAYOUT=de\nXKBVARIANT='nodeadkeys'\n":         "de-nodeadkeys",
		"XKBLAYOUT=\"us,ru\"\nXKBVARIANT=\",phonetic\"\n": "us,ru-phonetic",
		"XKBLAYOUT=\"us,ru\"\n":                           "us,ru",
		"#XKBLAYOUT=\"de\"\n":                             "",
		"XKBLAYOUT=\"\"\n":                                "",
		"XKBLAYOUT=\"../x,fr $(reboot)\"\n":               "",
	} {
		if err := os.WriteFile(f, []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
		if k, err := Keymap(f); k != want || err != nil {
			t.Errorf("%q: %q, %v; want %q", content, k, err, want)
		}
	}
}

func TestUpdateKeymapFollowsTheSetting(t *testing.T) {
	dir, f := t.TempDir(), filepath.Join(t.TempDir(), "keyboard")
	on := filepath.Join(dir, filepath.FromSlash(KeymapFile))
	if err := os.MkdirAll(filepath.Dir(on), 0o755); err != nil {
		t.Fatal(err)
	}
	for _, step := range []struct{ set, changed, have string }{
		{"XKBLAYOUT=de\n", "de", "de\n"},
		{"XKBLAYOUT=de\n", "", "de\n"},
		{"XKBLAYOUT=fr\n", "fr", "fr\n"},
		{"", "", "fr\n"}, // no setting: the last one known stays
	} {
		if err := os.WriteFile(f, []byte(step.set), 0o644); err != nil {
			t.Fatal(err)
		}
		got, err := UpdateKeymap(dir, f)
		if err != nil || got != step.changed {
			t.Errorf("%q: %q, %v; want %q", step.set, got, err, step.changed)
		}
		if b, _ := os.ReadFile(on); string(b) != step.have {
			t.Errorf("%q: boot storage has %q, want %q", step.set, b, step.have)
		}
	}
}

// At most shutdowns Stage reads no image. What it writes still rests on the contents,
// and the images count as checked only when both were read and are in order.
func TestQuickStage(t *testing.T) {
	each(t, func(t *testing.T, firmware, tier string) {
		x := install(t, firmware, tier)
		big := strings.Repeat("x", 100<<10)
		listed := func(version string) *payload.Payload { // with images that are large enough not to be read
			t.Helper()
			p, err := payload.List(payloadtest.Write(t, map[string][]byte{payload.RecoveryVer: []byte(version + "\n"),
				payload.RecoveryKern: []byte("kernel " + big), payload.RecoveryInit: []byte("initrd " + big)}))
			if err != nil {
				t.Fatal(err)
			}
			return p
		}
		p := listed("v1")
		checked := 0
		run := func(quick bool) string {
			t.Helper()
			m, err := manifest.Load(x.p("vintner/state"))
			if err != nil {
				t.Fatal(err)
			}
			o := x.options(p)
			o.Quick, o.Checked = quick, func() { checked++ }
			msg, err := Stage(context.Background(), o, m)
			if err != nil {
				return err.Error()
			}
			return msg
		}
		// Both slots get the large image.
		x.recoveryStarts("a", "v1")
		for _, slot := range []string{"a", "b"} {
			damageSlot(x, slot)
			if msg := run(true); !strings.Contains(msg, "image "+slot+" was damaged") || checked != 1 {
				t.Fatalf("%q, checked %d", msg, checked)
			}
			checked = 0
		}
		// The same size with other contents: only a whole check sees it.
		file := x.p("vintner/bios/recovery-b/initrd.img")
		if firmware != "bios" {
			name, err := bls.Find(x.p("EFI/Linux"), "vintner-recovery-b")
			if err != nil {
				t.Fatal(err)
			}
			file = x.p("EFI/Linux/" + name)
		}
		b, err := os.ReadFile(file)
		if err != nil {
			t.Fatal(err)
		}
		b[len(b)/2] ^= 1
		if err := os.WriteFile(file, b, 0o644); err != nil {
			t.Fatal(err)
		}
		if msg := run(true); !strings.Contains(msg, "up to date") || checked != 0 {
			t.Errorf("quick: %q, checked %d", msg, checked)
		}
		// Somebody asked for the recovery: the damage stays, and so does the check.
		env, err := grubenv.Read(x.p("grub/grubenv"))
		if err != nil {
			t.Fatal(err)
		}
		env.Set("VINTNER_NEXT", "recovery")
		if err := grubenv.Write(x.p("grub/grubenv"), env); err != nil {
			t.Fatal(err)
		}
		if msg := run(false); !strings.Contains(msg, "not now") || checked != 0 {
			t.Errorf("asked for: %q, checked %d", msg, checked)
		}
		env.Unset("VINTNER_NEXT")
		if err := grubenv.Write(x.p("grub/grubenv"), env); err != nil {
			t.Fatal(err)
		}
		// A newer package makes A due, and only then the damage to B is seen: B comes first.
		// The files of the package are checked before one is used.
		p = listed("v2")
		kernel := p.Path(payload.RecoveryKern)
		if err := os.WriteFile(kernel, []byte("broken"), 0o644); err != nil {
			t.Fatal(err)
		}
		if msg := run(true); !strings.Contains(msg, "is not intact") || checked != 0 {
			t.Errorf("a broken package: %q, checked %d", msg, checked)
		}
		if err := os.WriteFile(kernel, []byte("kernel "+big), 0o644); err != nil {
			t.Fatal(err)
		}
		if msg := run(true); !strings.Contains(msg, "image b is now v2") || checked != 1 {
			t.Errorf("a newer package: %q, checked %d", msg, checked)
		}
	})
}

func damageSlot(x *machine, slot string) {
	if name, err := bls.Find(x.p("EFI/Linux"), "vintner-recovery-"+slot); err == nil {
		os.WriteFile(x.p("EFI/Linux/"+name), []byte("rubbish"), 0o644)
	}
	os.RemoveAll(x.p("vintner/bios/recovery-" + slot))
}
