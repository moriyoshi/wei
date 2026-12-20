#!/bin/bash
# Tests the notices script on altered copies of the inventory: a new, a removed and a
# changed dependency, a licence that is not permissive marked ok, and a finished
# notices file with a text cut out must each be refused. Needs the Go module cache and
# the built web UI, like `notices.py check`.
set -eu
here=$(cd "$(dirname "$0")" && pwd)
py() { python3 -I "$here/notices.py" "$@"; }
work=$(mktemp -d "${TMPDIR:-/tmp}/wei-notices.XXXXXX")
trap 'rm -rf -- "$work"' EXIT
fail=0
expect() { # expect pass|fail "what" command...
    want=$1; what=$2; shift 2
    if "$@" >"$work/out" 2>&1; then got=pass; else got=fail; fi
    if [ "$got" = "$want" ]; then echo "ok   $what"; else echo "FAIL $what (wanted $want)"; sed 's/^/       /' "$work/out" | head; fail=1; fi
}
inv=$here/inventory.txt
expect pass "the committed inventory is up to date" py check
export NOTICES_INVENTORY=$work/inv.txt

grep -v "$(printf 'go\tgithub.com/google/uuid\t')" "$inv" >"$work/inv.txt"
expect fail "a dependency that is not in the inventory is refused" py check

cp "$inv" "$work/inv.txt"; printf 'go\texample.com/gone\tv1.0.0\tMIT\tok\tdaemon\n' >>"$work/inv.txt"
expect fail "a dependency that is gone from the build is refused" py check

sed "s|^\(go\tgithub.com/google/uuid\t\)v1.6.0|\1v1.5.0|" "$inv" >"$work/inv.txt"
expect fail "a changed version is refused" py check

sed "s|^\(go\tgithub.com/google/uuid\t[^\t]*\t\)BSD-3-Clause|\1MIT|" "$inv" >"$work/inv.txt"
expect fail "a changed licence is refused" py check

sed "s|^\(go\tgithub.com/google/uuid\t[^\t]*\t\)BSD-3-Clause\tok|\1GPL\tok|" "$inv" >"$work/inv.txt"
expect fail "a licence that is not permissive and is marked ok is refused" py check

expect pass "filepath-securejoin: our files are BSD-3-Clause, and one under MPL-2.0 or without a licence line is refused" \
    python3 -I - "$here/notices.py" "$work" <<'PY'
import importlib.util, os, sys
spec = importlib.util.spec_from_file_location("notices", sys.argv[1]); n = importlib.util.module_from_spec(spec); spec.loader.exec_module(n)
mod = "github.com/cyphar/filepath-securejoin"
files = n.linked_files()
assert len(files) >= 3 and all(f[0] == mod for f in files), files
assert n.linked_problems(files) == []
mpl = os.path.join(n.go_modules()[mod]["dir"], "pathrs-lite", "open.go")
assert len(n.linked_problems(files + [(mod, mpl)])) == 1
bare = os.path.join(sys.argv[2], "bare.go"); open(bare, "w").write("package x\n")
assert len(n.linked_problems([(mod, bare)])) == 1
PY

cp "$inv" "$work/inv.txt"
py generate "$work/notices.txt" >/dev/null
expect pass "a finished notices file passes verify" py verify "$work/notices.txt"
python3 -I - "$work/notices.txt" "$work/cut.txt" <<'PY'
import re, sys
t = open(sys.argv[1]).read()
i = t.index("\ngithub.com/google/uuid v")
j = t.index("-" * 79, i + 100)           # the end of the heading
k = t.index("-" * 79 + "\n", j + 80)      # the next heading
open(sys.argv[2], "w").write(t[:j + 80] + "\n" + t[k:])
PY
expect fail "a finished file without a module's licence text fails verify" py verify "$work/cut.txt"
sed 's/^name: mruby$/name: mruby (gone)/' "$here/bundled.txt" >"$work/bundled.txt"
expect fail "a finished file that lacks a bundled component fails verify (names differ)" sh -c "NOTICES_BUNDLED=$work/bundled.txt python3 -I '$here/notices.py' verify '$work/notices.txt'"

# The Tailscale host program is in the one package: its modules are in the notices, and its web client (JavaScript and font) is not.
expect pass "the notices name tailscale.com and wireguard-go (the host program is in the package)" sh -c "grep -q '^tailscale.com v' '$work/notices.txt' && grep -q 'tailscale/wireguard-go' '$work/notices.txt'"
expect pass "Tailscale's web client (its JavaScript and font) is not in the notices or the inventory: the program is built without it" sh -c "! grep -qi 'web-client-prebuilt' '$work/notices.txt' '$inv'"
exit $fail
