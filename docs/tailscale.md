# Machines on your Tailscale network

A machine can be a full member of your [Tailscale](https://tailscale.com) network (a "tailnet"). It gets a device of its own,
with its own addresses and name. Your other devices reach it by that name (`ssh web-shop`, `curl web-shop:8080`, `ping web-shop`,
for the machine `web` of the environment `shop`), and it reaches them, as far as the network's access rules allow. The programs in
the machine see the real tailnet address of whoever calls.

Nothing is installed in the machine and no Tailscale key is put in it. The keys stay on this computer. The machine's packets go
through the guest agent that is already there and through the daemon to a small program on the host, which holds the devices.

This page is the overview and the first steps. The other pages have the detail:

- [Setting it up](tailscale-setup.md): the parts, the daemon's settings, the host program and its package, the auth key.
- [Machines on the network](tailscale-machines.md): where the choice is made, the device's name, direction and names, the states, the life cycle.
- [SSH and SFTP](tailscale-ssh.md).
- [From the web UI](tailscale-web.md).
- [The `tailnet` command](tailscale-cli.md): every subcommand, option, output and exit status.
- [The API](tailscale-api.md).
- [Troubleshooting, limits and security](tailscale-troubleshooting.md).

To open the **web UI** from your tailnet (a different matter, and it works without this), see
[Through your tailnet](configuration.md#through-your-tailnet).

**It is off.** The program is part of the `wei` package, and nothing of it runs or listens until a person turns the
feature on. Then you give it an auth key and choose the machines, one by one. Only a person can choose a machine: with the command
line, or the web UI from a login. A Vagrantfile cannot, and neither can an AI client through MCP, so that a project you only cloned
can never put a machine on your network.

## What you need

- A Tailscale network, and its admin console, to make an auth key and to write access rules.
- The `wei` package, which holds the program that keeps the devices. There is no other package to install.
- A machine that is a **Linux container or virtual machine** with a running guest agent of this version (a machine with an older one
  shows `link_down` and says why). Windows machines are not supported.

## Turn it on

1. Turn the feature on: `wei tailnet on`, or **Turn on** on the Tailnet page of the web UI. The daemon opens its
   socket for the host program and starts the program's service, by itself and without a restart. Nothing else is installed or enabled.
2. Give it an auth key, made in your network's admin console: `wei tailnet key set` (or **Set the key** on the Tailnet
   page). A reusable key that is **not** ephemeral and carries a tag you chose is the usual choice; the tag is what the network's
   access rules say about these machines. The key is read once for each new device and is not kept anywhere else. It may be a key for
   one environment only (`tailnet key set --env shop`), and then you need no host-wide key.
3. Check: `wei tailnet status` says "Tailscale is on" and lists no problem.
4. Choose a machine: `wei tailnet enable web` (in the project's folder, or by the ID that `global-status` shows).
   It tells you what it will do and asks once for each machine.

A minute later `wei tailnet status web` shows the device's addresses and name, and the machine is reachable from
your other devices.

`wei tailnet off` stops the program again: the devices go offline, keep their keys, and the machines stay chosen.
Turning it on again brings them back. If you write `tailscale: {enabled: true}` or `{enabled: false}` in
`/etc/wei/config.yaml`, that decides instead and the command, the web UI and the API cannot change it.

## What the machine becomes

- The device is named after the machine and its environment, `<machine>-<environment>` (`web-shop`), made into a valid network
  name; the network may add a number if it has that name already. The name to use is the one that `tailnet status` shows as
  `device`. [The rules for the name](tailscale-machines.md#the-device-name).
- It has an IPv4 address of `100.64.0.0/10` and an IPv6 address of `fd7a:115c:a1e0::/48`, kept for as long as the device is.
- Both ways by default: devices of the network connect to it (TCP, UDP and ping), and it connects to them. With
  `--incoming-only` it only answers.
- Names of the network (MagicDNS) work in the machine when it runs `systemd-resolved`; `--no-dns` turns that off.
- With `--ssh` the device answers SSH on its port 22 itself, with shells, commands, SFTP and `scp`, in place of the machine's own
  SSH server. Off unless you ask. [Details and limits](tailscale-ssh.md#ssh-and-sftp).
- A service in the machine sees the caller's real tailnet address, not an address of this computer.
- The network's access rules decide who reaches what. The tag of your auth key is what those rules see.

## Take it off

`wei tailnet disable web` removes the device from your network and deletes its keys. Destroying the machine does the
same. `apt remove wei-tailscale` stops the program and keeps the keys; `apt purge` deletes them.

## Funnel

Tailscale Funnel, which would make a machine's service **public on the internet**, is only planned and is not in this version.
Nothing here turns it on: a machine on your network is reachable from the devices of your network, and from no one else.

## Where to go next

- [Through your tailnet](configuration.md#through-your-tailnet): the web UI from another device of your network
- [The command line](cli.md) and [settings](configuration.md)
