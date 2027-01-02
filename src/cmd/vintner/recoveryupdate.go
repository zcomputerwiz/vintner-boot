// SPDX-License-Identifier: GPL-2.0-or-later

package main

import (
	"context"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/zcomputerwiz/vintner-boot/src/internal/atomicfile"
	"github.com/zcomputerwiz/vintner-boot/src/internal/efivar"
	"github.com/zcomputerwiz/vintner-boot/src/internal/manifest"
	"github.com/zcomputerwiz/vintner-boot/src/internal/payload"
	"github.com/zcomputerwiz/vintner-boot/src/internal/publish"
	"github.com/zcomputerwiz/vintner-boot/src/internal/recoveryupdate"
)

// Every shutdown looks whether an update is due, and reads the images themselves only
// this often: on a hard disk it takes seconds.
const recoveryCheckEvery = 7 * 24 * time.Hour

// recoveryCheckedFile holds the time of the last shutdown that read them.
const recoveryCheckedFile = "/var/lib/vintner/recovery-checked"

// recoveryCheckDue says whether the images are to be read again. A time in the future
// is one from before the clock was set right.
func recoveryCheckDue(file string, now time.Time) bool {
	b, err := os.ReadFile(file)
	if err != nil {
		return true
	}
	last, err := time.Parse(time.RFC3339, strings.TrimSpace(string(b)))
	return err != nil || last.After(now) || now.Sub(last) >= recoveryCheckEvery
}

func cmdRecoveryUpdate(args []string) { osExit(runRecoveryUpdate(args, os.Stdout, os.Stderr)) }

// runRecoveryUpdate implements vintner recovery-update (docs/recovery-update.md).
func runRecoveryUpdate(args []string, stdout, stderr io.Writer) int {
	usage := func() int {
		fmt.Fprintln(stderr, "usage: vintner recovery-update <subcommand> [arguments]\n\nAvailable subcommands:\n  stage   Write the installed package's recovery image to the slot that is due\n  status  Say whether the recovery images are up to date; change nothing")
		return 2
	}
	if len(args) < 1 || (args[0] != "stage" && args[0] != "status") {
		return usage()
	}
	sub := args[0]
	fs := flag.NewFlagSet("vintner recovery-update "+sub, flag.ContinueOnError)
	fs.SetOutput(stderr)
	bootStorage := fs.String("boot-storage", "", "boot storage directory (default: mount the partition named by vintner.bootstorage=)")
	efivars := fs.String("efivars", efivar.DefaultDir, "the efivarfs directory")
	payloads := fs.String("payload-dir", payload.DefaultDir, "the payloads of vintner-platform")
	sbDir := fs.String("secureboot-dir", "/etc/vintner/secureboot", "the machine key set")
	atShutdown, keyboard, checked := new(bool), new(string), new(string)
	if sub == "stage" {
		keyboard = fs.String("keyboard-file", recoveryupdate.KeyboardFile, "the system's keyboard setting, whose layout recovery gets")
		atShutdown = fs.Bool("at-shutdown", false, "do nothing unless the system is shutting down, and read the images only when one is due or once a week (for vintner-recovery-update.service)")
		checked = fs.String("checked-file", recoveryCheckedFile, "with --at-shutdown: when the images were last read")
	}
	if err := fs.Parse(args[1:]); err != nil {
		return 2
	}
	if fs.NArg() > 0 {
		return usage()
	}
	if *atShutdown {
		if notAtThisShutdown("recovery-update", stdout) {
			return 0
		}
		if _, err := os.Stat(*payloads); os.IsNotExist(err) {
			return 0 // vintner-platform is not installed: there is nothing to update from
		}
	}
	fail := func(err error) int {
		fmt.Fprintf(stderr, "vintner recovery-update %s: %v\n", sub, err)
		return 1
	}
	lock, err := publish.AcquireLock(publish.DefaultLockPath(*bootStorage))
	if err != nil {
		return fail(err)
	}
	defer lock.Close()
	dir, err := mountBootStorage(*bootStorage, sub == "stage")
	if err != nil {
		return fail(err)
	}
	m, err := manifest.Load(filepath.Join(dir, "vintner", "state"))
	if err != nil {
		return fail(err)
	}
	o := recoveryupdate.Options{BootStorageDir: dir, EFIVarDir: *efivars, SecureBootDir: *sbDir}
	o.Quick = *atShutdown && !recoveryCheckDue(*checked, time.Now())
	if *atShutdown {
		o.Checked = func() {
			if err := writeRecoveryChecked(*checked, time.Now()); err != nil {
				fmt.Fprintf(stderr, "vintner recovery-update stage: %v\n", err)
			}
		}
	}
	open := payload.Open
	if o.Quick {
		open = payload.List
	}
	if o.Payload, err = open(*payloads); err != nil {
		return fail(err)
	}
	var msg, took string
	if sub == "stage" {
		// Not worth missing an update for.
		if k, err := recoveryupdate.UpdateKeymap(dir, *keyboard); err != nil {
			fmt.Fprintf(stderr, "vintner recovery-update stage: the keyboard layout for recovery: %v\n", err)
		} else if k != "" {
			fmt.Fprintf(stdout, "%svintner recovery-update: recovery uses the keyboard layout %s now\n", shutdownLine(*atShutdown, ""), k)
		}
		step, end := updateProgress("recovery", recoveryupdate.Steps)
		o.Progress = step
		msg, err = recoveryupdate.Stage(context.Background(), o, m)
		took = end()
	} else {
		msg, err = recoveryupdate.Status(o, m)
	}
	if err != nil {
		return fail(err)
	}
	fmt.Fprintf(stdout, "%svintner recovery-update: %s%s\n", shutdownLine(*atShutdown, took), msg, took)
	return 0
}

func writeRecoveryChecked(file string, now time.Time) error {
	if err := os.MkdirAll(filepath.Dir(file), 0o755); err != nil {
		return err
	}
	return atomicfile.Write(file, []byte(now.UTC().Format(time.RFC3339)+"\n"), 0o644)
}
