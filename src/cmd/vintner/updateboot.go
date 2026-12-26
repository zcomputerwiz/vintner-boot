// SPDX-License-Identifier: GPL-2.0-or-later

package main

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"

	"github.com/zcomputerwiz/vintner-boot/src/internal/atomicfile"
	"github.com/zcomputerwiz/vintner-boot/src/internal/bls"
	"github.com/zcomputerwiz/vintner-boot/src/internal/efivar"
	"github.com/zcomputerwiz/vintner-boot/src/internal/grubenv"
	"github.com/zcomputerwiz/vintner-boot/src/internal/manifest"
)

// updateBootMark exists from an update boot that got its try back until the next
// good boot.
func updateBootMark(root string) string {
	return filepath.Join(root, "var", "lib", "vintner", "update-boot")
}

// refundUpdateBoot gives the image that the loader counted for this boot its try
// back (docs/update-boots.md). It changes the counter and nothing else, and only
// when the loader really took a try from an image that is not FAILED.
//
// Only one update boot between two good boots gets its try back. An update that
// hangs before it takes its request (/system-update) away is started again at every
// switch-on; with a refund each time no counter would ever run out, and the machine
// would never get to recovery.
func refundUpdateBoot(m *manifest.Manifest, bootStorage, efivars string, isUEFI bool, mark string) (string, error) {
	var gen int
	var give func() (string, error) // gives the try back; nil when no try was taken

	if isUEFI {
		_, val, err := efivar.GetString(efivars, "LoaderBootCountPath", efivar.LoaderInfo)
		if errors.Is(err, efivar.ErrNotFound) {
			return "the boot loader counted no try: nothing changed", nil
		}
		if err != nil {
			return "", fmt.Errorf("read LoaderBootCountPath: %w", err)
		}
		counted := val[strings.LastIndexAny(val, `\/`)+1:]
		e, _ := bls.ParseAny(counted)
		var ok bool
		if gen, ok = bls.IsVintnerOrdinary(e.Stem); !ok {
			return fmt.Sprintf("booted %s, not an image of the system: nothing changed", counted), nil
		}
		dir := filepath.Join(bootStorage, "EFI", "Linux")
		if e.Ext == ".conf" { // layout "profiles" (ADR-0004)
			dir = filepath.Join(bootStorage, "loader", "entries")
		}
		from, to, err := bls.Refund(dir, counted, m.Tries)
		if err != nil {
			return "", err
		}
		if from != "" {
			give = func() (string, error) {
				return to, bls.RenameSync(filepath.Join(dir, from), filepath.Join(dir, to))
			}
		}
	} else {
		path := filepath.Join(bootStorage, "grub", "grubenv")
		env, err := grubenv.Read(path)
		if err != nil {
			return "", fmt.Errorf("read grubenv: %w", err)
		}
		val, _ := env.Get("VINTNER_BOOTED")
		if gen, err = strconv.Atoi(val); err != nil {
			return "the boot loader counted no try of an image of the system: nothing changed", nil
		}
		key := "VINTNER_T_" + strconv.Itoa(gen)
		left, _ := env.Get(key)
		valid := left == "0" || (left != "" && strings.Trim(left, "x") == "")
		left = strings.TrimPrefix(left, "0") // "0" is no try left
		if valid && len(left) < m.Tries {
			give = func() (string, error) {
				env.Set(key, left+"x")
				env.Unset("VINTNER_BOOTED") // it says that a try is taken and not blessed
				return fmt.Sprintf("%d of %d", len(left)+1, m.Tries), grubenv.Write(path, env)
			}
		}
	}

	state := ""
	for _, img := range m.Images {
		if img.Generation == gen {
			state = img.State
		}
	}
	switch {
	case state == "":
		return "", fmt.Errorf("generation %d has no manifest record", gen)
	case state == "FAILED":
		return fmt.Sprintf("generation %d is FAILED: nothing changed", gen), nil
	case give == nil:
		return fmt.Sprintf("generation %d has no try to get back: nothing changed", gen), nil
	}
	if _, err := os.Lstat(mark); err == nil {
		return fmt.Sprintf("there was no good boot since the last update boot: this one costs generation %d a try", gen), nil
	} else if !errors.Is(err, os.ErrNotExist) {
		return "", err
	}

	// The mark comes first: a power cut between the two costs a try and nothing else.
	if err := os.MkdirAll(filepath.Dir(mark), 0o755); err != nil {
		return "", err
	}
	if err := atomicfile.Write(mark, []byte(strconv.Itoa(gen)+"\n"), 0o644); err != nil {
		return "", err
	}
	now, err := give()
	if err != nil {
		return "", fmt.Errorf("give generation %d its try back: %w", gen, err)
	}
	return fmt.Sprintf("generation %d has its try back (%s)", gen, now), nil
}
