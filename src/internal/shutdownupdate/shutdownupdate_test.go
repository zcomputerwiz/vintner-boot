// SPDX-License-Identifier: GPL-2.0-or-later

package shutdownupdate

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func tree(t *testing.T, files map[string]string) string {
	t.Helper()
	root := t.TempDir()
	for n, c := range files {
		p := filepath.Join(root, n)
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(c+"\n"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	return root
}

func TestNotNow(t *testing.T) {
	const b0, b1, ac, mouse = "sys/class/power_supply/BAT0/", "sys/class/power_supply/BAT1/", "sys/class/power_supply/AC/", "sys/class/power_supply/hid-1/"
	low := map[string]string{b0 + "type": "Battery", b0 + "status": "Discharging", b0 + "capacity": "7"}
	with := func(more map[string]string) map[string]string {
		m := map[string]string{}
		for _, x := range []map[string]string{low, more} {
			for k, v := range x {
				m[k] = v
			}
		}
		return m
	}
	for _, c := range []struct {
		name  string
		files map[string]string
		want  string
	}{
		{"desktop", nil, ""},
		{"low", low, "nearly empty (7%)"},
		{"low, mains unplugged", with(map[string]string{ac + "type": "Mains", ac + "online": "0"}), "nearly empty"},
		{"low, on mains", with(map[string]string{ac + "type": "Mains", ac + "online": "1"}), ""},
		{"low, charging", with(map[string]string{b0 + "status": "Charging"}), ""},
		{"just enough", with(map[string]string{b0 + "capacity": "20"}), ""},
		{"a second battery is full enough", with(map[string]string{b1 + "type": "Battery", b1 + "status": "Not charging", b1 + "capacity": "80"}), ""},
		{"only a level", map[string]string{b0 + "type": "Battery", b0 + "status": "Discharging", b0 + "capacity_level": "Critical"}, "nearly empty"},
		{"nothing known", map[string]string{b0 + "type": "Battery", b0 + "status": "Unknown"}, ""},
		{"a mouse", map[string]string{mouse + "type": "Battery", mouse + "scope": "Device", mouse + "status": "Discharging", mouse + "capacity": "3"}, ""},
		{"nut", map[string]string{"etc/killpower": ""}, "UPS"},
		{"apcupsd", map[string]string{"etc/apcupsd/powerfail": ""}, "UPS"},
		{"product", map[string]string{SkipFile: ""}, "skip-update"},
	} {
		if got := NotNow(tree(t, c.files)); (c.want == "") != (got == "") || !strings.Contains(got, c.want) {
			t.Errorf("%s: %q, want %q", c.name, got, c.want)
		}
	}
}

func TestProgressFile(t *testing.T) {
	root := t.TempDir()
	Show(root, Progress{Update: "recovery", Step: 2, Steps: 3})
	b, err := os.ReadFile(filepath.Join(root, ProgressFile))
	if err != nil || string(b) != `{"format":1,"update":"recovery","step":2,"steps":3}`+"\n" {
		t.Errorf("%q %v", b, err)
	}
	Hide(root)
	if _, err := os.Stat(filepath.Join(root, ProgressFile)); !os.IsNotExist(err) {
		t.Error("the file is still there")
	}
}
