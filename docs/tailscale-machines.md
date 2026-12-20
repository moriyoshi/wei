# Tailscale: machines on the network

What a person chooses for a machine and what becomes of it: where the choice is made, the device's name, direction and names, the states, and the life cycle of a machine and its device. Read the [overview](tailscale.md) first. To open the **web UI** from your tailnet, which is another matter, see [Through your tailnet](configuration.md#through-your-tailnet).

## Where the choice is made

| Where | Can it choose a machine? |
|---|---|
| `wei tailnet enable` | yes |
| `wei tailnet enable --all` | yes, every machine of an environment, with one set of settings (and, with `--future`, the machines made later) |
| The web API (`PUT .../tailnet`) with a login of the web UI, or on the daemon's Unix socket | yes |
| The Vagrantfile | **no.** There is no setting for it, so that a project you only cloned cannot put a machine on your network, with your tag. A setting of `config.tailnet` or `config.tailscale` is refused, and one that looks like an auth key is refused with a message that does not repeat it: a key is set with `wei tailnet key set`. |
| An AI client (MCP) | **no.** There is no tool for it. |
| The guest agent, or the machine itself | no, and it cannot ask. |

The choice is kept by the daemon in `tailnet.json` in its state folder (`/var/lib/wei/tailnet.json`, mode 0600), not in
the project.

## The device name

The name asked of the network, `node` in the API, is made from the machine and the environment. Machine and environment names may
hold capitals, dots and underscores, which a network name cannot, so:

1. Each part is made lower case; everything that is not a letter or a digit becomes a hyphen; several hyphens in a row become one;
   there is none at either end. A part with no letter or digit left is `machine` or `env`.
2. The name is `<machine>-<environment>`: `Web_1` of `My_Shop` is `web-1-my-shop`.
3. It is at most 63 characters. When it would be longer, or when another enabled machine has the same name, it ends with a hyphen
   and the first six hexadecimal digits of the SHA-256 of the two original names (`web-1-my-shop-3fa9c2`), and when it was too
   long the two parts are cut to make room, in proportion to their lengths, a short part staying whole.
4. When two machines make the same name (`web_1` and `web.1` of one environment), the one chosen first keeps the plain name for as
   long as it is a member; the other gets the six digits. The name is chosen when the machine is enabled, kept in `tailnet.json`,
   and never changed afterwards, not when other machines join or leave and not after a restart.

The network may still add a number when it already has a device of the name (`web-shop-1`, for a device that was removed and
is still listed). `assigned` in the API, and `device` in `tailnet status`, are what the network gave; **that is the name to use**.

## Direction and names

**Both ways** (the default): devices of the network can connect to the machine, and the machine can connect to them, as far as the
network's access rules allow, for TCP, UDP and ping, IPv4 and IPv6.

**`--incoming-only`**: the machine only answers. Connections that devices open work, and what the machine sends belongs to them; a
connection the machine starts is refused at once. This limit is the program's own and does not depend on the network's rules. It
does not stop a service in the machine from sending data over a connection a visitor opened.

**Names of the network (MagicDNS).** With `dns` on, the agent tells the machine's `systemd-resolved`, over D-Bus, to look up the
network's own domain (`<tailnet>.ts.net` and short names of the network) at the network's resolver, `100.100.100.100`. It is a
routing-only domain on the one interface: every other lookup goes where it went before, never a default route, never a change of
`/etc/resolv.conf`. resolved forgets it when the interface goes. On a machine without systemd-resolved (plain `resolv.conf`,
NetworkManager) nothing is changed, `dns_status` says `not set: ...`, and the machine uses addresses. A name of the network fails at
once, not after a timeout, while the host program is away.

## What a person sees: the states

| State | Meaning, and what to do |
|---|---|
| `off` | Not a member (or the feature is off). |
| `pending` | Chosen. The device is being made, or the machine's link is not up yet, or Incus is not ready yet. Wait a few seconds. |
| `up` | The device is on the network, with its addresses, and the machine's link carries packets. |
| `link_down` | The device is on the network and the machine runs, but the link to the machine is not attached. The message says why: the guest agent is not reachable yet, is too old, has no `/dev/net/tun`, the machine already runs Tailscale or has a route into the network's range (the message names it), or it is a Windows machine. Nothing is changed in such a machine. |
| `halted` | The machine is not running (stopped or suspended). The device stays on the network with its address, but nothing answers until the machine runs. |
| `replaced` | A different machine now has the name (made again, or a copy). It is not a member and has no device; the old device was removed. Run `tailnet enable` again if it should be. |
| `missing` | The machine does not exist (destroyed). Its device was removed; the entry stays so that you see it. `tailnet disable` forgets it. |
| `program_away` | The host program is not connected (it has not asked the daemon for 15 seconds). `systemctl status wei-tailscale`. |
| `error` | The device could not come up. The message says what (for example the auth key was refused). |

`tailnet status` (no machine) also lists **problems** that stop machines from joining: the program is not running or cannot reach the
daemon; there is no auth key at the path; the auth key file can be read by other users.

`GET /tailnet` shows the same states, and the machine's own `status` has the `Tailnet:` line.

## Every machine of an environment, and machines made later

`tailnet enable --all` (the environment's page in the web UI, `PUT /environments/{env}/tailnet/members` in the API) puts every machine of an environment on the tailnet with one set of settings. A machine that can't be done is reported with the reason and the others are done.

With `--future` the settings are also the environment's **default**, kept by the daemon in `tailnet.json` (not in the Vagrantfile, so a project you cloned cannot set it). The daemon looks at the environment every few seconds: a machine that appears in it, or is made again under its name (another instance), becomes a member with those settings, with a device of its own. A machine that was there when the default was set, or that you took off by hand, is not put back. The default is shown in `tailnet status`, on the environment's page and on the Tailnet page, and is ended by `tailnet disable --future`, by `enable --all --no-future`, by `disable --all` or when the environment is deleted.

## Which key and which tailnet

A device joins with the key of its environment when the environment has one, and with the host-wide key when it does not (see
[the keys](tailscale-setup.md#the-host-program-and-its-files)). The machine's status says which (`key`: `environment` or `host`) and
the name of the tailnet it is on (`tailnet`); `tailnet status web` shows both. A device on another tailnet cannot reach this one's devices.
The key is used only when the device first registers, so changing a key later does not move devices that exist. When a join is refused, the message names
whose key it was (the environment's or the host-wide one), never the key.

## Life cycle

What happens to a member machine and its device. In every case it is one device, with the same name and addresses, unless it says
otherwise.

| Event | What happens |
|---|---|
| Enable | The device is made when the machine runs; the agent makes the interface once the program attaches. A minute at most. |
| `up`, `halt`, `reload`, `resume` | While the machine is not running the state is `halted` and the device stays on the network. When it runs again the link is back in a few seconds (the first ping may wait for the guest to boot). |
| `suspend` | Like `halt`: the state is `halted`. |
| Snapshot restore | The machine is the same machine (Incus keeps its identity), so it keeps its device and its address; the link is the one the snapshot had. During the restore the daemon cannot tell the machine yet and the program keeps the device. |
| Guest agent restarted or killed | The interface is made again from what the agent kept. |
| Daemon restarted or killed | The machine keeps its interface. The program attaches again within a minute or two. Nothing is lost on the network. |
| Host program restarted or killed | The machine keeps its interface; while the program is away every connection to the network fails at once ("host unreachable"), nothing hangs, and a name of the network fails at once. The devices come back with the same addresses. |
| The network's server not reachable | What is open goes on; devices that are up stay up. |
| Machine destroyed | The device is logged out and removed from the network, and its keys are deleted. If the network's server cannot be reached then, the keys are kept in a folder marked `.logout-pending` and the logout is tried again every 30 seconds (also after a restart) until it works. Meanwhile the device stays listed there, offline. The entry shows as `missing`. |
| Machine made again under the same name | **Not a member.** The choice belongs to the machine Incus made (its `volatile.uuid`), not to its name; state `replaced`. You run `tailnet enable` again. With `--follow-recreate` the choice is for the name instead and the new machine joins by itself, with a device and keys of its own. A copy never joins by itself. |
| `tailnet disable` | The device is logged out and its keys deleted; the interface, routes and name settings leave the machine. |
| The feature turned off in the config | The daemon runs no socket for it and does not read or write the list; the file is left as it is. The devices stay in the program's folder and on the network until you take the machines off first (`tailnet disable`) or purge the package. |

---

Other pages: [overview](tailscale.md), [setting it up](tailscale-setup.md), [machines on the network](tailscale-machines.md), [SSH and SFTP](tailscale-ssh.md), [from the web UI](tailscale-web.md), [the `tailnet` command](tailscale-cli.md), [the API](tailscale-api.md), [troubleshooting, limits and security](tailscale-troubleshooting.md).
