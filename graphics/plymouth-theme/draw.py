#!/usr/bin/env python3
# SPDX-License-Identifier: GPL-2.0-or-later
"""Draws the spinner and the progress bar of the theme, in every size (ASSETS.md).

    draw.py            writes the pictures
    draw.py --check    compares the pictures in the theme with what it would draw

Standard library only. The spinner has the shape of Plymouth's own "spinner" theme, which
exists in 32 pixels only; the numbers were measured on its 30 pictures. The bar is ours.
"""

import functools
import math
import struct
import sys
import zlib
from pathlib import Path

THEME_DIR = Path(__file__).resolve().parent

# Folder (the theme's own folder has the size that is used when the screen is not known),
# spinner size, and of the bar: segment width, gap, segment height, border, padding, and the
# distance from the centre of the spinner to the centre of the bar.
SIZES = [
    ("32", 32, (7, 2, 6, 1, 2), 40),
    (".", 48, (10, 3, 9, 1, 3), 60),
    ("64", 64, (14, 4, 12, 2, 4), 80),
]

SPINNER_FRAMES = 30
SEGMENTS = 24
BAR_FRAMES = 2 * SEGMENTS + 1  # a segment lights up in two steps

# The segments, from top to bottom: a light edge, a shine, a darker middle, a glow.
GREEN = [(0.00, (214, 245, 190)), (0.18, (150, 220, 105)), (0.45, (88, 184, 52)),
         (0.55, (46, 150, 24)), (1.00, (112, 214, 64))]
BORDER = (118, 124, 128)
TROUGH = (22, 24, 26)


def write_png(path, width, height, rows):
    raw = b"".join(b"\0" + bytes(row) for row in rows)

    def chunk(kind, data):
        return struct.pack(">I", len(data)) + kind + data + struct.pack(">I", zlib.crc32(kind + data))

    path.parent.mkdir(exist_ok=True)
    path.write_bytes(b"\x89PNG\r\n\x1a\n" + chunk(b"IHDR", struct.pack(">IIBBBBB", width, height, 8, 6, 0, 0, 0))
                     + chunk(b"IDAT", zlib.compress(raw, 9)) + chunk(b"IEND", b""))


def read_png(path):
    """The pixels of a picture that write_png wrote (one IDAT, no filter)."""
    data, at, idat = path.read_bytes(), 8, b""
    while at < len(data):
        size, kind = struct.unpack(">I4s", data[at:at + 8])
        if kind == b"IHDR":
            width, height = struct.unpack(">II", data[at + 8:at + 16])
        if kind == b"IDAT":
            idat += data[at + 8:at + 8 + size]
        at += size + 12
    raw, stride = zlib.decompress(idat), width * 4 + 1
    return width, height, [bytearray(raw[y * stride + 1:(y + 1) * stride]) for y in range(height)]


def spinner_frame(size, frame):
    """An arc with a round head; it turns clockwise and fades out behind the head."""
    scale = size / 32.0
    middle, half = 10.65 * scale, 2.8 * scale
    head = math.radians(270 + 360.0 / SPINNER_FRAMES * frame)
    head_x, head_y = middle * math.cos(head), middle * math.sin(head)

    def alpha(x, y):
        behind = math.degrees(head - math.atan2(y, x)) % 360
        ring = half + 0.5 - abs(math.hypot(x, y) - middle)
        value = min(1.0, max(0.0, ring)) * min(1.0, max(0.0, (300 - behind) / 227.0))
        # The round head, on the side where the arc has not been yet.
        cap = min(1.0, max(0.0, half + 0.5 - math.hypot(x - head_x, y - head_y)))
        return max(value, cap) if behind > 180 else value

    rows = []
    for y in range(size):
        row = bytearray()
        for x in range(size):
            samples = [alpha(x + (i + 0.5) / 4 - size / 2.0, y + (j + 0.5) / 4 - size / 2.0)
                       for i in range(4) for j in range(4)]
            a = int(round(255 * sum(samples) / 16))
            row += bytes((255, 255, 255, a)) if a else b"\0\0\0\0"
        rows.append(row)
    return size, size, rows


def bar_size(bar):
    seg_w, gap, seg_h, border, pad = bar
    return SEGMENTS * seg_w + (SEGMENTS - 1) * gap + 2 * (border + pad), seg_h + 2 * (border + pad)


def green(at):
    for (a, low), (b, high) in zip(GREEN, GREEN[1:]):
        if at <= b:
            return [low[i] + (high[i] - low[i]) * (at - a) / (b - a) for i in range(3)]
    return GREEN[-1][1]


@functools.lru_cache
def empty_bar(bar):
    seg_w, gap, seg_h, border, pad = bar
    width, bar_h = bar_size(bar)
    radius = border + pad
    rows = [bytearray(width * 4) for _ in range(bar_h)]

    def inside(x, y, shrink):
        """How much of the pixel is in the rounded box, `shrink` pixels in from its edge."""
        r = radius - shrink
        hits = 0
        for i in range(4):
            for j in range(4):
                px, py = x + (i + 0.5) / 4, y + (j + 0.5) / 4
                dx = max(shrink + r - px, px - (width - shrink - r), 0)
                dy = max(shrink + r - py, py - (bar_h - shrink - r), 0)
                hits += math.hypot(dx, dy) <= r
        return hits / 16.0

    for y in range(bar_h):
        for x in range(width):
            outer = inside(x, y, 0)
            if outer:
                inner = inside(x, y, border)
                rows[y][x * 4:x * 4 + 4] = bytes(
                    [int(round(BORDER[i] + (TROUGH[i] - BORDER[i]) * inner)) for i in range(3)] + [int(round(255 * outer))])
    return rows


def bar_frame(bar, below, frame):
    """
    Plymouth puts the middle of this picture where the middle of the spinner is, so it is
    transparent down to the bar, and as much above the spinner.
    """
    seg_w, gap, seg_h, border, pad = bar
    width, bar_h = bar_size(bar)
    height = 2 * below + bar_h
    rows = [bytearray(width * 4) for _ in range(height - bar_h)] + [bytearray(row) for row in empty_bar(bar)]
    for n in range(SEGMENTS):
        light = min(1.0, max(0.0, frame / 2.0 - n))
        if light == 0:
            break
        left = border + pad + n * (seg_w + gap)
        for y in range(seg_h):
            colour = green(y / (seg_h - 1.0))
            pixel = bytes([int(round(TROUGH[i] + (colour[i] - TROUGH[i]) * light)) for i in range(3)] + [255])
            rows[height - bar_h + border + pad + y][left * 4:(left + seg_w) * 4] = pixel * seg_w
    return width, height, rows


def pictures():
    for folder, size, bar, below in SIZES:
        for n in range(SPINNER_FRAMES):
            yield f"{folder}/throbber-{n + 1:04d}.png", spinner_frame(size, n)
        for n in range(BAR_FRAMES):
            yield f"{folder}/progress-{n + 1:04d}.png", bar_frame(bar, below, n)


def main():
    check = sys.argv[1:] == ["--check"]
    bad = count = 0
    for name, (width, height, rows) in pictures():
        count += 1
        path = THEME_DIR / name
        if not check:
            write_png(path, width, height, rows)
        elif not path.is_file() or read_png(path) != (width, height, rows):
            print(f"FAIL: {name} is missing or is not what draw.py draws", file=sys.stderr)
            bad += 1
    print(f"{count} pictures {'compared' if check else 'written'}, {bad} wrong")
    return 1 if bad else 0


if __name__ == "__main__":
    sys.exit(main())
