#!/bin/sh
# The first start of a machine made from "wei/valkey": sets the password and the listening address, and starts the server. It runs
# once, as root, when the credentials volume of the machine is in the machine. The password is read from there; it is in no
# argument. (The one environment variable that holds it is the one of the PING below.)
set -eu
dir=${WEI_CREDENTIALS_DIR:?}
pw=$(cat "$dir/password")
case $pw in ''|*[!A-Za-z0-9._~-]*) echo "the password in $dir/password has a character that is not allowed" >&2; exit 1;; esac

echo "Writing the machine's settings"
umask 077
conf=$(mktemp /etc/valkey/.wei.conf.XXXXXX)
cat >"$conf" <<CONF
# Made by wei at the machine's first start. The password is the one in the machine's credentials volume.
bind * -::*
protected-mode yes
requirepass $pw
CONF
chown root:valkey "$conf"
chmod 0640 "$conf"
mv "$conf" /etc/valkey/wei.conf

echo "Starting Valkey"
systemctl enable --now valkey-server.service
i=0
until REDISCLI_AUTH=$pw valkey-cli --no-auth-warning -h 127.0.0.1 -p 6379 ping 2>/dev/null | grep -qx PONG; do
  i=$((i + 1))
  if [ "$i" -gt 60 ]; then echo "the server did not answer in 30 seconds" >&2; exit 1; fi
  sleep 0.5
done
echo "valkey: ready"
