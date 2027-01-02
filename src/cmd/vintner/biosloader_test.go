// SPDX-License-Identifier: GPL-2.0-or-later

package main

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// The updates of the BIOS loader are off until the file exists, and a machine whose
// loader has no support for them is left alone even then: neither needs a disk.
func TestBIOSLoaderUpdateIsOffByDefault(t *testing.T) {
	defer func(f func() bool, r, e string) { systemStopping, updateRoot, biosEnableFile = f, r, e }(systemStopping, updateRoot, biosEnableFile)
	dir := t.TempDir()
	systemStopping, updateRoot, biosEnableFile = func() bool { return true }, dir, filepath.Join(dir, "enable")
	os.WriteFile(filepath.Join(dir, "cmdline"), []byte("root=UUID=1 vintner.image=os-1 vintner.loader=a\n"), 0o644)
	os.WriteFile(filepath.Join(dir, "old"), []byte("root=UUID=1 vintner.image=os-1\n"), 0o644)
	run := func(cmdline string, more ...string) (int, string, string) {
		var out, errb bytes.Buffer
		args := append([]string{"stage", "--efivars", filepath.Join(dir, "none"), "--boot-storage", dir, "--payload-dir", dir, "--state-file", filepath.Join(dir, "s"), "--cmdline", filepath.Join(dir, cmdline)}, more...)
		return runLoaderUpdate(args, &out, &errb), out.String(), errb.String()
	}
	if rc, out, errs := run("cmdline", "--at-shutdown"); rc != 0 || out+errs != "" {
		t.Errorf("off, at shutdown: %d %q %q", rc, out, errs)
	}
	if rc, out, _ := run("cmdline"); rc != 0 || !strings.Contains(out, "switched off") {
		t.Errorf("off: %d %q", rc, out)
	}
	os.WriteFile(biosEnableFile, nil, 0o644)
	if rc, out, _ := run("old", "--at-shutdown"); rc != 0 || !strings.HasPrefix(out, "<7>") || !strings.Contains(out, "left alone") {
		t.Errorf("an old loader: %d %q", rc, out)
	}
	if rc, _, _ := run("cmdline", "--at-shutdown"); rc != 1 {
		t.Errorf("on: exit %d, want the attempt", rc)
	}
}
