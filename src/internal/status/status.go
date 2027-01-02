// SPDX-License-Identifier: GPL-2.0-or-later

// Package status builds the machine-readable status of an installation (WO-0010
// 4.5, D-F): the generations, the image that booted, how many boots of it failed
// before this one, health, tier and firmware. It only reads. Products build
// their screens on it ("Windows did not start successfully", Last Known Good
// Configuration), so the JSON field names are a contract (docs/status.md).
package status

import (
	"os"
	"slices"
	"sort"
	"strconv"
	"strings"

	"github.com/zcomputerwiz/vintner-boot/src/internal/bls"
	"github.com/zcomputerwiz/vintner-boot/src/internal/dkms"
	"github.com/zcomputerwiz/vintner-boot/src/internal/efivar"
	"github.com/zcomputerwiz/vintner-boot/src/internal/manifest"
	"github.com/zcomputerwiz/vintner-boot/src/internal/nextboot"
	"github.com/zcomputerwiz/vintner-boot/src/internal/secureboot"
	"github.com/zcomputerwiz/vintner-boot/src/internal/state"
	"github.com/zcomputerwiz/vintner-boot/src/internal/updatestate"
	"github.com/zcomputerwiz/vintner-boot/src/internal/variants"
)

// Format is the version of the JSON layout. Fields are only ever added within a
// format.
const Format = 1

// ImageToken is the command-line token the BIOS loader adds to every image it
// boots: "os-<gen>", "recovery-a" or "recovery-b". The kernel then tells which
// image booted even after the bless service has cleared VINTNER_BOOTED.
const ImageToken = "vintner.image="

// Kinds of boot.
const (
	KindGeneration = "generation"
	KindVariant    = "variant"
	KindRecovery   = "recovery"
	KindUnknown    = "unknown"
)

// Report is the status.
type Report struct {
	Format         int    `json:"format"`
	Firmware       string `json:"firmware"`        // what the installation supports: uefi, bios or both
	BootedFirmware string `json:"booted_firmware"` // what this boot came through: uefi or bios
	SecureBootTier string `json:"secure_boot_tier"`
	SecureBoot     *bool  `json:"secure_boot"` // enabled now; null where there is no such variable (BIOS)
	// MachineKey says whether the firmware (tier A) or shim (tier B) trusts the
	// machine key: state.KeyEnrolled, KeyPending, KeyMissing or KeyUnknown. Null in
	// a tier without one.
	MachineKey *string `json:"machine_key"`
	Modules    Modules `json:"modules"`
	Drivers    Drivers `json:"drivers"`
	Tries      int     `json:"tries"`

	Generations  []Generation `json:"generations"`
	NewestGood   *int         `json:"newest_good"`   // newest GOOD generation
	PreviousGood *int         `json:"previous_good"` // what "next-boot previous-good" would boot
	Recovery     []Recovery   `json:"recovery"`

	Booted Booted `json:"booted"`

	Updates Updates `json:"updates"`
	Restart Restart `json:"restart"`

	Health  []string `json:"health"`
	Healthy bool     `json:"healthy"`
	// ContentsChecked says whether the images on boot storage were read and compared
	// with their records. If not, Health rests on their names and sizes.
	ContentsChecked bool `json:"contents_checked"`
}

// Updates says how far the installed package's recovery image and boot loader are.
type Updates struct {
	Recovery updatestate.Status `json:"recovery"`
	Loader   updatestate.Status `json:"loader"`
}

// Restart says whether something waits for a restart, and what.
type Restart struct {
	Needed  bool     `json:"needed"`
	Reasons []string `json:"reasons"` // Restart* words
}

// Why a restart is needed. Words are only ever added.
const (
	RestartImage    = "image"    // a newer image than the running one is what boots next, and has not booted good
	RestartRecovery = "recovery" // updates.recovery waits
	RestartLoader   = "loader"   // updates.loader waits, or its trial does
)

// Modules says whether out-of-tree kernel modules (DKMS) can load.
type Modules struct {
	SigEnforce *bool  `json:"sig_enforce"` // the kernel refuses unsigned modules; null if unreadable
	OutOfTree  string `json:"out_of_tree"` // "allowed", "blocked" or "unknown"
	// RequiresSignature says that only modules signed with the machine key load:
	// Secure Boot is on (the kernel is locked down and enforces signatures). Null
	// where it is not known.
	RequiresSignature *bool  `json:"requires_signature"`
	Reason            string `json:"reason,omitempty"`
}

// Drivers says which drivers DKMS did not build for a kernel that matters. They are no
// Health finding: the installation is in order, and the kernel starts without them.
type Drivers struct {
	Missing []MissingDriver `json:"missing"`
}

// MissingDriver is a driver that is not installed for the kernel that runs, for the one
// that boots next, or (neither Running nor Next) for a newer one that is installed but
// has no image: Debian's hooks publish none when a driver does not build.
type MissingDriver struct {
	Name    string `json:"name"`
	Version string `json:"version"`
	ABI     string `json:"abi"`
	Running bool   `json:"running"`
	Next    bool   `json:"next"`
	Reason  string `json:"reason"` // the dkms.Reason* words
	Detail  string `json:"detail"` // a sentence for people
}

// Generation is one recorded image.
type Generation struct {
	Generation int       `json:"generation"`
	State      string    `json:"state"`
	Stale      bool      `json:"stale"`
	Date       string    `json:"date"`    // publish day, UTC, YYYY-MM-DD
	Created    string    `json:"created"` // RFC 3339
	ABI        string    `json:"abi"`
	Package    string    `json:"package,omitempty"`
	Version    string    `json:"version,omitempty"`
	TriesLeft  *int      `json:"tries_left"` // from the boot counter; null if there is none or it cannot be read
	FirstGood  string    `json:"first_good,omitempty"`
	LastGood   string    `json:"last_good,omitempty"`
	Variants   []Variant `json:"variants"`
}

// Variant is a declared extra entry of a generation.
type Variant struct {
	ID    string `json:"id"`
	Title string `json:"title"`
}

// Recovery is a recovery image.
type Recovery struct {
	Slot    string `json:"slot"`
	Version string `json:"version"`
}

// Booted describes the image this boot started.
type Booted struct {
	// Kind is generation, variant, recovery, or unknown when the boot did not
	// come from a vintner entry (or the firmware does not say which).
	Kind       string `json:"kind"`
	Generation *int   `json:"generation"`
	Variant    string `json:"variant,omitempty"`
	Slot       string `json:"slot,omitempty"` // a or b, for recovery
	// FailedAttempts is how many boots of this image failed since it last booted
	// good, not counting this boot. The loader has already counted this boot
	// when it started it, and "vintner bless" re-arms the counter only after
	// boot-complete.target, so the number is right early in boot, before the
	// display manager starts. For a variant it is the count of its generation's
	// ordinary image (a variant counts nothing itself). Null where there is no
	// counter to read: recovery B, or an image the loader did not count.
	FailedAttempts *int `json:"failed_attempts"`
	// Entry is the loader's name for the entry (UEFI: LoaderEntrySelected).
	Entry string `json:"entry,omitempty"`
	// IsNewestGood tells whether this boot is the newest GOOD generation: false
	// after a fallback to an older one. Null unless Kind is generation.
	IsNewestGood *bool `json:"is_newest_good"`
	// FellBack tells whether a newer generation than this one used up its tries
	// without booting good, so that the loader went back to this one. A product
	// shows its "did not start successfully" screen for it: FailedAttempts is 0
	// here, because this generation was good. It stays true until a newer
	// generation than the failed one is published, and vintner keeps no record of
	// whether the product has shown the screen. Null unless Kind is generation or
	// variant.
	FellBack *bool `json:"fell_back"`
	// FellBackFrom is the newest generation that failed (it is newer than this one),
	// null unless FellBack.
	FellBackFrom *int `json:"fell_back_from"`
	// FellBackAttempts is how many tries that generation used, null unless
	// FellBack or when its counter cannot be read.
	FellBackAttempts *int `json:"fell_back_attempts"`
}

// Inputs is what the status reads besides the manifest and boot storage.
type Inputs struct {
	Manifest *manifest.Manifest
	View     *state.View // boot storage as scanned
	// Cmdline is the running kernel's command line.
	Cmdline string
	// IsUEFI says whether this boot came through UEFI (the efivars directory exists).
	IsUEFI        bool
	EfivarsDir    string
	SecureBootDir string
	// SigEnforcePath is the kernel's module.sig_enforce parameter; empty means the default.
	SigEnforcePath string
	// DKMSDropIn is the DKMS configuration vintner install wrote for the signed
	// tiers; empty means secureboot.DKMSDropIn.
	DKMSDropIn string
	// Updates is what updatestate says; an empty word becomes updatestate.None.
	Updates Updates
	// RootDir is the running system, whose DKMS records are read; empty reads none.
	RootDir string
	// NewestKernel gives the newest installed kernel of the same flavour as abi.
	NewestKernel func(abi string) string
	// Reports are findings of reconciliation, added to the health report.
	Reports []string
}

// DefaultSigEnforce is where the kernel says whether it enforces module signatures.
const DefaultSigEnforce = "/sys/module/module/parameters/sig_enforce"

// Build makes the report.
func Build(in Inputs) *Report {
	m := in.Manifest
	r := &Report{
		Format:         Format,
		Firmware:       m.Firmware,
		BootedFirmware: "bios",
		SecureBootTier: m.SecureBootTier,
		Tries:          m.Tries,
		Generations:    []Generation{},
		Recovery:       []Recovery{},
	}
	efivars := in.EfivarsDir
	if efivars == "" {
		efivars = efivar.DefaultDir
	}
	if in.IsUEFI {
		r.BootedFirmware = "uefi"
		sb := efivar.SecureBootEnabled(efivars)
		r.SecureBoot = &sb
	}
	if key, _ := state.MachineKey(m.SecureBootTier, in.EfivarsDir, in.SecureBootDir, in.IsUEFI); key != "" {
		r.MachineKey = &key // why it is unknown is in the health report
	}
	r.Modules = modules(r.SecureBoot, in.SigEnforcePath, m, in.DKMSDropIn)

	for _, img := range m.Images {
		g := Generation{
			Generation: img.Generation,
			State:      img.State,
			Stale:      img.Stale,
			Created:    img.Created,
			Date:       day(img.Created),
			ABI:        img.Kernel.ABI,
			Variants:   []Variant{},
			TriesLeft:  triesLeft(in, img.Generation),
		}
		if img.Kernel.Package != nil {
			g.Package = *img.Kernel.Package
		}
		if img.Kernel.Version != nil {
			g.Version = *img.Kernel.Version
		}
		if img.FirstGood != nil {
			g.FirstGood = *img.FirstGood
		}
		if img.LastGood != nil {
			g.LastGood = *img.LastGood
		}
		for _, v := range img.Variants {
			g.Variants = append(g.Variants, Variant{ID: v.ID, Title: v.Title})
		}
		r.Generations = append(r.Generations, g)
		if img.State == "GOOD" && (r.NewestGood == nil || img.Generation > *r.NewestGood) {
			g := img.Generation
			r.NewestGood = &g
		}
	}
	// Newest first, as a product lists them.
	sort.Slice(r.Generations, func(i, j int) bool { return r.Generations[i].Generation > r.Generations[j].Generation })
	if g, err := nextboot.PreviousGood(m); err == nil {
		r.PreviousGood = &g
	}
	for _, rec := range m.Recovery {
		r.Recovery = append(r.Recovery, Recovery{Slot: rec.Slot, Version: rec.Version})
	}

	r.Booted = booted(in)
	if r.Booted.Kind == KindGeneration && r.Booted.Generation != nil {
		is := r.NewestGood != nil && *r.NewestGood == *r.Booted.Generation
		r.Booted.IsNewestGood = &is
	}
	if (r.Booted.Kind == KindGeneration || r.Booted.Kind == KindVariant) && r.Booted.Generation != nil {
		fellBack(r)
	}

	r.Updates = in.Updates
	for _, u := range []*updatestate.Status{&r.Updates.Recovery, &r.Updates.Loader} {
		if u.State == "" {
			u.State = updatestate.None
		}
	}
	next := bootsNext(in, r)
	r.Restart = restart(r, next)
	r.Drivers = drivers(in, r, next)

	r.Health = append([]string{}, in.Reports...)
	r.Health = append(r.Health, state.CheckHealth(m, in.View, in.EfivarsDir, in.SecureBootDir, in.IsUEFI)...)
	r.Healthy = len(r.Health) == 0
	r.ContentsChecked = in.View != nil && !in.View.Quick
	return r
}

// bootsNext is the generation that boots next by default, nil when that is not known
// or when no generation is running (a recovery boot).
func bootsNext(in Inputs, r *Report) *Generation {
	if runningGeneration(r) == nil || in.View == nil {
		return nil
	}
	inv := &nextboot.Inventory{ConfFiles: in.View.LoaderEntries, Env: in.View.GrubEnv}
	for name := range in.View.UEFIFiles {
		inv.UEFIFiles = append(inv.UEFIFiles, name)
	}
	next, err := nextboot.BootsNext(in.IsUEFI, inv)
	if err != nil {
		return nil
	}
	return r.generation(next)
}

// runningGeneration is the generation that this boot started, itself or a variant.
func runningGeneration(r *Report) *Generation {
	if (r.Booted.Kind != KindGeneration && r.Booted.Kind != KindVariant) || r.Booted.Generation == nil {
		return nil
	}
	return r.generation(*r.Booted.Generation)
}

func (r *Report) generation(n int) *Generation {
	for i := range r.Generations {
		if r.Generations[i].Generation == n {
			return &r.Generations[i]
		}
	}
	return nil
}

// drivers looks for missing ones in the kernels that matter to the person: an older
// kernel that only waits as a fallback is not looked at.
func drivers(in Inputs, r *Report, next *Generation) Drivers {
	out := Drivers{Missing: []MissingDriver{}}
	running := runningGeneration(r)
	if in.RootDir == "" || running == nil {
		return out
	}
	kernels := []string{running.ABI}
	nextABI := ""
	if next != nil {
		nextABI = next.ABI
		kernels = append(kernels, nextABI)
	}
	if in.NewestKernel != nil {
		if k := in.NewestKernel(kernels[len(kernels)-1]); k != "" {
			kernels = append(kernels, k)
		}
	}
	for i, abi := range kernels {
		if slices.Contains(kernels[:i], abi) {
			continue
		}
		for _, d := range dkms.MissingFor(in.RootDir, abi) {
			out.Missing = append(out.Missing, MissingDriver{Name: d.Name, Version: d.Version, ABI: abi,
				Running: abi == running.ABI, Next: abi == nextABI, Reason: d.Reason, Detail: d.Detail})
		}
	}
	return out
}

// restart says what waits for one.
func restart(r *Report, next *Generation) Restart {
	out := Restart{Reasons: []string{}}
	if next != nil && next.Generation > *r.Booted.Generation && next.State != "GOOD" {
		out.Reasons = append(out.Reasons, RestartImage)
	}
	if r.Updates.Recovery.Restart {
		out.Reasons = append(out.Reasons, RestartRecovery)
	}
	if r.Updates.Loader.Restart {
		out.Reasons = append(out.Reasons, RestartLoader)
	}
	out.Needed = len(out.Reasons) > 0
	return out
}

// fellBack sets the fall-back fields of r.Booted, which is a generation or a
// variant of one. A newer generation failed when it is not GOOD and has used all
// its tries (its counter reads 0), or the manifest already marks it FAILED (reconciliation
// does that, and `vintner bless` runs it). A
// newer generation that is still TRYING with tries left has not failed: it is
// just not what booted, as when the user picks an older entry from the menu.
func fellBack(r *Report) {
	fb := false
	r.Booted.FellBack = &fb
	booted := *r.Booted.Generation
	for _, g := range r.Generations { // newest first
		if g.Generation <= booted {
			break
		}
		spent := g.TriesLeft != nil && *g.TriesLeft == 0
		if g.State == "GOOD" || !(spent || g.State == "FAILED") {
			continue
		}
		fb = true
		from := g.Generation
		r.Booted.FellBackFrom = &from
		if g.TriesLeft != nil {
			used := r.Tries - *g.TriesLeft
			r.Booted.FellBackAttempts = &used
		}
		return
	}
}

func day(created string) string {
	if len(created) >= 10 {
		return created[:10]
	}
	return created
}

// modules answers "can a DKMS module load". With Secure Boot on the kernel loads
// only signed modules, and which key signs decides:
//   - tiers A and B: the machine key. Debian 13's kernel trusts it in both: in
//     tier B through shim's MOK list (.machine keyring), in tier A through db (the
//     .platform keyring, which the module check falls back to). ci/dkms-modules
//     shows a DKMS module signed with it loading in each. So the answer is
//     "allowed" while DKMS is configured to sign with it (vintner install writes
//     that), and "blocked" when it is not;
//   - tier none: vintner holds no key to sign with, so "blocked".
//
// With Secure Boot off, or unknown, the kernel's own sig_enforce says: only a
// readable, off answer is "allowed".
func modules(secureBoot *bool, sigEnforcePath string, m *manifest.Manifest, dropIn string) Modules {
	if sigEnforcePath == "" {
		sigEnforcePath = DefaultSigEnforce
	}
	if dropIn == "" {
		dropIn = secureboot.DKMSDropIn
	}
	tier := m.SecureBootTier
	var out Modules
	if data, err := os.ReadFile(sigEnforcePath); err == nil {
		v := strings.TrimSpace(string(data))
		if v == "Y" || v == "1" || v == "N" || v == "0" {
			b := v == "Y" || v == "1"
			out.SigEnforce = &b
		}
	}
	switch {
	case secureBoot != nil && *secureBoot && manifest.SignedTier(tier):
		t := true
		out.RequiresSignature = &t
		switch st, why := dkmsSigning(m, dropIn); st {
		case signingOK:
			out.OutOfTree = "allowed"
			out.Reason = "Secure Boot is on: only modules signed with the machine key load, and DKMS signs with it (tier " + tier + ")"
		case signingUnknown:
			out.OutOfTree = "unknown"
			out.Reason = "Secure Boot is on and " + why
		default:
			out.OutOfTree = "blocked"
			out.Reason = "Secure Boot is on and " + why
		}
	case secureBoot != nil && *secureBoot:
		t := true
		out.RequiresSignature = &t
		out.OutOfTree = "blocked"
		out.Reason = "Secure Boot is on and vintner holds no machine key to sign modules with (tier " + tier + ")"
	case out.SigEnforce != nil && *out.SigEnforce:
		out.OutOfTree = "blocked"
		out.Reason = "the kernel enforces module signatures"
	case out.SigEnforce != nil:
		out.OutOfTree = "allowed"
	default:
		out.OutOfTree = "unknown"
		out.Reason = "the kernel does not say whether it enforces module signatures"
	}
	return out
}

// triesLeft reads the boot counter of generation g from boot storage.
func triesLeft(in Inputs, g int) *int {
	if in.View == nil {
		return nil
	}
	uefi := in.Manifest.Firmware == "uefi" || in.Manifest.Firmware == "both"
	if in.IsUEFI && uefi {
		for _, e := range in.View.Counted(g) {
			left := e.Left
			return &left
		}
		return nil
	}
	if left, ok := biosLeft(in.View, "VINTNER_T_"+strconv.Itoa(g)); ok {
		return &left
	}
	return nil
}

// biosLeft is the number of tries a grubenv counter has left: one for each "x",
// 0 for the bad mark. ok is false for an unset or malformed counter.
func biosLeft(v *state.View, name string) (int, bool) {
	if v.GrubEnv == nil {
		return 0, false
	}
	c, ok := v.GrubEnv.Get(name)
	if !ok {
		return 0, false
	}
	if c == "0" {
		return 0, true
	}
	if c == "" || strings.Trim(c, "x") != "" {
		return 0, false
	}
	return len(c), true
}

func tokenValue(cmdline, prefix string) string {
	for _, f := range strings.Fields(cmdline) {
		if v, ok := strings.CutPrefix(f, prefix); ok {
			return v
		}
	}
	return ""
}

func failed(n int) *int {
	if n < 0 {
		n = 0
	}
	return &n
}

// booted finds the image this boot started and its failed attempts.
func booted(in Inputs) Booted {
	if in.IsUEFI {
		return bootedUEFI(in)
	}
	return bootedBIOS(in)
}

func bootedUEFI(in Inputs) Booted {
	dir := in.EfivarsDir
	if dir == "" {
		dir = efivar.DefaultDir
	}
	b := Booted{Kind: KindUnknown}
	_, sel, _ := efivar.GetString(dir, "LoaderEntrySelected", efivar.LoaderInfo)
	_, countPath, cerr := efivar.GetString(dir, "LoaderBootCountPath", efivar.LoaderInfo)
	b.Entry = sel

	name := sel
	if name == "" && cerr == nil {
		name = countPath[strings.LastIndexAny(countPath, `\/`)+1:]
	}
	if l := strings.ToLower(name); !strings.HasSuffix(l, ".efi") && !strings.HasSuffix(l, ".conf") && name != "" {
		name += ".efi"
	}
	parsed, ok := bls.ParseAny(name)
	if !ok {
		return b
	}
	var counted *bls.Entry
	if cerr == nil {
		cp := countPath[strings.LastIndexAny(countPath, `\/`)+1:]
		if e, ok := bls.ParseAny(cp); ok && e.Counted && e.Stem == parsed.Stem {
			counted = &e
		}
	}
	// The loader counted this boot, so Done includes it.
	boots := func() *int {
		if counted == nil {
			return nil
		}
		return failed(counted.Done - 1)
	}

	if gen, id, ok := bls.IsVintnerVariant(parsed.Stem); ok {
		b.Kind, b.Generation, b.Variant = KindVariant, &gen, id
		b.FailedAttempts = ordinaryFailedUEFI(in, gen)
		return b
	}
	if gen, ok := bls.IsVintnerOrdinary(parsed.Stem); ok {
		b.Kind, b.Generation = KindGeneration, &gen
		b.FailedAttempts = boots()
		return b
	}
	if slot, ok := bls.IsVintnerRecovery(parsed.Stem); ok {
		b.Kind, b.Slot = KindRecovery, slot
		b.FailedAttempts = boots()
	}
	return b
}

// ordinaryFailedUEFI is the failed attempts of generation g's ordinary image as
// its file name records them, when a variant of it booted: the variant counted
// nothing, so every try recorded is a boot that did not finish.
func ordinaryFailedUEFI(in Inputs, g int) *int {
	if in.View == nil {
		return nil
	}
	for _, e := range in.View.Counted(g) {
		return failed(e.Done)
	}
	return nil
}

func bootedBIOS(in Inputs) Booted {
	b := Booted{Kind: KindUnknown}
	image := tokenValue(in.Cmdline, ImageToken)
	variant := tokenValue(in.Cmdline, variants.Token)
	var pending string // VINTNER_BOOTED: the image the loader counted and bless has not blessed
	if in.View != nil && in.View.GrubEnv != nil {
		pending, _ = in.View.GrubEnv.Get("VINTNER_BOOTED")
	}
	if image == "" {
		// A loader payload from before the token: the pending mark still names the
		// image until bless clears it.
		switch {
		case pending == "RA":
			image = "recovery-a"
		case pending != "":
			image = "os-" + pending
		}
	}

	switch {
	case strings.HasPrefix(image, "os-"):
		gen, err := strconv.Atoi(strings.TrimPrefix(image, "os-"))
		if err != nil || strconv.Itoa(gen) != strings.TrimPrefix(image, "os-") {
			return b
		}
		b.Generation = &gen
		left, ok := leftOf(in, "VINTNER_T_"+strconv.Itoa(gen))
		if variant != "" {
			b.Kind, b.Variant = KindVariant, variant
			if ok {
				b.FailedAttempts = failed(in.Manifest.Tries - left)
			}
			return b
		}
		b.Kind = KindGeneration
		if ok {
			n := in.Manifest.Tries - left
			if pending == strconv.Itoa(gen) {
				n-- // this boot is counted and not yet blessed
			}
			b.FailedAttempts = failed(n)
		}
	case image == "recovery-a" || image == "recovery-b":
		b.Kind, b.Slot = KindRecovery, strings.TrimPrefix(image, "recovery-")
		if b.Slot == "a" {
			if left, ok := leftOf(in, "VINTNER_T_RA"); ok {
				n := in.Manifest.Tries - left
				if pending == "RA" {
					n--
				}
				b.FailedAttempts = failed(n)
			}
		}
	}
	return b
}

func leftOf(in Inputs, name string) (int, bool) {
	if in.View == nil {
		return 0, false
	}
	return biosLeft(in.View, name)
}
