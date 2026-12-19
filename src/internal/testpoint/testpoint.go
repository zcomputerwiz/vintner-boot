// SPDX-License-Identifier: GPL-2.0-or-later

//go:build vintner_testpoints

package testpoint

import (
	"fmt"
	"os"
	"strconv"
	"strings"
	"sync"
)

// debugconPort is the I/O port of QEMU's isa-debugcon device (iobase=0xe9).
const debugconPort = 0xe9

var (
	mu     sync.Mutex
	counts = make(map[string]int)

	writeKmsg = func(name string) error {
		f, err := os.OpenFile("/dev/kmsg", os.O_WRONLY, 0)
		if err != nil {
			return err
		}
		defer f.Close()
		_, err = fmt.Fprintf(f, "<2>vintner-testpoint: %s\n", name)
		return err
	}

	// writeDebugcon sends msg to QEMU's isa-debugcon device (I/O port 0xe9)
	// when the test VM has one. The device writes each byte to a file as the
	// guest writes it, with no console and no printk in between, so the line
	// survives the reset that follows. The serial console can lose its last lines
	// to that reset: a message that printk has handed to another CPU to print is
	// gone when sysrq 'b' resets the machine. Errors are ignored: a machine
	// without the device has no /dev/port, or nothing listens at the port.
	writeDebugcon = func(msg string) {
		f, err := os.OpenFile("/dev/port", os.O_WRONLY, 0)
		if err != nil {
			return
		}
		defer f.Close()
		for i := 0; i < len(msg); i++ {
			_, _ = f.WriteAt([]byte{msg[i]}, debugconPort)
		}
	}

	triggerSysrq = func() error {
		f, err := os.OpenFile("/proc/sysrq-trigger", os.O_WRONLY, 0)
		if err != nil {
			return err
		}
		defer f.Close()
		_, err = f.WriteString("b\n")
		return err
	}
)

// Hit checks if name matches the VINTNER_TEST_INTERRUPT specification.
// If matched, it writes to /dev/kmsg, triggers a SysRq reset, and panics on failure.
func Hit(name string) {
	val := os.Getenv("VINTNER_TEST_INTERRUPT")
	if val == "" {
		return
	}

	targetName := val
	targetN := 1
	if base, nStr, ok := strings.Cut(val, "#"); ok {
		targetName = base
		n, err := strconv.Atoi(nStr)
		if err != nil || n <= 0 {
			return
		}
		targetN = n
	}

	mu.Lock()
	counts[name]++
	n := counts[name]
	mu.Unlock()

	if name != targetName || n != targetN {
		return
	}

	writeDebugcon("vintner-testpoint: " + name + "\n")
	if err := writeKmsg(name); err != nil {
		panic(fmt.Sprintf("testpoint %s: write /dev/kmsg: %v", name, err))
	}
	writeDebugcon("vintner-reset: " + name + "\n")
	if err := triggerSysrq(); err != nil {
		panic(fmt.Sprintf("testpoint %s: write /proc/sysrq-trigger: %v", name, err))
	}
}

// ResetCounts resets the hit counts (used in tests).
func ResetCounts() {
	mu.Lock()
	defer mu.Unlock()
	counts = make(map[string]int)
}
