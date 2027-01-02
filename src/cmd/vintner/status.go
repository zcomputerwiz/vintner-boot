// SPDX-License-Identifier: GPL-2.0-or-later

package main

import (
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"

	"github.com/zcomputerwiz/vintner-boot/src/internal/efivar"
	"github.com/zcomputerwiz/vintner-boot/src/internal/manifest"
	"github.com/zcomputerwiz/vintner-boot/src/internal/payload"
	"github.com/zcomputerwiz/vintner-boot/src/internal/publish"
	"github.com/zcomputerwiz/vintner-boot/src/internal/state"
	"github.com/zcomputerwiz/vintner-boot/src/internal/status"
	"github.com/zcomputerwiz/vintner-boot/src/internal/updatestate"
)

// Exit codes of vintner status (docs/status.md).
const (
	statusOK     = 0 // the report was made; health findings do not change it
	statusFailed = 1 // an I/O or state error
	statusUsage  = 2
	statusNone   = 3 // not a vintner installation: no valid manifest
)

func cmdStatus(args []string) {
	osExit(runStatus(args, os.Stdout, os.Stderr))
}

// statusError is the --json output when there is no report.
type statusError struct {
	OK    bool   `json:"ok"`
	Code  string `json:"code"`
	Error string `json:"error"`
}

// runStatus implements vintner status (WO-0010 4.5). It reads and writes
// nothing, and takes no lock: a product calls it early in boot and must not wait
// behind a publish.
func runStatus(args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("vintner status", flag.ContinueOnError)
	fs.SetOutput(stderr)
	bootStorage := fs.String("boot-storage", "", "boot storage directory (default: mount the partition named by vintner.bootstorage= read-only on demand)")
	stateDir := fs.String("state-dir", "", "manifest directory (default <boot-storage>/vintner/state)")
	efivarsDir := fs.String("efivars", efivar.DefaultDir, "efivars directory")
	secureBootDir := fs.String("secureboot-dir", "/etc/vintner/secureboot", "directory holding machine keys and certificates")
	rootDir := fs.String("root", "/", "the root of the running system, whose /lib/modules the images' module trees are compared with")
	cmdlineFile := fs.String("cmdline", "/proc/cmdline", "the running kernel's command line")
	sigEnforce := fs.String("sig-enforce", status.DefaultSigEnforce, "the kernel's module signature enforcement parameter")
	payloads := fs.String("payload-dir", payload.DefaultDir, "the payloads of vintner-platform")
	esp := fs.String("esp", "", "ESP directory (default: mount the manifest's esp.partuuid read-only)")
	loaderState := fs.String("loader-state-file", "", "where a boot loader update is remembered between boots (default: that of vintner loader-update)")
	asJSON := fs.Bool("json", false, "print the status as one JSON object")
	verify := fs.Bool("verify", false, "also read every image on boot storage and compare it with its record (hundreds of megabytes)")
	fs.Usage = func() {
		fmt.Fprintln(stderr, "usage: vintner status [--json] [--verify]")
		fs.PrintDefaults()
	}
	if err := fs.Parse(args); err != nil {
		return statusUsage
	}
	if fs.NArg() != 0 {
		fmt.Fprintf(stderr, "vintner status: unexpected argument %q\n", fs.Arg(0))
		return statusUsage
	}

	fail := func(code int, kind string, err error) int {
		if *asJSON {
			_ = json.NewEncoder(stdout).Encode(statusError{Code: kind, Error: err.Error()})
		} else {
			fmt.Fprintf(stderr, "vintner status: %v\n", err)
		}
		return code
	}

	info, err := os.Stat(*efivarsDir)
	uefi := err == nil && info.IsDir()

	dir, err := mountBootStorage(*bootStorage, false)
	if err != nil {
		return fail(statusFailed, "failed", err)
	}
	sDir := *stateDir
	if sDir == "" {
		sDir = filepath.Join(dir, "vintner", "state")
	}
	m, err := manifest.LoadReadOnly(sDir)
	if err != nil {
		if errors.Is(err, manifest.ErrNoValidCopy) {
			return fail(statusNone, "not-vintner", fmt.Errorf("no valid manifest in %s: this is not a vintner installation", sDir))
		}
		return fail(statusFailed, "failed", fmt.Errorf("failed to load manifest: %w", err))
	}
	scan := func() (*state.View, error) { return state.ScanQuick(dir, m) }
	if *verify {
		scan = func() (*state.View, error) { return state.Scan(dir) }
	}
	v, err := scan()
	if err != nil {
		return fail(statusFailed, "failed", fmt.Errorf("failed to scan boot storage: %w", err))
	}
	_, reports := state.Reconcile(m, v)
	if *verify {
		reports = append(reports, state.Damaged(m, v)...)
	}
	reports = append(reports, publish.StaleReports(m, *rootDir)...)
	cmdline, _ := os.ReadFile(*cmdlineFile)

	r := status.Build(status.Inputs{
		Manifest:       m,
		View:           v,
		Cmdline:        string(cmdline),
		IsUEFI:         uefi,
		EfivarsDir:     *efivarsDir,
		SecureBootDir:  *secureBootDir,
		SigEnforcePath: *sigEnforce,
		Reports:        reports,
		RootDir:        *rootDir,
		NewestKernel:   func(abi string) string { return publish.NewestKernel(*rootDir, abi) },
		Updates: updatesStatus(updatesArgs{payloads: *payloads, bootStorage: dir, esp: *esp, efivars: *efivarsDir,
			secureBoot: *secureBootDir, loaderState: *loaderState, cmdline: string(cmdline), uefi: uefi}, m, v),
	})
	if *asJSON {
		enc := json.NewEncoder(stdout)
		enc.SetIndent("", "  ")
		_ = enc.Encode(r)
		return statusOK
	}
	printStatus(stdout, r)
	return statusOK
}

func printStatus(w io.Writer, r *status.Report) {
	fmt.Fprintf(w, "firmware: %s (booted through %s), secure boot tier %s\n", r.Firmware, r.BootedFirmware, r.SecureBootTier)
	if r.MachineKey != nil {
		fmt.Fprintf(w, "machine key: %s\n", *r.MachineKey)
	}
	for _, g := range r.Generations {
		tries := ""
		if g.TriesLeft != nil {
			tries = fmt.Sprintf(", %d tries left", *g.TriesLeft)
		}
		stale := ""
		if g.Stale {
			stale = ", stale (its module tree changed)"
		}
		fmt.Fprintf(w, "generation %d: %s, %s, kernel %s%s%s\n", g.Generation, g.State, g.Date, g.ABI, tries, stale)
		for _, v := range g.Variants {
			fmt.Fprintf(w, "    variant %s: %s\n", v.ID, v.Title)
		}
	}
	b := r.Booted
	switch b.Kind {
	case status.KindGeneration:
		fmt.Fprintf(w, "booted: generation %d", *b.Generation)
	case status.KindVariant:
		fmt.Fprintf(w, "booted: variant %s of generation %d", b.Variant, *b.Generation)
	case status.KindRecovery:
		fmt.Fprintf(w, "booted: recovery %s", b.Slot)
	default:
		fmt.Fprint(w, "booted: not a vintner entry")
	}
	if b.FailedAttempts != nil {
		fmt.Fprintf(w, ", %d earlier boots failed", *b.FailedAttempts)
	}
	if b.FellBack != nil && *b.FellBack && b.FellBackFrom != nil {
		fmt.Fprintf(w, ", fell back from generation %d", *b.FellBackFrom)
	}
	fmt.Fprintln(w)
	fmt.Fprintf(w, "out-of-tree modules: %s", r.Modules.OutOfTree)
	if r.Modules.Reason != "" {
		fmt.Fprintf(w, " (%s)", r.Modules.Reason)
	}
	fmt.Fprintln(w)
	for _, d := range r.Drivers.Missing {
		when := "installed, but not what boots next"
		switch {
		case d.Running:
			when = "the running one"
		case d.Next:
			when = "what boots next"
		}
		fmt.Fprintf(w, "%s (this kernel is %s)\n", d.Detail, when)
	}
	for _, u := range []struct {
		name string
		s    updatestate.Status
	}{{"recovery image", r.Updates.Recovery}, {"boot loader", r.Updates.Loader}} {
		if u.s.State == updatestate.None {
			continue
		}
		fmt.Fprintf(w, "update of the %s: %s", u.name, u.s.State)
		if u.s.Detail != "" {
			fmt.Fprintf(w, " (%s)", u.s.Detail)
		}
		fmt.Fprintln(w)
	}
	if r.Restart.Needed {
		fmt.Fprintf(w, "restart needed: %s\n", strings.Join(r.Restart.Reasons, ", "))
	}
	if r.Healthy {
		if !r.ContentsChecked {
			fmt.Fprintln(w, "health: ok (the images were not read: --verify does)")
			return
		}
		fmt.Fprintln(w, "health: ok")
		return
	}
	for _, h := range r.Health {
		fmt.Fprintf(w, "health: %s\n", h)
	}
}
