# Installing wei on a Debian host

`wei` supervises development machines for your edit, run and test loop, on Incus. It runs as the `weid`
service, serves a provisioning API on a local socket and a web UI on a
loopback port, and uses Incus to run the machines of Vagrant-style projects.
The package also installs the `wei` command, a Vagrant-compatible
command line for it ([cli.md](cli.md)).

This is a pre-release. [Features](features.md) says on
what, and what has not been tried.

## Requirements

- Debian 13 (trixie) or a compatible system with systemd, on x86_64.
- Incus, from any source. The package depends on a package called `incus`,
  so the Debian archive's `incus`, the Zabbly repository's `incus`, or a
  package you built yourself all work. wei does not add or change
  any repository.
- For virtual machines: what Incus needs for them (KVM access, QEMU,
  virtiofsd, UEFI firmware). Debian's `incus` depends on QEMU and virtiofsd;
  Zabbly's bundles them. The package recommends `ovmf` for the firmware.
- For `wei ssh`: an SSH client. The package recommends
  `openssh-client`, so `apt install` brings it in unless you pass
  `--no-install-recommends`.
- No Ruby. The command reads a Vagrantfile with a Ruby of its own, built into
  the program. The package suggests `ruby (>= 1:2.7)`, which is used only for
  a Vagrantfile that needs more than the built-in Ruby has
  ([cli.md](cli.md#which-ruby) says when), and `ansible`, for Vagrantfiles that
  use the `ansible` provisioner on the host.
- For the logs of machines (what they write to their journal, kept for search):
  the package `wei-logs`, which the package only suggests, so it is
  never installed by itself (the WSL image includes it). It holds the program that keeps the logs, needs
  glibc 2.35 or newer and takes 81 MB on disk. See [logs.md](logs.md#the-store-package).

On Windows, use the WSL image: [install-wsl.md](install-wsl.md).

## Install

```sh
sudo apt install ./wei_VERSION_amd64.deb
```

This:

- installs `/usr/bin/weid` and the `weid.service` unit;
- installs `/usr/bin/wei`, the command line. It reads Vagrantfiles
  and also starts the MCP server for AI clients (`wei mcp`). Shell
  completion for bash and zsh is installed too;
- installs the manuals in `/usr/share/doc/wei/`, as Markdown
  files, with `openapi.yaml` (the API), the licence texts
  (`THIRD_PARTY_NOTICES.txt`, `copyright`) and `NOTICE`;
- creates the `incus-admin` group if Incus has not already;
- installs `/etc/wei/config.yaml`, with every setting commented
  out at its default;
- enables the service and starts it. A failed start does not fail the
  installation.

The package installs no `vagrant` command, so as not to take over a real
Vagrant. If you want one, link it yourself ([cli.md](cli.md)).

Nothing in your Incus setup changes. `bootstrap` is off by default, so no
pool, bridge or profile is created or modified.

### Who may use it

The socket `/run/wei/api.socket` is `root:incus-admin`, mode 0660.
Members of `incus-admin` can use it, and that is root-equivalent, as it is for
Incus itself.

```sh
sudo adduser YOU incus-admin     # then log in again
weid ui              # gets a one-time link for the web UI
```

The command line needs the same group, and then works from any folder with a
`Vagrantfile`:

```sh
wei init             # writes a Vagrantfile
wei up               # creates, starts and provisions its machines
```

The link works once, expires after a minute, and opens
`http://127.0.0.1:8460/`. The web UI listens only on loopback; to reach it through
a tunnel or a proxy, see [web-ui.md](web-ui.md#from-another-computer). You do not need
`sudo` for `weid ui`; members of `incus-admin` can run it. Under
`sudo`, `$BROWSER` is usually dropped, so nothing would be opened.

### Opening the link in a browser

`weid ui` always prints the link. It also opens it for you when
`$BROWSER` is set and its output is a terminal. Otherwise it only prints.

| Flag | Effect |
|---|---|
| (none) | Open if `$BROWSER` is set and the output is a terminal; else print only. |
| `--open` | Always open, even when the output is not a terminal. Uses `$BROWSER`, else `xdg-open`. |
| `--no-open` | Never open; only print. |
| `--url URL` | Make the link for this address, which must be loopback or one of `ui.public_urls`. |
| `--public-url URL` | Accept the web UI at this address for `--ttl` (default 1h, at most 24h), and make the link for it. |
| `--remove-public-url URL`, `--list-public-urls` | Stop accepting a URL that was added that way; list them. |

`--open` and `--no-open` together are a usage error. When `ui.public_urls` is set, the printed link is at its first entry
and the loopback link is printed on the standard error; what is opened is the loopback link, which works on the computer
where the command runs. `wei ui` does
the same.

Why it does not open everywhere by default: the link holds a token that is
equivalent to a root login. A program started with the link as an argument
shows it to every local user (through `/proc`) for as long as that program
runs. On a machine that other people can log in to, one of them could read the
link and use it before your browser does. Opening only when you have chosen a
browser yourself, at a terminal, or when you ask with `--open`, keeps that
choice with you. On a single-user machine or a laptop this does not matter.

How `$BROWSER` is read:

- It is a list of commands separated by colons, tried in order until one
  starts, for example `BROWSER=wslview:xdg-open`.
- Each command is split on whitespace and run directly. There is no shell, so
  there is no quoting, no `$VARIABLE`, no `;`, no pipes.
- `%s` in the arguments is replaced by the link. Without one, the link is
  added as the last argument.
- A text browser (`lynx`, `w3m`, `links`, `elinks`) gets your terminal, and
  `ui` waits until you quit it. Any other command is started on its own, and
  `ui` waits a few seconds only, to catch an immediate failure. A browser that
  is still running after that counts as opened.
- If the command is missing or fails, `ui` says why and still prints the link.
  The link is still good then, and the exit status is 0. The link works once,
  so a second visit needs a new `weid ui`.

### Check it

```sh
systemctl status weid
journalctl -u weid
```

The service is `Type=notify`: `systemctl start` returns once the sockets
listen.

## Other packages

The package also holds the host program of the Tailscale feature, for making machines members of a Tailscale network
([tailscale.md](tailscale.md)); there is nothing more to install. It is off: nothing of it runs or listens until you turn the feature
on with `wei tailnet on` (or the Tailnet page of the web UI). A computer that has the separate package
`wei-tailscale` from an earlier build is upgraded by installing this one: the old package is removed, and its settings
(`/etc/wei/tailscale.env`), the keys of the devices and the choice to have the feature on are kept.

## Settings

The settings file is `/etc/wei/config.yaml`; every key is optional. What each key does, and how to
change one, is in [configuration.md](configuration.md).

## About the service

- It **runs as root**, because it administers Incus (anyone who can use its
  socket is root-equivalent anyway) and has to read project folders of any
  user, and may create synced folders.
- `RuntimeDirectory=wei` and `StateDirectory=wei`
  give it `/run/wei` and `/var/lib/wei` (specs,
  uploads, operation logs and the MCP tokens).
- It also runs `systemctl`, `journalctl`, `dpkg-query`, `apt-cache` and
  `apt-mark`, and writes to `/run/incus-os`, `/var/lib/incus-os` and (on WSL)
  `/var/lib/wei-storage`, so the sandbox allows all of that.
- It is sandboxed where that does not get in the way: no new privileges,
  read-only `/usr`, `/boot` and `/etc`, no kernel or cgroup changes, a system
  call filter, and a short capability list. Home folders and `/tmp` stay
  visible on purpose.
- It has **no** `Requires=`, `BindsTo=` or `PartOf=` on Incus units, and
  stopping or restarting it does not stop machines. Forwarded ports of
  virtual machines are served by the supervisor, so they are down while it is
  stopped.
- It keeps the guest agent of each running machine up to date by itself. After
  you update the package, the agents are replaced one machine at a time, once
  the jobs that run in a machine have ended; a desktop that runs keeps its old
  program until you restart it ([screens.md](screens.md#a-desktop-from-before-an-update)).

## Upgrade, remove, purge

- **Upgrade**: `sudo apt install ./newer.deb`. The service restarts if it was
  enabled; a service you disabled stays disabled. Machines keep running.
- **The settings file during an upgrade.** `config.yaml` is a configuration
  file of the package. If you never edited it, the new one is installed. If you
  edited it and the new package ships a different one, `apt` asks which to
  keep. Pressing Enter keeps yours, and the new one is put next to it as
  `config.yaml.dpkg-dist`. For an unattended upgrade give the answer
  beforehand: `sudo apt-get -y -o Dpkg::Options::=--force-confdef -o
  Dpkg::Options::=--force-confold install ./newer.deb`.
- **The log store** (`wei-logs`, optional) has its own life cycle:
  upgrading it restarts its program without refusing a call, removing it keeps the
  logs, and purging it deletes the logs of all machines
  ([logs.md](logs.md#the-store-package)). It depends on the same version of
  `wei`, so upgrade both together:
  `sudo apt install ./wei_VERSION_amd64.deb ./wei-logs_VERSION_amd64.deb`.
- **Remove** (`apt remove wei`): stops the service and removes the
  programs, `weid` and `wei`, with their completion
  files and docs. The SSH client and any Ruby stay: other programs may use
  them. Machines are untouched: they belong to Incus and keep running.
  Settings and state stay for a later reinstall.
- **Purge** (`apt purge wei`): also deletes
  `/var/lib/wei` (stored specs, uploads, operation logs and the
  MCP tokens, `mcp-tokens.json`) and the settings, then prints what it left
  alone: Incus and everything in it (machines, images, pools, networks,
  profiles), the `incus-admin` group, and any extra files you put in
  `/etc/wei`. Machines made through wei keep their
  `user.wei.*` settings in Incus.
- If you used `incusos_api`, the daemon created `/var/lib/incus-os`, which
  puts `incusd` in IncusOS mode. Removing the package deletes that folder
  only when it holds nothing but the daemon's own marker file (a real IncusOS
  state directory is never touched), and prints that you must then restart
  Incus: `sudo systemctl restart incus`. It does not restart Incus itself.

## Renamed from incus-provision

The product was called incus-provision (a working name) before it was called wei. Nothing was released under the old
name, but test installs exist, and they keep working: `sudo apt install ./wei_VERSION_amd64.deb` over an old install
**replaces** the old package (the packages `wei` and `wei-logs` conflict with, and replace, `incus-provision`,
`incus-provision-logs` and the earlier `incus-provision-tailscale`), and your machines keep running.

What moves, once, while the package is configured (`weid migrate`, which the package runs; it is safe to repeat):

| Before | Now |
|---|---|
| `/var/lib/incus-provision` (specs, uploads, keys, logins, MCP tokens) | `/var/lib/wei` |
| `/var/lib/incus-provision-logd` (the logs of machines) | `/var/lib/wei-logd` |
| `/var/lib/incus-provision-tailscale` (the keys of Tailscale devices) | `/var/lib/wei-tailscale` |
| `/etc/incus-provision/config.yaml`, `tailscale.env`, `logd.env`, `tailscale.authkey` | `/etc/wei/`; a settings file you edited is carried over (its old paths rewritten), one you never touched is replaced by the new default |
| the commands `incus-provision` and `incus-provisiond`, the units `incus-provisiond.service` and `incus-provision-tailscale.*` | `wei`, `weid`, `weid.service`, `wei-tailscale.*` |
| the API at `/provision/1.0` and the headers `X-Incus-Provision-*` | `/wei/1.0` and `X-Wei-*`. The old path answers 404 and says where the API is now |
| environment variables `INCUS_PROVISION_*` | `WEI_*` |

If the old and the new state directory both hold data, nothing is moved: the package says so, and `weid` refuses to start
until you keep one of them (move or remove the other) and run `sudo weid migrate`.

What does not change: your machines are never recreated. The daemon reads the old marks on instances and networks
(`user.provision.*`) as well as the new ones (`user.wei.*`) and rewrites the old ones, only on objects that are
its own and only when no operation holds the machine. Bridges, devices and snapshots keep the names they have (they
say "provision" as a verb, and renaming a bridge would cut running machines off). The guest agent in each machine moves
itself to `wei-agent` (the program, its service and its state folder, on Linux and Windows) at the next agent update;
until then the daemon talks to the old one where it is. A browser's saved choices (theme, sidebar, keymap) are copied
to their new names once. Vagrantfiles are unaffected: they never named the product.

After the upgrade, `sudo apt purge incus-provision` clears the old package's remaining record; it deletes nothing of the new state.

## Licences

wei is under the Apache License, Version 2.0: `/usr/share/doc/wei/LICENSE`.
The licences of everything linked into the programs (the Go libraries, the
web UI's packages, the built-in Ruby, the font, the keyboard tables) are in
`/usr/share/doc/wei/THIRD_PARTY_NOTICES.txt`.
