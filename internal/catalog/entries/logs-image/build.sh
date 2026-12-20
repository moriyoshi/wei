#!/bin/sh
# Builds the box "wei/logs-image": the image of the logs plugin. It runs once, as root, in the build machine, which needs no network for it (the base image
# has what the plugin needs: the C library that IMBH is linked against). What it makes is checked again by the daemon when it makes the plugin's container from
# the box (internal/plugin/imagecheck): the account, the init.
set -eu

# The account the plugin's program drops to before it reads anything a guest sent: a fixed id, no shell, no login. Its home is where the plugin's volume is
# mounted (the volume's own directory is below it).
echo "Making the account wei-plugin"
groupadd --gid 10001 wei-plugin
useradd --uid 10001 --gid 10001 --home-dir /var/lib/wei-plugin --no-create-home --shell /usr/sbin/nologin --comment "wei plugin" wei-plugin
install -d -o wei-plugin -g wei-plugin -m 0750 /var/lib/wei-plugin
# Where the daemon puts the program, at every start (the box carries none).
install -d -o root -g root -m 0755 /usr/local/libexec/wei-plugin

# The container has no network card, so what waits for a network must not: the container is ready when systemd says it is running.
echo "Switching off what waits for a network or uses one"
mkdir -p /etc/cloud
touch /etc/cloud/cloud-init.disabled
for u in systemd-networkd-wait-online.service networking.service ssh.service ssh.socket \
  cloud-init.service cloud-init-local.service cloud-config.service cloud-final.service cloud-init-main.service cloud-init-network.service \
  apt-daily.timer apt-daily-upgrade.timer apt-daily.service apt-daily-upgrade.service man-db.timer e2scrub_all.timer fstrim.timer dpkg-db-backup.timer; do
  systemctl mask "$u" 2>/dev/null || true
done

# What an image shouldn't carry: this machine's id (systemd makes a new one at the first boot of each container), and the package lists.
echo uninitialized >/etc/machine-id
rm -f /var/lib/dbus/machine-id
apt-get clean
rm -rf /var/lib/apt/lists/*
echo "logs-image: done"
