// SPDX-License-Identifier: GPL-2.0-or-later

package publish

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// The hooks leave the choice to vintner publish, and tell it which hook they are.
func TestHooksNameThemselves(t *testing.T) {
	sh, err := exec.LookPath("sh")
	if err != nil {
		t.Skip("no sh")
	}
	const abi = "6.12.122+deb13-amd64"
	for _, c := range []struct {
		script, hook string
		env          []string
		fails        bool // vintner publish fails
		calls        bool
		exit         int
	}{
		{script: "kernel-hooks/zz-vintner", hook: HookKernel, calls: true},
		{script: "kernel-hooks/zz-vintner", hook: HookKernel, calls: true, fails: true, exit: 1},
		{script: "initramfs-hooks/zz-vintner", hook: HookInitramfs, calls: true},
		{script: "initramfs-hooks/zz-vintner", hook: HookInitramfs, calls: true, fails: true, exit: 1},
		{script: "dkms/dkms-post-transaction", hook: HookModules, calls: true},
		// DKMS's own work is done, so its transaction does not fail with vintner's.
		{script: "dkms/dkms-post-transaction", hook: HookModules, calls: true, fails: true},
		{script: "dkms/dkms-post-transaction", env: []string{"DPKG_MAINTSCRIPT_PACKAGE=linux-image-" + abi, "DPKG_MAINTSCRIPT_NAME=prerm"}},
	} {
		t.Run(c.script, func(t *testing.T) {
			script, err := os.ReadFile("../../../integration/" + c.script)
			if err != nil {
				t.Fatal(err)
			}
			dir := filepath.ToSlash(t.TempDir())
			result := "exit 0"
			if c.fails {
				result = "exit 1"
			}
			if err := os.WriteFile(dir+"/vintner", []byte("#!/bin/sh\necho \"$*\" >> '"+dir+"/calls'\n"+result+"\n"), 0o755); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(dir+"/hook", []byte(strings.ReplaceAll(string(script), "/usr/sbin/vintner", dir+"/vintner")), 0o755); err != nil {
				t.Fatal(err)
			}
			cmd := exec.Command(sh, dir+"/hook", abi)
			cmd.Env = append(append(os.Environ(), "PATH="+dir+string(os.PathListSeparator)+os.Getenv("PATH")), c.env...)
			out, _ := cmd.CombinedOutput()
			if got := cmd.ProcessState.ExitCode(); got != c.exit {
				t.Errorf("exit %d, want %d\n%s", got, c.exit, out)
			}
			want := ""
			if c.calls {
				want = "publish --hook " + c.hook + " --kernel " + abi + "\n"
			}
			if calls, _ := os.ReadFile(dir + "/calls"); string(calls) != want {
				t.Errorf("vintner calls %q, want %q", calls, want)
			}
		})
	}
}
