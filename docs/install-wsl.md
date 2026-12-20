# wei on WSL

The WSL image is Debian 13 with Incus from the Zabbly stable repository,
`weid` and the `wei` command already installed, an SSH
client for that command, and the settings WSL needs.

This is a pre-release. [Status](#status) says on
what, and what has not been tried.

## What you need to know

- **WSL stops idle distributions.** systemd services do not keep a
  distribution alive. Machines stop about 15 seconds after the last terminal
  closes, unless `.wslconfig` (in your Windows user folder) has this:

  ```ini
  [general]
  instanceIdleTimeout=-1
  ```

  That setting affects every distribution, so the image does not set it and
  we do not set it for you.
- **When the distribution stops, its machines are cut off, not shut down.**
  That covers an idle stop, `wsl --terminate`, `wsl --shutdown`, Windows
  restarting for an update, and Windows ending WSL when it runs short of
  memory. Virtual machines lose what they had not yet written to disk. A
  Windows machine can then fail to start, for example with a boot manager
  screen saying that `\WINDOWS\System32\drivers\ACPI.sys` is missing or
  damaged; if that happens, `wei destroy` it and run `up` again.
  Before you stop the distribution, or leave it idle with virtual machines
  running, run `wei halt` in each project, or
  `wei global-status` to see what is still running.
  While a virtual machine runs, keep a terminal open on the distribution: that
  open connection is what stops the idle stop. A script that keeps the
  distribution up by starting `wsl.exe` now and then is not enough on its own:
  `wsl.exe` can fail to connect for a while (`Wsl/Service/0x8007274c`, a
  timeout) even though the distribution is running, and a connection that
  never started protects nothing.
- **On an AMD processor, a virtual machine with 2816 MiB of memory or more
  may fail to boot.** The image works around it for machines without secure
  boot only: [Virtual machines on AMD processors](#virtual-machines-on-amd-processors).
- **All WSL 2 distributions share one kernel and one network.** Bridges,
  subnets and ports of this Incus can clash with Docker, or Incus, running in
  another distribution. A bridge outlives the distribution that made it, and
  an unregistered distribution leaves it behind until WSL restarts
  (`wsl --shutdown`).
  - First-start setup prefers the bridge name `incusbr0`. If something else
    owns that name, it uses the first free one of `incusbr1` to `incusbr9` and
    says so in its step message and the daemon log. It never touches the other
    interface, and it picks a subnet that no address or route in the
    namespace uses, down interfaces included. Later starts reuse that network
    (it carries `user.wei.bootstrap=true`).
  - Incus puts its firewall rules for every bridge in one nftables table,
    `inet incus`, per network namespace, not per Incus. The chains in it are
    named after the bridge, so two Incus daemons with different bridge names
    don't disturb each other, but two with the same name do: creating,
    changing or deleting that network in one flushes or removes the chains of
    the other (read from the Incus 7.7 source, not tried on WSL). Stopping
    incusd removes nothing. Give networks you create by hand in two
    distributions different names, and don't rely on `ipv4.address=auto` next
    to a leftover bridge: Incus checks routes and pings, and a down bridge has
    neither.
- **The user has UID 10000, not 1000.** All WSL 2 distributions share one
  cgroup tree, and systemd names a user's cgroups after the UID. If this image
  also used UID 1000, its user would share `user@1000.service` with the first
  user of Ubuntu or Debian in another distribution, and logging out here would
  make systemd wait two minutes for processes it cannot see. This follows from
  how systemd works; it was not observed on WSL. Two copies of this image
  running at the same time share UID 10000 and would have the same problem
  between them. Do not run
  `loginctl kill-user` or `systemctl kill` for a UID that another distribution
  also uses: the request would reach its processes. An account that an earlier
  build of the image made with UID 1000 is still accepted, and has the problem
  whenever another distribution has a UID 1000 user.
- **Keep projects in the Linux filesystem** (your home folder) where you can.
  `/mnt/c` is slower and file-change notifications are unreliable there.
- **Requirements**: WSL 2.4.4 or newer. Virtual machines also need nested
  virtualization. Containers do not.

## Install

First check what you have, and note which distribution is the default (the
one with `*`):

```powershell
wsl --list --verbose
```

Then install from the file, under the name `wei`:

```powershell
wsl --install --from-file C:\path\to\wei.wsl --name wei --no-launch
```

Check the default again. If it changed, set it back:
`wsl --set-default NAME-OF-YOUR-DEFAULT`. Start the new one with
`wsl -d wei`.

To remove it and **all its data**: `wsl --unregister wei`.

## First run

The first time you open a shell, a script asks for a user name and a
password, creates the account with UID 10000 (in the `sudo` and `incus-admin`
groups), makes it the default user of this distribution, and prints the next
steps. If it fails, run it again as root; it is safe to repeat:

```powershell
wsl -d wei --cd / -u root -e /usr/lib/wei/oobe.sh
```

Then:

```sh
wei init    # writes a Vagrantfile in the current folder
wei up      # creates, starts and provisions its machines
weid ui     # opens the web UI in your Windows browser, with a one-time login
incus list
```

`wei` is the Vagrant-compatible command line ([cli.md](cli.md)). It reads
Vagrantfiles with a Ruby of its own, so the image has no Ruby, and has
`openssh-client` for `wei ssh` and `zstd` for the images of catalog boxes and packaged boxes. A Vagrantfile that needs more than
the built-in Ruby has (cli.md says when) stops with a message that says what
to install: `sudo apt install ruby` brings the computer's Ruby in, and it is
used from then on for such files. There is no `vagrant` command, so as not to
take over a real Vagrant; the command shows the name it was started as, so a
link you make yourself (`/usr/local/bin/vagrant`) works.

`wei mcp` is the MCP server for AI clients such as Claude Code on
Windows ([mcp.md](mcp.md) shows the `wsl.exe` command); the screens of
machines are shown in the web UI ([screens.md](screens.md)). All the manuals are in
`/usr/share/doc/wei/`.

## Opening Windows programs

Web pages and folders open on the Windows side. `weid ui` is the
reason: in a login shell `$BROWSER` is set, so it opens the one-time login link
in your default Windows browser, as it does on a Linux desktop.

One script, `/usr/lib/wei/open`, has three entry points:

| Entry point | For |
|---|---|
| `/usr/lib/wei/browser` | The command in `$BROWSER`, and the `www-browser` and `x-www-browser` alternatives. One command, no arguments, run directly (not through a shell) with the address as its last argument. Opens an `http`, `https` or `mailto` address or an `.html` file. Returns quickly: status 0 only when Windows took it, otherwise one line on stderr and a non-zero status. Never prints the address (the login link holds a token). |
| `/usr/local/bin/xdg-open` | A folder opens in Explorer, a file with its Windows association, an address in the default browser. `file://` addresses of local files work. `/usr/local/bin` comes before the Windows folders in `PATH`, and a later `xdg-utils` package does not conflict with it. |
| `/usr/local/bin/explorer.exe` | The real Explorer, by its absolute path (never itself), with Linux paths translated (`explorer.exe .`, `/select,PATH`, `/e,PATH`), web addresses sent through the same safe route, and status 0 on success (the real one returns 1 even then). |

How it is kept safe: the Windows program is started directly, with no `cmd`
or PowerShell, so no shell reads the address. Only `http`, `https` and
`mailto` addresses (and `.html` files) are opened; control characters, a
leading `-`, more than 2048 bytes and every other scheme (`ms-*`, `javascript:`,
`file:` with a host name, drive paths) are refused with status 1. Characters
that are not part of a URL are escaped first. Files that Windows would run
(`exe`, `bat`, `cmd`, `ps1`, `msi`, `lnk` and similar, also behind a link or with
trailing dots or spaces) are refused.

Status codes are those of `xdg-open`: 1 wrong usage or refused, 2 no such file,
3 a tool is missing or there is no WSL interop (a service has no
`WSL_INTEROP`; or interop is off in `/etc/wsl.conf`), 4 Windows did not take it
(it is given 10 seconds). On a terminal, `xdg-open` and `explorer.exe` then
also show the address; the `$BROWSER` entry never does.

Where `$BROWSER` is set: login shells (`/etc/profile.d`, so `su -` too),
interactive bash that is not a login shell (`/etc/bash.bashrc`), and systemd
user sessions (`/etc/environment.d`). A value you have set is never replaced.
It cannot be set for `wsl -d NAME -e COMMAND`: WSL builds that environment
itself and reads no file in the distribution. Programs that start
`xdg-open` still work there, as it is on the `PATH`. Run
the tests with stand-ins for the Windows programs. What only a real Windows
shows is listed under [Status](#status).

## Your Windows SSH keys

A machine that forwards the SSH agent ([ssh-agent.md](ssh-agent.md)) can use the keys of the **OpenSSH Authentication Agent** that Windows
has: the service that `ssh-add` in PowerShell talks to. The image is set up for it, so there is nothing to configure:

```yaml
# /etc/wei/config.yaml of the image
ssh_agent:
  command: [/usr/lib/wei/windows-ssh-agent]
```

For each connection that a program in a machine makes to its agent, the daemon starts that script. The script has systemd start
`/usr/lib/wei/wei-pipe-relay.exe`, a small Windows program, through WSL's interop; it connects its standard input and output to the named
pipe `\\.\pipe\openssh-ssh-agent`, and the daemon speaks the agent protocol over it, with the filter and the policy of the machine in front. Your private keys stay in Windows.

The Windows service is **disabled** on a new Windows. To use it, once: in Windows, open Services, set "OpenSSH Authentication Agent" to Manual
or Automatic, start it, and add your keys with `ssh-add` (in PowerShell). If it is not running, the web UI's SSH agent section and
`wei ssh-agent status` say "the Windows ssh-agent is not running: in Windows, start the OpenSSH Authentication Agent service ..." (the relay gives up at once, without waiting), and a
terminal opens without keys; it is picked up the next time a program in a machine asks (nothing to restart).

Things worth knowing:

- The relay runs as a unit of its own (`systemd-run`), not under the daemon. WSL's interop needs a socket family (`AF_VSOCK`) that the daemon's unit
  does not allow, and leaving it out keeps a flaw in the daemon from being a way to start Windows programs. Without that, the relay fails with
  `UtilBindVsockAnyPort ... socket failed 97`.
- A service has no `WSL_INTEROP` in its environment, and none is needed: the interop of WSL finds its server by itself.
- If interop is switched off (`[interop] enabled=false` in `/etc/wsl.conf`), the script says so. Turn it on again and restart WSL.
- The daemon looks at the agent when the web UI or `wei ssh-agent status` asks (at most every ten seconds), which starts the relay once, for a moment.
- Another agent: change or delete the `ssh_agent` lines. `socket:` names the Unix socket of a Linux agent in the distribution; `enabled: false` turns forwarding off for every machine.
- The image has the relay for x86-64 Windows only, as the image itself is amd64.

## Unattended

To set up the first user from a script, with no questions, give the setup
script the options it needs. Run these from PowerShell. The first lines check
the file against its `.sha256`; `alice` is the user to create.

`--cd /` is in every command that runs something in the distribution. Without
it, `wsl.exe` tries to carry the current folder over, and when that folder is
in another distribution (you are in a project folder in Ubuntu, say) it prints
`wsl: Failed to translate '\\wsl.localhost\Ubuntu-24.04\home\...'`. The warning
is harmless and the command still runs, but it is noise in a script. From a
Linux shell, including another WSL distribution, the program is `wsl.exe`
(`wsl.exe -d NAME --cd / -u root -e ...`); `wsl` alone is not found there.

```powershell
$file = 'C:\path\to\wei.wsl'
$name = 'wei'
$want = ((Get-Content "$file.sha256" -TotalCount 1) -split '\s+')[0]
if ((Get-FileHash $file -Algorithm SHA256).Hash -ne $want) { throw 'checksum does not match' }

wsl --install --from-file $file --name $name --no-launch
if ($LASTEXITCODE) { throw 'install failed' }
wsl -d $name --cd / -u root -e /usr/lib/wei/oobe.sh --user alice --no-password
if ($LASTEXITCODE) { throw 'user setup failed' }
wsl --terminate $name

# Start it again and wait until the daemon reports that Incus is ready.
wsl -d $name --cd / -u root -e /usr/lib/wei/wait-ready 300
if ($LASTEXITCODE -eq 3) { throw 'first-start setup failed (see the message above)' }
if ($LASTEXITCODE) { throw 'not ready in 300 seconds' }
```

Exactly one password option is needed with `--user`:

| Option | Result |
|---|---|
| `--no-password` | The password stays locked, and the user may use `sudo` without one. This is a file in `/etc/sudoers.d`, checked with `visudo -c` before it is put in place (mode 0440). Members of `incus-admin` are root-equivalent through Incus anyway, so passwordless `sudo` adds little risk in this image. |
| `--password-hash-stdin` | Reads one crypt(3) hash from standard input (`$6$...`, `$y$...`) and sets it as the password. |

A plain password or a hash is never accepted as an argument or from the
environment, and the script never prints one. For the hash option, make the
hash without it appearing in a command line (`openssl passwd -6` asks for the
password), then pipe it in:

```powershell
$hash = wsl -d $name --cd / -u root -e openssl passwd -6
$hash | wsl -d $name --cd / -u root -e /usr/lib/wei/oobe.sh --user alice --password-hash-stdin
```

Things to know:

- The script asks nothing, ever, when `--user` is given. A missing password
  option, an unknown option or an invalid name stops it with status 2 and
  changes nothing. `--help` lists the options.
- It is safe to repeat: the same options change nothing and succeed. Another
  name is refused (status 1) while the account with UID 10000 exists (or an
  account with UID 1000 from an earlier build of the image: it is accepted as
  it is and counts as set up, with no questions). Changing
  the password option on the same account makes the account match the new
  option: `--password-hash-stdin` removes the passwordless-`sudo` file, and
  `--no-password` locks the password.
- Run `wsl --terminate NAME` after it, as in the example. WSL reads the
  default user from `/etc/wsl.conf` when the distribution starts, so until it
  restarts, a command such as `wsl -d NAME -e whoami` still runs as root.
- **A later plain start is quick.** WSL still runs the first-run script once,
  without options, the first time someone opens the distribution normally
  (`wsl -d NAME` with no command). Commands with `-e`, and `--no-launch`, skip
  it. After an unattended setup, that run recognises the finished setup (the
  account exists, is in its groups and is the default user, and can use
  `sudo`), asks nothing, prints two lines and exits 0. WSL then records
  UID 10000 as the default user and does not run it again.
- `wait-ready` exits 0 when systemd has finished booting, `weid`
  is running and it reports Incus ready. If it does not get there in time it
  prints what it was waiting for and exits 1. If the daemon reports that
  the first-start setup failed (or cannot run), waiting would not help: it
  prints the whole message and exits 3 at once.

WSL reads the default user from `/etc/wsl.conf` when the distribution
starts, which is why the example ends with `wsl --terminate`. A user named
there is used by `wsl -d NAME`, and decides who owns `/mnt/c`.

## What is in the image

- Debian 13 (trixie), systemd on, no kernel (WSL supplies it).
- Incus from `https://pkgs.zabbly.com/incus/stable`, pinned to one exact
  version, recorded in `/usr/lib/wei/incus-version`
  (`1:7.7-debian13-202612061644` at the time of writing). The repository key
  is checked against its published fingerprint when the image is built, and an
  apt pin keeps the packages at that version. Zabbly's package bundles QEMU,
  virtiofsd and UEFI firmware for VMs. The one thing added from Debian is the
  `ovmf` package: its firmware without SMM
  ([Virtual machines on AMD processors](#virtual-machines-on-amd-processors)).
- The Incus web UI (`incus-ui-canonical`), btrfs tools, `sudo`, `ssh`, and the
  network tools Incus uses (`ip`, `nft`).
- `$BROWSER`, `xdg-open` and `explorer.exe` shims that open web pages and
  folders in Windows ([Opening Windows programs](#opening-windows-programs)).
- `weid`, with `incusos_api` and `bootstrap` on, and pool `local`
  ([settings](configuration.md)), and the SSH agent of Windows as its agent for machines that forward one
  ([Your Windows SSH keys](#your-windows-ssh-keys)).
- `wei-tailscale`, the host program of the [Tailscale feature](tailscale.md), which is part of the `wei`
  package like everything else. It is **off**: nothing of it runs or listens until you turn the feature on
  (`wei tailnet on`, or the switch on the Tailnet page of the web UI). WSL needs nothing more for it. It adds about 7 MB
  to the download.
- `wei-logd`, the program that keeps the logs of machines (the plugin `imbh`, [logs.md](logs.md#the-log-store)), part of
  the `wei` package like everything else. It costs nothing until you turn the plugin on in an environment, and then it runs in
  a container of its own only while a machine runs or the logs are read.
- `wei-obi`, the optional package of the eBPF tracing of containers ([telemetry.md](telemetry.md#tracing-a-machines-services-with-ebpf);
  [install.md](install.md#the-optional-package-wei-obi)). The image is a whole distribution, so it has it installed; it is **off**: its unit waits, and nothing is
  traced until you turn the switch on for a machine. It adds about 50 MB to the download (OBI's program is 150 MB unpacked), and the source of OBI is published
  next to the image.
- IncusOS mode for `incusd`: `weid` creates `/var/lib/incus-os`
  (with its own marker file) before it reports ready, and Incus starts after
  it. That mode disables some Incus features: loop-backed pools, OVN, Ceph,
  LVM, iSCSI. The image does not contain that directory.
- Units that Microsoft lists as problematic under WSL are masked:
  `console-getty`, `systemd-resolved`, `systemd-networkd`, `NetworkManager`,
  the `systemd-tmpfiles-*` units and `tmp.mount`. Incus's packages ship no
  tmpfiles.d files, and WSL itself mounts `/run`, `/run/lock` and `/dev`, so
  nothing Incus needs is lost. `/tmp` is therefore on the root disk, not in
  memory.
- No `/etc/resolv.conf` (WSL writes it), a locked root account and no
  passwords.

## Language

Sessions use `C.UTF-8`: English messages, and every character works. It is set in `/etc/default/locale`. For another
language, for example Japanese:

```sh
sudo apt install locales
sudo dpkg-reconfigure locales     # choose ja_JP.UTF-8, also as the default
```

It applies to new sessions. An image made before 2026-12-18 has no `/etc/default/locale`, and its shells warn `setlocale:
LC_CTYPE: cannot change locale (en_US.UTF-8)`. This cures it:

```sh
echo LANG=C.UTF-8 | sudo tee /etc/default/locale
```

## Storage

The ZFS used by IncusOS is not in WSL's kernel, and IncusOS mode forbids
loop-backed pools, so the image makes its own storage:
`wei-storage.service` creates a **sparse btrfs image file**
`/var/lib/wei-images/local.btrfs` the first time it runs, and
mounts it at `/var/lib/wei-storage`. The daemon creates the pool in
`/var/lib/wei-storage/pool` (`storage.path` in `config.yaml`).
Settings for the image are in `/etc/wei/storage.conf`.

- `STORAGE_SIZE` (default `100G`) is the largest the pool can get. The file
  only takes the space that data uses. It applies when the file is created; an
  existing image is not resized by the service.
- The service **never formats an existing file**. It mounts the file if it
  already holds btrfs, and stops with an error if it holds anything else, or
  nothing. A new image is built under a temporary name and moved into place
  only when complete, so an interrupted start leaves nothing behind.
- If the Windows disk fills up, the image can fail like any full disk. Keep
  space free.
- The pool lives in the distribution's virtual disk. Unregistering the
  distribution deletes it.
- The WSL kernel has btrfs as a module. The service loads it if needed.

## Virtual machines on AMD processors

**Symptom.** On a computer with an AMD processor (seen on a Ryzen 7 8745HS,
WSL kernel 6.6.87.2, Incus 7.7), every virtual machine with **2816 MiB of memory
or more** stops while its system boots, and its state becomes `ERROR`.
`incus info NAME --show-log` (or `/var/log/incus/NAME/qemu.log`) has:

```
KVM: entry failed, hardware error 0xffffffff
...
EIP=00008000 ... SMM=1
```

2815 MiB works. The number of CPUs, the CPU model and the CPU options make no
difference. An empty VM (no operating system) does not trigger it: it happens
while the firmware starts the system.

**Cause, as far as it is known.** A q35 virtual machine has memory above
4 GiB from 2816 MiB on. The firmware that comes with Incus
(`/opt/incus/share/qemu/OVMF_CODE.4MB.fd`) enters System Management Mode
(SMM), and KVM running inside Hyper-V on AMD processors fails when it does,
with memory above 4 GiB. We found no setting of the VM, QEMU or the distribution
that avoids it, and we do not change the WSL kernel (it is shared by all your
distributions). It is not known which AMD processors and which kernels are
affected, or when Microsoft fixes it. Debian's `ovmf` package also has a build
without SMM (`OVMF_CODE_4M.fd`), and a 4 GiB Debian VM boots with it.

**What the image does.** `wei-firmware.service` runs at every boot.
When the processor is AMD and the machine runs under the Microsoft hypervisor,
it adds two links to `/opt/incus/share/qemu` (`OVMF_CODE_4M.secboot.fd` and
`OVMF_VARS_4M.fd`, pointing to Debian's `/usr/share/OVMF/OVMF_CODE_4M.fd` and
`OVMF_VARS_4M.fd`). Incus looks there first, so **a new virtual machine with
`security.secureboot=false` gets the firmware without SMM**. (The first link is
called `...secboot...` because that is the name Incus looks for; the file is the
build without secure boot.) On any other computer the service removes the links
and Incus uses its own firmware as shipped. The decision is in
`/run/wei-firmware.state`, and
`/usr/lib/wei/wei-firmware status` prints it. The
service adds only these two names, it never changes a file of Incus's package,
and if a name is already taken by a file that is not its own link, it makes no
links and says so in the journal.

Settings are in `/etc/wei/firmware.conf`:

- `smm=auto` (the default): as above.
- `smm=off`: always use the firmware without SMM for machines without secure
  boot, for example if your processor is affected and the check does not see it.
- `smm=keep`: never; Incus's own firmware, as shipped.

After a change: `sudo systemctl restart wei-firmware`. The change
applies to virtual machines that start afterwards, and Incus needs no restart.

**What stays.**

- **A virtual machine with secure boot (`security.secureboot=true`, which is
  the default when it is not set) is not changed.** It keeps Incus's firmware,
  because the firmware without SMM has no secure boot, and it must never run
  without it unnoticed. On an affected computer it still fails above 2815 MiB.
  Give such a machine less memory, or `security.secureboot=false` if its
  operating system boots without secure boot (in a Vagrantfile, inside
  `config.vm.provider "incus" do |i|`: `i.memory = 4096` and
  `i.incus_config = { "security.secureboot" => "false" }`); then the firmware
  without SMM is used. Images that need secure boot off say so
  themselves (`requirements.secureboot: false`) and the daemon sets it for
  them.
- **Machines that already exist keep the firmware they have.** Incus picks the
  firmware by the name of the machine's NVRAM file (`OVMF_VARS.4MB.fd` for
  Incus's own, `OVMF_VARS_4M.fd` for ours), so a machine made before the links
  existed goes on using Incus's firmware, and still fails above 2815 MiB. To
  move it to the firmware without SMM, stop it, then
  `incus config set NAME volatile.apply_nvram=true` and start it. Incus then
  throws away the machine's UEFI variables (boot entries and settings kept in
  NVRAM) and makes new ones. A system that boots through the fallback path
  (`EFI/BOOT/BOOTX64.EFI`, as the Debian and Ubuntu images do) starts as usual;
  one that depends on a boot entry may need it to be made again.
- **If the links go away while machines made with them exist** (you set
  `smm=keep`, or the computer is no longer an AMD one under Hyper-V), those
  machines have `OVMF_VARS_4M.fd` and Incus then gives them Debian's secure boot
  build (`OVMF_CODE_4M.secboot.fd`), which uses SMM and has no keys enrolled.
  On a computer that is not affected they boot as before. On an affected one
  they fail again above 2815 MiB. Either set `smm=off` again, or move them back
  to Incus's firmware with `volatile.apply_nvram=true` as above. The service
  names these machines in the journal when it removes the links
  (`journalctl -u wei-firmware`).
- **An Incus package upgrade** leaves the two links alone. If a later Incus
  package ships a file of the same name, it replaces our link. At the next boot
  the service sees that the name is no longer its own, removes the other link,
  and makes none; machines made with the links are then in the case of the
  previous point. The service says so in the journal.
- Whether a machine boots with the firmware without SMM has not been tried
  on a computer that has the fault; see [Status](#status).

## Synced folders and user IDs

Containers get synced folders through `raw.idmap` with the owner's UID and GID
from the project. This works for any owner without changing `/etc/subuid` or
`/etc/subgid`; the image already has the range Incus needs for containers.

## Status

On this page, "tested" means tried on a real WSL, not only in a container. The
setup is one computer: an AMD Ryzen 7 8745HS, a WSL kernel 6.6.87.2 and Incus
7.7. General results are in [features.md](features.md#how-it-was-tried).

**Worked on that computer**

- Importing the image with `wsl --install --from-file`, the `--no-password`
  setup and the default user after `wsl --terminate` (WSL 2.6.1, run from
  another distribution).
- The btrfs image for storage: creating it, mounting it with its options
  (`noatime,compress=zstd:1,discard=async`) and mounting it again after the
  distribution was stopped while a virtual machine was starting.
- Virtual machines with Debian guests on that storage.
- A Windows Server 2025 guest: see [windows.md](windows.md#status).
- The Windows relay of the SSH agent, `wei-pipe-relay.exe`: through WSL's interop, with a program of the same kind that serves an agent on a
  pipe of its own, it carried agent requests and answers in both directions, from a service of systemd that has no `WSL_INTEROP` and, as the script
  starts it, from inside the daemon's restrictions; with the Windows service stopped it said so in a fifth of a second.

**Not tried on a real WSL**

- The Windows OpenSSH agent itself ([above](#your-windows-ssh-keys)): the service was disabled on the computer, so no key of it was listed. The
  start of the relay by the system's systemd (as root, from the daemon's own unit) was tried only as a user's unit with the same settings.

- The user account with UID 10000 (the run above used an earlier image with
  UID 1000), and how `wsl.exe` passes a piped password hash on standard input.
- The warning "Failed to start the systemd user session" being gone, who owns
  `/mnt/c`, and that the first normal start asks nothing.
- The first-run script is tested in a container (146 checks), including its
  rules and its repeats, not under WSL's own start of it.
- Opening addresses and folders in Windows: the tests use stand-ins for the
  Windows programs. Not confirmed: what `rundll32 url.dll,FileProtocolHandler`
  does with these arguments and what status it returns when no handler exists;
  `file://` addresses of files and folders through it; Explorer's handling of
  `"/select,C:\a b"` as one quoted argument; whether the 2048-byte limit is
  right; that `%NAME%` is not expanded.
- The firmware choice for AMD ([above](#virtual-machines-on-amd-processors)):
  tested with a model of how Incus looks up firmware, not with a virtual machine
  on a computer that has the fault.
- Another processor (Intel), and a WSL that is not at 2.6.1.
- Two copies of the image, or another distribution with Incus, at the same time.
- Unregistering the distribution while machines run.
