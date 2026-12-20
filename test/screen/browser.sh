#!/bin/sh
# The browser tests of web/src/screen: the real ScreenView, its worker and the Go/WebAssembly client in
# Chromium, against a scripted SPICE server behind the daemon's channel URL (internal/screen/scriptspice).
#
#   test/screen/browser.sh                      all tests
#   test/screen/browser.sh -g keyboard          Playwright arguments are passed on
#
# Needs podman (Chromium runs in the Playwright image, as web/scripts/pw.sh does; nothing opens on your screen)
# and web/node_modules (npm ci in web/). The container is named wei-test-client-pw-*.
set -eu

here=$(cd "$(dirname "$0")" && pwd)
root=$(cd "$here/../.." && pwd)
GO=${GO:-"$root/.tools/go/bin/go"}
[ -x "$GO" ] || GO=$(command -v go)
export GOTOOLCHAIN=${GOTOOLCHAIN:-local}
PATH="$(dirname "$GO"):$PATH"

cd "$root"
/usr/bin/make screen
(cd web && npx vite build -c vite.screen.config.ts)
CGO_ENABLED=0 "$GO" build -o web/.screen-test-serve ./internal/screen/scriptspice/serve

name=wei-test-client-pw-$$
exec flock "$root/build/medium.lock" podman run --rm --name "$name" --init --ipc=host --userns=keep-id --network host \
	-v "$root/web:/work" -w /work -e HOME=/tmp ${SCREEN_DEBUG:+-e SCREEN_DEBUG=1} \
	mcr.microsoft.com/playwright:v1.66.0-noble npx playwright test -c playwright.screen.config.ts "$@"
