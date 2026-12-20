#!/bin/sh
# Turns the version the build was given (the Makefile's VERSION: `git describe --tags --always --dirty`, or "dev") into
# the version of the Debian packages, and prints it. The packages (packaging/deb/build.sh), the
# WSL image that holds both, and the Makefile all use this one script, so they agree.
#
#   packaging/debversion.sh v0.4.0                 0.4.0                        a release
#   packaging/debversion.sh v0.4.0-3-g1a2b3c4      0.4.0+3.g1a2b3c4             after 0.4.0, before 0.4.1
#   packaging/debversion.sh v0.4.0-3-g1a2b3c4-dirty  0.4.0+3.g1a2b3c4+dirty
#   packaging/debversion.sh 2412581-dirty          0~2412581+dirty              no tag: below every release
#   packaging/debversion.sh dev                    0~dev
#
# A version is a release only when it looks like vX.Y.Z (the v is optional), alone or followed by what `git describe` adds
# (-N-gHASH, -dirty). Anything else, such as a bare commit hash that happens to start with a digit (2412581), is a build
# without a tag: "0~" in front makes it sort below 0.1.0, and so below every release. Without the rule, such a hash
# would be a version above all of them (2412581 > 0.4.0). The "~" sorts before the end of the string too, so 0~2412581 is
# below 0~2412581+dirty. A hyphen would start the Debian revision, so none is left in the result.
#
# The output of this script is accepted as its own input (the Makefile passes the result to the build scripts, which run
# this once more).
set -eu

[ $# -eq 1 ] && [ -n "$1" ] || { echo "usage: debversion.sh VERSION" >&2; exit 2; }
v=$1

# Already a Debian version of the two forms made here.
if printf '%s' "$v" | grep -Eq '^([0-9]+\.[0-9]+\.[0-9]+(\+[0-9]+\.g[0-9a-f]+)?|0~[A-Za-z0-9.]+)(\+dirty)?$'; then
    printf '%s\n' "$v"
    exit 0
fi

dirty=
case $v in
    *-dirty) dirty=+dirty; v=${v%-dirty} ;;
esac

if printf '%s' "$v" | grep -Eq '^v?[0-9]+\.[0-9]+\.[0-9]+(-[0-9]+-g[0-9a-f]+)?$'; then
    v=${v#v}
    case $v in
        *-*) base=${v%%-*}; rest=${v#*-}; v="$base+${rest%%-*}.${rest#*-}" ;;
    esac
    printf '%s%s\n' "$v" "$dirty"
    exit 0
fi

# Not a release: only letters, digits and dots stay (Debian allows more, but a hyphen would be a revision).
clean=$(printf '%s' "$v" | tr -c 'A-Za-z0-9.\n' '.')
printf '0~%s%s\n' "$clean" "$dirty"
