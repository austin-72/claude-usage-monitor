#!/usr/bin/env python3
"""Draws the program icon: usage rising toward a ceiling inside a harbour-blue tile."""
import sys
from PIL import Image, ImageDraw

S = 1024  # drawn large, then scaled down cleanly
img = Image.new("RGBA", (S, S), (0, 0, 0, 0))
d = ImageDraw.Draw(img)
d.rounded_rectangle((40, 40, S - 40, S - 40), radius=200, fill=(14, 37, 51, 255))

ceiling_y = 270
d.rounded_rectangle((170, ceiling_y - 26, S - 170, ceiling_y + 26), radius=26, fill=(234, 242, 244, 255))

# the "water" rising to meet it
pts = [(170, 820), (300, 760), (420, 640), (540, 610), (660, 450), (S - 170, 370)]
d.polygon(pts + [(S - 170, 840), (170, 840)], fill=(57, 135, 229, 110))
d.line(pts, fill=(90, 165, 245, 255), width=56, joint="curve")
for p in (pts[0], pts[-1]):
    d.ellipse((p[0] - 28, p[1] - 28, p[0] + 28, p[1] + 28), fill=(90, 165, 245, 255))
x, y = pts[-1]
d.ellipse((x - 62, y - 62, x + 62, y + 62), fill=(121, 210, 226, 255), outline=(14, 37, 51, 255), width=20)

mask = Image.new("L", (S, S), 0)
ImageDraw.Draw(mask).rounded_rectangle((40, 40, S - 40, S - 40), radius=200, fill=255)
img.putalpha(mask)
img.save(sys.argv[1], sizes=[(16, 16), (24, 24), (32, 32), (48, 48), (64, 64), (128, 128), (256, 256)])
if len(sys.argv) > 2:
    img.resize((256, 256), Image.LANCZOS).save(sys.argv[2])
