#!/bin/sh
# Inspects a finished WSL archive against the packaging rules without
# installing or running it. Usage: packaging/wsl/verify.sh [build/wei.wsl]
set -eu
here=$(cd "$(dirname "$0")" && pwd)
root=$(cd "$here/../.." && pwd)
command -v python3 >/dev/null 2>&1 || { echo "verify.sh: python3 is required" >&2; exit 1; }
exec python3 -I "$here/verify-tar.py" "${1:-$root/build/wei.wsl}"
