// SPDX-License-Identifier: GPL-2.0-or-later

// Package biosloader replaces GRUB on a BIOS machine with the one of a newer
// vintner-platform package (docs/loader-update.md, "BIOS").
//
// The BIOS Boot Partition has two halves, a and b. The boot sector starts one of
// them. Stage writes the new loader to the other half, never to the one in use,
// and leaves a request in grubenv. The old loader removes the request and then
// starts the new one, through a boot sector of its own at the end of that half.
// So a loader that hangs is started only once. After a healthy boot that came
// through the new loader, Confirm lets the boot sector of the disk point at it.
package biosloader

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
	"path/filepath"
	"strconv"
	"strings"

	"github.com/zcomputerwiz/vintner-boot/src/internal/atomicfile"
	"github.com/zcomputerwiz/vintner-boot/src/internal/gpt"
	"github.com/zcomputerwiz/vintner-boot/src/internal/grubenv"
	"github.com/zcomputerwiz/vintner-boot/src/internal/payload"
	"github.com/zcomputerwiz/vintner-boot/src/internal/testpoint"
	"github.com/zcomputerwiz/vintner-boot/src/internal/updatestate"
)

const (
	// Steps is how many steps Stage has when it prepares an update: building, writing.
	Steps = 2
	// DefaultStateFile remembers the update between boots.
	DefaultStateFile = "/var/lib/vintner/bios-loader-update.json"
	// EnableFile switches the updates on. Without it Stage is not to be called.
	EnableFile = "/etc/vintner/bios-loader-update"
	// GrubVar is the request for one start: the sector that grub.cfg chainloads.
	GrubVar = "VINTNER_LOADER"
	// Token is the kernel command line option that names the half of the loader
	// that started this boot. Only a loader that can try another one sets it.
	Token = "vintner.loader="

	ss = 512
	// The parts of GRUB's boot sector: its code, and where the address of the core image is.
	codeStart, codeEnd = 0x5a, 0x1b8
	addrOffset         = 0x5c
)

// hit marks a step after which a power cut is tested. Tests replace it.
var hit = testpoint.Hit

// Phases of an update.
const (
	Staged    = "staged"    // the new loader is being written; nothing asks for it
	Armed     = "armed"     // the next boot starts it once
	Promoting = "promoting" // it booted well; the boot sector is being pointed at it
	Failed    = "failed"    // the boot that was to start it did not come through it
)

// State is the content of the state file.
type State struct {
	Update string `json:"update"` // identifies the loader and its grub.cfg
	Phase  string `json:"phase"`
	Slot   string `json:"slot,omitempty"` // the half it is in
	Core   string `json:"core,omitempty"` // SHA-256 of the core image as written
	Config string `json:"config,omitempty"`
}

// Disk is the whole disk. All accesses are whole sectors.
type Disk interface {
	io.ReaderAt
	io.WriterAt
	Sync() error
}

// Options is what an update works on.
type Options struct {
	BootStorageDir string
	Disk           Disk
	Partition      gpt.Partition // the BIOS Boot Partition
	Cmdline        string        // of the running kernel
	StateFile      string
	Payload        *payload.Payload
	// Build returns the core image of the payload for a half (install.BuildCore).
	Build    func(ctx context.Context, slot string) ([]byte, error)
	Retry    bool // stage an update that failed before
	Progress func(step int)
}

func (o *Options) fill() {
	if o.StateFile == "" {
		o.StateFile = DefaultStateFile
	}
	if o.Progress == nil {
		o.Progress = func(int) {}
	}
}

func sum(b []byte) string {
	s := sha256.Sum256(b)
	return hex.EncodeToString(s[:])
}

func other(slot string) string {
	if slot == "a" {
		return "b"
	}
	return "a"
}

// ConfigFile is the grub.cfg of a half, below boot storage.
func ConfigFile(slot string) string {
	if slot == "b" {
		return "grub/grub-b.cfg"
	}
	return "grub/grub.cfg"
}

// EarlyConfig returns the configuration built into the core image of a half: it
// finds boot storage by its FAT volume serial, sets the prefix to its /grub
// directory and says which half this is. Half b then reads its own grub.cfg.
func EarlyConfig(fatUUID, slot string) string {
	s := "search --no-floppy --fs-uuid --set=root " + fatUUID + "\nset prefix=($root)/grub\nset vintner_loader=" + slot + "\n"
	if slot != "a" {
		s += "normal ($root)/" + ConfigFile(slot) + "\n"
	}
	return s
}

// half is a half of the BIOS Boot Partition: the core image is at its start and
// a boot sector that starts it is its last sector.
type half struct{ first, sectors uint64 }

func (h half) bootSector() uint64 { return h.first + h.sectors - 1 }

// halves divides the partition. The second half starts at a multiple of 4096
// bytes, so that a disk with such physical sectors has none that holds both.
func halves(p gpt.Partition) map[string]half {
	mid := (p.FirstLBA + (p.LastLBA+1-p.FirstLBA)/2) &^ 7
	return map[string]half{
		"a": {p.FirstLBA, mid - p.FirstLBA},
		"b": {mid, p.LastLBA + 1 - mid},
	}
}

// PatchCore pads a core image to whole sectors and writes into its first sector
// where the rest of it is, when it starts at sector lba.
func PatchCore(core []byte, lba uint64) ([]byte, error) {
	if len(core) < ss {
		return nil, fmt.Errorf("the core image is %d bytes", len(core))
	}
	c := append([]byte(nil), core...)
	c = append(c, make([]byte, (ss-len(c)%ss)%ss)...)
	n := len(c)/ss - 1
	if n > 0xFFFF {
		return nil, fmt.Errorf("core.img is %d sectors; the boot blocklist holds at most 65536", n+1)
	}
	binary.LittleEndian.PutUint64(c[0x1f4:], lba+1)
	binary.LittleEndian.PutUint16(c[0x1fc:], uint16(n))
	return c, nil
}

// PatchBootSector puts GRUB's boot.img into a boot sector and points it at the
// core image at sector lba. It leaves the disk signature and the partition table alone.
func PatchBootSector(sector, bootImg []byte, lba uint64) {
	copy(sector[0:3], bootImg[0:3])
	copy(sector[codeStart:codeEnd], bootImg[codeStart:codeEnd])
	binary.LittleEndian.PutUint64(sector[addrOffset:], lba)
	sector[0x66], sector[0x67] = 0x90, 0x90
}

// Running returns the half of the loader that started this boot, or "" when it
// was installed without the support for updates.
func Running(cmdline string) string {
	for _, f := range strings.Fields(cmdline) {
		if v, ok := strings.CutPrefix(f, Token); ok && (v == "a" || v == "b") {
			return v
		}
	}
	return ""
}

func (o *Options) sector(lba uint64) ([]byte, error) {
	b := make([]byte, ss)
	_, err := o.Disk.ReadAt(b, int64(lba)*ss)
	return b, err
}

// active returns the half that the disk's boot sector starts, and the core image
// in it. It fails when the boot sector is not vintner's, or the image is not
// inside its half: then nobody knows which sectors are free.
func (o *Options) active() (slot string, core []byte, err error) {
	mbr, err := o.sector(0)
	if err != nil {
		return "", nil, err
	}
	addr := binary.LittleEndian.Uint64(mbr[addrOffset:])
	for s, h := range halves(o.Partition) {
		if h.first != addr {
			continue
		}
		core, err := o.coreAt(h)
		return s, core, err
	}
	return "", nil, errors.New("the boot sector does not start a loader of vintner")
}

func (o *Options) coreAt(h half) ([]byte, error) {
	first, err := o.sector(h.first)
	if err != nil {
		return nil, err
	}
	n := uint64(binary.LittleEndian.Uint16(first[0x1fc:])) + 1
	if binary.LittleEndian.Uint64(first[0x1f4:]) != h.first+1 || n >= h.sectors {
		return nil, errors.New("the loader in the BIOS Boot Partition is not where vintner puts it")
	}
	core := make([]byte, n*ss)
	_, err = o.Disk.ReadAt(core, int64(h.first)*ss)
	return core, err
}

func (o *Options) bs(rel string) string {
	return filepath.Join(o.BootStorageDir, filepath.FromSlash(rel))
}

func (o *Options) envPath() string { return o.bs("grub/grubenv") }

// request returns the value of GrubVar, "" when nothing is asked for.
func (o *Options) request() (string, error) {
	env, err := grubenv.Read(o.envPath())
	if err != nil {
		return "", err
	}
	v, _ := env.Get(GrubVar)
	return v, nil
}

func (o *Options) setRequest(v string) error {
	env, err := grubenv.Read(o.envPath())
	if err != nil {
		return err
	}
	if have, ok := env.Get(GrubVar); have == v && ok == (v != "") {
		return nil
	}
	if v == "" {
		env.Unset(GrubVar)
	} else {
		env.Set(GrubVar, v)
	}
	return grubenv.Write(o.envPath(), env)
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

// NoSupport is what Stage and Status say about a loader from before the support.
const NoSupport = "the boot loader of this machine was installed without support for updates and is left alone"

// installed compares the loader in use with the payload's. id identifies the
// payload's, for the state file.
func (o *Options) installed(ctx context.Context) (slot string, same bool, id string, err error) {
	slot, have, err := o.active()
	if err != nil {
		return "", false, "", err
	}
	img, err := o.Build(ctx, slot)
	if err != nil {
		return "", false, "", err
	}
	want, err := PatchCore(img, halves(o.Partition)[slot].first)
	if err != nil {
		return "", false, "", err
	}
	cfg, err := os.ReadFile(o.Payload.Path(payload.GrubCfg))
	if err != nil {
		return "", false, "", err
	}
	haveCfg, err := os.ReadFile(o.bs(ConfigFile(slot)))
	if err != nil {
		return "", false, "", err
	}
	return slot, bytes.Equal(want, have) && bytes.Equal(cfg, haveCfg), sum([]byte(sum(img) + sum(cfg))), nil
}

// Status says whether the loader is up to date; it changes nothing.
func Status(ctx context.Context, o Options) (string, error) {
	o.fill()
	if Running(o.Cmdline) == "" {
		return NoSupport, nil
	}
	_, same, _, err := o.installed(ctx)
	if err != nil {
		return "", err
	}
	st, err := LoadState(o.StateFile)
	if err != nil {
		return "", err
	}
	msg := "the boot loader is older than the installed package"
	if same {
		msg = "the boot loader is up to date"
	}
	if st != nil {
		msg += "; update: " + st.Phase
	}
	return msg, nil
}

// Check says how far the update is, for products; it changes nothing.
func Check(ctx context.Context, o Options) (updatestate.Status, error) {
	o.fill()
	none := updatestate.Status{}
	running := Running(o.Cmdline)
	if running == "" {
		return updatestate.Status{State: updatestate.Off, Detail: NoSupport}, nil
	}
	st, err := LoadState(o.StateFile)
	if err != nil {
		return none, err
	}
	_, same, id, err := o.installed(ctx)
	if err != nil {
		return none, err
	}
	given := updatestate.Status{State: updatestate.Failed, Detail: "the new boot loader did not start this machine: the old one stays"}
	if st != nil {
		req, err := o.request()
		if err != nil {
			return none, err
		}
		switch {
		case st.Phase == Promoting || (st.Phase != Failed && running == st.Slot):
			return updatestate.Status{State: updatestate.Trial, Detail: "the new boot loader started this machine; a healthy boot puts it in place"}, nil
		case st.Phase == Armed && req != "" && st.Update == id:
			return updatestate.Status{State: updatestate.Trial, Detail: "the next boot tries the new boot loader once", Restart: true}, nil
		case st.Phase == Armed && req == "" && st.Update == id: // Confirm has yet to write it down
			return given, nil
		}
	}
	switch {
	case same:
		return updatestate.Status{State: updatestate.Current}, nil
	case st != nil && st.Phase == Failed && st.Update == id:
		return given, nil
	}
	return updatestate.Status{State: updatestate.Waiting, Detail: "the boot loader is older than the installed package: the next restart tries the new one", Restart: true}, nil
}

// Stage writes the payload's loader to the half that is not in use and asks for
// one start at the next boot. It returns what it did, in words.
func Stage(ctx context.Context, o Options) (msg string, err error) {
	o.fill()
	running := Running(o.Cmdline)
	if running == "" {
		return NoSupport, nil
	}
	st, err := LoadState(o.StateFile)
	if err != nil {
		return "", err
	}
	if st != nil && st.Phase == Promoting {
		return "an update that booted well is not in place yet: the next healthy boot finishes it", nil
	}
	slot, same, id, err := o.installed(ctx)
	if err != nil {
		return "", err
	}
	if slot != running {
		return "not now: the boot loader in place has not started the machine yet", nil
	}
	req, err := o.request()
	if err != nil {
		return "", err
	}
	if st != nil && st.Phase == Armed && st.Update == id && req != "" {
		return "the update is ready already: the next boot tries it", nil
	}
	if same {
		// An update that was prepared is not wanted any more (an older package again).
		if req != "" || (st != nil && st.Phase != Failed) {
			if err := o.drop(); err != nil {
				return "", err
			}
		}
		return "the boot loader is up to date", nil
	}
	if st != nil && st.Phase == Failed && st.Update == id && !o.Retry {
		return "this update did not start before and is not tried again (--retry does)", nil
	}
	env, err := grubenv.Read(o.envPath())
	if err != nil {
		return "", err
	}
	if v, _ := env.Get("VINTNER_NEXT"); v != "" {
		return "not now: the next boot is meant for something else (" + v + ")", nil
	}

	o.Progress(1)
	spare := other(slot)
	h := halves(o.Partition)[spare]
	img, err := o.Build(ctx, spare)
	if err != nil {
		return "", err
	}
	core, err := PatchCore(img, h.first)
	if err != nil {
		return "", err
	}
	if uint64(len(core)/ss) >= h.sectors {
		return fmt.Sprintf("not now: the loader is %d KiB and half of the BIOS Boot Partition %d KiB", len(core)>>10, h.sectors/2), nil
	}
	lba := strconv.FormatUint(h.bootSector(), 10)
	env.Set(GrubVar, lba)
	if env.EncodedLen() > ss {
		return "not now: grubenv has no room for the request", nil
	}
	bootImg, err := os.ReadFile(o.Payload.Path(payload.GrubDir + "/boot.img"))
	if err != nil {
		return "", err
	}
	if len(bootImg) != ss {
		return "", fmt.Errorf("boot.img is %d bytes, not %d", len(bootImg), ss)
	}
	cfg, err := os.ReadFile(o.Payload.Path(payload.GrubCfg))
	if err != nil {
		return "", err
	}

	o.Progress(2)
	// Nothing may ask for the half while it is being written.
	if err := o.setRequest(""); err != nil {
		return "", err
	}
	st = &State{Update: id, Phase: Staged, Slot: spare, Core: sum(core), Config: sum(cfg)}
	if err := o.save(st); err != nil {
		return "", err
	}
	defer func() {
		if err != nil { // leave the machine as it was; the half in use was not touched
			_ = o.drop()
		}
	}()
	// Without its boot sector the half cannot be started: it goes first and comes last.
	if err := o.write(h, h.bootSector(), make([]byte, ss)); err != nil {
		return "", err
	}
	if err := atomicfile.Write(o.bs(ConfigFile(spare)), cfg, 0o644); err != nil {
		return "", err
	}
	hit("bios-loader-config")
	if err := o.write(h, h.first, core); err != nil {
		return "", err
	}
	hit("bios-loader-core")
	boot := make([]byte, ss)
	boot[510], boot[511] = 0x55, 0xAA
	PatchBootSector(boot, bootImg, h.first)
	if err := o.write(h, h.bootSector(), boot); err != nil {
		return "", err
	}
	if err := o.check(st); err != nil {
		return "", err
	}
	hit("bios-loader-written")
	// The request first, then the phase: a power cut in between leaves "staged", and
	// Confirm promotes a trial that booted or prepares the update again.
	if err := o.setRequest(lba); err != nil {
		return "", err
	}
	hit("bios-loader-request")
	st.Phase = Armed
	if err := o.save(st); err != nil {
		return "", err
	}
	hit("bios-loader-armed")
	return "a new boot loader is ready: the next boot tries it once (half " + spare + ")", nil
}

// drop forgets an update that is not in place: nothing asks for its half any more.
func (o *Options) drop() error {
	if err := o.setRequest(""); err != nil {
		return err
	}
	if err := os.Remove(o.StateFile); err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	return nil
}

// write writes whole sectors into a half and flushes them. It is the only
// function that writes to the partition, and refuses the half that the boot
// sector starts and anything outside h.
func (o *Options) write(h half, lba uint64, b []byte) error {
	slot, _, err := o.active()
	if err != nil {
		return err
	}
	if halves(o.Partition)[slot] == h {
		return errors.New("refused to write to the loader in use")
	}
	if len(b)%ss != 0 || lba < h.first || lba+uint64(len(b)/ss) > h.first+h.sectors {
		return errors.New("refused to write outside the free half of the BIOS Boot Partition")
	}
	if _, err := o.Disk.WriteAt(b, int64(lba)*ss); err != nil {
		return err
	}
	return o.Disk.Sync()
}

// check reads the new loader and its grub.cfg back.
func (o *Options) check(st *State) error {
	h, ok := halves(o.Partition)[st.Slot]
	if !ok {
		return fmt.Errorf("%s: unknown half %q", o.StateFile, st.Slot)
	}
	core, err := o.coreAt(h)
	if err != nil {
		return err
	}
	if sum(core) != st.Core {
		return errors.New("the new loader in the BIOS Boot Partition is not what was written")
	}
	cfg, err := os.ReadFile(o.bs(ConfigFile(st.Slot)))
	if err != nil {
		return err
	}
	if sum(cfg) != st.Config {
		return fmt.Errorf("%s is not what was written", ConfigFile(st.Slot))
	}
	return nil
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
		req, err := o.request()
		if err != nil {
			return "", err
		}
		switch {
		case Running(o.Cmdline) == st.Slot:
			st.Phase = Promoting
			if err := o.save(st); err != nil {
				return "", err
			}
			hit("bios-loader-promoting")
		case req != "" && st.Phase == Armed:
			return "a new boot loader waits for the next boot", nil // no boot since Stage
		}
	}
	switch st.Phase {
	case Staged: // interrupted before anything asked for it
		if err := o.drop(); err != nil {
			return "", err
		}
		return "an interrupted boot loader update was removed; it is prepared again at the next shutdown", nil
	case Armed:
		if err := o.setRequest(""); err != nil {
			return "", err
		}
		st.Phase = Failed
		if err := o.save(st); err != nil {
			return "", err
		}
		return "the new boot loader did not start this machine: the old one stays (vintner loader-update stage --retry tries it again)", nil
	case Promoting:
		if err := o.check(st); err != nil { // the old loader is still the one that starts
			if slot, _, aerr := o.active(); aerr == nil && slot != st.Slot {
				return "the new boot loader was damaged before it was in place; it is prepared again at the next shutdown (" + err.Error() + ")", o.drop()
			}
		}
		if err := o.promote(st); err != nil {
			return "", err
		}
	default:
		return "", fmt.Errorf("%s: unknown phase %q", o.StateFile, st.Phase)
	}
	return "the new boot loader works and is in place", o.drop()
}

// promote lets the boot sector start the half of the update. Only the address in
// it changes, in one write of one sector. The old loader stays in its half.
func (o *Options) promote(st *State) error {
	if err := o.check(st); err != nil {
		return err
	}
	slot, _, err := o.active()
	if err != nil {
		return err
	}
	if slot != st.Slot {
		mbr, err := o.sector(0)
		if err != nil {
			return err
		}
		if mbr[510] != 0x55 || mbr[511] != 0xAA {
			return errors.New("the boot sector has no 0x55AA signature")
		}
		binary.LittleEndian.PutUint64(mbr[addrOffset:], halves(o.Partition)[st.Slot].first)
		if _, err := o.Disk.WriteAt(mbr, 0); err != nil {
			return fmt.Errorf("write the boot sector: %w", err)
		}
		if err := o.Disk.Sync(); err != nil {
			return fmt.Errorf("flush the boot sector: %w", err)
		}
		if back, err := o.sector(0); err != nil || !bytes.Equal(back, mbr) {
			return fmt.Errorf("the boot sector does not read back as written (%v)", err)
		}
	}
	hit("bios-loader-switched")
	return nil
}
