# Windows machines

A Windows machine is a virtual machine made from an Incus image of Windows that you provide, or from a box that you
make from a Windows installation ISO ([windows-box-from-iso.md](windows-box-from-iso.md)). We don't ship or download
Windows.

Windows support is new. The guest agent and its connection to the daemon ran on a real Windows Server 2025, and one
machine made from a box built from the Windows Server 2025 evaluation ISO went through `up`, a provisioner, a terminal,
a synced folder and `destroy`. Several parts have never run on Windows at all. [Status](#status) lists both.

## What the image must have

- Incus's own properties: `os` containing `windows` (any case), `requirements.cdrom_agent: true` and
  `requirements.secureboot: false` where the image can't boot under secure boot. Incus decides that a machine is
  Windows by `image.os`; so does wei, and nothing the guest says changes it.
- The Incus agent installed and starting at boot (its `install.ps1` run from the agent CD-ROM when the image was made).
  The daemon talks to the machine through Incus's agent at first and installs its own agent through it. Incus builds the
  agent CD with `mkisofs` or `genisoimage`, and with the Windows agent only if `incusd` has `INCUS_AGENT_PATH` set. The
  Zabbly package of Incus 7.7 has it (`/opt/incus/agent/incus-agent.windows.x86_64`). The Debian archive's package was
  not checked.
- 64-bit x86. The first account may be any administrator; the image's own account is never changed.
- For synced folders: the virtio-win folder driver (VirtioFS) and WinFsp, which provide `virtiofs.exe`. Without them
  a folder that the Vagrantfile asks for makes `up` fail, saying what is missing and where it looked. The default
  `/vagrant` folder, which nobody asked for, is optional: the machine starts without it and its notes say why (see
  [Synced folders](#synced-folders)). An image without the driver and WinFsp is therefore usable.

An image such as the one made by [incus-windows](https://github.com/antifob/incus-windows) fits. Its only account has a
public password, and remote desktop, remote management (WinRM) and file sharing answer on the network: change the
password first, and keep the machine off every network you don't control.

![The Terminal tab of a Windows machine running PowerShell: the operating system's name, Microsoft Windows Server 2025 Standard Evaluation, and a list of the VirtIO devices that Windows has, each with the status OK.](images/windows/windows-terminal.png)

*The Terminal tab of a Windows machine runs PowerShell. Here it lists the VirtIO drivers of a machine made from a box that the box builder made; all are OK.*

## Known fault: the Incus agent of a Windows machine can stop answering

The Incus agent in a Windows machine listens on a virtio socket (vsock port 8443). The VirtIO socket driver in
virtio-win 0.1.285 (viosock 100.101.104.28500) can lose a wake-up while it accepts a connection: after some connections
(roughly one in twenty `incus exec` starts) the agent sleeps for good while the driver goes on queueing the connections,
which then time out. Other ports, and connections that were open before, are unaffected. This is the upstream bug
virtio-win/kvm-guest-drivers-windows issue 1684, fixed in pull request 1685; the first virtio-win tag after it is
mm327. Restarting the service `Incus-Agent` or the machine clears it; restarting the driver's service or the device
does not. An image built with a virtio-win from the fixed tag or later should not have the fault (not checked on a real
machine). No released virtio-win package with the fix was known on 17 December 2026 (unconfirmed: the newest public
package found was 0.1.302, which is probably older than the fix).

### What the daemon does about it

Every call through Incus to the machine (a command, a file, reading its state) is a new connection to that agent, so
the daemon makes as few as it can:

- **One long connection per machine.** The daemon starts the program of its own agent in the machine with one
  `incus exec` and sends all its requests to its own agent through that one connection. That is one new connection
  to the Incus agent each time the machine boots or the connection is lost, instead of one per request. This is used
  for Windows machines. Linux machines use one command per request. `WEI_AGENT_MUX=on` in the daemon's
  environment uses the long connection for every machine, `off` for none.
- **The daemon does not read the state of a running Windows machine through Incus** (that makes Incus ask the guest's
  Incus agent). It takes the machine's addresses from its own agent. The terminal of a Windows machine goes over the
  long connection too, so it costs no command of its own.
- **Addresses from the DHCP lease when nothing else answers.** Incus knows a VM's addresses only through its own agent in the
  guest. When that agent doesn't answer and our own agent can't be reached either, the machine would show no address. The daemon
  then shows the DHCP lease of the machine's network card on its Incus network (matched by the card's MAC address; read only,
  one request for each network). The machine's `address_source` in the API says `dhcp-lease` for these (`agent` when our
  agent reported them, `incus` when Incus did), so you can tell an address that Incus didn't confirm. A guest with a fixed
  address of its own that never asked DHCP has no lease and shows none.
- **A guard in the machine.** The agent knows whether the daemon is connected. If it is not for 90 seconds after the
  machine booted or the last connection ended, the agent restarts the `Incus-Agent` service itself (at most 3 times,
  after 90 seconds, then after 3 and 6 more minutes, then it stops and says so in its log,
  `C:\ProgramData\wei-agent\agent.log`). It does not restart it while the daemon is connected, after the
  daemon said goodbye because it stops for long or the machine halts, or while something else runs through the Incus
  agent (a person's own `incus exec` would be cut). To turn it off, create the empty file
  `C:\ProgramData\wei-agent\no-incus-watchdog` (or set `WEI_AGENT_WATCHDOG=off` in the agent's
  environment). The daemon tries again to connect in step with it (after 5, 35, 105, 285 and 645 seconds, then every 5
  minutes).
- **A named error.** When the daemon can't reach a Windows machine because its Incus agent doesn't answer, the error
  says "the machine's Incus agent stopped answering: a known fault of its virtio socket driver (virtio-win viosock,
  upstream issue 1684)" and when the next try is. The guard (or a restart of the machine) clears it.
- **What remains.** A start of the daemon, or a lost connection, costs one command start. With the faulty driver about
  one in twenty of those leaves the Incus agent deaf until the guard restarts it (a minute or two).

### The agent update when the Incus agent is down

The daemon replaces a machine's guest agent through Incus's own agent, so while that does not answer the machine's agent
update says `unreachable` (`incus_agent`), not "failed" ([guest-agent.md](guest-agent.md)). A Windows guest agent that is
already running also fetches its own update over the bridge, which needs no Incus agent. On a Windows machine, replacing the
agent may end a terminal that is open: the update waits for it, and "Update now" asks before it goes on (`--force`).

## What the daemon does for such an image

- It adds a disk device `provision-agent` with `source: agent:config`, as the image requires, and sets
  `security.secureboot=false` if the image asks for that. A `security.secureboot` in `incus_config` is yours and is
  never overwritten (Incus then refuses to start the machine, saying why).
- It sets `security.agent.metrics=false` when it makes the machine, and when it starts a machine that has no value of its
  own for it, so that Incus reads the charts' figures from the host and never asks the guest's Incus agent for them
  (there is then no processor time in them); a value that you set is never changed, and while it is `true` the charts of
  the environment wait and say why.
- It installs `wei-agent.exe` as a service in `C:\Program Files\wei-agent`, and replaces it by
  upgrading the running service.
- It waits longer: the boot timeout of a Windows machine is 15 minutes unless you set `boot_timeout_seconds` to something
  other than the default 300 (setting exactly 300 is the same as not setting it). A first boot restarts the guest
  several times; that is waited for.
- It creates the machine's user (`vagrant`, or `config.ssh.username`) as a member of Administrators, first with a random
  password that nobody knows, and at `up` with the password of [Console sign-in](#console-sign-in). The agent runs things
  as the user without a password. No SSH server is installed or
  started, and no key is written (`ssh.authorized_keys` is refused, naming the field).

## Security of the agent

The agent runs as SYSTEM and listens on a local socket, `C:\ProgramData\wei-agent\run\agent.sock`.
**The agent does not check who connects.** The only protection is the folder's access list: SYSTEM and Administrators
have full control, nobody else has anything, and inheritance is off. A normal user must not be able to open the socket,
and on the real machine a user without administrator rights was refused while an administrator connected. No TCP port is
opened. Anything that runs as an administrator in the machine can use the agent, which is as much as it can do anyway.

## Vagrantfile

```ruby
Vagrant.configure("2") do |config|
  config.vm.box = "my-windows"            # a local image, added with `box add` or named by `images:`
  config.vm.guest = :windows
  config.vm.provision "shell", inline: "Get-ComputerInfo | Select-Object OsName"
  config.vm.provision "shell", path: "setup.bat"        # a .bat or .cmd file runs under cmd.exe
end
```

- **`config.vm.guest = :windows` is required for a Windows box.** The CLI maps the Vagrantfile before it asks the
  daemon anything, and it can't tell from the Vagrantfile what the box is; the setting is what makes the default
  `/vagrant` folder `C:\vagrant` and lets a folder be given as `C:/data`. Without it `up` stops: with a box that is
  Windows the daemon refuses the default `/vagrant` ("is a Linux path and this box is Windows ... add
  `config.vm.guest = :windows`"), and a folder with a drive such as `C:/vagrant` is refused by the CLI with the same
  advice. The CLI does not guess the system from the box: the Vagrantfile says what it is, and so stays the same for
  anyone who reads it.
- `config.vm.communicator = "winrm"` and the settings of `config.winrm` and `config.winssh` are accepted and have no
  effect (each says so once): commands, files and terminals go through the agent.
- The default synced folder is `C:\vagrant`; see [Synced folders](#synced-folders). File provisioners accept paths such
  as `C:/data/x` or `C:\data\x`.
- <a id="terminals"></a>`ssh` opens a PowerShell terminal as the machine's user through the daemon. The web and MCP terminals are the same terminal.
  The machine's user is an administrator, and its terminal always has the full (elevated) token of that administrator:
  `net user`, services and the like work, whether or not anyone is signed in on the console. The terminal
  has a real console: `Get-ComputerInfo`, `Format-List` and other cmdlets that read the screen buffer work. `ssh -c COMMAND` is not supported.
- Shell scripts: inline and `.ps1` run in PowerShell (no profile, execution policy bypassed, UTF-8 output); `.bat` and
  `.cmd` run under `cmd.exe` (arguments containing `"`, `%` or a line break are refused, naming `args`).
  `privileged: true` is the SYSTEM account; `privileged: false` is the machine's user. Cancelling ends the whole process
  tree at once. `reboot: true` works.
- Not for Windows: `ansible_local` (refused), UIDs and GIDs, `take_ids`.

## Synced folders

Each folder is an Incus disk device that shares a host folder with the VM over virtiofs. Incus's own agent mounts
nothing on Windows, so wei's agent does: for each folder it runs `virtiofs.exe` (from the virtio-win
drivers; WinFsp does the mounting), keeps it running, and starts it again if it stops. The list is saved, so the folders
come back at every boot before the provisioners run (`up` waits for them).

![The Overview tab of a Windows machine: state Running, type vm, its box, its Incus instance, its address and its guest agent, a Console sign-in row that says Signs in at boot, user vagrant, with the password hidden and a Show password button, and under Folders the line /root/win-docs to C:\vagrant.](images/windows/windows-overview.png)

*The Overview tab of a Windows machine. Console sign-in shows the account the console signs in with, and the password on request; the Folders card shows a host folder shared as `C:\vagrant`.*

- **Guest path.** A path with a drive: `"C:/data"` and `'D:\data'` are the same place; `"Z:\"` (or `Z:`) makes the
  share a drive of its own. The default `/vagrant` is `C:\vagrant`. Any other path starting with `/` is refused, naming
  the field, because it has no place on Windows; so are `..`, relative and `C:dir` paths, UNC and device paths, reserved
  names (`NUL`, `COM1`, ...), characters Windows forbids in names, the root of `C:` and `C:\Windows`.
- **Optional folders.** `optional: true` on a synced folder (in the API) lets a Windows machine start without it when the
  agent can't mount it: `up` waits up to a minute for it, then goes on, prints a warning and puts a line in the
  machine's notes (the web page shows them with the other notes). The next `up` makes the note again or clears it. The
  Vagrant commands set it for the default `/vagrant` folder only, never for one the Vagrantfile names. Any other machine
  refuses `optional`, naming the field.
- **Owner.** The files show as owned by the project's owner. `owner` and `group` of a folder are refused.
- **Read only** is enforced by the host (the share is read-only for the VM).
- **If the guest can't find the folder.** `virtiofs.exe` then says that the tag has no device, and `up` reports it with
  the tag. That would mean that Incus changed the way it names the device; it is a fault to report.
- **Where `virtiofs.exe` is.** From the registration of the `VirtioFsSvc` service (the virtio-win installer makes it),
  else `C:\Program Files\Virtio-Win\VioFS\virtiofs.exe`. Never from `PATH`.
- **A folder as the mount point.** WinFsp wants the mount point folder to be absent, and makes it. The agent tries three
  ways in turn when a folder doesn't mount: leave the folder alone, remove it if it is empty, make it.
- **After a hard stop.** A machine that was stopped hard (power cut, `incus stop --force`) while a folder was mounted
  keeps the mount point as a link to a volume that is gone, and `virtiofs.exe` stops with "path not found" (status 3) on
  it. The agent removes such a mount point (a link that can't be opened, only that) before each try, so the folder
  mounts again at the next start.

## Networks and the firewall

- **Fixed addresses** on a private network are set by the agent with Windows' IP Helper API on the adapter whose MAC
  address the daemon names, as permanent addresses with the prefix length of the network. The agent removes only the
  addresses it added, when the machine's configuration no longer asks for them. It looks again every minute (a reset of
  the adapter or DHCP may remove one). An adapter that is not asked to be managed (`auto_config: false`) is left alone.
  DHCP interfaces are only reported.
- **Forwarded ports.** A Windows firewall refuses inbound connections, so for each forwarded port the agent makes an
  inbound allow rule named `wei-agent-tcp-PORT` (with `netsh advfirewall`). It removes only rules it made
  itself and never looks at the others. A rule that can't be made is a warning in the network status, not a failure of
  `up`.
- The agent of a machine that is not Windows refuses both the firewall list and the folder list, naming the field.

## Isolation and the proxy

A Windows machine can be isolated as `alone` (no network card) or `peers` (a card on its environment's network, with the host's
gateway as its route and its own resolver as its DNS; below). With `egress = :proxy` ([egress.md](egress.md)) the agent listens on the machine's loopback and points the machine at
the proxy, with no program run and no network needed:

- the machine's **WinHTTP** proxy, through `WinHttpSetDefaultProxyConfiguration`;
- **WinINet** in the registry hive of every profile (signed in, signed out, the SYSTEM account's and the Default profile that
  new users start from; a signed-out user's `NTUSER.DAT` is loaded for a moment, which the agent can do as SYSTEM);
- **`HTTP_PROXY`, `HTTPS_PROXY` and `NO_PROXY`** in the machine's environment (the Session Manager's `Environment` key).

The bypass list holds `localhost`, `127.*` and `[::1]`. What the agent finds in each place is saved in
`C:\ProgramData\wei-agent\egress-settings.json` before it writes, and is put back exactly (the same value type and bytes, or no
value) when the machine leaves proxy mode and by `wei-agent uninstall`. A value that a person changed in between stays as they
made it. Services that started before keep the environment they had until they are restarted.

`:transparent` is refused for a Windows machine (there is no tunnel driver).

### Isolation `peers` and the transparent way out

With `isolation = :peers` the agent sets the card's address (the same way as for any managed adapter), adds the other machines of
the environment to `C:\Windows\System32\drivers\etc\hosts` in a block of its own, and, when the machine has the transparent
way out (the default of `peers`; [egress.md](egress.md)), makes the gateway the machine's **default route** (metric 1, with
`CreateIpForwardEntry2`). Its **DNS server** is the agent's own resolver, `127.0.0.57` (`netsh interface ip set dns`, on the card with the gateway,
or on every card with a fixed address when there is none with a gateway; the setting is put back to DHCP when the resolver goes): the agent answers the
names of the environment's zone and sends the rest to the host, which judges them ([egress.md](egress.md#the-machines-names)). An agent without the
resolver is given the gateway as its DNS server instead. The machine's programs need no proxy setting, and programs that ignore them (a raw socket
to a TCP port, Firefox's own proxy) work as far as the host allows. The machine's Windows Firewall, Defender and Windows Update are
as on any machine: Windows Update and the Store need destinations that the rules allow (and the host asks you). The agent
tells the daemon that it can do this (`net-gateway/1`); an older agent leaves the machine with no way out until it is updated.
**This has not run on a real Windows machine yet** (see [Status](#status)): it was written against the documented API and
checked to compile.

With `peer_network: routed` ([egress.md](egress.md#routed-peers)) the agent gives the card a `/32` address, a route to the host's address on the card
(on-link, next hop `0.0.0.0`) and a route to the network of the environment's machines through the host (`CreateIpForwardEntry2` again, so that
the machine's peers are through the host and no frame goes to them directly); the agent says it can with `net-peers-routed/1`. A Windows Firewall
rule that is scoped to the *local subnet* no longer covers the peers, because they are not in the subnet of a `/32` address: scope it to the
environment's network (`10.99.N.0/24`). **None of this has run on a real Windows machine**:
it was written from the documentation and checked to compile and to build the routes the tests expect.

## Console sign-in

At `up` the daemon makes a password for the machine's user, sets it, and configures Windows (Winlogon's automatic
sign-in) to sign that user in on the console at boot. The Screen tab then shows the desktop, and the
[applications and windows](#applications-and-windows) tools have a session. It is on by default and for Windows machines only
(`config.vm.guest = :windows`); other machines refuse the setting, naming it.

- **The password.** Made by the daemon with the system's random generator, 28 characters: upper and lower case letters
  (without the ones that look alike, `I`, `l`, `O`, `o`, and without `Y` and `Z`, which swap on German keyboards), the digits 2 to 9, and `.`, never as the first or last
  character. It has no character that needs a dead key or AltGr, or sits elsewhere on other keyboard layouts, so you can type it on the console
  whatever the layout; it meets Windows' complexity rule. Another password is made at every `password --reset`.
- **Where it is.** On the host only, in `/var/lib/wei/keys/INSTANCE/console-password` (mode 0600, readable
  by root; the folder is 0700), next to the machine's SSH key, with the last three earlier ones in `console-password.earlier`. It goes away when the
  machine is destroyed. It travels to the machine once, over the agent's connection; in the machine the account has it, and
  Windows keeps a copy as the LSA secret `DefaultPassword` for the automatic sign-in, never as a plain value in the registry.
  It is not in the machine's listing, the operations and their output, events, the daemon's log, the machine's notes, the Vagrantfile, a box, or any tool of an AI client.
- **Looking it up.** For when the screen locks or the user signs out: `wei password [MACHINE]` on the command
  line (on a terminal it prints the user and the password; piped or redirected, the password alone, so `wei password | clip.exe` works; never with `--machine-readable`), or **Show password** in the machine's Overview in
  the web UI (**Console sign-in**; shown for a minute, with a Copy button, and not kept by the page). The daemon records
  each time in its log ("sign-in password shown", without the password), allows ten a minute, and refuses plain `http://`
  at an address that is not loopback (`insecure_origin`); an AI client's token can't ask for it.
- **Resetting it.** **Reset password...** beside Show password (the same as `wei password --reset`) asks first, then makes a new password and sets it on the
  user whatever the account has now, a password someone set in the machine too, and turns automatic sign-in on again: the old password stops
  working everywhere, and the console signs the user in with the new one at the next boot. The machine keeps running; the new password is not shown
  until you press Show password (a password that was showing is hidden). It needs a running machine with no operation on it, and one whose guest agent
  answers: otherwise the button says why it is off, or the dialog shows what the daemon refused (the agent can't be reached, or could not set it).
  The daemon records it in its log ("sign-in password reset", without the password).
- **The console's screen size and clipboard.** The Screen tab's "Resize the machine's screen" and Clipboard switch work on a Windows machine
  through our agent (see [the agent channel](screens.md#what-answers-on-a-consoles-agent-channel)): the screen takes the size of
  the area you look at (sizes on the driver's list at once, other sizes a moment after the console asked), and text is
  shared both ways while the switch is on. The pointer moves over elevated windows, consent prompts and the lock and sign-in screens too.
  The size and the clipboard wait while the lock screen or a consent prompt is up; the screen then keeps
  its size.
- **Typing it on the console.** The sign-in screen is not a place to paste into (the clipboard of the Screen tab is shared with the signed-in session only), so the Screen tab's
  toolbar has **Type password** for a Windows machine whose password the daemon holds. Click the password field, press the button, then press Enter yourself:
  the daemon sends the characters as key presses on the keyboard of your own viewer, so the password goes from the daemon to the
  machine and never to the page or the clipboard. It is only offered for a console you hold (not one an AI client holds or watches),
  shares the ten-a-minute limit, and refuses plain `http://` away from loopback like **Show password**; the daemon logs
  "sign-in password typed", never the keys. The password's characters are the same keys on the US, JIS and German layouts (the
  letters leave out `Y` and `Z`, and the only symbol is `.`); a password made by an earlier version that has other characters is refused, and `password --reset` makes one that can be typed.
- **Turning it off.** `config.vm.provider :incus do |i| i.auto_sign_in = false end`. At the next `up` Windows stops signing the user in
  (the secret is removed; the password stays as it is, and can still be looked up) and the Screen shows the sign-in
  screen, as before. The setting does not make the machine outdated.
- **If you change the password in the machine** (`net user vagrant *`, or Ctrl+Alt+Del), the daemon will not overwrite it.
  At the next `up` it checks whether the account still has the password it set (by a logon with it); if not, it leaves the account alone,
  turns automatic sign-in off and says so in the machine's notes: "Console sign-in: off: the password was changed in the machine".
  The password it keeps is then not the account's, so it is not shown. `wei password --reset`, or **Reset password...** in the machine's
  Overview (**Console sign-in**), takes the account back: a
  new password is set whatever the account has, and sign-in is on again. If you change it back to the daemon's, the next `up` finds it.
- **Snapshots and boxes.** A restored snapshot may have an older password. At the next `up` the daemon sets its password again if the
  account has one that the daemon set earlier (or the first one, random); a password that is not the daemon's is a person's, and is left alone. A box made with `package` never carries the password: the
  daemon starts the halted machine, turns automatic sign-in off and deletes the secret, gives the account a random password nobody knows, and then
  packages it (the host's copy is forgotten; the next `up` makes a new password). If it can't, it does not package.
- **An older agent** that can't do this is upgraded at `up`; where it can't, `up` goes on and the machine's notes say that sign-in was not set up.

**Security.** Anyone who can open the console or the terminal of a machine already has administrator rights in it, so this
exposes nothing they don't have. Whoever can read the daemon's state directory is root on the host and can read the password; it is
only as private as that. Remote desktop, WinRM and file sharing, where the image has them on, answer on the network and now have a
strong password to guess instead of none: keep the machine off networks you don't control, as before.

## Applications and windows

The machine's Screen shows its console, and only that: a virtual machine has no desktop of ours, and the console is the Windows desktop. For finding applications, opening them, listing windows and switching between
them the agent starts a helper of itself in the signed-in user's session (as that user, on their desktop), because the
agent's service has no view of the user's windows. It answers the same requests as on Linux.

The console is signed in for you. At `up` the daemon makes a password for the machine's user, sets it through the agent, and has Windows sign that user in at boot, so the Screen tab shows the desktop and the tools below have a session from the first boot (on the first `up` the machine restarts once to do that, when nobody is signed in). See [Console sign-in](#console-sign-in).

![The Screen tab showing the console of a Windows Server 2025 machine, signed in by itself: Server Manager with its welcome dialog. The toolbar has Ctrl+Alt+Del, Type password, Fit, Full screen, Screenshot, a keyboard button (Type in the screen) and Clipboard off.](images/windows/windows-desktop.png)

*The console of a Windows machine, signed in at boot without anyone typing a password. The picture is the machine's own; the toolbar is the page's.*

![The Screen tab after the Ctrl+Alt+Del button was pressed: Windows' own security screen with the choices Lock, Switch user, Sign out, Change a password and Task Manager, and Cancel.](images/windows/windows-ctrl-alt-del.png)

*The toolbar's Ctrl+Alt+Del button opens Windows' own security screen; the browser can't send that key combination itself.*

- **Nobody signed in** (the first boot of an image whose only account has not logged in yet): the answer is
  `no_session`, and the tools say so. The console signs in at boot (see [Console sign-in](#console-sign-in)); if the sign-in is off, sign in yourself. **A consent prompt (UAC) or the lock screen** is the
  secure desktop, which a program of the user can't see or drive: the answer is `secure_desktop` until it is gone.
- **Applications** are the shortcuts of the Start Menu (all users and the signed-in user). Store apps are not listed.
  A program that has windows and no shortcut is listed as `unlisted`, by its program name.
- **Windows** are numbered by the helper; a number is never reused while the helper runs (it runs while the same user
  stays signed in). A dialog is a child of the window that owns it, and `modal` when the owner is disabled, which is
  what Windows does to block it. Switching to a window with a modal dialog gives the keyboard to the dialog.
- **Not available** on Windows machines: arranging (resize, move, maximize) and capturing a window; the routes answer
  that they are not available. Switching can fail when Windows won't let a background program take the keyboard; the
  answer then says so.

## Sound

A Windows machine has no sound in the screen. Incus gives a virtual machine a sound device (virtio-sound) only when it is not a
Windows machine, and the virtio-win drivers that the box builder installs (0.1.285) have no driver for that device anyway, so the
Sound switch of its console says "No sound device in this machine". An AI client's `screen_audio_capture` is refused the same way.

## Halt it before the host stops

A Windows machine is the most likely to be damaged when it is cut off instead of shut down: when the host stops, or, on WSL,
when the distribution stops (see [wei on WSL](install-wsl.md#what-you-need-to-know)). It can then stop at the boot
manager with a message that `\WINDOWS\System32\drivers\ACPI.sys` is missing or damaged. Run `wei halt` first,
which asks Windows to shut down. If a machine was already damaged, `wei destroy` it and run `up` again: the box is
a separate image and is not affected.

## Evaluation and buying a license

A box built from the Windows Server 2025 evaluation ISO ([windows-box-from-iso.md](windows-box-from-iso.md)) runs an
evaluation edition (its edition ID ends in `Eval`, such as `ServerStandardEval`), which stops being usable after 180 days.
The guest agent reads the edition from the registry and, from the Windows licensing service, when the evaluation ends. The
daemon asks for it at `up`, at `reload` and in the agent's checks, never in a call of its own, and shows it for the
machine:

- The web UI says **Evaluation, N days left** (or **Evaluation expired**) in the machine's pane and on the machine's page,
  in the warning colour under 14 days, with a **Buy a license** button. The button is a plain link that opens Microsoft's
  page for buying Windows Server (`microsoft.com/windows-server/pricing`; for an evaluation of a client Windows it opens
  the page for Windows) in a new tab. Nothing is sent to Microsoft from the daemon or the page. The words say only
  "Evaluation" when the guest could not tell when it ends.
- `status` of the command line adds `Windows: evaluation, N days left` under such a machine.
- The REST API has `windows_license` on the machine.

Buying does not change the machine. When you have a license, convert the installed evaluation in the machine, in an
elevated PowerShell, with the Deployment Image Servicing and Management tool and your product key:

```powershell
DISM /Online /Get-TargetEditions
DISM /Online /Set-Edition:ServerStandard /ProductKey:XXXXX-XXXXX-XXXXX-XXXXX-XXXXX /AcceptEula
```

Take the edition from the first command's list. The machine restarts, and its edition ID loses the `Eval` and the button
goes away (after the next `up` or `reload`, when the daemon asks the agent again). The daemon has no place for a product
key and never asks for one. Whether the answer about the end date is right depends on the Windows licensing service of the
image; the agent's answer is checked against plausible dates and left out when it is not.

## Status

The real run was on Windows Server 2025 with virtio-win 0.1.285, in a virtual machine under Incus 7.7 on a WSL
computer. The machine had no network card.

**Ran on that machine and worked**

- The agent as a Windows service (installed with automatic start and restart actions), and replacing the agent while it runs.
- The access list of the agent's socket: a user without administrator rights was refused, an administrator connected.
- Starting the agent's connection through `incus exec`; user creation; commands as SYSTEM and as the machine's user,
  in PowerShell and in `cmd`; Japanese output; the exit status; error output; 10 MB of output; a process that outlives
  its job; cancelling a command (gone within a second); writing a file through Incus into a folder that did not exist.
- The long connection: after a forced loss of the connection, the next call took 66 ms to 3 s in 38 of 40 tries. About
  one start in twenty found the Incus agent deaf (the fault above); the guard in the machine restarted it and the next
  call worked after 43 s to 2 min 2 s. Four induced stalls took 1 min 58 s to 1 min 59 s each to clear; the open
  connection worked through every stall. A 6 MiB file of random bytes arrived intact.
- A terminal over the long connection opened in about 170 ms; typing, resizing, 3000 lines of output, the exit status
  and closing worked.
- One full pass through a box that the daemon built from the Windows Server 2025 evaluation ISO
  ([windows-box-from-iso.md](windows-box-from-iso.md)), on Incus 7.7: the build took about 16 minutes, and then `up` of a
  machine from the box, a shell provisioner, a terminal, a synced folder and `destroy` worked (20 minutes in all).

**Not run on a Windows machine at all**

- Restarting a Windows machine from a provisioner (`reboot: true`), and `up` of a Windows machine that was halted
  (it waited for the network for 10 minutes in two tries, with the machine's address known and the agent working; the cause
  is not found. The first `up` and `reload` were fine).
- Replacing the agent while a command runs.
- Synced folders other than the one in the pass above, fixed addresses, forwarded ports and the firewall rules.
- The proxy of an isolated machine (WinHTTP, WinINet in every profile, the environment, and the program shown with a
  question): written from Microsoft's documentation and tested against a model of the registry, never run on a Windows. In
  particular not known: whether `WinHttpSetDefaultProxyConfiguration` takes effect for a service already running, whether every
  version of Edge and Chrome follows the WinINet values together with the connection settings, how Windows treats a bypass entry
  that is a CIDR, and whether the signed-in user's programs see the new environment before the next sign-in.
- The resolver of an isolated machine: the agent listening on `127.0.0.57` port 53, `netsh` taking a loopback address as the DNS server of a card,
  the DNS Client using it (and how long it keeps a name that did not exist), the agent's flush of the DNS Client's cache, and the hosts file's block.
  Not known whether another service already listens on port 53 (Internet Connection Sharing, a host network service), and `web` alone does not
  resolve (the zone is not a DNS suffix yet).
- Applications and windows (the helper in the user's session), and the Screen of a Windows machine.
- The daemon reading Windows machines without asking the Incus agent: tested against a model of the fault, not on the
  real machine.
- Machines made by a virtio-win with the fix (mm327 or later), and the Debian archive's Incus package.

Windows guests are accepted with these limits; an image that fits the first section is the starting point.
