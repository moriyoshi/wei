#!/bin/sh
# Builds the box "wei/postgres": PostgreSQL (the version in WEI_CATALOG_VERSION) from the PostgreSQL project's package repository,
# installed with no cluster and no running server. It runs once, as root, in the build machine, which can reach the destinations
# of entry.yaml and nothing else. The cluster, the database and the user are made at the machine's first start (first-start.sh),
# when the machine's own password is there.
set -eu
export DEBIAN_FRONTEND=noninteractive
ver=${WEI_CATALOG_VERSION:?}

# The project's signing key: the one whose fingerprint is here (https://www.postgresql.org/download/linux/debian/ names the key
# ACCC4CF8, "PostgreSQL Debian Repository"). A file that has another key, or more than one, is not used.
FPR=B97B0AFCAA1A47F044F244A07FCC7D46ACCC4CF8
KEYRING=/usr/share/keyrings/postgresql-archive-keyring.gpg

# The programs that fetch and check the key; the proxy of the build is in the environment of a login shell.
echo "Installing the tools to fetch the repository's key"
apt-get update
apt-get install -y --no-install-recommends ca-certificates curl gnupg
if [ -r /etc/profile.d/wei-egress.sh ]; then . /etc/profile.d/wei-egress.sh; fi

work=$(mktemp -d)
trap 'rm -rf "$work"' EXIT
echo "Fetching the key of the PostgreSQL repository"
curl -fsSL --retry 3 -o "$work/key.asc" https://www.postgresql.org/media/keys/ACCC4CF8.asc
export GNUPGHOME="$work/gnupg"
mkdir -m 700 "$GNUPGHOME"
gpg --batch --show-keys --with-colons "$work/key.asc" >"$work/key.colons"
have=$(awk -F: '$1 == "fpr" { print $10 }' "$work/key.colons" | tr '\n' ' ')
nkeys=$(awk -F: '$1 == "pub" { n++ } END { print n + 0 }' "$work/key.colons")
if [ "$nkeys" != 1 ] || [ "$have" != "$FPR " ]; then
  echo "the repository's key is not the pinned one: it has $nkeys key(s) with the fingerprint(s) $have; the pinned one is $FPR" >&2
  exit 1
fi
gpg --batch --dearmor <"$work/key.asc" >"$KEYRING"
chmod 644 "$KEYRING"
echo "The key has the fingerprint $FPR"

. /etc/os-release
cat >/etc/apt/sources.list.d/pgdg.sources <<SOURCES
Types: deb
URIs: https://apt.postgresql.org/pub/repos/apt
Suites: ${VERSION_CODENAME}-pgdg
Components: main
Signed-By: $KEYRING
SOURCES

# No cluster at the installation: each machine makes its own at its first start, with its own system identifier and password.
mkdir -p /etc/postgresql-common
echo "create_main_cluster = false" >/etc/postgresql-common/createcluster.conf

echo "Installing postgresql-$ver"
apt-get update
apt-get install -y --no-install-recommends "postgresql-$ver" postgresql-client-"$ver"
# The server does not start by itself in the box: first-start.sh makes the cluster and starts it.
systemctl stop postgresql.service 2>/dev/null || true

# What an image shouldn't carry: the tools that were only for the key, and the package lists and downloaded files.
apt-get purge -y gnupg curl 2>/dev/null || true
apt-get autoremove -y --purge 2>/dev/null || true
apt-get clean
rm -rf /var/lib/apt/lists/*
echo "postgres: done"
