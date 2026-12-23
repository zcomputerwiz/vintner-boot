// SPDX-License-Identifier: GPL-2.0-or-later

package efivar

import (
	"encoding/binary"
	"errors"
	"fmt"
)

func bootNumber(dir, name string) (uint16, bool, error) {
	_, b, err := Get(dir, name, GlobalVariable)
	if errors.Is(err, ErrNotFound) {
		return 0, false, nil
	}
	if err != nil {
		return 0, false, err
	}
	if len(b) != 2 {
		return 0, false, fmt.Errorf("efivar: %s is %d bytes, not 2", name, len(b))
	}
	return binary.LittleEndian.Uint16(b), true, nil
}

// BootNext is the entry the firmware starts once, at the next boot.
func BootNext(dir string) (uint16, bool, error) { return bootNumber(dir, "BootNext") }

// BootCurrent is the entry the firmware started for this boot.
func BootCurrent(dir string) (uint16, bool, error) { return bootNumber(dir, "BootCurrent") }

// SetBootNext makes the firmware start entry n once, at the next boot.
func SetBootNext(dir string, n uint16) error {
	return Set(dir, "BootNext", GlobalVariable, BootAttrs, binary.LittleEndian.AppendUint16(nil, n))
}

// ClearBootNext removes BootNext when it names entry n.
func ClearBootNext(dir string, n uint16) error {
	cur, ok, err := BootNext(dir)
	if err != nil || !ok || cur != n {
		return err
	}
	return Delete(dir, "BootNext", GlobalVariable)
}

// AddBootEntry writes a new Boot#### variable and leaves BootOrder alone, so the
// firmware starts it only when BootNext names it.
func AddBootEntry(dir, description string, devicePath []byte) (uint16, error) {
	entries, err := BootEntries(dir)
	if err != nil {
		return 0, err
	}
	used := map[uint16]bool{}
	for _, e := range entries {
		used[e.Number] = true
	}
	order, err := BootOrder(dir)
	if err != nil {
		return 0, err
	}
	for _, n := range order { // a number BootOrder names must not become ours
		used[n] = true
	}
	var num uint16
	for used[num] {
		if num++; num == 0xffff {
			return 0, errors.New("efivar: no free Boot#### number")
		}
	}
	// An entry BootEntries could not parse still has its number.
	for {
		if _, _, err := Get(dir, bootName(num), GlobalVariable); errors.Is(err, ErrNotFound) && !used[num] {
			break
		}
		if num++; num == 0xffff {
			return 0, errors.New("efivar: no free Boot#### number")
		}
	}
	return num, Set(dir, bootName(num), GlobalVariable, BootAttrs, LoadOption(description, devicePath))
}

// DeleteBootEntry removes a Boot#### variable that BootOrder does not name.
func DeleteBootEntry(dir string, n uint16) error { return Delete(dir, bootName(n), GlobalVariable) }

// ReplaceFile returns the device path of another file on the partition that
// devicePath, a hard disk node followed by a file node, names.
func ReplaceFile(devicePath []byte, file string) ([]byte, error) {
	const hd = 42 // the length of a hard disk media device path node
	if len(devicePath) < hd+4 || devicePath[0] != 4 || devicePath[1] != 1 || binary.LittleEndian.Uint16(devicePath[2:]) != hd {
		return nil, errors.New("efivar: the boot entry does not start with a hard disk partition")
	}
	name := utf16z(file)
	out := append([]byte(nil), devicePath[:hd]...)
	out = append(out, 4, 4)
	out = binary.LittleEndian.AppendUint16(out, uint16(4+len(name)))
	out = append(out, name...)
	return append(out, 0x7f, 0xff, 4, 0), nil
}
