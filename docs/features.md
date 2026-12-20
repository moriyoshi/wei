# Features

What `wei` does, where each part is described, and how far it has been tried. It is a pre-release: the status
column says what a script has run, and the sections below it say on what.

**Status.** *Tested*: a script ran it and passed, on the setup named below. *Partly*: some of it ran, and the row says
what did not. *Not tried*: written from the documentation of what it uses, but never run.

## Machines and projects

| Feature | What you get | Described in | Status |
|---|---|---|---|
| Vagrantfiles | Your `Vagrantfile` is read with a Ruby built into the program: no Ruby to install. | [cli.md](cli.md), [vagrant-compat.md](vagrant-compat.md) | Tested. The project's own examples ran; real Vagrantfiles from other teams were not tried. |
| Vagrant's commands | `up`, `halt`, `reload`, `suspend`, `resume`, `destroy`, `provision`, `ssh`, `snapshot`, `box`, `port`, `upload` and the rest, with Vagrant's options and exit codes. | [cli.md](cli.md) | Tested |
| Containers and virtual machines | Each machine is an Incus container (the default) or virtual machine. | [getting-started.md](getting-started.md) | Containers: tested. Virtual machines: partly (Debian on WSL only). |
| Provisioning | Shell, file, `ansible_local` and `ansible` (on the host) provisioners, and triggers. Another provisioner type is refused, naming the line. | [cli.md](cli.md#provisioners) | Tested, on containers |
| Ports, networks, folders | Forwarded ports, private networks, synced folders. | [vagrant-compat.md](vagrant-compat.md) | Tested, on containers |
| Boxes | Incus images and box files as the source of machines; package a machine as a box. | [cli.md](cli.md#boxes) | Tested |
| Snapshots | Per machine, and per environment at one moment. | [vagrant-compat.md](vagrant-compat.md) | Tested |
| Guests | Debian, Ubuntu, Alpine, Fedora, Rocky Linux, AlmaLinux, CentOS Stream, openSUSE Tumbleweed. | [Machines](#machines) below | Containers: tested. Virtual machines: not tested, except Debian on WSL. |
| Windows machines | Windows Server 2025 virtual machines from an image you provide, or from a box you make from an ISO. | [windows.md](windows.md) | Partly: the agent ran on a real Windows, and one machine from a box built from the Server 2025 evaluation ISO went through `up` and `destroy`; `up` of a halted Windows machine hung twice. |
| Windows box from an ISO | Upload an installation ISO (web UI or `box create --iso`); the daemon installs Windows unattended in a temporary virtual machine and publishes a box. | [windows-box-from-iso.md](windows-box-from-iso.md) | Partly: one full build, of the Windows Server 2025 evaluation ISO. Server 2022 and licensed editions are not built for real; Windows 11 is not supported. |
| Logs of machines | What a machine writes to its journal, kept by the daemon, searched and followed in the Logs tab or with `observe logs`. Off until you turn it on. Needs the package `wei-logs`. | [logs.md](logs.md) | Partly: run against a real Incus in podman containers (Debian, Ubuntu, Rocky, openSUSE) and in a browser. Windows machines are not supported; x86_64 only. |
| Interrupted work | Scenarios stop or kill the daemon in the middle of an operation, and restart Incus, and check what is left. | [install.md](install.md#about-the-service) | Tested |

## In the browser

| Feature | What you get | Described in | Status |
|---|---|---|---|
| Web UI | Environments, machines, boxes, activity, the host. | [web-ui.md](web-ui.md) | Tested in Chromium |
| Another address for the web UI | Reach it through an SSH tunnel on another port, a reverse proxy, a dev tunnel or an identity-aware proxy (`ui.public_urls`, `ui --public-url`). | [configuration.md](configuration.md#reaching-the-ui-by-another-address) | Partly: tested in a browser against forwarders that behave like a tunnel and a proxy; not run against a real tunnel, proxy or identity provider. |
| Web terminal | A login shell that survives a reload, a closed laptop or a dropped connection. | [web-terminal.md](web-terminal.md) | Tested in Chromium |
| Screens | A container's desktop or a VM's console, with keyboard layouts. | [screens.md](screens.md) | Desktop of a container: tested in Chromium. VM console: partly (a scripted viewer, not the web UI). Windows browsers: not tried. |
| Machines on your Tailscale network | A machine as a device of your tailnet, both ways, with SSH and SFTP if you ask; chosen by a person only, with `tailnet`. Part of the package; off until you turn it on. Arrives with the next build. | [tailscale.md](tailscale.md) | Partly: run against a real Incus in podman containers with a simulated Tailscale control server; not against a real tailnet, not in virtual machines, not on Windows. |
| Usage charts (built-in observability, with [logs](logs.md)) | Processors, memory, network and disk over an hour or a day. | [usage.md](usage.md) | Partly: the daemon and the page ran against stand-ins and in a browser; a run against a real Incus, and virtual machines, are open. |

## AI clients and the API

| Feature | What you get | Described in | Status |
|---|---|---|---|
| MCP terminals | An AI client opens, types into and reads a machine's terminal. | [mcp.md](mcp.md) | Tested through the daemon with a client library and real programs |
| MCP screens | Pictures, mouse and keyboard, windows, applications and the clipboard of a desktop or console. | [mcp-screens.md](mcp-screens.md) | Tested through the daemon |
| Scripts | Many steps in one call, in a small Ruby. | [mcp-scripts.md](mcp-scripts.md) | Tested; the examples in the page are run |
| Connecting clients | Settings for Claude Code, Claude Desktop, Cursor, VS Code, Codex and Muse Code. | [mcp.md](mcp.md#connecting) | Claude Code: run against stand-ins, no login and no model. The others: not tried. |
| Provisioning API | Everything the command line and the web UI do, over HTTP. | [api-compat.md](api-compat.md) | Tested |
| IncusOS-compatible API | A subset, so `incus admin os` and the Incus web UI's pages work. Off by default. | [api-compat.md](api-compat.md#the-incusos-compatible-subset) | Tested |

## Installing

| Feature | What you get | Described in | Status |
|---|---|---|---|
| Debian package | The daemon, the command line, the manuals and shell completion, as a systemd service. | [install.md](install.md) | Tested on Debian 13 (details below). Other systems and architectures: not tried. |
| WSL image | A Debian 13 distribution with Incus, the daemon and the command line, for Windows. | [install-wsl.md](install-wsl.md) | Partly: one machine; a clean import and an Intel machine are open. |
| First-start setup | Optionally creates Incus's pool, bridge and default profile, and never touches an existing setup. | [configuration.md](configuration.md) | Tested |

## Not tried at all

Several people using one daemon at the same time; Incus on ZFS.

## How it was tried

Details behind the status column. "Tested" means that a script ran it and passed, on the setup named.

Status sections with more detail: [Windows machines](windows.md#status), [WSL](install-wsl.md#status),
[screens](screens.md#status).

### The daemon, the command line and the web UI

Against a real Incus 7.7
(from Zabbly) in a rootless podman container with Debian 13, systemd and the
package installed. The machines there are containers on a directory pool: more than
100 scenarios cover the whole life of a project (`up`, provisioning, `reload`,
`halt`, suspend, snapshots, `destroy`), forwarded ports, private networks,
synced folders, boxes, interrupted work (the daemon stopped or killed during an
operation, Incus restarted), the IncusOS-compatible API and the first-start
setup. The web UI was driven in a real browser (Chromium).

### Machines


| Guest | As a container | As a virtual machine |
|---|---|---|
| Debian, Ubuntu, Alpine | tested (agent, `up`, provisioners) | Debian: tested on WSL (below); Ubuntu and Alpine not tested |
| Fedora 45, Rocky Linux 9 and 10, AlmaLinux 9 and 10, CentOS Stream 9 and 10, openSUSE Tumbleweed | tested: user and sudo, host name, private network, synced folder, packages, `ansible_local`, a reboot during provisioning, `sshd` | **not tested** |
| Windows Server 2025 | not applicable | partly: see [Windows machines](windows.md#status) |

### WSL

One machine (an AMD Ryzen 7 8745HS, WSL kernel 6.6.87.2, Incus 7.7),
with btrfs storage and virtual machines. The first-user setup script has its own
tests. Importing the image into a clean WSL, and an Intel machine, have not
been tried here: see [install-wsl.md](install-wsl.md#status).

### The package

Install, upgrade over an older build with a state directory,
remove and purge were run in a Debian 13 container without systemd. The
packaged daemon was run with its web UI, which serves the screen viewer, and
the command line was run on a computer with no Ruby. The service also runs
under systemd, with the unit's sandbox, in the podman environment above.
**Not tested:** an upgrade of the package while machines run under a real Incus
and systemd; `lintian`; any host other than Debian 13 (Ubuntu, other
architectures); other Incus versions.

### Screens and terminals

The graphical desktop of a container, with real
programs (the foot terminal, GTK 3, GTK 4 and Qt 6 programs), was driven from a
real browser (Chromium). The console of a real virtual machine was tested through
the daemon with a scripted viewer, not from the web UI. Keyboard layouts were tested
with real programs for a set of layouts, not every one of the 737. A Windows
browser was not used: the AltGr handling is written from the browsers' event
rules. See [screens.md](screens.md).

### AI clients

The MCP tools and scripts were tested through the daemon
with a client library and with real programs in machines. Claude Code (a recent
version) was run against stand-ins for the server, to see that the connection
settings in [mcp.md](mcp.md) work; no login and no model was used. The
settings for the other clients are written as their documentation shows and were
not run.

### Other limits

Real Vagrantfiles from other teams were not tried; the project's own examples were, and the built-in Ruby was compared with
Ruby 2.7 to 4.0 for what Vagrantfiles use.
