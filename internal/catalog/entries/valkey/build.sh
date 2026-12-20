#!/bin/sh
# Builds the box "wei/valkey": Valkey from Debian's packages, installed and stopped. It runs once, as root, in the build machine,
# which can reach the destinations of entry.yaml and nothing else. The password and the listening address are put in at the machine's
# first start (first-start.sh).
set -eu
export DEBIAN_FRONTEND=noninteractive

echo "Installing valkey-server and valkey-tools"
apt-get update
apt-get install -y --no-install-recommends valkey-server valkey-tools

# The package starts the server and enables it. Neither is wanted in the box: first-start.sh enables it with the machine's password.
systemctl disable --now valkey-server.service
systemctl stop valkey-server.service 2>/dev/null || true

# The settings that are the machine's own go in one file that the package's configuration includes (the last word wins). An empty
# one is there, so that the server starts if somebody enables it by hand.
install -o root -g valkey -m 0640 /dev/null /etc/valkey/wei.conf
if ! grep -q '^include /etc/valkey/wei.conf$' /etc/valkey/valkey.conf; then
  printf '\n# wei: the machine'"'"'s own settings (made at its first start)\ninclude /etc/valkey/wei.conf\n' >>/etc/valkey/valkey.conf
fi

# The settings that are parameters of the box (configure.sh writes this file at the machine's first start, and again when one changes). The
# server reads it at its start.
install -o root -g valkey -m 0640 /dev/null /etc/valkey/wei-settings.conf
if ! grep -q '^include /etc/valkey/wei-settings.conf$' /etc/valkey/valkey.conf; then
  printf '\n# wei: the settings that are parameters of the box (configure.sh)\ninclude /etc/valkey/wei-settings.conf\n' >>/etc/valkey/valkey.conf
fi

# The data of the build is not the box's.
rm -rf /var/lib/valkey/* 2>/dev/null || true
apt-get clean
rm -rf /var/lib/apt/lists/*
echo "valkey: done"
