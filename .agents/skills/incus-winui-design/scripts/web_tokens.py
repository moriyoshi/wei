"""Read the wei web theme from a checkout. No browser required."""

import argparse
from pathlib import Path
import re
import sys


def palette(css, selector):
    block = re.search(re.escape(selector) + r"\s*\{([^{}]*)\}", css)
    if not block:
        raise ValueError(f"Cannot find {selector} theme. Inspect web/src/styles.css.")
    return dict(re.findall(r"--([\w-]+)\s*:\s*(#[\da-fA-F]{6})\s*;", block[1]))


def luminance(color):
    channels = [int(color[i:i+2], 16) / 255 for i in (1, 3, 5)]
    linear = [v / 12.92 if v <= .04045 else ((v + .055) / 1.055)**2.4 for v in channels]
    return sum(v * weight for v, weight in zip(linear, (.2126, .7152, .0722)))


def contrast(a, b):
    low, high = sorted((luminance(a), luminance(b)))
    return (high + .05) / (low + .05)


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--root", type=Path, default=Path.cwd(), help="incusos-distro root")
    args = parser.parse_args()
    path = args.root / "web/src/styles.css"
    try:
        css = path.read_text(encoding="utf-8")
        light = palette(css, ":root")
        dark = palette(css, ':root[data-theme="dark"]')
        auto = palette(css, ':root:not([data-theme="light"])')
    except (OSError, ValueError) as error:
        parser.error(str(error))
    mismatch = sorted(k for k in auto.keys() | dark.keys() if auto.get(k) != dark.get(k))
    if mismatch:
        print("Automatic and explicit dark themes differ on", ", ".join(mismatch), file=sys.stderr)
    print(f"{'Web token':<22} {'Light':<10} Dark")
    for k in dict.fromkeys([*light, *dark]):
        print(f"--{k:<20} {light.get(k, 'inherited'):<10} {dark.get(k, 'inherited')}")
    print("\nOpaque CSS pairs only. Verify actual composited WinUI colors separately.")
    pairs = [("text", "bg"), ("text", "surface"), ("muted", "surface"),
             ("accent-text", "accent"), ("accent", "accent-soft"), ("focus", "bg")]
    pairs += [(k, k + "-soft") for k in ("ok", "warn", "bad", "info")]
    for fg, bg in pairs:
        ratios = []
        for theme in (light, dark):
            if fg not in theme or bg not in theme:
                parser.error(f"Expected --{fg} and --{bg} in both themes. Inspect the CSS.")
            ratios.append(f"{contrast(theme[fg], theme[bg]):.2f}:1")
        print(f"{fg + ' on ' + bg:<22} {ratios[0]:<10} {ratios[1]}")
    return int(bool(mismatch))


if __name__ == "__main__":
    sys.exit(main())
