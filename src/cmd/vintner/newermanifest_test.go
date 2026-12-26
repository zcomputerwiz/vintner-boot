// SPDX-License-Identifier: GPL-2.0-or-later

package main

import (
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"testing"

	"github.com/zcomputerwiz/vintner-boot/src/internal/manifest"
)

// fromTheFuture writes the newest manifest as a later vintner would: with fields
// this one does not know, at every level, and generation 2 as the only GOOD image.
// The copy before it stays as it is.
func fromTheFuture(t *testing.T, bootStorage string) {
	t.Helper()
	dir := filepath.Join(bootStorage, "vintner", "state")
	m, err := manifest.Load(dir)
	if err != nil {
		t.Fatal(err)
	}
	m.Retain = 7
	if err := manifest.Save(dir, m); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, "manifest-"+m.LoadedCopy)
	line, err := json.Marshal(m)
	if err != nil {
		t.Fatal(err)
	}
	var raw map[string]any
	if err := json.Unmarshal(line, &raw); err != nil {
		t.Fatal(err)
	}
	raw["channel"] = "stable"
	for _, list := range []string{"images", "recovery"} {
		for _, e := range raw[list].([]any) {
			e.(map[string]any)["origin"] = map[string]any{"update": 12}
		}
	}
	if line, err = json.Marshal(raw); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, fmt.Appendf(nil, "%s\n%x\n", line, sha256.Sum256(line)), 0o644); err != nil {
		t.Fatal(err)
	}
}

// A recovery image can be much older than the installed vintner. From it a product
// still chooses the next boot and reads the status, and both must see the newest
// state, not the copy before it.
func TestOldRecoveryReadsANewerManifest(t *testing.T) {
	for _, firmware := range []string{"uefi", "bios"} {
		t.Run(firmware, func(t *testing.T) {
			bs, ev := nextBootEnv(t, firmware)
			fromTheFuture(t, bs)
			dir := filepath.Join(bs, "vintner", "state")
			before := treeHash(t, dir)

			if code, out, errs := runNB(t, bs, ev, "generation", "2"); code != 0 {
				t.Errorf("next-boot generation: exit %d: %s%s", code, out, errs)
			}
			if code, out, errs := runNB(t, bs, ev, "previous-good"); code != 0 {
				t.Errorf("next-boot previous-good: exit %d: %s%s", code, out, errs)
			}
			r := runStatusJSON(t, bs, ev, "root=UUID=x ro")
			if len(r.Generations) != 3 || r.NewestGood == nil || *r.NewestGood != 2 {
				t.Errorf("status: %d generations, newest good %v", len(r.Generations), r.NewestGood)
			}
			if treeHash(t, dir) != before {
				t.Error("reading changed the manifest")
			}

			m, err := manifest.LoadReadOnly(dir)
			if err != nil || m.Retain != 7 {
				t.Errorf("LoadReadOnly did not return the newest copy: %+v, %v", m, err)
			}
			// One copy is enough, as after a power cut.
			other := map[string]string{"a": "b", "b": "a"}[m.LoadedCopy]
			if err := os.Remove(filepath.Join(dir, "manifest-"+other)); err != nil && !os.IsNotExist(err) {
				t.Fatal(err)
			}
			if code, out, errs := runNB(t, bs, ev, "recovery"); code != 0 {
				t.Errorf("next-boot with one copy: exit %d: %s%s", code, out, errs)
			}
			// A program that writes must not take it.
			if _, err := manifest.Load(dir); err == nil {
				t.Error("Load accepted fields it does not know")
			}
		})
	}
}
