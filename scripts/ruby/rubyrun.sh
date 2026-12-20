#!/bin/sh
# Runs a Ruby file with the official Ruby of a version in a podman container, to see
# what Ruby itself does:   scripts/ruby/rubyrun.sh 3.4 file.rb [args]
set -eu
v=$1
f=$2
shift 2
d=$(cd "$(dirname "$f")" && pwd)
exec podman run --rm --name "wei-test-vf-run-$$" -v "$d:$d:ro,z" -w "$d" \
	"docker.io/library/ruby:$v-slim" ruby "$d/$(basename "$f")" "$@"
