// SPDX-License-Identifier: GPL-2.0-or-later

package main

import (
	"bytes"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/zcomputerwiz/vintner-boot/src/internal/shutdownupdate"
)

// Both updates wait when the product asks for it, before they touch anything.
func TestUpdatesWaitAtABadMoment(t *testing.T) {
	defer func(f func() bool, r string) { systemStopping, updateRoot = f, r }(systemStopping, updateRoot)
	systemStopping, updateRoot = func() bool { return true }, t.TempDir()
	skip := filepath.Join(updateRoot, shutdownupdate.SkipFile)
	if err := os.MkdirAll(filepath.Dir(skip), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(skip, nil, 0o644); err != nil {
		t.Fatal(err)
	}
	for _, run := range []func([]string, io.Writer, io.Writer) int{runLoaderUpdate, runRecoveryUpdate} {
		var out, errb bytes.Buffer
		if rc := run([]string{"stage", "--at-shutdown", "--boot-storage", t.TempDir(), "--payload-dir", t.TempDir()}, &out, &errb); rc != 0 ||
			!strings.HasPrefix(out.String(), "<7>vintner ") || !strings.Contains(out.String(), "not now: /run/vintner/skip-update asks for none") || errb.Len() != 0 {
			t.Errorf("exit %d, %q %q", rc, out.String(), errb.String())
		}
	}
}

// Only work, or a command given by a person, is worth a line on the console.
func TestShutdownLine(t *testing.T) {
	for _, c := range []struct {
		atShutdown bool
		took, want string
	}{{true, "", "<7>"}, {true, " [0.8 s]", ""}, {false, "", ""}, {false, " [0.8 s]", ""}} {
		if got := shutdownLine(c.atShutdown, c.took); got != c.want {
			t.Errorf("at shutdown %v, took %q: %q, want %q", c.atShutdown, c.took, got, c.want)
		}
	}
}

func TestProgressIsShownOnlyDuringAnUpdate(t *testing.T) {
	defer func(r string) { updateRoot = r }(updateRoot)
	updateRoot = t.TempDir()
	name := filepath.Join(updateRoot, shutdownupdate.ProgressFile)
	step, end := updateProgress("recovery", 3)
	if took := end(); took != "" {
		t.Errorf("no step, but %q", took)
	}
	step(1)
	if _, err := os.Stat(name); err != nil {
		t.Error(err)
	}
	if took := end(); !strings.Contains(took, " s]") {
		t.Errorf("took %q", took)
	}
	if _, err := os.Stat(name); !os.IsNotExist(err) {
		t.Error("the progress file is left")
	}
}
