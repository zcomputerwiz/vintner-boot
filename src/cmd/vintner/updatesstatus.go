// SPDX-License-Identifier: GPL-2.0-or-later

package main

import (
	"context"
	"errors"
	"os"

	"github.com/zcomputerwiz/vintner-boot/src/internal/biosloader"
	"github.com/zcomputerwiz/vintner-boot/src/internal/bootstorage"
	"github.com/zcomputerwiz/vintner-boot/src/internal/loaderupdate"
	"github.com/zcomputerwiz/vintner-boot/src/internal/manifest"
	"github.com/zcomputerwiz/vintner-boot/src/internal/payload"
	"github.com/zcomputerwiz/vintner-boot/src/internal/recoveryupdate"
	"github.com/zcomputerwiz/vintner-boot/src/internal/state"
	"github.com/zcomputerwiz/vintner-boot/src/internal/status"
	"github.com/zcomputerwiz/vintner-boot/src/internal/updatestate"
)

type updatesArgs struct {
	payloads, bootStorage, esp, efivars, secureBoot, loaderState, cmdline string
	uefi                                                                  bool
}

// updatesStatus says how far the installed package's recovery image and boot loader
// are. It is part of a report that a product needs early in boot, so whatever fails
// here becomes a word in the report, and the payloads are not read.
func updatesStatus(a updatesArgs, m *manifest.Manifest, v *state.View) status.Updates {
	word := func(s updatestate.Status, err error) updatestate.Status {
		if err != nil {
			return updatestate.Status{State: updatestate.Unknown, Detail: err.Error()}
		}
		return s
	}
	if _, err := os.Stat(a.payloads); errors.Is(err, os.ErrNotExist) {
		return status.Updates{} // no vintner-platform (or a recovery image): nothing to update from
	}
	pay, err := payload.List(a.payloads)
	if err != nil {
		u := word(updatestate.Status{}, err)
		return status.Updates{Recovery: u, Loader: u}
	}
	return status.Updates{
		Recovery: word(recoveryupdate.Check(recoveryupdate.Options{BootStorageDir: a.bootStorage, EFIVarDir: a.efivars, Payload: pay, View: v}, m)),
		Loader:   word(loaderStatus(a, m, pay)),
	}
}

func loaderStatus(a updatesArgs, m *manifest.Manifest, pay *payload.Payload) (updatestate.Status, error) {
	if !a.uefi {
		if _, err := os.Stat(biosEnableFile); err != nil {
			return updatestate.Status{State: updatestate.Off, Detail: "updates of the BIOS boot loader are switched off"}, nil
		}
		if biosloader.Running(a.cmdline) == "" {
			return updatestate.Status{State: updatestate.Off, Detail: biosloader.NoSupport}, nil
		}
		o, closeDisk, err := biosLoaderOptions(biosLoaderArgs{sub: "status", stateFile: a.loaderState}, a.bootStorage, a.cmdline, pay)
		if err != nil {
			return updatestate.Status{}, err
		}
		defer closeDisk()
		return biosloader.Check(context.Background(), o)
	}
	if a.esp == "" {
		if m.ESP == nil {
			return updatestate.Status{}, errors.New("the manifest names no EFI System Partition")
		}
		dev, err := bootstorage.ESPDevice(m.ESP.PartUUID)
		if err != nil {
			return updatestate.Status{}, err
		}
		unmount, err := bootstorage.MountESP(dev)
		if err != nil {
			return updatestate.Status{}, err
		}
		defer func() { _ = unmount() }()
		a.esp = bootstorage.ESPMountPoint
	}
	return loaderupdate.Check(loaderupdate.Options{ESPDir: a.esp, EFIVarDir: a.efivars, StateFile: a.loaderState, SecureBootDir: a.secureBoot,
		Tier: m.SecureBootTier, Payload: pay})
}
