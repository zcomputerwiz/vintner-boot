// SPDX-License-Identifier: GPL-2.0-or-later

package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"syscall"
	"unsafe"

	"github.com/zcomputerwiz/vintner-boot/src/internal/biosloader"
	"github.com/zcomputerwiz/vintner-boot/src/internal/bootstorage"
	"github.com/zcomputerwiz/vintner-boot/src/internal/fsid"
	"github.com/zcomputerwiz/vintner-boot/src/internal/gpt"
	"github.com/zcomputerwiz/vintner-boot/src/internal/install"
	"github.com/zcomputerwiz/vintner-boot/src/internal/payload"
	"github.com/zcomputerwiz/vintner-boot/src/internal/publish"
)

// biosEnableFile switches the updates of the BIOS loader on. Tests replace it.
var biosEnableFile = biosloader.EnableFile

// biosLoaderArgs is what vintner loader-update passes on when the machine did not
// boot through UEFI.
type biosLoaderArgs struct {
	sub                                                string
	bootStorage, payloads, stateFile, cmdlineFile, dev string
	retry, atShutdown                                  bool
}

// runBIOSLoaderUpdate is vintner loader-update on a machine that booted through a
// BIOS (docs/loader-update.md, "BIOS").
func runBIOSLoaderUpdate(a biosLoaderArgs, stdout, stderr io.Writer) int {
	fail := func(err error) int {
		fmt.Fprintf(stderr, "vintner loader-update %s: %v\n", a.sub, err)
		return 1
	}
	var took string
	say := func(msg string) int {
		if msg != "" {
			fmt.Fprintf(stdout, "%svintner loader-update: %s%s\n", shutdownLine(a.atShutdown, took), msg, took)
		}
		return 0
	}
	if a.sub == "stage" {
		if _, err := os.Stat(biosEnableFile); err != nil {
			if a.atShutdown {
				return 0
			}
			return say("updates of the BIOS boot loader are switched off (" + biosEnableFile + " switches them on)")
		}
	}
	if a.sub == "confirm" {
		if st, err := biosloader.LoadState(a.stateFile); err != nil {
			return fail(err)
		} else if st == nil {
			return 0 // no update: nothing is mounted
		}
	}
	cmdline, err := os.ReadFile(a.cmdlineFile)
	if err != nil {
		return fail(err)
	}
	if a.sub != "confirm" && biosloader.Running(string(cmdline)) == "" {
		return say(biosloader.NoSupport)
	}
	lock, err := publish.AcquireLock(publish.DefaultLockPath(a.bootStorage))
	if err != nil {
		return fail(err)
	}
	defer lock.Close()
	dir, err := mountBootStorage(a.bootStorage, a.sub != "status")
	if err != nil {
		return fail(err)
	}
	var pay *payload.Payload
	if a.sub != "confirm" {
		if pay, err = payload.OpenPart(a.payloads, "bios/"); err != nil {
			return fail(err)
		}
	}
	o, closeDisk, err := biosLoaderOptions(a, dir, string(cmdline), pay)
	if err != nil {
		return fail(err)
	}
	defer closeDisk()
	var msg string
	switch a.sub {
	case "stage":
		step, end := updateProgress("loader", biosloader.Steps)
		o.Progress = step
		msg, err = biosloader.Stage(context.Background(), o)
		took = end()
	case "confirm":
		msg, err = biosloader.Confirm(o)
	case "status":
		msg, err = biosloader.Status(context.Background(), o)
	}
	if err != nil {
		return fail(err)
	}
	return say(msg)
}

// biosLoaderOptions finds the disk and its BIOS Boot Partition. pay can be nil for
// confirm. The caller closes the disk.
func biosLoaderOptions(a biosLoaderArgs, dir, cmdline string, pay *payload.Payload) (biosloader.Options, func(), error) {
	none := biosloader.Options{}
	bsDev, err := bootstorage.Device(cmdline)
	if err != nil {
		return none, nil, err
	}
	if a.dev == "" {
		if a.dev, err = wholeDisk(bsDev); err != nil {
			return none, nil, err
		}
	}
	bp, fatUUID, err := biosPartition(a.dev, filepath.Base(bsDev))
	if err != nil {
		return none, nil, err
	}
	disk, err := openDirect(a.dev, a.sub != "status")
	if err != nil {
		return none, nil, err
	}
	o := biosloader.Options{BootStorageDir: dir, Disk: disk, Partition: bp, Cmdline: cmdline, StateFile: a.stateFile, Retry: a.retry, Payload: pay}
	if pay != nil {
		o.Build = func(ctx context.Context, slot string) ([]byte, error) {
			return install.BuildCore(ctx, install.ExecRunner{}, pay, fatUUID, slot)
		}
	}
	return o, func() { disk.f.Close() }, nil
}

// wholeDisk returns the disk that a partition's device node is on.
func wholeDisk(part string) (string, error) {
	real, err := filepath.EvalSymlinks(part)
	if err != nil {
		return "", err
	}
	sys, err := filepath.EvalSymlinks("/sys/class/block/" + filepath.Base(real))
	if err != nil {
		return "", err
	}
	if _, err := os.Stat(filepath.Join(sys, "partition")); err != nil {
		return "", fmt.Errorf("%s is not a partition of a disk", real)
	}
	return "/dev/" + filepath.Base(filepath.Dir(sys)), nil
}

// biosPartition returns the one BIOS Boot Partition of the disk that holds boot
// storage, and the FAT serial that GRUB finds boot storage by.
func biosPartition(dev, bootStorage string) (gpt.Partition, string, error) {
	none := gpt.Partition{}
	f, err := os.Open(dev)
	if err != nil {
		return none, "", err
	}
	defer f.Close()
	size, err := f.Seek(0, io.SeekEnd)
	if err != nil {
		return none, "", err
	}
	t, err := gpt.ReadAt(f, size)
	if err != nil {
		return none, "", err
	}
	if t.SectorSize != 512 {
		return none, "", fmt.Errorf("%s has %d-byte sectors", dev, t.SectorSize)
	}
	bs, ok := t.ByUUID(bootStorage)
	if !ok {
		return none, "", fmt.Errorf("boot storage (%s) is not on %s", bootStorage, dev)
	}
	fat, err := fsid.ReadFAT(f, bs.Offset(t.SectorSize))
	if err != nil {
		return none, "", err
	}
	bios := t.ByType(gpt.TypeBIOSBoot)
	if len(bios) != 1 {
		return none, "", fmt.Errorf("%s has %d BIOS Boot Partitions, not one", dev, len(bios))
	}
	return bios[0], fat.UUID(), nil
}

// directDisk writes exactly the sectors it is given, with O_DIRECT: through the
// page cache the kernel would write whole pages, with the sectors next to them.
// Reads come from the device too. A file on a file system that has no O_DIRECT
// (tests) is used as it is.
type directDisk struct{ f *os.File }

func openDirect(dev string, rw bool) (directDisk, error) {
	flags := os.O_RDONLY
	if rw {
		flags = os.O_RDWR
	}
	f, err := os.OpenFile(dev, flags|syscall.O_DIRECT, 0)
	if errors.Is(err, syscall.EINVAL) {
		f, err = os.OpenFile(dev, flags, 0)
	}
	return directDisk{f}, err
}

const directAlign = 4096

// aligned returns a buffer whose address O_DIRECT accepts.
func aligned(n int) []byte {
	b := make([]byte, n+directAlign)
	skip := (directAlign - int(uintptr(unsafe.Pointer(&b[0]))%directAlign)) % directAlign
	return b[skip : skip+n : skip+n]
}

func (d directDisk) ReadAt(p []byte, off int64) (int, error) {
	b := aligned(len(p))
	n, err := d.f.ReadAt(b, off)
	return copy(p, b[:n]), err
}

func (d directDisk) WriteAt(p []byte, off int64) (int, error) {
	b := aligned(len(p))
	copy(b, p)
	return d.f.WriteAt(b, off)
}

func (d directDisk) Sync() error { return d.f.Sync() }
