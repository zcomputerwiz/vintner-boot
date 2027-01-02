// SPDX-License-Identifier: GPL-2.0-or-later

package main

import (
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/zcomputerwiz/vintner-boot/src/internal/bls"
	"github.com/zcomputerwiz/vintner-boot/src/internal/bootstorage"
	"github.com/zcomputerwiz/vintner-boot/src/internal/dkms"
	"github.com/zcomputerwiz/vintner-boot/src/internal/efivar"
	"github.com/zcomputerwiz/vintner-boot/src/internal/grubenv"
	"github.com/zcomputerwiz/vintner-boot/src/internal/manifest"
	"github.com/zcomputerwiz/vintner-boot/src/internal/publish"
	"github.com/zcomputerwiz/vintner-boot/src/internal/recoveryupdate"
	"github.com/zcomputerwiz/vintner-boot/src/internal/state"
	"github.com/zcomputerwiz/vintner-boot/src/internal/variants"
)

func cmdBless(args []string) {
	fs := flag.NewFlagSet("vintner bless", flag.ExitOnError)
	bootStorage := fs.String("boot-storage", "", "boot storage directory (default: mount the partition named by vintner.bootstorage= on demand)")
	stateDir := fs.String("state-dir", "", "manifest directory (default <boot-storage>/vintner/state)")
	efivarsDir := fs.String("efivars", "/sys/firmware/efi/efivars", "efivars directory")
	secureBootDir := fs.String("secureboot-dir", "/etc/vintner/secureboot", "directory holding machine keys and certificates")
	rootDir := fs.String("root", "/", "the root of the running system, whose /lib/modules the images' module trees are compared with")
	espDir := fs.String("esp", "", "ESP directory to scan for side-loaded files (default: mount the manifest's esp.partuuid read-only on demand)")
	recoverySlot := fs.String("recovery", "", "run from the recovery image of slot a or b: re-arm recovery A (WO-0010 1.1), touch nothing else")

	updateBoot := fs.Bool("update-boot", false, "this boot only installs updates (system-update.target): give it its try back, and do not mark the image GOOD")
	cmdlineFile := fs.String("cmdline", "/proc/cmdline", "the running kernel's command line")

	fs.Parse(args)

	// A variant boot changes no boot state (WO-0010 D-D, 4.3): no rename, no
	// grubenv write, no manifest change, no reconciliation. That includes a
	// VINTNER_BOOTED that a failed ordinary boot left just before (BIOS): it stays,
	// so that the next ordinary boot counts the failure.
	if data, err := os.ReadFile(*cmdlineFile); err == nil {
		for _, f := range strings.Fields(string(data)) {
			if strings.HasPrefix(f, variants.Token) {
				fmt.Printf("vintner bless: booted variant %s: nothing changed\n", strings.TrimPrefix(f, variants.Token))
				osExit(0)
				return
			}
		}
	}

	lockPath := publish.DefaultLockPath(*bootStorage)
	lock, err := publish.AcquireLock(lockPath)
	if err != nil {
		fmt.Fprintf(os.Stderr, "vintner bless: %v\n", err)
		osExit(1)
		return
	}
	defer lock.Close()

	dir, err := mountBootStorage(*bootStorage, true)
	if err != nil {
		fmt.Fprintf(os.Stderr, "vintner bless: %v\n", err)
		osExit(1)
		return
	}
	*bootStorage = dir

	sDir := *stateDir
	if sDir == "" {
		sDir = filepath.Join(*bootStorage, "vintner", "state")
	}

	info, err := os.Stat(*efivarsDir)
	isUEFI := err == nil && info.IsDir()

	if *recoverySlot != "" {
		// The recovery image can be older than the vintner that wrote the manifest.
		tries, err := manifest.LoadTries(sDir)
		if err != nil {
			fmt.Fprintf(os.Stderr, "vintner bless: failed to load manifest: %v\n", err)
			osExit(1)
			return
		}
		if err := blessRecovery(*recoverySlot, tries, *bootStorage, isUEFI); err != nil {
			fmt.Fprintf(os.Stderr, "vintner bless: %v\n", err)
			osExit(1)
			return
		}
		// Which recovery version works here (docs/recovery-update.md). Without the
		// record the backup only keeps its older version.
		if err := recoveryupdate.RecordStart(*bootStorage, *recoverySlot, recoveryupdate.VersionFile); err != nil {
			fmt.Fprintf(os.Stderr, "vintner bless: record the start: %v\n", err)
		}
		return
	}

	m, err := manifest.Load(sDir)
	if err != nil {
		fmt.Fprintf(os.Stderr, "vintner bless: failed to load manifest: %v\n", err)
		osExit(1)
		return
	}

	if *updateBoot {
		msg, err := refundUpdateBoot(m, *bootStorage, *efivarsDir, isUEFI, updateBootMark(*rootDir))
		if err != nil {
			fmt.Fprintf(os.Stderr, "vintner bless: update boot: %v\n", err)
			osExit(1)
			return
		}
		fmt.Printf("vintner bless: update boot: %s\n", msg)
		return
	}

	var bootedGen int

	if isUEFI {
		varName := "LoaderBootCountPath"
		_, val, err := efivar.GetString(*efivarsDir, varName, efivar.LoaderInfo)
		if errors.Is(err, efivar.ErrNotFound) {
			// systemd-boot sets LoaderBootCountPath only when it renamed the entry. A
			// vintner entry booted without it was not counted (its file lost its
			// counter, or the rename failed): find it by LoaderEntrySelected and
			// re-arm it all the same, so that a good boot is not lost and the file
			// gets its counter back.
			varName = "LoaderEntrySelected"
			_, val, err = efivar.GetString(*efivarsDir, varName, efivar.LoaderInfo)
			if errors.Is(err, efivar.ErrNotFound) {
				fmt.Fprintln(os.Stderr, "vintner bless: neither LoaderBootCountPath nor LoaderEntrySelected is set: not booted by systemd-boot, nothing to bless")
				osExit(0)
				return
			}
		}
		if err != nil {
			fmt.Fprintf(os.Stderr, "vintner bless: failed to read %s: %v\n", varName, err)
			osExit(1)
			return
		}

		// e.g. \EFI\Linux\vintner-os-42+2-1.efi, or vintner-os-42.efi for LoaderEntrySelected
		filename := val[strings.LastIndexAny(val, `\/`)+1:]
		if l := strings.ToLower(filename); !strings.HasSuffix(l, ".efi") && !strings.HasSuffix(l, ".conf") {
			filename += ".efi"
		}

		// A UKI of the original layout carries its counter in its own name; in layout
		// "profiles" (ADR-0004) the counter is on the Type #1 entry (.conf).
		parsed, ok := bls.ParseAny(filename)
		if !ok {
			fmt.Fprintf(os.Stderr, "vintner bless: not an EFI or boot entry file: %s\n", filename)
			osExit(1)
		}
		stem := parsed.Stem

		if _, ok := bls.IsVintnerRecovery(stem); ok {
			osExit(0)
		}

		gen, ok := bls.IsVintnerOrdinary(stem)
		if !ok && varName == "LoaderEntrySelected" {
			// An uncounted entry vintner does not own (a foreign UKI): nothing to bless.
			fmt.Fprintf(os.Stderr, "vintner bless: booted %s, not a vintner entry: nothing to bless\n", stem)
			osExit(0)
			return
		}
		if !ok {
			fmt.Fprintf(os.Stderr, "vintner bless: not a vintner ordinary entry: %s\n", stem)
			osExit(1)
		}

		efiDir := filepath.Join(*bootStorage, "EFI", "Linux")
		rearm := bls.Rearm
		if parsed.Ext == ".conf" {
			efiDir = filepath.Join(*bootStorage, "loader", "entries")
			rearm = bls.RearmConf
		}
		if err := rearm(efiDir, stem, m.Tries); err != nil {
			fmt.Fprintf(os.Stderr, "vintner bless: failed to rearm: %v\n", err)
			osExit(1)
		}

		bootedGen = gen
	} else {
		// BIOS
		envPath := filepath.Join(*bootStorage, "grub", "grubenv")
		env, err := grubenv.Read(envPath)
		if err != nil {
			fmt.Fprintf(os.Stderr, "vintner bless: failed to read grubenv: %v\n", err)
			osExit(1)
		}

		val, ok := env.Get("VINTNER_BOOTED")
		if !ok || val == "" || val == "RA" {
			osExit(0)
		}

		gen, err := strconv.Atoi(val)
		if err != nil {
			fmt.Fprintf(os.Stderr, "vintner bless: invalid VINTNER_BOOTED: %v\n", val)
			osExit(1)
		}

		env.Set(fmt.Sprintf("VINTNER_T_%d", gen), strings.Repeat("x", m.Tries))
		env.Unset("VINTNER_BOOTED")

		if err := grubenv.Write(envPath, env); err != nil {
			fmt.Fprintf(os.Stderr, "vintner bless: failed to write grubenv: %v\n", err)
			osExit(1)
		}

		bootedGen = gen
	}

	// A booted image still STAGED was interrupted before it was fully published
	// (for example BIOS never armed). Finish that now, or the GOOD mark below
	// would hide it from reconciliation.
	for _, img := range m.Images {
		if img.Generation == bootedGen && img.State == "STAGED" {
			v, err := state.ScanQuick(*bootStorage, m)
			if err != nil {
				fmt.Fprintf(os.Stderr, "vintner bless: failed to scan boot storage: %v\n", err)
				osExit(1)
				return
			}
			actions, _ := state.Reconcile(m, v)
			for _, a := range actions {
				fmt.Printf("ACTION: %s\n", a)
				if err := state.Apply(*bootStorage, a); err != nil {
					fmt.Fprintf(os.Stderr, "vintner bless: %s failed: %v\n", a.Type, err)
					osExit(1)
					return
				}
			}
			stillStaged := false
			for _, reconciled := range m.Images {
				if reconciled.Generation == bootedGen && reconciled.State == "STAGED" {
					stillStaged = true
					break
				}
			}
			if stillStaged {
				fmt.Fprintf(os.Stderr, "vintner bless: generation %d publication is incomplete\n", bootedGen)
				osExit(1)
				return
			}
			break
		}
	}

	// Update manifest
	foundRecord := false
	for i := range m.Images {
		if m.Images[i].Generation == bootedGen {
			m.Images[i].State = "GOOD"
			now := time.Now().UTC().Format(time.RFC3339)
			if m.Images[i].FirstGood == nil {
				m.Images[i].FirstGood = &now
			}
			m.Images[i].LastGood = &now
			foundRecord = true
			break
		}
	}

	if !foundRecord {
		fmt.Fprintf(os.Stderr, "vintner bless: generation %d has no manifest record\n", bootedGen)
		osExit(1)
	}

	if err := m.Validate(); err != nil {
		fmt.Fprintf(os.Stderr, "vintner bless: manifest validation failed: %v\n", err)
		osExit(1)
	}

	if err := manifest.Save(sDir, m); err != nil {
		fmt.Fprintf(os.Stderr, "vintner bless: failed to save manifest: %v\n", err)
		osExit(1)
		return
	}

	// A good boot: the next update boot may have its try back again.
	if err := os.Remove(updateBootMark(*rootDir)); err != nil && !errors.Is(err, os.ErrNotExist) {
		fmt.Fprintf(os.Stderr, "vintner bless: %v\n", err)
	}

	// Reconcile boot storage after re-arming booted image
	origJSON, err := json.Marshal(m)
	if err != nil {
		fmt.Fprintf(os.Stderr, "vintner bless: %v\n", err)
		osExit(1)
		return
	}

	origImages := append([]manifest.Image(nil), m.Images...)

	v, err := state.ScanQuick(*bootStorage, m)
	if err != nil {
		fmt.Fprintf(os.Stderr, "vintner bless: failed to scan boot storage: %v\n", err)
		osExit(1)
		return
	}

	actions, reports := state.Reconcile(m, v)

	// Threat model T6: side-loaded files also count on the ESP. Found by the
	// manifest's partition identity, mounted read-only; /boot/efi need not be
	// mounted. An unreadable ESP is reported, not fatal.
	if isUEFI || *espDir != "" {
		root := *espDir
		if root == "" && m.ESP != nil {
			dev, derr := bootstorage.ESPDevice(m.ESP.PartUUID)
			if derr == nil {
				var unmount func() error
				if unmount, derr = bootstorage.MountESP(dev); derr == nil {
					defer func() { _ = unmount() }()
					root = bootstorage.ESPMountPoint
				}
			}
			if derr != nil {
				reports = append(reports, fmt.Sprintf("esp: cannot scan for side-loaded files: %v", derr))
			}
		}
		if root != "" {
			if err := v.AddESP(root); err != nil {
				reports = append(reports, fmt.Sprintf("esp: cannot scan for side-loaded files: %v", err))
			}
		}
	}
	reports = append(reports, state.CheckHealth(m, v, *efivarsDir, *secureBootDir, isUEFI)...)
	reports = append(reports, publish.StaleReports(m, *rootDir)...)
	// Threat model T12: the running root should be the one the manifest was installed for.
	if id, rerr := os.ReadFile(filepath.Join(*rootDir, "etc", "machine-id")); rerr == nil {
		if r := state.MachineIDReport(m, string(id)); r != "" {
			reports = append(reports, r)
		}
	}

	for _, r := range reports {
		fmt.Println(r)
	}
	// The boot is good all the same: whether the machine can do without a driver is
	// for the product's own check to say (docs/health-checks.md).
	for _, img := range m.Images {
		if img.Generation == bootedGen {
			for _, d := range dkms.MissingFor(*rootDir, img.Kernel.ABI) {
				fmt.Println(d.Detail)
			}
		}
	}

	for _, a := range actions {
		fmt.Printf("ACTION: %s\n", a)
		if err := state.Apply(*bootStorage, a); err != nil {
			fmt.Fprintf(os.Stderr, "vintner bless: %s failed: %v\n", a.Type, err)
			osExit(1)
			return
		}
	}

	newStates := make(map[int]string, len(m.Images))
	for _, img := range m.Images {
		newStates[img.Generation] = img.State
	}
	for _, img := range origImages {
		if s, ok := newStates[img.Generation]; !ok {
			fmt.Printf("generation %d: %s -> removed\n", img.Generation, img.State)
		} else if s != img.State {
			fmt.Printf("generation %d: %s -> %s\n", img.Generation, img.State, s)
		}
	}

	newJSON, err := json.Marshal(m)
	if err != nil {
		fmt.Fprintf(os.Stderr, "vintner bless: %v\n", err)
		osExit(1)
		return
	}

	if string(origJSON) != string(newJSON) {
		if err := m.Validate(); err != nil {
			fmt.Fprintf(os.Stderr, "vintner bless: validation failed after reconcile: %v\n", err)
			osExit(1)
			return
		}
		if err := manifest.Save(sDir, m); err != nil {
			fmt.Fprintf(os.Stderr, "vintner bless: failed to save manifest after reconcile: %v\n", err)
			osExit(1)
			return
		}
	}
}

var osExit = os.Exit

// blessRecovery is what the recovery image runs once its early checks pass
// (boot storage found by its manifest and mounted read-write). Recovery A has
// a bounded number of counted boots like any entry; booting it for real means
// it works, so it gets all its tries back (ADR-0003, firmware/bios/INTERFACE.md).
// Recovery B has no counter. It touches no generation and no manifest state.
func blessRecovery(slot string, tries int, bootStorage string, isUEFI bool) error {
	switch slot {
	case "b":
		fmt.Println("recovery B has no boot counter: nothing to re-arm")
		return nil
	case "a":
	default:
		return fmt.Errorf("--recovery takes a or b, not %q", slot)
	}

	if isUEFI {
		efiDir := filepath.Join(bootStorage, "EFI", "Linux")
		if err := bls.Rearm(efiDir, "vintner-recovery-a", tries); err != nil {
			return fmt.Errorf("re-arm recovery A: %w", err)
		}
		fmt.Printf("recovery A re-armed: %d tries\n", tries)
		return nil
	}

	envPath := filepath.Join(bootStorage, "grub", "grubenv")
	env, err := grubenv.Read(envPath)
	if err != nil {
		return fmt.Errorf("read grubenv: %w", err)
	}
	env.Set("VINTNER_T_RA", strings.Repeat("x", tries))
	// VINTNER_BOOTED=RA is this boot's own mark. Any other value belongs to a
	// generation that failed just before and must stay, so the failure counts.
	if v, ok := env.Get("VINTNER_BOOTED"); ok && v == "RA" {
		env.Unset("VINTNER_BOOTED")
	}
	if err := grubenv.Write(envPath, env); err != nil {
		return fmt.Errorf("write grubenv: %w", err)
	}
	fmt.Printf("recovery A re-armed: %d tries\n", tries)
	return nil
}
