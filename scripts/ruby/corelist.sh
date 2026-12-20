#!/bin/sh
# Regenerates internal/vagrantfile/corelist.txt: the union of what the core
# classes of CRuby 2.7, 3.4 and 4.0 have (see corelist.rb). Needs podman and network.
set -eu
root=$(cd "$(dirname "$0")/../.." && pwd)
tmp=$(mktemp -d "${TMPDIR:-/tmp}/wei-corelist.XXXXXX")
trap 'rm -rf "$tmp"' EXIT INT TERM
for v in 2.7 3.4 4.0; do
	podman run --rm --name "wei-corelist-$v" -v "$root/scripts/ruby/corelist.rb:/corelist.rb:ro,z" \
		"docker.io/library/ruby:$v-slim" ruby /corelist.rb >"$tmp/$v.txt"
done
LC_ALL=C sort -u "$tmp"/*.txt >"$root/internal/vagrantfile/corelist.txt"
wc -l "$root/internal/vagrantfile/corelist.txt"
