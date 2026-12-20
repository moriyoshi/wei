# Tailscale: setting it up

The pieces and what each needs: how the parts fit together, the daemon's settings, the host program and its files, the auth key. Read the [overview](tailscale.md) first. To open the **web UI** from your tailnet, which is another matter, see [Through your tailnet](configuration.md#through-your-tailnet).

## How it fits together

Three parts work together; only the first is in the machine.

1. **The guest agent** (already in every machine) makes one network interface, `wei0`, inside the machine when the daemon
   asks. It carries the device's two addresses and routes only `100.64.0.0/10` and `fd7a:115c:a1e0::/48` through it. It never
   adds a default route and never touches another interface. It needs `/dev/net/tun`, which a default Incus container has.
2. **The daemon** (`weid`) keeps the list of chosen machines, carries the packets between the agent and the program
   over the connection it already has to the agent, and checks every one (below). It listens for the program on a socket of its
   own, `/run/wei/narrow.sock`, and only when the feature is on.
3. **The host program** (`wei-tailscale`, in the `wei` package, run as a service of its own) runs one Tailscale device per chosen machine,
   in user space. It holds the devices' keys. This computer gets no interface, route or firewall rule from it.

A packet from the machine is carried on only when it is TCP, UDP or ICMP, comes from the machine's own tailnet address, is not a
fragment, and goes to an address of the tailnet's ranges (not to the device's own address); everything else is dropped and
counted, and a machine cannot reach the rest of this computer's network or the internet this way. Subnet routes and exit nodes of
the network are not used.

## Turning it on and off

One step: `wei tailnet on` (or **Turn on** on the Tailnet page of the web UI; `PUT /tailnet` with `{"enabled": true}`).
The daemon then, without a restart:

1. opens its narrow socket, `/run/wei/narrow.sock`;
2. starts `wei-tailscale.service` and the path unit that takes in a new auth key, and starts them again if they are
   found stopped (the check is every 20 seconds, so after a reboot, an upgrade or a `systemctl stop` they are back; to keep them stopped,
   turn the feature off).

The choice is kept in the daemon's state (`/var/lib/wei/tailnet-feature.json`), so it holds across restarts and reboots.
`wei tailnet off` (it asks first; the web UI asks too) does the opposite: the service is stopped, so the devices go
offline; their keys and the list of chosen machines are kept, so turning it on again brings the same devices back with the same
addresses. While it is off nothing runs, listens or is logged, and `systemctl start wei-tailscale` does nothing (the unit
is skipped without the daemon's socket, and says so).

An administrator can settle it in the file instead, below. Without systemd, or with `tailscale.manage_service: false`, the daemon
opens and closes the socket but leaves the program to you: start it yourself.

## Settings of the daemon

In `/etc/wei/config.yaml` (see [settings](configuration.md)). A key it does not know is an error.

| Key | Default | Meaning |
|---|---|---|
| `tailscale.enabled` | not set | `true`: the feature is on at every start; `false`: it is off; the API, `tailnet on|off` and the web UI are then refused (`409`, `tailnet_locked`), and the web UI shows the switch disabled with the reason. Not set: a person turns it on and off, as above. Changing it needs a restart of the daemon. |
| `tailscale.funnel` | `allow` | `forbid`: [Funnel](tailscale.md#funnel) can't be opened (`409`, `funnel_forbidden`), and the rules that existed are closed when the daemon starts. `allow`: only a person opens one, by typing the public address. Changing it needs a restart of the daemon. |
| `tailscale.manage_service` | `true` | The daemon starts and stops the program's service with the feature. `false` leaves that to you. |
| `tailscale.authkey_file` | `/etc/wei/tailscale.authkey` | Where the host-wide auth key is, **for the daemon to check**: it only looks that the file is there and that other users cannot read it, so that `tailnet status` can say what is missing. The program takes the key from its service. An absolute path. |

The program's own settings are in `/etc/wei/tailscale.env` (below), not in the daemon's configuration.

## The host program and its files

The program is part of the `wei` package (about 7 MB packed; the program is static and needs no library). It was a package
of its own, `wei-tailscale`, until this one took it over: installing a newer `wei` over it removes the old
package and keeps everything that was yours (below).

| What | Where |
|---|---|
| The program | `/usr/libexec/wei/wei-tailscale` |
| Its service, and the unit that takes in a new key | `wei-tailscale.service`, `wei-tailscale.path` (not enabled: the daemon starts them) |
| Its settings | `/etc/wei/tailscale.env` (a configuration file: your edits are kept on upgrade) |
| The host-wide auth key | `/etc/wei/tailscale.authkey` (yours, and optional: the package never creates, reads for any other purpose, or deletes it) |
| The devices' keys and state | `/var/lib/wei-tailscale/`, mode 0700, one folder per device |
| The daemon's socket for it | `/run/wei/narrow.sock`, group `wei-tailscale`, mode 0660; there only while the feature is on |
| Its user and group | `wei-tailscale` (made by the package) |

**The service** is not enabled and has no `[Install]` section: the daemon starts it. It runs without a host-wide key (then only
environments that have a key of their own can join; the other machines say "no key for this environment or host"). When the key
file is there, a step of the unit that runs as root copies it into the service's own runtime folder (`/run/wei-tailscale`,
mode 0400, owned by the service's user, removed when the service stops), so the key is never an argument or a variable, and the
program never writes it anywhere. It runs as its own user with no capabilities, `ProtectSystem=strict`, no devices, only `AF_UNIX`,
`AF_INET`, `AF_INET6` and `AF_NETLINK`, a memory limit of 2 GB, and restarts with growing waits. Stopping it closes the devices and
keeps their keys.

**`/etc/wei/tailscale.env`** has one variable, `TAILSCALE_ARGS`, with more options for the program (restart it after a
change). The program's own `--help` lists them all.

| Option | Meaning |
|---|---|
| `--control-url=URL` | The coordination server. Default: Tailscale's. Set it for a Headscale server. |
| `--ephemeral` | Register the devices as ephemeral: the network removes one that has been offline a while. |
| `--poll=2s` | How often the program asks the daemon for its machines. |
| `--logout-retry=30s` | How often a device that could not be logged out (the control server was away) is tried again. |
| `--funnel-max-conns=64` | The most connections that one [Funnel](tailscale.md#funnel) rule carries at once. |
| `--funnel-first-byte=15s` | How long a visitor of a Funnel rule may take to send its first byte before the connection is dropped. |
| `--debug` | Also log what Tailscale's client library says (a lot). |
| `--version` | Print the version. |

**The auth key.** Make it in your network's admin console. A reusable key, not ephemeral, with a **tag**, is the usual choice: the
tag is what your access rules see, so write the rules for it. The key is read once for each new device. A device that has joined
keeps its own keys in its folder and does not use the auth key again, so removing or changing the key file does not affect the
devices that exist. The file must be readable by root only (`chmod 600`): `tailnet status` reports it when it is not.

**Setting the key through the API.** Instead of writing the file by hand, a signed-in person or a program on the daemon's Unix socket can
`PUT /tailnet/auth-key` with `{"auth_key": "tskey-auth-..."}`. The daemon checks the form (`tskey-auth-` and letters, digits and hyphens;
anything else is refused naming `auth_key`, without repeating it), and keeps it in the same file with mode 0600, owned by the daemon's
user. `DELETE /tailnet/auth-key` removes the file, and `GET` says only `auth_key_set: true` or `false`: the key is never given back, and
is never put into a log, an error, an event or an operation. It is refused over plain `http://` at an address that is not loopback
(`insecure_origin`: open the web UI at an `https://` address or at the loopback one), and at most five attempts a minute are accepted.
The program takes the key when its service starts. While the feature is on, the path unit restarts the service by itself within a
moment when the key file changes, so the next device to join uses the new key; devices that have joined are not affected. A key of another form
(a Headscale key has no `tskey-auth-` prefix) is put into the file by hand.

**A key of an environment's own.** An environment can have its own auth key. Every machine of that environment then joins with
it, and the machines of an environment without one join with the host-wide key above. Use it to put the machines of a project on
another tailnet, or to give them another tag. Give it with `wei tailnet key set --env shop` (see
[the command](tailscale-cli.md#keys-of-an-environment)), from the environment's page in the web UI, or with
`PUT /environments/{env}/tailnet/auth-key` (see [the API](tailscale-api.md)).

* The daemon does not keep the key. It checks the form, hands it to the host program over the narrow socket, and answers only when
  the program has stored it. The program keeps it in a file of its own, mode 0600, in a folder (`.env-keys`) of mode 0700 in its
  state folder, and the daemon records only that the environment has one (and whether its devices are ephemeral), never the key.
  If the program is not running, the request is refused (`503`, code `program_away`) and nothing is kept: start the service and
  set the key again.
* The key is used only when a machine registers. A machine that is on the tailnet already keeps the keys it joined with, so
  removing or replacing the key changes only the machines that join afterwards. A machine whose join was refused is tried again
  with whatever key applies then, so you set the key again and it joins without being enabled again.
* **Ephemeral follows the key.** `key set --env shop --ephemeral` makes the devices of that environment ephemeral (the network
  removes one that has been offline a while). Without it they are not, whatever the program's `--ephemeral` option says.
* **Different tailnets cannot reach each other.** Two environments with keys of two tailnets have devices on two networks that
  have nothing to do with each other: a machine of one cannot reach a machine of the other, and a name of one tailnet does not
  resolve in the other. Every device is on one coordination server (`--control-url`); the environments' keys differ, the server does
  not. The tailnet each machine is on is shown in `tailnet status` and in the web UI.
* The key goes when the environment is **deleted** (not when its machines are destroyed: the environment stays), or when you run
  `key remove --env`. The program deletes the file at its next poll (a couple of seconds).
* Only a person gives it: a signed-in session or the Unix socket. A Vagrantfile cannot (it is refused, with a message that does
  not repeat what it held), and it is never an argument of a command: the command reads it from a file, standard input or a prompt
  that does not show what you type. It is never logged, put in an error, an event, an operation or an answer.

**Upgrade, remove, purge.** An upgrade restarts the program only when it runs; its devices stay on the network. `apt remove` stops
it and keeps the keys. `apt purge` deletes the keys and the state, and says so: the devices then stay in your network's list,
offline, until you delete them in the admin console. To take machines off first, `tailnet disable` them.

**From the separate package.** A computer that has `wei-tailscale` (an earlier build, installed beside `wei`)
is upgraded by installing the new `wei`: it replaces the old package, which apt removes. Your edits of
`tailscale.env`, the devices' keys in `/var/lib/wei-tailscale`, the user and group, and the host-wide key file are
kept. The old package's way of turning the feature on, `systemctl enable --now wei-tailscale`, is taken away: the
feature is on when `tailscale.enabled: true` is in your configuration (it had to be) or when you turn it on; the daemon starts the
program at once. Purging the old package afterwards would delete the keys: if `dpkg -l wei-tailscale` shows `rc`,
run `sudo dpkg --remove wei-tailscale` and not `--purge`.

**Logs.** The program logs to the journal: `journalctl -u wei-tailscale`. It logs each device coming up, each link
attached and ended, and every refusal, never the content of traffic. The program's logs are not sent to Tailscale. The daemon's log
says `link opened` and `link closed` for each device.

---

Other pages: [overview](tailscale.md), [setting it up](tailscale-setup.md), [machines on the network](tailscale-machines.md), [SSH and SFTP](tailscale-ssh.md), [from the web UI](tailscale-web.md), [the `tailnet` command](tailscale-cli.md), [the API](tailscale-api.md), [troubleshooting, limits and security](tailscale-troubleshooting.md).
