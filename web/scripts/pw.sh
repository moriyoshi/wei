#!/bin/sh
# Runs Playwright inside the Playwright image, for machines without browsers of their own.
# Usage: scripts/pw.sh [playwright args]   (from web/)
set -e
cd "$(dirname "$0")/.."
# The mock daemon forwards screen channels to a scripted SPICE server; it is built here, where Go is.
if [ ! -x .screen-mock/serve ] || [ ! -x .screen-mock/perfdesk ] || [ -n "$(find ../internal/screen -newer .screen-mock/serve -name '*.go' 2>/dev/null | head -n 1)" ]; then
  sh scripts/screen-mock.sh || echo "pw.sh: the screen mock could not be built; the screen tests will fail" >&2
fi
exec podman run --rm --name "ipw-web-$$" --init --ipc=host --userns=keep-id -v "$PWD:/work" -w /work \
  -e HOME=/tmp -e MOCK_SPEED="${MOCK_SPEED:-0.25}" ${E2E_PAINTER:+-e E2E_PAINTER=$E2E_PAINTER} ${PERF:+-e PERF=$PERF} ${PERF_PICTURE:+-e PERF_PICTURE=$PERF_PICTURE} ${PERF_JPEG:+-e PERF_JPEG=$PERF_JPEG} ${PERF_WORK:+-e PERF_WORK=$PERF_WORK} ${PERF_SECONDS:+-e PERF_SECONDS=$PERF_SECONDS} ${PERF_OUT:+-e PERF_OUT=$PERF_OUT} ${SHOTS_DIR:+-e SHOTS_DIR=$SHOTS_DIR} \
  ${E2E_STALE_OK:+-e E2E_STALE_OK=$E2E_STALE_OK} \
  mcr.microsoft.com/playwright:v1.66.0-noble npx playwright test "$@"
