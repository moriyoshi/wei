#!/usr/bin/env python3
"""Licence notices of the store program wei-logd, which the package wei ships (usr/libexec/wei/wei-logd): what is compiled into it.

    python3 -I packaging/imbh/notices.py generate NATIVE_DIR OUTPUT   write THIRD_PARTY_NOTICES.txt
    python3 -I packaging/imbh/notices.py verify FILE                   is a finished file complete

What goes in:
  * the Go standard library and every Go module that the program links (go list -deps in logd/, tags netgo
    and osusergo), each with its licence file from the module cache; a module without a licence file fails
    the build;
  * the files the native package (packaging/imbh/out/native) carries: IMBH's own licence and the list of the
    Rust crates it may link with their texts (IMBH's THIRD-PARTY-NOTICES.txt, cargo-about), and the three files
    that bao writes for its start-up code (PureGo, the Go runtime, bao's own notice);
  * a note on libgcc and zstd, which are inside the Rust code.

Environment: GO (the go command; default .tools/go/bin/go of the repository, else go). Python 3, standard library.
"""
import os
import subprocess
import sys

HERE = os.path.dirname(os.path.abspath(__file__))
ROOT = os.path.normpath(os.path.join(HERE, "..", ".."))
LOGD = os.path.join(ROOT, "logd")
OWN = ("github.com/moriyoshi/wei", "github.com/moriyoshi/wei/logd", "imbhnative")
RULE = "=" * 78

NATIVE_FILES = [
    ("LICENSE-IMBH.txt", "IMBH (Apache License 2.0), the database inside the program"),
    ("THIRD-PARTY-NOTICES-IMBH.txt", "The Rust crates of IMBH, with their licences (IMBH's own list, made with cargo-about; it names every crate that may be linked, which is more than one build links)"),
    ("LICENSE-PUREGO.txt", "PureGo (Apache License 2.0): the start-up code that bao writes is derived from it"),
    ("LICENSE-GO.txt", "The Go runtime (BSD-3-Clause): the start-up code that bao writes is derived from it"),
    ("NOTICE-BAO-BOOTSTRAP.txt", "bao: the notice for its start-up code"),
]
REQUIRED = ["Go standard library", "IMBH", "PureGo", "DataFusion", "libgcc", "zstd"]


def go_cmd():
    if os.environ.get("GO"):
        return os.environ["GO"]
    p = os.path.join(ROOT, ".tools", "go", "bin", "go")
    return p if os.path.exists(p) else "go"


def licence_file(d):
    names = sorted(os.listdir(d))
    found = [n for n in names if n.upper().split(".")[0] in ("LICENSE", "LICENCE", "COPYING", "NOTICE", "COPYRIGHT") or n.upper().startswith(("LICENSE", "LICENCE", "COPYING", "NOTICE"))]
    return [n for n in found if os.path.isfile(os.path.join(d, n))]


def go_modules():
    env = dict(os.environ, CGO_ENABLED="0", GOOS="linux", GOARCH="amd64", GOTOOLCHAIN="local")
    out = subprocess.run([go_cmd(), "list", "-deps", "-tags", "netgo osusergo", "-f",
                          "{{with .Module}}{{.Path}} {{.Version}} {{.Dir}}{{end}}", "."],
                         cwd=LOGD, env=env, check=True, capture_output=True, text=True).stdout
    mods = {}
    for line in out.splitlines():
        parts = line.split(" ", 2)
        if len(parts) == 3 and parts[0] not in OWN:
            mods[parts[0]] = (parts[1], parts[2])
    return mods


def goroot():
    env = dict(os.environ, GOTOOLCHAIN="local")
    return subprocess.run([go_cmd(), "env", "GOROOT"], env=env, check=True, capture_output=True, text=True).stdout.strip()


def read(p):
    with open(p, encoding="utf-8", errors="replace") as f:
        return f.read().rstrip("\n")


def generate(native, out):
    parts = []
    parts.append("Licence notices of wei-logd (the package wei-logs)\n"
                 "\nThe program is a Go program that calls IMBH, a Rust library, through code that bao\n"
                 "generates (no cgo). Everything below is compiled into it. wei's own code is\n"
                 "under the Apache License 2.0 (the file LICENSE).\n"
                 "\nlibgcc (the GCC runtime, linked statically into the Rust code) is under the GNU GPL with the\n"
                 "GCC Runtime Library Exception, which allows this; zstd (C code, inside the zstd-sys crate) is\n"
                 "BSD-3-Clause; both are listed with the Rust crates below. The program uses the C library of the\n"
                 "system (glibc, LGPL), as a shared library.\n")
    parts.append(RULE + "\nGo standard library\n" + RULE + "\n" + read(os.path.join(goroot(), "LICENSE")))
    mods = go_modules()
    missing = []
    for path in sorted(mods):
        ver, d = mods[path]
        files = licence_file(d)
        if not files:
            missing.append(path)
            continue
        text = "\n\n".join("--- %s ---\n%s" % (f, read(os.path.join(d, f))) for f in files)
        parts.append(RULE + "\nGo module %s %s\n" % (path, ver) + RULE + "\n" + text)
    if missing:
        sys.exit("notices.py: no licence file for the Go module(s): " + ", ".join(missing))
    for name, what in NATIVE_FILES:
        p = os.path.join(native, name)
        if not os.path.isfile(p):
            sys.exit("notices.py: %s is not in %s (the native files are too old: build-native.sh puts it there)" % (name, native))
        parts.append(RULE + "\n%s\n(%s)\n" % (name, what) + RULE + "\n" + read(p))
    with open(out, "w", encoding="utf-8") as f:
        f.write("\n\n".join(parts) + "\n")
    print("notices.py: %d Go modules, %d native files" % (len(mods), len(NATIVE_FILES)), file=sys.stderr)


def verify(path):
    text = read(path)
    low = text.lower()
    bad = [w for w in REQUIRED if w.lower() not in low]
    if bad:
        sys.exit("notices.py: the notices do not mention: " + ", ".join(bad))
    if "Apache License" not in text or "BSD" not in text and "Redistribution and use" not in text:
        sys.exit("notices.py: the notices lack the Apache or BSD texts")
    if len(text) < 200000:
        sys.exit("notices.py: the notices are too short (%d bytes) to hold IMBH's crates" % len(text))
    print("notices.py: ok (%d bytes)" % len(text))


if __name__ == "__main__":
    if len(sys.argv) == 4 and sys.argv[1] == "generate":
        generate(sys.argv[2], sys.argv[3])
    elif len(sys.argv) == 3 and sys.argv[1] == "verify":
        verify(sys.argv[2])
    else:
        sys.exit(__doc__)
