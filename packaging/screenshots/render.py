#!/usr/bin/env python3
"""Renders the README's pictures of the website's examples (`make shots`).

The examples are drawn, not captured: a screenshot of a real conversation would publish
someone's books, so every figure in them is made up. They live in site/index.html
as the blocks marked class="pair"; this script lays each one out on its own with the
site's stylesheet, photographs it with headless Chrome and trims the picture to its frame.
Needs Chrome and Pillow.
"""
import pathlib
import re
import subprocess
import sys
import tempfile

from PIL import Image

CHROME = "/Applications/Google Chrome.app/Contents/MacOS/Google Chrome"
SITE = pathlib.Path(__file__).resolve().parents[2] / "site"
ICON = pathlib.Path(__file__).resolve().parents[1] / "icon.svg"

# The frame stands in for the page behind the example, since GitHub's own background
# may be white or dark.
FRAME = """
html, body { background: transparent; }
body { padding: 24px; width: 1060px; }
.frame { background: var(--paper); border: 1px solid var(--rule); border-radius: 14px; padding: 44px 48px 36px 44px; }
.pair { margin-bottom: 0; gap: 3rem; }
"""


def render(name, block, style):
    page = f"""<!doctype html><meta charset="utf-8"><style>{style}{FRAME}</style>
<div class="frame examples" style="border-bottom: 1px solid var(--rule)">{block.replace('src="icon.svg"', f'src="{ICON.as_uri()}"')}</div>"""
    with tempfile.TemporaryDirectory() as tmp:
        src, raw = pathlib.Path(tmp, "shot.html"), pathlib.Path(tmp, "shot.png")
        src.write_text(page, encoding="utf-8")
        subprocess.run(
            [CHROME, "--headless=new", "--disable-gpu", "--hide-scrollbars", f"--user-data-dir={tmp}/profile",
             "--force-device-scale-factor=2", "--default-background-color=00000000", "--window-size=1110,1200",
             f"--screenshot={raw}", src.as_uri()],
            check=True, capture_output=True)
        image = Image.open(raw)
        image = image.crop(image.getbbox())
        image.save(SITE / "shots" / f"{name}.png", optimize=True)
        print(f"{name}.png", image.size)


if __name__ == "__main__":
    html = (SITE / "index.html").read_text(encoding="utf-8")
    style = (SITE / "style.css").read_text(encoding="utf-8")
    found = re.finditer(r'(?s)<div class="pair" id="(\w+)">.*?</div><!-- /pair -->', html)
    pairs = {m.group(1): m.group(0) for m in found}
    (SITE / "shots").mkdir(exist_ok=True)
    for name in sys.argv[1:] or pairs:
        render(name, pairs[name], style)
