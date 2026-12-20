// SPDX-License-Identifier: GPL-2.0-or-later

package nextboot

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/zcomputerwiz/vintner-boot/src/internal/manifest"
)

// A generation in layout "profiles" (ADR-0004) is a Type #1 entry: its entry ID
// ends in .conf, it is found in /loader/entries, and BootsNext counts its
// counter there.
func TestProfilesLayout(t *testing.T) {
	bs := t.TempDir()
	for _, f := range []string{
		"EFI/Linux/vintner-os-1+3-0.efi",
		"loader/entries/vintner-os-2+2-1.conf",
		"loader/entries/vintner-os-3+0-3.conf", // bad
		"loader/entries/vintner_variant-os-2-safe.conf",
		"EFI/Linux/vintner-recovery-a+3.efi",
	} {
		p := filepath.Join(bs, f)
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, nil, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	inv, err := Scan(bs)
	if err != nil {
		t.Fatal(err)
	}
	if g, err := BootsNext(true, inv); err != nil || g != 2 {
		t.Errorf("BootsNext = %d, %v; want 2 (generation 3 is bad)", g, err)
	}

	m := &manifest.Manifest{Images: []manifest.Image{{Generation: 1}, {Generation: 2, Layout: manifest.LayoutProfiles}, {Generation: 3, Layout: manifest.LayoutProfiles}}}
	for _, tt := range []struct {
		t       Target
		wantErr string
		entry   string
	}{
		{Target{Kind: Generation, Generation: 1}, "", "vintner-os-1.efi"},
		{Target{Kind: Generation, Generation: 2, Profiles: true}, "", "vintner-os-2.conf"},
		{Target{Kind: Variant, Generation: 2, Variant: "safe", Profiles: true}, "no-such-variant", "vintner_variant-os-2-safe.conf"},
		// A generation of the other layout is not on boot storage under the name its layout gives.
		{Target{Kind: Generation, Generation: 2}, "no-such-generation", "vintner-os-2.efi"},
		{Target{Kind: Generation, Generation: 1, Profiles: true}, "no-such-generation", "vintner-os-1.conf"},
		{Target{Kind: Recovery}, "", "vintner-recovery-*"},
	} {
		if got := Entry(tt.t); got != tt.entry {
			t.Errorf("Entry(%+v) = %q, want %q", tt.t, got, tt.entry)
		}
		err := Check(m, true, inv, tt.t)
		switch {
		case tt.wantErr == "" && err != nil:
			t.Errorf("Check(%+v): %v", tt.t, err)
		case tt.wantErr != "":
			if ne, ok := err.(*Error); !ok || ne.Code != tt.wantErr {
				t.Errorf("Check(%+v) = %v, want code %s", tt.t, err, tt.wantErr)
			}
		}
	}
	// The variant is recorded and present once the manifest says so.
	m.Images[1].Variants = []manifest.Variant{{ID: "safe"}}
	if err := Check(m, true, inv, Target{Kind: Variant, Generation: 2, Variant: "safe", Profiles: true}); err != nil {
		t.Errorf("variant of a profiles generation: %v", err)
	}
}
