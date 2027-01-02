// SPDX-License-Identifier: GPL-2.0-or-later

package dkms

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

const (
	oldABI = "6.12.117+deb13-amd64"
	newABI = "6.12.122+deb13-amd64"
)

type system struct {
	t    *testing.T
	root string
}

func (s system) write(path, content string) {
	s.t.Helper()
	p := filepath.Join(s.root, path)
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		s.t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte(content), 0o644); err != nil {
		s.t.Fatal(err)
	}
}

func (s system) link(path, target string) {
	s.t.Helper()
	p := filepath.Join(s.root, path)
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		s.t.Fatal(err)
	}
	if err := os.Symlink(target, p); err != nil {
		s.t.Fatal(err)
	}
}

// add is "dkms add"; installed is "dkms install" for a kernel.
func (s system) add(name, version, conf string) {
	s.write("usr/src/"+name+"-"+version+"/dkms.conf", conf)
	s.link("var/lib/dkms/"+name+"/"+version+"/source", "/usr/src/"+name+"-"+version)
}

func (s system) installed(name, version, abi string) {
	s.write("var/lib/dkms/"+name+"/"+version+"/"+abi+"/x86_64/module/"+name+".ko", "")
	s.link("var/lib/dkms/"+name+"/kernel-"+abi+"-x86_64", version+"/"+abi+"/x86_64")
}

func (s system) headers(abi string) {
	s.write("usr/src/linux-headers-"+abi+"/include/x.h", "")
	s.link("lib/modules/"+abi+"/build", "/usr/src/linux-headers-"+abi)
}

// mergedHeaders is headers as Debian has them: /lib is a link to usr/lib, and the link
// to the headers is relative to the real directory.
func (s system) mergedHeaders(abi string) {
	s.link("lib", "usr/lib")
	s.write("usr/src/linux-headers-"+abi+"/include/x.h", "")
	s.link("usr/lib/modules/"+abi+"/build", "../../../src/linux-headers-"+abi)
}

func (s system) failedBuild(name, version, abi string) {
	s.write("var/lib/dkms/"+name+"/"+version+"/build/make.log",
		"DKMS (dkms-3.2.2) make.log for "+name+"/"+version+" for kernel "+abi+" (x86_64)\nerror\n")
}

func TestMissingFor(t *testing.T) {
	const auto = "PACKAGE_NAME=\"x\"\nAUTOINSTALL=\"yes\"\n"
	cases := []struct {
		name  string
		setup func(s system)
		want  string // "name version reason", joined by ";"
	}{
		{"no DKMS at all", func(s system) {}, ""},
		{"installed for the kernel", func(s system) {
			s.add("nvidia", "550.163.01", auto)
			s.installed("nvidia", "550.163.01", oldABI)
			s.installed("nvidia", "550.163.01", newABI)
			s.headers(newABI)
		}, ""},
		{"no headers", func(s system) {
			s.add("nvidia", "550.163.01", auto)
			s.installed("nvidia", "550.163.01", oldABI)
		}, "nvidia 550.163.01 headers"},
		{"does not build", func(s system) {
			s.headers(newABI)
			s.add("nvidia", "550.163.01", auto)
			s.installed("nvidia", "550.163.01", oldABI)
			s.failedBuild("nvidia", "550.163.01", newABI)
		}, "nvidia 550.163.01 build_failed"},
		{"does not build, on a merged /usr", func(s system) {
			s.mergedHeaders(newABI)
			s.add("nvidia", "550.163.01", auto)
			s.installed("nvidia", "550.163.01", oldABI)
			s.failedBuild("nvidia", "550.163.01", newABI)
		}, "nvidia 550.163.01 build_failed"},
		{"the failed build was for another kernel", func(s system) {
			s.headers(newABI)
			s.add("nvidia", "550.163.01", auto)
			s.installed("nvidia", "550.163.01", oldABI)
			s.failedBuild("nvidia", "550.163.01", "6.1.0-1-amd64")
		}, "nvidia 550.163.01 not_built"},
		{"never built anywhere", func(s system) {
			s.headers(newABI)
			s.add("nvidia", "550.163.01", auto)
			s.failedBuild("nvidia", "550.163.01", newABI)
		}, "nvidia 550.163.01 build_failed"},
		{"never built, and it names the kernels it supports", func(s system) {
			s.headers(newABI)
			s.add("old-card", "1", auto+"BUILD_EXCLUSIVE_KERNEL=\"^5\\.\"\n")
		}, ""},
		{"it names its kernels, and ran on an earlier one", func(s system) {
			s.headers(newABI)
			s.add("old-card", "1", auto+"BUILD_EXCLUSIVE_KERNEL_MAX=\"6.12.120\"\n")
			s.installed("old-card", "1", oldABI)
		}, "old-card 1 not_built"},
		{"not built for every kernel, and never used", func(s system) {
			s.headers(newABI)
			s.add("manual", "1", "PACKAGE_NAME=\"x\"\n")
		}, ""},
		{"a build that is not installed", func(s system) {
			s.headers(newABI)
			s.add("nvidia", "1", auto)
			s.write("var/lib/dkms/nvidia/1/"+newABI+"/x86_64/module/nvidia.ko", "")
		}, "nvidia 1 not_built"},
		{"the source is gone: DKMS cannot build it at all", func(s system) {
			s.link("var/lib/dkms/gone/1/source", "/usr/src/gone-1")
		}, ""},
		{"the newest version is named", func(s system) {
			s.add("nvidia", "550.90", auto)
			s.add("nvidia", "550.163", auto)
			s.installed("nvidia", "550.90", oldABI)
		}, "nvidia 550.163 headers"},
		{"an older version is installed for the kernel", func(s system) {
			s.add("nvidia", "1", auto)
			s.add("nvidia", "2", auto)
			s.installed("nvidia", "1", newABI)
		}, ""},
		{"a kernel whose name begins with this one's", func(s system) {
			s.headers(newABI)
			s.add("nvidia", "1", auto)
			s.installed("nvidia", "1", newABI+"-rt")
		}, "nvidia 1 not_built"},
		{"two of three", func(s system) {
			s.headers(newABI)
			for _, n := range []string{"c", "a", "b"} {
				s.add(n, "1", auto)
			}
			s.installed("b", "1", newABI)
		}, "a 1 not_built;c 1 not_built"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			s := system{t, t.TempDir()}
			c.setup(s)
			var got []string
			for _, m := range MissingFor(s.root, newABI) {
				got = append(got, m.Name+" "+m.Version+" "+m.Reason)
				if !strings.Contains(m.Detail, m.Name) || !strings.Contains(m.Detail, newABI) {
					t.Errorf("detail %q", m.Detail)
				}
			}
			if g := strings.Join(got, ";"); g != c.want {
				t.Errorf("got %q, want %q", g, c.want)
			}
		})
	}
}
