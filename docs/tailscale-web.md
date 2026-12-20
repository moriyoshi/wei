# Tailscale: from the web UI

Everything the [tailnet command](tailscale-cli.md) does for one machine can be done in the [web UI](web-ui.md): the **Tailnet** page in the sidebar, and a **Tailnet** section in the Settings tab of each machine (its Overview has a row that says whether it is on the tailnet, with a link). Read the [overview](tailscale.md) first. The feature is off until you turn it on, with the switch at the top of the Tailnet page.

## The Tailnet page

| Part | What it shows |
|---|---|
| **Tailscale** (the switch) | The feature's state: **Off**, **Starting**, **On, waiting for a key**, **Running**, or **Failed to start** with the reason systemd gave. **Turn on** starts the host program (no restart, nothing to install); **Turn off** asks first and says what happens: the program stops, the devices go offline, their keys are kept and the machines stay chosen. If `tailscale.enabled` in the configuration file settles it, the button is disabled and says so. |
| **Host program** | **Connected** when the host program asked the daemon for its machines in the last 15 seconds, else **Not running**. |
| **Tailnet** | The name of your tailnet (its MagicDNS suffix), once a machine has joined. |
| **Auth key** | Whether a key is kept. The key itself is never shown. **Set the key**, **Replace the key** and **Remove the key** are here. |
| What stops machines | Each problem the daemon sees, saying what to do (no key, the program is away, a key that was refused). |
| **Machines on the tailnet** | Every machine that is a member, in all environments: its device name (the name the tailnet gave, with the name that was asked for when they differ), its state, its addresses and its settings, with **Settings** and **Take off** for each. |

The page follows changes as they happen; there is nothing to reload.

## Funnel

A machine's **Tailnet** section has a **Public on the internet (Funnel)** part once the machine is a member. It lists what is open (the
public address, the machine's port it leads to, its state, and **Close**) and a button for each public port that is free (**Make
public on port 443...**). The button opens a dialog with the sentence *Anyone on the internet can reach this service. Nothing on this
computer or in the tailnet's rules asks them who they are.*, the machine's port and a field where you **type the public address**;
the button that makes it public stays off until what you typed is the address. Closing asks nothing.

What a Vagrantfile asks for is not open: it is a card in the **requests tray** (the key in the top bar), on the Tailnet page and in this
section, with **Allow...** (the same dialog, with the machine's port filled in) and **Decline**. Anything public is shown by a red
**Public** badge next to the machine in every list and on its page, and by a notice at the top of every page that says how many
services are public. A page that came over plain `http://` from another computer does not open or allow Funnel (the dialog says so);
use `https`, the loopback address, or the command line. When the daemon forbids Funnel (`tailscale.funnel: forbid`) the section says so
and offers nothing.

## The auth key

**Set the key** opens a dialog with one password field. The key is sent once, over the connection of the page, and the field is emptied as soon as it is sent, whether it was taken or not. The daemon keeps it in a file that only it and the host program can read, and does not give it back: not to the page, not in an error, a log, an event or an operation. The page shows only **Kept** or **None kept**.

* The key must look like an auth key (`tskey-auth-` and then letters and digits). Anything else is refused with a message naming the field, without repeating what you typed.
* A page that came over plain `http://` from another computer cannot set the key, because it would cross the network in the clear: the dialog says so and its button is off. Use `https` (see [From another computer](web-ui.md#from-another-computer)), a page opened on the host itself (`localhost`), or the command line.
* Five attempts a minute are taken; then the daemon says to wait.
* **Remove the key** asks first. Machines that have joined keep their own keys and stay on the tailnet; only a machine that joins later needs a key.
* The host-wide key is optional when every environment that uses the tailnet has a key of its own.
* A new key reaches the host program on its own: the package's path unit restarts its service when the file changes, so the next machine to join uses the new key. Machines that are already on the tailnet are not affected.

## An environment's key

The environment's page has a **Tailnet** section in its **Network** tab (the first tab; its address is `…/network#tailnet`, and the old `…/tailnet` leads there) while the feature is on. It says whether the environment has an auth key of its own (**Kept**, with **ephemeral** when you chose ephemeral devices) or **None of its own** (its machines join with the host-wide key), and the tailnet it is on. **Set a key for this environment** (or **Replace the key**) opens the same dialog as for the host-wide key, with a box for ephemeral devices; the field is a password field and is emptied as soon as the key is sent. **Remove the key** asks first. If the host program is not running the key is not taken (the dialog says so; nothing is kept): start its service and try again. The same restrictions as for the host-wide key apply (form, plain `http://`, five attempts a minute). The Tailnet page lists the environments that have a key, with **Replace** and **Remove**, and a way to give one to another environment. A machine's section and the Tailnet page say which key a machine joined with and which tailnet it is on.

## A machine's Tailnet section

In the Settings tab of a machine, first of the three (then **SSH agent** and **Introspection**). The address `…/machines/NAME#tailnet` of the section's old place on the Overview leads there. Its head is the head of the Logs and Telemetry tabs: a switch beside the heading (on or off), who set it, and how it is going.

* **Switching on** makes the machine a device with the settings shown under it. The settings are the four of the command: only answer (incoming only), tailnet names in the machine, **Tailscale SSH on port 22** and follow the name when the machine is made again. They have the same defaults as the command. With SSH ticked the page says plainly what it lets in: no password or key is asked, and any device that your access rules let reach port 22 gets a shell as the machine's normal user, in place of the machine's own sshd. The pane says that nothing is installed in the machine and no key is put in it.
* A member shows its **state** in the head (with the daemon's message when there is one), and under it its **device** name, its **addresses**, the name of the tailnet and which auth key it **joined with**. Its settings can be changed there and kept with **Save settings**: they are applied to the running device within seconds and the machine does not rejoin. (Follow the name matters only when the machine is made again.)
* **Switching off** asks first: the device is logged out and disappears from the tailnet's list, its keys on the host are deleted, the machine keeps running and loses only its tailnet interface, and putting it back gives it a new device and address.
* The switch is disabled, with the reason and a link, when Tailscale is off or locked off in the configuration file (the **Tailnet** page), when there is no auth key to join with (set one on the **Tailnet** page, or for the environment on its page), or when the machine has not been made yet.

![The Tailnet section of the machine web: the switch beside the heading is on, with its state, its device name and addresses, the tailnet and the key it joined with, and the four settings.](images/web-ui/machine-tailnet.png)

## Every machine of an environment

The Tailnet section of an environment's Network tab has, under its auth key, **Machines on the tailnet**: how many of its machines are members, the four settings, and two buttons.

* **Put every machine on the tailnet** applies the settings to every machine of the environment in one request. A machine that is a member already gets the settings and keeps its device. The page lists each machine afterwards: some may not be done (a machine that has not been made yet says so), and the others are. A stopped machine is a member that joins when it runs.
* **Also machines added later** makes the settings the environment's default, which the daemon keeps (it is not in the Vagrantfile): a machine that is made or made again in the environment joins within a few seconds with them. A machine that you take off the tailnet by hand is not put back by it. The panel shows the default and **Turn this off** ends it, leaving the machines as they are; the Tailnet page lists the environments that have one. Putting every machine on without the box ticked ends a default.
* **Take every machine off** asks first, logs every device out and ends the default.

![The Network tab of the environment shop: the Tailnet section with its auth key, the machines on the tailnet, the settings, the box for machines added later and a result for each machine, and below it the Network access section.](images/web-ui/environment-network.png)

Only a person can do this, from a signed-in page: a Vagrantfile or an AI client cannot put a machine on your network.

## What the page does not show

The page shows what the API gives and nothing more. There is no sign-in link (machines join with an auth key, not by signing in), and no list of the SSH users or of the ports that a machine has open on the tailnet: with SSH on, a device that your access rules let reach port 22 gets a shell as the machine's one normal user, and the access rules decide which ports can be reached. Use your tailnet's admin console for those.
Other pages: [overview](tailscale.md), [setting it up](tailscale-setup.md), [machines on the network](tailscale-machines.md), [SSH and SFTP](tailscale-ssh.md), [from the web UI](tailscale-web.md), [the `tailnet` command](tailscale-cli.md), [the API](tailscale-api.md), [troubleshooting, limits and security](tailscale-troubleshooting.md).
