#!/bin/sh
# Builds the box "wei/rustfs": the RustFS server from the project's release (the zip is already fetched and checked against the SHA-256
# that entry.yaml pins: $WEI_DOWNLOAD_RUSTFS), with a user and a unit that is installed and not enabled. It runs once, as root, in the
# build machine, which can reach the destinations of entry.yaml and nothing else. The settings with the machine's keys are made at its
# first start (first-start.sh).
set -eu
export DEBIAN_FRONTEND=noninteractive
ver=${WEI_CATALOG_VERSION:?}
file=${WEI_DOWNLOAD_RUSTFS:?}

echo "Installing unzip and strip"
apt-get update
apt-get install -y --no-install-recommends unzip binutils

work=$(mktemp -d)
trap 'rm -rf "$work"' EXIT
echo "Unpacking rustfs $ver"
unzip -q -o "$file" -d "$work"
test -f "$work/rustfs"
# The release's file keeps its debugging symbols, which are more than 170 MB of the image; the program is the same without them.
strip "$work/rustfs"
install -m 0755 "$work/rustfs" /usr/local/bin/rustfs
got=$(/usr/local/bin/rustfs --version | head -n 1)
case $got in
  "rustfs $ver") echo "$got" ;;
  *) echo "the binary says '$got', not 'rustfs $ver'" >&2; exit 1 ;;
esac

echo "Making the user rustfs and its folders"
useradd --system --home-dir /var/lib/rustfs --no-create-home --shell /usr/sbin/nologin rustfs
install -d -o rustfs -g rustfs -m 0750 /var/lib/rustfs
install -d -o root -g rustfs -m 0750 /etc/rustfs
install -o root -g rustfs -m 0640 /dev/null /etc/rustfs/rustfs.env

cat >/etc/systemd/system/rustfs.service <<'UNIT'
[Unit]
Description=RustFS object storage
After=network-online.target
Wants=network-online.target
ConditionPathExists=/etc/rustfs/rustfs.env

[Service]
Type=simple
User=rustfs
Group=rustfs
EnvironmentFile=/etc/rustfs/rustfs.env
ExecStart=/usr/local/bin/rustfs server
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

# What an image shouldn't carry: the tools that were only for the unpacking, and the package lists and downloaded files.
apt-get purge -y unzip binutils 2>/dev/null || true
apt-get autoremove -y --purge 2>/dev/null || true
apt-get clean
rm -rf /var/lib/apt/lists/*
echo "rustfs: done"
