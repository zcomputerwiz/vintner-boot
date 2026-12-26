// SPDX-License-Identifier: GPL-2.0-or-later

package loaderupdate

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/zcomputerwiz/vintner-boot/src/internal/efivar"
	"github.com/zcomputerwiz/vintner-boot/src/internal/payload"
	"github.com/zcomputerwiz/vintner-boot/src/internal/payload/payloadtest"
	"github.com/zcomputerwiz/vintner-boot/src/internal/state"
)

// signer appends a mark, as sbsign appends a signature.
type signer struct{}

var mark = []byte("\nSIGNED")

func (signer) Sign(_ context.Context, in, out, _, _ string) error {
	b, err := os.ReadFile(in)
	if err != nil {
		return err
	}
	return os.WriteFile(out, append(b, mark...), 0o644)
}

type verifier struct{}

func (verifier) Verify(_ context.Context, f, _ string) error {
	if b, err := os.ReadFile(f); err != nil || !bytes.HasSuffix(b, mark) {
		return errors.New("not signed")
	}
	return nil
}

// pe is a minimal PE32+ header, which samePE needs, with a text in it.
func pe(text string) []byte {
	b := make([]byte, 0x200)
	b[0x3c] = 0x40
	b[0x40+24], b[0x40+25] = 0x0b, 0x02
	return append(b, text...)
}

// machine is an installed system: an ESP, a firmware and the packages.
type machine struct {
	t    *testing.T
	o    Options
	tier string
	good map[string]bool // systemd-boot files (as signed) that start
	old  uint16          // vintner's own boot entry

	beforeConfirm func()
}

func newPayload(t *testing.T, version string) *payload.Payload {
	t.Helper()
	p, err := payload.Open(payloadtest.Write(t, map[string][]byte{
		payload.SystemdBoot: pe("systemd-boot " + version), payload.Shim: pe("shim " + version), payload.MokManager: pe("mok " + version)}))
	if err != nil {
		t.Fatal(err)
	}
	return p
}

func newMachine(t *testing.T, tier string) *machine {
	t.Helper()
	m := &machine{t: t, tier: tier, good: map[string]bool{}}
	m.o = Options{ESPDir: t.TempDir(), EFIVarDir: t.TempDir(), StateFile: filepath.Join(t.TempDir(), "lib", "loader-update.json"),
		Tier: tier, Payload: newPayload(t, "1"), Signer: signer{}, Verifier: verifier{},
		Free:       func(string) (uint64, error) { return 1 << 30, nil },
		MachineKey: func() (string, error) { return state.KeyEnrolled, nil }}
	c, err := m.o.content(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	for _, f := range files(tier) {
		for _, p := range []string{mainDir + "/" + f.name, removableDir + "/" + f.removable} {
			os.MkdirAll(filepath.Dir(m.o.esp(p)), 0o755)
			if err := os.WriteFile(m.o.esp(p), c[f.name], 0o644); err != nil {
				t.Fatal(err)
			}
		}
	}
	dp, err := efivar.DevicePath(efivar.PartitionRef{Number: 1, FirstLBA: 2048, Sectors: 2048, Signature: "b558256e-e822-4787-9bd2-c4c47dfb54d9"}, efivar.VintnerEntryPath(tier))
	if err != nil {
		t.Fatal(err)
	}
	if m.old, _, err = efivar.SetFirstBootEntry(m.o.EFIVarDir, efivar.VintnerDescription, dp); err != nil {
		t.Fatal(err)
	}
	m.works("1")
	return m
}

// works says that systemd-boot of this version starts on the machine.
func (m *machine) works(version string) { m.good["systemd-boot "+version] = true }

func (m *machine) version(dir string) string {
	all := files(m.tier)
	name := all[len(all)-1].name
	if dir == removableDir {
		name = all[len(all)-1].removable
	}
	b, err := os.ReadFile(m.o.esp(dir + "/" + name))
	if err != nil {
		return "missing"
	}
	return strings.TrimSuffix(string(b[0x200:]), string(mark))
}

// power is one power-on: the firmware takes BootNext, once, or the first entry of
// BootOrder. It says whether the loader started; if it did not, the person turns
// the machine off and on again.
func (m *machine) power() bool {
	m.t.Helper()
	dir, n := mainDir, m.old
	next, ok, err := efivar.BootNext(m.o.EFIVarDir)
	if err != nil {
		m.t.Fatal(err)
	}
	if ok {
		if err := efivar.ClearBootNext(m.o.EFIVarDir, next); err != nil {
			m.t.Fatal(err)
		}
		if t, found, _ := m.o.trialEntry(); found && t == next {
			dir, n = nextDir, next
		}
	}
	efivar.Set(m.o.EFIVarDir, "BootCurrent", efivar.GlobalVariable, 6, []byte{byte(n), byte(n >> 8)})
	return m.good[m.version(dir)]
}

// boot powers the machine on until a loader starts, and confirms.
func (m *machine) boot() string {
	m.t.Helper()
	for i := 0; !m.power(); i++ {
		if i == 1 {
			m.t.Fatalf("two power-ons in a row did not start: main %s, next %s", m.version(mainDir), m.version(nextDir))
		}
	}
	if m.beforeConfirm != nil {
		m.beforeConfirm()
	}
	msg, err := Confirm(m.o)
	if err != nil {
		m.t.Fatalf("Confirm: %v", err)
	}
	return msg
}

// is checks what a product is told.
func (m *machine) is(want string, restart bool) {
	m.t.Helper()
	if s, err := Check(m.o); err != nil || s.State != want || s.Restart != restart {
		m.t.Errorf("Check: %+v, %v; want %s, restart %v", s, err, want, restart)
	}
}

func (m *machine) shutdown() (string, bool) {
	m.t.Helper()
	msg, changed, err := Stage(context.Background(), m.o)
	if err != nil {
		m.t.Fatalf("Stage: %v", err)
	}
	return msg, changed
}

// clean checks that nothing of a trial is left.
func (m *machine) clean(what, version string) {
	m.t.Helper()
	if got := m.version(mainDir); got != "systemd-boot "+version {
		m.t.Errorf("%s: the ESP has %q, want version %s", what, got, version)
	}
	if got := m.version(removableDir); got != "systemd-boot "+version {
		m.t.Errorf("%s: the removable path has %q, want version %s", what, got, version)
	}
	if _, err := os.Stat(m.o.esp(nextDir)); !os.IsNotExist(err) {
		m.t.Errorf("%s: %s is still there", what, nextDir)
	}
	if half, _ := filepath.Glob(m.o.esp("EFI/*/.*")); len(half) != 0 {
		m.t.Errorf("%s: left over: %v", what, half)
	}
	entries, _ := efivar.BootEntries(m.o.EFIVarDir)
	if len(entries) != 1 || entries[0].Number != m.old {
		m.t.Errorf("%s: boot entries %v", what, entries)
	}
	if order, _ := efivar.BootOrder(m.o.EFIVarDir); len(order) != 1 || order[0] != m.old {
		m.t.Errorf("%s: BootOrder %v", what, order)
	}
	if _, ok, _ := efivar.BootNext(m.o.EFIVarDir); ok {
		m.t.Errorf("%s: BootNext is still set", what)
	}
}

// halfWritten leaves what a power cut in the middle of the next write leaves on the ESP.
func (m *machine) halfWritten(step string) {
	if step != "loader-promote" && step != "loader-copy" {
		return
	}
	for _, f := range files(m.tier) {
		for _, p := range []string{mainDir + "/." + f.name, removableDir + "/." + f.removable} {
			if err := os.WriteFile(m.o.esp(p+"-123456789"), []byte("half"), 0o644); err != nil {
				m.t.Fatal(err)
			}
		}
	}
}

func tiers(t *testing.T, f func(t *testing.T, tier string)) {
	for _, tier := range []string{"none", "A", "B"} {
		t.Run("tier "+tier, func(t *testing.T) { f(t, tier) })
	}
}

func TestAnUpdateThatWorksIsPutInPlaceAfterItsTrial(t *testing.T) {
	tiers(t, func(t *testing.T, tier string) {
		m := newMachine(t, tier)
		if msg, changed := m.shutdown(); changed || !strings.Contains(msg, "up to date") {
			t.Fatalf("without an update: %q", msg)
		}
		m.is("current", false)
		m.o.Payload = newPayload(t, "2")
		m.is("waiting", true)
		m.works("2")
		if _, changed := m.shutdown(); !changed {
			t.Fatal("the update was not prepared")
		}
		m.is("trial", true)
		m.beforeConfirm = func() { m.is("trial", false) }
		if m.version(mainDir) != "systemd-boot 1" || m.version(removableDir) != "systemd-boot 1" {
			t.Fatal("Stage touched the loader that works")
		}
		if order, _ := efivar.BootOrder(m.o.EFIVarDir); len(order) != 1 || order[0] != m.old {
			t.Fatalf("Stage changed BootOrder: %v", order)
		}
		if msg := m.boot(); !strings.Contains(msg, "in place") {
			t.Errorf("Confirm: %q", msg)
		}
		m.clean("after the trial", "2")
		m.is("current", false)
		if msg, changed := m.shutdown(); changed || !strings.Contains(msg, "up to date") {
			t.Errorf("after the update: %q", msg)
		}
	})
}

func TestAnUpdateThatDoesNotStartIsGivenUp(t *testing.T) {
	tiers(t, func(t *testing.T, tier string) {
		m := newMachine(t, tier)
		m.o.Payload = newPayload(t, "2") // version 2 does not start
		m.shutdown()
		m.beforeConfirm = func() { m.is("failed", false) }
		if msg := m.boot(); !strings.Contains(msg, "did not start") {
			t.Errorf("Confirm: %q", msg)
		}
		m.is("failed", false)
		m.beforeConfirm = nil
		m.clean("after the failure", "1")
		if msg, changed := m.shutdown(); changed || !strings.Contains(msg, "not tried again") {
			t.Errorf("the same update again: %q", msg)
		}
		m.o.Retry = true
		if _, changed := m.shutdown(); !changed {
			t.Error("--retry did not prepare it")
		}
		m.o.Retry = false
		m.boot()
		m.o.Payload = newPayload(t, "3") // the next package is another update
		m.works("3")
		m.shutdown()
		m.boot()
		m.clean("after the next package", "3")
	})
}

// A power cut after any step leaves a machine that starts at the next power-on or
// the one after it, and that ends with a complete loader and nothing left over.
func TestAPowerCutAfterAnyStep(t *testing.T) {
	defer func() { hit = func(string) {} }()
	type cut struct{}
	for _, starts := range []bool{true, false} {
		tiers(t, func(t *testing.T, tier string) {
			for at := 1; ; at++ {
				m := newMachine(t, tier)
				m.o.Payload = newPayload(t, "2")
				if starts {
					m.works("2")
				}
				n, where := 0, ""
				hit = func(name string) {
					if n++; n == at {
						where = name
						m.halfWritten(name)
						panic(cut{})
					}
				}
				run := func(f func()) (cutHere bool) {
					defer func() {
						if r := recover(); r != nil {
							if _, ok := r.(cut); !ok {
								panic(r)
							}
							cutHere = true
						}
					}()
					f()
					return false
				}
				if !run(func() { m.shutdown() }) {
					run(func() { m.boot() })
				}
				if where == "" {
					if at < 5 {
						t.Fatalf("only %d steps", at-1)
					}
					break // every step was cut once
				}
				what := fmt.Sprintf("cut after step %d (%s), the update starts: %v", at, where, starts)
				for i := 0; i < 3; i++ {
					m.boot()
					m.shutdown()
				}
				m.boot()
				want := "1"
				if starts {
					want = "2"
				}
				m.clean(what, want)
			}
		})
	}
}

func TestStageLeavesTheMachineAloneWhenItCannotFallBackOrFinish(t *testing.T) {
	for name, c := range map[string]struct {
		set  func(m *machine)
		want string
	}{
		"no room":               {func(m *machine) { m.o.Free = func(string) (uint64, error) { return 1 << 10, nil } }, "KiB free"},
		"key not enrolled":      {func(m *machine) { m.o.MachineKey = func() (string, error) { return state.KeyPending, nil } }, "machine key is pending"},
		"another one-time boot": {func(m *machine) { efivar.SetBootNext(m.o.EFIVarDir, 7) }, "another entry"},
		"no entry of its own":   {func(m *machine) { efivar.DeleteBootEntry(m.o.EFIVarDir, m.old) }, "no boot entry"},
	} {
		m := newMachine(t, "B")
		m.o.Payload = newPayload(t, "2")
		c.set(m)
		msg, changed := m.shutdown()
		if changed || !strings.Contains(msg, c.want) {
			t.Errorf("%s: %q", name, msg)
		}
		if _, err := os.Stat(m.o.esp(nextDir)); !os.IsNotExist(err) {
			t.Errorf("%s: files were written", name)
		}
		if name == "another one-time boot" { // passes by itself
			m.is("waiting", true)
		} else {
			m.is("blocked", false)
		}
	}
}

// Another system's loader in the removable path stays, also when its shim is the
// same file as vintner's.
func TestTheRemovablePathOfAnotherSystemIsLeftAlone(t *testing.T) {
	m := newMachine(t, "B")
	other := m.o.esp(removableDir + "/grubx64.efi")
	os.WriteFile(other, []byte("another Debian's GRUB"), 0o644)
	shim, _ := os.ReadFile(m.o.esp(removableDir + "/BOOTX64.EFI"))
	m.o.Payload = newPayload(t, "2")
	m.works("2")
	m.shutdown()
	m.boot()
	if b, _ := os.ReadFile(other); string(b) != "another Debian's GRUB" {
		t.Error("another system's grubx64.efi was replaced")
	}
	if b, _ := os.ReadFile(m.o.esp(removableDir + "/BOOTX64.EFI")); !bytes.Equal(b, shim) {
		t.Error("another system's shim was replaced")
	}
	if m.version(mainDir) != "systemd-boot 2" {
		t.Error("vintner's own loader was not updated")
	}
}

func TestSamePE(t *testing.T) {
	a := pe("one")
	signed := append(bytes.Clone(a), mark...)
	signed[0x40+24+64] = 9      // checksum
	signed[0x40+24+112+32] = 77 // where the signature is
	if !samePE(a, signed) {
		t.Error("the signed copy is not recognised")
	}
	if samePE(pe("two"), signed) || samePE(a, a[:len(a)-1]) || samePE([]byte("x"), []byte("xy")) {
		t.Error("another program is taken for the same")
	}
}
