#!/bin/sh
# The first start of a machine made from "wei/postgres": makes the cluster, the user and the database, and starts the server. It
# runs once, as root, when the credentials volume of the machine is in the machine; the password is read from there and is in no
# argument and no environment variable.
set -eu
ver=${WEI_VERSION:?}
dir=${WEI_CREDENTIALS_DIR:?}
cd /

user=$(cat "$dir/user")
db=$(cat "$dir/database")
pw=$(cat "$dir/password")
# The names and the password are quoted in SQL below; they are what the daemon checked, and this checks them again.
case $user in ''|[!a-z]*|*[!a-z0-9_]*) echo "the user name in $dir/user is not a lowercase name" >&2; exit 1;; esac
case $db in ''|[!a-z]*|*[!a-z0-9_]*) echo "the database name in $dir/database is not a lowercase name" >&2; exit 1;; esac
case $pw in ''|*[!A-Za-z0-9._~-]*) echo "the password in $dir/password has a character that is not allowed" >&2; exit 1;; esac

conf=/etc/postgresql/$ver/main
if [ ! -d "$conf" ]; then
  echo "Making the cluster $ver/main"
  pg_createcluster "$ver" main -l C.UTF-8 -e UTF8 -- --auth-local=peer --auth-host=scram-sha-256
fi

# Listen on every interface, and let the machines of this machine's own network in with a password (scram-sha-256); the machine
# is reached by the others of its environment.
mkdir -p "$conf/conf.d"
echo "listen_addresses = '*'" >"$conf/conf.d/10-wei.conf"
# (The cluster's postgresql.conf does not read the folder by itself in every version of the packages.)
if ! grep -q "^include_dir *= *'conf.d'" "$conf/postgresql.conf"; then
  printf "\n# wei: the settings of conf.d\ninclude_dir = 'conf.d'\n" >>"$conf/postgresql.conf"
fi
if ! grep -q '^# wei: the network of the machine$' "$conf/pg_hba.conf"; then
  {
    echo "# wei: the network of the machine"
    echo "host all all samenet scram-sha-256"
  } >>"$conf/pg_hba.conf"
fi

echo "Starting PostgreSQL $ver"
systemctl daemon-reload
systemctl start "postgresql@$ver-main.service"
i=0
until pg_isready -q -h /var/run/postgresql; do
  i=$((i + 1))
  if [ "$i" -gt 120 ]; then echo "the server did not accept connections in 60 seconds" >&2; exit 1; fi
  sleep 0.5
done

echo "Making the user $user and the database $db"
# The statements go in on standard input. The session does not log what it runs, so that the password stays out of the server's log.
runuser -u postgres -- psql -X -q -v ON_ERROR_STOP=1 -d postgres <<SQL
SET log_statement = 'none';
SET log_min_error_statement = 'panic';
SELECT 'CREATE ROLE "$user" LOGIN' WHERE NOT EXISTS (SELECT FROM pg_roles WHERE rolname = '$user') \gexec
ALTER ROLE "$user" PASSWORD '$pw';
SELECT 'CREATE DATABASE "$db" OWNER "$user"' WHERE NOT EXISTS (SELECT FROM pg_database WHERE datname = '$db') \gexec
SQL
echo "postgres: ready for $user on $db"
