// SPDX-License-Identifier: GPL-2.0-or-later

package atomicfile

import (
	"os"
	"path/filepath"
	"testing"
)

// The durable rename (B305: a menu timeout lost to a power cut) leaves the other files of the directory alone and
// still replaces a file that exists, many times over.
func TestWriteRepeatedKeepsNeighbours(t *testing.T) {
	dir := t.TempDir()
	other := filepath.Join(dir, "other.conf")
	if err := os.WriteFile(other, []byte("keep\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	p := filepath.Join(dir, "loader.conf")
	for i := 0; i < 5; i++ {
		if err := Write(p, []byte{byte('0' + i), '\n'}, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	got, _ := os.ReadFile(p)
	kept, _ := os.ReadFile(other)
	ents, _ := os.ReadDir(dir)
	if string(got) != "4\n" || string(kept) != "keep\n" || len(ents) != 2 {
		t.Errorf("%q, %q, %d files", got, kept, len(ents))
	}
}

func TestWrite(t *testing.T) {
	dir := t.TempDir()
	p := filepath.Join(dir, "f.conf")
	if err := Write(p, []byte("one\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := Write(p, []byte("two\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	got, _ := os.ReadFile(p)
	info, _ := os.Stat(p)
	if string(got) != "two\n" || info.Mode().Perm() != 0o600 {
		t.Errorf("%q, %v", got, info.Mode())
	}
	// No temporary file stays behind.
	ents, _ := os.ReadDir(dir)
	if len(ents) != 1 {
		t.Errorf("the directory holds %d files", len(ents))
	}
	if err := Write(filepath.Join(dir, "missing", "f"), nil, 0o644); err == nil {
		t.Error("a missing directory was accepted")
	}
}

func TestRemoveLeftoversTakesOnlyItsOwnTemporaryFiles(t *testing.T) {
	dir := t.TempDir()
	keep := []string{"a.efi", ".a.efi", ".a.efi-", ".a.efi-old", ".b.efi-123", "a.efi-123"}
	for _, n := range append([]string{".a.efi-123", ".a.efi-9"}, keep...) {
		if err := os.WriteFile(filepath.Join(dir, n), nil, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	if err := RemoveLeftovers(filepath.Join(dir, "a.efi")); err != nil {
		t.Fatal(err)
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != len(keep) {
		t.Errorf("left: %v, want %v", entries, keep)
	}
	for _, n := range keep {
		if _, err := os.Stat(filepath.Join(dir, n)); err != nil {
			t.Error(err)
		}
	}
}
