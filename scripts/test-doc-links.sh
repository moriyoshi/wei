#!/bin/bash
# Tests scripts/check-doc-links.py: the repository passes, and each kind of fault
# that it is meant to find makes it fail. Needs only python3.
#
#   scripts/test-doc-links.sh
set -uo pipefail
here=$(cd "$(dirname "$0")" && pwd)
root=$(dirname "$here")
tool=$here/check-doc-links.py
work=$(mktemp -d "${TMPDIR:-/tmp}/doc-links-test.XXXXXX")
trap 'rm -rf -- "$work"' EXIT INT TERM
failures=0
ok() { echo "ok   $1"; }
bad() { echo "FAIL $1"; failures=$((failures + 1)); }

# The repository itself.
if python3 -I "$tool" --root "$root" >"$work/out" 2>&1; then ok "the repository has no dead link"; else bad "the repository has a dead link"; cat "$work/out"; fi

fresh() { # fresh: a small tree that passes
    rm -rf "$work/t"
    mkdir -p "$work/t/docs" "$work/t/.agents/docs"
    printf '# One\n\n## Part two\n\nSee [two](two.md#a-heading) and [here](#part-two).\n' >"$work/t/docs/one.md"
    printf '# Two\n\n## A heading\n\n```\n[not a link](nowhere.md)\n```\n' >"$work/t/docs/two.md"
    printf '# Note\n\nSee [one](../../docs/one.md#part-two).\n' >"$work/t/.agents/docs/note.md"
}
fails() { # fails "what" ...: the tool must exit 1 and mention the text
    local what=$1 text=$2
    if python3 -I "$tool" --root "$work/t" >"$work/out" 2>&1; then
        bad "$what: the check passed"
    elif grep -qF -- "$text" "$work/out"; then ok "$what"
    else bad "$what: failed, but without saying '$text'"; cat "$work/out"; fi
}

fresh
if python3 -I "$tool" --root "$work/t" >"$work/out" 2>&1; then ok "a good tree passes (and links in code are ignored)"; else bad "a good tree fails"; cat "$work/out"; fi

fresh; printf '\n[gone](missing.md)\n' >>"$work/t/docs/one.md"
fails "a dead file link is found" "missing.md"

fresh; printf '\n[gone](two.md#no-such-heading)\n' >>"$work/t/docs/one.md"
fails "a dead anchor in another file is found" "no-such-heading"

fresh; printf '\n[gone](#no-such-part)\n' >>"$work/t/docs/one.md"
fails "a dead anchor in the same file is found" "no-such-part"

fresh; printf '\n[note](../.agents/docs/note.md)\n' >>"$work/t/docs/one.md"
fails "a link from docs/ into .agents is found" ".agents"

fresh; printf '\n[up](../README.md)\n' >"$work/t/docs/x.md"; : >"$work/t/README.md"
fails "a link from docs/ out of docs/ is found" "leaves docs"

fresh; printf '\n![a picture](images/web-ui/gone.png)\n' >>"$work/t/docs/x.md"
fails "a picture that is not there is found" "gone.png"

fresh; mkdir -p "$work/t/docs/images"; : >"$work/t/docs/images/ok.png"; printf '\n![a picture](images/ok.png)\n' >>"$work/t/docs/x.md"
if python3 -I "$tool" --root "$work/t" >"$work/out" 2>&1; then ok "a picture that is there passes"; else bad "a picture that is there fails"; cat "$work/out"; fi

fresh; printf '\n![out](../README.png)\n' >>"$work/t/docs/x.md"; : >"$work/t/README.png"
fails "a picture from outside docs/ is found" "leaves docs"

fresh; printf '\n[gone](../../docs/nothing.md)\n' >>"$work/t/.agents/docs/note.md"
fails "a dead link in .agents/docs is found" "nothing.md"

# The installed folder.
fresh; mkdir -p "$work/inst"; cp "$work/t/docs/"*.md "$work/inst/"
if python3 -I "$tool" --shipped "$work/inst" >"$work/out" 2>&1; then ok "an installed folder passes"; else bad "an installed folder fails"; cat "$work/out"; fi
printf '\n[repo](../api/openapi.yaml)\n' >>"$work/inst/one.md"
if python3 -I "$tool" --shipped "$work/inst" >"$work/out" 2>&1; then bad "a link out of the installed folder passed"; else ok "a link out of the installed folder is found"; fi

[ "$failures" -eq 0 ] && echo "all passed" || { echo "$failures failed"; exit 1; }
