#!/bin/sh
# Builds the box "wei/mariadb": MariaDB from Debian's packages, installed and stopped, with no data. It runs once, as root, in the build
# machine, which can reach the destinations of entry.yaml and nothing else. The data directory, the user and the database are made at the
# machine's first start (first-start.sh), when the machine's own password is there.
set -eu
export DEBIAN_FRONTEND=noninteractive

echo "Installing mariadb-server and mariadb-client"
apt-get update
apt-get install -y --no-install-recommends mariadb-server mariadb-client

# The package makes a data directory and starts the server. Neither is wanted in the box: every machine makes its own data at its first start.
systemctl disable --now mariadb.service
systemctl stop mariadb.service 2>/dev/null || true
test -x /usr/bin/mariadb-install-db
rm -rf /var/lib/mysql
install -d -o mysql -g mysql -m 0755 /var/lib/mysql
# What the first start needs to be there: the package's own settings are the base, and the machine's go in a later file (99-wei.cnf).
test -d /etc/mysql/mariadb.conf.d

apt-get clean
rm -rf /var/lib/apt/lists/*
echo "mariadb: done"
