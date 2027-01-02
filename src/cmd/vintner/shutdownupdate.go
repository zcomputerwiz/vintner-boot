// SPDX-License-Identifier: GPL-2.0-or-later

package main

import (
	"fmt"
	"io"
	"time"

	"github.com/zcomputerwiz/vintner-boot/src/internal/shutdownupdate"
)

// updateRoot is where /run, /sys and /etc are looked up. Tests replace it.
var updateRoot = "/"

// journalOnly begins a line that the two services write at shutdown and nobody has to
// see: it gives the line the level "debug" (sd-daemon(3)), which journald keeps in the
// journal and does not pass on to the console.
const journalOnly = "<7>"

// shutdownLine is the prefix of a line: journalOnly at shutdown, unless the update took
// steps (took is what updateProgress's end returned). Without work the line would
// stand on the screen for a moment at every shutdown.
func shutdownLine(atShutdown bool, took string) string {
	if atShutdown && took == "" {
		return journalOnly
	}
	return ""
}

// notAtThisShutdown says, for a --at-shutdown call, that nothing is to be done:
// the system is not stopping, or this is a bad moment, which it prints.
func notAtThisShutdown(command string, stdout io.Writer) bool {
	if !systemStopping() {
		return true
	}
	why := shutdownupdate.NotNow(updateRoot)
	if why != "" {
		fmt.Fprintf(stdout, journalOnly+"vintner %s: not now: %s\n", command, why)
	}
	return why != ""
}

// updateProgress returns what an update calls at each of its steps, and what to
// call at its end: that removes the file for the product's shutdown screen and
// says how long the steps took, "" when there were none.
func updateProgress(update string, steps int) (step func(int), end func() string) {
	var begin time.Time
	step = func(n int) {
		if begin.IsZero() {
			begin = time.Now()
		}
		shutdownupdate.Show(updateRoot, shutdownupdate.Progress{Update: update, Step: n, Steps: steps})
	}
	end = func() string {
		if begin.IsZero() {
			return ""
		}
		shutdownupdate.Hide(updateRoot)
		return fmt.Sprintf(" [%.1f s]", time.Since(begin).Seconds())
	}
	return step, end
}
