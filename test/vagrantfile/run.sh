#!/bin/sh
# Runs the tests of internal/vagrantfile that need Ruby, in podman containers
# with several Ruby versions (the host needs no Ruby):
#
#   test/vagrantfile/run.sh                 all versions
#   test/vagrantfile/run.sh --update        rewrite testdata/*/golden.json and testdata/core/*.out, using Ruby 3.4
#   IMAGES="docker.io/library/ruby:3.4-slim" test/vagrantfile/run.sh
#   GO=/path/to/go test/vagrantfile/run.sh
#
# The images: Debian trixie's ruby (built here from Containerfile.debian) and
# the official ruby images for the oldest (2.7) and the newest (4.0) versions we
# support, and 3.4. Containers are named wei-test-vf-*, and removed
# afterwards. Exit status 1 if the tests fail with any version.
set -eu

here=$(cd "$(dirname "$0")" && pwd)
root=$(cd "$here/../.." && pwd)
update=""
if [ "${1:-}" = "--update" ]; then
	update="-update"
	shift
fi

GO=${GO:-"$root/.tools/go/bin/go"}
[ -x "$GO" ] || GO=$(command -v go)
export GOTOOLCHAIN=${GOTOOLCHAIN:-local}

debian_image=localhost/wei-test-vf-debian:trixie
# The golden files are made by Ruby 3.4 (--update runs only that one).
if [ -n "$update" ]; then
	IMAGES=${IMAGES:-"docker.io/library/ruby:3.4-slim"}
else
	IMAGES=${IMAGES:-"$debian_image docker.io/library/ruby:2.7-slim docker.io/library/ruby:3.4-slim docker.io/library/ruby:4.0-slim"}
fi

work=$(mktemp -d "${TMPDIR:-/tmp}/wei-test-vf.XXXXXX")
trap 'rm -rf "$work"' EXIT INT TERM

# A static test binary: the images have no Go.
(cd "$root" && CGO_ENABLED=0 "$GO" test -c -o "$work/vagrantfile.test" ./internal/vagrantfile)

case " $IMAGES " in
*" $debian_image "*)
	podman build -q -t "$debian_image" -f "$here/Containerfile.debian" "$here" >/dev/null
	;;
esac

failed=""
first=1
for image in $IMAGES; do
	name="wei-test-vf-$(echo "$image" | sed 's/.*[/]//' | tr -c 'a-zA-Z0-9\n' '-' | sed 's/-*$//')"
	mount="ro"
	args=""
	if [ -n "$update" ]; then
		if [ "$first" = 1 ]; then
			mount="rw"
			args="-test.run TestCorpus|TestCore -update"
		else
			args="-test.run NONE"
		fi
	fi
	first=0
	version=$(podman run --rm --name "$name" "$image" ruby -e 'print RUBY_VERSION')
	echo "=== $image (Ruby $version)"
	status=0
	podman run --rm --name "$name" \
		-v "$work/vagrantfile.test:/vagrantfile.test:ro,z" \
		-v "$root/internal/vagrantfile:/pkg:$mount,z" \
		-w /pkg "$image" /vagrantfile.test -test.v $args >"$work/out.txt" 2>&1 || status=$?
	grep -E '^(--- |    --- |PASS|FAIL|ok|panic)' "$work/out.txt" | grep -v '^    --- PASS' || true
	if [ "$status" != 0 ]; then
		cat "$work/out.txt"
		failed="$failed $image"
	else
		echo "passed: $(grep -c -- '--- PASS' "$work/out.txt") tests, skipped: $(grep -c -- '--- SKIP' "$work/out.txt")"
	fi
done

if [ -n "$failed" ]; then
	echo "FAILED with:$failed" >&2
	exit 1
fi
echo "all Ruby versions passed"
