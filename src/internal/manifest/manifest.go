// SPDX-License-Identifier: GPL-2.0-or-later

package manifest

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"

	"github.com/zcomputerwiz/vintner-boot/src/internal/testpoint"
	"github.com/zcomputerwiz/vintner-boot/src/internal/variants"
)

var (
	ErrNoValidCopy = errors.New("no valid copy")
)

type Manifest struct {
	Format         int         `json:"format"`
	Seq            int         `json:"seq"`
	InstallationID string      `json:"installation_id"`
	MachineID      string      `json:"machine_id"`
	Firmware       string      `json:"firmware"`
	SecureBootTier string      `json:"secure_boot_tier"`
	Signing        *Signing    `json:"signing,omitempty"`
	Root           Root        `json:"root"`
	BootStorage    BootStorage `json:"boot_storage"`
	ESP            *ESP        `json:"esp,omitempty"`
	Tries          int         `json:"tries"`
	Retain         int         `json:"retain"`
	NextGeneration int         `json:"next_generation"`
	Images         []Image     `json:"images"`
	Recovery       []Recovery  `json:"recovery"`

	LoadedCopy string `json:"-"`
}

type Signing struct {
	CertSHA256 string `json:"cert_sha256"`
}

type Root struct {
	PartUUID string `json:"partuuid"`
	UUID     string `json:"uuid"`
}

// ESP identifies the EFI System Partition, so that read-only checks can find it
// without /boot/efi being mounted. Optional: BIOS-only installs have none.
type ESP struct {
	PartUUID string `json:"partuuid"`
}

type BootStorage struct {
	PartUUID string `json:"partuuid"`
}

type Image struct {
	Generation int         `json:"generation"`
	State      string      `json:"state"`
	Stale      bool        `json:"stale"`
	Kernel     Kernel      `json:"kernel"`
	ModuleTree *ModuleTree `json:"module_tree"`
	Cmdline    string      `json:"cmdline"`
	// Layout is how the image's UEFI files are laid out. "" is the original: one
	// counted UKI in /EFI/Linux, and one more uncounted UKI per variant. "profiles"
	// is ADR-0004: one uncounted multi-profile UKI in /EFI/vintner, with Type #1
	// entries in /loader/entries (the counted one for the image, an uncounted one per
	// variant that selects its profile).
	Layout string     `json:"layout,omitempty"`
	UEFI   *UEFIFile  `json:"uefi,omitempty"`
	BIOS   *BIOSFiles `json:"bios,omitempty"`
	// Variants are the extra boot entries published with the image (WO-0010 4.3).
	Variants  []Variant `json:"variants,omitempty"`
	Created   string    `json:"created"`
	FirstGood *string   `json:"first_good"`
	LastGood  *string   `json:"last_good"`
}

// Variant is one extra boot entry of an image: its command line, and on UEFI
// its own UKI (no boot counter). On BIOS the command line is in slot.cfg, whose
// hash the image records.
type Variant struct {
	ID      string    `json:"id"`
	Title   string    `json:"title"`
	Cmdline string    `json:"cmdline"`
	UEFI    *UEFIFile `json:"uefi,omitempty"`
	// Profile is the variant's profile number in the image's multi-profile UKI, 1 or
	// more (profile 0 is the ordinary boot), and ConfSHA256 the hash of its Type #1
	// entry. Both are set exactly in layout "profiles", which gives the variant no UKI
	// of its own.
	Profile    int    `json:"profile,omitempty"`
	ConfSHA256 string `json:"conf_sha256,omitempty"`
}

type Kernel struct {
	ABI     string  `json:"abi"`
	Package *string `json:"package"`
	Version *string `json:"version"`
}

type ModuleTree struct {
	KernelSHA256     string `json:"kernel_sha256"`
	ModulesDepSHA256 string `json:"modules_dep_sha256"`
	DKMSSHA256       string `json:"dkms_sha256"`
}

type UEFIFile struct {
	Entry  string `json:"entry"`
	SHA256 string `json:"sha256"`
	Size   int    `json:"size"`
	Signed bool   `json:"signed,omitempty"`
	// ConfSHA256 is the hash of the image's Type #1 entry; layout "profiles" only.
	ConfSHA256 string `json:"conf_sha256,omitempty"`
}

// LayoutProfiles is Image.Layout for the multi-profile layout of ADR-0004.
const LayoutProfiles = "profiles"

type BIOSFiles struct {
	Dir   string       `json:"dir"`
	Files BIOSFilesMap `json:"files"`
}

type BIOSFilesMap struct {
	Vmlinuz   string `json:"vmlinuz"`
	InitrdImg string `json:"initrd.img"`
	SlotCfg   string `json:"slot.cfg"`
}

type Recovery struct {
	Slot    string     `json:"slot"`
	Version string     `json:"version"`
	UEFI    *UEFIFile  `json:"uefi,omitempty"`
	BIOS    *BIOSFiles `json:"bios,omitempty"`
}

// readJSON returns the JSON line of a manifest copy whose hash line matches it.
func readJSON(path string) (string, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return "", err
	}
	lines := strings.SplitN(string(data), "\n", 3)
	if len(lines) < 2 {
		return "", errors.New("invalid format: less than 2 lines")
	}

	jsonLine := lines[0]
	hashLine := strings.TrimSpace(lines[1]) // In case there's a trailing newline in the file

	hash := sha256.Sum256([]byte(jsonLine))
	expectedHash := hex.EncodeToString(hash[:])
	if hashLine != expectedHash {
		return "", fmt.Errorf("hash mismatch: expected %s, got %s", expectedHash, hashLine)
	}
	return jsonLine, nil
}

// LoadTries returns only the number of tries, from the newest copy whose hash is
// right, whatever else the manifest holds. A recovery image is not replaced when
// the installed vintner is upgraded, so the manifest it meets can have fields it
// does not know, which Load refuses; it must be able to re-arm itself all the same.
func LoadTries(stateDir string) (int, error) {
	tries, seq := 0, int64(-1)
	for _, c := range []string{"manifest-a", "manifest-b"} {
		line, err := readJSON(filepath.Join(stateDir, c))
		if err != nil {
			continue
		}
		var m struct {
			Seq   int64 `json:"seq"`
			Tries int   `json:"tries"`
		}
		if json.Unmarshal([]byte(line), &m) == nil && m.Tries >= 1 && m.Tries <= 9 && m.Seq > seq {
			tries, seq = m.Tries, m.Seq
		}
	}
	if seq < 0 {
		return 0, ErrNoValidCopy
	}
	return tries, nil
}

func readCopy(path string) (*Manifest, error) { return readCopyAs(path, true) }

// readCopyAs reads one copy; strict refuses fields that this version does not know.
func readCopyAs(path string, strict bool) (*Manifest, error) {
	jsonLine, err := readJSON(path)
	if err != nil {
		return nil, err
	}

	dec := json.NewDecoder(strings.NewReader(jsonLine))
	if strict {
		dec.DisallowUnknownFields()
	}

	var m Manifest
	if err := dec.Decode(&m); err != nil {
		return nil, fmt.Errorf("json decode: %w", err)
	}

	// ensure nothing else follows in JSON
	if dec.More() {
		return nil, errors.New("unexpected trailing data")
	}

	if err := m.Validate(); err != nil {
		return nil, fmt.Errorf("validate: %w", err)
	}

	return &m, nil
}

// Load reads manifest-a and manifest-b, returning the valid one with highest seq.
// It is for a program that writes the manifest again: a field that it does not know
// would be lost then, so a copy with one is not valid for it.
func Load(stateDir string) (*Manifest, error) { return load(stateDir, true) }

// LoadReadOnly is Load for a program that only reads. A recovery image can be much
// older than the vintner that wrote the manifest (a recovery image is replaced later,
// and one version later as the backup), so fields that this version does not know are
// left out and nothing else is different. The result must never be saved.
func LoadReadOnly(stateDir string) (*Manifest, error) { return load(stateDir, false) }

func load(stateDir string, strict bool) (*Manifest, error) {
	pathA := filepath.Join(stateDir, "manifest-a")
	pathB := filepath.Join(stateDir, "manifest-b")

	mA, errA := readCopyAs(pathA, strict)
	mB, errB := readCopyAs(pathB, strict)

	// If neither is valid, see if it was an I/O error or just validation/format errors
	if mA == nil && mB == nil {
		if errA != nil && !os.IsNotExist(errA) && !isFormatError(errA) {
			return nil, errA // Return real I/O errors immediately
		}
		if errB != nil && !os.IsNotExist(errB) && !isFormatError(errB) {
			return nil, errB
		}

		return nil, ErrNoValidCopy
	}

	if mA != nil && mB != nil {
		if mA.Seq >= mB.Seq {
			mA.LoadedCopy = "a"
			return mA, nil
		}
		mB.LoadedCopy = "b"
		return mB, nil
	}

	if mA != nil {
		mA.LoadedCopy = "a"
		return mA, nil
	}
	mB.LoadedCopy = "b"
	return mB, nil
}

func isFormatError(err error) bool {
	msg := err.Error()
	return strings.Contains(msg, "invalid format:") || strings.Contains(msg, "hash mismatch:") || strings.Contains(msg, "json decode:") || strings.Contains(msg, "unexpected trailing data") || strings.Contains(msg, "validate:")
}

func fsyncFile(name string) error {
	f, err := os.Open(name)
	if err != nil {
		return err
	}
	defer f.Close()
	return f.Sync()
}

func Save(stateDir string, m *Manifest) error {
	pathA := filepath.Join(stateDir, "manifest-a")
	pathB := filepath.Join(stateDir, "manifest-b")

	var currentCopy string
	mA, _ := readCopy(pathA)
	mB, _ := readCopy(pathB)

	if mA != nil && mB != nil {
		if mA.Seq >= mB.Seq {
			currentCopy = "a"
		} else {
			currentCopy = "b"
		}
	} else if mA != nil {
		currentCopy = "a"
	} else if mB != nil {
		currentCopy = "b"
	} else {
		// Neither valid, write to a, then it will become current next time
		currentCopy = "b"
	}

	var targetPath string
	var targetCopy string
	if currentCopy == "a" {
		targetPath = pathB
		targetCopy = "b"
	} else {
		targetPath = pathA
		targetCopy = "a"
	}

	// Never write a seq at or below a valid copy's, or Load would keep the older one.
	newSeq := m.Seq
	for _, c := range []*Manifest{mA, mB} {
		if c != nil && c.Seq > newSeq {
			newSeq = c.Seq
		}
	}
	newSeq++
	// Create a shallow copy just to correctly marshal it with the new Seq
	mForSave := *m
	mForSave.Seq = newSeq

	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false) // just to match compact if needed
	if err := enc.Encode(mForSave); err != nil {
		return err
	}

	// Encode puts a newline at the end
	jsonLine := strings.TrimSpace(buf.String())
	hash := sha256.Sum256([]byte(jsonLine))

	outData := fmt.Sprintf("%s\n%x\n", jsonLine, hash)

	f, err := os.OpenFile(targetPath, os.O_WRONLY|os.O_CREATE|os.O_TRUNC, 0644)
	if err != nil {
		return err
	}
	if _, err := f.Write([]byte(outData)); err != nil {
		f.Close()
		return err
	}
	testpoint.Hit("manifest-written")
	if err := f.Sync(); err != nil {
		f.Close()
		return err
	}
	if err := f.Close(); err != nil {
		return err
	}

	// fsync dir
	if err := fsyncFile(stateDir); err != nil {
		return err
	}

	m.Seq = newSeq
	m.LoadedCopy = targetCopy
	return nil
}

var (
	uuidRe      = regexp.MustCompile(`^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$`)
	machineIDRe = regexp.MustCompile(`^[0-9a-f]{32}$`)
	sha256Re    = regexp.MustCompile(`^[0-9a-f]{64}$`)
)

// SignedTier reports whether a Secure Boot tier signs every UEFI image with the
// machine key: A (the key in db) and B (the key in shim's MOK list) do.
func SignedTier(tier string) bool { return tier == "A" || tier == "B" }

func (m *Manifest) Validate() error {
	if m.Format != 1 {
		return fmt.Errorf("invalid format: %d", m.Format)
	}
	if m.Seq < 1 {
		return fmt.Errorf("invalid seq: %d", m.Seq)
	}
	if !uuidRe.MatchString(m.InstallationID) {
		return fmt.Errorf("invalid installation_id")
	}
	if !machineIDRe.MatchString(m.MachineID) {
		return fmt.Errorf("invalid machine_id")
	}
	switch m.Firmware {
	case "uefi", "bios", "both":
	default:
		return fmt.Errorf("invalid firmware: %s", m.Firmware)
	}
	switch m.SecureBootTier {
	case "A", "B", "C", "none":
	default:
		return fmt.Errorf("invalid secure_boot_tier: %s", m.SecureBootTier)
	}
	if SignedTier(m.SecureBootTier) {
		if m.Firmware == "bios" {
			return fmt.Errorf("tier %s requires firmware uefi or both", m.SecureBootTier)
		}
		if m.Signing == nil {
			return fmt.Errorf("tier %s requires signing", m.SecureBootTier)
		}
		if !sha256Re.MatchString(m.Signing.CertSHA256) {
			return fmt.Errorf("invalid cert_sha256 in signing: %q", m.Signing.CertSHA256)
		}
	} else if m.SecureBootTier == "none" {
		if m.Signing != nil {
			return errors.New("tier none must not have signing")
		}
	}
	if !uuidRe.MatchString(m.Root.PartUUID) {
		return fmt.Errorf("invalid root partuuid")
	}
	if len(m.Root.UUID) < 1 {
		return fmt.Errorf("invalid root uuid")
	}
	if !uuidRe.MatchString(m.BootStorage.PartUUID) {
		return fmt.Errorf("invalid boot_storage partuuid")
	}
	if m.ESP != nil && !uuidRe.MatchString(m.ESP.PartUUID) {
		return fmt.Errorf("invalid esp partuuid")
	}
	if m.Tries < 1 || m.Tries > 9 {
		return fmt.Errorf("invalid tries")
	}
	if m.Retain < 2 {
		return fmt.Errorf("invalid retain")
	}
	if m.NextGeneration < 1 {
		return fmt.Errorf("invalid next_generation")
	}

	if m.Images == nil {
		return fmt.Errorf("images is required")
	}
	if m.Recovery == nil {
		return fmt.Errorf("recovery is required")
	}

	genSeen := make(map[int]bool)
	for i, img := range m.Images {
		if img.Generation < 1 {
			return fmt.Errorf("invalid generation in image %d", i)
		}
		if genSeen[img.Generation] {
			return fmt.Errorf("duplicate generation %d", img.Generation)
		}
		genSeen[img.Generation] = true
		if img.Generation >= m.NextGeneration {
			return fmt.Errorf("generation %d >= next_generation %d", img.Generation, m.NextGeneration)
		}

		switch img.State {
		case "STAGED", "TRYING", "GOOD", "FAILED":
		default:
			return fmt.Errorf("invalid state %s in image %d", img.State, i)
		}
		if len(img.Kernel.ABI) < 1 {
			return fmt.Errorf("empty kernel abi in image %d", i)
		}

		if img.ModuleTree != nil {
			if !sha256Re.MatchString(img.ModuleTree.KernelSHA256) ||
				!sha256Re.MatchString(img.ModuleTree.ModulesDepSHA256) ||
				!sha256Re.MatchString(img.ModuleTree.DKMSSHA256) {
				return fmt.Errorf("invalid module_tree hashes in image %d", i)
			}
		}

		if _, err := time.Parse(time.RFC3339, img.Created); err != nil {
			return fmt.Errorf("invalid created time in image %d", i)
		}
		if img.FirstGood != nil {
			if _, err := time.Parse(time.RFC3339, *img.FirstGood); err != nil {
				return fmt.Errorf("invalid first_good time in image %d", i)
			}
		}
		if img.LastGood != nil {
			if _, err := time.Parse(time.RFC3339, *img.LastGood); err != nil {
				return fmt.Errorf("invalid last_good time in image %d", i)
			}
		}

		if (m.Firmware == "uefi" || m.Firmware == "both") && img.UEFI == nil {
			return fmt.Errorf("uefi missing for image %d", i)
		}
		if m.Firmware == "bios" && img.UEFI != nil {
			return fmt.Errorf("uefi present for bios firmware in image %d", i)
		}

		if (m.Firmware == "bios" || m.Firmware == "both") && img.BIOS == nil {
			return fmt.Errorf("bios missing for image %d", i)
		}
		if m.Firmware == "uefi" && img.BIOS != nil {
			return fmt.Errorf("bios present for uefi firmware in image %d", i)
		}

		if img.Layout != "" && img.Layout != LayoutProfiles {
			return fmt.Errorf("invalid layout %q in image %d", img.Layout, i)
		}
		profiles := img.Layout == LayoutProfiles
		if profiles && img.UEFI == nil {
			return fmt.Errorf("layout %s needs a uefi record in image %d", LayoutProfiles, i)
		}
		if img.UEFI != nil {
			if profiles != (img.UEFI.ConfSHA256 != "") || (profiles && !sha256Re.MatchString(img.UEFI.ConfSHA256)) {
				return fmt.Errorf("uefi conf_sha256 must be a hash exactly when the layout is %s, in image %d", LayoutProfiles, i)
			}
		}
		expectedStem := fmt.Sprintf("vintner-os-%d", img.Generation)
		if img.UEFI != nil {
			if SignedTier(m.SecureBootTier) && !img.UEFI.Signed {
				return fmt.Errorf("tier %s requires uefi.signed to be true in image %d", m.SecureBootTier, i)
			}
			if m.SecureBootTier == "none" && img.UEFI.Signed {
				return fmt.Errorf("tier none must not have uefi.signed in image %d", i)
			}
			if img.UEFI.Entry != expectedStem {
				return fmt.Errorf("invalid uefi entry in image %d: expected %s", i, expectedStem)
			}
			if !sha256Re.MatchString(img.UEFI.SHA256) {
				return fmt.Errorf("invalid uefi sha256 in image %d", i)
			}
			if img.UEFI.Size < 1 {
				return fmt.Errorf("invalid uefi size in image %d", i)
			}
		}
		varSeen := make(map[string]bool)
		profileSeen := make(map[int]bool)
		for _, v := range img.Variants {
			if !variants.ValidID(v.ID) {
				return fmt.Errorf("invalid variant id %q in image %d", v.ID, i)
			}
			if varSeen[v.ID] {
				return fmt.Errorf("duplicate variant %s in image %d", v.ID, i)
			}
			varSeen[v.ID] = true
			if v.Title == "" || !strings.Contains(" "+v.Cmdline+" ", " "+variants.Token+v.ID+" ") {
				return fmt.Errorf("variant %s of image %d needs a title and vintner.variant=%s in its cmdline", v.ID, i, v.ID)
			}
			if profiles {
				// A profile of the image's UKI: no UKI of its own, a profile number, an entry.
				if v.UEFI != nil || v.Profile < 1 || v.Profile > 255 || !sha256Re.MatchString(v.ConfSHA256) {
					return fmt.Errorf("variant %s of image %d: layout %s needs a profile number (1 to 255), a conf_sha256 and no uefi file", v.ID, i, LayoutProfiles)
				}
				if profileSeen[v.Profile] {
					return fmt.Errorf("duplicate profile %d in image %d", v.Profile, i)
				}
				profileSeen[v.Profile] = true
				continue
			}
			if v.Profile != 0 || v.ConfSHA256 != "" {
				return fmt.Errorf("variant %s of image %d: profile and conf_sha256 need layout %s", v.ID, i, LayoutProfiles)
			}
			if (m.Firmware == "uefi" || m.Firmware == "both") != (v.UEFI != nil) {
				return fmt.Errorf("variant %s of image %d: uefi file must be present exactly when the firmware has UEFI", v.ID, i)
			}
			if v.UEFI != nil {
				if want := fmt.Sprintf("vintner_variant-os-%d-%s", img.Generation, v.ID); v.UEFI.Entry != want {
					return fmt.Errorf("invalid uefi entry in variant %s of image %d: expected %s", v.ID, i, want)
				}
				if !sha256Re.MatchString(v.UEFI.SHA256) || v.UEFI.Size < 1 {
					return fmt.Errorf("invalid uefi sha256 or size in variant %s of image %d", v.ID, i)
				}
				if SignedTier(m.SecureBootTier) && !v.UEFI.Signed {
					return fmt.Errorf("tier %s requires uefi.signed to be true in variant %s of image %d", m.SecureBootTier, v.ID, i)
				}
				if m.SecureBootTier == "none" && v.UEFI.Signed {
					return fmt.Errorf("tier none must not have uefi.signed in variant %s of image %d", v.ID, i)
				}
			}
		}
		if img.BIOS != nil {
			expectedDir := fmt.Sprintf("/vintner/bios/os-%d", img.Generation)
			if img.BIOS.Dir != expectedDir {
				return fmt.Errorf("invalid bios dir in image %d: expected %s", i, expectedDir)
			}
			if !sha256Re.MatchString(img.BIOS.Files.Vmlinuz) ||
				!sha256Re.MatchString(img.BIOS.Files.InitrdImg) ||
				!sha256Re.MatchString(img.BIOS.Files.SlotCfg) {
				return fmt.Errorf("invalid bios hashes in image %d", i)
			}
		}
	}

	if len(m.Recovery) > 2 {
		return fmt.Errorf("too many recovery records")
	}

	slotSeen := make(map[string]bool)
	for i, rec := range m.Recovery {
		switch rec.Slot {
		case "a", "b":
		default:
			return fmt.Errorf("invalid recovery slot %s in record %d", rec.Slot, i)
		}
		if slotSeen[rec.Slot] {
			return fmt.Errorf("duplicate recovery slot %s", rec.Slot)
		}
		slotSeen[rec.Slot] = true

		if len(rec.Version) < 1 {
			return fmt.Errorf("empty recovery version in record %d", i)
		}

		if (m.Firmware == "uefi" || m.Firmware == "both") && rec.UEFI == nil {
			return fmt.Errorf("uefi missing for recovery %d", i)
		}
		if m.Firmware == "bios" && rec.UEFI != nil {
			return fmt.Errorf("uefi present for bios firmware in recovery %d", i)
		}

		if (m.Firmware == "bios" || m.Firmware == "both") && rec.BIOS == nil {
			return fmt.Errorf("bios missing for recovery %d", i)
		}
		if m.Firmware == "uefi" && rec.BIOS != nil {
			return fmt.Errorf("bios present for uefi firmware in recovery %d", i)
		}

		expectedStem := fmt.Sprintf("vintner-recovery-%s", rec.Slot)
		if rec.UEFI != nil {
			if rec.UEFI.Entry != expectedStem {
				return fmt.Errorf("invalid uefi entry in recovery %d: expected %s", i, expectedStem)
			}
			if !sha256Re.MatchString(rec.UEFI.SHA256) {
				return fmt.Errorf("invalid uefi sha256 in recovery %d", i)
			}
			if rec.UEFI.Size < 1 {
				return fmt.Errorf("invalid uefi size in recovery %d", i)
			}
		}
		if rec.BIOS != nil {
			expectedDir := fmt.Sprintf("/vintner/bios/recovery-%s", rec.Slot)
			if rec.BIOS.Dir != expectedDir {
				return fmt.Errorf("invalid bios dir in recovery %d: expected %s", i, expectedDir)
			}
			if !sha256Re.MatchString(rec.BIOS.Files.Vmlinuz) ||
				!sha256Re.MatchString(rec.BIOS.Files.InitrdImg) ||
				!sha256Re.MatchString(rec.BIOS.Files.SlotCfg) {
				return fmt.Errorf("invalid bios hashes in recovery %d", i)
			}
		}
	}

	return nil
}
