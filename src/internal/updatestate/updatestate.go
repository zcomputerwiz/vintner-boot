// SPDX-License-Identifier: GPL-2.0-or-later

// Package updatestate has the words in which vintner status --json says how far the
// recovery image and the boot loader of the installed package are (docs/status.md).
// They are a contract with products: words are only ever added.
package updatestate

// The words.
const (
	Current = "current" // in place
	Waiting = "waiting" // the next shutdown or restart does the work
	Trial   = "trial"   // written, and has yet to prove that it starts
	Failed  = "failed"  // did not start, and is not tried again
	Blocked = "blocked" // cannot be done until something else changes
	Off     = "off"     // this machine's loader is not updated
	None    = "none"    // there is nothing to update from, or nothing to update
	Unknown = "unknown" // could not be found out
)

// Status is how far one of them is.
type Status struct {
	State  string `json:"state"`
	Detail string `json:"detail,omitempty"` // for people; not a contract
	// Restart says that a restart takes it a step further.
	Restart bool `json:"-"`
}
