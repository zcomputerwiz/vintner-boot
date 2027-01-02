// SPDX-License-Identifier: GPL-2.0-or-later

// Package dkms finds drivers that DKMS should have built for a kernel and did not.
// Debian's hooks build them when a kernel or its headers are installed, and the two
// ways that fails are easy to miss: without the kernel's headers DKMS skips every
// driver and reports success, and a driver that does not compile leaves packages half
// configured. It reads DKMS's own records and runs nothing, so it works at boot.
package dkms

import (
	"bufio"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"

	vercmp "github.com/zcomputerwiz/vintner-boot/src/internal/version"
)

// Why a driver is missing. Words are only ever added.
const (
	ReasonHeaders = "headers"      // the kernel's headers are not installed
	ReasonBuild   = "build_failed" // it was tried and did not build
	ReasonOther   = "not_built"    // neither: it was not tried, or it does not support this kernel
)

// Missing is a driver that is not installed for a kernel.
type Missing struct {
	Name    string
	Version string
	Reason  string // Reason* words
	Detail  string // a sentence for people
}

const tree = "var/lib/dkms"

var (
	autoinstall = regexp.MustCompile(`(?mi)^\s*AUTOINSTALL=["']?yes`)
	// A driver with one of these may leave a kernel out on purpose.
	exclusive = regexp.MustCompile(`(?m)^\s*(BUILD_EXCLUSIVE_[A-Z_]+|OBSOLETE_BY)=`)
)

// MissingFor lists the drivers that are not installed for kernel abi under root, by
// name. A driver counts when it is installed for another kernel, or when DKMS should
// build it for every kernel and its configuration names no exceptions.
func MissingFor(root, abi string) []Missing {
	var out []Missing
	names, _ := os.ReadDir(filepath.Join(root, tree))
	for _, n := range names {
		if !n.IsDir() {
			continue
		}
		dir := filepath.Join(root, tree, n.Name())
		version := ""
		here, elsewhere := false, false
		entries, _ := os.ReadDir(dir)
		for _, e := range entries {
			if kernel, ok := strings.CutPrefix(e.Name(), "kernel-"); ok {
				// kernel-<abi>-<arch> points to the build that is installed.
				if target := resolve(root, filepath.Join(dir, e.Name())); target == "" || !isDir(filepath.Join(target, "module")) {
					continue
				}
				if arch, ok := strings.CutPrefix(kernel, abi+"-"); ok && !strings.Contains(arch, "-") {
					here = true
				} else {
					elsewhere = true
				}
				continue
			}
			if isDir(resolve(root, filepath.Join(dir, e.Name(), "source"))) && (version == "" || vercmp.Compare(e.Name(), version) > 0) {
				version = e.Name()
			}
		}
		if here || version == "" {
			continue
		}
		conf, _ := os.ReadFile(filepath.Join(resolve(root, filepath.Join(dir, version, "source")), "dkms.conf"))
		if !elsewhere && (!autoinstall.Match(conf) || exclusive.Match(conf)) {
			continue
		}
		out = append(out, explain(root, abi, n.Name(), version))
	}
	return out
}

func explain(root, abi, name, version string) Missing {
	m := Missing{Name: name, Version: version, Reason: ReasonOther}
	log := filepath.Join(tree, name, version, "build", "make.log")
	why := "DKMS did not build it, and it may not support this kernel"
	build := resolve(root, filepath.Join(root, "lib", "modules", abi, "build"))
	switch {
	case !isDir(filepath.Join(build, "include")): // the test of DKMS's own hook
		m.Reason = ReasonHeaders
		why = "the headers of this kernel are not installed (linux-headers-" + abi + ")"
	case strings.Contains(firstLine(filepath.Join(root, log)), " for kernel "+abi+" ("):
		m.Reason = ReasonBuild
		why = "it does not build, see /" + filepath.ToSlash(log)
	}
	m.Detail = fmt.Sprintf("driver %s %s is missing for kernel %s: %s", name, version, abi, why)
	return m
}

// resolve follows the symbolic link at path as the system under root does. A path that
// is no link is returned as it is, one that does not exist is "".
func resolve(root, path string) string {
	fi, err := os.Lstat(path)
	if err != nil {
		return ""
	}
	if fi.Mode()&os.ModeSymlink == 0 {
		return path
	}
	target, err := os.Readlink(path)
	if err != nil {
		return ""
	}
	if strings.HasPrefix(target, "/") {
		return filepath.Join(root, target)
	}
	// ".." goes up from the real directory: /lib is a link to usr/lib.
	dir, err := filepath.EvalSymlinks(filepath.Dir(path))
	if err != nil {
		return ""
	}
	return filepath.Join(dir, target)
}

func isDir(path string) bool {
	if path == "" {
		return false
	}
	fi, err := os.Stat(path)
	return err == nil && fi.IsDir()
}

func firstLine(path string) string {
	f, err := os.Open(path)
	if err != nil {
		return ""
	}
	defer f.Close()
	line, _ := bufio.NewReader(f).ReadString('\n')
	return line
}
