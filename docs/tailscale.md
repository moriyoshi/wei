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

Tailscale Funnel makes one port of a machine **public on the internet**, at `https://web-shop.your-tailnet.ts.net/`, with no tailnet in
front of it. It is meant for a webhook that a service calls, or a demo that you show someone for an hour. **Anyone on the internet
can reach it. Nothing on this computer or in the tailnet's rules asks them who they are.** Whatever listens on that port of the machine
is the whole defence.

It is off, and stays off until a person turns it on, for one port at a time:

```
$ wei tailnet funnel open web 443 --machine-port 8080
    shop/web port 8080 will be public at

        https://web-shop.tail1234.ts.net/

    Anyone on the internet can reach this service. Nothing on this computer or in the tailnet's rules asks them who they are.
    It stays public until you close it, and ends when the machine is destroyed or made again.

    Type the address above to make it public:
```

You type the address; nothing less opens it. `-f` does not skip that, and a script gives the address itself with
`--confirm-url https://web-shop.tail1234.ts.net/`. In the web UI the dialog asks for the same typed address (never a single button).
A rule is a **public port** (443, 8443 or 10000, the only ports Funnel serves) and the **machine's port** it leads to; there is no "all
ports". The machine must already be a member of your network, with its device up, because the address is not known before that.

- **Only a person opens one**: with the command, or in the web UI after a login (or through the API on the Unix socket). Not an AI
  client over MCP, not a program in the machine, not the host program, and not a Vagrantfile.
- **A Vagrantfile may ask.** `i.tailnet_funnel = 8080` (or `{ port: 3000, public: 8443 }`, or a list) in the provider block is an ask,
  not a rule: it is shown in the web UI's requests tray, on the Tailnet page and in `wei tailnet funnel`, and nothing is public until a
  person allows it, by typing the address. An allowance is for that machine, that public port and that machine port. It ends when the
  machine is destroyed, made again or copied, and when the Vagrantfile stops asking. Declining is remembered until the ask changes.
  An ask never makes the machine out of date.
- **It ends with the machine.** After the machine is destroyed and made again, or is a copy, Funnel is **off**, always; `--follow-recreate`
  carries the membership only. It is also off when you take the machine off the tailnet, turn the Tailscale feature off, or the daemon
  forbids it.
- **A daemon can forbid Funnel** with `tailscale.funnel: forbid` in `/etc/wei/config.yaml` ([setting it up](tailscale-setup.md#settings-of-the-daemon)). The
  default is `allow`, which still means "a person decides".
- **"Public" is said everywhere the machine is shown**: a badge in the web UI's lists and on the machine's page, a notice on every
  page while anything is public, `wei status`, `wei tailnet status`, and the `funnel` list of the machine in the API and its events.
  A machine with a rule is never shown as plain "up".
- **It needs the tailnet's own permission**, which only the owner of the tailnet can give: HTTPS certificates turned on for the tailnet, and a
  node attribute `funnel` for the device in the access rules (a tag of your auth key is a good place). Without them the rule shows the
  state `error` and says so; after a few tries it is left alone until you open it again.
- **Limits and records**: one rule carries at most 64 connections at once, and a connection that says nothing for 15 seconds is dropped
  before the machine is asked. The host program logs a rule's opening and closing and, once an hour, how many connections and bytes it
  carried: never a visitor's address or content. The daemon's log has your action with the address you confirmed.
- **The change log has it too** (`wei changes --kind funnel`, and **Activity** in the web UI, kind "Public (Funnel)"). One line for each time a person
  opens a rule (the public port, the machine's port, the public address that was confirmed and the source, `person` or `vagrantfile`), closes it or
  declines a Vagrantfile's ask, with the way in (`web`, `socket` or `incus`). The daemon writes a line when a rule ends by itself (the machine was
  destroyed or made again, the machine was taken off the tailnet, the feature was turned off, the Vagrantfile stopped asking, or `tailscale.funnel: forbid`
  closed it), saying why, and a failed line when the host program gave up on a rule after its tries. A request that was refused writes nothing. Never a
  visitor's address or content.
- **Do not use it for the web UI.** The web UI's own tailnet device never has a Funnel rule, and nothing here makes one.

What is **not proven**: the tests here use a simulated control server and fakes. They show that the rules, the typed address, the
refusals, the endings and the limits work, and that the device's own Funnel listener is accepted on port 443 by the simulator and refused
by it on a port it does not list. That a visitor from the internet reaches the machine, and that the tailnet's certificates are made, needs
a real tailnet and has not been run: the first time you use Funnel, try it yourself with something harmless.

## Where to go next

- [Through your tailnet](configuration.md#through-your-tailnet): the web UI from another device of your network
- [The command line](cli.md) and [settings](configuration.md)
