#!/bin/sh
# The first start of a machine made from "wei/k3s": writes k3s's settings with the cluster's token (the machine's password) and the
# machine's name, starts the server, and leaves a kubeconfig for the credentials volume. It runs once, as root, when the credentials volume
# of the machine is in the machine. The token is read from there; it is in no argument and no environment variable.
#
# What makes k3s run in an unprivileged container (the machine's container has security.nesting; the daemon grants it, because the entry asks):
#  - kubelet-arg feature-gates=KubeletInUserNamespace=true: the kubelet doesn't try what only the host's root may (k3s's own rootless setting).
#  - snapshotter native: containerd copies image layers and doesn't mount an overlay, which needs nothing of the host's file system.
#  - /dev/kmsg: a link to /dev/console (build.sh's tmpfiles file), made now as well.
#  - kube-proxy-arg conntrack-max-per-core=0: the proxy doesn't write /proc/sys/net/netfilter/nf_conntrack_max, which the container may not.
set -eu
dir=${WEI_CREDENTIALS_DIR:?}
pdir=${WEI_PARAMETERS_DIR:?}
publish=${WEI_PUBLISH_DIR:?}
host=$(cat "$dir/host")
token=$(cat "$dir/token")
case $host in ''|*[!A-Za-z0-9._-]*) echo "the host in $dir/host is not a name" >&2; exit 1;; esac
case $token in ''|*[!A-Za-z0-9._~-]*) echo "the token in $dir/token has a character that is not allowed" >&2; exit 1;; esac
# The parameters kubeconfig_mode and kubeconfig_group (k3s's write-kubeconfig-mode and -group), from the machine's parameters volume: what the
# daemon checked, checked again here (configure.sh, which ran just before, checked them too).
# k3s writes /etc/rancher/k3s/k3s.yaml with them every time it starts. The group is not made: one that the machine does not have fails
# the first boot before anything is written or started.
kmode=$(cat "$pdir/kubeconfig_mode")
kgroup=$(cat "$pdir/kubeconfig_group")
case $kmode in
  [46][04][04]|0[46][04][04]) ;;
  *) echo "parameters/kubeconfig_mode: \"$kmode\" is not a mode of the kubeconfig (the owner reads and writes or reads; the group and others read or nothing: 0600, 0640, 0644)" >&2; exit 1;;
esac
case $kgroup in ''|[!a-z_]*|*[!a-z0-9_-]*) echo "parameters/kubeconfig_group: \"$kgroup\" is not a group name" >&2; exit 1;; esac
if ! getent group "$kgroup" >/dev/null; then
  echo "parameters/kubeconfig_group: the machine has no group \"$kgroup\"; k3s does not make it. Use a group that the box has, or make the box with the group" >&2
  exit 1
fi

echo "Making /dev/kmsg"
systemd-tmpfiles --create /etc/tmpfiles.d/wei-k3s-kmsg.conf

echo "Writing k3s's settings"
umask 077
conf=$(mktemp /etc/rancher/k3s/.config.yaml.XXXXXX)
cat >"$conf" <<CONF
# Made by wei at the machine's first start. The token is the one in the machine's credentials volume.
token: "$token"
tls-san:
  - "$host"
node-name: "$(hostname)"
write-kubeconfig-mode: "$kmode"
write-kubeconfig-group: "$kgroup"
snapshotter: native
kubelet-arg:
  - "feature-gates=KubeletInUserNamespace=true"
kube-proxy-arg:
  - "conntrack-max-per-core=0"
CONF
chmod 0600 "$conf"
mv "$conf" /etc/rancher/k3s/config.yaml

echo "Starting k3s"
systemctl daemon-reload
systemctl enable --now k3s.service
i=0
until /usr/local/bin/k3s kubectl --kubeconfig /etc/rancher/k3s/k3s.yaml get --raw=/readyz >/dev/null 2>&1; do
  i=$((i + 1))
  if [ "$i" -gt 360 ]; then
    echo "the API server was not ready in 6 minutes; the end of the server's log:" >&2
    journalctl -u k3s --no-pager -n 25 -o cat >&2 || true
    exit 1
  fi
  if ! systemctl is-active --quiet k3s.service && [ "$i" -gt 20 ]; then
    echo "k3s stopped; the end of its log:" >&2
    journalctl -u k3s --no-pager -n 25 -o cat >&2 || true
    exit 1
  fi
  sleep 1
done

echo "Making the kubeconfig for the volume (the address is the machine's name)"
src=/etc/rancher/k3s/k3s.yaml
test -s "$src"
sed "s|https://127.0.0.1:6443|https://$host:6443|; s|https://\[::1\]:6443|https://$host:6443|" "$src" >"$publish/kubeconfig"
grep -q "server: https://$host:6443" "$publish/kubeconfig"
echo "k3s: ready"
