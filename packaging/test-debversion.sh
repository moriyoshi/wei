#!/bin/sh
# Tests packaging/debversion.sh: what it makes of the versions that a build can have, and that dpkg sorts the results as
# a release process needs (an untagged build below every release, a build after a release between it and the next).
# Needs dpkg, or podman to run it in a Debian container.
#
#   packaging/test-debversion.sh
set -eu

here=$(cd "$(dirname "$0")" && pwd)
conv=$here/debversion.sh
failures=0
fail() { echo "FAIL $*"; failures=$((failures + 1)); }

# expect INPUT OUTPUT
expect() {
    got=$("$conv" "$1") || { fail "debversion.sh '$1' failed"; return; }
    if [ "$got" = "$2" ]; then echo "ok   $1 -> $got"; else fail "$1 -> '$got', want '$2'"; fi
}

expect v0.4.0 0.4.0
expect 0.4.0 0.4.0
expect v10.20.30 10.20.30
expect v0.4.0-3-g1a2b3c4 0.4.0+3.g1a2b3c4
expect v0.4.0-3-g1a2b3c4-dirty 0.4.0+3.g1a2b3c4+dirty
expect v0.4.0-dirty 0.4.0+dirty
# A commit hash is not a release, even when it starts with a digit (it would sort above 0.4.0), or is all digits.
expect 2412581-dirty 0~2412581+dirty
expect 2412581 0~2412581
expect 1e5a8c0 0~1e5a8c0
expect abc1234-dirty 0~abc1234+dirty
expect dev 0~dev
expect v0.4 0~v0.4
expect v0.4.0-rc1 0~v0.4.0.rc1
expect 'weird name/1' 0~weird.name.1
# Its own output is accepted as input.
for v in 0.4.0 0.4.0+3.g1a2b3c4 0.4.0+dirty 0~2412581 0~2412581+dirty 0~dev1; do expect "$v" "$v"; done
if "$conv" '' 2>/dev/null; then fail "an empty version was accepted"; else echo "ok   an empty version is refused"; fi
if "$conv" 2>/dev/null; then fail "no version was accepted"; else echo "ok   no version is refused"; fi

# Every result is a version that Debian accepts, with no revision.
for v in v0.4.0 v0.4.0-3-g1a2b3c4-dirty 2412581-dirty dev 'weird name/1' v0.4.0-rc1; do
    out=$("$conv" "$v")
    printf '%s' "$out" | grep -Eq '^[0-9][A-Za-z0-9.+~]*$' || fail "$v -> '$out' has a character that is not for an upstream version"
done

# Order, as dpkg sees it: each version is below the next.
order="0~2412581 0~2412581+dirty 0~abc 0~dev 0.1.0 0.1.0+3.gabc 0.1.0+3.gabc+dirty 0.1.0+12.gabc 0.1.0+dirty 0.1.1 0.4.0 0.10.0 1.0.0"
check_order() {
    prev=
    for v in $order; do
        if [ -n "$prev" ]; then
            if dpkg_lt "$prev" "$v"; then echo "ok   $prev < $v"; else fail "$prev is not below $v"; fi
        fi
        prev=$v
    done
    # What the Makefile did before the script (a hash that starts with a digit, passed as it is), above every release:
    if dpkg_lt 2412581-dirty 0.4.0; then fail "the test cannot tell the old behaviour: 2412581-dirty is below 0.4.0"; else echo "ok   (the old 2412581-dirty is above 0.4.0: that is why the script exists)"; fi
    # And the ones this script makes from the same inputs are not.
    for pair in "2412581-dirty:v0.1.0" "abc1234:v0.1.0" "v0.4.0-3-g1a2b3c4:v0.4.1" "v0.4.0:v0.4.0-3-g1a2b3c4"; do
        a=$("$conv" "${pair%%:*}") b=$("$conv" "${pair#*:}")
        if dpkg_lt "$a" "$b"; then echo "ok   ${pair%%:*} ($a) is below ${pair#*:} ($b)"; else fail "${pair%%:*} ($a) is not below ${pair#*:} ($b)"; fi
    done
}

if command -v dpkg >/dev/null 2>&1; then
    dpkg_lt() { dpkg --compare-versions "$1" lt "$2"; }
    check_order
elif command -v podman >/dev/null 2>&1; then
    # One container for all comparisons: it reads "A B" pairs and prints the ones that are not A < B.
    dpkg_lt() { echo "$1 $2" >>"$pairs"; true; }
    pairs=$(mktemp)
    trap 'rm -f "$pairs"' EXIT INT TERM
    check_order >/dev/null
    bad=$(podman run --rm --network=none -i docker.io/library/debian:trixie-slim sh -c \
        'while read a b; do dpkg --compare-versions "$a" lt "$b" || echo "$a $b"; done' <"$pairs")
    # The one pair that must NOT be ordered is reported by the loop above; anything else listed is a failure.
    [ "$bad" = "2412581-dirty 0.4.0" ] || fail "in the Debian container these pairs are not ordered as expected: $bad"
else
    fail "neither dpkg nor podman is available"
fi

if [ "$failures" -ne 0 ]; then echo "test-debversion.sh: $failures check(s) failed"; exit 1; fi
echo "test-debversion.sh: all checks passed"
