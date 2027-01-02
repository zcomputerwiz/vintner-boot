// SPDX-License-Identifier: GPL-2.0-or-later

package main

import (
	"context"
	"flag"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"

	"github.com/zcomputerwiz/vintner-boot/src/internal/biosloader"
	"github.com/zcomputerwiz/vintner-boot/src/internal/bootstorage"
	"github.com/zcomputerwiz/vintner-boot/src/internal/efivar"
	"github.com/zcomputerwiz/vintner-boot/src/internal/loaderupdate"
	"github.com/zcomputerwiz/vintner-boot/src/internal/manifest"
	"github.com/zcomputerwiz/vintner-boot/src/internal/payload"
	"github.com/zcomputerwiz/vintner-boot/src/internal/publish"
)

func cmdLoaderUpdate(args []string) { osExit(runLoaderUpdate(args, os.Stdout, os.Stderr)) }

// systemStopping says whether systemd is shutting the machine down. Tests replace it.
var systemStopping = func() bool {
	out, _ := exec.Command("systemctl", "is-system-running").Output() // exits 1 unless "running"
	return strings.TrimSpace(string(out)) == "stopping"
}

// runLoaderUpdate implements vintner loader-update (docs/loader-update.md).
func runLoaderUpdate(args []string, stdout, stderr io.Writer) int {
	usage := func() int {
		fmt.Fprintln(stderr, "usage: vintner loader-update <subcommand> [arguments]\n\nAvailable subcommands:\n  stage    Prepare the installed package's boot loader for one trial at the next boot\n  confirm  After a healthy boot: put a boot loader that worked in place, or give it up\n  status   Say whether the boot loader is up to date; change nothing")
		return 2
	}
	if len(args) < 1 {
		return usage()
	}
	sub := args[0]
	if sub != "stage" && sub != "confirm" && sub != "status" {
		return usage()
	}
	fs := flag.NewFlagSet("vintner loader-update "+sub, flag.ContinueOnError)
	fs.SetOutput(stderr)
	bootStorage := fs.String("boot-storage", "", "boot storage directory (default: mount the partition named by vintner.bootstorage=)")
	esp := fs.String("esp", "", "ESP directory (default: mount the manifest's esp.partuuid)")
	efivars := fs.String("efivars", efivar.DefaultDir, "the efivarfs directory")
	payloads := fs.String("payload-dir", payload.DefaultDir, "the payloads of vintner-platform")
	sbDir := fs.String("secureboot-dir", "/etc/vintner/secureboot", "the machine key set")
	stateFile := fs.String("state-file", "", "where the update is remembered between boots (default: "+loaderupdate.DefaultStateFile+", on BIOS "+biosloader.DefaultStateFile+")")
	cmdlineFile := fs.String("cmdline", "/proc/cmdline", "BIOS: the running kernel's command line")
	disk := fs.String("disk", "", "BIOS: the whole disk (default: the one that holds boot storage)")
	var retry, atShutdown *bool
	if sub == "stage" {
		retry = fs.Bool("retry", false, "try an update again that did not start before")
		atShutdown = fs.Bool("at-shutdown", false, "do nothing unless the system is shutting down (for vintner-loader-update.service)")
	}
	if err := fs.Parse(args[1:]); err != nil {
		return 2
	}
	if fs.NArg() > 0 {
		return usage()
	}
	fail := func(err error) int {
		fmt.Fprintf(stderr, "vintner loader-update %s: %v\n", sub, err)
		return 1
	}
	if atShutdown != nil && *atShutdown && notAtThisShutdown("loader-update", stdout) {
		return 0
	}
	if _, err := os.Stat(*payloads); atShutdown != nil && *atShutdown && os.IsNotExist(err) {
		return 0 // vintner-platform is not installed: there is nothing to update from
	}
	if st, err := os.Stat(*efivars); err != nil || !st.IsDir() {
		if _, err := os.Stat("/sys/firmware/efi"); err == nil && *efivars == efivar.DefaultDir {
			return fail(fmt.Errorf("%s is not mounted", *efivars))
		}
		a := biosLoaderArgs{sub: sub, bootStorage: *bootStorage, payloads: *payloads, stateFile: *stateFile, cmdlineFile: *cmdlineFile, dev: *disk}
		if a.stateFile == "" {
			a.stateFile = biosloader.DefaultStateFile
		}
		if sub == "stage" {
			a.retry, a.atShutdown = *retry, *atShutdown
		}
		return runBIOSLoaderUpdate(a, stdout, stderr)
	}
	if *stateFile == "" {
		*stateFile = loaderupdate.DefaultStateFile
	}
	if sub == "confirm" {
		if st, err := loaderupdate.LoadState(*stateFile); err != nil {
			return fail(err)
		} else if st == nil {
			return 0 // no update: nothing is mounted
		}
	}
	lock, err := publish.AcquireLock(publish.DefaultLockPath(*bootStorage))
	if err != nil {
		return fail(err)
	}
	defer lock.Close()
	dir, err := mountBootStorage(*bootStorage, false)
	if err != nil {
		return fail(err)
	}
	m, err := manifest.Load(filepath.Join(dir, "vintner", "state"))
	if err != nil {
		return fail(err)
	}
	o := loaderupdate.Options{ESPDir: *esp, EFIVarDir: *efivars, StateFile: *stateFile, SecureBootDir: *sbDir, Tier: m.SecureBootTier, Log: stdout}
	if retry != nil {
		o.Retry = *retry
	}
	if sub != "confirm" {
		if o.Payload, err = payload.OpenPart(*payloads, "uefi/"); err != nil {
			return fail(err)
		}
	}
	if o.ESPDir == "" {
		if m.ESP == nil {
			return fail(fmt.Errorf("the manifest names no EFI System Partition"))
		}
		dev, err := bootstorage.ESPDevice(m.ESP.PartUUID)
		if err != nil {
			return fail(err)
		}
		mount := bootstorage.MountESPWritable
		if sub == "status" {
			mount = bootstorage.MountESP
		}
		unmount, err := mount(dev)
		if err != nil {
			return fail(err)
		}
		defer func() {
			if err := unmount(); err != nil {
				fmt.Fprintf(stderr, "vintner loader-update: unmount the ESP: %v\n", err)
			}
		}()
		o.ESPDir = bootstorage.ESPMountPoint
	}
	var msg, took string
	switch sub {
	case "stage":
		step, end := updateProgress("loader", loaderupdate.Steps)
		o.Progress = step
		msg, _, err = loaderupdate.Stage(context.Background(), o)
		took = end()
	case "confirm":
		msg, err = loaderupdate.Confirm(o)
	case "status":
		var ok bool
		var st *loaderupdate.State
		if ok, err = loaderupdate.UpToDate(o); err == nil {
			st, err = loaderupdate.LoadState(*stateFile)
		}
		msg = "the boot loader is older than the installed package"
		if ok {
			msg = "the boot loader is up to date"
		}
		if st != nil {
			msg += "; update: " + st.Phase
		}
	}
	if err != nil {
		return fail(err)
	}
	if msg != "" {
		fmt.Fprintf(stdout, "%svintner loader-update: %s%s\n", shutdownLine(atShutdown != nil && *atShutdown, took), msg, took)
	}
	return 0
}
