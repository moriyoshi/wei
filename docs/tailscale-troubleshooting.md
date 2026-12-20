# Tailscale: troubleshooting, limits and security

When something does not work, what the limits are, and what is guarded how. Read the [overview](tailscale.md) first. To open the **web UI** from your tailnet, which is another matter, see [Through your tailnet](configuration.md#through-your-tailnet).

## Troubleshooting

| Symptom | Likely cause | What to do |
|---|---|---|
| `tailnet enable` says Tailscale is turned off | The feature is off | `wei tailnet on`. If the answer is `tailnet_locked`, `tailscale.enabled` in `/etc/wei/config.yaml` settles it: change the file and restart the daemon. |
| `tailnet status` lists "host program ... not running" | The daemon could not start the service, or it is stopped | `tailnet status` and the Tailnet page say why (the reason systemd gave). `systemctl status wei-tailscale` and `journalctl -u wei-tailscale` say more; the daemon starts the service again within 20 seconds. The service is skipped, whoever starts it, while the feature is off. Without systemd, or with `tailscale.manage_service: false`, you start it. |
| A machine says "no key for this environment or host" | Its environment has no key of its own and there is no host-wide key | `wei tailnet key set --env ENV`, or a host-wide one with `tailnet key set`. |
| "There is no auth key at ..." | The key file is missing | Put the key there (`install -m 600`). |
| "The auth key file ... can be read by other users" | Wrong mode | `chmod 600` it. |
| State `error`, message about the key or login | The key is expired, used up, or not allowed | Make a new key in the admin console, replace the file (the service restarts by itself; `systemctl restart wei-tailscale` does it by hand). |
| State `error`, "the auth key of environment X was not accepted or has expired" | The environment's own key was refused | Make a new key and `wei tailnet key set --env X`; the machine joins again by itself. |
| State `error`, "the host-wide auth key was not accepted or has expired" | The environment has no key of its own and the host-wide one was refused | Replace the host-wide key (`tailnet key set`), or give the environment its own. |
| `key set --env` says `program_away` (503) | The host program is not running, or does not answer; it is the one that keeps the key | Turn the feature on (`wei tailnet on`) or look at why the service does not run (above), then set the key again. Nothing was kept. |
| "The host program does not have the auth key of environment X" | The key file is gone (the state folder was restored, or the key was lost) | `tailnet key set --env X` again; machines that joined are not affected. |
| State `link_down`, "guest agent ... can't be reached yet" | The machine is still starting | Wait; it attaches by itself. |
| `link_down`, "already runs Tailscale" | The machine has its own Tailscale (a socket, process or interface of it) | Use the machine's own Tailscale, or remove it. The two would share one range of addresses. |
| `link_down`, "overlaps the network's range" | A route in the machine into `100.64.0.0/10` | Remove that route. |
| `link_down`, "this machine has no /dev/net/tun" (or may not open it, or the tun driver is not in its kernel) | The machine has no TUN device, or its rules refuse it | In a container, pass the device in by the container's configuration; a default Incus container has it. |
| State `replaced` | The machine was made again | `tailnet enable` it again, or use `--follow-recreate` next time. |
| Reached by address but not by name | The machine has no systemd-resolved, or `--no-dns` | See `dns_status` in `tailnet status web`; use the address or set the machine's resolver yourself. |
| Connection refused or reset right away | Nothing listens on the port, or `--incoming-only` and the machine started the connection, or the access rules deny it | Check the service in the machine; the network's rules; the choice. |
| Connection to the network "host unreachable" at once | The host program is away or the link is down | State `program_away` or `link_down`; see above. |
| SSH to the device reaches the wrong server | `--ssh` is off (port 22 is the machine's sshd) or on (port 22 is the program's) | Check `tailnet status web`. |
| SSH: `user "..." is not allowed` | Only the machine's normal user is accepted | Connect as the user it names. |
| SFTP: "no sftp-server" | The machine lacks it | `apt install openssh-sftp-server` in the machine. |
| A device is listed twice (`web-shop`, `web-shop-1`) | The old device was not logged out (the network's server was away) | The program retries every 30 seconds; delete the old one in the admin console if it stays. |
| The machine's device has a number added | The network has a device of that name | Use `assigned`/`device`. |

Where to look: `wei tailnet status [machine]`, `journalctl -u wei-tailscale` (the devices), the daemon's log
(`link opened`/`link closed`, refusals), and `GET /tailnet`.

## Limits

- Linux containers and virtual machines with a guest agent of this version. **Windows machines** show `link_down` (they would need
  the Wintun driver, which is not installed). Containers were run on a real Incus; a virtual machine uses the same agent code and
  its own `/dev/net/tun`, but was not run.
- TCP, UDP and ICMP over IPv4 and IPv6. No fragments, no other protocols, no multicast. No subnet routes, no exit node.
- Speed on the test computer, container to a device on the same computer: about 100 MB/s either way, with a round trip of a
  millisecond. The limit is the guest agent's per-packet work, not the network. A machine that stalls or floods drops its own packets
  (a bounded queue) and does not slow the daemon or another machine.
- The program uses about 35 MB with one device and 90 MB with ten, and is limited to 2 GB.
- At most 8 SSH sessions at a time on one machine.
- The auth key's limits are the network's (a reusable key's expiry and use count).
- Not tried against a real tailnet in the tests (they use a simulated control server): key expiry, tags and policies of a real network,
  Funnel, the real relay path, and a large network map.

## Security

- **A machine is untrusted.** Everything it sends is checked by the daemon before the program sees it, and nothing a machine says
  becomes a path, command or address on this computer. A machine that forges a source address, sends a protocol that is not
  carried, or floods, has those packets dropped and counted; it cannot reach anything but the network's own addresses, and it can
  reach those only as far as the network's access rules allow the device.
- **The access rules of your network are the guard.** Everything a device can do depends on them. Give the auth key a tag and write
  the rules for the tag: who may reach these machines, on which ports, and what they may reach (port 22 when `--ssh` is on).
  Remember that `--ssh` does not consult the network's SSH rules and asks for no key.
- **Only a person chooses.** Not the Vagrantfile, not MCP, not the machine. The feature is off in a fresh install.
- **Keys stay on this computer**, in a folder only the program's user can read. None is put in a machine, and the auth key is passed to
  the program as a systemd credential, never as an argument or variable.
- **No traffic goes to anyone but your network's servers** (the coordination server and its relays), and for the machines you chose
  only. The program does not ask your router to open a port (the port mapper is off).
- **This computer is not on the network** because of this: no interface, route or firewall rule is made here, and the devices are
  in user space.

## Funnel

Tailscale Funnel would make a service of a machine reachable from the **public internet**, with no tailnet in front of it. It is
**planned and not built**; nothing here can turn it on. When it comes it will be per port, only by a person, and off after the
machine is made again.

---

Other pages: [overview](tailscale.md), [setting it up](tailscale-setup.md), [machines on the network](tailscale-machines.md), [SSH and SFTP](tailscale-ssh.md), [from the web UI](tailscale-web.md), [the `tailnet` command](tailscale-cli.md), [the API](tailscale-api.md), [troubleshooting, limits and security](tailscale-troubleshooting.md).
