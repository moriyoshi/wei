#!/bin/sh
# The first start of a machine made from "wei/seaweedfs": writes the S3 gateway's account from the machine's credentials volume, and starts
# the server and the S3 port. It runs once, as root, when the credentials volume of the machine is in the machine. The keys are read from
# there; they are in no argument and no environment variable.
set -eu
dir=${WEI_CREDENTIALS_DIR:?}
ak=$(cat "$dir/access_key")
sk=$(cat "$dir/secret_key")
case $ak in ''|[!A-Za-z]*|*[!A-Za-z0-9_-]*) echo "the access key in $dir/access_key is not a name of letters, digits, '_' and '-'" >&2; exit 1;; esac
case $sk in ''|*[!A-Za-z0-9._~-]*) echo "the secret key in $dir/secret_key has a character that is not allowed" >&2; exit 1;; esac

echo "Writing the S3 account"
umask 077
conf=$(mktemp /etc/seaweedfs/.s3.json.XXXXXX)
cat >"$conf" <<CONF
{
  "identities": [
    {
      "name": "$ak",
      "credentials": [{"accessKey": "$ak", "secretKey": "$sk"}],
      "actions": ["Admin", "Read", "List", "Tagging", "Write"]
    }
  ]
}
CONF
chown root:seaweedfs "$conf"
chmod 0640 "$conf"
mv "$conf" /etc/seaweedfs/s3.json

echo "Starting SeaweedFS"
systemctl enable --now seaweedfs.service
systemctl enable --now seaweedfs-s3.socket
i=0
until bash -c 'exec 3<>/dev/tcp/127.0.0.1/8334 && printf "GET /healthz HTTP/1.0\r\nHost: localhost\r\n\r\n" >&3 && head -n 1 <&3 | grep -q " 200 "' 2>/dev/null; do
  i=$((i + 1))
  if [ "$i" -gt 240 ]; then echo "the S3 gateway did not answer in 2 minutes" >&2; exit 1; fi
  sleep 0.5
done
echo "seaweedfs: ready"
