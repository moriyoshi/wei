#!/bin/sh
# Builds the scripted SPICE server that the mock daemon forwards screen channels to
# (internal/screen/scriptspice/serve) into web/.screen-mock/serve. Static, so it also runs
# inside the Playwright image. Needs Go: .tools/go/bin first in PATH, or GO set.
set -e
cd "$(dirname "$0")/.."
root=$(cd .. && pwd)
go=${GO:-$root/.tools/go/bin/go}
[ -x "$go" ] || go=$(command -v go)
mkdir -p .screen-mock
(cd "$root" && CGO_ENABLED=0 GOTOOLCHAIN=local "$go" build -trimpath -o "$root/web/.screen-mock/serve" ./internal/screen/scriptspice/serve)
(cd "$root" && CGO_ENABLED=0 GOTOOLCHAIN=local "$go" build -trimpath -o "$root/web/.screen-mock/perfdesk" ./internal/screen/perfdesk)
echo "built web/.screen-mock/serve and perfdesk"
