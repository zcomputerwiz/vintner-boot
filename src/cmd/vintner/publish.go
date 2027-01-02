// SPDX-License-Identifier: GPL-2.0-or-later

package main

import (
	"context"
	"flag"
	"fmt"
	"os"
	"strings"

	"github.com/zcomputerwiz/vintner-boot/src/internal/dkms"
	"github.com/zcomputerwiz/vintner-boot/src/internal/publish"
)

func cmdPublish(args []string) {
	fs := flag.NewFlagSet("vintner publish", flag.ExitOnError)
	kernelABI := fs.String("kernel", "", "kernel ABI to publish (required)")
	hook := fs.String("hook", "", "run by a hook: \"kernel\", \"initramfs\" or \"modules\"; publishes only when that does not change which kernel flavour boots")
	bootStorage := fs.String("boot-storage", "", "boot storage directory (default: mount on demand)")
	stateDir := fs.String("state-dir", "", "manifest directory (default <boot-storage>/vintner/state)")
	rootDir := fs.String("root-dir", "/", "root filesystem directory")
	lockFile := fs.String("lock-file", "", "lock file path (default /run/vintner/publish.lock)")
	cmdlineFile := fs.String("cmdline-file", "", "kernel cmdline file (default /proc/cmdline)")
	variantsDir := fs.String("variants-dir", "", "the product's variant declarations (default <root-dir>/etc/vintner/variants.d)")

	productFile := fs.String("product-file", "", "the product's name for the menu (default <root-dir>/etc/vintner/product.conf)")
	kernelCmdline := fs.String("kernel-cmdline-file", "", "the product's kernel command-line options (default <root-dir>/etc/kernel/cmdline)")

	layout := fs.String("layout", "", `UEFI layout: "profiles" (one multi-profile UKI, ADR-0004; needs ukify from systemd 257) or "separate" (one UKI per variant); default: /etc/vintner/layout, else "profiles"`)

	fs.Parse(args)

	if *kernelABI == "" {
		fmt.Fprintln(os.Stderr, "vintner publish: --kernel <abi> is required")
		usagePublish()
		osExit(2)
		return
	}

	switch *hook {
	case "", publish.HookKernel, publish.HookInitramfs, publish.HookModules:
	default:
		fmt.Fprintf(os.Stderr, "vintner publish: unknown --hook %q\n", *hook)
		usagePublish()
		osExit(2)
		return
	}

	configuring, replaces := maintParams(os.Getenv("DEB_MAINT_PARAMS"))
	if *hook == publish.HookInitramfs && configuring {
		*hook = publish.HookKernel // the initramfs of a kernel package that is being installed
	}

	opts := publish.Options{
		KernelABI:         *kernelABI,
		Hook:              *hook,
		Upgrade:           replaces,
		BootStorageDir:    *bootStorage,
		StateDir:          *stateDir,
		RootDir:           *rootDir,
		LockFile:          *lockFile,
		CmdlineFile:       *cmdlineFile,
		VariantsDir:       *variantsDir,
		ProductFile:       *productFile,
		KernelCmdlineFile: *kernelCmdline,
		Layout:            *layout,
		Stdout:            os.Stdout,
		Stderr:            os.Stderr,
	}

	res, err := publish.Publish(context.Background(), opts)
	if err != nil {
		fmt.Fprintf(os.Stderr, "vintner publish: %v\n", err)
		osExit(1)
		return
	}
	// Said where somebody sees it: in the output of the update that brought the kernel.
	if !res.Unchanged {
		for _, d := range dkms.MissingFor(*rootDir, *kernelABI) {
			fmt.Fprintf(os.Stderr, "vintner: warning: %s. Unless this update still builds it, the next start is without it.\n", d.Detail)
		}
	}
}

// maintParams reads the arguments of a kernel package's postinst, which Debian hands to
// the kernel hooks and what they run: "configure" and the version that was configured
// before, if any.
func maintParams(s string) (configuring, replaces bool) {
	f := strings.Fields(strings.NewReplacer("'", "", `"`, "").Replace(s))
	configuring = len(f) > 0 && f[0] == "configure"
	return configuring, configuring && len(f) > 1
}

func usagePublish() {
	fmt.Fprintln(os.Stderr, "usage: vintner publish --kernel <abi> [--hook kernel|initramfs|modules] [--boot-storage DIR] [--state-dir DIR] [--root-dir DIR]")
}
