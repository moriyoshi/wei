#!/bin/sh
# Build from the pinned go-winui sources with the PasswordBox accessor until
# upstream exposes one. Never change the module cache or a sibling checkout.
set -eu
go=${GO:-go}
work=$(mktemp -d)
trap 'rm -rf "$work"' EXIT
module=github.com/moriyoshi/go-winui
src=$("$go" list -m -f '{{.Dir}}' "$module")
if [ -z "$src" ]; then
    "$go" mod download "$module"
    src=$("$go" list -m -f '{{.Dir}}' "$module")
fi
mkdir "$work/winui"
cp -R "$src/go.mod" "$src/internal" "$src/reactor" "$work/winui/"
chmod -R u+w "$work/winui"
cp packaging/wsl/msix/password_windows.go.in "$work/winui/internal/winui/password_windows.go"
cp go.mod go.sum "$work/"
"$go" mod edit -modfile="$work/go.mod" -replace="$module=$work/winui"
command=$1
shift
GOOS=windows GOARCH=amd64 CGO_ENABLED=0 "$go" "$command" -modfile="$work/go.mod" "$@" ./packaging/wsl/msix/launcher
