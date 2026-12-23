// SPDX-License-Identifier: GPL-2.0-or-later

// Package shutdownupdate is what the updates at shutdown (vintner loader-update
// and recovery-update) share: when this is a bad moment for one, and a file that
// tells a product's shutdown screen that one is running (docs/shutdown-updates.md).
package shutdownupdate

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"

	"github.com/zcomputerwiz/vintner-boot/src/internal/atomicfile"
)

// LowBattery is the charge in percent below which an update waits.
const LowBattery = 20

// Where the information is, below a root that tests replace.
const (
	powerSupplies = "sys/class/power_supply"
	// ProgressFile exists while an update at shutdown is being written.
	ProgressFile = "run/vintner/update.json"
	// SkipFile is a product's or an administrator's wish: no update at this shutdown.
	SkipFile = "run/vintner/skip-update"
)

// upsFlags are the files that NUT and apcupsd leave when they shut the machine
// down because the mains power is gone.
var upsFlags = []string{"etc/killpower", "etc/apcupsd/powerfail"}

// NotNow says why no update may start at this shutdown; "" when one may.
func NotNow(root string) string {
	if _, err := os.Stat(filepath.Join(root, SkipFile)); err == nil {
		return "/" + SkipFile + " asks for none"
	}
	for _, f := range upsFlags {
		if _, err := os.Stat(filepath.Join(root, f)); err == nil {
			return "the UPS is shutting the machine down (/" + f + ")"
		}
	}
	return battery(filepath.Join(root, powerSupplies))
}

// battery says whether the machine runs on a nearly empty battery. What cannot
// be read does not stop an update.
func battery(dir string) string {
	supplies, err := os.ReadDir(dir)
	if err != nil {
		return ""
	}
	best := -1 // the fullest battery that the machine runs on
	for _, s := range supplies {
		read := func(name string) string {
			b, _ := os.ReadFile(filepath.Join(dir, s.Name(), name))
			return strings.TrimSpace(string(b))
		}
		if read("scope") == "Device" { // a mouse or a headset
			continue
		}
		if read("type") != "Battery" {
			if read("online") == "1" {
				return "" // on mains power
			}
			continue
		}
		charge, err := strconv.Atoi(read("capacity"))
		if err != nil {
			switch read("capacity_level") {
			case "Critical", "Low":
				charge = 0
			default:
				return ""
			}
		}
		if read("status") == "Charging" || read("status") == "Full" {
			return ""
		}
		best = max(best, charge)
	}
	if best < 0 || best >= LowBattery {
		return ""
	}
	return fmt.Sprintf("the battery is nearly empty (%d%%)", best)
}

// Progress is the content of ProgressFile.
type Progress struct {
	Format int    `json:"format"`
	Update string `json:"update"` // "recovery" or "loader"
	Step   int    `json:"step"`   // 1 to Steps
	Steps  int    `json:"steps"`
}

// Show writes ProgressFile. A reader sees the old content or the new. It is only
// information, so the update goes on when it cannot be written.
func Show(root string, p Progress) {
	p.Format = 1
	b, err := json.Marshal(p)
	if err != nil {
		return
	}
	name := filepath.Join(root, ProgressFile)
	if os.MkdirAll(filepath.Dir(name), 0o755) != nil {
		return
	}
	_ = atomicfile.Write(name, append(b, '\n'), 0o644)
}

// Hide removes ProgressFile.
func Hide(root string) { _ = os.Remove(filepath.Join(root, ProgressFile)) }
