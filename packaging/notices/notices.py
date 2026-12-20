#!/usr/bin/env python3
"""Licence notices of everything that is compiled into or shipped with wei.

    python3 -I packaging/notices/notices.py generate [--no-ui] OUTPUT
                                                              write THIRD_PARTY_NOTICES.txt of the package
    python3 -I packaging/notices/notices.py check [--strict] [--no-ui]  is the inventory up to date, has
                                                              every component a licence text
    python3 -I packaging/notices/notices.py verify [--no-ui] FILE
                                                              is a finished notices file complete
    python3 -I packaging/notices/notices.py inventory         rewrite inventory.txt (keeps the
                                                              status of what is already there)

What goes in:
  * the Go standard library and every Go module that the four programs link: the daemon
    (which carries the guest agent), the command line, the agent, and the screen client
    that runs as WebAssembly in the web UI (go list -deps, so only what is really built in);
  * the npm packages in the web UI (the file og writes next to the bundle:
    internal/webui/dist/THIRD_PARTY_NOTICES.txt, which `make ui` produces);
  * what bundled.txt lists: mruby and its gems, Prism, wasi-libc, compiler-rt, the wasm2go
    runtime, the font, keymaps and Wayland protocol descriptions, the ported SPICE code.

inventory.txt is the reviewed list: one line per Go module and npm package with the licence
that was found and a status. `check` fails when a dependency is new, its version or licence
changed, or one is gone, so a change of dependencies is looked at by a person before it
ships. A licence that is not permissive is never accepted by this script: its status stays
`undecided` until somebody decides, `check` says so, and `check --strict` fails.

Environment: GO (the go command; default .tools/go/bin/go of the repository, else go).
Needs the Go module cache (go list -deps), no network beyond that. Python 3, standard library only.
"""
import os
import re
import subprocess
import sys

HERE = os.path.dirname(os.path.abspath(__file__))
ROOT = os.path.normpath(os.path.join(HERE, "..", ".."))
TEXTS = os.path.join(HERE, "texts")
INVENTORY = os.environ.get("NOTICES_INVENTORY") or os.path.join(HERE, "inventory.txt")  # the variable is for test.sh
BUNDLED = os.environ.get("NOTICES_BUNDLED") or os.path.join(HERE, "bundled.txt")  # the variable is for test.sh
UI_NOTICES = os.path.join(ROOT, "internal", "webui", "dist", "THIRD_PARTY_NOTICES.txt")

# The programs whose dependencies are listed: name in the inventory, package, GOOS, GOARCH.
PROGRAMS = [
    ("daemon", "./cmd/weid", "linux", "amd64"),
    ("cli", "./cmd/wei", "linux", "amd64"),
    ("agent", "./cmd/wei-agent", "linux", "amd64"),
    ("ui", "./cmd/wei-screen", "js", "wasm"),
    ("tailscale", "./cmd/wei-tailscale", "linux", "amd64"),
    ("obihelper", "./cmd/wei-obi", "linux", "amd64"),
]

# Build tags that a program is built with (the Makefile has the same list: TAILSCALE_TAGS). ts_omit_webclient leaves
# out Tailscale's web client, which the program never serves, and with it the JavaScript bundle and the font that
# the client embeds (their licences are then not in the program, so not in the inventory).
PROGRAM_TAGS = {"tailscale": "ts_omit_webclient"}

# The packages, and the programs of PROGRAMS each one ships: wei (the Tailscale host program is in it), and the optional package wei-obi, which holds the
# helper that runs OBI (OBI itself is not a Go module of ours: its record in bundled.txt says `in: obi`, and belongs to this package).
PACKAGES = {
    "main": {"daemon", "cli", "agent", "ui", "tailscale"},
    "obi": {"obihelper"},
}

# Licences that ask for nothing beyond keeping the notice (and, for Apache-2.0, the NOTICE file).
PERMISSIVE = {
    "MIT", "ISC", "BSD-2-Clause", "BSD-3-Clause", "Apache-2.0", "0BSD", "Zlib", "Unlicense",
    "CC0-1.0", "BlueOak-1.0.0", "X11", "HPND", "LicenseRef-public-domain", "LicenseRef-permissive",
    "Apache-2.0 WITH LLVM-exception", "Python-2.0", "BSD-3-Clause-Clear",
}

# Modules whose files are under different licences, accepted because the files we link are
# under these only. Checked file by file, by the SPDX line at the start of each.
LINKED_FILES = {
    "github.com/cyphar/filepath-securejoin": {"BSD-3-Clause"},
}

LICENSE_FILE = re.compile(r"(?i)^(licen[sc]e|copying|notice|unlicense|patents)(\b|[._-])")


def die(msg):
    print("notices: " + msg, file=sys.stderr)
    sys.exit(1)


def read(path):
    with open(path, "rb") as f:
        return f.read().decode("utf-8", "replace")


# --- finding the licence of a text ----------------------------------------------------------

def norm(text):
    text = text.replace("\u201c", '"').replace("\u201d", '"').replace("'", '"')
    return re.sub(r"\s+", " ", text).strip().lower()


def classify(text):
    """The SPDX identifiers of the licences that one licence text contains (a set)."""
    t = norm(text)
    found = set()
    if "apache license" in t and "version 2.0, january 2004" in t:
        found.add("Apache-2.0")
    if "mozilla public license" in t:
        # The MPL names the GPL and LGPL as "Secondary Licenses"; that is not a licence of the code.
        found.add("MPL-2.0" if "version 2.0" in t else "MPL")
    elif "gnu lesser general public license" in t:
        found.add("LGPL")
    elif "gnu general public license" in t or "gnu affero general public license" in t:
        found.add("GPL")
    if "permission is hereby granted, free of charge" in t and "the software is provided \"as is\"" in t:
        found.add("MIT")
    if "permission to use, copy, modify, and/or distribute this software for any purpose with or without fee" in t \
            or "permission to use, copy, modify, and distribute this software for any purpose with or without fee" in t:
        found.add("ISC")
    if "redistribution and use in source and binary forms" in t:
        if "neither the name" in t or "the names of its contributors" in t or "may be used to endorse" in t:
            found.add("BSD-3-Clause")
        else:
            found.add("BSD-2-Clause")
    if "this is free and unencumbered software released into the public domain" in t:
        found.add("Unlicense")
    if "creative commons" in t and "cc0" in t:
        found.add("CC0-1.0")
    if "the origin of this software must not be misrepresented" in t:
        found.add("Zlib")
    return found


# Modules that ship no licence file, with what to print instead: (SPDX, source file whose
# header carries the licence, number of lines of it to print, text of the licence).
NO_LICENSE_FILE = {
    "github.com/rootless-containers/proto/go-proto": (
        "Apache-2.0", "rootlesscontainers.pb.go", 12, "common/Apache-2.0"),
}


def module_licences(directory, path=None):
    """(files, spdx) of a module directory: every licence-like file, and what they say."""
    if path in NO_LICENSE_FILE:
        return [], {NO_LICENSE_FILE[path][0]}
    files = sorted(f for f in os.listdir(directory)
                   if LICENSE_FILE.match(f) and os.path.isfile(os.path.join(directory, f)))
    spdx = set()
    for f in files:
        if f.lower().startswith(("patents", "notice")):
            continue
        spdx |= classify(read(os.path.join(directory, f)))
    return files, spdx


def spdx_text(spdx):
    return " AND ".join(sorted(spdx)) if spdx else "UNKNOWN"


# --- Go -------------------------------------------------------------------------------------

def go_command():
    if os.environ.get("GO"):
        return os.environ["GO"]
    local = os.path.join(ROOT, ".tools", "go", "bin", "go")
    return local if os.access(local, os.X_OK) else "go"


def run_go(args, goos, goarch, tags=""):
    env = dict(os.environ, GOTOOLCHAIN="local", GOFLAGS="-mod=readonly" + (" -tags=" + tags if tags else ""),
               CGO_ENABLED="0", GOOS=goos, GOARCH=goarch)
    p = subprocess.run([go_command()] + args, cwd=ROOT, env=env, capture_output=True, text=True)
    if p.returncode != 0:
        die("go %s failed:\n%s" % (" ".join(args), p.stderr.strip()))
    return p.stdout


def go_modules():
    """{module path: {version, dir, programs}} for every non-main module the programs link."""
    mods = {}
    for prog, pkg, goos, goarch in PROGRAMS:
        out = run_go(["list", "-deps", "-f",
                      "{{with .Module}}{{if not .Main}}{{.Path}}\t{{.Version}}\t{{.Dir}}{{end}}{{end}}", pkg],
                     goos, goarch, PROGRAM_TAGS.get(prog, ""))
        for line in out.splitlines():
            if not line.strip():
                continue
            path, version, directory = line.split("\t")
            if path.startswith("github.com/moriyoshi/wei/"):
                continue  # our own module of generated code: bundled.txt covers what is in it
            m = mods.setdefault(path, {"version": version, "dir": directory, "programs": set()})
            m["programs"].add(prog)
    return mods


def linked_files():
    """[(module path, file)] for every Go file of the modules in LINKED_FILES that the programs link."""
    found = set()
    for prog, pkg, goos, goarch in PROGRAMS:
        out = run_go(["list", "-deps", "-f",
                      "{{with .Module}}{{.Path}}{{end}}\t{{.Dir}}\t{{join .GoFiles \"|\"}}|{{join .SFiles \"|\"}}", pkg],
                     goos, goarch, PROGRAM_TAGS.get(prog, ""))
        for line in out.splitlines():
            path, directory, files = line.split("\t")
            if path in LINKED_FILES:
                found |= {(path, os.path.join(directory, f)) for f in files.split("|") if f}
    return sorted(found)


def linked_problems(files):
    """What is wrong with the licence line of these files."""
    problems = []
    for path, name in files:
        m = re.search(r"SPDX-License-Identifier:\s*(.+)", "\n".join(read(name).splitlines()[:20]))
        spdx = m.group(1).strip() if m else "no licence line"
        if spdx not in LINKED_FILES[path]:
            problems.append("%s: %s is linked and is under %s, not %s" % (
                path, name, spdx, " or ".join(sorted(LINKED_FILES[path]))))
    return problems


def go_root():
    out = run_go(["env", "GOROOT", "GOVERSION"], "linux", "amd64").split()
    return out[0], out[1] if len(out) > 1 else "go"


# --- npm ------------------------------------------------------------------------------------

BAR = "=" * 80


def npm_entries(path):
    """[(name, version, spdx, body)] from the file og build writes. A heading is a line of
    80 "=" followed by "name version (licence)", or by a bare "pkg/subpath" of a package
    that exports several (it belongs to its parent, which has its own entry); a line of "="
    anywhere else is part of a licence text."""
    lines = read(path).split("\n")
    entries = []
    heads = []
    for i, line in enumerate(lines):
        if line == BAR and i + 1 < len(lines):
            m = re.match(r"^(\S+) (\S+) \((.*)\)$", lines[i + 1].strip())
            sub = re.match(r"^[@A-Za-z0-9._-]+(/[A-Za-z0-9._-]+)+$", lines[i + 1].strip())
            if m and (i + 2 >= len(lines) or lines[i + 2].strip() == "" or lines[i + 2].startswith("--- ")):
                heads.append((i, m.group(1), m.group(2), m.group(3)))
            elif sub and not lines[i + 1].startswith("@"):
                heads.append((i, lines[i + 1].strip(), "-", "subpath"))
    for n, (i, name, version, spdx) in enumerate(heads):
        end = heads[n + 1][0] if n + 1 < len(heads) else len(lines)
        entries.append((name, version, spdx, "\n".join(lines[i + 2:end])))
    return entries


def npm_has_text(body):
    sections = re.split(r"(?m)^--- .*$", body)
    return any(len(norm(s)) > 40 for s in sections[1:])


# --- the inventory ----------------------------------------------------------------------------

def read_inventory():
    """{(kind, name): (version, spdx, status, programs)}"""
    inv = {}
    if not os.path.exists(INVENTORY):
        return inv
    for n, line in enumerate(read(INVENTORY).splitlines(), 1):
        if not line.strip() or line.startswith("#"):
            continue
        f = line.split("\t")
        if len(f) != 6:
            die("%s:%d: expected 6 tab-separated fields" % (INVENTORY, n))
        kind, name, version, spdx, status, programs = f
        inv[(kind, name)] = (version, spdx, status, programs)
    return inv


def current_inventory(allow_missing_ui=False):
    """What the build has now, in the shape of read_inventory, plus problems found on the way."""
    problems = []
    cur = {}
    for path, m in sorted(go_modules().items()):
        files, spdx = module_licences(m["dir"], path)
        if not files and path not in NO_LICENSE_FILE:
            problems.append("%s %s: the module has no licence file" % (path, m["version"]))
        elif not spdx:
            problems.append("%s %s: the licence is not one this script knows (%s)" % (path, m["version"], ", ".join(files)))
        cur[("go", path)] = (m["version"], spdx_text(spdx), "ok", ",".join(sorted(m["programs"])))
    if os.path.exists(UI_NOTICES):
        entries = npm_entries(UI_NOTICES)
        names = {e[0] for e in entries}
        for name, version, spdx, body in entries:
            if spdx == "subpath":
                parent = name.split("/")[0]
                if parent not in names:
                    problems.append("npm %s: its package %s has no entry in the notices file" % (name, parent))
                continue
            if not npm_has_text(body):
                problems.append("npm %s %s: the notices file has no licence text for it" % (name, version))
            cur[("npm", name)] = (version, spdx, "ok", "ui")
    elif not allow_missing_ui:
        problems.append("%s is missing: run make ui first" % os.path.relpath(UI_NOTICES, ROOT))
    return cur, problems


def is_permissive(spdx):
    ids = [x for x in re.split(r"\s+(?:AND|OR)\s+|[()]", spdx) if x.strip()]
    ids = [x.strip() for x in ids]
    return bool(ids) and all(x in PERMISSIVE for x in ids)


def npm_spdx_ok(spdx):
    # og prints the package.json value: an expression, or UNKNOWN, or a name
    return is_permissive(spdx.replace("(", " ").replace(")", " ").replace(" OR ", " AND "))


def write_inventory(cur, old):
    lines = [
        "# The reviewed list of dependencies and their licences. Written by",
        "#   python3 -I packaging/notices/notices.py inventory",
        "# and checked by `notices.py check` (make notices-check). Fields, separated by tabs:",
        "#   kind (go|npm), name, version, SPDX expression found, status, programs",
        "# status is `ok` for a permissive licence that was looked at, and `undecided` for one that",
        "# is not permissive: a person decides, then changes it to `accepted`. The script never does.",
    ]
    for key in sorted(cur):
        version, spdx, status, programs = cur[key]
        if key in old and old[key][1] == spdx and old[key][2] in ("ok", "accepted", "undecided"):
            status = old[key][2]
        else:
            status = "ok" if (is_permissive(spdx) if key[0] == "go" else npm_spdx_ok(spdx)) else "undecided"
        lines.append("\t".join((key[0], key[1], version, spdx, status, programs)))
    with open(INVENTORY, "w", encoding="utf-8") as f:
        f.write("\n".join(lines) + "\n")


# --- bundled.txt ---------------------------------------------------------------------------------

def bundled_for(package):
    """The records of bundled.txt that a package ships: those that say `in: obi` belong to wei-obi, the others to wei."""
    return [r for r in read_bundled() if (r["in"].strip() == "obi") == (package == "obi")]


def read_bundled():
    records = []
    rec = None
    last = None
    for n, line in enumerate(read(BUNDLED).splitlines(), 1):
        if line.startswith("#"):
            continue
        if not line.strip():
            rec = None
            continue
        if line.startswith(" "):
            if rec is None or last is None:
                die("%s:%d: a continuation line with nothing to continue" % (BUNDLED, n))
            rec[last] += "\n" + line[1:]
            continue
        key, sep, value = line.partition(":")
        if not sep:
            die("%s:%d: expected key: value" % (BUNDLED, n))
        if rec is None:
            rec = {}
            records.append(rec)
        rec[key.strip()] = value.strip()
        last = key.strip()
    for r in records:
        for k in ("name", "version", "spdx", "status", "in", "what", "texts"):
            if k not in r:
                die("%s: the record %r has no %s" % (BUNDLED, r.get("name", "?"), k))
    return records


def bundled_text(ref, mods):
    if ref.startswith("repo:"):
        p = os.path.join(ROOT, ref[5:])
    elif ref.startswith("module:"):
        _, mod, name = ref.split(":", 2)
        if mod not in mods:
            die("bundled.txt: %s names a module that is not in the build" % ref)
        p = os.path.join(mods[mod]["dir"], name)
    else:
        p = os.path.join(TEXTS, ref)
    if not os.path.isfile(p):
        die("bundled.txt: the text %s does not exist" % ref)
    return read(p).rstrip("\n")


def mruby_version():
    for line in read(os.path.join(ROOT, "scripts", "ruby", "versions.env")).splitlines():
        if line.startswith("MRUBY_VERSION="):
            return line.split("=", 1)[1].strip()
    die("scripts/ruby/versions.env has no MRUBY_VERSION")


def obi_version():
    for line in read(os.path.join(ROOT, "scripts", "obi.versions")).splitlines():
        if line.startswith("OBI_VERSION="):
            return line.split("=", 1)[1].strip()
    die("scripts/obi.versions has no OBI_VERSION")


# --- check ----------------------------------------------------------------------------------------

def check(strict, allow_missing_ui):
    errors = []
    warnings = []
    cur, problems = current_inventory(allow_missing_ui)
    errors += problems
    inv = read_inventory()
    for key in sorted(set(cur) | set(inv)):
        a, b = cur.get(key), inv.get(key)
        label = "%s %s" % key
        if b is None:
            errors.append("%s %s is new (%s): review its licence, then run notices.py inventory" % (label, a[0], a[1]))
        elif a is None:
            if key[0] == "npm" and allow_missing_ui:
                continue
            errors.append("%s is in inventory.txt but no longer in the build: run notices.py inventory" % label)
        elif a[0] != b[0] or a[1] != b[1] or a[3] != b[3]:
            errors.append("%s changed: inventory has %s %s (%s), the build has %s %s (%s)" % (
                label, b[0], b[1], b[3], a[0], a[1], a[3]))
    for key, (version, spdx, status, programs) in sorted(inv.items()):
        permissive = is_permissive(spdx) if key[0] == "go" else npm_spdx_ok(spdx)
        if status == "ok" and not permissive:
            errors.append("%s %s is marked ok but its licence (%s) is not permissive" % (key[0], key[1], spdx))
        if status == "undecided":
            warnings.append("%s %s %s: %s (programs: %s) needs a decision" % (key[0], key[1], version, spdx, programs))
        if status not in ("ok", "accepted", "undecided"):
            errors.append("%s %s: unknown status %s" % (key[0], key[1], status))
    errors += linked_problems(linked_files())
    # bundled components
    mods = go_modules()
    for r in read_bundled():
        if r["status"] == "undecided":
            warnings.append("%s: %s needs a decision" % (r["name"], r["spdx"]))
        elif r["status"] != "ok":
            errors.append("%s: unknown status %s" % (r["name"], r["status"]))
        for ref in r["texts"].split("\n"):
            bundled_text(ref.strip(), mods)
        for f in r.get("check", "").split():
            if not os.path.exists(os.path.join(ROOT, f)):
                errors.append("%s: %s does not exist any more; update bundled.txt" % (r["name"], f))
        if r["name"] == "mruby" and r["version"] != mruby_version():
            errors.append("mruby is %s in scripts/ruby/versions.env but %s in bundled.txt (and the texts)" % (
                mruby_version(), r["version"]))
        if r["name"].startswith("OBI ") and r["version"] != obi_version():
            errors.append("OBI is %s in scripts/obi.versions but %s in bundled.txt (and the texts)" % (obi_version(), r["version"]))
    # the Debian copyright file must name the licences that bundled.txt uses
    for package, name in (("main", "copyright"), ("obi", "wei-obi.copyright")):
        cp = os.path.join(ROOT, "packaging", "deb", name)
        if os.path.exists(cp):
            text = read(cp)
            for r in bundled_for(package):
                for lic in re.split(r"\s+(?:AND|OR|WITH)\s+", r["spdx"]):
                    lic = lic.strip()
                    if lic and not lic.startswith("LicenseRef") and lic not in text:
                        errors.append("packaging/deb/%s does not mention %s (used by %s)" % (name, lic, r["name"]))
    for w in warnings:
        print("notices: NOT PERMISSIVE, undecided: " + w)
    for e in errors:
        print("notices: " + e, file=sys.stderr)
    if errors:
        sys.exit(1)
    if strict and warnings:
        print("notices: %d undecided licence(s) (--strict)" % len(warnings), file=sys.stderr)
        sys.exit(1)
    print("notices: ok (%d Go modules, %d npm packages, %d bundled components, %d undecided)" % (
        sum(1 for k in cur if k[0] == "go"), sum(1 for k in cur if k[0] == "npm"), len(read_bundled()), len(warnings)))


# --- generate --------------------------------------------------------------------------------------

def generate(out_path, no_ui=False, package="main"):
    """no_ui: the web UI has not been built (a package for tests only): leave the npm part out. package: main (wei) or obi (wei-obi)."""
    if package == "obi":
        no_ui = True  # the helper has no web UI
    cur, problems = current_inventory(no_ui)
    if problems:
        die("cannot write the notices:\n  " + "\n  ".join(problems))
    inv = read_inventory()
    if no_ui:
        inv = {k: v for k, v in inv.items() if k[0] != "npm"}
        cur = {k: v for k, v in cur.items() if k[0] != "npm"}
    if set(cur) != set(inv):
        die("inventory.txt is out of date (run notices.py check)")
    progs = PACKAGES[package]
    mods = {p: m for p, m in go_modules().items() if m["programs"] & progs}
    cur = {k: v for k, v in cur.items() if set(v[3].split(",")) & progs}
    goroot, goversion = go_root()
    bundled = bundled_for(package)
    o = []
    w = o.append
    rule = "-" * 79

    def heading(t):
        w(rule)
        w(t)
        w(rule)
        w("")

    if package == "obi":
        w("Third-party software in wei-obi")
        w("=" * 39)
        w("")
        w("This file reproduces the licences of the software that is compiled into the programs of")
        w("this package, or shipped with them:")
        w("")
        w("  wei-obi       the helper that runs OBI for containers (the Go standard library and the modules below)")
        w("  obi           OpenTelemetry eBPF Instrumentation, the release binary of the project (a separate program that")
        w("                this package installs as it is; the licences of what is compiled into it are in the folder")
        w("                obi/NOTICES beside this file, and the ones that matter beyond Apache-2.0 are reproduced here)")
        w("")
    else:
        w("Third-party software in wei")
        w("=" * 39)
        w("")
        w("This file reproduces the licences of the software that is compiled into the programs of")
        w("this package, or shipped with them:")
        w("")
        w("  weid          the daemon, which carries the guest agent and the web UI")
        w("  wei-agent     the guest agent (embedded in the daemon; run inside machines)")
        w("  wei           the Vagrant-compatible command line, with a built-in Ruby")
        w("  wei-tailscale the host program of the Tailscale feature (Tailscale's client library, tsnet)")
        w("  the screen viewer         Go compiled to WebAssembly, part of the web UI")
        w("")
    if package == "obi":
        w("It has three parts: the Go standard library; OBI (what it is, and the licence texts that matter")
        w("beyond the Apache License); the Go modules of the helper. Each is under its own licence.")
    else:
        w("It has four parts: the Go standard library and Go modules; the components that are not Go")
        w("modules (the Ruby interpreter, its C library, fonts, keymaps and protocol descriptions);")
        w("the npm packages of the web UI. Each is under its own licence. Where a notice below")
        w("names programs, those are the ones that contain it.")
    w("")
    n_go = sum(1 for k in cur if k[0] == "go")
    n_npm = sum(1 for k in cur if k[0] == "npm")
    w("%d Go modules, %d bundled components and %d npm packages are listed." % (n_go, len(bundled), n_npm))
    w("")
    w("Summary of the Go modules and npm packages, by licence")
    w("-" * 52)
    by = {}
    for (kind, name), (version, spdx, status, programs) in sorted(cur.items()):
        by.setdefault(spdx, []).append("%s %s" % (name, version))
    for spdx in sorted(by):
        w("  %s: %d" % (spdx, len(by[spdx])))
    w("")

    heading("Go standard library (%s)" % goversion)
    w(read(os.path.join(goroot, "LICENSE")).rstrip("\n"))
    patents = os.path.join(goroot, "PATENTS")
    if os.path.exists(patents):
        w("")
        w("[PATENTS]")
        w(read(patents).rstrip("\n"))
    w("")

    heading("Components that are not Go modules" if package != "obi" else "OBI")
    for r in bundled:
        w(rule)
        w("%s %s" % (r["name"], "" if r["version"] == "-" else r["version"]))
        w("licence: %s    in: %s" % (r["spdx"], r["in"]))
        w(rule)
        w("")
        w(r["what"])
        w("")
        if r.get("notice"):
            w(r["notice"])
            w("")
        for ref in r["texts"].split("\n"):
            ref = ref.strip()
            w("[%s]" % ref.split(":")[-1])
            w(bundled_text(ref, mods))
            w("")

    heading("Go modules")
    for path in sorted(mods):
        m = mods[path]
        files, spdx = module_licences(m["dir"], path)
        w(rule)
        w("%s %s" % (path, m["version"]))
        w("licence: %s    in: %s" % (spdx_text(spdx), ", ".join(sorted(m["programs"]))))
        w(rule)
        w("")
        for f in files:
            w("[%s]" % f)
            w(read(os.path.join(m["dir"], f)).rstrip("\n"))
            w("")
        if path in NO_LICENSE_FILE:
            _, src, nlines, text = NO_LICENSE_FILE[path]
            w("The module has no licence file. Its source files carry this header (%s):" % src)
            w("")
            w("\n".join(read(os.path.join(m["dir"], src)).split("\n")[:nlines]))
            w("")
            w("[Apache-2.0, as in the header]")
            w(read(os.path.join(TEXTS, text)).rstrip("\n"))
            w("")

    if package == "obi":
        no_ui = True
    else:
        heading("Web UI: npm packages")
    if package == "obi":
        pass
    elif no_ui:
        w("This build contains no web UI, so there are no JavaScript notices.")
    else:
        w("(as written by og build, which bundled them)")
        w("")
        w(read(UI_NOTICES).rstrip("\n"))
    w("")
    with open(out_path, "w", encoding="utf-8") as f:
        f.write("\n".join(o))


def verify(path, no_ui=False, package="main"):
    """Checks a finished notices file against the reviewed inventory and bundled.txt: every
    dependency is in it, with a licence text, and nothing says that a text is missing."""
    text = read(path)
    errors = []
    progs = PACKAGES[package]
    inv = {k: v for k, v in read_inventory().items() if set(v[3].split(",")) & progs}
    # Go modules: a heading "path version", the "licence:" line, then at least one [file] text.
    for (kind, name), (version, spdx, status, programs) in sorted(inv.items()):
        if kind == "go":
            m = re.search(r"(?m)^%s %s\nlicence: [^\n]*\n-+\n\n(.*?)(?=^-{79}\n|\Z)" % (
                re.escape(name), re.escape(version)), text, re.S)
            if not m:
                errors.append("go %s %s is not in the notices" % (name, version))
            elif len(norm(m.group(1))) < 200:
                errors.append("go %s %s has no licence text in the notices" % (name, version))
        elif not no_ui and ("\n%s %s (" % (name, version)) not in text:
            errors.append("npm %s %s is not in the notices" % (name, version))
    for r in bundled_for(package):
        i = text.find("\n%s %s\nlicence: " % (r["name"], "" if r["version"] == "-" else r["version"]))
        if i < 0:
            i = text.find("\n%s \nlicence: " % r["name"]) if r["version"] == "-" else -1
        if i < 0:
            errors.append("%s is not in the notices" % r["name"])
    for bad in ("(no licence file found", "no licence file found in the module"):
        if bad in text:
            errors.append("the notices say that a licence file is missing (%r)" % bad)
    if "Go standard library (go" not in text:
        errors.append("the Go standard library is not in the notices")
    for e in errors:
        print("notices: " + e, file=sys.stderr)
    if errors:
        sys.exit(1)
    print("notices: %s lists all %d dependencies and %d bundled components, each with its text" % (
        os.path.basename(path), len(inv), len(bundled_for(package))))


def main(argv):
    if len(argv) < 2:
        die(__doc__.split("\n\n")[0])
    cmd = argv[1]
    if cmd in ("generate", "verify"):
        package = "main"
        args = []
        a = argv[2:]
        i = 0
        while i < len(a):
            if a[i] == "--package" and i + 1 < len(a):
                package = a[i + 1]
                i += 1
            elif a[i].startswith("--package="):
                package = a[i].split("=", 1)[1]
            elif a[i] != "--no-ui":
                args.append(a[i])
            i += 1
        if package not in PACKAGES:
            die("unknown package %r (one of %s)" % (package, ", ".join(sorted(PACKAGES))))
        if len(args) != 1:
            die("usage: notices.py %s [--no-ui] [--package main|obi] %s" % (cmd, "OUTPUT" if cmd == "generate" else "FILE"))
        if cmd == "generate":
            generate(args[0], "--no-ui" in argv[2:], package)
        else:
            verify(args[0], "--no-ui" in argv[2:], package)
    elif cmd == "check":
        check("--strict" in argv[2:], "--no-ui" in argv[2:])
    elif cmd == "inventory":
        cur, problems = current_inventory(False)
        if problems:
            die("cannot write the inventory:\n  " + "\n  ".join(problems))
        write_inventory(cur, read_inventory())
        print("notices: wrote %s (%d entries)" % (os.path.relpath(INVENTORY, ROOT), len(cur)))
    else:
        die("unknown command " + cmd)


if __name__ == "__main__":
    main(sys.argv)
