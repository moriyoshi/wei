#!/bin/sh
# Writes the WSL distribution manifest entry for wei.
#
#   manifest.sh [-u URL] [-n NAME] [-f FRIENDLY_NAME] IMAGE.wsl > manifest.json
#
# URL defaults to a placeholder: replace it with where the file is hosted
# (hosting is not decided yet). The SHA-256 is computed from IMAGE.wsl.
# The format is the one in
# https://learn.microsoft.com/windows/wsl/build-custom-distro
set -eu

url=https://example.invalid/wei.wsl
name=wei
friendly='wei (Debian 13 with Incus)'
while getopts u:n:f: opt; do
    case $opt in
        u) url=$OPTARG ;;
        n) name=$OPTARG ;;
        f) friendly=$OPTARG ;;
        *) echo "usage: $0 [-u URL] [-n NAME] [-f FRIENDLY_NAME] IMAGE.wsl" >&2; exit 2 ;;
    esac
done
shift $((OPTIND - 1))
if [ $# -ne 1 ] || [ ! -f "$1" ]; then echo "usage: $0 [-u URL] [-n NAME] [-f FRIENDLY_NAME] IMAGE.wsl" >&2; exit 2; fi

# Values go into JSON as they are, so only plain characters are accepted.
case $url in https://*|http://*|file://*) ;; *) echo "manifest.sh: URL must start with https://, http:// or file://" >&2; exit 2 ;; esac
for v in "$url" "$name" "$friendly"; do
    case $v in *[\"\\]*|*[[:cntrl:]]*) echo "manifest.sh: quotes, backslashes and control characters are not allowed" >&2; exit 2 ;; esac
done
printf '%s' "$name" | grep -Eq '^[A-Za-z0-9][A-Za-z0-9._-]*$' || { echo "manifest.sh: invalid name" >&2; exit 2; }

sum=$(sha256sum "$1" | cut -d' ' -f1)
cat <<JSON
{
    "ModernDistributions": {
        "$name": [
            {
                "Name": "$name",
                "FriendlyName": "$friendly",
                "Default": true,
                "Amd64Url": {
                    "Url": "$url",
                    "Sha256": "0x$sum"
                }
            }
        ]
    }
}
JSON
