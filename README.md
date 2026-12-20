<p align="center"><img src="assets/logo-badge.svg" alt="wei" width="96" height="96"></p>

# wei

**Keep loops tight.** Development machines for your edit, run and test loop. Describe your machines in a `Vagrantfile`;
a daemon creates them as [Incus](https://linuxcontainers.org/incus/) containers or virtual machines, provisions them, forwards ports, shares folders and keeps
snapshots. Use them from a Vagrant-compatible command line, a web UI, an AI client (through MCP) or an HTTP API.

> **Pre-release.** Nothing has been released yet. (Earlier test builds were called incus-provision: see [docs/install.md](docs/install.md#renamed-from-incus-provision).)
> [docs/features.md](docs/features.md) says what it does and what has been
> tried.

## A look

<table>
  <tr>
    <td width="50%"><a href="docs/images/web-ui/environment.png"><img src="docs/images/web-ui/environment.png" alt="An environment in the web UI: the machines of one Vagrantfile, their state, addresses and forwarded ports"></a><br>
      <sub>An environment: the machines of one <code>Vagrantfile</code>.</sub></td>
    <td width="50%"><a href="docs/images/web-ui/machine-terminal.png"><img src="docs/images/web-ui/machine-terminal.png" alt="A machine's terminal in the web UI"></a><br>
      <sub>A terminal that survives a reload.</sub></td>
  </tr>
  <tr>
    <td width="50%"><a href="docs/images/web-ui/screen-desktop.png"><img src="docs/images/web-ui/screen-desktop.png" alt="A machine's desktop shown in the web UI"></a><br>
      <sub>A machine's desktop, in the browser.</sub></td>
    <td width="50%"><a href="docs/images/web-ui/machine-snapshots.png"><img src="docs/images/web-ui/machine-snapshots.png" alt="A machine's snapshots in the web UI, with buttons to take and restore them"></a><br>
      <sub>Snapshots: break it, bring it back.</sub></td>
  </tr>
</table>

More in [docs/web-ui.md](docs/web-ui.md) and [docs/screens.md](docs/screens.md).

## Install

Two packages, both for Debian 13 on x86_64:

| Package | What is in it |
|---|---|
| `wei` | The daemon, the command line, the web UI, the guest agent and these manuals. |
| `wei-logs` | Optional. The program that keeps what machines write to their journal, so you can search it later. It is large (about 80 MB), so it is a package of its own. Same version as `wei`. |

On Debian, with Incus installed from any source:

```sh
sudo apt install ./wei_VERSION_amd64.deb
sudo apt install ./wei-logs_VERSION_amd64.deb     # only if you want logs
sudo adduser YOU incus-admin                                  # then log in again
```

On Windows, import the WSL distribution (it already has Incus, both programs and the logs package):

```powershell
wsl --install --from-file C:\path\to\wei.wsl --name wei --no-launch
wsl -d wei
```

Details: [docs/install.md](docs/install.md) and [docs/install-wsl.md](docs/install-wsl.md).

## First steps

1. Open the web UI. It listens on `http://127.0.0.1:8460/` and needs a login link, which works once and expires after a minute:

   ```sh
   wei ui
   ```

   The command prints the link, and opens it when `$BROWSER` is set and you are at a terminal (`--open` opens it always).
   To reach the UI from another computer, see [docs/web-ui.md](docs/web-ui.md#from-another-computer).

2. Make a project. A project is a folder with a `Vagrantfile`:

   ```sh
   mkdir hello && cd hello
   wei init images:debian/13/cloud     # writes a Vagrantfile
   ```

   ```ruby
   Vagrant.configure("2") do |config|
     config.vm.box = "images:debian/13/cloud"
     config.vm.provider "incus" do |incus|
       incus.type = "container"      # or "vm"
       incus.memory = 2048
     end
   end
   ```

3. Bring it up, and look at it:

   ```sh
   wei up          # creates, starts and provisions the machine
   wei ssh         # a shell in it
   wei destroy -f  # removes it
   ```

   The environment is in the web UI as well, with a terminal, a screen, charts of what the machine uses, snapshots and
   (when logs are turned on) its logs.

[docs/getting-started.md](docs/getting-started.md) goes through these steps one by one.

## What is in it

- **`weid`**, the daemon. It runs as a systemd service, serves the provisioning API on a local socket and the
  web UI on a loopback port, and uses Incus to run the machines. It never runs Ruby.
- **`wei`**, the command line. It takes Vagrant's commands, options and exit codes, reads the `Vagrantfile` with
  a Ruby built into the program (no Ruby needs to be installed) and sends the result to the daemon. It also starts the MCP
  server for AI clients (`wei mcp`) and shows the logs of machines (`wei observe`).
- **Built-in observability**: what each machine uses (processors, memory, network, disk) and, if you turn it on, what it logs, with
  nothing in the machine but the guest agent.
- **The web UI**: environments, boxes, activity, and for each machine an overview with charts of what it uses, a terminal that
  survives a reload, a screen (a desktop or a VM's console), logs and snapshots.
- **A guest agent**, embedded in the daemon and installed in each machine by `up`. It needs no packages in the guest and no C
  library, so it runs in guests we know nothing about.
- **MCP tools** that let an AI client such as Claude Code use a machine's terminal and screen, and run short scripts against
  them.
- **Windows guests**, from an image you provide or from a box that the daemon makes from a Windows installation ISO, and an
  **IncusOS-compatible API** subset (off by default).

The daemon only touches what it created: other Incus objects, network interfaces and firewall rules are left alone.

## Read more

The manuals are in [docs/](docs/README.md); they are also installed with the package in `/usr/share/doc/wei/`.

| I want to | Read |
|---|---|
| Install it on Debian | [docs/install.md](docs/install.md) |
| Install it on Windows (WSL) | [docs/install-wsl.md](docs/install-wsl.md) |
| Learn the words: box, environment, machine, operation | [docs/concepts.md](docs/concepts.md) |
| Bring up a first machine | [docs/getting-started.md](docs/getting-started.md) |
| Use the command line | [docs/cli.md](docs/cli.md), [docs/vagrant-compat.md](docs/vagrant-compat.md) |
| Change a setting | [docs/configuration.md](docs/configuration.md) |
| See what machines use and log | [docs/observability.md](docs/observability.md), [docs/logs.md](docs/logs.md) |
| Make a Windows machine, or a Windows box from an ISO | [docs/windows.md](docs/windows.md), [docs/windows-box-from-iso.md](docs/windows-box-from-iso.md) |
| Connect an AI client | [docs/mcp.md](docs/mcp.md) |
| Call the API | [api/openapi.yaml](api/openapi.yaml), [docs/api-compat.md](docs/api-compat.md) |
| See what has been tried | [docs/features.md](docs/features.md) |

## Build from source

You need Linux on x86_64, `make`, and (for the web UI and the browser tests) Node.js. The Makefile uses the Go toolchain and
`og` pinned in `.tools/`, which is not in Git:

```sh
make tools                          # fetches the pinned versions, checked against scripts/tools.sha256
export PATH="$PWD/.tools/go/bin:$PATH" GOTOOLCHAIN=local
make build                          # the guest agent, the daemon and the command line, into bin/
make help                           # the other targets: screen, ui, release, deb, logs-deb, wsl, packages
```

How the packages are built and checked is in [.agents/docs/packaging.md](.agents/docs/packaging.md).

## Develop

[AGENTS.md](AGENTS.md) is the guide for anyone who changes the code, people and coding agents alike. It lists the rules and
the checks to run before a change is done:

```sh
go vet ./... && gofmt -l api client cmd internal
CGO_ENABLED=1 go test -race ./...
make e2e-check e2e-fake             # the end-to-end scenarios
make docs-check                     # no dead link in the documents
```

| | |
|---|---|
| [AGENTS.md](AGENTS.md) | Rules, and what to run before you call a change done. |
| [JOURNAL.md](JOURNAL.md) | Findings and decisions, with the reasons. Search it before you "fix" something that looks odd. |
| [TODO.md](TODO.md) | Open work. |
| [api/openapi.yaml](api/openapi.yaml) | The API contract. Change it first, then the code. |
| [.agents/docs/](.agents/docs/README.md) | Designs, the test layers and the end-to-end harness, packaging. |

## Layout

| Path | What it is |
|---|---|
| `cmd/` | The programs: the daemon, the command line, the guest agent, the screen client, the end-to-end runner. |
| `internal/` | The daemon's packages: engine, Incus access, the Vagrantfile reader and built-in Ruby, MCP, screens, terminals, metrics. |
| `api/`, `client/` | The API types and contract, and the Go client. |
| `logd/` | The log store program (the package `wei-logs`). |
| `web/` | The web UI (TypeScript). |
| `e2e/` | End-to-end scenarios, written in Starlark. |
| `packaging/` | The `.deb`, the WSL image and the licence inventory. |
| `docs/` | The manuals for users. They ship in the package. |
| `scripts/`, `test/` | Tooling and test fixtures. |

## Licence

Apache License, Version 2.0: see [LICENSE](LICENSE). [NOTICE](NOTICE) carries the attributions; the licences of everything
linked into the programs are listed in the package's `THIRD_PARTY_NOTICES.txt`.
