#!/usr/bin/env python3
"""Checks the links of the Markdown documents.

    python3 -I scripts/check-doc-links.py [--root DIR] [--shipped DIR]

Rules:

  * In docs/ and .agents/docs/ every relative link must name a file that
    exists, and, when it has a #fragment and points to a Markdown file, a
    heading of that file (GitHub's rule for the fragment). Absolute http(s)
    and mailto links are not followed.
  * docs/ is for users and is shipped in the package, which has no .agents
    and none of the repository: a link in docs/ may only point to another
    file of docs/ (or to a fragment of the same file). Say where a thing is in
    words instead of linking to the repository.
  * --shipped DIR checks a folder as the package installs it (every Markdown
    file in it; links may only stay inside it).

Prints one line per problem and exits 1 if there is one.
"""
import os
import re
import sys
import urllib.parse


def slug(heading):
    """GitHub's fragment of a heading: lower case, spaces become hyphens, anything but
    letters, digits, hyphens and underscores goes. Markup characters are dropped first."""
    h = re.sub(r"`([^`]*)`", r"\1", heading)
    h = re.sub(r"\[([^\]]*)\]\([^)]*\)", r"\1", h)
    h = re.sub(r"[*]{1,3}([^*]+)[*]{1,3}", r"\1", h)
    h = h.strip().lower()
    out = []
    for ch in h:
        if ch.isalnum() or ch in "-_":
            out.append(ch)
        elif ch == " ":
            out.append("-")
    return "".join(out)


FENCE = re.compile(r"^\s*(```|~~~)")
HEADING = re.compile(r"^(#{1,6})\s+(.*?)\s*#*\s*$")
LINK = re.compile(r"(?<!\!)\[(?:[^\]\\]|\\.)*\]\(\s*<?([^)\s>]+)>?(?:\s+\"[^\"]*\")?\s*\)")
IMAGE = re.compile(r"\!\[(?:[^\]\\]|\\.)*\]\(\s*<?([^)\s>]+)>?(?:\s+\"[^\"]*\")?\s*\)")
ANCHOR_TAG = re.compile(r"""<a\s+[^>]*?(?:id|name)=["']([^"']+)["']""")
CODE_SPAN = re.compile(r"`+[^`]*`+")


def read_lines(path):
    with open(path, encoding="utf-8") as f:
        return f.read().splitlines()


_anchor_cache = {}


def anchors(path):
    """The fragments a Markdown file offers."""
    if path in _anchor_cache:
        return _anchor_cache[path]
    seen = {}
    found = set()
    fenced = False
    for line in read_lines(path):
        if FENCE.match(line):
            fenced = not fenced
            continue
        if fenced:
            continue
        for m in ANCHOR_TAG.finditer(line):
            found.add(m.group(1))
        m = HEADING.match(line)
        if m:
            s = slug(m.group(2))
            n = seen.get(s, 0)
            seen[s] = n + 1
            found.add(s if n == 0 else "%s-%d" % (s, n))
    _anchor_cache[path] = found
    return found


def links(path):
    """(line number, target) of every link and image outside code."""
    out = []
    fenced = False
    for i, line in enumerate(read_lines(path), 1):
        if FENCE.match(line):
            fenced = not fenced
            continue
        if fenced:
            continue
        line = CODE_SPAN.sub("", line)
        for rx in (LINK, IMAGE):
            for m in rx.finditer(line):
                out.append((i, m.group(1)))
    return out


def markdown_files(top):
    for d, dirs, files in os.walk(top):
        # The site's tooling (docs/node_modules, docs/.vitepress) is not documentation.
        dirs[:] = sorted(x for x in dirs if x != "node_modules" and not x.startswith("."))
        for f in sorted(files):
            if f.endswith(".md"):
                yield os.path.join(d, f)


def check_file(path, root, confine, problems):
    here = os.path.dirname(path)
    for line, target in links(path):
        if re.match(r"^[a-zA-Z][a-zA-Z0-9+.-]*:", target):
            continue  # http, https, mailto
        t = urllib.parse.unquote(target)
        file_part, _, frag = t.partition("#")
        rel = os.path.relpath(path, root)
        if file_part == "":
            dest = path
        else:
            dest = os.path.normpath(os.path.join(here, file_part))
            if confine is not None:
                inside = os.path.commonpath([dest, confine]) == confine
                if not inside:
                    problems.append("%s:%d: link to %s leaves %s (the package does not have it)" % (
                        rel, line, target, os.path.relpath(confine, root) if confine != root else "the folder"))
                    continue
            if confine is not None and os.sep + ".agents" + os.sep in dest + os.sep:
                problems.append("%s:%d: link to %s points into .agents, which is not shipped" % (rel, line, target))
                continue
            if not os.path.exists(dest):
                problems.append("%s:%d: dead link %s" % (rel, line, target))
                continue
        if frag:
            if os.path.isdir(dest) or not dest.endswith(".md"):
                continue  # a fragment in a file we do not read (yaml, go): not checked
            if frag not in anchors(dest):
                problems.append("%s:%d: dead anchor %s (no such heading in %s)" % (
                    rel, line, target, os.path.relpath(dest, root)))


def main(argv):
    root = None
    shipped = None
    args = list(argv)
    while args:
        a = args.pop(0)
        if a == "--root":
            root = args.pop(0)
        elif a == "--shipped":
            shipped = args.pop(0)
        else:
            print(__doc__)
            return 2
    problems = []
    if shipped is not None:
        shipped = os.path.abspath(shipped)
        n = 0
        for f in markdown_files(shipped):
            n += 1
            check_file(f, shipped, shipped, problems)
        if n == 0:
            problems.append("%s has no Markdown file" % shipped)
        root = shipped
    else:
        root = os.path.abspath(root or os.path.join(os.path.dirname(os.path.abspath(__file__)), ".."))
        docs = os.path.join(root, "docs")
        agents = os.path.join(root, ".agents", "docs")
        if not os.path.isdir(docs):
            problems.append("docs/ does not exist")
        for f in markdown_files(docs):
            check_file(f, root, docs, problems)
        if os.path.isdir(agents):
            for f in markdown_files(agents):
                check_file(f, root, None, problems)
        # No other Markdown file of the repository links into docs/ or .agents with a dead link
        # (README, AGENTS.md, TODO.md): their links are checked too, but not confined.
        for name in ("AGENTS.md", "TODO.md", "README.md", "NOTICE"):
            p = os.path.join(root, name)
            if name.endswith(".md") and os.path.exists(p):
                check_file(p, root, None, problems)
    for p in problems:
        print(p)
    if problems:
        print("check-doc-links: %d problem(s)" % len(problems))
        return 1
    print("check-doc-links: ok")
    return 0


if __name__ == "__main__":
    sys.exit(main(sys.argv[1:]))
