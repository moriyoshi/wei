# The web UI

The daemon serves a web UI on `http://127.0.0.1:8460/`. It listens on loopback only and needs a login link:

```sh
wei ui        # or: weid ui
```

The link works once and expires after a minute ([install.md](install.md#opening-the-link-in-a-browser) says how it is
opened and why it is not always). The address is set by `ui.listen` ([configuration.md](configuration.md)); for another
computer, see [From another computer](#from-another-computer). The UI has a light and a dark theme (in the sidebar), works on a
phone's narrow screen, and can be used with a keyboard and a screen reader.

![The sign-in page: it says that a login link is needed and shows the command weid ui, with a Copy button.](images/web-ui/sign-in.png)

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

The sidebar has **Overview**, **Boxes**, **Activity**, **AI clients** and **Tailnet**, then the environments under their own heading. A line at its foot says whether
the page is connected to the daemon.

## Overview

The first page shows the computer that runs everything, then the environments on it. An environment is a group of machines:
the machines of one Vagrantfile, or one machine launched from a box. If Incus isn't ready, a warning comes first, at the very
top. Then the **Host** section, then the environments, each with its machines.

![The Overview from its Environments heading down: three environments, blog, lab and shop, each with its folder, when its spec was sent and its state as a pull-down; each machine pane has its name, its state as a pull-down, its kind, and four small charts with their figures.](images/web-ui/overview.png)

*The first page, from the Environments on: every environment with its machines and their state (the Host section above them has its own picture, below).*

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

## An environment

Open an environment (its name in the Overview or in the sidebar) to see its page. The head has, beside the name, a **status
pull-down** and a **More** menu, and below it are the environment's machines. The pull-down shows the
environment's state in short ("Running", "2 of 3 running") or, while an operation runs, which one. Open it for **View log**
and **Cancel** (while busy), then **Up all**, **Resume all**, **Halt all** and **Reload all**, and after a separator the
options ("Up with options...", "Reload with options...", "Suspend all", "Force stop..."). What doesn't fit the state is
shown with the reason. **More** holds **Provision** and **Destroy all...**.

Below the head and the machines the page has **tabs** (each has an address of its own, such as `/environments/shop/volumes`, which you can link to; the first tab is the page's address itself):

- **Network**: two sections under their own headings, **Tailnet** and **Network access**. *Tailnet* is the environment's own Tailscale auth key and the machines on the tailnet
  (only while the Tailscale feature is on; see [tailscale-web.md](tailscale-web.md)). *Network access* is how each machine is isolated and how it reaches the
  internet, the rules, and the recent connections (see [Network access](#network-access)), with **Add a rule...** at the top right
  (only while the egress feature is on or a machine is isolated). The tab is there while either feature is on, and each section only while its
  own feature is. The address of a section is `…/network#tailnet` and `…/network#egress`;
- **Volumes**: the environment's volumes (see [Volumes](#volumes)), with **Add a volume...** at the top right;
- **Plugins**: the services that ship with the daemon, turned on or off for this environment (see [Plugins](#plugins));
- **Jobs**: the environment's [job queue](plugins.md#jobs-the-job-queue), only while the `jobs` plugin is on: the slots in use and the memory the running jobs hold, and a table of the jobs (running first, then each kind's queue in the order it will run) with the machine, the memory and how long each has waited. A waiting job has **First** and **Up** (take it first, or above the one before it), every job has **Cancel** (it asks first; a running job is stopped by its machine's agent within a few seconds), and the page says in words what a move or a cancel did. The queue is cooperative and the tab says so. A job's name is its machine's text, cleaned. The table follows the queue every few seconds;
- **Snapshots**: a snapshot of the environment is taken at one moment for all of its machines, and can be restored as a
  whole. One that is missing a machine is marked incomplete;
- **Activity**: the last changes of the environment (operations, volumes, network rules), with a link to all of them in [Activity](#activity).

The old addresses of the sections of this page (`…#volumes`, `…#network`, `…#egress`, `…#tailnet`, `…#snapshots`) lead to the tab that has them now, and so does the address of the Tailnet tab that was (`…/tailnet`): it leads to the Tailnet section of the Network tab.
A tab's main action is at the top right of its panel, below the tab bar: **Add a volume...** on Volumes, and **Add a rule...** at the head of the Network access section. **Save snapshot** is the button of the form that
names the snapshot, so it stays beside the name's box.

![The page of the environment shop: its two machines web and db, the tabs Network, Volumes, Plugins, Snapshots and Activity, and the Snapshots tab with the snapshot form and two snapshots.](images/web-ui/environment.png)

*An environment: its machines and its tabs (the Snapshots tab is open).*

A machine whose application waits for a restart has a **Restart pending** badge on its row. Only one operation runs on a machine at a time; a button that cannot be used says why. Some steps run only from the command
line (a trigger or an Ansible run on the host, for instance); the page says so when it skips them. **Destroy** asks first.
It removes the machines, their snapshots and any network that nothing else uses; files in synced folders on the host stay. When no machine of the environment would be left, the dialog also names the environment's [volumes](volumes.md), which are deleted with the last machine (a plugin's data stays).

## A machine

The header is the same on every tab: the breadcrumbs, the machine's name, its type, the badges (a **Restart pending** badge among them while the application in the machine waits for a restart, see [The application inside a machine](#the-application-inside-a-machine)) and the notes about it, and, below them, the banner that asks for that restart. A Windows machine on an evaluation edition also has a **Buy a license** button. The header has no actions: they are in the **Overview** tab (the other tabs have none).

In the Overview's **Status** pane, the **State** row is a pull-down (for example "Running"); while an operation runs on the machine it shows which instead ("up running"). Open it for **View log** and **Cancel** (while an operation runs); **Up**, **Resume**, **Halt** and **Reload**; and, after a separator, **Up with options...**, **Reload with options...**, **Suspend** and **Force stop...**. Actions that don't fit the state stay in the list and say why, and one line under the state says why nothing can be done at all (for example while another operation holds the machine). **Run all...** in the **Provisioners** pane (there when the machine has provisioners) runs them, or only the ones you pick, and **Package as a box...** and **Destroy...** (which asks first) are in the **Other actions** pane below the SSH pane. When one of them can't be used its reason is beside it.

The machine's page has these tabs (the address `…/usage` of the tab that was here leads to the Usage section of the Overview, and `…/log` and `…#log` to the Operations tab, the old addresses `…#tailnet`, `…#ssh-agent` and `…#introspection` of the Overview lead to the sections of the Settings tab, and the Settings tab was called Configuration: `…/configuration` leads to it, and `…/configuration#cfg-main` and the other spec cards to the Spec in the Overview):

| Tab | What it shows |
|---|---|
| **Overview** | Its state (the pull-down of its actions), addresses, folders and provisioners (each can be run again alone, or all of them with **Run all...**), the SSH details to copy into a terminal (host, port and user, the `ssh` command with **Copy command**, a `~/.ssh/config` entry with **Copy ssh config**, and **Download private key**: the key is fetched only when you press it, saved as a file and not kept on the page; a machine with no SSH server says so, and shows the details by itself once sshd is installed and running in it; see [the guest agent](guest-agent.md#watching-the-ssh-server)), for a machine made from a box that is a service (a database or a cache, such as `wei/postgres`) a **Service** pane below it (the service and its version, its state as `ready`, `starting`, `failed` or `unknown` with the daemon's sentence, its ports, the connection string, which has no password, with **Copy connection string**, and the name of the secret volume that holds the password, as a link to the environment's **Volumes** tab, with the path where the machine has it; the password itself is never shown on this page, and the state follows the machine live), a **Parameters** card for a machine whose box has parameters ([below](#the-application-inside-a-machine)), **Other actions** (**Package as a box...**, for a stopped or running machine, and **Destroy...**), and three rows in the status list that only read out whether the machine is on your Tailscale network (**Tailnet**), may use your SSH agent (**SSH agent**, with *No agent for web terminals* when the daemon has none to give them: [ssh-agent.md](ssh-agent.md#web-terminals-and-provisioners)) and has the endpoint for its AI agent (**Introspection**), each with a word of state (what waits for you, what is not supported) and a small **Settings** link to its section in the Settings tab. A machine that has USB devices has a **USB** row too, with how many and a link to the **USB devices** section of the Settings tab ([usb.md](usb.md#in-the-web-ui)). A Windows machine also has a **Console sign-in** row: the user the console signs in, whether it does, **Show password** (for a minute, with Copy) and **Reset password...** (a new one, after you confirm; see [windows.md](windows.md#console-sign-in)). Below those panes, **Usage**: processors, memory, network and disk over the last hour or day ([usage.md](usage.md); see also [observability.md](observability.md)). The **Spec** is the lowermost pane: a read-only view of the last spec the CLI sent, with what only it holds (the box's version, hostname, memory and other sizes, networks, the provisioners' scripts, Incus options) and the environment's project folder and the steps that run only from the CLI. The spec is not repeated where the cards above show it: the machine's type and box, its folders (marked *read only* or *optional*) and how each provisioner went. Change the Vagrantfile and `reload` to change it. |
| **Terminal** | A login shell that the daemon keeps: [web-terminal.md](web-terminal.md). |
| **Screen** | A container's desktop or a VM's console: [screens.md](screens.md). |
| **Logs** | What the machine wrote to its journal, kept by the daemon: off until you switch it on, searchable, with a live follow ([logs.md](logs.md#in-the-web-page)). Needs the plugin `imbh` turned on in the environment (the tab offers a button). |
| **Telemetry** | What applications in the machine sent over OpenTelemetry: off until you switch it on; **traces** as a list with filters and a waterfall of each, and **metrics** as charts ([telemetry.md](telemetry.md#in-the-web-page)). Under the switch, a second one, **Trace this machine's services (eBPF)**, traces the machine's HTTP and gRPC services without changing them: it needs telemetry on, asks first (what it records can hold secrets, and for a container it runs on the host with the power to read the host's memory), and says in words whether it is tracing, starting, waiting, not supported or failing, and why. Needs the plugin `imbh` turned on in the environment (the tab offers a button). |
| **Operations** | What was done to this machine, newest first, as a table: the action, how it went, when it started, and a link to its **Log** (the operation's own page, with the output, live while it runs: [Activity](#activity)). It lists the last 100 operations of this machine, however many newer ones other machines have had. A running operation is on top, with **Cancel**. A **Machines** column shows up when an operation also covered other machines. |
| **Snapshots** | Save one, restore it (with or without starting afterwards), delete it. |
| **Settings** | The **Tailnet** switch with the device and its settings ([tailscale-web.md](tailscale-web.md)), the **SSH agent** policy ([ssh-agent.md](ssh-agent.md#in-the-web-ui)) and **Introspection**, what the machine's AI agent may use of the host's tools ([introspection.md](introspection.md#in-the-web-ui)), then **Volumes** (what the machine mounts: [Volumes](#volumes)) and **USB devices**: the devices of this computer that the machine has, with **Attach a device...** and **Detach...** ([usb.md](usb.md#in-the-web-ui)). They act on the running machine at once, and a setting made here wins over the Vagrantfile's until it is reset. |

![The Overview tab of the machine web: its state, type, box, Incus instance, addresses and guest agent, rows that say whether Tailnet, SSH agent and Introspection are on, its forwarded port and folder, and its provisioners with a Run again button each.](images/web-ui/machine-overview.png)

*The Overview tab of a machine.*

![The Operations tab: a table of what was done to the machine web, each with its result, its start and a link to its log.](images/web-ui/machine-operations.png)

*The Operations tab: what was done to the machine, with a link to the log of each.*

![The Snapshots tab of the machine site: a form to save a snapshot and a list of its snapshots, each with Restore and Delete.](images/web-ui/machine-snapshots.png)

*The Snapshots tab.*

### The application inside a machine

A machine made from a box that knows how its application is launched (the catalog's services, such as `wei/postgres`; the [lifecycle of a box](catalog.md#the-lifecycle-of-a-box)) shows more than the machine's own state.

**The banner.** When the answer of a parameter that the application reads only when it starts has changed (a parameter that the box says needs a restart), the application keeps working with the old one, and a banner appears under the machine's header, on every tab: "*log_level* changed. The application needs a restart to use it." The names are the box's own parameter names, shown as text. **Restart application** does not restart anything by itself: it opens a confirmation. **Not now** puts the banner away for this view of the page only; it is back when the page is loaded again, and when another parameter waits. The same state is in the **Restart pending** badge of the header and of the machine's row in its environment, and in every window and at the command line, because it belongs to the machine and not to the page: a window that is open shows or clears it without a reload, and a restart by anyone (at the command line, by hand in the machine, or after a crash or a reboot) clears it. The web never restarts in the same click as a change that it saves, and `up` from this page never asks for it.

![The header of the machine cache, with a Restart pending badge and the banner "databases changed. The application needs a restart to use it" with the buttons Restart application and Not now.](images/web-ui/machine-restart-pending.png)

*The banner under a machine's header.*

**The confirmation** says what becomes unavailable and for how long: the application in this machine, for up to as many minutes as the box allows it to take to answer again (the box's `restart_timeout`), with its connections dropped; the machine itself is not restarted. **Take a snapshot first** is off until you tick it: the page then saves a snapshot of the machine named `wei-pre-restart-` and the time, waits for it, and only then restarts. If the snapshot fails, the application is **not** restarted and the dialog says why; closing the dialog while the snapshot is being taken also ends it there. The button is off, with its reason beside it, when the machine isn't running, when another operation holds it, when the box has no launcher, or when the guest agent in the machine is too old (update the agent first).

![The confirmation: "Restart the application", what becomes unavailable and for how long, the unchecked box Take a snapshot first, and the buttons Cancel and Restart application.](images/web-ui/machine-restart.png)

*The confirmation.*

**While it restarts**, the banner says "Restarting the application..." with a link to the operation's log (the **Operations** tab and [Activity](#activity) list it as *restarting the application*), and goes when the application answers again. **If it does not come back**, the banner says "The application did not come back" with the reason that the daemon gives, and that nothing was rolled back: the application may be down, and the change stays pending until a restart works. **View log** opens the operation; **Restart again** asks again (with the same confirmation); the way back is to change the answer back in the Vagrantfile and run `up`, or to restore the snapshot you took first.

**The Parameters card** lists what the machine has for each parameter of its box: the name, the title the box gives it, the value, and what a change of it needs: *fixed when the machine is made* (a different answer is refused), *applied at once*, *applied by the box's configure step* (no restart), or *applied after a restart*. A parameter that waits for one now says *applied after restart*, with the badge colour. The value is the box's own text, shown as text: a long or many-line value (a certificate) is folded to its first lines with **Show all**, and a value that the daemon cut short says *(cut)*. The card is a read view: change an answer in the Vagrantfile and run `up`. A secret is never listed (the service's password is not here, nor anywhere on the page), and a machine whose box has no parameters has no card.

![The Parameters card of the machine cache: zone, log_level, maxmemory, databases and a certificate chain folded to its first line, each with what a change of it needs, and databases marked as applied after restart.](images/web-ui/machine-parameters.png)

*The Parameters card.*

A stopped machine has no terminal or screen; the tabs say so. The Terminal and Screen tabs stay in the page when you look at
another tab of the same machine.

**Package as a box** (in the Overview's Other actions pane) turns the machine into a box that other machines can be made
from (compressed with zstd where the host has it: [cli.md](cli.md#package)). **Make a box...** in the **More** menu of an environment's page does the same for
a machine you choose in the dialog (no choice is asked when the environment has one machine that can be packaged). Both work on a stopped machine and on a running one.
For a running machine the dialog asks how it is copied: **Copy it while it runs** takes a snapshot of the machine and makes the box from that, the
machine keeps running, and the copy is **crash-consistent** (what the disk held at that moment, as if the power had been cut: a program that was writing may have left a file
half done); **Stop it first** shuts the machine down cleanly and then makes the box, a clean copy, and the machine stays stopped. The dialog also lists the
plugins the box suggests: the built-in plugins that are on in the environment are ticked, and you can untick any of them or tick others
([catalog.md](catalog.md#suggested-plugins)). Nothing is turned on by the box. The machine's own identity and keys are not in the box
([what is left out](cli.md#package)). The operation shows as a toast with a link to its log, as the other long ones do; the new box appears in **Boxes** when it is done. A Windows
machine can only be stopped first.

## Boxes

A box is an image that machines are created from. The page lists the boxes with their type (container or virtual machine) and
size. **Add box** opens a menu. **Add an image or a box from a URL** takes an Incus image name such as `images:debian/13/cloud` or a download address, and does not start a
machine; the download shows in **Activity** and can be cancelled. **Launch a machine** creates one machine from a box and
starts it, in an environment of the same name; **More options** adds forwarded ports and the like, and **Network** makes the
machine isolated (see [Network access](#network-access)). A box of the [catalog](catalog.md#the-parameters) that has **parameters** (a service such as `wei/postgres`, or an entry of your own) adds a **Parameters** group above
**More options**, with one field for each parameter: its title, what it is for, the default as the placeholder, and a tag *required* for the ones you must answer (the group is open when there is one, and **Launch** waits for it).
A field is a single line unless the entry says the parameter may have several lines; the pattern is checked as you leave the field, without repeating what you typed, and a refusal of the daemon is shown under the field it names. A blank optional field sends nothing, so the default applies.
A **Plugins** group (closed) lists the plugins that ship with the daemon: tick one to read what it may do and the permissions it requires, and the button then says **Accept and launch**; the plugin is turned on before the machine starts ([plugins.md](plugins.md#turning-one-on-as-the-machine-is-made)).
A box that **suggests plugins** opens the dialog with the group open and those plugins ticked (marked *suggested by this box*), each with its permissions as if you had ticked it; untick what you don't want. A suggestion of a plugin the daemon doesn't have is shown as unavailable and left out. **Add a box** has a closed **Suggested plugins** group to choose them; the box's row says *Suggests plugins: ...*, and the box's page has a **Suggested plugins** card with **Save suggestions** ([catalog.md](catalog.md#suggested-plugins)).
The service's own password is not in the dialog: the daemon makes it. To put **more machines in an environment that a launch made**, use [**Add a machine...**](#add-a-machine) on its page; the launch dialog always makes a new environment. A box's own page lists the
machines made from it, and a box that the [catalog](catalog.md) built says so (a **catalog** mark, and its entry on the box's page). **Create a Windows box**, the menu's other entry, takes an installation ISO
([windows-box-from-iso.md](windows-box-from-iso.md)).

Below the boxes is the **Catalog** section: the ready-made boxes that this computer builds from a recipe (`wei/postgres`, `wei/k3s`, the entries of
your administrator's directory), with their versions, what each build may reach, which are built here, a **Build...** button for each, and the
entries that were left out and why. See [catalog.md](catalog.md#in-the-web-ui).

![The Boxes page: six boxes (two images, a team box and three that the catalog built, marked catalog) with their version, type, size and age, each with Launch and Remove, the Add box menu button, and the top of the Catalog section.](images/web-ui/boxes.png)

*The Boxes page, with the start of the Catalog section.*

![The launch dialog of a catalog box that has parameters: a Parameters group with a required license key, an optional team name and a multi-line field for certificates, each with its description, and the Launch button.](images/web-ui/launch-parameters.png)

*The launch dialog's Parameters group.*

![The launch dialog with the Plugins group open and the certificate manager ticked: what it may do, the permissions it requires, the manifest's hash, and the Accept and launch button.](images/web-ui/launch-plugins.png)

*The launch dialog's Plugins group.*

## Add a machine

An environment that a launch made (the page says *Launched from ...*) takes more machines. Its page has **Add a machine...** among the actions, beside **More**. It opens a dialog:

- **Box**: the boxes a machine can be made from, with the one the environment was launched from chosen. The image of a plugin is not offered, and a virtual machine is not on a host that cannot run one.
- **Name**: a free one is filled in from the box's name. It must not be the name of a machine of this environment, nor of a plugin (the daemon says which).
- **Parameters**, **More options**, **Network** and **SSH agent**: the same fields as the launch dialog, for this machine alone. Ports, resource sizes, the way out and the destinations are the new machine's; the other machines are not touched.
- **Plugins**: the plugins that are on in the environment and serve every machine are listed as already on: they serve the new machine too. A plugin that serves only some machines (a [third-party plugin's machine list](plugins.md#turning-one-on-as-the-machine-is-made)) shows **Also include the new machine in ...**, unticked: the new machine is served by it only if you tick it. The plugin's permissions are not shown again; it keeps what you accepted, and its machine list is the only thing that changes.

**Add machine** makes the machine and starts it, alone: the machines that are there keep their state (a halted one stays halted). The dialog shows the progress, then **Open terminal** and **Machine page**. If the machine does not start, it stays in the environment: the dialog says so, with **View log** and a link to its page, where **Up** tries again and **Destroy** removes it.

An environment of a Vagrantfile (the page says *Project folder ...*) takes its machines from the file. The button is there but off, with the reason beside it: *Its machines come from its Vagrantfile. Add the machine there and run `wei up`.* The same holds on the command line: [`wei env add-machine`](cli.md) is refused with that sentence.

Destroying machines works as before: the environment is forgotten only when its **last** machine is destroyed (whichever way it got its machines), unless a plugin is on in it or has data in it.

## Activity

**Activity** is the daemon's change log: what changed in the environments, and who changed it, newest first. It lists

- **operations**: one line when an action starts and one when it ends (every action, whether it came from this page or the command line, is an operation); open one with **Log** for its output, which follows a running operation live, and **Cancel** while it runs;
- **volumes**: a volume made, resized or deleted, members, mounts and unmounts (also those a program in a machine asked for), which keys of a config or secret volume changed (never a value), and what the Vagrantfile's volumes did;
- **SSH servers**: when a machine's SSH server is found (also when it runs again), stops or is gone, as the machine's guest reports it (a restart of the server that ends within a short while is no change). The line says only the state, and is made by the machine;
- **services**: when the service of a machine made from a box that is one (a database or a cache) has done its first start, is ready, has stopped answering or has failed. The line says the state;
- **the application** (kind *Application*): the settings of a box's application applied by its configure step, a restart waiting for a change of named parameters, the application restarted, and nothing waiting any more. The line names the parameters and never a value;
- **public Funnel rules** (kind *Public (Funnel)*): a person opening or closing a [Funnel](tailscale.md#funnel) rule of a machine, or declining a Vagrantfile's ask, with the public port, the machine's port, the public address that was confirmed and where the rule came from; and the daemon ending a rule by itself, with the reason. Never a visitor;
- **network rules**: a rule that a person added, changed or removed, the rules that came from the answer to a question, the Vagrantfile's rules when they change (only what differs from last time), the setting `ask`, and the CA made again.

Each line says what happened, where, who made it (a person, the Vagrantfile, a machine, or the daemon), and how it went. The three filters, **Environment**, **Kind** and **Made by**, are kept in the address, so that a view can be linked: `/activity?env=shop&kind=volume`. **Show older** lists more. The page is live: a change appears as it is made.

The log is kept by the daemon, in one file of its state directory that survives restarts and is cut by size ([configuration.md](configuration.md#the-change-log)); the lines of an environment that was forgotten stay in it until they rotate out. The traffic of a machine is not in it: that is the audit of [egress](egress.md#limits-and-the-audit). The same list is `wei changes` ([cli.md](cli.md)).

![The Activity page: a table of changes with what happened, where, who made it, how it went, when, and a Log link on an operation.](images/web-ui/activity.png)

*The Activity page, newest change first.*

## AI clients

The page for the AI clients that are connected through MCP: **How to connect** (a fold-out, with the commands filled in for each client), the terminals and screens the clients hold, which you can watch live and take over, and the **Access tokens**. A screen whose client has read the machine's clipboard says so under its state ("It read the clipboard 2 minutes ago.", as the watching page does, never what was read). See [mcp.md](mcp.md).

![The AI clients page: a folded How to connect section, the terminals and the screens that an AI client holds, each with Watch and End buttons, and the Access tokens with their table.](images/web-ui/ai-clients.png)

*The AI clients page.*

## Tailnet

The machines that are devices of your Tailscale network, the host's auth key, and what stops machines from joining. A machine is put on the tailnet from the Settings tab of its own page, every machine of an environment from the environment's page, or from this page, which also lists the environments that put machines made later on it by themselves. See [Tailscale: from the web UI](tailscale-web.md).

## Network access

A machine can be isolated, so that it reaches the internet only through the guest agent, and only where a person said it may
([egress.md](egress.md)). The web UI is where that person answers, and where the rules can be read and changed.

**Requests.** When a machine asks for a destination that no rule covers, a **tray** opens at the bottom right of the page, with
a card for each request. The top bar (and the sidebar's foot, beside **Live**) has a **shield** with the number of requests that wait; it is there whenever a
machine is isolated, also when nothing waits, and the page's title starts with the count too, `(2) Overview - wei`, so a tab in the
background shows it. On the Overview, an isolated machine has a chip (*Isolated, with peers*, *Isolated, with open peers* (a warning), *Isolated, alone*) and how it reaches out
(*via proxy*, *via transparent*). A card says which machine wants to reach what
(`web (shop) wants to reach archive.ubuntu.com:443 (tcp)`), how it reaches out (`via proxy` or `via transparent`), how many times
it tried and how long ago the first was, and how long the connection waits (`waits 1:48 more`; the machine's program gets a
refusal when the time is up). An address that has no name says so; when the machine looked the address up by name a moment ago,
the card lists those names. A request for a name, not a connection, is a **DNS lookup**. When the machine says which
name it is connecting to (the name in its TLS hello or its `Host` line, read by the host, for an address that no lookup names), the card
shows it as *The machine says it is connecting to ...*: it is the machine's word, and an answer applies to the address and port
above, never to that name. When the machine reports which
program asked, the card shows it, marked *as the machine reports it*: it is not checked. A name that has a different form in
Unicode (one that can look like another name) shows both.

![The tray of network access requests: two cards, one from the machines web and db for registry.npmjs.org port 443 and one from web for a UDP lookup of pool.ntp.org, each with Allow once, Allow always, Deny and Deny always.](images/web-ui/egress-tray.png)

*The tray, with two requests.*

Four buttons answer:

| Button | What it does |
|---|---|
| **Allow once** | Allows it for a few minutes (the tooltip says how long: the daemon's `egress.once_seconds`), then it is asked again. |
| **Allow always** | A rule for every machine of the environment, for this name and port. The arrow beside it opens the other choices the daemon suggests (this name with any port, `**.domain`: any name under the domain) and **Only web**, **Only db**, one for each machine that asked: the rule is for that machine. |
| **Deny** | Refuses it for a minute. |
| **Deny always** | A rule that refuses it for the environment. |

The tray never takes the keyboard focus, and it does not block the page: carry on and answer when you want to. A screen reader
hears one line for each new request ("Network request: web wants archive.ubuntu.com port 443. 2 waiting."); the tray is a
region named *Network access requests*, which the shield opens and closes, and **Esc** collapses it. The countdown is text and
is not read out every second. Everything a machine says (the destination, a program, a name) is shown as text, cut in the
middle when it is long, with the whole of it in the tooltip.

Every window that is open shows the same cards, and an answer in one takes the card away in all. If two people answer at once,
the second is told what was decided (*Already denied always in another window*) and the card goes. A request that nobody answered in time stays under
**Network** of its environment as *gave up waiting*: answering it makes the rule for the machine's next try.

**The Network access section** of the Network tab of an environment page shows, for each isolated machine, how it is isolated (*Isolated, with peers*,
*Isolated, alone*), how it reaches out (*via transparent*, *via proxy*, *no way out*; *(default)* when the Vagrantfile did not
say), and whether that works (*Egress: Working*, or *Not working* with the reason and what to do, for example an agent that
is too old). A machine that was muted after repeated denials has **Unmute**. A machine with a speed limit says *Speed limit: 512 KiB a second,
each way* (the lower of its own and the daemon's), and a line below the machines tells the daemon's own limit
(`egress.limits.bytes_per_second`) and whether a lookup of an unknown name asks you (`egress.dns.gate`: *strict*) or waits for the
connection (*connect*).

The **Rules** table has the rules of the Vagrantfile and the ones people made. Each row shows its source (*Vagrantfile*, *You*,
*Daemon*), allow or deny, the destination (and the machine, if it is for one), the protocol and ports, the hits, when it was
last used and when it ends. A rule that the daemon does not apply says why (*Capped*: outside what its configuration lets
anybody allow; *Proposed*: the Vagrantfile lists it and waits for you; **Adopt** takes the proposals). **Delete** removes a rule you
made, and **Edit** changes it (the dialog has the same fields as the one that adds a rule, and replaces the rule by what you save);
a rule of the Vagrantfile is changed in the Vagrantfile. **Forget my rules** removes every rule that people made, after
asking, and leaves the Vagrantfile's. **Add a rule...**, at the top right of the section (also when there are no rules yet), opens a
dialog that adds a rule with the Vagrantfile's grammar (`[tcp://|udp://|any://]name[:port[,port]]`, where a name may be `*.domain` (one label under it), `**.domain` (any name under it),
an address, a CIDR or `*`; `:*` says any port, as leaving the port out does: `**.ubuntu.com:*`), for the environment or one
machine, for ever, for an hour, a day or until the machine stops. **Recent connections** lists what the daemon remembers, with
filters for *Allowed*, *Denied* and *Refused*.

![The Network tab of the environment shop: the Tailnet section with its auth key and the machines on the tailnet, then Network access with its machines, how they are isolated and whether they trust the certificate authority, the rules table with its buttons, the certificate authority with its fingerprint, and the recent connections.](images/web-ui/environment-network.png)

*The Network tab of an environment.*

**Looking inside HTTPS.** Under *Look inside HTTPS, limit requests, add a header*, the dialog of a rule has more: **Look inside HTTPS**
has the host end the encryption with the environment's own certificate authority, read each request, and make its own encrypted
connection to the real server ([egress.md](egress.md#looking-inside-https)). Then **Methods** (`GET, HEAD`) and **Paths**
(`/v2/, /acme/`) say which requests the rule lets through; leave them empty to let all through. **Client certificate** (only while *Look inside HTTPS* is on) picks one of the environment's imported client certificates for a server that asks the host for one ([egress.md](egress.md#client-certificates)). A rule that does this says
*Inspects HTTPS* in the table, with the methods and paths. Each isolated machine says whether it trusts the authority (*HTTPS
inspection: the machine trusts the CA*, *being installed*, *not working*, *not possible here*, with the reason). Below the rules, **HTTPS
inspection** shows the authority's fingerprint (SHA-256), its subject and when it ends; **Download certificate (PEM)** saves the
public certificate, for a program that carries its own list of trusted authorities, and **Make a new one** replaces the
key and certificate after asking (the agents change the machines' trust; a certificate you added by hand must be replaced).

**Headers the host adds.** A rule that looks inside HTTPS can add headers to its requests (for example `Authorization` with a
token), so that the machine can use a private service without ever holding the token. Each header is a name and a value typed
in a password box. The value is **write-only**: it is sent in the one request that sets it, kept by the daemon, and never shown back
(not here, not in the API, not in the logs); this page keeps it nowhere, not in its memory after the request, not in the browser's
storage. A header that exists says *set*, with **Replace** (a new value, in an empty box) and **Clear**; leave it alone and it
keeps its value. If the daemon refuses the request, the boxes are emptied, so type the values again. A header goes to one name,
`*.name` or `**.name`, never to an address or `*`, and never to plain HTTP from this page.

A checkbox at the foot, off by default, asks the browser to **notify you of a new request while the tab is hidden**. It is kept
in this browser only. A notification names the machine and the destination (or what a signature is for), as plain text, and nothing else the machine sent.

**Launching an isolated machine.** In the launch dialog, **Network** has three choices of *Isolation* (*Normal*; *Isolated*, where
the machines of the environment can talk to each other; *Isolated, alone*), then *How it reaches the internet* (*Proxy*,
*Transparent*, *Not at all*; the way that fits the isolation is chosen for you), a box for the destinations to allow (one on each
line, in the same grammar; they become **your own rules** for the machine, listed as *You* with **Edit** and **Delete**), a **Speed limit** in KiB a second (each way; empty for none of its own, and not offered when there is no way out), and
**Ask me when something else is needed**. With *Isolated*, **Peers' network** chooses *Filtered* (each machine is held to its own MAC and IP address; the default) or *Open* (no filter, with a warning that a machine can then redirect its peers' traffic). A choice that the daemon does not allow is off, with its reason (the
host cannot carry the transparent way out or the filter; its configuration forces isolation or forbids open peers).

## Volumes

The environment's **Volumes** tab ([volumes.md](volumes.md)). Each volume shows its kind (shared, config or secret), where it came from (a person, or the Vagrantfile), how much it holds, and its members.
**Add a volume...** is at the top right of the tab. The members are a table with a caption (*Members of NAME*) and the columns *Machine* (with *On request* and where the entry came from),
*Path* (with the owner and mode of the files of a config or secret volume), *Access* (read-only or read-write), *Mounted* (how the volume stands on each machine the entry covers: attached, waiting for a stopped machine, mounted on request,
not possible here, failed, with the reason, and for a config or secret volume the version the machine holds, with **Mount** and **Unmount** for a member that mounts on request) and **Remove**.
The table scrolls sideways inside its box on a narrow screen. A volume that no machine has says so, in place of the table. **Add a member...** is at the top right of the volume, in the row of its name, and opens a dialog with the form (a machine name or a pattern, the path, the access); the dialog keeps its own errors.
A member that the Vagrantfile wrote can only be changed in the Vagrantfile. You can also delete volumes. The form that adds a volume checks the name before it asks.

A config or secret volume lists its files. A config file opens in a box with its text; saving it replaces the file in every machine that has the volume, within a moment. A secret's file shows its name, its size and **set**, and nothing of the value:
**Replace** opens an empty password box (a value of several lines, a key, goes in with **Upload...**), and the value is cleared from the form as soon as the request is sent, whatever the answer. A name that looks like a secret's
(`db_password`, `tls.key`) is refused for a config volume, naming it.

**Uploading files and folders.** Above the list, **Add a file...** writes one file by hand; **Upload...** is one button with a menu: **Files...** chooses several files and **A folder...** chooses a whole folder (a button and a menu, so a keyboard and a screen reader have the same way in as the mouse). You can also drop files or a folder on the list: while you drag, the list gets a dashed outline and says *Drop files or a folder here to upload them to NAME*.
Nothing is sent at once. A dialog lists **every** file with its size and what the upload does: *New file*, *Replaces the file* (the volume has a file of that name), or *Can't be taken*, with the reason: the file is in a subfolder (a volume's files have flat names; the row names its path), the name is not one (the review says which part: a `/`, a control or invisible character, a character that Windows does not allow, a dot or a space where it can't be, a Windows device name such as `con`; Japanese and other scripts, spaces and parentheses are fine, see [file names](volumes.md#file-names)), a name that differs from another file's in case only, the file is over 1 MiB,
the name looks like a secret's in a config volume, or the selection is over 128 files or 4 MiB with what the volume holds. **Upload N files** stays disabled while any file can't be taken; the choice *Leave out the files that can't be taken, and upload the others* is yours to tick. All the files go in one request, which the daemon applies whole or not at all, and its refusal is shown in the dialog. A file that is text goes as text and any other as bytes; a secret's values are read when the request is made and are not kept or shown. The changes of the volumes (which keys changed, never a value) are in [Activity](#activity): the link under the volumes opens it for this environment.

![The Volumes tab of the environment shop: a shared volume cache with two members in a table and two snapshots, and a config volume app with one member, its two files and one snapshot, each volume with its Add a member button at the top right, a Snapshots part with Save a snapshot, and Export and Delete in its foot; Add a volume and Import a volume at the top right of the tab, and a line that says what the snapshots count for.](images/web-ui/environment-volumes.png)

*The Volumes tab of an environment.*

The machine's **Settings** tab lists the volumes the machine has, with the same states, and a Mount and Unmount button for those that mount on request.

When the daemon has a cap on shared volumes (`volumes.max_total_bytes`, [configuration.md](configuration.md#volumes)) the tab shows a meter of how much of it the shared volumes of all environments use (the part that snapshots take is marked: each counts at its volume's size), and the form that adds a volume refuses a size over it, under the Size field. A member that a person allowed on a machine's request says *Allowed on request*.

Each shared or config volume has a **Snapshots** part ([volumes.md](volumes.md#snapshots)): **Save a snapshot...**, and **Restore** and **Delete** for each, which ask first. Restoring a shared volume is refused while a machine that has it runs, and the dialog names the machine. A snapshot that would take the volumes over the cap is refused, naming it.

Each shared or config volume has an **Export** button that saves the volume with its snapshots as a file: an ordinary browser download, streamed to the disk by the browser in every browser, from a link that works once and for a minute. A secret volume has none and says why. **Import a volume...** is at the top of the tab: choose an archive, and optionally a name, and the volume is made with no members; a refused archive says what is wrong with it. A kept volume (its environment was removed with the volumes kept) has an **Export** button in its row too ([volumes.md](volumes.md#export-and-import)).

### Certificates

Below Network access, the Network tab has a **Certificates** section ([egress.md](egress.md#the-certificate-manager)): the environment's
certificate manager, the `certs` plugin that HTTPS inspection runs on. While the plugin is off it says so and links to the Plugins tab,
where you turn it on (a rule with **Inspect** is refused until then, with the reason at the field and a **Turn on certs** button that opens the plugin's own
dialog: you read what it requires and accept it, and the rule form stays as it was; turning it on adds no rule). While it runs it shows the two
authorities ([egress.md](egress.md#the-two-authorities)), one card each: the **environment CA** (the root of the environment's own names, which
every machine with the guest agent trusts while the plugin is on) and the **inspection CA** (the root of HTTPS inspection, which they trust only while a rule inspects).
A card has the root's name, fingerprint and dates, the zone, what the root may sign (*Signs only* the zone and the peers' range for the environment
CA; *Signs none of* them for the inspection CA), the issuer under it, **Download environment CA (PEM)** or **Download inspection CA (PEM)**, a copy
button, and **Make a new environment CA** or **Make a new inspection CA**, which asks first and says what it does to the machines (making the
environment CA again revokes the certificates it signed, and the agents make them again). The inspection CA's own button in Network access
stays too. An isolated machine's row in Network access has a second line for the environment CA (*Environment CA: the machine trusts it*, *being installed*,
*not installed*, *not possible here*; a machine that is not isolated has the environment CA too, and is not in that table), the requests that wait, what the environment trusts of servers (authorities for some names, and pinned keys; each added with a
form and removed after a question), and the issuance log (which names were made a certificate for, for which machine, until when, by
whom; it can be filtered by kind and never holds a key).

The **Machines' own certificates** part ([egress.md](egress.md#certificates-for-the-machines)) is there while the plugin runs. It says how long
a certificate lasts (**Change** sets 1 to 90 days), lists what Vagrantfiles ask for (**Grant** adopts it, **Decline** keeps it from coming back), the machines
that may hold certificates and the names they may have (**Grant a machine...** adds or replaces a grant, with more names; a wildcard, a name outside the zone
or a name another machine holds is refused at the field; **Revoke** takes a grant away after a question and revokes what the machine holds), and the certificates
that are live, each with its names, serial, end date and state (**Revoke** asks first). **Issue a certificate...** has one made for a machine: with a
certificate request of yours the key stays with you; without one the plugin makes the key and the dialog shows it **once**, with downloads
for it and the certificate, the issuer and the root. The page does not keep the key: closing the dialog drops it. A machine's **Settings** tab has a
**Certificates** card that says whether the machine may hold certificates, what its Vagrantfile asks for and the certificates it holds (it changes
nothing: the environment's section does).

The **Client certificates** card (whether or not the plugin runs) lists the certificates the host presents to a server that asks for one
([egress.md](egress.md#client-certificates)): name, subject, issuer, serial, end date, SHA-256, the rules that name it and when it was last used. **Import a
certificate...** takes a name, the certificate and the key, each from a file or pasted (the key's box shows dots); a PKCS#12 file, a key with
a passphrase, a key that does not match, a CA or an expired certificate is refused at its field. The key is sent once and the daemon never
shows it again: the form clears it as soon as the request is sent, and **Download** gives the public certificate only. One that ends within 14 days
is a warning above the list. **Remove** asks first and names the rules that use it (they stay, marked *Not imported*).

A request to trust a server's authority is a card in the **tray**, as the questions are, and in the section: what the server showed (its
name, who issued it or that it is self-signed, the fingerprint and date, the machines that asked and how often). **Trust for NAME**
makes it trusted for that one name only; **Dismiss** forgets it. When the plugin is not running, a banner in the tray says what happens to HTTPS
inspection in that environment and why: it goes on only for names the host already has a certificate for, or (when you opted out) it is refused;
a link leads to the section. The **HTTPS inspection** card of the Network tab has the checkbox *Keep inspecting names the host has a certificate for
while the certificate manager is not running* (on by default); unchecking it is the opt-out, and the card says what is true now. In a machine's network access, the programs that trust
the CA are listed as the machine's agent reported them (*covered*, *not covered*, *unknown*), as text.

## Plugins

The environment's **Plugins** tab ([plugins.md](plugins.md)). Each plugin that ships with the daemon has a card with its state (*Off*, *Starting*, *Running*, *Waiting for a running machine*, *Failed*), the reason when it is not running, the machines it is connected to, how many calls it has had (made, refused, failed) and how often it was started again, and the volume that holds its data.

**Add plugin...** opens a file picker for a third-party package ([plugins.md](plugins.md#third-party-plugins)); its card has a **Third-party** badge, the publisher with *(claimed)* and the first 8 digits of the digest, and its review comes before anything runs. **Turn on...** shows what the plugin may do (its container, its volume, its endpoints and who may call each, what it may ask of the daemon, and that it reaches nothing on the network) and turns it on when you confirm; if the manifest changed while the dialog was open, the daemon refuses and you read the new one. **Turn off...** keeps the plugin's data, and offers to delete it with a box that is not ticked. Only a person does this: over a plain `http` address of another computer the daemon refuses, and the dialog says so. A plugin's data is listed in the Volumes tab as the plugin's. While the plugin is on there is nothing to change in it (the daemon refuses); once the plugin is off, the volume has a **Delete** button that asks, naming the plugin and saying that its data is lost for good, and then does what *Turn off* with the box ticked does.

## Removing an environment

**Remove environment...** is in the **More** menu of an environment's page. It is off while any machine exists (it names them and says to destroy them first: an environment whose machines are all *not created* can be removed). The dialog says that the
environment's egress rules, SSH-agent policy and introspection grants are forgotten with it. When the environment has volumes of yours it lists each (name, kind, size) and asks you to choose **Keep the volumes** or **Delete the volumes**: no choice is made for you, and deleting wants the environment's name typed. The data of its [plugins](plugins.md#where-it-keeps-its-data) is not in that question, because it is not yours to keep: a line under the list names each plugin whose data is deleted with the environment, and there is no way to keep it. An environment with nothing but a plugin's data asks nothing. The page then goes to the Overview.
Kept volumes ([volumes.md](volumes.md#removing-an-environment)) are listed on the Overview under *Kept volumes*, each with **Delete**, and on the page of an environment that no longer exists.

## Requests from machines

Four things can wait for you besides network access: a program in a machine that wants to **sign with your SSH key**
([ssh-agent.md](ssh-agent.md)), a Vagrantfile that **asks for tools for the machine's AI agent** ([introspection.md](introspection.md)), and a program that asks for a **volume** its machine is not a member of, when the daemon lets it ask ([volumes.md](volumes.md#requests-of-machines-that-are-not-members)), and a Vagrantfile that sets **Incus options** that are not on the daemon's list of safe ones ([vagrant-compat.md](vagrant-compat.md#incus-options-incus_config)). All
use a second tray, *Requests from machines*, which opens at the bottom right above the network tray, with a card for each. The
top bar has a second shield for it (only while something waits), and the page's title adds the signatures that wait to its count. The tray works as the
network one does: it never takes the focus, a screen reader hears one line for each new request, **Esc** collapses it, every window shows the same cards and an
answer in one takes the card away in all. A Vagrantfile that asks for **certificates** for a machine ([certificates.md](certificates.md)) is a card too, with **Grant** and **Decline**.

![The tray of requests from machines: a card from web that wants to log in to github.com, with Allow once, Allow for 15 minutes and Deny, and a card from db whose Vagrantfile asks for tools for its AI agent, with a warning for the scope of every machine and Adopt and Decline.](images/web-ui/requests-tray.png)

*The tray, with a signature and a Vagrantfile's request.*

A signature card has **Allow once**, **Allow for 15 minutes** (with a menu of other lengths) and **Deny**. A card for a Vagrantfile's
requests has **Adopt** and **Decline** and the warning that goes with a wide scope. A card for Incus options shows each key with its value and the reason it is held back (the machine is made without it), and has **Allow** and **Decline** for each key and **Decline all**; an allowed option reaches the machine at its next reload, and the machine's Overview shows how each key of its `incus_config` stands, with **Take back** for one you allowed. A volume card says which machine wants which volume and where, and has **Allow once** (until the machine stops), **Allow as a member** and **Deny**, with an **Access** choice (read-only by default) for a shared volume; a config or secret volume is always read-only and the card says so. Over plain `http` from another computer the buttons are off and the card says where to go. What a machine says (the user, the program, a host name) is shown as text, cut in the middle.

## Host

The first section of the Overview (the old `/host` address leads there): the computer that runs Incus and the daemon. Its
operating system, a head line with the Incus and daemon versions and whether the guest agents are up to date, whether virtual machines are available, whether the IncusOS API is on
([api-compat.md](api-compat.md)), memory and disk, and the version of the guest agent in each machine.

![The Host section of the Overview: a head line with the Incus and daemon versions, the operating system, memory and storage use, and the guest agent version of each machine.](images/web-ui/overview-host.png)

*The Host section.*
