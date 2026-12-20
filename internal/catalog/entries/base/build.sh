#!/bin/sh
# Builds the box "wei/base": Debian with OpenSSH's server. It runs once, as root, in the build machine, which can reach the
# destinations of entry.yaml and nothing else. Output goes to the operation that builds the box.
set -eu
export DEBIAN_FRONTEND=noninteractive

echo "Installing openssh-server"
apt-get update
apt-get install -y --no-install-recommends openssh-server
systemctl enable ssh.service

# The host keys must not be the box's: every machine made from it makes its own, at its first start, before the server
# starts. (wei's guest agent makes them too when it finds none, which is what happens for a machine that is first started by
# `up`; this makes a plain boot work as well.)
cat >/etc/systemd/system/wei-ssh-hostkeys.service <<'UNIT'
[Unit]
Description=Make SSH host keys that this machine doesn't have yet
ConditionPathExistsGlob=!/etc/ssh/ssh_host_*_key
Before=ssh.service

[Service]
Type=oneshot
ExecStart=/usr/bin/ssh-keygen -A

[Install]
WantedBy=multi-user.target
UNIT
systemctl enable wei-ssh-hostkeys.service
systemctl stop ssh.service ssh.socket 2>/dev/null || true
rm -f /etc/ssh/ssh_host_*

# What an image shouldn't carry: this machine's id (systemd makes a new one at the first boot of each machine, as in the
# image we started from), and the package lists and downloaded files.
echo uninitialized >/etc/machine-id
rm -f /var/lib/dbus/machine-id
apt-get clean
rm -rf /var/lib/apt/lists/*

echo "base: done"
