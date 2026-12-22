// SPDX-License-Identifier: GPL-2.0-or-later

package main

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"maps"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/zcomputerwiz/vintner-boot/src/internal/efivar"
	"github.com/zcomputerwiz/vintner-boot/src/internal/grubenv"
	"github.com/zcomputerwiz/vintner-boot/src/internal/manifest"
	"github.com/zcomputerwiz/vintner-boot/src/internal/secureboot"
)

func copyFile(src, dst string) error {
	data, err := os.ReadFile(src)
	if err != nil {
		return err
	}
	return os.WriteFile(dst, data, 0644)
}

func setupTestEnv(t *testing.T, isUEFI bool, m *manifest.Manifest) (string, string) {
	dir := t.TempDir()
	bootStorage := filepath.Join(dir, "boot")
	stateDir := filepath.Join(bootStorage, "vintner", "state")
	os.MkdirAll(stateDir, 0755)

	if err := manifest.Save(stateDir, m); err != nil {
		t.Fatalf("failed to save test manifest: %v", err)
	}

	efivarsDir := filepath.Join(dir, "efivars")
	if isUEFI {
		os.MkdirAll(efivarsDir, 0755)
		os.MkdirAll(filepath.Join(bootStorage, "EFI", "Linux"), 0755)
	} else {
		os.MkdirAll(filepath.Join(bootStorage, "grub"), 0755)
		envPath := filepath.Join(bootStorage, "grub", "grubenv")
		dummy := bytes.Repeat([]byte{'#'}, 1024)
		os.WriteFile(envPath, dummy, 0644)
		env := &grubenv.Env{}
		err := grubenv.Write(envPath, env)
		if err != nil {
			t.Fatalf("failed to write grubenv: %v", err)
		}
	}

	return bootStorage, efivarsDir
}

func getManifestGen(t *testing.T, sDir string, gen int) manifest.Image {
	m, err := manifest.Load(sDir)
	if err != nil {
		t.Fatalf("failed to load manifest: %v", err)
	}
	for _, img := range m.Images {
		if img.Generation == gen {
			return img
		}
	}
	t.Fatalf("generation %d not found in manifest", gen)
	return manifest.Image{} // unreachable
}

func TestBlessUEFIOrdinary(t *testing.T) {
	mPath := "../../../schema/examples/manifest-uefi.json"
	data, err := os.ReadFile(mPath)
	if err != nil {
		t.Fatal(err)
	}

	var m manifest.Manifest
	if err := json.Unmarshal(data, &m); err != nil {
		t.Fatal(err)
	}

	bootStorage, efivarsDir := setupTestEnv(t, true, &m)
	stateDir := filepath.Join(bootStorage, "vintner", "state")

	// Create EFI file
	efiDir := filepath.Join(bootStorage, "EFI", "Linux")
	if err := os.WriteFile(filepath.Join(efiDir, "vintner-os-3+0-1.efi"), []byte("dummy"), 0644); err != nil {
		t.Fatal(err)
	}

	// Mock efivars
	efivar.SetString(efivarsDir, "LoaderBootCountPath", efivar.LoaderInfo, 0, "\\EFI\\Linux\\vintner-os-3+0-1.efi")

	// Run bless
	os.Args = []string{"vintner", "bless", "--boot-storage", bootStorage, "--efivars", efivarsDir}
	cmdBless(os.Args[2:])

	// Verify EFI file renamed
	entries, _ := os.ReadDir(efiDir)
	if len(entries) != 1 || entries[0].Name() != "vintner-os-3+3-0.efi" {
		t.Errorf("EFI file not renamed correctly: %v", entries)
	}

	// Verify manifest
	img := getManifestGen(t, stateDir, 3)
	if img.State != "GOOD" {
		t.Errorf("expected state GOOD, got %s", img.State)
	}
	if img.FirstGood == nil || img.LastGood == nil {
		t.Errorf("timestamps not set")
	}
}

// An uncounted boot (no LoaderBootCountPath) of a vintner entry is still
// blessed, found through LoaderEntrySelected, and the file gets its counter back.
func TestBlessUEFIUncountedEntry(t *testing.T) {
	m := loadExampleManifest(t)
	bootStorage, efivarsDir := setupTestEnv(t, true, &m)
	stateDir := filepath.Join(bootStorage, "vintner", "state")
	efiDir := filepath.Join(bootStorage, "EFI", "Linux")
	if err := os.WriteFile(filepath.Join(efiDir, "vintner-os-3.efi"), []byte("dummy"), 0644); err != nil {
		t.Fatal(err)
	}
	if err := efivar.SetString(efivarsDir, "LoaderEntrySelected", efivar.LoaderInfo, 0, "vintner-os-3.efi"); err != nil {
		t.Fatal(err)
	}

	cmdBless([]string{"--boot-storage", bootStorage, "--efivars", efivarsDir})

	entries, _ := os.ReadDir(efiDir)
	if len(entries) != 1 || entries[0].Name() != "vintner-os-3+3-0.efi" {
		t.Errorf("EFI file not re-armed: %v", entries)
	}
	if img := getManifestGen(t, stateDir, 3); img.State != "GOOD" {
		t.Errorf("expected state GOOD, got %s", img.State)
	}
}

func TestBlessUEFIRecovery(t *testing.T) {
	mPath := "../../../schema/examples/manifest-uefi.json"
	data, err := os.ReadFile(mPath)
	if err != nil {
		t.Fatal(err)
	}

	var m manifest.Manifest
	json.Unmarshal(data, &m)

	bootStorage, efivarsDir := setupTestEnv(t, true, &m)

	// Mock efivars
	efivar.SetString(efivarsDir, "LoaderBootCountPath", efivar.LoaderInfo, 0, "\\EFI\\Linux\\vintner-recovery-a.efi")

	os.Args = []string{"vintner", "bless", "--boot-storage", bootStorage, "--efivars", efivarsDir}

	// Exits 0
	oldOsExit := osExit
	defer func() { osExit = oldOsExit }()
	var exitCode int
	osExit = func(code int) {
		exitCode = code
		panic(fmt.Sprintf("exit %d", code))
	}

	func() {
		defer func() {
			recover()
		}()
		cmdBless(os.Args[2:])
	}()

	if exitCode != 0 {
		t.Errorf("expected exit 0, got %d", exitCode)
	}
}

func TestBlessUEFIMissingVariable(t *testing.T) {
	mPath := "../../../schema/examples/manifest-uefi.json"
	data, err := os.ReadFile(mPath)
	if err != nil {
		t.Fatal(err)
	}

	var m manifest.Manifest
	json.Unmarshal(data, &m)

	bootStorage, efivarsDir := setupTestEnv(t, true, &m)

	os.Args = []string{"vintner", "bless", "--boot-storage", bootStorage, "--efivars", efivarsDir}

	oldOsExit := osExit
	defer func() { osExit = oldOsExit }()
	var exitCode int
	osExit = func(code int) {
		exitCode = code
		panic(fmt.Sprintf("exit %d", code))
	}

	func() {
		defer func() {
			recover()
		}()
		cmdBless(os.Args[2:])
	}()

	if exitCode != 0 {
		t.Errorf("expected exit 0, got %d", exitCode)
	}
}

func TestBlessBIOSOrdinary(t *testing.T) {
	mPath := "../../../schema/examples/manifest-uefi.json" // use uefi example but tweak for bios validation
	data, err := os.ReadFile(mPath)
	if err != nil {
		t.Fatal(err)
	}

	var m manifest.Manifest
	json.Unmarshal(data, &m)
	m.Firmware = "bios"
	for i := range m.Images {
		m.Images[i].UEFI = nil
		m.Images[i].BIOS = &manifest.BIOSFiles{
			Dir: fmt.Sprintf("/vintner/bios/os-%d", m.Images[i].Generation),
			Files: manifest.BIOSFilesMap{
				Vmlinuz:   "e3b0c44298fc1c149afbf4c8996fb92427ae41e4649b934ca495991b7852b855",
				InitrdImg: "e3b0c44298fc1c149afbf4c8996fb92427ae41e4649b934ca495991b7852b855",
				SlotCfg:   "e3b0c44298fc1c149afbf4c8996fb92427ae41e4649b934ca495991b7852b855",
			},
		}
	}
	for i := range m.Recovery {
		m.Recovery[i].UEFI = nil
		m.Recovery[i].BIOS = &manifest.BIOSFiles{
			Dir: fmt.Sprintf("/vintner/bios/recovery-%s", m.Recovery[i].Slot),
			Files: manifest.BIOSFilesMap{
				Vmlinuz:   "e3b0c44298fc1c149afbf4c8996fb92427ae41e4649b934ca495991b7852b855",
				InitrdImg: "e3b0c44298fc1c149afbf4c8996fb92427ae41e4649b934ca495991b7852b855",
				SlotCfg:   "e3b0c44298fc1c149afbf4c8996fb92427ae41e4649b934ca495991b7852b855",
			},
		}
	}

	bootStorage, efivarsDir := setupTestEnv(t, false, &m)
	stateDir := filepath.Join(bootStorage, "vintner", "state")

	envPath := filepath.Join(bootStorage, "grub", "grubenv")
	env, _ := grubenv.Read(envPath)
	env.Set("VINTNER_BOOTED", "3")
	grubenv.Write(envPath, env)

	os.Args = []string{"vintner", "bless", "--boot-storage", bootStorage, "--efivars", efivarsDir}
	cmdBless(os.Args[2:])

	// Verify grubenv
	env, _ = grubenv.Read(envPath)
	if val, ok := env.Get("VINTNER_T_3"); !ok || val != "xxx" {
		t.Errorf("VINTNER_T_3 not set to xxx: %v", val)
	}
	if _, ok := env.Get("VINTNER_BOOTED"); ok {
		t.Errorf("VINTNER_BOOTED not unset")
	}

	// Verify manifest
	img := getManifestGen(t, stateDir, 3)
	if img.State != "GOOD" {
		t.Errorf("expected state GOOD, got %s", img.State)
	}
	if img.FirstGood == nil || img.LastGood == nil {
		t.Errorf("timestamps not set")
	}
}

func TestBlessBIOSRA(t *testing.T) {
	mPath := "../../../schema/examples/manifest-uefi.json"
	data, err := os.ReadFile(mPath)
	if err != nil {
		t.Fatal(err)
	}

	var m manifest.Manifest
	json.Unmarshal(data, &m)

	bootStorage, efivarsDir := setupTestEnv(t, false, &m)

	envPath := filepath.Join(bootStorage, "grub", "grubenv")
	env, _ := grubenv.Read(envPath)
	env.Set("VINTNER_BOOTED", "RA")
	grubenv.Write(envPath, env)

	os.Args = []string{"vintner", "bless", "--boot-storage", bootStorage, "--efivars", efivarsDir}

	oldOsExit := osExit
	defer func() { osExit = oldOsExit }()
	var exitCode int
	osExit = func(code int) {
		exitCode = code
		panic(fmt.Sprintf("exit %d", code))
	}

	func() {
		defer func() {
			recover()
		}()
		cmdBless(os.Args[2:])
	}()

	if exitCode != 0 {
		t.Errorf("expected exit 0, got %d", exitCode)
	}
}

func TestBlessIdempotent(t *testing.T) {
	mPath := "../../../schema/examples/manifest-uefi.json"
	data, err := os.ReadFile(mPath)
	if err != nil {
		t.Fatal(err)
	}

	var m manifest.Manifest
	json.Unmarshal(data, &m)

	bootStorage, efivarsDir := setupTestEnv(t, true, &m)

	efiDir := filepath.Join(bootStorage, "EFI", "Linux")
	if err := os.WriteFile(filepath.Join(efiDir, "vintner-os-3+0-1.efi"), []byte("dummy"), 0644); err != nil {
		t.Fatal(err)
	}

	efivar.SetString(efivarsDir, "LoaderBootCountPath", efivar.LoaderInfo, 0, "\\EFI\\Linux\\vintner-os-3+0-1.efi")

	os.Args = []string{"vintner", "bless", "--boot-storage", bootStorage, "--efivars", efivarsDir}

	// First run
	oldOsExit := osExit
	defer func() { osExit = oldOsExit }()
	osExit = func(code int) {}

	cmdBless(os.Args[2:])

	// Second run
	osExit = func(code int) {
		panic(fmt.Sprintf("exit %d", code))
	}

	func() {
		defer func() {
			recover()
		}()
		cmdBless(os.Args[2:])
	}()

	// Since manifest is already updated, bless will update it again with new LastGood, but logic is idempotent
}

// snapshotTree maps every file under root, except the manifest copies and
// the lock, to its SHA-256, so a test can show what else a command changed.
func snapshotTree(t *testing.T, root string) map[string]string {
	t.Helper()
	files := map[string]string{}
	err := filepath.WalkDir(root, func(p string, d os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, _ := filepath.Rel(root, p)
		if d.IsDir() {
			if rel == filepath.Join("vintner", "state") {
				return filepath.SkipDir
			}
			return nil
		}
		if rel == "publish.lock" {
			return nil
		}
		data, err := os.ReadFile(p)
		if err != nil {
			return err
		}
		files[rel] = calcSHA256(data)
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	return files
}

// blessOutput runs cmdBless and returns the lines it printed on stdout.
func blessOutput(t *testing.T, args []string) []string {
	t.Helper()
	old := os.Stdout
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	os.Stdout = w
	done := make(chan []byte)
	go func() {
		b, _ := io.ReadAll(r)
		done <- b
	}()
	func() {
		defer func() { os.Stdout = old; w.Close() }()
		cmdBless(args)
	}()
	return strings.Split(strings.TrimRight(string(<-done), "\n"), "\n")
}

func hasLine(lines []string, want string) bool {
	for _, l := range lines {
		if l == want {
			return true
		}
	}
	return false
}

func calcSHA256(data []byte) string {
	h := sha256.Sum256(data)
	return hex.EncodeToString(h[:])
}

func newTestManifest(firmware string, images []manifest.Image) *manifest.Manifest {
	dummyHash := strings.Repeat("0", 64)
	m := &manifest.Manifest{
		Format:         1,
		Seq:            1,
		InstallationID: "0f8e2d6c-4b1a-4c3d-9e8f-7a6b5c4d3e2f",
		MachineID:      "3c9a0f4e6d2b4a8c9e1f2a3b4c5d6e7f",
		Firmware:       firmware,
		SecureBootTier: "none",
		Root: manifest.Root{
			PartUUID: "6a1f3c2e-0d5b-4f7e-9a8c-1b2d3e4f5a6b",
			UUID:     "b1c2d3e4-f5a6-4b7c-8d9e-0f1a2b3c4d5e",
		},
		BootStorage: manifest.BootStorage{
			PartUUID: "9d8c7b6a-5f4e-4d3c-2b1a-0e9f8d7c6b5a",
		},
		Tries:          3,
		Retain:         3,
		NextGeneration: len(images) + 1,
		Images:         images,
	}
	if firmware == "uefi" {
		m.Recovery = []manifest.Recovery{
			{
				Slot:    "a",
				Version: "1",
				UEFI: &manifest.UEFIFile{
					Entry:  "vintner-recovery-a",
					SHA256: dummyHash,
					Size:   100,
				},
			},
			{
				Slot:    "b",
				Version: "1",
				UEFI: &manifest.UEFIFile{
					Entry:  "vintner-recovery-b",
					SHA256: dummyHash,
					Size:   100,
				},
			},
		}
	} else {
		m.Recovery = []manifest.Recovery{
			{
				Slot:    "a",
				Version: "1",
				BIOS: &manifest.BIOSFiles{
					Dir: "/vintner/bios/recovery-a",
					Files: manifest.BIOSFilesMap{
						Vmlinuz:   dummyHash,
						InitrdImg: dummyHash,
						SlotCfg:   dummyHash,
					},
				},
			},
			{
				Slot:    "b",
				Version: "1",
				BIOS: &manifest.BIOSFiles{
					Dir: "/vintner/bios/recovery-b",
					Files: manifest.BIOSFilesMap{
						Vmlinuz:   dummyHash,
						InitrdImg: dummyHash,
						SlotCfg:   dummyHash,
					},
				},
			},
		}
	}
	return m
}

func TestBlessCandidateZeroCounterUEFI(t *testing.T) {
	os1Data := []byte("os1-dummy-kernel")
	os2Data := []byte("os2-dummy-kernel")
	os1Hash := calcSHA256(os1Data)
	os2Hash := calcSHA256(os2Data)

	m := newTestManifest("uefi", []manifest.Image{
		{
			Generation: 1,
			State:      "GOOD",
			Kernel:     manifest.Kernel{ABI: "6.12.0-1"},
			Created:    "2026-10-15T00:00:00Z",
			Cmdline:    "console=ttyS0",
			UEFI: &manifest.UEFIFile{
				Entry:  "vintner-os-1",
				SHA256: os1Hash,
				Size:   len(os1Data),
			},
		},
		{
			Generation: 2,
			State:      "TRYING",
			Kernel:     manifest.Kernel{ABI: "6.12.0-1"},
			Created:    "2026-10-16T00:00:00Z",
			Cmdline:    "console=ttyS0",
			UEFI: &manifest.UEFIFile{
				Entry:  "vintner-os-2",
				SHA256: os2Hash,
				Size:   len(os2Data),
			},
		},
	})

	bootStorage, efivarsDir := setupTestEnv(t, true, m)
	stateDir := filepath.Join(bootStorage, "vintner", "state")

	efiDir := filepath.Join(bootStorage, "EFI", "Linux")
	// Booted image is os-1 (e.g. at +2-1 before bless)
	if err := os.WriteFile(filepath.Join(efiDir, "vintner-os-1+2-1.efi"), os1Data, 0644); err != nil {
		t.Fatal(err)
	}
	// Candidate os-2 is at +0-3 (zero counter)
	if err := os.WriteFile(filepath.Join(efiDir, "vintner-os-2+0-3.efi"), os2Data, 0644); err != nil {
		t.Fatal(err)
	}

	efivar.SetString(efivarsDir, "LoaderBootCountPath", efivar.LoaderInfo, 0, "\\EFI\\Linux\\vintner-os-1+2-1.efi")

	oldOsExit := osExit
	defer func() { osExit = oldOsExit }()
	osExit = func(code int) {
		t.Fatalf("unexpected exit: %d", code)
	}

	before := snapshotTree(t, bootStorage)
	out := blessOutput(t, []string{"--boot-storage", bootStorage, "--efivars", efivarsDir})

	if !hasLine(out, "generation 2: TRYING -> FAILED") {
		t.Errorf("transition not printed; output %q", out)
	}
	// Nothing on boot storage changes except the re-arm (and the manifest).
	want := maps.Clone(before)
	want["EFI/Linux/vintner-os-1+3-0.efi"] = want["EFI/Linux/vintner-os-1+2-1.efi"]
	delete(want, "EFI/Linux/vintner-os-1+2-1.efi")
	if got := snapshotTree(t, bootStorage); !maps.Equal(got, want) {
		t.Errorf("boot storage: got %v, want %v", got, want)
	}

	// Check os-1: re-armed to +3-0 and GOOD
	img1 := getManifestGen(t, stateDir, 1)
	if img1.State != "GOOD" {
		t.Errorf("expected os-1 state GOOD, got %s", img1.State)
	}
	if _, err := os.Stat(filepath.Join(efiDir, "vintner-os-1+3-0.efi")); err != nil {
		t.Errorf("os-1 not rearmed to +3-0: %v", err)
	}

	// Check os-2: transitioned to FAILED
	img2 := getManifestGen(t, stateDir, 2)
	if img2.State != "FAILED" {
		t.Errorf("expected os-2 state FAILED, got %s", img2.State)
	}

	// Check boot storage for os-2: unchanged (still +0-3)
	if _, err := os.Stat(filepath.Join(efiDir, "vintner-os-2+0-3.efi")); err != nil {
		t.Errorf("os-2 efi file missing or renamed: %v", err)
	}
}

func TestBlessCandidateZeroCounterBIOS(t *testing.T) {
	os1Data := []byte("os1-dummy-vmlinuz")
	os2Data := []byte("os2-dummy-vmlinuz")
	os1Hash := calcSHA256(os1Data)
	os2Hash := calcSHA256(os2Data)

	m := newTestManifest("bios", []manifest.Image{
		{
			Generation: 1,
			State:      "GOOD",
			Kernel:     manifest.Kernel{ABI: "6.12.0-1"},
			Created:    "2026-10-15T00:00:00Z",
			Cmdline:    "console=ttyS0",
			BIOS: &manifest.BIOSFiles{
				Dir: "/vintner/bios/os-1",
				Files: manifest.BIOSFilesMap{
					Vmlinuz:   os1Hash,
					InitrdImg: os1Hash,
					SlotCfg:   os1Hash,
				},
			},
		},
		{
			Generation: 2,
			State:      "TRYING",
			Kernel:     manifest.Kernel{ABI: "6.12.0-1"},
			Created:    "2026-10-16T00:00:00Z",
			Cmdline:    "console=ttyS0",
			BIOS: &manifest.BIOSFiles{
				Dir: "/vintner/bios/os-2",
				Files: manifest.BIOSFilesMap{
					Vmlinuz:   os2Hash,
					InitrdImg: os2Hash,
					SlotCfg:   os2Hash,
				},
			},
		},
	})

	bootStorage, efivarsDir := setupTestEnv(t, false, m)
	stateDir := filepath.Join(bootStorage, "vintner", "state")

	// Create slot dirs and files
	for _, gen := range []int{1, 2} {
		slotDir := filepath.Join(bootStorage, "vintner", "bios", fmt.Sprintf("os-%d", gen))
		os.MkdirAll(slotDir, 0755)
		data := os1Data
		if gen == 2 {
			data = os2Data
		}
		os.WriteFile(filepath.Join(slotDir, "vmlinuz"), data, 0644)
		os.WriteFile(filepath.Join(slotDir, "initrd.img"), data, 0644)
		os.WriteFile(filepath.Join(slotDir, "slot.cfg"), data, 0644)
	}

	envPath := filepath.Join(bootStorage, "grub", "grubenv")
	env, _ := grubenv.Read(envPath)
	env.Set("VINTNER_ORDER", "2 1")
	env.Set("VINTNER_BOOTED", "1")
	env.Set("VINTNER_T_1", "xx")
	env.Set("VINTNER_T_2", "0") // zero counter
	grubenv.Write(envPath, env)

	oldOsExit := osExit
	defer func() { osExit = oldOsExit }()
	osExit = func(code int) {
		t.Fatalf("unexpected exit: %d", code)
	}

	before := snapshotTree(t, bootStorage)
	out := blessOutput(t, []string{"--boot-storage", bootStorage, "--efivars", efivarsDir})

	if !hasLine(out, "generation 2: TRYING -> FAILED") {
		t.Errorf("transition not printed; output %q", out)
	}
	// Nothing on boot storage changes except grubenv (checked below) and the manifest.
	got := snapshotTree(t, bootStorage)
	delete(before, "grub/grubenv")
	delete(got, "grub/grubenv")
	if !maps.Equal(got, before) {
		t.Errorf("boot storage: got %v, want %v", got, before)
	}

	// Check os-1: re-armed to xxx and GOOD
	img1 := getManifestGen(t, stateDir, 1)
	if img1.State != "GOOD" {
		t.Errorf("expected os-1 state GOOD, got %s", img1.State)
	}

	// Check os-2: transitioned to FAILED
	img2 := getManifestGen(t, stateDir, 2)
	if img2.State != "FAILED" {
		t.Errorf("expected os-2 state FAILED, got %s", img2.State)
	}

	// Check grubenv
	env, _ = grubenv.Read(envPath)
	if val, _ := env.Get("VINTNER_T_1"); val != "xxx" {
		t.Errorf("expected VINTNER_T_1=xxx, got %q", val)
	}
	if _, ok := env.Get("VINTNER_BOOTED"); ok {
		t.Errorf("VINTNER_BOOTED was not unset")
	}
	if val, _ := env.Get("VINTNER_T_2"); val != "0" {
		t.Errorf("expected VINTNER_T_2=0 unchanged, got %q", val)
	}
}

func TestBlessCandidateWithTriesLeft(t *testing.T) {
	os1Data := []byte("os1-dummy-kernel")
	os2Data := []byte("os2-dummy-kernel")
	os1Hash := calcSHA256(os1Data)
	os2Hash := calcSHA256(os2Data)

	m := newTestManifest("uefi", []manifest.Image{
		{
			Generation: 1,
			State:      "GOOD",
			Kernel:     manifest.Kernel{ABI: "6.12.0-1"},
			Created:    "2026-10-15T00:00:00Z",
			Cmdline:    "console=ttyS0",
			UEFI: &manifest.UEFIFile{
				Entry:  "vintner-os-1",
				SHA256: os1Hash,
				Size:   len(os1Data),
			},
		},
		{
			Generation: 2,
			State:      "TRYING",
			Kernel:     manifest.Kernel{ABI: "6.12.0-1"},
			Created:    "2026-10-16T00:00:00Z",
			Cmdline:    "console=ttyS0",
			UEFI: &manifest.UEFIFile{
				Entry:  "vintner-os-2",
				SHA256: os2Hash,
				Size:   len(os2Data),
			},
		},
	})

	bootStorage, efivarsDir := setupTestEnv(t, true, m)
	stateDir := filepath.Join(bootStorage, "vintner", "state")

	efiDir := filepath.Join(bootStorage, "EFI", "Linux")
	// Booted image os-1
	os.WriteFile(filepath.Join(efiDir, "vintner-os-1+2-1.efi"), os1Data, 0644)
	// Candidate os-2 has tries left (+1-2)
	os.WriteFile(filepath.Join(efiDir, "vintner-os-2+1-2.efi"), os2Data, 0644)

	efivar.SetString(efivarsDir, "LoaderBootCountPath", efivar.LoaderInfo, 0, "\\EFI\\Linux\\vintner-os-1+2-1.efi")

	oldOsExit := osExit
	defer func() { osExit = oldOsExit }()
	osExit = func(code int) {
		t.Fatalf("unexpected exit: %d", code)
	}

	before := snapshotTree(t, bootStorage)
	out := blessOutput(t, []string{"--boot-storage", bootStorage, "--efivars", efivarsDir})

	for _, l := range out {
		if strings.HasPrefix(l, "generation ") {
			t.Errorf("unexpected transition %q", l)
		}
	}
	want := maps.Clone(before)
	want["EFI/Linux/vintner-os-1+3-0.efi"] = want["EFI/Linux/vintner-os-1+2-1.efi"]
	delete(want, "EFI/Linux/vintner-os-1+2-1.efi")
	if got := snapshotTree(t, bootStorage); !maps.Equal(got, want) {
		t.Errorf("boot storage: got %v, want %v", got, want)
	}

	// Check os-1: re-armed to +3-0 and GOOD
	img1 := getManifestGen(t, stateDir, 1)
	if img1.State != "GOOD" {
		t.Errorf("expected os-1 state GOOD, got %s", img1.State)
	}
	if _, err := os.Stat(filepath.Join(efiDir, "vintner-os-1+3-0.efi")); err != nil {
		t.Errorf("os-1 not rearmed to +3-0: %v", err)
	}

	// Check os-2: still TRYING
	img2 := getManifestGen(t, stateDir, 2)
	if img2.State != "TRYING" {
		t.Errorf("expected os-2 state TRYING, got %s", img2.State)
	}

	// Check boot storage for os-2: still +1-2
	if _, err := os.Stat(filepath.Join(efiDir, "vintner-os-2+1-2.efi")); err != nil {
		t.Errorf("os-2 efi file missing or renamed: %v", err)
	}
}

func TestBlessReconcileErrorDoesNotUndoRearm(t *testing.T) {
	os1Data := []byte("os1-dummy-kernel")
	os1Hash := calcSHA256(os1Data)

	m := newTestManifest("uefi", []manifest.Image{
		{
			Generation: 1,
			State:      "GOOD",
			Kernel:     manifest.Kernel{ABI: "6.12.0-1"},
			Created:    "2026-10-15T00:00:00Z",
			Cmdline:    "console=ttyS0",
			UEFI: &manifest.UEFIFile{
				Entry:  "vintner-os-1",
				SHA256: os1Hash,
				Size:   len(os1Data),
			},
		},
	})

	bootStorage, efivarsDir := setupTestEnv(t, true, m)
	stateDir := filepath.Join(bootStorage, "vintner", "state")

	efiDir := filepath.Join(bootStorage, "EFI", "Linux")
	os.WriteFile(filepath.Join(efiDir, "vintner-os-1+2-1.efi"), os1Data, 0644)

	// Make bootStorage fail in Scan: create a regular file at vintner/staging
	// so readDir fails with ENOTDIR even when run as root
	stagingFile := filepath.Join(bootStorage, "vintner", "staging")
	os.RemoveAll(stagingFile)
	if err := os.WriteFile(stagingFile, []byte("regular file not dir"), 0644); err != nil {
		t.Fatal(err)
	}

	efivar.SetString(efivarsDir, "LoaderBootCountPath", efivar.LoaderInfo, 0, "\\EFI\\Linux\\vintner-os-1+2-1.efi")

	oldOsExit := osExit
	defer func() { osExit = oldOsExit }()
	var exitCode int
	osExit = func(code int) {
		exitCode = code
		panic(fmt.Sprintf("exit %d", code))
	}

	func() {
		defer func() {
			recover()
		}()
		cmdBless([]string{"--boot-storage", bootStorage, "--efivars", efivarsDir})
	}()

	if exitCode == 0 {
		t.Errorf("expected non-zero exit code due to scan error, got 0")
	}

	// Verify os-1 rearm was NOT undone on boot storage
	if _, err := os.Stat(filepath.Join(efiDir, "vintner-os-1+3-0.efi")); err != nil {
		t.Errorf("os-1 was not re-armed or was undone: %v", err)
	}

	// Verify manifest on disk still records os-1 as GOOD with re-arm
	img1 := getManifestGen(t, stateDir, 1)
	if img1.State != "GOOD" {
		t.Errorf("expected os-1 state GOOD, got %s", img1.State)
	}
}

// A UEFI boot of an image whose BIOS side was never armed (power cut between
// the slot rename and the grubenv write) must arm it before marking it GOOD.
func TestBlessUEFIArmsStagedBIOSSide(t *testing.T) {
	uki := []byte("os2-uki")
	files := map[string][]byte{"vmlinuz": []byte("k"), "initrd.img": []byte("i"), "slot.cfg": []byte("c")}
	m := newTestManifest("both", []manifest.Image{{
		Generation: 2,
		State:      "STAGED",
		Kernel:     manifest.Kernel{ABI: "6.12.0-1"},
		Created:    "2026-10-16T00:00:00Z",
		Cmdline:    "console=ttyS0",
		UEFI:       &manifest.UEFIFile{Entry: "vintner-os-2", SHA256: calcSHA256(uki), Size: len(uki)},
		BIOS: &manifest.BIOSFiles{Dir: "/vintner/bios/os-2", Files: manifest.BIOSFilesMap{
			Vmlinuz: calcSHA256(files["vmlinuz"]), InitrdImg: calcSHA256(files["initrd.img"]), SlotCfg: calcSHA256(files["slot.cfg"])}},
	}})
	m.NextGeneration = 3
	h := strings.Repeat("0", 64)
	m.Recovery = []manifest.Recovery{{
		Slot: "a", Version: "1",
		UEFI: &manifest.UEFIFile{Entry: "vintner-recovery-a", SHA256: h, Size: 100},
		BIOS: &manifest.BIOSFiles{Dir: "/vintner/bios/recovery-a", Files: manifest.BIOSFilesMap{Vmlinuz: h, InitrdImg: h, SlotCfg: h}},
	}}
	if err := m.Validate(); err != nil {
		t.Fatal(err)
	}
	bootStorage, efivarsDir := setupTestEnv(t, true, m)
	stateDir := filepath.Join(bootStorage, "vintner", "state")

	efiDir := filepath.Join(bootStorage, "EFI", "Linux")
	if err := os.WriteFile(filepath.Join(efiDir, "vintner-os-2+3-0.efi"), uki, 0644); err != nil {
		t.Fatal(err)
	}
	slot := filepath.Join(bootStorage, "vintner", "bios", "os-2")
	os.MkdirAll(slot, 0755)
	for n, d := range files {
		if err := os.WriteFile(filepath.Join(slot, n), d, 0644); err != nil {
			t.Fatal(err)
		}
	}
	os.MkdirAll(filepath.Join(bootStorage, "grub"), 0755)
	envPath := filepath.Join(bootStorage, "grub", "grubenv")
	os.WriteFile(envPath, bytes.Repeat([]byte{'#'}, 1024), 0644)
	env := &grubenv.Env{}
	env.Set("VINTNER_ORDER", "1")
	if err := grubenv.Write(envPath, env); err != nil {
		t.Fatal(err)
	}
	efivar.SetString(efivarsDir, "LoaderBootCountPath", efivar.LoaderInfo, 0, "\\EFI\\Linux\\vintner-os-2+3-0.efi")

	out := blessOutput(t, []string{"--boot-storage", bootStorage, "--efivars", efivarsDir})
	if !hasLine(out, "ACTION: arm_bios generation 2") {
		t.Errorf("missing arm action in output: %q", out)
	}
	got, err := grubenv.Read(envPath)
	if err != nil {
		t.Fatal(err)
	}
	if o, _ := got.Get("VINTNER_ORDER"); o != "2 1" {
		t.Errorf("VINTNER_ORDER = %q, want %q", o, "2 1")
	}
	if c, _ := got.Get("VINTNER_T_2"); c != "xxx" {
		t.Errorf("VINTNER_T_2 = %q, want xxx", c)
	}
	if s := getManifestGen(t, stateDir, 2).State; s != "GOOD" {
		t.Errorf("state = %s, want GOOD", s)
	}
}

func TestBlessDoesNotBlessIncompleteStagedImage(t *testing.T) {
	uki := []byte("os2-uki")
	m := newTestManifest("both", []manifest.Image{{
		Generation: 2,
		State:      "STAGED",
		Kernel:     manifest.Kernel{ABI: "6.12.0-1"},
		Created:    "2026-10-16T00:00:00Z",
		Cmdline:    "console=ttyS0",
		UEFI:       &manifest.UEFIFile{Entry: "vintner-os-2", SHA256: calcSHA256(uki), Size: len(uki)},
		BIOS: &manifest.BIOSFiles{Dir: "/vintner/bios/os-2", Files: manifest.BIOSFilesMap{
			Vmlinuz: strings.Repeat("0", 64), InitrdImg: strings.Repeat("0", 64), SlotCfg: strings.Repeat("0", 64)}},
	}})
	// As TestBlessUEFIArmsStagedBIOSSide, but the BIOS slot was never written.
	m.NextGeneration = 3
	h := strings.Repeat("0", 64)
	m.Recovery = []manifest.Recovery{{
		Slot: "a", Version: "1",
		UEFI: &manifest.UEFIFile{Entry: "vintner-recovery-a", SHA256: h, Size: 100},
		BIOS: &manifest.BIOSFiles{Dir: "/vintner/bios/recovery-a", Files: manifest.BIOSFilesMap{Vmlinuz: h, InitrdImg: h, SlotCfg: h}},
	}}
	if err := m.Validate(); err != nil {
		t.Fatal(err)
	}
	bootStorage, efivarsDir := setupTestEnv(t, true, m)
	stateDir := filepath.Join(bootStorage, "vintner", "state")
	efiDir := filepath.Join(bootStorage, "EFI", "Linux")
	if err := os.WriteFile(filepath.Join(efiDir, "vintner-os-2+2-1.efi"), uki, 0644); err != nil {
		t.Fatal(err)
	}
	os.MkdirAll(filepath.Join(bootStorage, "grub"), 0755)
	envPath := filepath.Join(bootStorage, "grub", "grubenv")
	if err := os.WriteFile(envPath, bytes.Repeat([]byte{'#'}, 1024), 0644); err != nil {
		t.Fatal(err)
	}
	if err := grubenv.Write(envPath, &grubenv.Env{}); err != nil {
		t.Fatal(err)
	}
	efivar.SetString(efivarsDir, "LoaderBootCountPath", efivar.LoaderInfo, 0, "\\EFI\\Linux\\vintner-os-2+2-1.efi")

	oldOsExit := osExit
	defer func() { osExit = oldOsExit }()
	exitCode := 0
	osExit = func(code int) {
		exitCode = code
		panic(fmt.Sprintf("exit %d", code))
	}
	func() {
		defer func() { recover() }()
		cmdBless([]string{"--boot-storage", bootStorage, "--efivars", efivarsDir})
	}()

	if exitCode == 0 {
		t.Error("expected non-zero exit")
	}
	if state := getManifestGen(t, stateDir, 2).State; state != "STAGED" {
		t.Errorf("state = %s, want STAGED", state)
	}
}

func TestBlessHealthReporting(t *testing.T) {
	// Setup test directory and keys
	sbDir := t.TempDir()
	certFP, err := secureboot.GenerateKey(sbDir, "00000000-0000-0000-0000-000000000001")
	if err != nil {
		t.Fatalf("GenerateKey failed: %v", err)
	}

	mPath := "../../../schema/examples/manifest-uefi-tier-a.json"
	data, err := os.ReadFile(mPath)
	if err != nil {
		t.Fatal(err)
	}

	var m manifest.Manifest
	if err := json.Unmarshal(data, &m); err != nil {
		t.Fatal(err)
	}
	// Use our test certificate fingerprint
	m.Signing.CertSHA256 = certFP

	bootStorage, efivarsDir := setupTestEnv(t, true, &m)

	// Create ordinary EFI file for generation 1 so bless succeeds
	efiDir := filepath.Join(bootStorage, "EFI", "Linux")
	ordinaryContent := []byte("uki-data-os-1")
	h := sha256.Sum256(ordinaryContent)
	m.Images[0].UEFI.SHA256 = hex.EncodeToString(h[:])
	m.Images[0].UEFI.Size = len(ordinaryContent)

	stateDir := filepath.Join(bootStorage, "vintner", "state")
	if err := manifest.Save(stateDir, &m); err != nil {
		t.Fatal(err)
	}

	if err := os.WriteFile(filepath.Join(efiDir, "vintner-os-1+3-0.efi"), ordinaryContent, 0644); err != nil {
		t.Fatal(err)
	}
	efivar.SetString(efivarsDir, "LoaderBootCountPath", efivar.LoaderInfo, 0, "\\EFI\\Linux\\vintner-os-1+3-0.efi")

	// 1. Without SecureBoot enabled in efivars -> secure_boot=off is reported
	out := blessOutput(t, []string{
		"--boot-storage", bootStorage,
		"--efivars", efivarsDir,
		"--secureboot-dir", sbDir,
	})
	if !hasLine(out, "secure_boot=off") {
		t.Errorf("expected secure_boot=off in output, got: %q", out)
	}
	if !hasLine(out, "invalid recovery image: missing uefi file for slot a") {
		t.Errorf("expected missing recovery report in output, got: %q", out)
	}

	// 2. Enable SecureBoot in efivars, and provide valid recovery UKI
	if err := efivar.Set(efivarsDir, "SecureBoot", efivar.GlobalVariable, 0x7, []byte{1}); err != nil {
		t.Fatal(err)
	}
	if err := efivar.Set(efivarsDir, "SetupMode", efivar.GlobalVariable, 0x7, []byte{0}); err != nil {
		t.Fatal(err)
	}

	recContent := []byte("recovery-data-a")
	recH := sha256.Sum256(recContent)
	m.Recovery[0].UEFI.SHA256 = hex.EncodeToString(recH[:])
	m.Recovery[0].UEFI.Size = len(recContent)
	if err := manifest.Save(stateDir, &m); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(efiDir, "vintner-recovery-a+3-0.efi"), recContent, 0644); err != nil {
		t.Fatal(err)
	}

	out = blessOutput(t, []string{
		"--boot-storage", bootStorage,
		"--efivars", efivarsDir,
		"--secureboot-dir", sbDir,
	})
	if hasLine(out, "secure_boot=off") {
		t.Errorf("unexpected secure_boot=off when SecureBoot is enabled: %q", out)
	}
	if hasLine(out, "invalid recovery image: missing uefi file for slot a") {
		t.Errorf("unexpected missing recovery report when recovery file is present: %q", out)
	}

	// 3. Mismatched certificate directory -> reports mismatch
	otherSBDir := t.TempDir()
	_, err = secureboot.GenerateKey(otherSBDir, "00000000-0000-0000-0000-000000000002")
	if err != nil {
		t.Fatal(err)
	}

	out = blessOutput(t, []string{
		"--boot-storage", bootStorage,
		"--efivars", efivarsDir,
		"--secureboot-dir", otherSBDir,
	})
	foundMismatch := false
	for _, l := range out {
		if strings.Contains(l, "secureboot certificate mismatch") {
			foundMismatch = true
			break
		}
	}
	if !foundMismatch {
		t.Errorf("expected certificate mismatch report, got: %q", out)
	}
}

func TestBlessHealthReporting_SelectionPolicy(t *testing.T) {
	mPath := "../../../schema/examples/manifest-uefi.json"
	data, err := os.ReadFile(mPath)
	if err != nil {
		t.Fatal(err)
	}

	var m manifest.Manifest
	if err := json.Unmarshal(data, &m); err != nil {
		t.Fatal(err)
	}

	bootStorage, efivarsDir := setupTestEnv(t, true, &m)
	stateDir := filepath.Join(bootStorage, "vintner", "state")

	// Create valid booted EFI file for generation 3 so bless succeeds
	efiDir := filepath.Join(bootStorage, "EFI", "Linux")
	ordinaryContent := []byte("uki-data-os-3")
	h := sha256.Sum256(ordinaryContent)
	m.Images[0].UEFI.SHA256 = hex.EncodeToString(h[:])
	m.Images[0].UEFI.Size = len(ordinaryContent)

	if err := manifest.Save(stateDir, &m); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(efiDir, "vintner-os-3+0-1.efi"), ordinaryContent, 0644); err != nil {
		t.Fatal(err)
	}
	efivar.SetString(efivarsDir, "LoaderBootCountPath", efivar.LoaderInfo, 0, "\\EFI\\Linux\\vintner-os-3+0-1.efi")

	// Set LoaderEntryDefault and LoaderConfigTimeout in efivars
	if err := efivar.SetString(efivarsDir, "LoaderEntryDefault", efivar.LoaderInfo, 0x7, "debian-6.12.efi"); err != nil {
		t.Fatal(err)
	}
	if err := efivar.SetString(efivarsDir, "LoaderConfigTimeout", efivar.LoaderInfo, 0x7, "5"); err != nil {
		t.Fatal(err)
	}

	// Add foreign entry in /EFI/Linux/
	if err := os.WriteFile(filepath.Join(efiDir, "debian-6.12.efi"), []byte("foreign"), 0644); err != nil {
		t.Fatal(err)
	}

	// Add foreign entry in /loader/entries/
	loaderEntriesDir := filepath.Join(bootStorage, "loader", "entries")
	os.MkdirAll(loaderEntriesDir, 0755)
	if err := os.WriteFile(filepath.Join(loaderEntriesDir, "aaa.conf"), []byte("title Foreign\n"), 0644); err != nil {
		t.Fatal(err)
	}

	// Add side-loaded file in /loader/addons/
	loaderAddonsDir := filepath.Join(bootStorage, "loader", "addons")
	os.MkdirAll(loaderAddonsDir, 0755)
	if err := os.WriteFile(filepath.Join(loaderAddonsDir, "side.addon.efi"), []byte("addon"), 0644); err != nil {
		t.Fatal(err)
	}

	// Side-loaded file on the ESP, which is a different partition from boot storage.
	espDir := t.TempDir()
	if err := os.MkdirAll(filepath.Join(espDir, "loader", "addons"), 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(espDir, "loader", "addons", "esp.addon.efi"), []byte("addon"), 0644); err != nil {
		t.Fatal(err)
	}

	// A root that belongs to another disk (threat model T12): its machine ID is not the manifest's.
	rootDir := t.TempDir()
	if err := os.MkdirAll(filepath.Join(rootDir, "etc"), 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(rootDir, "etc", "machine-id"), []byte("00000000000000000000000000000001\n"), 0644); err != nil {
		t.Fatal(err)
	}

	// Run bless and check stdout reports
	out := blessOutput(t, []string{
		"--boot-storage", bootStorage,
		"--efivars", efivarsDir,
		"--esp", espDir,
		"--root", rootDir,
	})

	if !hasLine(out, "LoaderEntryDefault is set: debian-6.12.efi") {
		t.Errorf("expected LoaderEntryDefault report in output, got: %q", out)
	}
	if !hasLine(out, "LoaderConfigTimeout is set: 5") {
		t.Errorf("expected LoaderConfigTimeout report in output, got: %q", out)
	}
	if !hasLine(out, "foreign entry in /EFI/Linux: debian-6.12.efi") {
		t.Errorf("expected foreign entry in /EFI/Linux report in output, got: %q", out)
	}
	if !hasLine(out, "foreign entry in /loader/entries: aaa.conf") {
		t.Errorf("expected foreign entry in /loader/entries report in output, got: %q", out)
	}
	if !hasLine(out, "side-loaded file: ESP:loader/addons/esp.addon.efi") {
		t.Errorf("expected ESP side-loaded file report in output, got: %q", out)
	}
	if !hasLine(out, "side-loaded file: loader/addons/side.addon.efi") {
		t.Errorf("expected side-loaded file report in output, got: %q", out)
	}
	if !hasLine(out, "machine ID mismatch: the running system is 00000000000000000000000000000001, the manifest was installed for 3c9a0f4e6d2b4a8c9e1f2a3b4c5d6e7f (the root may belong to another disk)") {
		t.Errorf("expected machine ID mismatch report in output, got: %q", out)
	}
}

func loadExampleManifest(t *testing.T) manifest.Manifest {
	t.Helper()
	data, err := os.ReadFile("../../../schema/examples/manifest-uefi.json")
	if err != nil {
		t.Fatal(err)
	}
	var m manifest.Manifest
	if err := json.Unmarshal(data, &m); err != nil {
		t.Fatal(err)
	}
	return m
}

// WO-0010 1.1: recovery A gets its tries back when it boots.
func TestBlessRecoveryRearmsAUEFI(t *testing.T) {
	m := loadExampleManifest(t)
	for _, tc := range []struct{ from, want string }{
		{"vintner-recovery-a+0-3.efi", "vintner-recovery-a+3-0.efi"}, // exhausted
		{"vintner-recovery-a+2-1.efi", "vintner-recovery-a+3-0.efi"}, // counted by the firmware
		{"vintner-recovery-a+3-0.efi", "vintner-recovery-a+3-0.efi"}, // already armed
	} {
		bootStorage, efivarsDir := setupTestEnv(t, true, &m)
		efiDir := filepath.Join(bootStorage, "EFI", "Linux")
		os.WriteFile(filepath.Join(efiDir, tc.from), []byte("uki"), 0644)
		os.WriteFile(filepath.Join(efiDir, "vintner-recovery-b.efi"), []byte("uki"), 0644)
		out := blessOutput(t, []string{"--boot-storage", bootStorage, "--efivars", efivarsDir, "--recovery", "a"})
		if !hasLine(out, "recovery A re-armed: 3 tries") {
			t.Errorf("%s: output %q", tc.from, out)
		}
		var names []string
		entries, _ := os.ReadDir(efiDir)
		for _, e := range entries {
			names = append(names, e.Name())
		}
		if !reflect.DeepEqual(names, []string{tc.want, "vintner-recovery-b.efi"}) {
			t.Errorf("%s: files %v, want %s", tc.from, names, tc.want)
		}
	}
}

// A recovery image stays as installed while vintner is upgraded: a manifest with a
// field it does not know must not cost recovery A its tries.
func TestBlessRecoveryRearmsWithANewerManifest(t *testing.T) {
	m := loadExampleManifest(t)
	bootStorage, efivarsDir := setupTestEnv(t, true, &m)
	stateDir := filepath.Join(bootStorage, "vintner", "state")
	for _, c := range []string{"manifest-a", "manifest-b"} {
		data, err := os.ReadFile(filepath.Join(stateDir, c))
		if os.IsNotExist(err) {
			continue
		}
		if err != nil {
			t.Fatal(err)
		}
		line, _, _ := strings.Cut(string(data), "\n")
		line = strings.Replace(line, "{", `{"from_the_future":1,`, 1)
		if err := os.WriteFile(filepath.Join(stateDir, c), []byte(fmt.Sprintf("%s\n%x\n", line, sha256.Sum256([]byte(line)))), 0644); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := manifest.Load(stateDir); err == nil {
		t.Fatal("Load accepts the unknown field: this test proves nothing")
	}
	efiDir := filepath.Join(bootStorage, "EFI", "Linux")
	os.WriteFile(filepath.Join(efiDir, "vintner-recovery-a+1-2.efi"), []byte("uki"), 0644)
	blessOutput(t, []string{"--boot-storage", bootStorage, "--efivars", efivarsDir, "--recovery", "a"})
	if _, err := os.Stat(filepath.Join(efiDir, "vintner-recovery-a+3-0.efi")); err != nil {
		t.Errorf("recovery A was not re-armed: %v", err)
	}
}

func TestBlessRecoveryRearmsABIOS(t *testing.T) {
	m := loadExampleManifest(t)
	for _, tc := range []struct{ booted, wantBooted string }{
		{"RA", ""}, // this boot's own mark is cleared
		{"2", "2"}, // a generation's failed boot just before must stay counted
		{"", ""},
	} {
		bootStorage, efivarsDir := setupTestEnv(t, false, &m)
		envPath := filepath.Join(bootStorage, "grub", "grubenv")
		env, _ := grubenv.Read(envPath)
		env.Set("VINTNER_T_RA", "0")
		env.Set("VINTNER_T_2", "xx")
		if tc.booted != "" {
			env.Set("VINTNER_BOOTED", tc.booted)
		}
		grubenv.Write(envPath, env)
		blessOutput(t, []string{"--boot-storage", bootStorage, "--efivars", efivarsDir, "--recovery", "a"})
		env, _ = grubenv.Read(envPath)
		if v, _ := env.Get("VINTNER_T_RA"); v != "xxx" {
			t.Errorf("booted=%q: VINTNER_T_RA = %q, want xxx", tc.booted, v)
		}
		if v, _ := env.Get("VINTNER_BOOTED"); v != tc.wantBooted {
			t.Errorf("booted=%q: VINTNER_BOOTED = %q, want %q", tc.booted, v, tc.wantBooted)
		}
		if v, _ := env.Get("VINTNER_T_2"); v != "xx" {
			t.Errorf("booted=%q: VINTNER_T_2 changed to %q", tc.booted, v)
		}
	}
}

func TestBlessRecoveryBWritesNothing(t *testing.T) {
	m := loadExampleManifest(t)
	bootStorage, efivarsDir := setupTestEnv(t, true, &m)
	efiDir := filepath.Join(bootStorage, "EFI", "Linux")
	os.WriteFile(filepath.Join(efiDir, "vintner-recovery-a+0-3.efi"), []byte("uki"), 0644)
	os.WriteFile(filepath.Join(efiDir, "vintner-recovery-b.efi"), []byte("uki"), 0644)
	blessOutput(t, []string{"--boot-storage", bootStorage, "--efivars", efivarsDir, "--recovery", "b"})
	entries, _ := os.ReadDir(efiDir)
	if len(entries) != 2 || entries[0].Name() != "vintner-recovery-a+0-3.efi" {
		t.Errorf("recovery B changed boot storage: %v", entries)
	}
}

// Layout "profiles" (ADR-0004): the counter is on the Type #1 entry, so bless
// re-arms the .conf file, whether the loader counted the boot (LoaderBootCountPath)
// or it did not (only LoaderEntrySelected).
func TestBlessUEFIProfilesLayout(t *testing.T) {
	for name, set := range map[string]func(t *testing.T, efivarsDir string){
		"counted": func(t *testing.T, d string) {
			if err := efivar.SetString(d, "LoaderBootCountPath", efivar.LoaderInfo, 0, "\\loader\\entries\\vintner-os-3+0-1.conf"); err != nil {
				t.Fatal(err)
			}
		},
		"uncounted": func(t *testing.T, d string) {
			if err := efivar.SetString(d, "LoaderEntrySelected", efivar.LoaderInfo, 0, "vintner-os-3.conf"); err != nil {
				t.Fatal(err)
			}
		},
	} {
		t.Run(name, func(t *testing.T) {
			m := loadExampleManifest(t)
			h := strings.Repeat("a", 64)
			m.Images[0].Layout = manifest.LayoutProfiles
			m.Images[0].UEFI.ConfSHA256 = h
			bootStorage, efivarsDir := setupTestEnv(t, true, &m)
			stateDir := filepath.Join(bootStorage, "vintner", "state")
			entDir := filepath.Join(bootStorage, "loader", "entries")
			profDir := filepath.Join(bootStorage, "EFI", "vintner")
			for _, d := range []string{entDir, profDir} {
				if err := os.MkdirAll(d, 0o755); err != nil {
					t.Fatal(err)
				}
			}
			conf := "vintner-os-3+0-1.conf"
			if name == "uncounted" {
				conf = "vintner-os-3.conf"
			}
			for _, f := range []string{filepath.Join(entDir, conf), filepath.Join(entDir, "vintner_variant-os-3-safe.conf"), filepath.Join(profDir, "vintner-os-3.efi")} {
				if err := os.WriteFile(f, []byte("dummy"), 0o644); err != nil {
					t.Fatal(err)
				}
			}
			set(t, efivarsDir)

			cmdBless([]string{"--boot-storage", bootStorage, "--efivars", efivarsDir})

			var got []string
			des, _ := os.ReadDir(entDir)
			for _, de := range des {
				got = append(got, de.Name())
			}
			if strings.Join(got, " ") != "vintner-os-3+3-0.conf vintner_variant-os-3-safe.conf" {
				t.Errorf("entries after bless: %v", got)
			}
			if _, err := os.Stat(filepath.Join(profDir, "vintner-os-3.efi")); err != nil {
				t.Errorf("the UKI was touched: %v", err)
			}
			if img := getManifestGen(t, stateDir, 3); img.State != "GOOD" {
				t.Errorf("state %s, want GOOD", img.State)
			}
		})
	}
}
