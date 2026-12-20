# Concepts

The main ideas of `wei`, in the words the program uses. Each section says what a thing is, how it relates to the
others, where you meet it, and which page has the details.

```
 box ──────────────┐                       (an image: an Incus image, or one you added or made)
                   ▼
 Vagrantfile ──▶ environment ──▶ machine ──▶ Incus instance      (a container or a virtual machine)
 (a folder)      (a group)       (a member)  (what Incus runs)
                   │                │
                   │                ├── provisioners, synced folders, forwarded ports
                   │                ├── guest agent  (installed in the machine by `up`)
                   │                ├── snapshots, terminals, screens, logs
                   └── operations   (every action that takes time)
```

## The daemon and the command line

**`weid`** is the daemon. It runs as a systemd service, holds the state, and does the work in Incus. **`wei`**
is the command line: it reads your `Vagrantfile` and asks the daemon to do what it says. The web UI and AI clients talk to the same
daemon. The daemon never runs Ruby; the command line has a small Ruby of its own for reading the Vagrantfile.

You meet them as the two commands, the service `weid`, and the API at `/wei/1.0` (the contract is `openapi.yaml`).
More: [install.md](install.md), [cli.md](cli.md), [api-compat.md](api-compat.md).

## Incus underneath

Machines are **Incus instances**: a **container** (the default) or a **virtual machine** (`type "vm"`). The daemon uses the Incus
you already have and adds nothing to its setup, unless you turn on `bootstrap`. Both are places for people and for AI agents to work;
[introspection.md](introspection.md#a-container-or-a-virtual-machine) says what each gives an AI agent.

The daemon only changes what it created. Its instances and images carry its own marks (keys that start with `user.wei.`);
other Incus objects, network interfaces and firewall rules are never touched. An instance has a name of its own in Incus, made from
the environment's and the machine's names and a short hash (the `instance` field of a machine in the API; `incus list` shows it).
Use the machine's name in our commands, not the instance's.

More: [install.md](install.md#requirements), [vagrant-compat.md](vagrant-compat.md).

## Box

A **box** is the image that machines are made from, with a name, a version (optional) and a type, container or virtual machine.
A `config.vm.box` that names an Incus image on an image server (`images:debian/13/cloud`) is used as it is. A box is **added** from
an image name, from an `https` address or a file, or **made** from a Windows installation ISO. A machine can be packaged as a box too.
Boxes are stored by the daemon, in Incus, as images with aliases that start with `provision-box/`.

You meet boxes as `wei box add|list|remove|update|prune|create`, `package`, the **Boxes** page of the web UI (add,
**Launch a machine**, **Create a Windows box**) and `/boxes` in the API. Vagrant has a catalogue of boxes on the internet; this program has none: a name such as `debian/bookworm64`
is refused, with the image to use instead. It has a small **catalog** of its own, with names that begin with `wei/`: the daemon
builds such a box on your computer from a recipe, the first time a machine needs it (`config.vm.box = "wei/base"`).

More: [cli.md](cli.md#boxes), [catalog.md](catalog.md), [windows-box-from-iso.md](windows-box-from-iso.md).

## Environment

An **environment** is a group of machines. Two things make one:

- a **project**: a folder with a `Vagrantfile`. The Vagrantfile is the way to describe an environment here: the front door, not a path
  for leaving Vagrant (a team that never used Vagrant writes one too). The command line sends what the Vagrantfile says, and the daemon keeps it as the
  environment's specification. The environment's name is the folder's name and six hex digits; the command line keeps it in
  `.wei/environment.json` next to the Vagrantfile. Vagrant calls the folder a *project*, and the daemon calls what it
  knows of it an *environment*; they are the same thing seen from the two sides.
- a **launch** from a box in the web UI: one machine, with the same name as the environment, and no folder. The environment says
  it was *launched from* the box. **Add a machine...** on its page (or `wei env add-machine`) puts more machines in it, each from any box; an environment of a Vagrantfile takes its machines from the file instead and refuses this. It is forgotten when its last machine is destroyed, unless a plugin is on in it or has data in it ([plugins.md](plugins.md#where-it-keeps-its-data)).

An environment has machines, snapshots and operations. A name is letters, digits, `_`, `.` and `-`, up to 63 characters, and starts with a letter or digit (the same
rule as for a machine's name). Destroying the machines of an environment does not delete its folder.

You meet environments as `status` and `global-status`, the first page of the web UI, and `/environments` in the API.
More: [cli.md](cli.md#environments), [web-ui.md](web-ui.md#overview).

## Machine

A **machine** is one member of an environment: one `config.vm.define` of the Vagrantfile (`default` when it has none). It has
a name, a type, a box, and its state:

| State | Means |
|---|---|
| `not_created` | The specification has it, Incus doesn't. |
| `running` | The instance runs. |
| `poweroff` | The instance exists and is stopped (`halt`). |
| `saved` | The machine is suspended (`suspend`): paused, or a virtual machine whose memory was saved. |
| `error` | Incus reports the instance in an error state; the machine's `error` field says why. |

A machine that is no longer in the specification but still exists is **orphaned**; it can still be destroyed. Only one operation
runs on a machine at a time. Vagrant writes "VM" where this program writes "machine".

You meet machines as the names of the commands' arguments (or the IDs of `global-status`), the machine's page in the web UI, and
`/environments/{env}/machines/{machine}` in the API. More: [web-ui.md](web-ui.md#a-machine), [vagrant-compat.md](vagrant-compat.md).

## Provider and provisioners

The **provider** is `incus`, the only one: `config.vm.provider "incus"` sets the `type` (`container` or `vm`), `cpus`, `memory`,
`disk` and Incus options, and `logs`. **Provisioners** are the steps that configure a machine after it starts: `shell`, `file`,
`ansible_local`, and `ansible` (which runs on the host). They run on `up`, and again on `provision` or `reload --provision`; `run`
says when (`once`, `always`, `never`). **Triggers** run before or after a command, on the host or in the machine.

More: [cli.md](cli.md#provisioners), [vagrant-compat.md](vagrant-compat.md).

## Synced folders and forwarded ports

A **synced folder** shares a folder of the host with a machine; by default the project folder is `/vagrant`. Files written in the
machine belong to the project folder's owner on the host. A **forwarded port** makes a port of the machine reachable on the host's
`forward_address` (`127.0.0.1` by default). A **private network** gives a machine an address that the host and the other machines
can reach.

You meet them in the Vagrantfile, as `port`, and in the machine's **Overview** and **Settings** tabs.
More: [vagrant-compat.md](vagrant-compat.md), [windows.md](windows.md#synced-folders).

An **isolated** machine has less network, not more: with `isolation = :peers` it reaches the other machines of its
environment and, through the daemon, the destinations you allow (every program, with no setting), and with `:alone` it has no
network card at all and reaches what you allow through a proxy. The machines of a `peers` environment are held to their own MAC and
IP address on their network, so one of them can't pose as another (`peer_network`; `routed` also has them reach each other only through the host, [egress.md](egress.md#what-the-machines-can-do-to-each-other)).
See [egress.md](egress.md).

## The guest agent

The **guest agent** is a small program that `up` installs in each machine. It runs commands and file transfers for the daemon,
keeps terminals and desktops, and (when logs are on) reads the journal. It needs no packages in the machine and no C library.
The daemon replaces it by itself when it is older than the daemon.

The machine is untrusted territory: whatever the machine or its agent sends back is treated as data. Text from a machine is shown
with its control characters made visible, and no path, command or address from a machine is used on the host.

You meet the agent as the version in the machine's details and the host section of the **Overview**. More: [install.md](install.md#about-the-service),
[screens.md](screens.md#a-desktop-from-before-an-update).

## Snapshots

A **snapshot** holds a machine's files (not its memory). A snapshot with a machine name is that machine's; one without is an
**environment snapshot**, taken at one moment for every machine, and restored as a whole. `snapshot push` and `pop` make a stack
of them. You meet them as `wei snapshot ...`, the **Snapshots** tab, and `/snapshots` in the API.
More: [vagrant-compat.md](vagrant-compat.md), [web-ui.md](web-ui.md#overview).

## Operations

An **operation** is one action that takes time: `up`, `halt`, `destroy`, `provision`, a snapshot, adding a box, creating a Windows
box. It has an ID, a status (`running`, `succeeded`, `failed`, `cancelled`) and an output that you can follow while it runs and read
afterwards. It can be cancelled. You meet them as the **Operations** section of a machine's Overview, the **Activity** page,
`wei operation [ID]`, and `/operations` in the API. Each operation is also two lines (when it started, when it ended) of the daemon's **change log**, which is what the **Activity** page and `wei changes` list, with the changes of volumes and network rules: one permanent log of what changed and who changed it. More: [web-ui.md](web-ui.md#activity), [cli.md](cli.md#output).

## Terminals and screens

A **terminal** is a login shell in a machine, which the daemon keeps while you reload the page or lose the connection
(`ui.terminals.*`). A **screen** is a machine's picture: a **desktop**, a headless Wayland session that the guest agent starts
(containers and virtual machines), or a virtual machine's **console**, the display of the machine itself. Both are tabs of the
machine's page, and AI clients can use both. More: [web-terminal.md](web-terminal.md), [screens.md](screens.md).

## Observability

The daemon has built-in observability. It needs nothing in the machine but the guest agent, and it has two parts:

- **Usage**: how much of its processors, memory, network and disk a machine used, sampled from Incus every 15 seconds and kept in
  the daemon's memory (the last hour in full, the last 24 hours by the minute). On by default. You see it as the **Usage** section
  of a machine's Overview, and in the API at `/environments/{env}/machines/{machine}/metrics`.
- **Logs**: what a machine writes to its journal, searched and followed in the **Logs** tab or with `wei observe logs`.
  It is **off for every machine** until you turn it on (`observe logs --on`, `logs` in the provider block, or the switch in the
  tab), because logs hold secrets. They are kept by the plugin `imbh` of the environment, which ships in the package `wei` and which you turn on once (x86_64).

`observe` is the command line for the logs. The **Operations** section is the output of the daemon's operations; it is not the
same as the machine's **Logs**. More: [observability.md](observability.md), [usage.md](usage.md), [logs.md](logs.md).

## The web UI

The **web UI** is a web page served by the daemon, at `http://127.0.0.1:8460/` (`ui.listen`; empty turns it off). It does everything
the command line does, and shows what the command line can't: live state, terminals, screens, charts and logs. It is the same
daemon and the same operations, so what you start in one is seen in the other.

Its pages, in the sidebar:

| Page | What it is |
|---|---|
| **Overview** (the first page) | Every environment and its state, with a small chart of what each running machine uses, and the host they run on: Incus and daemon versions, memory and disk, the guest agent of each machine. An environment's page has its machines, a status pull-down (**Up**, **Halt**, **Reload**, **Suspend**, **Resume**) and a **More** menu (**Provision**, **Destroy**), and tabs for its network (the Tailnet key and the network access), volumes, snapshots and activity. |
| A machine | Tabs: **Overview** (state, addresses, folders, provisioners, the **Spec**, **Usage** charts, and the **Operations** section), **Terminal**, **Screen**, **Logs**, **Snapshots**, **Settings**. |
| **Boxes** | The boxes, **Add box** (an image, a box from a URL, or **Create a Windows box**), **Launch a machine**. |
| **Activity** | Every operation, from the page or the command line, with its output. |
| **AI clients** | How to connect an AI client, its MCP tokens, and the terminals and screens it holds. |

The **Terminal** and **Screen** tabs are where terminals and screens appear: they stay open while you look at another tab, and a
terminal survives a reload.

**Signing in.** There are no passwords. `wei ui` asks the daemon for a **login link**, which works once and expires
after a minute. Opening it starts a **session** (12 hours), kept by the page. Whoever can use the daemon's socket (the
`incus-admin` group) can make a link, and is root-equivalent.

**Other addresses.** The daemon accepts the loopback address, and the **public URLs**: an SSH tunnel on another port, a reverse
proxy, a dev tunnel or an identity-aware proxy. List them in `ui.public_urls`, or add one for a while with `ui --public-url`. A
login link and its session are bound to the address (the origin) they were made for, and are refused at any other.

More: [web-ui.md](web-ui.md) (the pages), [web-terminal.md](web-terminal.md), [screens.md](screens.md),
[web-ui.md](web-ui.md#from-another-computer), [configuration.md](configuration.md#through-your-tailnet) (through your tailnet) and [configuration.md](configuration.md#reaching-the-ui-by-another-address) (other addresses).

## Tailscale

A machine can be made a device of your [Tailscale](https://tailscale.com) network, with its own name and addresses, reached from
your other devices and reaching them as your access rules allow. Nothing is installed in the machine, and the keys stay on the host.
It is off until you install the package `wei-tailscale`, turn it on and choose the machine yourself with
`wei tailnet enable`; a Vagrantfile cannot. See [tailscale.md](tailscale.md). (Opening the *web UI* from your tailnet is
another matter: [configuration.md](configuration.md#through-your-tailnet).)

## MCP tokens for AI clients

An AI client such as Claude Code reaches the machines through **MCP**, either by starting `wei mcp` or at the daemon's
`/mcp` address. The second needs an **MCP token** (`wei mcp token create`): it names the environments it may use and
the kinds of tool (`terminal`, `screen`), expires, is shown once, and can be revoked, which ends the terminals it opened. A web
session does not open `/mcp`, and a token does not open the web UI. More: [mcp.md](mcp.md).

## Two words for one thing

| You may read | The program's word |
|---|---|
| project, Vagrant environment | the folder is the **project**; the daemon's record of it is the **environment** |
| VM (Vagrant), guest | **machine**; *virtual machine* is the type `vm`, and *instance* is Incus's own object |
| image | a **box** when you added or made it; an *image* when it is one of Incus's (`images:...`) |
| login token, session token | the **login link** is made once; the **session** is what it starts; an **MCP token** is a different thing |
| the Log tab | the machine's **Logs** tab; the daemon's operation output is the **Operations** section |
