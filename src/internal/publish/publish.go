// SPDX-License-Identifier: GPL-2.0-or-later

package publish

import (
	"bytes"
	"context"
	"crypto/sha256"
	"debug/pe"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/zcomputerwiz/vintner-boot/src/internal/bls"
	"github.com/zcomputerwiz/vintner-boot/src/internal/bootstorage"
	"github.com/zcomputerwiz/vintner-boot/src/internal/efivar"
	"github.com/zcomputerwiz/vintner-boot/src/internal/grubenv"
	"github.com/zcomputerwiz/vintner-boot/src/internal/kcmdline"
	"github.com/zcomputerwiz/vintner-boot/src/internal/manifest"
	"github.com/zcomputerwiz/vintner-boot/src/internal/product"
	"github.com/zcomputerwiz/vintner-boot/src/internal/secureboot"
	"github.com/zcomputerwiz/vintner-boot/src/internal/state"
	"github.com/zcomputerwiz/vintner-boot/src/internal/testpoint"
	"github.com/zcomputerwiz/vintner-boot/src/internal/uki"
	"github.com/zcomputerwiz/vintner-boot/src/internal/variants"
)

type PackageQuery interface {
	PackageAndVersion(vmlinuzPath string) (pkg string, ver string, err error)
}

type UKIRequest struct {
	LinuxPath      string
	InitrdPath     string
	StubPath       string
	OSReleasePath  string
	Cmdline        string
	Uname          string
	OutputPath     string
	SecureBootKey  string
	SecureBootCert string
	// Profiles are joined into the UKI as profiles 1, 2, ... (ADR-0004); a
	// builder that is given any must implement ProfileBuilder.
	Profiles []UKIProfile
}

type UKIBuilder interface {
	Build(ctx context.Context, req UKIRequest) error
}

type DiskSpaceChecker interface {
	FreeBytes(path string) (uint64, error)
}

type Clock interface {
	Now() time.Time
}

type RealPackageQuery struct{}

// kernelOwnerPaths lists the paths to ask dpkg about for the kernel at vmlinuzPath: the path
// itself, then /usr/lib/modules/<abi>/vmlinuz. Debian 13 ships /boot/vmlinuz-<abi> in the kernel
// package; Debian testing ships the image under /usr/lib/modules and makes the /boot copy when
// the package is installed, so dpkg does not own the /boot path.
func kernelOwnerPaths(vmlinuzPath string) []string {
	paths := []string{vmlinuzPath}
	if abi, ok := strings.CutPrefix(filepath.Base(vmlinuzPath), "vmlinuz-"); ok && abi != "" {
		paths = append(paths, filepath.Join("/usr/lib/modules", abi, "vmlinuz"))
	}
	return paths
}

func (RealPackageQuery) PackageAndVersion(vmlinuzPath string) (string, string, error) {
	var out []byte
	var firstErr error
	for _, p := range kernelOwnerPaths(vmlinuzPath) {
		o, err := exec.Command("dpkg-query", "-S", p).Output()
		if err == nil {
			out, firstErr = o, nil
			break
		}
		if firstErr == nil {
			firstErr = fmt.Errorf("dpkg-query -S %s: %w", p, err)
		}
	}
	if firstErr != nil {
		return "", "", firstErr
	}

	line := strings.TrimSpace(string(out))
	colonIdx := strings.Index(line, ":")
	if colonIdx == -1 {
		return "", "", fmt.Errorf("unexpected dpkg-query -S output: %s", line)
	}
	pkg := strings.TrimSpace(line[:colonIdx])
	if archIdx := strings.Index(pkg, ":"); archIdx != -1 {
		pkg = pkg[:archIdx]
	}

	verOut, err := exec.Command("dpkg-query", "-W", "-f=${Version}", pkg).Output()
	if err != nil {
		return "", "", fmt.Errorf("dpkg-query -W -f=${Version} %s: %w", pkg, err)
	}
	ver := strings.TrimSpace(string(verOut))
	if ver == "" {
		return "", "", fmt.Errorf("empty version for package %s", pkg)
	}
	return pkg, ver, nil
}

type RealUKIBuilder struct{}

func (RealUKIBuilder) Build(ctx context.Context, req UKIRequest) error {
	ukifyPath, err := findUkify()
	if err != nil {
		return err
	}

	if _, err := os.Stat(req.StubPath); err != nil {
		return fmt.Errorf("stub not found: %s", req.StubPath)
	}

	args := []string{"build",
		"--linux=" + req.LinuxPath,
		"--initrd=" + req.InitrdPath,
		"--stub=" + req.StubPath,
		"--os-release=@" + req.OSReleasePath,
		"--cmdline=" + req.Cmdline,
		"--output=" + req.OutputPath,
	}
	// The recovery image has no kernel ABI to name: ukify reads it from the kernel.
	if req.Uname != "" {
		args = append(args, "--uname="+req.Uname)
	}
	if len(req.Profiles) > 0 {
		dir, err := os.MkdirTemp(filepath.Dir(req.OutputPath), "profiles-")
		if err != nil {
			return err
		}
		defer os.RemoveAll(dir)
		files, err := buildProfiles(ctx, ukifyPath, dir, req.Profiles)
		if err != nil {
			return err
		}
		for _, f := range files {
			args = append(args, "--join-profile="+f)
		}
	}
	if req.SecureBootKey != "" && req.SecureBootCert != "" {
		args = append(args,
			"--secureboot-private-key="+req.SecureBootKey,
			"--secureboot-certificate="+req.SecureBootCert,
			"--signtool=sbsign",
		)
	}
	cmd := exec.CommandContext(ctx, ukifyPath, args...)
	var errBuf bytes.Buffer
	cmd.Stderr = &errBuf
	if err := cmd.Run(); err != nil {
		return fmt.Errorf("ukify build failed: %w: %s", err, errBuf.String())
	}
	return nil
}

type RealDiskSpaceChecker struct{}

func (RealDiskSpaceChecker) FreeBytes(path string) (uint64, error) {
	return statfsFreeBytes(path)
}

type RealClock struct{}

func (RealClock) Now() time.Time {
	return time.Now().UTC()
}

type Options struct {
	KernelABI string
	// Hook names the hook that runs this publish (HookKernel, HookInitramfs,
	// HookModules): it is made only when it does not change which kernel flavour
	// boots, see hookSkips. "" is somebody's own publish, which makes KernelABI the
	// kernel that boots by default.
	Hook string
	// Upgrade is for HookKernel: the package replaces an earlier version of itself.
	Upgrade        bool
	BootStorageDir string
	StateDir       string
	RootDir        string
	LockFile       string
	CmdlineFile    string
	CmdlineContent string
	// VariantsDir holds the product's variant declarations (WO-0010 4.3);
	// default <RootDir>/etc/vintner/variants.d.
	VariantsDir string
	// ProductFile is the product's declaration of itself (WO-0010 4.9); default
	// <RootDir>/etc/vintner/product.conf.
	ProductFile string
	// KernelCmdlineFile holds the product's kernel command-line options (WO-0010
	// 4.2); default <RootDir>/etc/kernel/cmdline.
	KernelCmdlineFile string
	// Layout is the UEFI layout: LayoutProfiles (ADR-0004: one multi-profile UKI,
	// Type #1 entries), LayoutSeparate (one UKI per variant), or "" for what
	// LayoutFile says and else LayoutProfiles. LayoutProfiles falls back to
	// LayoutSeparate with a message when ukify is older than systemd 257.
	Layout string
	// InitialCmdline is the command line of the first image. It is used only when
	// the manifest has no image yet (vintner install); otherwise the newest
	// image's command line is carried forward.
	InitialCmdline string
	// EfivarsDir is where LoaderEntrySelected names the running UEFI image;
	// default efivar.DefaultDir.
	EfivarsDir       string
	SecureBootDir    string
	Verifier         secureboot.Verifier
	PackageQuery     PackageQuery
	UKIBuilder       UKIBuilder
	DiskSpaceChecker DiskSpaceChecker
	Clock            Clock
	Stdout           io.Writer
	Stderr           io.Writer

	// Test hooks to simulate crashes
	StopAfterStep9  bool
	StopAfterStep10 bool
}

type Result struct {
	Unchanged  bool
	Generation int
}

func copyFile(src, dst string) error {
	in, err := os.Open(src)
	if err != nil {
		return err
	}
	defer in.Close()

	out, err := os.OpenFile(dst, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0644)
	if err != nil {
		return err
	}
	defer out.Close()

	if _, err := io.Copy(out, in); err != nil {
		return err
	}
	return out.Sync()
}

func readSection(sec *pe.Section) ([]byte, error) {
	data, err := sec.Data()
	if err != nil {
		return nil, err
	}
	// SizeOfRawData is file-aligned; VirtualSize is the content's length.
	if sec.VirtualSize > 0 && sec.VirtualSize < uint32(len(data)) {
		data = data[:sec.VirtualSize]
	}
	return data, nil
}

func ukiSectionSHA256(ukiPath, sectionName string) (string, error) {
	f, err := pe.Open(ukiPath)
	if err != nil {
		return "", err
	}
	defer f.Close()

	for _, sec := range f.Sections {
		if sec.Name == sectionName {
			data, err := readSection(sec)
			if err != nil {
				return "", err
			}
			h := sha256.Sum256(data)
			return hex.EncodeToString(h[:]), nil
		}
	}
	return "", fmt.Errorf("section %s not found in %s", sectionName, ukiPath)
}

func ukiInitrdSHA256(ukiPath string) (string, error) {
	return ukiSectionSHA256(ukiPath, ".initrd")
}

// OSReleaseQuote returns s as an os-release(5) double-quoted value: only quote,
// backslash, dollar and backtick are escaped, and other characters, UTF-8
// included, stay as they are. Go's %q writes non-ASCII runes as backslash-u
// escapes, which os-release parsers do not decode, and a variant's title is the
// product's text.
func OSReleaseQuote(s string) string {
	var b strings.Builder
	b.WriteByte('"')
	for _, r := range s {
		switch r {
		case '"', '\\', '$', '`':
			b.WriteByte('\\')
		}
		b.WriteRune(r)
	}
	b.WriteByte('"')
	return b.String()
}

// RecoveryOSRelease is the .osrel of a recovery UKI. systemd-boot shows the title
// and sorts by IMAGE_ID, so slot A comes before slot B whatever their versions.
func RecoveryOSRelease(slot, version, title string) string {
	return fmt.Sprintf("ID=debian\nIMAGE_ID=vintner-recovery-%s\nIMAGE_VERSION=%s\nPRETTY_NAME=%s\n", slot, version, OSReleaseQuote(title))
}

// MenuTitle is the text of an ordinary entry in both loaders: the product's
// name and the day the generation was published, "WineExplorer (2026-11-07)",
// so a person picks a generation by date (WO-0010 4.1). The kernel ABI is not
// in it: the manifest records it and the UKI carries it in .uname. An
// os-release without PRETTY_NAME gives the date alone.
func MenuTitle(pretty, date string) string {
	if pretty == "" {
		return date
	}
	return pretty + " (" + date + ")"
}

// VariantMenuTitle is the text of a variant's entry: its generation's title,
// then the product's title for the variant.
func VariantMenuTitle(generationTitle, variantTitle string) string {
	return generationTitle + ": " + variantTitle
}

// osReleasePretty returns the unquoted PRETTY_NAME of an os-release file, or "".
func osReleasePretty(path string) string {
	data, err := os.ReadFile(path)
	if err != nil {
		return ""
	}
	for _, l := range strings.Split(string(data), "\n") {
		v, ok := strings.CutPrefix(strings.TrimSpace(l), "PRETTY_NAME=")
		if !ok {
			continue
		}
		if u, err := strconv.Unquote(v); err == nil {
			return u
		}
		return strings.Trim(v, `"'`)
	}
	return ""
}

// generateOSRelease writes the .osrel of a UKI. For a variant (id not empty) the
// name carries its title, and IMAGE_VERSION is "<gen>~<id>": systemd-boot sorts
// versions newest first and "~" sorts before the end of the string, so the
// variant comes directly after its generation's ordinary entry and before any
// older generation (WO-0010 4.3).
func generateOSRelease(origPath, outPath, name string, gen int, date, id, title string) error {
	data, err := os.ReadFile(origPath)
	if err != nil {
		return err
	}

	var lines []string
	origPretty := ""
	for _, l := range strings.Split(string(data), "\n") {
		trimmed := strings.TrimSpace(l)
		if strings.HasPrefix(trimmed, "PRETTY_NAME=") {
			val := strings.TrimPrefix(trimmed, "PRETTY_NAME=")
			if unquoted, err := strconv.Unquote(val); err == nil {
				origPretty = unquoted
			} else {
				origPretty = strings.Trim(val, `"'`)
			}
			continue
		}
		if strings.HasPrefix(trimmed, "IMAGE_ID=") || strings.HasPrefix(trimmed, "IMAGE_VERSION=") {
			continue
		}
		if l != "" {
			lines = append(lines, l)
		}
	}

	if name != "" {
		origPretty = name // the product's name (product.conf) replaces the installed one
	}
	newPretty := MenuTitle(origPretty, date)
	version := strconv.Itoa(gen)
	if id != "" {
		newPretty = VariantMenuTitle(newPretty, title)
		version += "~" + id
	}

	lines = append(lines,
		"PRETTY_NAME="+OSReleaseQuote(newPretty),
		"IMAGE_ID=vintner-os",
		"IMAGE_VERSION="+version,
	)

	return os.WriteFile(outPath, []byte(strings.Join(lines, "\n")+"\n"), 0644)
}

// ValidateImageCmdline checks that an image command line names the manifest's
// root and carries exactly one vintner.bootstorage=PARTUUID=<boot storage
// partuuid>. The publisher applies it to every command line it carries forward.
func ValidateImageCmdline(cmdline string, m *manifest.Manifest) error {
	hasRoot := false
	bsCount := 0
	for _, f := range strings.Fields(cmdline) {
		if f == "root=UUID="+m.Root.UUID || f == "root=PARTUUID="+m.Root.PartUUID ||
			strings.EqualFold(f, "root=UUID="+m.Root.UUID) || strings.EqualFold(f, "root=PARTUUID="+m.Root.PartUUID) {
			hasRoot = true
		}
		if strings.HasPrefix(f, "vintner.bootstorage=") {
			bsCount++
			if f != "vintner.bootstorage=PARTUUID="+m.BootStorage.PartUUID &&
				!strings.EqualFold(f, "vintner.bootstorage=PARTUUID="+m.BootStorage.PartUUID) {
				return fmt.Errorf("invalid vintner.bootstorage in cmdline: %s", f)
			}
		}
	}
	if !hasRoot {
		return fmt.Errorf("cmdline lacks root=UUID=%s or root=PARTUUID=%s", m.Root.UUID, m.Root.PartUUID)
	}
	if bsCount != 1 {
		return fmt.Errorf("cmdline must contain exactly one vintner.bootstorage=PARTUUID=%s (found %d)", m.BootStorage.PartUUID, bsCount)
	}
	return nil
}

// SlotCfg is the content of a slot's slot.cfg: the ordinary command line, the
// title the menu shows for the slot (WO-0010 4.1; empty writes none) and, for
// each variant, its id, menu title and command line (4.3). grub.cfg sources it
// to boot the slot and to list its variants in the menu. A variant's menu title
// is its slot's title, a colon and the product's title, as on UEFI.
func SlotCfg(cmdline, title string, vs []variants.Variant) string {
	var b strings.Builder
	b.WriteString("set vintner_cmdline=" + grubQuote(cmdline) + "\n")
	if title != "" {
		b.WriteString("set vintner_title=" + grubQuote(title) + "\n")
	}
	if len(vs) == 0 {
		return b.String()
	}
	ids := make([]string, 0, len(vs))
	for _, v := range vs {
		ids = append(ids, v.ID)
	}
	b.WriteString("set vintner_variants=" + grubQuote(strings.Join(ids, " ")) + "\n")
	for _, v := range vs {
		vt := v.Title
		if title != "" {
			vt = VariantMenuTitle(title, v.Title)
		}
		b.WriteString("set vintner_vtitle_" + v.ID + "=" + grubQuote(vt) + "\n")
		b.WriteString("set vintner_vcmdline_" + v.ID + "=" + grubQuote(v.Cmdline(cmdline)) + "\n")
	}
	return b.String()
}

// grubQuote returns s as a GRUB script double-quoted word. Inside double
// quotes GRUB expands "$" and treats a backslash as an escape only before
// "$", `"`, `\` or a newline; every other byte is literal. Go's %q is not this
// syntax: it leaves "$" to be expanded and writes escapes such as é that
// GRUB passes through unchanged.
func grubQuote(s string) string {
	var b strings.Builder
	b.WriteByte('"')
	for i := 0; i < len(s); i++ {
		switch c := s[i]; c {
		case '$', '"', '\\':
			b.WriteByte('\\')
			b.WriteByte(c)
		default:
			b.WriteByte(c)
		}
	}
	b.WriteByte('"')
	return b.String()
}

// builtVariant is a variant's UKI, built and not yet staged.
type builtVariant struct {
	v       variants.Variant
	cmdline string
	path    string
	sha     string
	size    int
}

// sameVariants reports whether the recorded variants are the declared ones
// (id, title and command line); the files are checked by FilesVerify.
func sameVariants(have, want []manifest.Variant) bool {
	if len(have) != len(want) {
		return false
	}
	for i := range have {
		if have[i].ID != want[i].ID || have[i].Title != want[i].Title || have[i].Cmdline != want[i].Cmdline {
			return false
		}
	}
	return true
}

// variantUKISlack is what a variant UKI may exceed the ordinary one by: its
// longer command line and .osrel.
const variantUKISlack = 4096

// variantsDidNotFit reports whether img was published without the declared
// variants because they did not fit (Publish says so and skips them): the
// space left now, after the ordinary image, is less than the variants need. It
// is then not a change that they are missing, or every publish would make a
// new generation.
func variantsDidNotFit(img *manifest.Image, want []manifest.Variant, d DiskSpaceChecker, bootStorageDir string) bool {
	if len(img.Variants) != 0 || len(want) == 0 || img.UEFI == nil {
		return false
	}
	free, err := d.FreeBytes(bootStorageDir)
	return err == nil && uint64(len(want))*uint64(img.UEFI.Size+variantUKISlack) > free
}

func Publish(ctx context.Context, opts Options) (*Result, error) {
	abi := opts.KernelABI
	if abi == "" {
		return nil, errors.New("kernel ABI (--kernel) is required")
	}

	stdout := opts.Stdout
	if stdout == nil {
		stdout = os.Stdout
	}
	stderr := opts.Stderr
	if stderr == nil {
		stderr = os.Stderr
	}

	pkgQuery := opts.PackageQuery
	if pkgQuery == nil {
		pkgQuery = RealPackageQuery{}
	}
	ukiBuilder := opts.UKIBuilder
	if ukiBuilder == nil {
		ukiBuilder = RealUKIBuilder{}
	}
	verifier := opts.Verifier
	if verifier == nil {
		verifier = secureboot.SbverifyVerifier{}
	}
	diskChecker := opts.DiskSpaceChecker
	if diskChecker == nil {
		diskChecker = RealDiskSpaceChecker{}
	}
	clk := opts.Clock
	if clk == nil {
		clk = RealClock{}
	}
	pubTime := clk.Now()
	// The day shown in the menu is the day of this publish, in UTC, and is also
	// the day in the manifest's created field.
	menuDate := pubTime.UTC().Format("2006-01-02")

	rootDir := opts.RootDir
	if rootDir == "" {
		rootDir = "/"
	}

	// 1. Not a vintner system, or nothing to publish yet.
	var bootCmdline string
	if opts.CmdlineContent != "" {
		bootCmdline = opts.CmdlineContent
	} else {
		cmdlinePath := opts.CmdlineFile
		if cmdlinePath == "" {
			cmdlinePath = "/proc/cmdline"
		}
		data, err := os.ReadFile(cmdlinePath)
		if err != nil {
			if os.IsNotExist(err) {
				fmt.Fprintln(stdout, "vintner publish: not a vintner system (cannot read cmdline)")
				return &Result{Unchanged: true}, nil
			}
			return nil, fmt.Errorf("read cmdline: %w", err)
		}
		bootCmdline = string(data)
	}

	if !strings.Contains(bootCmdline, "vintner.bootstorage=") {
		fmt.Fprintln(stdout, "vintner publish: not a vintner system (no vintner.bootstorage=)")
		return &Result{Unchanged: true}, nil
	}
	// From a recovery image somebody repairs the installed system in a chroot, and the
	// hooks of its packages run there. Recovery can be older than that system and does
	// not know whether the result starts, so it makes no generation: the installed
	// system does, after its next good boot (docs/update-boots.md).
	for _, f := range strings.Fields(bootCmdline) {
		if strings.HasPrefix(f, "vintner.recovery=") {
			fmt.Fprintf(stdout, "vintner publish: this is the recovery image: nothing is published. After the next good start of the system run: vintner publish --kernel %s\n", abi)
			return &Result{Unchanged: true}, nil
		}
	}
	running := runningGeneration(bootCmdline, opts.EfivarsDir)

	initrdPath := filepath.Join(rootDir, "boot", "initrd.img-"+abi)
	if _, err := os.Stat(initrdPath); err != nil {
		if os.IsNotExist(err) {
			fmt.Fprintln(stdout, "vintner publish: initramfs does not exist yet for "+abi)
			return &Result{Unchanged: true}, nil
		}
		return nil, fmt.Errorf("stat initramfs: %w", err)
	}

	vmlinuzPath := filepath.Join(rootDir, "boot", "vmlinuz-"+abi)
	if _, err := os.Stat(vmlinuzPath); err != nil {
		return nil, fmt.Errorf("vmlinuz does not exist: %s", vmlinuzPath)
	}

	// 2. Lock.
	lockPath := opts.LockFile
	if lockPath == "" {
		lockPath = DefaultLockPath(opts.BootStorageDir)
	}
	lock, err := AcquireLock(lockPath)
	if err != nil {
		return nil, fmt.Errorf("acquire lock %s: %w", lockPath, err)
	}
	defer lock.Close()

	// 3. Boot storage and manifest.
	bootStorageDir := opts.BootStorageDir
	var unmount func() error
	if bootStorageDir == "" {
		dev, err := bootstorage.Device(bootCmdline)
		if err != nil {
			return nil, fmt.Errorf("resolve boot storage device: %w", err)
		}
		unmount, err = bootstorage.Mount(dev, true)
		if err != nil {
			return nil, fmt.Errorf("mount boot storage: %w", err)
		}
		bootStorageDir = bootstorage.MountPoint
		defer func() {
			if unmount != nil {
				_ = unmount()
			}
		}()
	}

	stateDir := opts.StateDir
	if stateDir == "" {
		stateDir = filepath.Join(bootStorageDir, "vintner", "state")
	}

	m, err := manifest.Load(stateDir)
	if err != nil {
		return nil, fmt.Errorf("failed to load manifest: %w", err)
	}

	// Verify boot_storage.partuuid matches vintner.bootstorage=
	cmdFields := strings.Fields(bootCmdline)
	var bsPartUUID string
	for _, f := range cmdFields {
		if strings.HasPrefix(f, "vintner.bootstorage=PARTUUID=") {
			bsPartUUID = strings.TrimPrefix(f, "vintner.bootstorage=PARTUUID=")
			break
		}
	}
	if bsPartUUID == "" || !strings.EqualFold(m.BootStorage.PartUUID, bsPartUUID) {
		return nil, fmt.Errorf("boot storage partuuid mismatch: manifest=%s, cmdline=%s", m.BootStorage.PartUUID, bsPartUUID)
	}

	if m.SecureBootTier != "none" && !manifest.SignedTier(m.SecureBootTier) {
		return nil, fmt.Errorf("unsupported secure boot tier %q (only \"none\", \"A\" and \"B\" supported)", m.SecureBootTier)
	}

	// 4. Reconcile.
	v, err := state.Scan(bootStorageDir)
	if err != nil {
		return nil, fmt.Errorf("scan boot storage: %w", err)
	}

	actions, reports := state.Reconcile(m, v)
	for _, r := range reports {
		fmt.Fprintln(stderr, "REPORT:", r)
	}
	for _, a := range actions {
		fmt.Fprintf(stdout, "ACTION: %s\n", a)
		if err := state.Apply(bootStorageDir, a); err != nil {
			return nil, fmt.Errorf("reconcile action %s: %w", a.Type, err)
		}
	}
	if len(actions) > 0 || len(reports) > 0 {
		if err := m.Validate(); err != nil {
			return nil, fmt.Errorf("manifest after reconcile: %w", err)
		}
		if err := manifest.Save(stateDir, m); err != nil {
			return nil, fmt.Errorf("save manifest after reconcile: %w", err)
		}
	}

	if opts.Hook != "" {
		if why := hookSkips(opts.Hook, abi, opts.Upgrade, m, rootDir); why != "" {
			fmt.Fprintf(stderr, "vintner: not publishing for kernel %s: %s. To start it: vintner publish --kernel %s\n", abi, why, abi)
			return &Result{Unchanged: true}, nil
		}
	}

	// 5. Inputs.
	// Command line from newest GOOD image, or newest image if none is GOOD
	var baseCmdline string
	newestGoodGen := -1
	newestAnyGen := -1

	for _, img := range m.Images {
		if img.Generation > newestAnyGen {
			newestAnyGen = img.Generation
			if newestGoodGen == -1 {
				baseCmdline = img.Cmdline
			}
		}
		if img.State == "GOOD" && img.Generation > newestGoodGen {
			newestGoodGen = img.Generation
			baseCmdline = img.Cmdline
		}
	}
	if baseCmdline == "" && len(m.Images) == 0 {
		baseCmdline = opts.InitialCmdline
	}
	if baseCmdline == "" {
		return nil, errors.New("no image command line found in manifest")
	}

	// The product's options (WO-0010 4.2, D-B): when /etc/kernel/cmdline exists, the
	// new image's line is the earlier line's root and boot storage with those options,
	// and nothing else is carried over. Without the file the earlier line is carried
	// forward as it always was. A bad file refuses the publish: the images already
	// published stay bootable.
	kcmdlineFile := opts.KernelCmdlineFile
	if kcmdlineFile == "" {
		kcmdlineFile = filepath.Join(rootDir, kcmdline.DefaultFile)
	}
	if extra, found, err := kcmdline.Load(kcmdlineFile); err != nil {
		return nil, fmt.Errorf("kernel command line: %w", err)
	} else if found {
		if baseCmdline, err = kcmdline.Rebuild(baseCmdline, extra); err != nil {
			return nil, fmt.Errorf("kernel command line: %w", err)
		}
	}

	if err := ValidateImageCmdline(baseCmdline, m); err != nil {
		return nil, err
	}

	// The product's variants (WO-0010 4.3). A declaration that does not validate
	// refuses the publish: the images already published stay bootable, and a
	// quiet drop would hide the product's mistake.
	variantsDir := opts.VariantsDir
	if variantsDir == "" {
		variantsDir = filepath.Join(rootDir, "etc", "vintner", "variants.d")
	}
	declared, err := variants.Load(variantsDir)
	if err != nil {
		return nil, fmt.Errorf("variants: %w", err)
	}
	// The product's name for the menu (WO-0010 4.9): product.conf's, else the
	// installed PRETTY_NAME. A bad file refuses the publish, like a bad variant.
	productFile := opts.ProductFile
	if productFile == "" {
		productFile = filepath.Join(rootDir, "etc", "vintner", "product.conf")
	}
	prod, err := product.Load(productFile)
	if err != nil {
		return nil, fmt.Errorf("product: %w", err)
	}
	menuName := prod.Name
	if menuName == "" {
		menuName = osReleasePretty(filepath.Join(rootDir, "etc", "os-release"))
	}
	wantVariants := make([]manifest.Variant, 0, len(declared))
	for _, dv := range declared {
		wantVariants = append(wantVariants, manifest.Variant{ID: dv.ID, Title: dv.Title, Cmdline: dv.Cmdline(baseCmdline)})
	}

	pkgName, pkgVer, err := pkgQuery.PackageAndVersion(vmlinuzPath)
	if err != nil {
		return nil, fmt.Errorf("package lookup for %s: %w", vmlinuzPath, err)
	}

	modTree, err := ComputeModuleTree(rootDir, abi)
	if err != nil {
		return nil, fmt.Errorf("compute module tree: %w", err)
	}

	// 6. Unchanged input.
	var newestSameABI *manifest.Image
	for i := range m.Images {
		img := &m.Images[i]
		if img.Kernel.ABI == abi {
			if newestSameABI == nil || img.Generation > newestSameABI.Generation {
				newestSameABI = img
			}
		}
	}

	// The record alone is not enough: its files must be on boot storage and
	// verify, or an image with missing or damaged files (or a STAGED record that
	// reconciliation could not finish) would be called unchanged forever. The
	// view predates the reconcile actions, which touch only staging and grubenv.
	isBIOS := (m.Firmware == "bios" || m.Firmware == "both")
	isUEFI := (m.Firmware == "uefi" || m.Firmware == "both")
	layout, layoutChosen, err := chooseLayout(opts.Layout, rootDir)
	if err != nil {
		return nil, err
	}
	profilesLayout := false
	if isUEFI && layout == LayoutProfiles {
		if pb, ok := ukiBuilder.(ProfileBuilder); !ok {
			fmt.Fprintln(stderr, "vintner publish: layout profiles needs a UKI builder with profile support: publishing one UKI per variant")
		} else if err := pb.SupportsProfiles(ctx); err != nil {
			fmt.Fprintf(stderr, "vintner publish: layout profiles is not available (%v): publishing one UKI per variant\n", err)
		} else {
			profilesLayout = true
		}
	}
	wantLayout := ""
	if profilesLayout {
		wantLayout = LayoutProfiles
	}
	// A layout nobody chose is no reason to publish: a machine whose images are in
	// the other layout moves to the default with its next real change.
	sameLayout := func(img *manifest.Image) bool { return !isUEFI || !layoutChosen || img.Layout == wantLayout }
	// Somebody's own publish of a kernel that another one hides in the boot order is a
	// wish to start it, and only a new generation boots first.
	hidden := false
	if def := defaultImage(m); opts.Hook == "" && def != nil && newestSameABI != nil && def.Generation > newestSameABI.Generation {
		hidden = true
		fmt.Fprintf(stdout, "vintner publish: kernel %s boots by default now: publishing a new generation for %s\n", def.Kernel.ABI, abi)
	}
	if newestSameABI != nil && !hidden && (newestSameABI.State == "TRYING" || newestSameABI.State == "GOOD") &&
		v.FilesVerify(*newestSameABI, isUEFI, isBIOS) {
		currentKernelSHA, err := fileSHA256(vmlinuzPath)
		var expectedKernelSHA string
		if newestSameABI.ModuleTree != nil {
			expectedKernelSHA = newestSameABI.ModuleTree.KernelSHA256
		} else if newestSameABI.BIOS != nil {
			expectedKernelSHA = newestSameABI.BIOS.Files.Vmlinuz
		} else {
			if ukiPath, err := imageUKIFile(bootStorageDir, newestSameABI); err == nil {
				if peSHA, err := ukiSectionSHA256(ukiPath, ".linux"); err == nil {
					expectedKernelSHA = peSHA
				}
			}
		}

		if err == nil && expectedKernelSHA != "" && expectedKernelSHA == currentKernelSHA && newestSameABI.Cmdline == baseCmdline && sameLayout(newestSameABI) &&
			(sameVariants(newestSameABI.Variants, wantVariants) || variantsDidNotFit(newestSameABI, wantVariants, diskChecker, bootStorageDir)) {
			currentInitrdSHA, err := fileSHA256(initrdPath)
			if err == nil {
				initrdMatch := false
				if newestSameABI.BIOS != nil {
					initrdMatch = (newestSameABI.BIOS.Files.InitrdImg == currentInitrdSHA)
				} else {
					if ukiPath, err := imageUKIFile(bootStorageDir, newestSameABI); err == nil {
						if peSHA, err := ukiInitrdSHA256(ukiPath); err == nil {
							initrdMatch = (peSHA == currentInitrdSHA)
						}
					}
				}
				if initrdMatch {
					// The modules are on the root, not in the image: the same kernel and
					// initramfs run with whatever tree /lib/modules holds. A DKMS build,
					// rebuild or removal changes that tree, and the image's record then
					// no longer says what it runs with (WO-0010 5.3).
					diff := treeDifference(modTree, newestSameABI.ModuleTree)
					switch {
					case diff == "":
						fmt.Fprintln(stdout, "unchanged")
						// Jump to Step 12
						return finishPublish(stdout, stderr, m, stateDir, bootStorageDir, rootDir, newestSameABI.Generation, running, true)
					case newestSameABI.State == "TRYING" && newestSameABI.FirstGood == nil:
						// It has not booted good yet, so it is still the newest trial and
						// nothing falls back to it: record the tree it will run with
						// instead of publishing a trial of a trial for every DKMS call of
						// one package transaction.
						newestSameABI.ModuleTree = modTree
						newestSameABI.Stale = false
						if err := manifest.Save(stateDir, m); err != nil {
							return nil, fmt.Errorf("save manifest module tree: %w", err)
						}
						fmt.Fprintf(stdout, "vintner publish: module tree changed (%s); generation %d has not booted good yet, so its record now has the current tree\n", diff, newestSameABI.Generation)
						return finishPublish(stdout, stderr, m, stateDir, bootStorageDir, rootDir, newestSameABI.Generation, running, true)
					default:
						fmt.Fprintf(stdout, "vintner publish: module tree changed (%s) since generation %d was published: publishing a new generation\n", diff, newestSameABI.Generation)
					}
				}
			}
		}
	}

	// 7. Check that grubenv has room.
	g := m.NextGeneration
	grubenvPath := filepath.Join(bootStorageDir, "grub", "grubenv")

	if isBIOS {
		env, err := grubenv.Read(grubenvPath)
		if err != nil {
			return nil, fmt.Errorf("read grubenv: %w", err)
		}
		testEnv := env.Clone()
		testEnv.Set(fmt.Sprintf("VINTNER_T_%d", g), strings.Repeat("x", m.Tries))
		order, _ := testEnv.Get("VINTNER_ORDER")
		if order == "" {
			order = strconv.Itoa(g)
		} else {
			order = strconv.Itoa(g) + " " + order
		}
		testEnv.Set("VINTNER_ORDER", order)
		if testEnv.EncodedLen() > 512 {
			return nil, errors.New("grubenv would exceed 512 bytes in first sector")
		}
	}

	// 8. Build the image files under /var/tmp/.
	var sbKeyPath, sbCertPath string
	if manifest.SignedTier(m.SecureBootTier) {
		sbDir := opts.SecureBootDir
		if sbDir == "" {
			sbDir = "/etc/vintner/secureboot"
		}
		sbKeyPath = filepath.Join(sbDir, "key.pem")
		sbCertPath = filepath.Join(sbDir, "cert.pem")
		if err := secureboot.KeyMatchesCert(sbKeyPath, sbCertPath); err != nil {
			return nil, fmt.Errorf("secure boot key/cert verification failed: %w", err)
		}
		certFP, err := secureboot.CertSHA256(sbCertPath)
		if err != nil {
			return nil, fmt.Errorf("calculate certificate fingerprint: %w", err)
		}
		manifestFP := ""
		if m.Signing != nil {
			manifestFP = m.Signing.CertSHA256
		}
		if certFP != manifestFP {
			return nil, fmt.Errorf("certificate fingerprint %s does not match manifest %s", certFP, manifestFP)
		}
	}

	varTmpDir := filepath.Join(rootDir, "var", "tmp")
	_ = os.MkdirAll(varTmpDir, 0755)
	buildDir, err := os.MkdirTemp(varTmpDir, "vintner-publish-*")
	if err != nil {
		buildDir, err = os.MkdirTemp("", "vintner-publish-*")
		if err != nil {
			return nil, fmt.Errorf("create build temp dir: %w", err)
		}
	}
	defer os.RemoveAll(buildDir)

	// Snapshot the inputs: /boot can change under a running publish (update-initramfs
	// replaces the initramfs without our lock), and every format must carry the same bytes.
	srcVmlinuz := filepath.Join(buildDir, "vmlinuz")
	srcInitrd := filepath.Join(buildDir, "initrd.img")
	if err := copyFile(vmlinuzPath, srcVmlinuz); err != nil {
		return nil, fmt.Errorf("copy kernel to build dir: %w", err)
	}
	if err := copyFile(initrdPath, srcInitrd); err != nil {
		return nil, fmt.Errorf("copy initramfs to build dir: %w", err)
	}

	var ukiBuiltPath string
	var ukiSHA string
	var ukiSize int
	var builtVariants []builtVariant
	var ordinaryEntry profileEntry // layout "profiles": the counted entry, and one per variant
	var variantEntries []profileEntry

	if isUEFI {
		osReleaseOrig := filepath.Join(rootDir, "etc", "os-release")
		osReleaseTmp := filepath.Join(buildDir, "os-release")
		if err := generateOSRelease(osReleaseOrig, osReleaseTmp, prod.Name, g, menuDate, "", ""); err != nil {
			return nil, fmt.Errorf("generate os-release: %w", err)
		}

		stubPath := filepath.Join(rootDir, "usr", "lib", "systemd", "boot", "efi", "linuxx64.efi.stub")
		if _, err := os.Stat(stubPath); err != nil {
			return nil, fmt.Errorf("stub not found: %s", stubPath)
		}

		ukiBuiltPath = filepath.Join(buildDir, fmt.Sprintf("vintner-os-%d.efi", g))
		ordinaryReq := UKIRequest{
			LinuxPath:      srcVmlinuz,
			InitrdPath:     srcInitrd,
			StubPath:       stubPath,
			OSReleasePath:  osReleaseTmp,
			Cmdline:        baseCmdline,
			Uname:          abi,
			OutputPath:     ukiBuiltPath,
			SecureBootKey:  sbKeyPath,
			SecureBootCert: sbCertPath,
		}
		if profilesLayout {
			for _, dv := range declared {
				ordinaryReq.Profiles = append(ordinaryReq.Profiles, UKIProfile{ID: dv.ID, Title: dv.Title, Cmdline: dv.Cmdline(baseCmdline)})
			}
		}
		err = ukiBuilder.Build(ctx, ordinaryReq)
		if err != nil {
			return nil, fmt.Errorf("build UKI: %w", err)
		}

		fi, err := os.Stat(ukiBuiltPath)
		if err != nil {
			return nil, fmt.Errorf("stat built UKI: %w", err)
		}
		ukiSize = int(fi.Size())
		ukiSHA, err = fileSHA256(ukiBuiltPath)
		if err != nil {
			return nil, fmt.Errorf("hash built UKI: %w", err)
		}

		// The image budget counts the variants (§5). Decide before building them,
		// since each is a full UKI: when they do not fit, publish the ordinary image
		// without them and say so; never make room by dropping a GOOD image or
		// recovery.
		if len(declared) > 0 && !profilesLayout {
			ordinary := uint64(ukiSize)
			if isBIOS {
				for _, p := range []string{srcVmlinuz, srcInitrd} {
					if fi, err := os.Stat(p); err == nil {
						ordinary += uint64(fi.Size())
					}
				}
			}
			need := uint64(len(declared)) * uint64(ukiSize+variantUKISlack)
			if free, err := diskChecker.FreeBytes(bootStorageDir); err == nil && ordinary <= free && ordinary+need > free {
				fmt.Fprintf(stderr, "vintner publish: variants skipped: they need about %d bytes and %d are left after the image\n", need, free-ordinary)
				builtVariants, wantVariants, declared = nil, nil, nil
			}
		}

		// One more UKI per variant: the same kernel and initramfs, the variant's
		// command line, no boot counter.
		var variantBytes int
		variantUKIs := declared
		if profilesLayout {
			variantUKIs = nil // the variants are profiles of the one UKI
			title := MenuTitle(menuName, menuDate)
			ordinaryEntry = profileEntry{
				name: fmt.Sprintf("vintner-os-%d+%d-0.conf", g, m.Tries),
				text: entryConf(title, strconv.Itoa(g), profileEFIPath(g), ""),
			}
			for i, dv := range declared {
				variantEntries = append(variantEntries, profileEntry{
					name: bls.VariantStem(g, dv.ID) + ".conf",
					text: entryConf(VariantMenuTitle(title, dv.Title), fmt.Sprintf("%d~%s", g, dv.ID), profileEFIPath(g), fmt.Sprintf("@%d", i+1)),
				})
			}
		}
		for _, dv := range variantUKIs {
			vOsRelease := filepath.Join(buildDir, "os-release-"+dv.ID)
			if err := generateOSRelease(osReleaseOrig, vOsRelease, prod.Name, g, menuDate, dv.ID, dv.Title); err != nil {
				return nil, fmt.Errorf("generate os-release of variant %s: %w", dv.ID, err)
			}
			bv := builtVariant{v: dv, cmdline: dv.Cmdline(baseCmdline), path: filepath.Join(buildDir, bls.VariantStem(g, dv.ID)+".efi")}
			if err := ukiBuilder.Build(ctx, UKIRequest{
				LinuxPath:      srcVmlinuz,
				InitrdPath:     srcInitrd,
				StubPath:       stubPath,
				OSReleasePath:  vOsRelease,
				Cmdline:        bv.cmdline,
				Uname:          abi,
				OutputPath:     bv.path,
				SecureBootKey:  sbKeyPath,
				SecureBootCert: sbCertPath,
			}); err != nil {
				return nil, fmt.Errorf("build UKI of variant %s: %w", dv.ID, err)
			}
			vfi, err := os.Stat(bv.path)
			if err != nil {
				return nil, fmt.Errorf("stat built UKI of variant %s: %w", dv.ID, err)
			}
			bv.size = int(vfi.Size())
			if bv.sha, err = fileSHA256(bv.path); err != nil {
				return nil, fmt.Errorf("hash built UKI of variant %s: %w", dv.ID, err)
			}
			variantBytes += bv.size
			builtVariants = append(builtVariants, bv)
		}
	}

	var slotCfgBuiltPath string
	var vmlinuzSHA, initrdSHA, slotCfgSHA string
	var biosSize int64

	if isBIOS {
		slotCfgBuiltPath = filepath.Join(buildDir, "slot.cfg")
		slotCfgContent := SlotCfg(baseCmdline, MenuTitle(menuName, menuDate), declared)
		if err := os.WriteFile(slotCfgBuiltPath, []byte(slotCfgContent), 0644); err != nil {
			return nil, fmt.Errorf("write slot.cfg: %w", err)
		}

		vmlinuzSHA, err = fileSHA256(srcVmlinuz)
		if err != nil {
			return nil, fmt.Errorf("hash vmlinuz: %w", err)
		}
		initrdSHA, err = fileSHA256(srcInitrd)
		if err != nil {
			return nil, fmt.Errorf("hash initrd: %w", err)
		}
		slotCfgSHA, err = fileSHA256(slotCfgBuiltPath)
		if err != nil {
			return nil, fmt.Errorf("hash slot.cfg: %w", err)
		}

		fiV, _ := os.Stat(srcVmlinuz)
		fiI, _ := os.Stat(srcInitrd)
		fiS, _ := os.Stat(slotCfgBuiltPath)
		if fiV != nil {
			biosSize += fiV.Size()
		}
		if fiI != nil {
			biosSize += fiI.Size()
		}
		if fiS != nil {
			biosSize += fiS.Size()
		}
	}

	// Check room on boot storage
	var totalRequired uint64
	if isUEFI {
		totalRequired += uint64(ukiSize)
		for _, bv := range builtVariants {
			totalRequired += uint64(bv.size)
		}
	}
	if isBIOS {
		totalRequired += uint64(biosSize)
	}
	freeBytes, err := diskChecker.FreeBytes(bootStorageDir)
	if err == nil && totalRequired > freeBytes {
		// Garbage collection runs after the new generation is recorded, so a store
		// that holds Retain images plus the running one can never make room for
		// the next publish: the generation that would be removed anyway is still
		// there. Remove now what a collection would remove (the running generation
		// never goes), then check again. Never more than the later collection
		// removes, so a publish that still fails leaves what a collection leaves.
		_, gone, _ := state.Keep(m)
		for _, g := range neverStarted(m, bootStorageDir, abi, g, running) {
			if !slices.Contains(gone, g) {
				gone = append(gone, g)
			}
		}
		var early []int
		for _, g := range gone {
			if g != running {
				early = append(early, g)
			}
		}
		if len(early) > 0 {
			fmt.Fprintf(stderr, "vintner publish: boot storage is short of room: removing generation(s) %v, which garbage collection would remove after this publish\n", early)
			if err := removeGenerations(stdout, m, stateDir, bootStorageDir, early); err != nil {
				return nil, err
			}
			freeBytes, err = diskChecker.FreeBytes(bootStorageDir)
		}
	}
	if err == nil && totalRequired > freeBytes {
		return nil, fmt.Errorf("insufficient room on boot storage: required %d, free %d", totalRequired, freeBytes)
	}

	// 9. Record STAGED.
	nowRFC := pubTime.Format(time.RFC3339)
	newImg := manifest.Image{
		Generation: g,
		State:      "STAGED",
		Stale:      false,
		Kernel: manifest.Kernel{
			ABI:     abi,
			Package: &pkgName,
			Version: &pkgVer,
		},
		ModuleTree: modTree,
		Cmdline:    baseCmdline,
		Created:    nowRFC,
		FirstGood:  nil,
		LastGood:   nil,
	}
	if isUEFI {
		newImg.UEFI = &manifest.UEFIFile{
			Entry:  fmt.Sprintf("vintner-os-%d", g),
			SHA256: ukiSHA,
			Size:   ukiSize,
			Signed: manifest.SignedTier(m.SecureBootTier),
		}
		if profilesLayout {
			newImg.Layout = LayoutProfiles
			newImg.UEFI.ConfSHA256 = textSHA256(ordinaryEntry.text)
		}
	}
	for i, wv := range wantVariants {
		rec := wv
		if profilesLayout {
			rec.Profile = i + 1
			rec.ConfSHA256 = textSHA256(variantEntries[i].text)
		} else if isUEFI {
			for _, bv := range builtVariants {
				if bv.v.ID == wv.ID {
					rec.UEFI = &manifest.UEFIFile{Entry: bls.VariantStem(g, wv.ID), SHA256: bv.sha, Size: bv.size, Signed: manifest.SignedTier(m.SecureBootTier)}
				}
			}
		}
		newImg.Variants = append(newImg.Variants, rec)
	}
	if isBIOS {
		newImg.BIOS = &manifest.BIOSFiles{
			Dir: fmt.Sprintf("/vintner/bios/os-%d", g),
			Files: manifest.BIOSFilesMap{
				Vmlinuz:   vmlinuzSHA,
				InitrdImg: initrdSHA,
				SlotCfg:   slotCfgSHA,
			},
		}
	}

	m.Images = append(m.Images, newImg)
	m.NextGeneration = g + 1

	if err := m.Validate(); err != nil {
		return nil, fmt.Errorf("manifest validate: %w", err)
	}
	if err := manifest.Save(stateDir, m); err != nil {
		return nil, fmt.Errorf("manifest save staged: %w", err)
	}
	testpoint.Hit("staged-recorded")
	fmt.Fprintf(stdout, "vintner publish: staged generation %d\n", g)

	if opts.StopAfterStep9 {
		return &Result{Generation: g}, nil
	}

	// 10. Stage and verify.
	stagingDir := filepath.Join(bootStorageDir, "vintner", "staging")
	if err := os.MkdirAll(stagingDir, 0755); err != nil {
		return nil, fmt.Errorf("create staging dir: %w", err)
	}

	var stagedUKI string
	var stagedSlotDir string
	var stagedVariants []string

	cleanupStagingAndRefuse := func(reason error) error {
		if stagedUKI != "" {
			_ = os.Remove(stagedUKI)
		}
		for _, sv := range stagedVariants {
			_ = os.Remove(sv)
		}
		if stagedSlotDir != "" {
			_ = os.RemoveAll(stagedSlotDir)
		}
		_ = syncDir(stagingDir)

		// Remove the STAGED record with an ordinary Save. next_generation stays
		// advanced, so generation g is never reused.
		for i := range m.Images {
			if m.Images[i].Generation == g {
				m.Images = append(m.Images[:i], m.Images[i+1:]...)
				break
			}
		}
		if err := manifest.Save(stateDir, m); err != nil {
			return fmt.Errorf("staging verification failed: %v; removing the record: %w", reason, err)
		}
		return fmt.Errorf("staging verification failed: %w", reason)
	}

	if isUEFI {
		stagedUKI = filepath.Join(stagingDir, fmt.Sprintf("vintner-os-%d.efi", g))
		if err := copyFile(ukiBuiltPath, stagedUKI); err != nil {
			return nil, cleanupStagingAndRefuse(err)
		}
		for _, bv := range builtVariants {
			sv := filepath.Join(stagingDir, bls.VariantStem(g, bv.v.ID)+".efi")
			stagedVariants = append(stagedVariants, sv)
			if err := copyFile(bv.path, sv); err != nil {
				return nil, cleanupStagingAndRefuse(err)
			}
		}
	}

	if isBIOS {
		stagedSlotDir = filepath.Join(stagingDir, fmt.Sprintf("os-%d", g))
		if err := os.MkdirAll(stagedSlotDir, 0755); err != nil {
			return nil, cleanupStagingAndRefuse(err)
		}
		if err := copyFile(srcVmlinuz, filepath.Join(stagedSlotDir, "vmlinuz")); err != nil {
			return nil, cleanupStagingAndRefuse(err)
		}
		if err := copyFile(srcInitrd, filepath.Join(stagedSlotDir, "initrd.img")); err != nil {
			return nil, cleanupStagingAndRefuse(err)
		}
		if err := copyFile(slotCfgBuiltPath, filepath.Join(stagedSlotDir, "slot.cfg")); err != nil {
			return nil, cleanupStagingAndRefuse(err)
		}
		if err := syncDir(stagedSlotDir); err != nil {
			return nil, cleanupStagingAndRefuse(err)
		}
	}

	testpoint.Hit("staging-written")

	if err := syncDir(stagingDir); err != nil {
		return nil, cleanupStagingAndRefuse(err)
	}

	// Read back and compare SHA-256
	if isUEFI {
		readSHA, err := fileSHA256(stagedUKI)
		if err != nil || readSHA != ukiSHA {
			return nil, cleanupStagingAndRefuse(fmt.Errorf("readback UKI sha256 mismatch: got %s, want %s", readSHA, ukiSHA))
		}
		uInfo, err := uki.Read(stagedUKI)
		if err != nil {
			return nil, cleanupStagingAndRefuse(fmt.Errorf("uki.Read failed: %w", err))
		}
		if uInfo.OSRelease["IMAGE_ID"] != "vintner-os" {
			return nil, cleanupStagingAndRefuse(fmt.Errorf("IMAGE_ID mismatch: got %q, want %q", uInfo.OSRelease["IMAGE_ID"], "vintner-os"))
		}
		if uInfo.OSRelease["IMAGE_VERSION"] != strconv.Itoa(g) {
			return nil, cleanupStagingAndRefuse(fmt.Errorf("IMAGE_VERSION mismatch: got %q, want %q", uInfo.OSRelease["IMAGE_VERSION"], strconv.Itoa(g)))
		}
		if string(uInfo.Uname) != abi {
			return nil, cleanupStagingAndRefuse(fmt.Errorf(".uname mismatch: got %q, want %q", string(uInfo.Uname), abi))
		}
		if string(uInfo.Cmdline) != baseCmdline {
			return nil, cleanupStagingAndRefuse(fmt.Errorf(".cmdline mismatch: got %q, want %q", string(uInfo.Cmdline), baseCmdline))
		}
		if profilesLayout {
			// The variants are profiles 1 to n, in declaration order; profile 0 is
			// the ordinary boot, which uInfo.Cmdline already covers.
			if len(uInfo.Profiles) != 1+len(declared) && !(len(declared) == 0 && len(uInfo.Profiles) == 0) {
				return nil, cleanupStagingAndRefuse(fmt.Errorf("the UKI has %d profiles, want %d", len(uInfo.Profiles), 1+len(declared)))
			}
			for i, dv := range declared {
				if want := dv.Cmdline(baseCmdline); string(uInfo.Profiles[i+1].Cmdline) != want {
					return nil, cleanupStagingAndRefuse(fmt.Errorf("variant %s: profile %d .cmdline is %q, want %q", dv.ID, i+1, uInfo.Profiles[i+1].Cmdline, want))
				}
			}
		}
		for i, bv := range builtVariants {
			sv := stagedVariants[i]
			if readSHA, err := fileSHA256(sv); err != nil || readSHA != bv.sha {
				return nil, cleanupStagingAndRefuse(fmt.Errorf("readback UKI sha256 mismatch of variant %s", bv.v.ID))
			}
			vInfo, err := uki.Read(sv)
			if err != nil {
				return nil, cleanupStagingAndRefuse(fmt.Errorf("uki.Read of variant %s failed: %w", bv.v.ID, err))
			}
			if vInfo.OSRelease["IMAGE_ID"] != "vintner-os" || vInfo.OSRelease["IMAGE_VERSION"] != fmt.Sprintf("%d~%s", g, bv.v.ID) ||
				string(vInfo.Uname) != abi || string(vInfo.Cmdline) != bv.cmdline {
				return nil, cleanupStagingAndRefuse(fmt.Errorf("variant %s: .osrel, .uname or .cmdline do not match what was built", bv.v.ID))
			}
		}
	}

	if isBIOS {
		vSHA, _ := fileSHA256(filepath.Join(stagedSlotDir, "vmlinuz"))
		iSHA, _ := fileSHA256(filepath.Join(stagedSlotDir, "initrd.img"))
		sSHA, _ := fileSHA256(filepath.Join(stagedSlotDir, "slot.cfg"))
		if vSHA != vmlinuzSHA || iSHA != initrdSHA || sSHA != slotCfgSHA {
			return nil, cleanupStagingAndRefuse(errors.New("readback BIOS file hashes mismatch"))
		}
	}

	if manifest.SignedTier(m.SecureBootTier) && isUEFI {
		if err := verifier.Verify(ctx, stagedUKI, sbCertPath); err != nil {
			return nil, cleanupStagingAndRefuse(fmt.Errorf("signature check failed: %w", err))
		}
		for _, sv := range stagedVariants {
			if err := verifier.Verify(ctx, sv, sbCertPath); err != nil {
				return nil, cleanupStagingAndRefuse(fmt.Errorf("signature check of a variant failed: %w", err))
			}
		}
	}

	testpoint.Hit("staging-verified")

	if opts.StopAfterStep10 {
		return &Result{Generation: g}, nil
	}

	// 11. Publish.
	if isUEFI && profilesLayout {
		if err := publishProfileFiles(bootStorageDir, stagedUKI, g, variantEntries, ordinaryEntry); err != nil {
			return nil, err
		}
	} else if isUEFI {
		efiDir := filepath.Join(bootStorageDir, "EFI", "Linux")
		if err := os.MkdirAll(efiDir, 0755); err != nil {
			return nil, fmt.Errorf("create EFI/Linux dir: %w", err)
		}
		// Variants first: until the ordinary UKI is in place the image is not, and
		// reconciliation removes variant files of an image that never got there.
		for i, bv := range builtVariants {
			if err := bls.RenameSync(stagedVariants[i], filepath.Join(efiDir, bls.VariantStem(g, bv.v.ID)+".efi")); err != nil {
				return nil, fmt.Errorf("publish rename UKI of variant %s: %w", bv.v.ID, err)
			}
		}
		finalUKI := filepath.Join(efiDir, fmt.Sprintf("vintner-os-%d+%d-0.efi", g, m.Tries))
		if err := bls.RenameSync(stagedUKI, finalUKI); err != nil {
			return nil, fmt.Errorf("publish rename UKI: %w", err)
		}
	}

	if isBIOS {
		biosDir := filepath.Join(bootStorageDir, "vintner", "bios")
		if err := os.MkdirAll(biosDir, 0755); err != nil {
			return nil, fmt.Errorf("create vintner/bios dir: %w", err)
		}
		finalSlotDir := filepath.Join(biosDir, fmt.Sprintf("os-%d", g))
		if err := bls.RenameSync(stagedSlotDir, finalSlotDir); err != nil {
			return nil, fmt.Errorf("publish rename BIOS slot: %w", err)
		}
	}

	testpoint.Hit("renamed")

	if isBIOS {
		env, err := grubenv.Read(grubenvPath)
		if err != nil {
			return nil, fmt.Errorf("read grubenv for publish: %w", err)
		}
		env.Set(fmt.Sprintf("VINTNER_T_%d", g), strings.Repeat("x", m.Tries))
		order, _ := env.Get("VINTNER_ORDER")
		if order == "" {
			order = strconv.Itoa(g)
		} else {
			order = strconv.Itoa(g) + " " + order
		}
		env.Set("VINTNER_ORDER", order)
		if err := grubenv.Write(grubenvPath, env); err != nil {
			return nil, fmt.Errorf("write grubenv publish: %w", err)
		}
		testpoint.Hit("grubenv-written")
	}

	for i := range m.Images {
		if m.Images[i].Generation == g {
			m.Images[i].State = "TRYING"
			break
		}
	}
	if err := manifest.Save(stateDir, m); err != nil {
		return nil, fmt.Errorf("save manifest TRYING: %w", err)
	}
	testpoint.Hit("trying-recorded")
	fmt.Fprintf(stdout, "vintner publish: published generation %d\n", g)

	// 12 to 14.
	return finishPublish(stdout, stderr, m, stateDir, bootStorageDir, rootDir, g, running, false)
}

// runningGeneration is the generation whose image (or a variant of it) this
// system booted, or 0 when that is unknown or not a generation. BIOS: the
// loader's vintner.image=os-<g> token. UEFI: systemd-boot's LoaderEntrySelected.
func runningGeneration(cmdline, efivarsDir string) int {
	for _, f := range strings.Fields(cmdline) {
		if v, ok := strings.CutPrefix(f, "vintner.image=os-"); ok {
			if g, err := strconv.Atoi(v); err == nil && g > 0 {
				return g
			}
			return 0
		}
	}
	if efivarsDir == "" {
		efivarsDir = efivar.DefaultDir
	}
	_, sel, err := efivar.GetString(efivarsDir, "LoaderEntrySelected", efivar.LoaderInfo)
	if err != nil {
		return 0
	}
	stem := strings.TrimSuffix(strings.ToLower(sel), ".efi")
	if g, ok := bls.IsVintnerOrdinary(stem); ok {
		return g
	}
	if g, _, ok := bls.IsVintnerVariant(stem); ok {
		return g
	}
	return 0
}

// neverStarted lists the images of a kernel that are older than generation newer and
// that no boot has tried yet. A new image of that kernel replaces them: one run of the
// package manager often builds the initramfs of a kernel twice, once with the kernel
// and once at the end for the other packages, and the first of the two images says
// nothing that the second does not. An image that a boot has tried stays, because its
// counter is how a product learns that it failed.
func neverStarted(m *manifest.Manifest, bootStorageDir, abi string, newer, running int) []int {
	var out []int
	for _, img := range m.Images {
		if img.Generation < newer && img.Generation != running && img.Kernel.ABI == abi && img.State == "TRYING" && img.FirstGood == nil &&
			hasAllTries(m, bootStorageDir, img.Generation) {
			out = append(out, img.Generation)
		}
	}
	return out
}

// hasAllTries says whether the counters of a generation are as the publisher left
// them. A counter that cannot be read is not.
func hasAllTries(m *manifest.Manifest, bootStorageDir string, g int) bool {
	if m.Firmware == "uefi" || m.Firmware == "both" {
		stem := fmt.Sprintf("vintner-os-%d", g)
		name, err := bls.FindConf(filepath.Join(bootStorageDir, "loader", "entries"), stem)
		if err != nil {
			name, err = bls.Find(filepath.Join(bootStorageDir, "EFI", "Linux"), stem)
		}
		if err != nil {
			return false
		}
		if e, ok := bls.ParseAny(filepath.Base(name)); !ok || !e.Counted || e.Left != m.Tries || e.Done != 0 {
			return false
		}
	}
	if m.Firmware == "bios" || m.Firmware == "both" {
		env, err := grubenv.Read(filepath.Join(bootStorageDir, "grub", "grubenv"))
		if err != nil {
			return false
		}
		if v, _ := env.Get(fmt.Sprintf("VINTNER_T_%d", g)); v != strings.Repeat("x", m.Tries) {
			return false
		}
	}
	return true
}

func finishPublish(stdout, stderr io.Writer, m *manifest.Manifest, stateDir, bootStorageDir, rootDir string, currentGen, running int, unchanged bool) (*Result, error) {
	// 12. Stale flags.
	flagsChanged := false
	for i := range m.Images {
		img := &m.Images[i]
		if img.ModuleTree != nil {
			matches := ModuleTreeMatches(rootDir, img.Kernel.ABI, img.ModuleTree)
			newStale := !matches
			if img.Stale != newStale {
				img.Stale = newStale
				flagsChanged = true
			}
		}
	}
	if flagsChanged {
		if err := manifest.Save(stateDir, m); err != nil {
			return nil, fmt.Errorf("save manifest stale flags: %w", err)
		}
		fmt.Fprintln(stdout, "vintner publish: updated stale flags")
	}

	// 13. Garbage collection.
	keep, remove, overBudget := state.Keep(m)
	// The running image is never removed: on its last try reconciliation marks it
	// FAILED before bless runs, and bless must still find its files and record.
	for i, g := range remove {
		if g == running {
			remove = append(remove[:i:i], remove[i+1:]...)
			keep = append(keep, g)
			fmt.Fprintf(stderr, "vintner publish: keeping generation %d: it is running\n", g)
			break
		}
	}
	if overBudget {
		fmt.Fprintln(stderr, "vintner publish: image budget exceeded")
	}
	for _, img := range m.Images {
		if img.Generation != currentGen || img.State != "TRYING" {
			continue
		}
		for _, g := range neverStarted(m, bootStorageDir, img.Kernel.ABI, currentGen, running) {
			if i := slices.Index(keep, g); i >= 0 {
				keep = slices.Delete(keep, i, i+1)
				remove = append(remove, g)
			}
		}
		break
	}

	if err := removeGenerations(stdout, m, stateDir, bootStorageDir, remove); err != nil {
		return nil, err
	}

	// 14. Protect kernel packages of retained images.
	var retainedPackages []string
	for _, kGen := range keep {
		for _, img := range m.Images {
			if img.Generation == kGen && img.Kernel.Package != nil && *img.Kernel.Package != "" {
				retainedPackages = append(retainedPackages, *img.Kernel.Package)
			}
		}
	}
	if err := UpdateRetainedKernels(rootDir, retainedPackages); err != nil {
		return nil, fmt.Errorf("update retained kernels: %w", err)
	}
	fmt.Fprintln(stdout, "vintner publish: updated apt retained kernels")

	return &Result{
		Unchanged:  unchanged,
		Generation: currentGen,
	}, nil
}

// GrubQuote returns s as a GRUB script double-quoted word, for slot.cfg files
// that other packages write the way the publisher does.
func GrubQuote(s string) string { return grubQuote(s) }

// removeGenerations deletes the files and records of the generations in remove,
// the removal garbage collection owns.
func removeGenerations(stdout io.Writer, m *manifest.Manifest, stateDir, bootStorageDir string, remove []int) error {
	isBIOS := (m.Firmware == "bios" || m.Firmware == "both")
	isUEFI := (m.Firmware == "uefi" || m.Firmware == "both")
	grubenvPath := filepath.Join(bootStorageDir, "grub", "grubenv")

	// Each step leaves boot storage consistent if the power fails after it, and
	// a later publish repeats the whole removal: the record goes last, so an
	// interrupted removal is still a removal candidate.
	for _, remGen := range remove {
		// 1. on BIOS, remove from VINTNER_ORDER and unset the counter in one grubenv write
		if isBIOS {
			env, err := grubenv.Read(grubenvPath)
			if err != nil {
				return fmt.Errorf("gc generation %d: read grubenv: %w", remGen, err)
			}
			order, _ := env.Get("VINTNER_ORDER")
			var newFields []string
			remStr := strconv.Itoa(remGen)
			for _, f := range strings.Fields(order) {
				if f != remStr {
					newFields = append(newFields, f)
				}
			}
			env.Set("VINTNER_ORDER", strings.Join(newFields, " "))
			env.Unset(fmt.Sprintf("VINTNER_T_%d", remGen))
			if err := grubenv.Write(grubenvPath, env); err != nil {
				return fmt.Errorf("gc generation %d: write grubenv: %w", remGen, err)
			}
			testpoint.Hit("gc-grubenv-written")
		}

		// 2. remove its BIOS directory and UKIs
		if isBIOS {
			biosSlotDir := filepath.Join(bootStorageDir, "vintner", "bios", fmt.Sprintf("os-%d", remGen))
			if err := os.RemoveAll(biosSlotDir); err != nil {
				return fmt.Errorf("gc generation %d: remove %s: %w", remGen, biosSlotDir, err)
			}
		}
		if isUEFI {
			efiDir := filepath.Join(bootStorageDir, "EFI", "Linux")
			stem := fmt.Sprintf("vintner-os-%d", remGen)
			// Its variants go with it, found by name rather than by record: a
			// record interrupted before it listed them must not leave files.
			dirEntries, err := os.ReadDir(efiDir)
			if err != nil && !os.IsNotExist(err) {
				return fmt.Errorf("gc generation %d: read %s: %w", remGen, efiDir, err)
			}
			if err == nil {
				for _, de := range dirEntries {
					pe, ok := bls.Parse(de.Name())
					if !ok {
						continue
					}
					vg, _, isVar := bls.IsVintnerVariant(pe.Stem)
					// Every file of the generation goes, not only one: a torn rename on FAT
					// can leave two counted names, and both would stay bootable untracked.
					if pe.Stem == stem || (!pe.Counted && isVar && vg == remGen) {
						if err := os.Remove(filepath.Join(efiDir, de.Name())); err != nil {
							return fmt.Errorf("gc generation %d: remove %s: %w", remGen, de.Name(), err)
						}
					}
				}
			}
		}
		if isUEFI {
			// Layout "profiles" (ADR-0004): the entries first, so no entry points at a UKI
			// that is gone, then the multi-profile UKI. Found by name, like the variants above.
			if err := removeProfileFiles(bootStorageDir, remGen); err != nil {
				return fmt.Errorf("gc generation %d: %w", remGen, err)
			}
		}
		syscall.Sync() // vfat: make the removals durable before the record goes
		testpoint.Hit("gc-files-removed")

		// 3. remove its record (Save)
		for idx, im := range m.Images {
			if im.Generation == remGen {
				m.Images = append(m.Images[:idx], m.Images[idx+1:]...)
				break
			}
		}
		if err := manifest.Save(stateDir, m); err != nil {
			return fmt.Errorf("save manifest gc: %w", err)
		}
		testpoint.Hit("gc-record-removed")
		fmt.Fprintf(stdout, "vintner publish: removed generation %d\n", remGen)
	}
	return nil
}

// removeProfileFiles deletes the files of generation gen in layout "profiles":
// its Type #1 entries (the counted one, whatever its counter, and its variants')
// from /loader/entries, then its multi-profile UKI from /EFI/vintner. Entries go
// first so that the loader never lists an entry whose UKI is gone. Missing
// directories and files are not an error.
func removeProfileFiles(bootStorageDir string, gen int) error {
	stem := fmt.Sprintf("vintner-os-%d", gen)
	entriesDir := filepath.Join(bootStorageDir, "loader", "entries")
	des, err := os.ReadDir(entriesDir)
	if err != nil && !os.IsNotExist(err) {
		return fmt.Errorf("read %s: %w", entriesDir, err)
	}
	removed := false
	for _, de := range des {
		pe, ok := bls.ParseConf(de.Name())
		if !ok {
			continue
		}
		vg, _, isVar := bls.IsVintnerVariant(pe.Stem)
		if pe.Stem == stem || (!pe.Counted && isVar && vg == gen) {
			if err := os.Remove(filepath.Join(entriesDir, de.Name())); err != nil {
				return fmt.Errorf("remove %s: %w", de.Name(), err)
			}
			removed = true
		}
	}
	if removed {
		syscall.Sync() // vfat: the entries are gone for good before the UKI they start is
		testpoint.Hit("gc-profile-entries-removed")
	}
	if err := os.Remove(filepath.Join(bootStorageDir, "EFI", "vintner", stem+".efi")); err != nil && !os.IsNotExist(err) {
		return fmt.Errorf("remove %s.efi: %w", stem, err)
	}
	return nil
}
