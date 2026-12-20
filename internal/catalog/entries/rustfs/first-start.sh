#!/bin/sh
# The first start of a machine made from "wei/rustfs": writes the server's settings with the access key and the secret key of the machine's
# credentials volume, and starts the server. It runs once, as root, when the credentials volume of the machine is in the machine. The keys
# are read from there; they are in no argument and no environment variable of this script.
set -eu
dir=${WEI_CREDENTIALS_DIR:?}
ak=$(cat "$dir/access_key")
sk=$(cat "$dir/secret_key")
case $ak in ''|[!A-Za-z]*|*[!A-Za-z0-9_-]*) echo "the access key in $dir/access_key is not a name of letters, digits, '_' and '-'" >&2; exit 1;; esac
case $sk in ''|*[!A-Za-z0-9._~-]*) echo "the secret key in $dir/secret_key has a character that is not allowed" >&2; exit 1;; esac

echo "Writing the server's settings"
umask 077
conf=$(mktemp /etc/rustfs/.rustfs.env.XXXXXX)
cat >"$conf" <<CONF
# Made by wei at the machine's first start. The keys are the ones in the machine's credentials volume.
RUSTFS_VOLUMES=/var/lib/rustfs
RUSTFS_ADDRESS=0.0.0.0:9000
RUSTFS_CONSOLE_ADDRESS=0.0.0.0:9001
RUSTFS_ACCESS_KEY=$ak
RUSTFS_SECRET_KEY=$sk
CONF
chown root:rustfs "$conf"
chmod 0640 "$conf"
mv "$conf" /etc/rustfs/rustfs.env

echo "Starting rustfs"
systemctl enable --now rustfs.service
i=0
until bash -c 'exec 3<>/dev/tcp/127.0.0.1/9000 && printf "GET /health HTTP/1.0\r\nHost: localhost\r\n\r\n" >&3 && head -n 1 <&3 | grep -q " 200 "' 2>/dev/null; do
  i=$((i + 1))
  if [ "$i" -gt 120 ]; then echo "the server did not answer in 60 seconds" >&2; exit 1; fi
  sleep 0.5
done
echo "rustfs: ready"
