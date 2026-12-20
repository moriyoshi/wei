#!/bin/sh
# Builds the box "wei/k3s": the k3s release binary and the images of its add-ons (already fetched and checked against the SHA-256 that
# entry.yaml pins: $WEI_DOWNLOAD_K3S and $WEI_DOWNLOAD_IMAGES), with a unit that is installed and not enabled. It runs once, as root, in the
# build machine, which can reach the destinations of entry.yaml and nothing else. The cluster's settings (its token, the machine's name in
# the certificate) are made at the machine's first start (first-start.sh).
set -eu
ver=${WEI_CATALOG_VERSION:?}
bin=${WEI_DOWNLOAD_K3S:?}
images=${WEI_DOWNLOAD_IMAGES:?}

echo "Installing k3s $ver"
install -m 0755 "$bin" /usr/local/bin/k3s
got=$(/usr/local/bin/k3s --version | head -n 1)
case $got in
  "k3s version v$ver+k3s"*) echo "$got" ;;
  *) echo "the binary says '$got', not v$ver" >&2; exit 1 ;;
esac
# kubectl and the other tools are the same binary.
for t in kubectl crictl ctr; do ln -sf k3s /usr/local/bin/$t; done

# k3s imports every image file of this folder into containerd when it starts, so the add-ons need no registry.
echo "Putting the images of the add-ons in place"
install -d -m 0755 /var/lib/rancher/k3s/agent/images
install -m 0644 "$images" /var/lib/rancher/k3s/agent/images/k3s-airgap-images.tar.gz
install -d -m 0755 /etc/rancher/k3s

cat >/etc/systemd/system/k3s.service <<'UNIT'
[Unit]
Description=Lightweight Kubernetes (k3s)
After=network-online.target
Wants=network-online.target
ConditionPathExists=/etc/rancher/k3s/config.yaml

[Service]
Type=notify
KillMode=process
Delegate=yes
LimitNOFILE=1048576
LimitNPROC=infinity
LimitCORE=infinity
TasksMax=infinity
TimeoutStartSec=0
Restart=always
RestartSec=5s
ExecStart=/usr/local/bin/k3s server

[Install]
WantedBy=multi-user.target
UNIT

# The kubelet reads /dev/kmsg for the kernel's out-of-memory lines, and an unprivileged container has none; the console is the usual stand-in
# (kind does the same). The link is made at every start of the machine.
cat >/etc/tmpfiles.d/wei-k3s-kmsg.conf <<'CONF'
L /dev/kmsg - - - - /dev/console
CONF
systemctl daemon-reload
apt-get clean 2>/dev/null || true
echo "k3s: done"
