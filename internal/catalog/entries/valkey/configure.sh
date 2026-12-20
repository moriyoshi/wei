#!/bin/sh
# The configure step of a machine made from "wei/valkey": puts the answers that are settings of the server (the parameter `databases`) into
# /etc/valkey/wei-settings.conf, which the server's configuration includes. It runs before the first start and when an answer changed
# (WEI_CHANGED names it). It does not restart the server: `databases` is read when the server starts, so a change waits for a restart.
# Exit status 3 says "refused, nothing was changed".
set -eu
pdir=${WEI_PARAMETERS_DIR:?}
databases=$(cat "$pdir/databases")
case $databases in
  [1-9]|[1-9][0-9]|[1-9][0-9][0-9]|[1-9][0-9][0-9][0-9]) ;;
  *) echo "parameters/databases: \"$databases\" is not a number of databases (1 to 9999)" >&2; exit 3;;
esac
echo "Writing the settings (databases $databases)"
umask 027
conf=$(mktemp /etc/valkey/.wei-settings.conf.XXXXXX)
cat >"$conf" <<CONF
# Made by wei from the machine's parameters (configure step). The server reads this file when it starts.
databases $databases
CONF
chown root:valkey "$conf"
chmod 0640 "$conf"
mv "$conf" /etc/valkey/wei-settings.conf
echo "valkey: configured"
