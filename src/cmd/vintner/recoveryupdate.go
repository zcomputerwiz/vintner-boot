// SPDX-License-Identifier: GPL-2.0-or-later

package main

import (
	"context"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"

	"github.com/zcomputerwiz/vintner-boot/src/internal/efivar"
	"github.com/zcomputerwiz/vintner-boot/src/internal/manifest"
	"github.com/zcomputerwiz/vintner-boot/src/internal/payload"
	"github.com/zcomputerwiz/vintner-boot/src/internal/publish"
	"github.com/zcomputerwiz/vintner-boot/src/internal/recoveryupdate"
)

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
	atShutdown, keyboard := new(bool), new(string)
	if sub == "stage" {
		keyboard = fs.String("keyboard-file", recoveryupdate.KeyboardFile, "the system's keyboard setting, whose layout recovery gets")
		atShutdown = fs.Bool("at-shutdown", false, "do nothing unless the system is shutting down (for vintner-recovery-update.service)")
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
	if o.Payload, err = payload.Open(*payloads); err != nil {
		return fail(err)
	}
	var msg string
	if sub == "stage" {
		// Not worth missing an update for.
		if k, err := recoveryupdate.UpdateKeymap(dir, *keyboard); err != nil {
			fmt.Fprintf(stderr, "vintner recovery-update stage: the keyboard layout for recovery: %v\n", err)
		} else if k != "" {
			fmt.Fprintf(stdout, "vintner recovery-update: recovery uses the keyboard layout %s now\n", k)
		}
		step, end := updateProgress("recovery", recoveryupdate.Steps)
		o.Progress = step
		msg, err = recoveryupdate.Stage(context.Background(), o, m)
		msg += end()
	} else {
		msg, err = recoveryupdate.Status(o, m)
	}
	if err != nil {
		return fail(err)
	}
	fmt.Fprintf(stdout, "vintner recovery-update: %s\n", msg)
	return 0
}
