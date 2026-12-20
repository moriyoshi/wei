#!/bin/sh
# Runs the tests of internal/vagrantcli that read real Vagrantfiles, in podman
# containers with several Ruby versions (the host needs no Ruby). They start the
# daemon with the fake engine inside the test, so no Incus is needed.
#
#   test/vagrantcli/run.sh                 all versions
#   IMAGES="docker.io/library/ruby:3.4-slim" test/vagrantcli/run.sh
#   GO=/path/to/go test/vagrantcli/run.sh
#   RUN=RealInit test/vagrantcli/run.sh     a subset (-test.run)
#
# Every Ruby image runs twice: with the built-in Ruby (the default) and with WEI_RUBY=host;
# NORUBY_IMAGE (Debian with no Ruby) runs once, with the built-in Ruby only.
#
# The images are the ones of test/vagrantfile/run.sh: Debian trixie's ruby (built
# from test/vagrantfile/Containerfile.debian) and the official ruby images for the
# oldest (2.7) and newest (4.0) versions the loader supports. Containers are
# named wei-test-cli-*, and removed afterwards. Exit status 1 if the
# tests fail with any version.
set -eu

here=$(cd "$(dirname "$0")" && pwd)
root=$(cd "$here/../.." && pwd)

GO=${GO:-"$root/.tools/go/bin/go"}
[ -x "$GO" ] || GO=$(command -v go)
export GOTOOLCHAIN=${GOTOOLCHAIN:-local}

debian_image=localhost/wei-test-vf-debian:trixie
IMAGES=${IMAGES:-"$debian_image docker.io/library/ruby:2.7-slim docker.io/library/ruby:4.0-slim"}
# An image with no Ruby at all: the built-in Ruby must do everything.
NORUBY_IMAGE=${NORUBY_IMAGE:-docker.io/library/debian:trixie-slim}
RUN=${RUN:-Real}

work=$(mktemp -d "${TMPDIR:-/tmp}/wei-test-cli.XXXXXX")
trap 'rm -rf "$work"' EXIT INT TERM

# A static test binary: the images have no Go.
(cd "$root" && CGO_ENABLED=0 "$GO" test -c -o "$work/vagrantcli.test" ./internal/vagrantcli)

case " $IMAGES " in
*" $debian_image "*)
	podman build -q -t "$debian_image" -f "$root/test/vagrantfile/Containerfile.debian" "$root/test/vagrantfile" >/dev/null
	;;
esac

failed=""
# one image and one mode: the name of the interpreter variable's value ("" is the default)
runone() {
	image=$1
	mode=$2
	name="wei-test-cli-$(echo "$image" | sed 's/.*[/]//' | tr -c 'a-zA-Z0-9\n' '-' | sed 's/-*$//')"
	if podman run --rm --name "$name" "$image" ruby -e 'print RUBY_VERSION' >"$work/version.txt" 2>/dev/null; then
		version="Ruby $(cat "$work/version.txt")"
	else
		version="no Ruby"
	fi
	echo "=== $image ($version, WEI_RUBY=${mode:-builtin})"
	status=0
	podman run --rm --name "$name" -e "WEI_RUBY=$mode" \
		-v "$work/vagrantcli.test:/vagrantcli.test:ro,z" \
		-w /tmp "$image" /vagrantcli.test -test.v -test.run "$RUN" >"$work/out.txt" 2>&1 || status=$?
	grep -E '^(--- |    --- |PASS|FAIL|ok|panic)' "$work/out.txt" | grep -v '^    --- PASS' || true
	if [ "$status" != 0 ]; then
		cat "$work/out.txt"
		failed="$failed $image/${mode:-builtin}"
	elif grep -q -- '--- SKIP' "$work/out.txt"; then
		echo "tests were skipped inside the container" >&2
		failed="$failed $image/${mode:-builtin}"
	else
		echo "passed: $(grep -c -- '--- PASS' "$work/out.txt") tests"
	fi
}

for image in $IMAGES; do
	runone "$image" ""
	runone "$image" host
done
if [ -n "$NORUBY_IMAGE" ]; then
	runone "$NORUBY_IMAGE" ""
fi

if [ -n "$failed" ]; then
	echo "FAILED with:$failed" >&2
	exit 1
fi
echo "all Ruby versions passed"
