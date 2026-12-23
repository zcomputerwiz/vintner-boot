// SPDX-License-Identifier: GPL-2.0-or-later

package main

import (
	"bytes"
	"os"
	"path/filepath"
	"testing"
)

// The service calls "stage --at-shutdown" whenever it is stopped: a package
// removal or a restart of the unit must not prepare anything.
func TestLoaderUpdateAtShutdownNeedsAShutdown(t *testing.T) {
	defer func(f func() bool, r string) { systemStopping, updateRoot = f, r }(systemStopping, updateRoot)
	updateRoot = t.TempDir()
	dir := t.TempDir()
	os.MkdirAll(filepath.Join(dir, "payloads"), 0o755) // not a valid payload: opening it fails
	args := []string{"stage", "--at-shutdown", "--efivars", dir, "--boot-storage", dir, "--payload-dir", filepath.Join(dir, "payloads"), "--state-file", filepath.Join(dir, "s")}
	var out, errb bytes.Buffer
	systemStopping = func() bool { return false }
	if rc := runLoaderUpdate(args, &out, &errb); rc != 0 || out.Len()+errb.Len() != 0 {
		t.Errorf("not stopping: exit %d, %q %q", rc, out.String(), errb.String())
	}
	systemStopping = func() bool { return true }
	if rc := runLoaderUpdate(args, &out, &errb); rc != 1 {
		t.Errorf("stopping: exit %d, want the attempt", rc)
	}
	errb.Reset()
	args[7] = filepath.Join(dir, "none")
	if rc := runLoaderUpdate(args, &out, &errb); rc != 0 || errb.Len() != 0 {
		t.Errorf("without vintner-platform: exit %d, %q", rc, errb.String())
	}
}
