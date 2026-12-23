// SPDX-License-Identifier: GPL-2.0-or-later

// Command vintner manages vintner-boot images, boot state and recovery.
package main

import (
	"fmt"
	"os"
)

func main() {
	if len(os.Args) < 2 {
		usage()
		osExit(2)
	}
	switch os.Args[1] {
	case "bless":
		cmdBless(os.Args[2:])
	case "cmdline":
		cmdCmdline(os.Args[2:])
	case "boot-entry":
		cmdBootEntry(os.Args[2:])
	case "install":
		cmdInstall(os.Args[2:])
	case "menu-timeout":
		cmdMenuTimeout(os.Args[2:])
	case "next-boot":
		cmdNextBoot(os.Args[2:])
	case "manifest":
		cmdManifest(os.Args[2:])
	case "publish":
		cmdPublish(os.Args[2:])
	case "reconcile":
		cmdReconcile(os.Args[2:])
	case "status":
		cmdStatus(os.Args[2:])
	case "loader-update":
		cmdLoaderUpdate(os.Args[2:])
	case "recovery-update":
		cmdRecoveryUpdate(os.Args[2:])
	case "secureboot":
		cmdSecureBoot(os.Args[2:])
	case "help", "-h", "--help":
		usage()
	default:
		fmt.Fprintf(os.Stderr, "vintner: unknown command %q\n", os.Args[1])
		usage()
		osExit(2)
	}
	osExit(0) // unmounts boot storage if a command mounted it
}

func usage() {
	fmt.Fprintln(os.Stderr, "usage: vintner <command> [arguments]\n\nAvailable commands:\n  bless      Bless the current boot\n  cmdline    Show or set the kernel command-line options\n  install    Check a layout and install vintner onto it\n  loader-update  Update the boot loader on the ESP, with one trial boot\n  manifest   Manage the installation manifest\n  menu-timeout  Show or set how long the boot menu is shown\n  next-boot  Choose what the next boot does, once\n  publish    Publish kernel and initramfs boot image\n  reconcile  Reconcile boot state\n  recovery-update  Update the recovery images on boot storage\n  secureboot Initialize machine Secure Boot keys\n  status     Report the installation and the boot as JSON")
}
