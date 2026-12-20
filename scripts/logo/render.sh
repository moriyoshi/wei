#!/bin/sh
# Renders the logo's pictures (see render.mjs) in the Playwright container, so no browser is needed on the machine.
set -e
root=$(cd "$(dirname "$0")/../.." && pwd)
exec podman run --rm --userns=keep-id -v "$root:/repo" -w /repo/web -e HOME=/tmp \
  mcr.microsoft.com/playwright:v1.66.0-noble node /repo/scripts/logo/render.mjs /repo
