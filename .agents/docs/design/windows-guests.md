# Windows guests

Requested on 2026-12-16. Status: round 1 written (agent, service, jobs, scripts, files, users, terminal, daemon and CLI
changes); **nothing here has run on a real Windows yet**, and no Windows program was run at all (see "What is proven").

Windows guests are virtual machines. The goal is that `up`, provisioning, terminals, files, networks,
and finding and switching applications work in them as in Linux machines.

## What Incus 7.7 gives us (read in its source)

- `incus-agent` runs on Windows as a service: commands, a terminal (ConPTY) and files (SFTP) work. It runs
  as LocalSystem and ignores the requested user.
- It isn't in Windows by itself. The image's builder runs `install.ps1` from the agent's CD-ROM (a disk device with
  `source: agent:config`), and the VM keeps that CD-ROM so that the service can update itself.
- It recognises Windows by the image property `image.os`: `shared/osinfo.DetermineOS` lower-cases it and checks that it
  **contains** `windows` (so `windows`, `Windows Server 2025`). We use the same rule (`api.IsWindowsImageOS`), read from
  the instance's `image.os`, which Incus copies from the image. *Correction: this page first said "starts with Windows".*
- **Where the agent exe comes from.** The `agent:config` disk is an ISO that Incus builds at every start (label
  `incus-agent`). It holds `install.ps1`, `incus-agent-setup.ps1` and the certificates, and `incus-agent.exe` only if
  `incusd` has `INCUS_AGENT_PATH` set and that folder has `incus-agent.windows.<arch>`. **Checked in the Zabbly
  package (7.7, stable): it ships `/opt/incus/agent/incus-agent.windows.x86_64` (and `.i686`), and its unit sets
  `INCUS_AGENT_PATH`.** Not checked: the Debian archive's package. Incus needs `mkisofs` or `genisoimage` to make the ISO.
  A VM from an image that doesn't have the agent installed gets it from that CD at each boot.
- **The start checks of Incus** (`driver_qemu.go`): an image with `requirements.cdrom_agent: true` does not start
  without a disk device with `source: agent:config`; one with `requirements.secureboot: false` does not start while
  `security.secureboot` is true or unset.
- **Files.** Incus's file service prefixes `/` to the path, and its SFTP server on Windows drops the leading slash
  when what follows is a drive path, so `C:/Program Files/x` works. Incus calls `Chown` when a UID or GID is given, and
  that fails on Windows: the host sends -1 for both (`FileMeta{UID: -1, GID: -1}`).
- **Shared folders: half of it.** Incus attaches a virtiofs device for a `disk` device with a path, whatever the
  guest is. Its agent doesn't mount it on Windows and gets no list of mounts there. (An earlier version of this page
  said that Incus has no shares for Windows. That was wrong: the remark in its source is about the share that
  holds the agent.)

## Design

1. **A second agent binary**, `wei-agent.exe` (amd64), embedded in the daemon next to the Linux one. The
   same API and the same `internal/agent/api`; what differs is behind build tags (`internal/agent/guest/*_windows.go`
   and `*_unix.go`; the files of the Linux desktop are `!windows`). The Wayland desktop isn't part of it. `make agent`
   builds both; `make release` and `scripts/check-release.sh` need both.
   *Growth:* see the journal entry of 2026-12-16 on the Windows agent for the measured sizes.
2. **A Windows service** (LocalSystem) in `C:\Program Files\wei-agent`; state in
   `C:\ProgramData\wei-agent`. `connect` reaches it through a local endpoint that only SYSTEM and
   Administrators can open. No TCP port. *Correction: the endpoint is an AF_UNIX socket
   (`...\run\agent.sock`) in a directory whose DACL gives SYSTEM and Administrators full control and nobody else
   anything (protected, no inheritance), not a named pipe: Go has no pipe listener and a dependency was not worth it.
   It needs Windows 10 1803 or Server 2019 and later.* One instance only (named mutex `Global\wei-agent`).
   Replacing a running .exe: the file is renamed to `<name>.old-<n>`, the new one takes the name, the service is
   restarted (recovery actions are set for crashes), and the old files are deleted at the next install or start.
3. **Provisioning.** `shell` runs PowerShell for inline scripts and `.ps1`, `cmd` for `.bat` and `.cmd`. Jobs are process
   trees in a job object (no kill-on-close: background processes outlive the runner, as on Linux), so that cancelling ends
   all of them. *Windows has no grace period: cancel terminates the job at once.* `reboot: true`, `run:`, `env`, `sensitive_env` and file
   uploads work as on Linux. Script files are UTF-8 with a BOM, and output is decoded to UTF-8.
4. **Users.** `privileged: true` runs as LocalSystem. *The "elevated administrator where a profile is needed" of the
   first draft is not built: it is SYSTEM only.* `privileged: false` runs as the machine's user (`vagrant`, or
   `config.ssh.username`), by a token and not by a stored password: the token of the user's signed-in session if there is
   one (`WTSQueryUserToken`), else an S4U logon (`LsaLogonUser`, no password) with the profile loaded. The account
   is made with a random password that is thrown away, and `sudo` means membership in Administrators, which is
   removed again only if the agent granted it. The image's own `admin` account is not touched. UID, GID, home, shell,
   `take_ids`, `authorized_keys` and `ssh` are refused by the agent, naming the field, and the daemon sends none of them.
   If a service can't get the token, the job fails with the reason.
5. **Networks** (written in round 2; not run on a Windows). Fixed addresses of private networks through the IP Helper
   API (`CreateUnicastIpAddressEntry`), matched by MAC address; only the addresses the agent added are ever removed.
   Forwarded ports need nothing new, but Windows Firewall blocks them: the daemon sends the forwarded guest ports
   (`open_ports` in the network configuration, for Windows machines only) and the agent opens them with `netsh
   advfirewall` in rules named `wei-agent-tcp-PORT`, and removes only rules from its own saved list.
   The layout of the C structures (`MIB_UNICASTIPADDRESS_ROW`, `SOCKADDR_INET`) is written in `winnet.go` and checked
   by a test against the sizes and offsets of the header, but nothing has called the API.
6. **Synced folders** use virtiofs, as in Linux VMs (written in round 2; not run on a Windows). The guest needs the
   `viofs` driver (in virtio-win) and [WinFsp](https://winfsp.dev/). Our agent mounts each share by running
   `virtiofs.exe -t TAG -m MOUNTPOINT -o UID:GID` and keeps it running, from a saved list so the folders are back at boot
   before the provisioners run. `/vagrant` becomes `C:\vagrant` (in the Vagrant commands, `windowsGuestPath`); other
   Linux paths are refused, and `machine.PlanFoldersFor` plans the Windows folders. Details and the user's view:
   [windows.md](../../../docs/windows.md#synced-folders).
   - The tag is what Incus computes from the device's name (`"incus_" + HashName(name, 30)`, internal to Incus). The
     host computes it (`agentapi.MountTag`) and passes it to the agent. A test reads the rule from the source of the
     Incus module and fails when it changes. The other way, letting the guest read the tags, was not taken: nothing in
     a Windows guest lists virtiofs tags without the driver's own tools.
   - The device needs a `path` for Incus to start (`Missing mount "path" setting`) that its agent would use on Linux;
     on Windows it is a neutral one. It has `io.bus: virtiofs`, because with `auto` Incus falls back to 9p, which
     Windows can't use, when virtiofsd doesn't start.
   - WinFsp and the driver have to be in the image. We don't ship WinFsp (GPLv3 with an exception for free software) and
     don't install it unasked. If `virtiofs.exe` is missing, a folder that the Vagrantfile asks for makes `up` fail after
     the wait, with the agent's words (where it looked, what to install). The default `/vagrant` folder is
     `optional` (a flag of the synced folder in the spec, set by the Vagrant commands for that one folder): `up` waits a
     minute for it, then goes on, prints a warning, and the machine's `notes` (which the web page shows) say why. So an
     image without WinFsp can be used; round 2's first version failed `up` for the default folder too, which would have
     made every such image unusable.
   - To find out on a real Windows: whether `virtiofs.exe` accepts a folder as its mount point (its documentation shows
     only drive letters; the agent tries leaving the folder, removing it when empty, making it), the exact options,
     symlinks, change notifications, and read-only shares.
   - Known limits from its documentation: upper and lower case "may not work properly", no NTFS streams, not all
     security descriptors.
7. **Screen.** A Windows VM's console *is* its desktop. `screen_open` gives the console, and `screen_apps`,
   `screen_app_launch`, `screen_window_switch`, `screen_windows` and `screen_window_arrange` work there too: a service can't
   see a person's windows, so the agent starts a helper in the signed-in session, as that user. If nobody is signed in,
   the tools say so. The secure desktop (UAC, lock screen) can't be listed or controlled this way, and the
   tools say that as well. Written in round 3, unrun on a Windows:
   - The service finds the console session (`WTSGetActiveConsoleSessionId`, `WTSQueryUserToken`; no token means
     `no_session`) and starts `wei-agent desktop-helper` there with `CreateProcessAsUser`, as that user, on
     `winsta0\default`, with the helper's standard input and output as two pipes it made itself (no name, no ACL, so
     nothing else can talk to the helper). The helper is in a kill-on-close job, and ends when the pipes close. A change
     of user or session starts a new helper.
   - The protocol is one JSON line per request and per answer (`windesk_rpc.go`), with the api's codes (`no_session`,
     `secure_desktop`, `no_window`) carried back. The service keeps the window list's `revision` itself, counted when
     the list changes, and implements the long poll by looking every 250 ms.
   - Window numbers are made by the helper: the first time a handle is seen it gets the next number; the handle of a
     window that is gone is forgotten (Windows reuses handles) and its number is never given again while the helper runs.
   - What is a window: visible, not cloaked (another virtual desktop), not a tool window unless it asks to be on the
     taskbar, not the shell's own (taskbar, desktop), with a size and a title (or an owner). A window's `parent_id` is
     its owner; it is `modal` when the owner is disabled, which is how Windows blocks a parent. `switch` gives the
     keyboard to the window asked for, except that the topmost modal dialog of its family gets it (and `focus` says
     so); dialogs that don't block are listed in `children` and raised, and never take the keyboard. Raising uses
     `AttachThreadInput` and, if that is not enough, a tap of Alt; if the system still refuses, the answer says so
     instead of claiming a focus the window doesn't have.
   - Applications are the shortcuts (.lnk) of the two Start Menu folders. The ID is `lnk.` and a hash of the path, so
     a caller can never name a file; a request is looked up in the helper's own list. The program a shortcut starts is
     read from its LinkInfo (a parser of the MS-SHLLINK format with a fuzzer); a shortcut without one (Store apps,
     advertised shortcuts) has no target and its windows can't be tied to it by file. Windows are tied to an application
     by program file (`app_match: exe`); two shortcuts to one program give `app_also`, never a guessed link. Not built:
     Store (UWP) apps, the `launch` and `token` match levels, `arrange` and `capture` (refused, naming the route).
   - `open` starts a shortcut with `ShellExecuteEx` or a command with `CreateProcess` (no shell), and ties a new window
     to the start by process tree (`process`), or by program file (`app`); a program that handed over to a running
     instance and ended is reported as `existing` when a window of its application came to the front.
   - `close` posts `WM_CLOSE`, as the close button does; a new window of the same process in the time given is reported as
     a `dialog`.
8. **CLI.** `config.vm.guest = :windows` is accepted. `config.vm.communicator = "winrm"` and `config.winrm.*` are
   accepted with a note that they aren't used, because commands go through the agent. `ssh` opens PowerShell through
   the daemon.

## Tests

- Unit tests of everything that doesn't need Windows, with fake system calls.
- Windows binaries are cross-compiled and vetted in every `make`. Where Wine (in a container) is close enough, tests
  run there, and say so.
- Wine isn't Windows. ConPTY, the service manager, sessions, the firewall and networks need a real Windows VM:
  `vm_windows_*` scenarios with the capability `windows-image`, which names a local Incus image. We don't ship or
  download Windows; docs explain how to make an image.

### The test image

Suggested by the user on 2026-12-16: [incus-windows](https://github.com/antifob/incus-windows), read at commit
`3fca8eb` (2026-11-21). It installs Windows unattended in an Incus VM from Microsoft's evaluation ISO (checksums
pinned), adds the virtio drivers with vsock and `incus-agent`, runs sysprep and gives an image. Findings:

- It has no licence file, so we use it as a tool at a pinned commit and copy nothing from it into this repository.
- The build VM has 4 CPUs and 8 GB of memory. It needs an Incus that can run VMs.
- The image has `os: windows` and `requirements.cdrom_agent: true`, needs `security.secureboot=false`, and wants a
  disk device with `source: agent:config`.
- Its only account is `admin`, an administrator with a password that is public. WinRM opens at the first
  start. So: for tests only, on a network that only the host reaches, and the password is changed before anything else.
- It sets `raw.apparmor` and `raw.qemu` on the build VM; how that goes on WSL, which has no AppArmor, is unknown.
- Evaluation copies expire, so the image is rebuilt now and then and never shipped.

## What is proven (rounds 1 and 2)

- **Run:** unit tests on Linux of the parts that don't need Windows: Windows path and name rules, command lines
  (with a reference parser, and fuzzers), script files, output decoding, install/upgrade file steps with temporary
  folders, the host's choice of paths and commands per system (a fake executor), the engine's choices with the fake Incus
  (which now checks the start rules of Incus), the API and CLI mapping. Round 2 adds: the layout of the IP Helper rows,
  the firewall rule bookkeeping (only own rules are removed) with a fake firewall, the supervisor of the shares with
  fake programs, the mount tag rule against the Incus source, mount point and registry path parsing with fuzzers
  (the fuzzers found one crash, a length change by lower-casing, fixed), and the fake agent, which finds a share
  only by Incus's tag rule.
- **Compiled and vetted only:** everything under `*_windows.go` (`GOOS=windows go vet`, `go build`). It was written from
  the documentation of the system calls.
- **Not run anywhere:** the service and SCM calls, the AF_UNIX endpoint and its ACL on Windows, job objects,
  `NtResumeProcess`, tokens (`WTSQueryUserToken`, S4U), `NetUserAdd`, registry boot state, the rename-while-running
  upgrade, SFTP paths with a real Incus, ConPTY through `shell`. No Windows program was run: the build host is a WSL
  distribution of a Windows computer, and a .exe started there would run on the user's real Windows.

## What ran on a real Windows Server 2025 (2026-12-17)

The first real run (Windows Server 2025, Incus 7.7, a VM in the development distribution; log in `build/windows-tmp/real-run.md`,
JOURNAL.md 2026-12-17). **Ran and worked:** the service (auto start, restart actions), install and upgrade over the
running agent (rename trick), `version`, the ACL of the socket directory (a non-administrator is refused, an
administrator connects), `connect` through `incus exec`, user creation, jobs as SYSTEM and as the user, PowerShell and
cmd scripts, Japanese output, exit status, stderr, 10 MB of output, a process outliving its job, cancel, and the host's
`WriteFile` (creating missing directories) through the real Incus. **Fixed after the run:** adding the user to
Administrators (the member is now a SID), the S4U logon request (one buffer), and a network-type logon for accounts that
may not log on as a batch job. **Not run yet:** reboot from a provisioner, the terminal as the user, upgrade while a
job runs, the network and firewall parts (the test machine has no network card), synced folders, the session helper and
applications, the daemon's own path (`up`).

## The channel to the guest: one long session

The Incus agent of a Windows guest goes deaf after some `incus exec` starts (the virtio-win viosock bug, see
`docs/windows.md`), so the daemon makes one connection per boot instead of one per request.

- **What runs.** `wei-agent mux` (started by one `incus exec`) speaks the session protocol of
  `internal/agent/mux` on its stdin and stdout. The host opens a stream per HTTP connection to our agent (`api` is the
  only target; the target is a name from a fixed list, never a path or address); the program dials the agent's local
  socket for each and copies bytes. All requests, event streams and uploads of `host.Client` use it on Windows
  (`Options.Mux`: automatic, `on`, `off`; the environment variable `WEI_AGENT_MUX` sets the default, and `on`
  runs a Linux machine over it, which is how the whole suite covers it on podman).
- **Owner.** The agent manager (`host.Manager`, one `host.Client` per instance) starts the session on the first need,
  never at daemon start, and restarts it after a loss. `Ensure` asks the installed agent for its hash over the session,
  so the session start is the one exec; an agent without `mux` (older, or not installed) answers with a usage error or
  127 and the client falls back to one exec per connection until the next `Ensure`. The choice to try is by the
  machine's system (Windows) and the capability the agent reports (`mux/1` in `Info` and `version --json`).
- **Protocol.** Frames: type (bit 7 = critical), stream id, length, payload (at most 32 KiB sent, 64 KiB accepted).
  Hello (once each way, JSON): protocol version, agent version, a random nonce chosen by the host and repeated by the
  guest (so an answer belongs to this session), the machine's id and boot id, limits. Per stream: open, data, fin
  (half-close), reset, credit. Session: ping/pong, goodbye (a reason: restart, stopped, halting). An unknown type
  without the critical bit is skipped, with it the session is closed. The guest is untrusted: every length, count and
  credit it sends is bounded, and a violation ends the session.
- **Head of line.** Control frames always go before data; data goes one frame per stream in turn; a receiver buffers at
  most one window (256 KiB) per stream and returns credit only as its reader reads, so a stuck reader holds up only its
  own stream. Tested under the race detector: one stuck reader, a 1 GiB copy and a typing terminal (worst round trip a
  few milliseconds).
- **Recovery.** If the session is lost, the next call starts one after 2 s; failures are retried after 5, 35, 105, 285
  and 645 s, then every 5 minutes. The guest's agent knows locally whether a session is connected and restarts the
  `Incus-Agent` service (3 times at most, after 90 s, then 3 and 6 more minutes) when none comes back, unless the host
  said goodbye on purpose or something else runs through the Incus agent; the retries are timed to follow its restarts.
  A named error says what is wrong ("the machine's Incus agent stopped answering").
- **Daemon restart and upgrade.** The session cannot be found again without an exec (an Incus exec can't be re-attached),
  so a restart of the daemon costs one exec start. An upgrade of our agent restarts the service, not the `mux` process
  (which dials the socket per stream): the session stays and new streams reach the new agent.
- **Terminals (built; the Windows part not yet run on a machine).** A terminal started with `Incus.Exec` is one more new connection to the Incus
  agent, so it would bring the stall back. A terminal is a second target of the session, `shell`, served by the
  `mux` process itself (not by the agent's service, so an upgrade of the service doesn't cut it). The host sends one
  JSON line on the new stream (`{"user":"...","cols":80,"rows":24}`, at most 1 KiB) and reads one back
  (`{"ok":true}` or `{"error":"..."}`). From then on the stream carries messages of one type byte and a 16-bit length
  (data up to 16 KiB; resize: columns and rows as two 16-bit numbers, host to guest; exit: a 32-bit status, guest to
  host, followed by the end of the stream). The guest creates a pseudo console (ConPTY: `CreatePseudoConsole`) and
  starts PowerShell in it with the user's token (the same `openIdentity` as the `shell` command uses today);
  closing or resetting the stream closes the pseudo console, which ends the shell. The guest is untrusted: the host
  reads at most 16 KiB per message and refuses other types; the user is the host's, the guest only checks it exists.
  The agent reports the capability `shell/1`; without it (an old agent) the engine uses `Incus.Exec` as today.
  Host API: `Client.OpenShell(ctx, ShellSpec{User, Cols, Rows}) (host.ShellConn, error)`; `ShellConn` is an
  `io.ReadWriteCloser` with `Resize(cols, rows)` and `Wait() (code int, err error)`; Read ends with `io.EOF` when the
  shell ended or `Close` was called, and with an error wrapping `ErrUnreachable` when the session was lost. The
  optional interface `incus.ShellAgent` carries it to the engine (as `incus.DesktopAgent` does the desktop);
  `ErrShellUnsupported` (no session, an agent without the target) means "use `Incus.Exec`", any other error (a stalled
  Incus agent, a user that doesn't exist) is the answer, because an exec would bring the stall back. The fake
  (`incustest`, `World.DropShells`, `WindowSizeOf`) implements it and counts no contact with the Incus agent. On Linux
  the same target gives a login shell on a pty (`guest/terminal_linux.go`, without the desktop's variables), so the
  podman suite can run terminals over the session; the engine doesn't use it for Linux yet.
  What a terminal may not leave behind or take: at most 8 terminals per session (`api.MaxTerminals`, counted on both
  sides: the session's 32 streams are shared with the API calls); the guest ends a terminal when the host closes the
  stream even while it is blocked writing into a shell that reads nothing (`Stream.Done`); on Linux closing hangs the
  session up, then after 2 s kills what is left of the shell's session, background jobs included (a program that made a
  session of its own, a daemon, stays, as with any login); the pty is owned by the user and moded 0600 before it is
  unlocked (`TIOCGPTPEER`); the master is never used with `Fd()` (it would make a blocked Read ignore Close); all
  descriptors above 2 are close-on-exec before the shell starts. On Windows the shell is in a kill-on-close job object
  (no job, no terminal) and is made with the program's standard handles empty. Not covered: processes a shell has others
  start for it (Task Scheduler, WMI) are not in the job. Output is raw bytes of an untrusted guest: whatever shows it to a
  person must treat escape sequences as hostile.

## Order of work

1. Split the agent by build tags; the Windows binary with service, connect, info, install and upgrade.
2. Jobs, files, users, reboot, terminal. CLI and daemon changes.
3. Networks and firewall. Synced folders (round 2, written).
4. Applications and windows through the session helper.
5. Image guide, real Windows VM.

Users' page: `docs/windows.md`.
