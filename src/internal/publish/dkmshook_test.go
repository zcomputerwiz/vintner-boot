// SPDX-License-Identifier: GPL-2.0-or-later

package publish

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// The hook that DKMS and the headers packages run publishes for the newest installed
// kernel and for the kernel that boots by default already, and for no other: a new
// generation boots first, so a module change must not make an older kernel the default.
func TestDKMSHookPublishesOnlyWhatDoesNotChangeTheDefaultKernel(t *testing.T) {
	sh, err := exec.LookPath("sh")
	if err != nil {
		t.Skip("no sh")
	}
	hook, err := os.ReadFile("../../../integration/dkms/dkms-post-transaction")
	if err != nil {
		t.Fatal(err)
	}
	const generic, cloud, old = "6.12.122+deb13-amd64", "6.12.122+deb13-cloud-amd64", "6.12.117+deb13-amd64"
	for _, c := range []struct {
		name, kernel, status string
		installed            []string
		publishes            bool
	}{
		{"newest installed", generic, old, []string{old, generic}, true},
		{"older kernel", old, generic, []string{old, generic}, false},
		{"default kernel beside a flavour that sorts above it", generic, generic, []string{old, generic, cloud}, true},
		{"flavour of the same version that is not the default", generic, cloud, []string{generic, cloud}, false},
		{"older kernel, status unreadable", old, "", []string{old, generic}, false},
	} {
		t.Run(c.name, func(t *testing.T) {
			dir := filepath.ToSlash(t.TempDir())
			for _, k := range c.installed {
				if err := os.WriteFile(dir+"/vmlinuz-"+k, nil, 0o644); err != nil {
					t.Fatal(err)
				}
			}
			// The newest generation first, then an older one, laid out as vintner status --json does.
			status := "exit 1"
			if c.status != "" {
				status = `printf '    {\n      "abi": "%s",\n    },\n    {\n      "abi": "%s",\n' '` + c.status + `' '` + old + `'`
			}
			fake := "#!/bin/sh\nif [ \"$1\" = status ]; then " + status + "; else echo \"$*\" >> '" + dir + "/calls'; fi\n"
			if err := os.WriteFile(dir+"/vintner", []byte(fake), 0o755); err != nil {
				t.Fatal(err)
			}
			script := strings.NewReplacer("/boot/", dir+"/", "/usr/sbin/vintner", "sh "+dir+"/vintner").Replace(string(hook))
			if err := os.WriteFile(dir+"/hook", []byte(script), 0o755); err != nil {
				t.Fatal(err)
			}
			if out, err := exec.Command(sh, dir+"/hook", c.kernel).CombinedOutput(); err != nil {
				t.Fatalf("hook: %v\n%s", err, out)
			}
			calls, _ := os.ReadFile(dir + "/calls")
			want := ""
			if c.publishes {
				want = "publish --kernel " + c.kernel + "\n"
			}
			if string(calls) != want {
				t.Errorf("vintner calls %q, want %q", calls, want)
			}
		})
	}
}
