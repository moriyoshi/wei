# The web UI

The daemon serves a web UI on `http://127.0.0.1:8460/`. It listens on loopback only and needs a login link:

```sh
wei ui        # or: weid ui
```

The link works once and expires after a minute ([install.md](install.md#opening-the-link-in-a-browser) says how it is
opened and why it is not always). The address is set by `ui.listen` ([configuration.md](configuration.md)); for another
computer, see [From another computer](#from-another-computer). The UI has a light and a dark theme (in the sidebar), works on a
phone's narrow screen, and can be used with a keyboard and a screen reader.

![The sign-in page: it says that a login link is needed and shows the command weid ui, with a Copy command button.](images/web-ui/sign-in.png)

*The sign-in page, shown when the address has no login link.*

## From another computer

The daemon accepts the loopback address with its own port, and the addresses in `ui.public_urls`, and nothing else
(a different port, another name or `https` in front are refused with `403`). With an SSH tunnel on another port:

```sh
ssh -N -L 9000:127.0.0.1:8460 USER@HOST     # on your computer
weid ui --public-url http://localhost:9000    # on HOST: prints the link
```

Open the link on your computer. The address is accepted for an hour (`--ttl`), then the page stops working and its
session ends. To keep it, list it in `ui.public_urls`; the same works for a reverse proxy with TLS
(`https://proxy.example:8443`) and a tailnet name (Tailscale on the host, with `tailscale serve`). The rules, the proxy settings and what is bound to an address are in
[configuration.md](configuration.md#reaching-the-ui-by-another-address). A tunnel from `localhost:9000` is the name
`localhost`, not `127.0.0.1`: write the entry as you type it in the browser.

Through a VS Code port forward, a Microsoft dev tunnel (private or public) or an identity-aware proxy, run the same command
with the proxy's address (`weid ui --public-url https://NAME-8460.REGION.devtunnels.ms`) and open the link
there; see [Behind a tunnel or an identity-aware proxy](configuration.md#behind-a-tunnel-or-an-identity-aware-proxy).
If the sign-in page says "The daemon doesn't accept this address", "That login was made for another address" or "A proxy
or tunnel in front of the daemon refused the request", it shows the address the page is at, what the daemon or the proxy
said and what to do; `journalctl -u weid` has the details of every refusal.

The sidebar has **Overview**, the environments, and **Boxes**, **Activity**, **AI clients** and **Tailnet**. A line at its foot says whether
the page is connected to the daemon.

## Overview

The first page shows the computer that runs everything, then the environments on it. An environment is a group of machines:
the machines of one Vagrantfile, or one machine launched from a box. If Incus isn't ready, a warning comes first, at the very
top. Then the **Host** section, then the environments, each with its machines. Open an environment to see:

![The Overview: the Host section, then three environments, blog, lab and shop; each machine pane has its name, its state as a pull-down, its kind, and four small charts with their figures.](images/web-ui/overview.png)

*The first page: the host in one line, and every environment with its machines and their state.*

Each environment's heading has, in one row: an icon that tells where it comes from (a document for an environment made from a
Vagrantfile, a box for one launched from a box or an image), its name, and small icons with their figures: the project folder
or the box or image, and when the spec was last sent (the paper plane) or when it was launched (the clock). Hover one, or use a
screen reader, for the full words ("Project folder /home/dev/shop", "Launched from images:debian/13/cloud").

A machine's whole pane is a link to the machine: click anywhere in it (or Tab to its name and press Enter; middle-click or
Ctrl-click opens it in a new tab). The pane has, in its first row, the name and the machine's state, which is a pull-down:
open it for **Up**, **Halt**, **Resume**, **Reload** and **Suspend** (the ones that don't fit the state say why). Below the
name come the type and the box; under those, its addresses and forwarded ports. While an operation runs on the machine, a line
beside the type says what it does. A warning about the machine (an outdated guest agent, a spec that changed) has a row of its own at the
bottom. A Windows machine on an evaluation edition has one too: *Evaluation, N days left* (warning colour under 14 days), with a
**Buy a license** link to Microsoft ([windows.md](windows.md#evaluation-and-buying-a-license)); the machine's page has the same
button beside its name.

On the right of a running machine are four **small charts**, one for each of processors, memory, disk and network over the last
half hour, each with its figure now in words. Disk and network draw two lines (read and written, received and sent) and show
their sum; the colours and scales are those of the Usage charts. Hover a chart for the lowest and highest value. A machine that
isn't running shows the same boxes, empty. On a narrow screen the charts go in a row under the machine's name and kind. They
are left out when the daemon keeps no figures. One request serves every machine of an environment.

- its machines, and, in the head beside the name, a **status pull-down** and a **More** menu. The pull-down shows the
  environment's state in short ("Running", "2 of 3 running") or, while an operation runs, which one. Open it for **View log**
  and **Cancel** (while busy), then **Up all**, **Resume all**, **Halt all** and **Reload all**, and after a separator the
  options ("Up with options...", "Reload with options...", "Suspend all", "Force stop..."). What doesn't fit the state is
  shown with the reason. **More** holds **Provision** and **Destroy all...**;
- its **snapshots**: a snapshot of the environment is taken at one moment for all of its machines, and can be restored as a
  whole. One that is missing a machine is marked incomplete;
- its recent **operations**.

![The page of the environment shop: its two machines web and db, the snapshot form with two snapshots, and its recent operations.](images/web-ui/environment.png)

*An environment: its machines, its snapshots and its recent operations.*

Only one operation runs on a machine at a time; a button that cannot be used says why. Some steps run only from the command
line (a trigger or an Ansible run on the host, for instance); the page says so when it skips them. **Destroy** asks first.
It removes the machines, their snapshots and any network that nothing else uses; files in synced folders on the host stay.

## A machine

The header is the same on every tab: the machine's name, then its state, the badges, and a **More** menu. The state is a pull-down (for example "Running"); while an operation runs on the machine it shows which instead ("up running"). Open it for **View log** and **Cancel** (while an operation runs); **Up**, **Resume**, **Halt** and **Reload**; and, after a separator, **Up with options...**, **Reload with options...**, **Suspend** and **Force stop...**. Actions that don't fit the state stay in the list and say why. **More** holds **Provision**, **Package as a box...** and **Destroy...** (which asks first). A Windows machine on an evaluation edition also has a **Buy a license** button.

The machine's page has these tabs (the addresses `…/usage` and `…/log` of the tabs that were here lead to the Usage and Operations sections of the Overview):

| Tab | What it shows |
|---|---|
| **Overview** | Its state, addresses, folders and provisioners (each can be run again alone), the SSH details to copy into a terminal, and its place on your Tailscale network (**Tailnet**: a switch like the one of the Logs tab, with the device and its settings; [tailscale-web.md](tailscale-web.md)). A Windows machine also has a **Console sign-in** row: the user the console signs in, whether it does, and **Show password** (for a minute, with Copy; see [windows.md](windows.md#console-sign-in)). Below them, **Usage**: processors, memory, network and disk over the last hour or day ([usage.md](usage.md); see also [observability.md](observability.md)), and **Operations**: the output of its operations (what `up` and the other actions printed), live while one runs, with **Cancel operation**. |
| **Terminal** | A login shell that the daemon keeps: [web-terminal.md](web-terminal.md). |
| **Screen** | A container's desktop or a VM's console: [screens.md](screens.md). |
| **Logs** | What the machine wrote to its journal, kept by the daemon: off until you switch it on, searchable, with a live follow ([logs.md](logs.md#in-the-web-page)). Needs the package `wei-logs`. |
| **Telemetry** | What applications in the machine sent over OpenTelemetry: off until you switch it on; **traces** as a list with filters and a waterfall of each, and **metrics** as charts ([telemetry.md](telemetry.md#in-the-web-page)). Needs the package `wei-logs`. |
| **Snapshots** | Save one, restore it (with or without starting afterwards), delete it. |
| **Configuration** | What the specification says: hostname, memory, networks, synced folders, provisioners and Incus options. It is read-only: change the Vagrantfile and `reload`. |

![The Overview tab of the machine web: its state, type, box, Incus instance, addresses and guest agent, its forwarded port and folder, and its provisioners with a Run again button each.](images/web-ui/machine-overview.png)

*The Overview tab of a machine.*

![The Operations section of the Overview: the output of the last operation, a snapshot save, with its steps and the result, and a menu of earlier operations.](images/web-ui/machine-operations.png)

*The Operations section: the output of what was done to the machine, live while it runs.*

![The Snapshots tab of the machine site: a form to save a snapshot and a list of its snapshots, each with Restore and Delete.](images/web-ui/machine-snapshots.png)

*The Snapshots tab.*

A stopped machine has no terminal or screen; the tabs say so. The Terminal and Screen tabs stay in the page when you look at
another tab of the same machine.

**Package as a box** (in the machine page's More menu, for one stopped machine) turns it into a box that other machines can be made
from.

## Boxes

A box is an image that machines are created from. The page lists the boxes with their type (container or virtual machine) and
size. **Add box** opens a menu. **Add an image or a box from a URL** takes an Incus image name such as `images:debian/13/cloud` or a download address, and does not start a
machine; the download shows in **Activity** and can be cancelled. **Launch a machine** creates one machine from a box and
starts it, in an environment of the same name; **More options** adds forwarded ports and the like. A box's own page lists the
machines made from it. **Create a Windows box**, the menu's other entry, takes an installation ISO
([windows-box-from-iso.md](windows-box-from-iso.md)).

![The Boxes page: three boxes with their type, size and age, each with Launch and Remove, and the Add box menu button.](images/web-ui/boxes.png)

*The Boxes page.*

## Activity

Every action, whether it came from this page or the command line, is an operation. **Activity** lists them newest first and
filters by environment and by status (running, succeeded, failed, cancelled). Open one for its log, which follows a running
operation live.

![The Activity page: a table of operations with the action, the machines, the status, when it started and how long it took, and a Log button each.](images/web-ui/activity.png)

*The Activity page, newest operation first.*

## AI clients

The page for the AI clients that are connected through MCP: how to connect each (with the commands filled in), the tokens,
the terminals and screens they hold, which you can watch live and take over. See [mcp.md](mcp.md).

![The AI clients page: the terminals and screens that an AI client holds, with Watch and End buttons, and the list of MCP tokens.](images/web-ui/ai-clients.png)

*The AI clients page.*

## Tailnet

The machines that are devices of your Tailscale network, the host's auth key, and what stops machines from joining. A machine is put on the tailnet from its own Overview, every machine of an environment from the environment's page, or from this page, which also lists the environments that put machines made later on it by themselves. See [Tailscale: from the web UI](tailscale-web.md).

## Host

The first section of the Overview (the old `/host` address leads there): the computer that runs Incus and the daemon. Its
operating system, a head line with the Incus and daemon versions and whether the guest agents are up to date, whether virtual machines are available, whether the IncusOS API is on
([api-compat.md](api-compat.md)), memory and disk, and the version of the guest agent in each machine.

![The Host section of the Overview: a head line with the Incus and daemon versions, the operating system, memory and storage use, and the guest agent version of each machine.](images/web-ui/overview-host.png)

*The Host section.*
