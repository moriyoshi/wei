#!/bin/sh
# The first start of a machine made from "wei/mariadb": makes the data directory, the user and the database, and starts the server. It
# runs once, as root, when the credentials volume of the machine is in the machine; the password is read from there and is in no argument
# and no environment variable.
set -eu
dir=${WEI_CREDENTIALS_DIR:?}
cd /

user=$(cat "$dir/user")
db=$(cat "$dir/database")
pw=$(cat "$dir/password")
# The names and the password are quoted in SQL below; they are what the daemon checked, and this checks them again.
case $user in ''|[!a-z]*|*[!a-z0-9_]*) echo "the user name in $dir/user is not a lowercase name" >&2; exit 1;; esac
case $db in ''|[!a-z]*|*[!a-z0-9_]*) echo "the database name in $dir/database is not a lowercase name" >&2; exit 1;; esac
case $pw in ''|*[!A-Za-z0-9._~-]*) echo "the password in $dir/password has a character that is not allowed" >&2; exit 1;; esac

# The network this machine is on, as MariaDB writes a host with a netmask (10.241.0.0/255.255.255.0): the account of the user is for the
# machines of that network and for the machine itself, and for nobody else.
dev=$(ip -4 -o route show default | awk '{for (i = 1; i < NF; i++) if ($i == "dev") { print $(i + 1); exit }}')
cidr=
if [ -n "$dev" ]; then cidr=$(ip -4 -o addr show dev "$dev" scope global | awk '{print $4; exit}'); fi
case $cidr in
  *.*.*.*/[0-9]*) ;;
  *) echo "this machine has no IPv4 address on its default network, so the user's network can't be worked out (device '$dev')" >&2; exit 1;;
esac
addr=${cidr%/*}
len=${cidr#*/}
mask=$(( (0xFFFFFFFF << (32 - len)) & 0xFFFFFFFF ))
oldifs=$IFS; IFS=.; set -- $addr; IFS=$oldifs
ipn=$(( ($1 << 24) | ($2 << 16) | ($3 << 8) | $4 ))
net=$(( ipn & mask ))
netaddr="$(( (net >> 24) & 255 )).$(( (net >> 16) & 255 )).$(( (net >> 8) & 255 )).$(( net & 255 ))"
netmask="$(( (mask >> 24) & 255 )).$(( (mask >> 16) & 255 )).$(( (mask >> 8) & 255 )).$(( mask & 255 ))"
nethost="$netaddr/$netmask"
echo "The network of this machine is $nethost"

if [ ! -d /var/lib/mysql/mysql ]; then
  echo "Making the data directory"
  if ! mariadb-install-db --user=mysql --datadir=/var/lib/mysql --auth-root-authentication-method=socket --skip-test-db >/run/wei-mariadb-install.log 2>&1; then
    tail -30 /run/wei-mariadb-install.log >&2
    exit 1
  fi
  rm -f /run/wei-mariadb-install.log
fi

# Listen on every interface; the accounts decide who gets in. (A later file of the folder wins over the package's 50-server.cnf.)
cat >/etc/mysql/mariadb.conf.d/99-wei.cnf <<'CNF'
# Made by wei at the machine's first start.
[mysqld]
bind-address = 0.0.0.0
skip-name-resolve
CNF

echo "Starting MariaDB"
systemctl daemon-reload
systemctl enable --now mariadb.service
i=0
until mariadb-admin --protocol=socket ping >/dev/null 2>&1; do
  i=$((i + 1))
  if [ "$i" -gt 120 ]; then echo "the server did not answer in 60 seconds" >&2; exit 1; fi
  sleep 0.5
done

echo "Making the user $user and the database $db"
# The statements go in on standard input, from the operating system's root over the socket. The session does not write them to the binary
# log or the general log, so that the password stays out of both.
mariadb --protocol=socket -u root --batch <<SQL
SET SESSION sql_log_bin = 0;
SET SESSION sql_log_off = 1;
CREATE DATABASE IF NOT EXISTS \`$db\`;
CREATE USER IF NOT EXISTS '$user'@'localhost' IDENTIFIED BY '$pw';
ALTER USER '$user'@'localhost' IDENTIFIED BY '$pw';
CREATE USER IF NOT EXISTS '$user'@'$nethost' IDENTIFIED BY '$pw';
ALTER USER '$user'@'$nethost' IDENTIFIED BY '$pw';
GRANT ALL PRIVILEGES ON \`$db\`.* TO '$user'@'localhost';
GRANT ALL PRIVILEGES ON \`$db\`.* TO '$user'@'$nethost';
FLUSH PRIVILEGES;
SQL
echo "mariadb: ready for $user on $db"
