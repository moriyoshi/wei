#!/usr/bin/env python3
"""Print the colour/design tokens of web/src/styles.css for the three theme blocks
(light :root, prefers-color-scheme dark, :root[data-theme="dark"]) and flag a token
that is missing from a block that should carry it. Stdlib only.

Run from the repository root:  python3 -I .agents/skills/web-ui-design/scripts/tokens.py
Exit status 1 when the two dark blocks differ from each other or a light token has no dark value
(tokens listed in LIGHT_ONLY are allowed to be light only, those in DARK_ONLY dark only).
"""
import re
import sys
from pathlib import Path

CSS = Path(sys.argv[1] if len(sys.argv) > 1 else "web/src/styles.css")
# Tokens that are the same in both themes on purpose.
LIGHT_ONLY = {"--font", "--mono"}
# Tokens that exist only in the dark blocks: the light value is the fallback of the `var()` that reads them (the logo's disc and face).
DARK_ONLY = {"--logo-disc", "--logo-face"}

text = CSS.read_text()


def block(start_pat):
    m = re.search(start_pat, text, re.M)
    if not m:
        sys.exit(f"block not found: {start_pat}")
    i = m.end() - 1
    depth, j = 0, i
    while True:
        if text[j] == "{":
            depth += 1
        elif text[j] == "}":
            depth -= 1
            if depth == 0:
                return text[i + 1 : j]
        j += 1


def tokens(body):
    return dict(re.findall(r"(--[a-z0-9-]+)\s*:\s*([^;]+);", body))


light = tokens(block(r"^:root \{"))
m = re.search(r"@media \(prefers-color-scheme: dark\) \{\s*:root:not\(\[data-theme=\"light\"\]\) \{", text, re.M)
auto = {}
if m:
    inner = text[m.end() - 1 :]
    depth, j = 0, 0
    while True:
        if inner[j] == "{":
            depth += 1
        elif inner[j] == "}":
            depth -= 1
            if depth == 0:
                break
        j += 1
    auto = tokens(inner[1:j])
explicit = tokens(block(r'^:root\[data-theme="dark"\] \{'))

names = list(light) + [k for k in list(auto) + list(explicit) if k not in light]
w = max(len(n) for n in names)
print(f"{'token':<{w}}  {'light':<40} {'dark (media)':<40} dark (explicit)")
problems = []
for n in names:
    a, b, c = light.get(n, "-"), auto.get(n, "-"), explicit.get(n, "-")
    flag = ""
    if b != c:
        flag = "  <-- dark blocks differ"
        problems.append(f"{n}: media={b} explicit={c}")
    elif n not in light and n not in DARK_ONLY:
        flag = "  <-- no light value"
        problems.append(f"{n}: dark only")
    elif b == "-" and n not in LIGHT_ONLY:
        flag = "  <-- no dark value"
        problems.append(f"{n}: light only")
    print(f"{n:<{w}}  {a[:39]:<40} {b[:39]:<40} {c[:39]}{flag}")

print(f"\n{len(light)} light, {len(auto)} dark (media), {len(explicit)} dark (explicit) tokens")
if problems:
    print("PROBLEMS:")
    for p in problems:
        print("  " + p)
    sys.exit(1)
print("OK: the three blocks are in step")
