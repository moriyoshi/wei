#!/bin/sh
# Fails if the daemon that would be shipped can run on a fake: it must not link
# the in-memory engine (internal/engine/enginetest), the headless screen the
# fakes use (internal/screen/screentest) or their wiring. Two checks, because
# each can be wrong alone: what the build says it links (go list), and what is
# in the binary itself (package paths survive -s -w in the function table).
#   usage: scripts/check-release.sh [path to weid]
set -eu
cd "$(dirname "$0")/.."
GO=${GO:-go}
bin=${1:-bin/weid}
bad='/internal/engine/enginetest|/internal/screen/screentest|/internal/incus/incustest|/internal/daemon/fakeengine|/internal/winbox/winboxtest|/internal/isoinspect/isoinspecttest'

if "$GO" list -deps -f '{{.ImportPath}}' ./cmd/weid | grep -E "$bad"; then
	echo "check-release: the daemon links a fake (above); build it without -tags fakeengine" >&2
	exit 1
fi
if [ -f "$bin" ]; then
	if grep -aE "wei($bad)" "$bin" >/dev/null 2>&1; then
		echo "check-release: $bin contains a fake engine or screen" >&2
		exit 1
	fi
else
	echo "check-release: $bin not found; only the dependency list was checked" >&2
fi
# Both guest agents are embedded in the daemon, and each is what it says it is:
# a Windows guest handed the Linux file (or an empty one) would fail at the
# first `up`, long after the package was built.
embed=internal/agent/embedded/bin
for f in wei-agent:ELF wei-agent.exe:MZ; do
	name=${f%%:*}; magic=${f##*:}
	if [ ! -s "$embed/$name" ]; then
		echo "check-release: $embed/$name is missing or empty; run make agent" >&2
		exit 1
	fi
	case $magic in
	ELF) want=$(printf '\177ELF') ;;
	MZ) want=MZ ;;
	esac
	if [ "$(head -c "${#want}" "$embed/$name")" != "$want" ]; then
		echo "check-release: $embed/$name is not a $magic executable" >&2
		exit 1
	fi
done
# The simulated tailnet (and Tailscale's own test control server it runs) is for
# the E2E runner only: no program that ships may link it, or the test package of
# the runner. The host program of the tailnet is checked as well as the daemon.
simbad='/internal/tailnetsim|/internal/e2e|tailscale.com/tstest|tailscale.com/tsnet/example'
for pkg in ./cmd/weid ./cmd/wei-agent ./cmd/wei ./cmd/wei-tailscale; do
	[ -d "$pkg" ] || continue
	if "$GO" list -deps -f '{{.ImportPath}}' "$pkg" | grep -E "$simbad"; then
		echo "check-release: $pkg links the test tailnet (above); it belongs to the E2E runner only" >&2
		exit 1
	fi
done
for b in "$bin" bin/wei-tailscale; do
	if [ -f "$b" ] && grep -aE "wei(/internal/tailnetsim|/internal/e2e)|tailscale.com/tstest" "$b" >/dev/null 2>&1; then
		echo "check-release: $b contains the test tailnet" >&2
		exit 1
	fi
done
echo "check-release: ok"
