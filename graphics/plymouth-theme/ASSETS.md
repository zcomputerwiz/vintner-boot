# Vintner BGRT Theme Assets

This document catalogs every image asset included in the `vintner-bgrt` Plymouth theme, detailing file dimensions, upstream package/version origins, licensing, and plugin loading mechanisms (WO-0008, WO-0008a).

## Plugin Loading Analysis (Plymouth 24.004.60)

The `two-step` module (`plugins/splash/two-step/plugin.c` in Plymouth 24.004.60, pinned in `third_party/pins.tsv` at commit `d6e6366d` / Debian `24.004.60-5`) loads theme assets as follows:

1. **Spinner:**
   The plugin knows three sets of pictures, by the beginning of their names (`plugin.c`, `view_new` and `view_load_end_animation`):
   - `throbber-*.png`: the spinner that moves for as long as the start takes. **This theme uses it.** When there is none, Plymouth says "optional throbber was not loaded" in its debug log only, and the screen shows no movement.
   - `animation-*.png`: the end animation, played once when the start is finished. The theme has `UseEndAnimation=false`, so they would never be loaded, and it does not ship them.
   - `progress-*.png`: pictures that follow the progress of the start, from the first at 0% to the last at 100%. **This theme uses them** for its bar. Their middle is where the middle of the spinner is, so most of each picture is transparent.

2. **Dialog and Keyboard Indicators:**
   Passphrase and decryption entry prompts load `entry.png`, `lock.png`, `bullet.png`, and `capslock.png`. The keyboard layout indicator (`ply_keyboard_layout_indicator_new`) loads `keyboard.png` and `keymap-render.png` (the layout glyph strip used to render keys).

3. **Fallback and Watermark:**
   When ACPI BGRT (`/sys/firmware/acpi/bgrt/image`) is unavailable (such as under SeaBIOS or virtual guests without BGRT), `bgrt-fallback.png` is loaded and rendered at the golden ratio (vertical 38.2%). `watermark.png` is loaded and rendered at the screen bottom (vertical 96%).

## Asset Catalog & Provenance

| File / Pattern | Dimensions | Count | SHA-256 / Package Provenance | License |
|---|---|---|---|---|
| `bgrt-fallback.png` | 256x256 | 1 | `00f5fbcb28949622ce2904a4f6b3c65144b2f3f30eacc2534fa851d104a0b825` (validated by `graphics/plymouth-theme/generate-assets.py`) | GPL-2.0-or-later |
| `watermark.png`, `32/watermark.png`, `64/watermark.png` | 240x36, 160x24, 320x48 | 3 | Text in DejaVu Sans; hashes in `graphics/plymouth-theme/generate-assets.py` | GPL-2.0-or-later |
| `throbber-0001.png` ... `throbber-0030.png`, also in `32/` and `64/` | 48x48, 32x32, 64x64 | 90 | Drawn by `draw.py` after the spinner of Debian's `plymouth-themes` 24.004.60-5 (`spinner/throbber-*.png`), which exists in 32x32 only. The one of 32x32 differs from it by 1% on average | GPL-2.0-or-later |
| `progress-0001.png` ... `progress-0049.png`, also in `32/` and `64/` | 317x137, 220x92, 440x184 | 147 | Drawn by `draw.py`; our own design, in the manner of the segmented bars of the early 2000s. No artwork of another system was used | GPL-2.0-or-later |
| `entry.png` | 305x34 | 1 | Debian package `plymouth-themes` 24.004.60-5 (`usr/share/plymouth/themes/spinner/entry.png`) | GPL-2.0-or-later |
| `lock.png` | 35x34 | 1 | Debian package `plymouth-themes` 24.004.60-5 (`usr/share/plymouth/themes/spinner/lock.png`) | GPL-2.0-or-later |
| `bullet.png` | 10x10 | 1 | Debian package `plymouth-themes` 24.004.60-5 (`usr/share/plymouth/themes/spinner/bullet.png`) | GPL-2.0-or-later |
| `capslock.png` | 24x28 | 1 | Debian package `plymouth-themes` 24.004.60-5 (`usr/share/plymouth/themes/spinner/capslock.png`) | GPL-2.0-or-later |
| `keyboard.png` | 36x36 | 1 | Debian package `plymouth-themes` 24.004.60-5 (`usr/share/plymouth/themes/spinner/keyboard.png`) | GPL-2.0-or-later |
| `keymap-render.png` | 25881x50 | 1 | Debian package `plymouth-themes` 24.004.60-5 (`usr/share/plymouth/themes/spinner/keymap-render.png`) | GPL-2.0-or-later |

> [!NOTE] Package Distribution Check
> Inspection of Debian `24.004.60-5` package payloads confirms that the base package `plymouth` contains only the core daemon, plugins, and the minimal BGRT theme definition (`/usr/share/plymouth/themes/bgrt/bgrt.plymouth`). The original spinner frames (`throbber-*.png`) and the dialog assets reside in the `plymouth-themes` binary package (`/usr/share/plymouth/themes/spinner/`). Both packages build from the same source package `plymouth` under GPL-2.0-or-later.

Total retained PNG files: 247. All assets are licensed under GPL-2.0-or-later, fully compatible with the project license and `third_party/pins.tsv`.
