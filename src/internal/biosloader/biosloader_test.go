// SPDX-License-Identifier: GPL-2.0-or-later

package biosloader

import (
	"bytes"
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"github.com/zcomputerwiz/vintner-boot/src/internal/gpt"
	"github.com/zcomputerwiz/vintner-boot/src/internal/gpt/gpttest"
	"github.com/zcomputerwiz/vintner-boot/src/internal/grubenv"
	"github.com/zcomputerwiz/vintner-boot/src/internal/payload"
	"github.com/zcomputerwiz/vintner-boot/src/internal/payload/payloadtest"
)

var bp = gpt.Partition{FirstLBA: 2048, LastLBA: 6143}

// guard is a disk that fails the test when a write touches the loader that the
// boot sector starts, or anything outside the partition but the boot sector.
type guard struct {
	*gpttest.Disk
	t      *testing.T
	writes int
}

func (g *guard) WriteAt(p []byte, off int64) (int, error) {
	g.writes++
	lba, n := uint64(off/ss), uint64(len(p)/ss)
	cur := make([]byte, ss)
	g.ReadAt(cur, 0)
	if off%ss != 0 || len(p)%ss != 0 {
		g.t.Errorf("a write of %d bytes at %d", len(p), off)
	}
	if lba == 0 {
		new := append([]byte(nil), p...)
		copy(new[addrOffset:addrOffset+8], cur[addrOffset:addrOffset+8])
		if n != 1 || !bytes.Equal(new, cur) {
			g.t.Error("more than the address in the boot sector changed")
		}
		return g.Disk.WriteAt(p, off)
	}
	start := binary.LittleEndian.Uint64(cur[addrOffset:])
	if lba < bp.FirstLBA || lba+n > bp.LastLBA+1 || (lba < start+2048 && lba+n > start) {
		g.t.Errorf("wrote sectors %d to %d while the loader in use starts at %d", lba, lba+n-1, start)
	}
	return g.Disk.WriteAt(p, off)
}

type machine struct {
	t     *testing.T
	dir   string
	state string
	disk  *guard
	o     Options
	hangs bool // the new loader never reaches a kernel
}

func pay(t *testing.T, cfg string) *payload.Payload {
	t.Helper()
	p, err := payload.Open(payloadtest.Write(t, map[string][]byte{payload.GrubCfg: []byte(cfg)}))
	if err != nil {
		t.Fatal(err)
	}
	return p
}

// core is a core image of a version: over one sector, with the half in it.
func build(version string) func(context.Context, string) ([]byte, error) {
	return func(_ context.Context, slot string) ([]byte, error) {
		return bytes.Repeat([]byte(version+slot), 700), nil
	}
}

func newMachine(t *testing.T) *machine {
	t.Helper()
	d := gpttest.Image(nil, 1<<16)
	m := &machine{t: t, dir: t.TempDir(), state: filepath.Join(t.TempDir(), "s", "state.json"), disk: &guard{Disk: d, t: t}}
	img, _ := build("one")(context.Background(), "a")
	core, err := PatchCore(img, bp.FirstLBA)
	if err != nil {
		t.Fatal(err)
	}
	d.WriteAt(core, int64(bp.FirstLBA)*ss)
	mbr := make([]byte, ss)
	d.ReadAt(mbr, 0)
	PatchBootSector(mbr, payloadtest.Content("bios/i386-pc/boot.img"), bp.FirstLBA)
	d.WriteAt(mbr, 0)
	os.MkdirAll(filepath.Join(m.dir, "grub"), 0o755)
	os.WriteFile(filepath.Join(m.dir, "grub/grub.cfg"), []byte("cfg one"), 0o644)
	env := &grubenv.Env{}
	env.Set("VINTNER_ORDER", "1")
	if err := grubenv.Create(filepath.Join(m.dir, "grub/grubenv"), env); err != nil {
		t.Fatal(err)
	}
	m.o = Options{BootStorageDir: m.dir, Disk: m.disk, Partition: bp, StateFile: m.state, Payload: pay(t, "cfg one"), Build: build("one")}
	m.boot()
	return m
}

func (m *machine) pkg(version string) {
	m.o.Payload, m.o.Build = pay(m.t, "cfg "+version), build(version)
}

func (m *machine) request() string { m.t.Helper(); v, err := m.o.request(); m.must(err); return v }
func (m *machine) must(err error) {
	m.t.Helper()
	if err != nil {
		m.t.Fatal(err)
	}
}

// starts reads what a boot sector at lba starts: the half and the loader's version.
func (m *machine) starts(lba uint64) (slot, version string) {
	b := make([]byte, ss)
	m.disk.ReadAt(b, int64(lba)*ss)
	if b[510] != 0x55 || b[511] != 0xAA {
		return "", ""
	}
	addr := binary.LittleEndian.Uint64(b[addrOffset:])
	m.disk.ReadAt(b, int64(addr)*ss)
	for s, h := range halves(bp) {
		if h.first == addr && binary.LittleEndian.Uint64(b[0x1f4:]) == addr+1 {
			cfg, _ := os.ReadFile(filepath.Join(m.dir, ConfigFile(s)))
			v := string(b[:3])
			if string(cfg) != "cfg "+v {
				m.t.Errorf("half %s has loader %q with grub.cfg %q", s, v, cfg)
			}
			if b[3] != s[0] {
				m.t.Errorf("half %s holds the loader built for %c", s, b[3])
			}
			return s, v
		}
	}
	m.t.Errorf("a boot sector starts sector %d", addr)
	return "", ""
}

// boot does what the BIOS and grub.cfg do, and returns the loader that started
// the kernel; "" when the new one hangs.
func (m *machine) boot() (version string) {
	m.t.Helper()
	slot, version := m.starts(0)
	if req := m.request(); req != "" {
		m.must(m.o.setRequest(""))
		lba, err := strconv.ParseUint(req, 10, 64)
		m.must(err)
		if s, v := m.starts(lba); s != "" {
			if m.hangs {
				return ""
			}
			slot, version = s, v
		}
	}
	m.o.Cmdline = "root=UUID=1 vintner.image=os-1 " + Token + slot
	return version
}

func (m *machine) stage(want string) {
	m.t.Helper()
	msg, err := Stage(context.Background(), m.o)
	if err != nil || !strings.Contains(msg, want) {
		m.t.Fatalf("stage: %q %v, want %q", msg, err, want)
	}
}

func (m *machine) confirm(want string) {
	m.t.Helper()
	msg, err := Confirm(m.o)
	if err != nil || !strings.Contains(msg, want) || (want == "") != (msg == "") {
		m.t.Fatalf("confirm: %q %v, want %q", msg, err, want)
	}
}

// is checks what a product is told.
func (m *machine) is(want string, restart bool) {
	m.t.Helper()
	if s, err := Check(context.Background(), m.o); err != nil || s.State != want || s.Restart != restart {
		m.t.Fatalf("Check: %+v, %v; want %s, restart %v", s, err, want, restart)
	}
}

func (m *machine) booted(want string) {
	m.t.Helper()
	if got := m.boot(); got != want {
		m.t.Fatalf("booted %q, want %q", got, want)
	}
}

func TestUpdateIsTriedOnceAndThenPutInPlace(t *testing.T) {
	m := newMachine(t)
	m.confirm("")
	m.stage("up to date")
	// Three updates: the halves take turns.
	old := "one"
	for _, v := range []string{"two", "tri", "for"} {
		m.is("current", false)
		m.pkg(v)
		m.is("waiting", true)
		m.stage("the next boot tries it once")
		m.is("trial", true)
		if _, now := m.starts(0); now != old {
			t.Fatalf("the boot sector starts %q before the trial", now)
		}
		m.stage("ready already")
		m.confirm("waits for the next boot")
		m.booted(v)
		if m.request() != "" {
			t.Fatal("the request is still there")
		}
		m.is("trial", false)
		m.confirm("works and is in place")
		m.is("current", false)
		m.stage("up to date")
		m.booted(v)
		m.confirm("")
		m.stage("up to date")
		old = v
	}
}

func TestALoaderThatHangsIsGivenUp(t *testing.T) {
	m := newMachine(t)
	m.pkg("two")
	m.stage("tries it once")
	m.hangs = true
	m.booted("")
	m.booted("one") // off and on
	m.is("failed", false)
	m.confirm("the old one stays")
	m.is("failed", false)
	m.booted("one")
	m.confirm("")
	m.stage("not tried again")
	m.o.Retry = true
	m.hangs = false
	m.stage("tries it once")
	m.booted("two")
	m.confirm("in place")
	// A newer package is tried without --retry.
	m = newMachine(t)
	m.pkg("two")
	m.stage("tries it once")
	m.hangs = true
	m.booted("")
	m.booted("one")
	m.confirm("the old one stays")
	m.pkg("tri")
	m.stage("tries it once")
}

// The new loader started, but the system it started was not healthy: Confirm did
// not run on that boot. The next power-on comes through the old loader.
func TestAnUnhealthyTrialIsGivenUp(t *testing.T) {
	m := newMachine(t)
	m.pkg("two")
	m.stage("tries it once")
	m.booted("two")
	m.booted("one")
	m.confirm("the old one stays")
}

func TestALoaderWithoutTheSupportIsLeftAlone(t *testing.T) {
	m := newMachine(t)
	m.pkg("two")
	m.o.Cmdline = "root=UUID=1 vintner.image=os-1"
	before := m.disk.writes
	m.stage(NoSupport)
	if m.disk.writes != before || m.request() != "" {
		t.Error("something was written")
	}
	if _, err := os.Stat(filepath.Join(m.dir, "grub/grub-b.cfg")); err == nil {
		t.Error("a second grub.cfg was written")
	}
}

func TestNotNow(t *testing.T) {
	m := newMachine(t)
	m.pkg("two")
	before := m.disk.writes
	// Somebody else's boot sector.
	mbr := make([]byte, ss)
	m.disk.ReadAt(mbr, 0)
	other := append([]byte(nil), mbr...)
	binary.LittleEndian.PutUint64(other[addrOffset:], 34)
	m.disk.Disk.WriteAt(other, 0)
	if msg, err := Stage(context.Background(), m.o); err == nil {
		t.Errorf("a foreign boot sector: %q", msg)
	}
	m.disk.Disk.WriteAt(mbr, 0)
	// A request for the next boot.
	env, _ := grubenv.Read(m.o.envPath())
	env.Set("VINTNER_NEXT", "recovery")
	m.must(grubenv.Write(m.o.envPath(), env))
	m.stage("meant for something else")
	env.Unset("VINTNER_NEXT")
	// No room in grubenv.
	env.Set("X", strings.Repeat("x", 512-env.EncodedLen()-10))
	m.must(grubenv.Write(m.o.envPath(), env))
	m.stage("no room")
	env.Unset("X")
	m.must(grubenv.Write(m.o.envPath(), env))
	// Too large for a half.
	m.o.Build = func(_ context.Context, slot string) ([]byte, error) { return make([]byte, 2048*ss), nil }
	m.stage("half of the BIOS Boot Partition")
	if m.disk.writes != before {
		t.Error("something was written")
	}
}

func TestAnOlderPackageWithdrawsThePreparedUpdate(t *testing.T) {
	m := newMachine(t)
	m.pkg("two")
	m.stage("tries it once")
	m.pkg("one")
	m.stage("up to date")
	m.booted("one")
	m.confirm("")
}

func TestADamagedNewLoaderIsNotPutInPlace(t *testing.T) {
	m := newMachine(t)
	m.pkg("two")
	m.stage("tries it once")
	m.booted("two")
	m.disk.WriteAt(make([]byte, ss), int64(halves(bp)["b"].first+1)*ss)
	m.confirm("damaged")
	if _, v := m.starts(0); v != "one" {
		t.Errorf("the boot sector starts %q", v)
	}
	m.booted("one")
	m.stage("tries it once")
}

type cut struct{}

// A power cut after any step: the machine always starts, never with a loader that
// was not whole, and in the end the update is in place.
func TestPowerCuts(t *testing.T) {
	defer func(f func(string)) { hit = f }(hit)
	points := map[string]bool{}
	hit = func(p string) { points[p] = true }
	m := newMachine(t)
	m.pkg("two")
	m.stage("")
	m.booted("two")
	m.confirm("in place")
	if len(points) != 7 {
		t.Fatalf("points %v", points)
	}
	for p := range points {
		t.Run(p, func(t *testing.T) {
			m := newMachine(t)
			m.pkg("two")
			done := false
			hit = func(at string) {
				if at == p && !done {
					done = true
					panic(cut{})
				}
			}
			step := func(f func() (string, error)) {
				defer func() {
					if r := recover(); r != nil {
						if _, ok := r.(cut); !ok {
							panic(r)
						}
					}
				}()
				_, err := f()
				m.must(err)
			}
			for i := 0; i < 4; i++ {
				if v := m.boot(); v != "one" && v != "two" {
					t.Fatalf("boot %d: %q", i, v)
				}
				cutBefore := done
				step(func() (string, error) { return Confirm(m.o) })
				if done && !cutBefore {
					continue // no shutdown after a power cut
				}
				step(func() (string, error) { return Stage(context.Background(), m.o) })
			}
			if !done {
				t.Fatal("the cut did not happen")
			}
			m.booted("two")
			if _, v := m.starts(0); v != "two" {
				t.Errorf("in the end the boot sector starts %q", v)
			}
		})
	}
}

// A write error at any point leaves the loader in use and no request.
func TestWriteErrors(t *testing.T) {
	for n := 1; n <= 3; n++ {
		m := newMachine(t)
		m.pkg("two")
		m.o.Disk = &failing{guard: m.disk, left: n - 1}
		if msg, err := Stage(context.Background(), m.o); err == nil {
			t.Fatalf("write %d: %q", n, msg)
		}
		if m.request() != "" {
			t.Errorf("write %d: a request is left", n)
		}
		m.booted("one")
	}
}

type failing struct {
	*guard
	left int
}

func (f *failing) WriteAt(p []byte, off int64) (int, error) {
	if f.left == 0 {
		return 0, errors.New("I/O error")
	}
	f.left--
	return f.guard.WriteAt(p, off)
}

func TestHalves(t *testing.T) {
	for _, p := range []gpt.Partition{bp, {FirstLBA: 34, LastLBA: 2081}, {FirstLBA: 2048, LastLBA: 4095}, {FirstLBA: 40, LastLBA: 4099}} {
		h := halves(p)
		a, b := h["a"], h["b"]
		if a.first != p.FirstLBA || b.first%8 != 0 || a.first+a.sectors != b.first || b.first+b.sectors != p.LastLBA+1 || a.sectors < 1000 || b.sectors < 1000 {
			t.Errorf("%s: %+v", fmt.Sprint(p.FirstLBA, "-", p.LastLBA), h)
		}
	}
}

// A trial that only a boot through the old loader finishes: the new one is in place,
// but has not started this boot, so the half to write to next is not known to work.
func TestNoNewUpdateBeforeTheLoaderInPlaceHasStarted(t *testing.T) {
	m := newMachine(t)
	m.pkg("two")
	m.stage("tries it once")
	m.booted("two")
	st, err := LoadState(m.state)
	m.must(err)
	st.Phase = Promoting
	m.o.fill()
	m.must(m.o.save(st)) // a power cut here
	m.booted("one")
	m.confirm("works and is in place")
	before := m.disk.writes
	m.pkg("tri")
	m.stage("has not started the machine yet")
	if m.disk.writes != before {
		t.Error("something was written")
	}
	m.booted("two")
	m.stage("tries it once")
}
