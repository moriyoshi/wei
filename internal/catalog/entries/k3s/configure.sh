#!/bin/sh
# The configure step of a machine made from "wei/k3s": runs when kubeconfig_mode or kubeconfig_group changed (WEI_CHANGED names them), and at
# the machine's first start before first-start.sh. It makes the new mode and group take effect without restarting k3s: it rewrites the two keys of
# k3s's settings (so that the next start of k3s writes the file the same way) and sets the mode and group of the kubeconfig file itself.
# It reads the answers from the machine's parameters volume. Exit status 3 says "refused, nothing was changed": a value that is not allowed,
# or a group that the machine does not have (k3s would only log it).
set -eu
pdir=${WEI_PARAMETERS_DIR:?}
kmode=$(cat "$pdir/kubeconfig_mode")
kgroup=$(cat "$pdir/kubeconfig_group")
refuse() { echo "$1" >&2; exit 3; }
case $kmode in
  [46][04][04]|0[46][04][04]) ;;
  *) refuse "parameters/kubeconfig_mode: \"$kmode\" is not a mode of the kubeconfig (the owner reads and writes or reads; the group and others read or nothing: 0600, 0640, 0644)";;
esac
case $kgroup in ''|[!a-z_]*|*[!a-z0-9_-]*) refuse "parameters/kubeconfig_group: \"$kgroup\" is not a group name";; esac
if ! getent group "$kgroup" >/dev/null; then
  refuse "parameters/kubeconfig_group: the machine has no group \"$kgroup\"; k3s does not make it. Use a group that the box has, or make the box with the group"
fi

conf=/etc/rancher/k3s/config.yaml
if [ -f "$conf" ]; then
  echo "Writing k3s's settings"
  umask 077
  tmp=$(mktemp /etc/rancher/k3s/.config.yaml.XXXXXX)
  sed -e "s|^write-kubeconfig-mode:.*|write-kubeconfig-mode: \"$kmode\"|" -e "s|^write-kubeconfig-group:.*|write-kubeconfig-group: \"$kgroup\"|" "$conf" >"$tmp"
  if ! grep -q '^write-kubeconfig-mode: ' "$tmp" || ! grep -q '^write-kubeconfig-group: ' "$tmp"; then
    rm -f "$tmp"
    echo "the settings of k3s have no write-kubeconfig keys to change" >&2
    exit 1
  fi
  chmod 0600 "$tmp"
  mv "$tmp" "$conf"
fi

# k3s wrote the kubeconfig when it started; the new group and mode apply to that file now (no restart: k3s writes it with the same values next time).
kc=/etc/rancher/k3s/k3s.yaml
if [ -f "$kc" ]; then
  echo "Setting the group and mode of the kubeconfig"
  chgrp "$kgroup" "$kc"
  chmod "$kmode" "$kc"
fi
echo "k3s: configured"
