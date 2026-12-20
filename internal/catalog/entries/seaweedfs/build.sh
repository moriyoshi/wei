#!/bin/sh
# Builds the box "wei/seaweedfs": the SeaweedFS server from the project's release (the tar file is already fetched and checked against the
# SHA-256 that entry.yaml pins: $WEI_DOWNLOAD_SEAWEEDFS), with a user and units that are installed and not enabled. It runs once, as root, in
# the build machine, which can reach the destinations of entry.yaml and nothing else. The S3 account is made at the machine's first start
# (first-start.sh).
#
# Why the S3 gateway has a front door: `weed server` opens a master, a volume server, a filer and a gRPC port for each, and none of them has a
# password unless the project's security.toml is set up. So the whole server listens on the machine's loopback, and systemd's socket proxy
# passes the S3 port of the network on to the gateway's HTTP port on the loopback; nothing else is on the network.
set -eu
ver=${WEI_CATALOG_VERSION:?}
file=${WEI_DOWNLOAD_SEAWEEDFS:?}

test -x /usr/lib/systemd/systemd-socket-proxyd

work=$(mktemp -d)
trap 'rm -rf "$work"' EXIT
echo "Unpacking weed $ver"
tar -xzf "$file" -C "$work"
test -f "$work/weed"
install -m 0755 "$work/weed" /usr/local/bin/weed
got=$(/usr/local/bin/weed version | head -n 1)
case $got in
  *" $ver "*|*" $ver") echo "$got" ;;
  *) echo "the binary says '$got', not version $ver" >&2; exit 1 ;;
esac

echo "Making the user seaweedfs and its folders"
useradd --system --home-dir /var/lib/seaweedfs --no-create-home --shell /usr/sbin/nologin seaweedfs
install -d -o seaweedfs -g seaweedfs -m 0750 /var/lib/seaweedfs
install -d -o root -g seaweedfs -m 0750 /etc/seaweedfs
install -o root -g seaweedfs -m 0640 /dev/null /etc/seaweedfs/s3.json

cat >/etc/systemd/system/seaweedfs.service <<'UNIT'
[Unit]
Description=SeaweedFS (one node: master, volume server, filer and S3 gateway)
After=network-online.target
Wants=network-online.target
ConditionPathExists=/etc/seaweedfs/s3.json

[Service]
Type=simple
User=seaweedfs
Group=seaweedfs
# Everything listens on the loopback; the S3 gateway's HTTP port is 8334 (the network's port 8333 is the front door, seaweedfs-s3.socket).
ExecStart=/usr/local/bin/weed server -dir=/var/lib/seaweedfs -ip=127.0.0.1 -ip.bind=127.0.0.1 \
  -master.volumeSizeLimitMB=1024 -volume.max=0 -filer -s3 -s3.port=8334 -s3.config=/etc/seaweedfs/s3.json \
  -s3.port.iceberg=0 -s3.port.lance=0 -s3.iam=false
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

cat >/etc/systemd/system/seaweedfs-s3.socket <<'UNIT'
[Unit]
Description=The S3 port of SeaweedFS on the network (8333), passed on to the gateway on the loopback

[Socket]
ListenStream=8333

[Install]
WantedBy=sockets.target
UNIT
cat >/etc/systemd/system/seaweedfs-s3.service <<'UNIT'
[Unit]
Description=Passes the S3 port of SeaweedFS on to the gateway on the loopback
Requires=seaweedfs.service
After=seaweedfs.service

[Service]
ExecStart=/usr/lib/systemd/systemd-socket-proxyd 127.0.0.1:8334
PrivateTmp=true
NoNewPrivileges=true
UNIT
systemctl daemon-reload

apt-get clean 2>/dev/null || true
echo "seaweedfs: done"
