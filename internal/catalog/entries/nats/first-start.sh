#!/bin/sh
# The first start of a machine made from "wei/nats": writes the server's configuration with the user and password of the machine's
# credentials volume, and starts the server. It runs once, as root, when the credentials volume of the machine is in the machine.
# The password is read from there; it is in no argument and no environment variable.
set -eu
dir=${WEI_CREDENTIALS_DIR:?}
user=$(cat "$dir/user")
pw=$(cat "$dir/password")
case $user in ''|[!a-z]*|*[!a-z0-9_]*) echo "the user name in $dir/user is not a lowercase name" >&2; exit 1;; esac
case $pw in ''|*[!A-Za-z0-9._~-]*) echo "the password in $dir/password has a character that is not allowed" >&2; exit 1;; esac

echo "Writing the server's configuration"
umask 077
conf=$(mktemp /etc/nats/.nats-server.conf.XXXXXX)
cat >"$conf" <<CONF
# Made by wei at the machine's first start. The user and password are the ones in the machine's credentials volume.
listen: "0.0.0.0:4222"
# The monitoring port (/healthz) is for this machine only.
http: "127.0.0.1:8222"
jetstream {
  store_dir: "/var/lib/nats"
}
authorization {
  user: "$user"
  password: "$pw"
}
CONF
chown root:nats "$conf"
chmod 0640 "$conf"
mv "$conf" /etc/nats/nats-server.conf

echo "Starting nats-server"
systemctl enable --now nats-server.service
i=0
until bash -c 'exec 3<>/dev/tcp/127.0.0.1/4222' 2>/dev/null; do
  i=$((i + 1))
  if [ "$i" -gt 60 ]; then echo "the server did not accept connections in 30 seconds" >&2; exit 1; fi
  sleep 0.5
done
echo "nats: ready"
