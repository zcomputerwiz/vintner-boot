// SPDX-License-Identifier: GPL-2.0-or-later

package install

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// The installer records the layout where every later publish reads it (ADR-0004).

func layoutFilePath(e *env) string { return filepath.Join(e.target, "etc", "vintner", "layout") }

func TestInstallRecordsTheChosenLayout(t *testing.T) {
	for _, layout := range []string{"profiles", "separate"} {
		t.Run(layout, func(t *testing.T) {
			e, _, f, log := fullEnv(t, "uefi")
			f.UEFILayout = layout
			if _, err := Install(context.Background(), f); err != nil {
				t.Fatal(err)
			}
			b, err := os.ReadFile(layoutFilePath(e))
			if err != nil || strings.TrimSpace(string(b)) != layout {
				t.Fatalf("layout file = %q, %v; want %q", b, err, layout)
			}
			if !strings.Contains(log.String(), "layout "+layout) {
				t.Errorf("the log does not say the layout was recorded:\n%s", log)
			}
		})
	}
}

func TestInstallWithoutALayoutWritesNoFile(t *testing.T) {
	e, _, f, _ := fullEnv(t, "uefi")
	if _, err := Install(context.Background(), f); err != nil {
		t.Fatal(err)
	}
	if exists(layoutFilePath(e)) {
		t.Error("a layout file was written although none was asked for")
	}
}

func TestInstallRefusesAnUnknownLayoutBeforeWriting(t *testing.T) {
	e, _, f, _ := fullEnv(t, "uefi")
	f.UEFILayout = "tiles"
	_, err := Install(context.Background(), f)
	if err == nil || !strings.Contains(err.Error(), "unknown layout") {
		t.Fatalf("err = %v, want unknown layout", err)
	}
	if exists(layoutFilePath(e)) {
		t.Error("a layout file was written for a layout that is refused")
	}
}

func TestInstallBIOSOnlyWritesNoLayoutFile(t *testing.T) {
	e, _, f, _ := fullEnv(t, "bios")
	f.UEFILayout = "profiles"
	if _, err := Install(context.Background(), f); err != nil {
		t.Fatal(err)
	}
	if exists(layoutFilePath(e)) {
		t.Error("BIOS has no profiles layout, yet a layout file was written")
	}
}
