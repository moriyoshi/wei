#!/bin/sh
# The screen client against a real QEMU with SPICE, in podman, with no KVM (QEMU emulates the CPU, so the
# guest boots in a minute or two):
#
#   test/screen/qemu.sh text              a text console: typing, a JIS keyboard's extra keys, the draw operations
#   test/screen/qemu.sh x                 Xorg and spice-vdagent: typing, the pointer, resize, clipboard
#   test/screen/qemu.sh x jp              the same with a Japanese keyboard layout in the guest
#   test/screen/qemu.sh x us -g clipboard Playwright arguments after the layout are passed on
#   QEMU_DIAG="xrandr%%ps aux" test/screen/qemu.sh x -g diagnosis   types commands into the guest, prints the answers
#
# QEMU is Debian's qemu-system-x86 in the image localhost/wei-test-client-qemu (built from
# test/screen/qemu/ on first use; `QEMU_REBUILD=1` builds it again). The page is the real ScreenView in
# Chromium (Playwright's image, as browser.sh), its channel URL forwarded byte for byte to QEMU's SPICE
# port by the test server. The guest tells the test what it received on its serial port.
# Containers are named wei-test-client-qemu-* and -pwq-*; the script removes only those. One at a
# time, under build/heavy.lock.
set -eu

here=$(cd "$(dirname "$0")" && pwd)
root=$(cd "$here/../.." && pwd)
cd "$root"
flavour=${1:-text}
[ $# -gt 0 ] && shift
keymap=us
if [ $# -gt 0 ]; then
	case "$1" in -*) ;; *) keymap=$1; shift ;; esac
fi
case "$flavour" in text | x) ;; *) echo "usage: qemu.sh text|x [layout] [playwright arguments]" >&2; exit 2 ;; esac

[ -n "${SCREEN_LOCKED:-}" ] || exec env SCREEN_LOCKED=1 flock "$root/build/heavy.lock" "$0" "$flavour" "$keymap" "$@"

GO=${GO:-"$root/.tools/go/bin/go"}
[ -x "$GO" ] || GO=$(command -v go)
export GOTOOLCHAIN=${GOTOOLCHAIN:-local}
PATH="$(dirname "$GO"):$PATH"

image=localhost/wei-test-client-qemu:latest
if [ -n "${QEMU_REBUILD:-}" ] || ! podman image exists "$image"; then
	podman build -q -t "$image" -f "$here/qemu/Containerfile" "$here/qemu"
fi

/usr/bin/make screen
(cd web && npx vite build -c vite.screen.config.ts)
CGO_ENABLED=0 "$GO" build -o web/.screen-test-serve ./internal/screen/scriptspice/serve

out="$root/build/screen-qemu-$flavour"
mkdir -p "$out"
qname=wei-test-client-qemu-$$
trap 'podman rm -f "$qname" >/dev/null 2>&1 || true' EXIT INT TERM
podman run -d --name "$qname" --network host -v "$out:/qemu-out" "$image" run-qemu.sh "$flavour" "$keymap" >/dev/null

podman run --rm --name "wei-test-client-pwq-$$" --init --ipc=host --userns=keep-id --network host \
	-v "$root/web:/work" -v "$out:/qemu-out:ro" -w /work -e HOME=/tmp -e QEMU_FLAVOUR="$flavour" -e QEMU_KEYMAP="$keymap" \
	${SCREEN_DEBUG:+-e SCREEN_DEBUG=1} ${QEMU_DIAG:+-e "QEMU_DIAG=$QEMU_DIAG"} \
	mcr.microsoft.com/playwright:v1.66.0-noble npx playwright test -c playwright.qemu.config.ts "$@"
