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
bad='/internal/egress/fakeguest|/internal/egress/egresstest|/internal/engine/enginetest|/internal/screen/screentest|/internal/incus/incustest|/internal/daemon/fakeengine|/internal/winbox/winboxtest|/internal/isoinspect/isoinspecttest'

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
# The seam of the egress tests maps destinations to listeners of a test: only the daemon of the end-to-end tests has it.
# (the package of the end-to-end tests, make e2e-pkg, has it on purpose and says so with WEI_E2E_PACKAGE=1)
if [ -f "$bin" ] && [ "${WEI_E2E_PACKAGE:-}" != 1 ] && grep -a "WEI_EGRESS_TEST_ORIGINS_FILE" "$bin" >/dev/null 2>&1; then
	echo "check-release: $bin has the egress test seam (build tag egress_test)" >&2
	exit 1
fi
# The daemon of the end-to-end tests can serve Go's profiles on a loopback address (build tag egress_test).
if [ -f "$bin" ] && [ "${WEI_E2E_PACKAGE:-}" != 1 ] && grep -a "WEI_PPROF_ADDR" "$bin" >/dev/null 2>&1; then
	echo "check-release: $bin serves profiles (build tag egress_test)" >&2
	exit 1
fi
# The probe plugin answers what a test asks and means nothing: only the daemons of the end-to-end tests have it, and the program of the plugins
# that ships has no crash endpoint for the certs plugin either (build tag egress_test).
if [ -f "$bin" ] && [ "${WEI_E2E_PACKAGE:-}" != 1 ] && grep -a "wei-plugin/probe" "$bin" >/dev/null 2>&1; then
	echo "check-release: $bin has the probe plugin (build tag egress_test)" >&2
	exit 1
fi
# The same plugin with a box image comes with a catalogue entry of its own that only those daemons have.
if [ -f "$bin" ] && [ "${WEI_E2E_PACKAGE:-}" != 1 ] && grep -a "probe-image" "$bin" >/dev/null 2>&1; then
	echo "check-release: $bin has the catalogue entry of the probe plugin's image (build tag egress_test)" >&2
	exit 1
fi
# The OpenTelemetry test sink (internal/plugin/testsink) is the same kind of thing.
if [ -f "$bin" ] && [ "${WEI_E2E_PACKAGE:-}" != 1 ] && grep -a "wei-plugin/testsink" "$bin" >/dev/null 2>&1; then
	echo "check-release: $bin has the test sink plugin (build tag egress_test)" >&2
	exit 1
fi
if [ -s internal/plugin/builtin/bin/wei-plugin ] && [ "${WEI_E2E_PACKAGE:-}" != 1 ] && grep -a "wei-plugin/probe" internal/plugin/builtin/bin/wei-plugin >/dev/null 2>&1; then
	echo "check-release: the plugin program in internal/plugin/builtin/bin has the probe plugin (build tag egress_test): run make plugins" >&2
	exit 1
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
simbad='/internal/tailnetsim|/internal/e2e|tailscale.com/tstest|tailscale.com/tsnet/example|/internal/isolate/isolatetest'
for pkg in ./cmd/weid ./cmd/wei-agent ./cmd/wei ./cmd/wei-tailscale ./cmd/wei-isolate; do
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
