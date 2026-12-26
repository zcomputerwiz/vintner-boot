// SPDX-License-Identifier: GPL-2.0-or-later

package main

import (
	"bytes"
	"io"
	"os"
	"strings"
	"testing"
)

func TestCmdPublishNoKernel(t *testing.T) {
	origExit := osExit
	defer func() { osExit = origExit }()

	exitCode := 0
	osExit = func(code int) {
		exitCode = code
		panic("exit")
	}

	oldStderr := os.Stderr
	rErr, wErr, _ := os.Pipe()
	os.Stderr = wErr

	func() {
		defer func() {
			_ = recover()
		}()
		cmdPublish([]string{})
	}()

	_ = wErr.Close()
	os.Stderr = oldStderr

	var buf bytes.Buffer
	_, _ = io.Copy(&buf, rErr)

	if exitCode != 2 {
		t.Fatalf("expected exit code 2, got %d", exitCode)
	}
	if !strings.Contains(buf.String(), "--kernel <abi> is required") {
		t.Fatalf("expected error message about --kernel, got: %s", buf.String())
	}
}

func TestMaintParams(t *testing.T) {
	for params, want := range map[string][2]bool{
		"":                          {false, false},
		"configure":                 {true, false},
		"configure ":                {true, false},
		"'configure' ''":            {true, false},
		"configure 6.12.117-1":      {true, true},
		"'configure' '6.12.117-1'":  {true, true},
		"remove":                    {false, false},
		"abort-upgrade 6.12.117-1 ": {false, false},
	} {
		if c, r := maintParams(params); c != want[0] || r != want[1] {
			t.Errorf("maintParams(%q) = %v, %v; want %v", params, c, r, want)
		}
	}
}
