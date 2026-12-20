#!/bin/sh
# Builds the box "wei/nats": the NATS server from the project's release binary (already fetched and checked against the SHA-256 that
# entry.yaml pins: $WEI_DOWNLOAD_NATS), with a user and a unit that is installed and not enabled. It runs once, as root, in the build
# machine, which can reach the destinations of entry.yaml and nothing else. The configuration with the machine's user and password
# is made at its first start (first-start.sh).
set -eu
ver=${WEI_CATALOG_VERSION:?}
arch=${WEI_ARCH:?}
file=${WEI_DOWNLOAD_NATS:?}

work=$(mktemp -d)
trap 'rm -rf "$work"' EXIT
echo "Unpacking nats-server $ver"
tar -xzf "$file" -C "$work"
dir="$work/nats-server-v$ver-linux-$arch"
install -m 0755 "$dir/nats-server" /usr/local/bin/nats-server
install -d -m 0755 /usr/share/doc/nats-server
install -m 0644 "$dir/LICENSE" /usr/share/doc/nats-server/LICENSE
got=$(/usr/local/bin/nats-server --version)
case $got in
  *"v$ver"*) echo "$got" ;;
  *) echo "the binary says '$got', not v$ver" >&2; exit 1 ;;
esac

echo "Making the user nats and its folders"
useradd --system --home-dir /var/lib/nats --no-create-home --shell /usr/sbin/nologin nats
install -d -o nats -g nats -m 0750 /var/lib/nats
install -d -o root -g nats -m 0750 /etc/nats
install -o root -g nats -m 0640 /dev/null /etc/nats/nats-server.conf

cat >/etc/systemd/system/nats-server.service <<'UNIT'
[Unit]
Description=NATS Server
After=network-online.target
Wants=network-online.target
ConditionPathExists=/etc/nats/nats-server.conf

[Service]
Type=simple
User=nats
Group=nats
ExecStart=/usr/local/bin/nats-server -c /etc/nats/nats-server.conf
ExecReload=/bin/kill -s HUP $MAINPID
Restart=on-failure
RestartSec=2
LimitNOFILE=1048576
NoNewPrivileges=true
PrivateTmp=true
ProtectSystem=full
ProtectHome=true

[Install]
WantedBy=multi-user.target
UNIT
systemctl daemon-reload
echo "nats: done"
