# wei

**Keep loops tight.** `wei` gives you development machines for your edit, run and test loop, on [Incus](https://linuxcontainers.org/incus/). You describe machines in a
`Vagrantfile`; a daemon, `weid`, creates them as Incus containers or virtual machines, provisions them, forwards
their ports, shares folders and keeps snapshots. You work with them from:

- **a command line**, `wei`, that takes Vagrant's commands and options ([cli.md](cli.md));
- **a web UI** with a terminal, a screen, charts and logs for each machine ([web-ui.md](web-ui.md));
- **a native Windows preview** for managing machines and opening guest terminals ([desktop.md](desktop.md));
- **AI clients** such as Claude Code, which can use a machine's terminal and screen through MCP ([mcp.md](mcp.md));
- **an HTTP API** ([api-compat.md](api-compat.md)).

It comes as a `.deb` for Debian 13 and as a WSL distribution for Windows. It is a pre-release:
[features.md](features.md) lists what it does and says what has been tried and what has not.

## Start here

Read [concepts.md](concepts.md) first if the words box, environment, machine and operation are new to you.

| I want to | Read |
|---|---|
| Install it on Debian | [install.md](install.md) |
| Install it on Windows | [install-wsl.md](install-wsl.md) |
| Know what a box, an environment and a machine are | [concepts.md](concepts.md) |
| Bring up my first machine | [getting-started.md](getting-started.md) |
| See everything it does, and how far each part has been tried | [features.md](features.md) |

## Using it

| Page | What it is about |
|---|---|
| [getting-started.md](getting-started.md) | From install to a running machine, in the command line and the web UI. |
| [cli.md](cli.md) | The `wei` command: commands, the Vagrantfile, boxes, provisioners, triggers, and where it differs from Vagrant. |
| [vagrant-compat.md](vagrant-compat.md) | What a Vagrantfile can say here: supported, different, not supported. |
| [guest-agent.md](guest-agent.md) | The guest agent: its updates, "Update now", rollback, and the update over the network. |
| [egress.md](egress.md) | Isolated machines: a network of their own (`peers`) or none (`alone`), what the machines can do to each other, what keeps the host out, and the setting that forces it. |
| [certificates.md](certificates.md) | HTTPS in a machine: pointing nginx, Caddy, Traefik, a Node or a Go server at the machine's own certificate from `wei-agent cert get`: the files, renewal and the reload hook, and why there is no ACME. |
| [volumes.md](volumes.md) | Volumes: files that the machines of an environment share (`shared`), get from the host as read-only settings (`config`) or as secrets that are never shown again (`secret`); they last as long as the environment. |
| [usb.md](usb.md) | USB devices of the host (on WSL, those you attached with usbipd-win) given to a machine and taken off again, from the command line; what is refused and why. |
| [ssh-agent.md](ssh-agent.md) | Agent forwarding: the keys of your SSH agent used by programs in a machine, with a policy and a confirmation of each signature. |
| [plugins.md](plugins.md) | Plugins: services of an environment, built in or installed from a third party's package, each in a container with no network card and its data in a volume of the environment; installing one, the review a person accepts, which machines it serves, how machines call it, and why it hears who calls from the daemon only. |
| [plugin-authors.md](plugin-authors.md) | Making a plugin package: the `.weiplugin` file, `plugin.yaml`, a worked example, what the program finds in its sandbox, how requests and the callback reach it, `wei plugin pack` and `inspect`, and what the daemon refuses. |
| [gossip.md](gossip.md) | Gossip, a plugin: the environment's own Git repository over HTTPS, for the machines to push to and fetch from, with a certificate from the certificate manager. |
| [introspection.md](introspection.md) | The host's MCP tools for the AI agent inside a machine, through `wei-agent mcp`: what can be granted, to whom, and what can never be. |
| [catalog.md](catalog.md) | The catalog of ready-made boxes (`wei/base`, and the services `wei/postgres`, `wei/mariadb`, `wei/valkey`, `wei/nats`, `wei/rustfs`, `wei/seaweedfs`, `wei/k3s` with their credentials, and your own entries in `/etc/wei/catalogs`): built on your computer from a recipe when a machine needs it, and what the build can reach. |
| [windows.md](windows.md) | Windows machines: the image they need, folders, networks. |
| [windows-box-from-iso.md](windows-box-from-iso.md) | Create a Windows box from an installation ISO: upload, terms, stages. |

## The web UI

| Page | What it is about |
|---|---|
| [web-ui.md](web-ui.md) | A tour of the web UI: environments, machines, boxes, activity, the host. |
| [configuration.md](configuration.md#reaching-the-ui-by-another-address) | Reaching the web UI at another address: SSH tunnels, reverse proxies, dev tunnels, your tailnet with `tailscale serve` (`ui.public_urls`). |
| [web-terminal.md](web-terminal.md) | The terminal in the browser that survives a reload. |
| [screens.md](screens.md) | A machine's desktop or console in the browser: input, sizes, keyboard layouts, programs. |

## Observability

| Page | What it is about |
|---|---|
| [observability.md](observability.md) | What a machine uses and logs, built in: what is collected, where you see it, what it costs. |
| [usage.md](usage.md) | The charts of what a machine uses. |
| [logs.md](logs.md) | The logs of machines: what is kept, `observe`, the Logs tab, the log store (a plugin) and its limits. |

## Tailscale

| Page | What it is about |
|---|---|
| [tailscale.md](tailscale.md) | Reaching your machines through Tailscale, as devices of your tailnet: what it is, what you need, turning it on and off. |
| [tailscale-setup.md](tailscale-setup.md) | Setting it up: how the parts fit, the daemon's settings, turning it on and off, the host program and its files, the auth key and tags. |
| [tailscale-machines.md](tailscale-machines.md) | Machines on the network: who may choose, the device's name, direction and names, the states, the life cycle. |
| [tailscale-ssh.md](tailscale-ssh.md) | SSH, SFTP and scp through a machine's device: who may sign in, as which user, what works. |
| [tailscale-web.md](tailscale-web.md) | The Tailnet page and a machine's Tailnet section in the web UI: the switch, the host auth key, joining and leaving. |
| [tailscale-cli.md](tailscale-cli.md) | The `tailnet` command: every subcommand, option, output and exit status. |
| [tailscale-api.md](tailscale-api.md) | The requests, fields, states and errors of the API. |
| [tailscale-troubleshooting.md](tailscale-troubleshooting.md) | Symptom, cause and fix; the limits; what is guarded how; Funnel. |

## AI clients

| Page | What it is about |
|---|---|
| [mcp.md](mcp.md) | Connect an AI client (Claude Code, Claude Desktop, Cursor, VS Code and others), the terminal tools, limits and who may see what. |
| [mcp-screens.md](mcp-screens.md) | A container's desktop or a VM's console for an AI client: pictures, input, windows, applications, the clipboard. |
| [mcp-scripts.md](mcp-scripts.md) | `terminal_script` and `screen_script`: many steps in one call, with Ruby. |

## Running it

| Page | What it is about |
|---|---|
| [install.md](install.md) | Requirements, installing, who may use it, the service, upgrade, remove and purge. |
| [install-wsl.md](install-wsl.md) | The WSL image: first run, unattended setup, storage, virtual machines on AMD processors. |
| [configuration.md](configuration.md) | Every setting of `/etc/wei/config.yaml`. |
| [api-compat.md](api-compat.md) | The provisioning API and the IncusOS-compatible API, and how to reach them. |

## Conventions

- Commands in `sh` blocks are typed in a terminal. `YOU` stands for your user name.
- The installed copy of these pages is in `/usr/share/doc/wei/`, with `openapi.yaml` (the API) and the licences
  (`LICENSE`, `NOTICE`, `THIRD_PARTY_NOTICES.txt`).
- Where a page says "the daemon", it means `weid`. Machines you did not create through it are never changed.
