# The guest agent and its updates

Every machine runs a small program, the guest agent, that the daemon puts there. It runs commands, copies files,
sets up the network and opens terminals and screens. It also writes the files of config and secret volumes ([volumes.md](volumes.md)) takes a program's request for a volume (`wei-agent volume`), and carries a program's calls to the plugins of its environment (`wei-agent plugin`: [plugins.md](plugins.md)). The daemon carries the agent inside itself, so when the daemon is
updated, the agents of the machines are older than the daemon's. The daemon replaces them.

## Watching the SSH server

Where the machine's box has no SSH server, nothing is forwarded for SSH. The agent of a Linux machine (or any Unix-like one) looks
every 15 seconds whether an `sshd` program is installed, whether something listens on its port, and which host
keys there are (a stat and a few small files, among them the kernel's table of listening sockets: no inotify and no connection
to the server, so it works in every guest, with or without systemd, costs next to nothing and leaves no line in the guest's
log). When that changes it tells the daemon over the session it already
has to the machine, and says it again every five minutes even if nothing changed.

The daemon then does the SSH part of what `provision` does, and no more: the SSH record, the forward (a proxy device for a
container) and the host keys. No provisioner runs and nothing in the machine is touched; the agent never installs, starts or
stops a server. The same state again changes nothing. A server that stopped is shown as gone only after about 45 seconds,
and changes of one machine are applied no more often than every 10 seconds; the forward stays when the server stops. A guest
that says things too often is left alone for two minutes. What the agent says is checked (port, host key form, size) before it
is used, and the daemon logs what it found.

`ssh` of a machine in the API (and in the web UI) says whether the machine has a server, why not, and whether the agent watches
(`watching`). It is false for an agent older than this one, which `up` or `provision` still finds a server for, and for a Windows
machine, which has no SSH server of ours.

## Running a box's hooks, and watching its application

A machine made from a service of the [catalog](catalog.md#services) (`wei/postgres`, `wei/mariadb`, `wei/valkey`, `wei/nats`, `wei/rustfs`, `wei/seaweedfs`, `wei/k3s`) has two more jobs for the agent. Both need an agent that has the
**`lifecycle/1`** capability, which replaces `service/1` and `service-publish/1` (there is no alias). An older agent makes `up` of such a machine fail with a message that says to update it, before anything is set up; that includes a box with parameters, which an agent from before `lifecycle/1` would have run without the parameters directory.

- **Hooks.** The box ships its scripts in `/usr/lib/wei/hooks` (the catalog build puts them there), and the daemon asks for one by **name**: the request says the hook (`first_start`, `configure`), the script's file name, where the credentials and the parameters are projected, the names of the files to wait for, the timeout, and the names (never the values) of the files that hold secrets. It carries no script text.
  The agent opens the script itself, **inside** `/usr/lib/wei/hooks` (a name that is a path, or a link that leaves the folder, is refused), keeps its own copy of what it read, and runs it as root. This version runs `first_start` and `configure`; `backup`, `restore` and `upgrade` are answered with *this agent does not run the hook yet*.
  One hook runs at a time. `first_start` is run once (a mark in `/var/lib/wei-agent/lifecycle` says it is done, so a restart, a second `up` and a reload do not run it again; a failed or refused one leaves no done mark, so the next `up` runs it again).
  The status is the answer: `0` done, **`3` refused** (nothing was changed; the first line of standard error is the reason), anything else or a timeout is a failure. A hook that runs past its timeout (clamped by the agent to the hook's limit: `first_start` 3600 seconds, `configure` 600, the others 7200) gets SIGTERM
  on its process group and SIGKILL ten seconds later; so does one whose `up` was cancelled. Its output goes to the `up`, a line at a time (16 MiB in all), cleaned of the machine's secrets (exact values of eight characters or more: the credential files that hold the password). The password is
  read by the script from the volume's files: it is in no argument and no environment variable.
  An entry may list files that the first start **publishes** (k3s's kubeconfig, which only exists once the cluster runs): the script leaves each in
  the folder named by `WEI_PUBLISH_DIR`, and the agent returns them with the end of the hook for the daemon to check and put into the credentials volume (only the listed names, UTF-8 text,
  8 KiB a file, 4 files).
- **Watching the application.** The agent says whether the application answers: `starting`, `ready` or `failed`. It looks at the listening sockets of the machine (no connection is made, so the server
  logs nothing) and asks the server itself (`pg_isready`, `valkey-cli ping`, the monitoring port's health check) only while it listens and has not answered yet, with a growing pause between tries.
  It reports a change when it happens and the state again every five minutes. The daemon checks what it says and listens to no more than a few dozen reports a minute.
- **Changing an answer later** needs the **`lifecycle-apply/1`** capability (also in an agent that has `lifecycle/1`; an older agent makes an `up` that changes a `configure` or `restart` answer fail naming the parameter, saying to update it). The `configure` hook is run as above; the request also names the launcher unit
  and the box's `restart` parameters, and `WEI_RUNNING` tells the script whether the unit runs. The agent decides **what waits for a restart**: it keeps, in `/var/lib/wei-agent/lifecycle`, the SHA-256 of each `restart` parameter's file as the last configure step accepted it and as the application was last launched, and a parameter is pending when they differ.
  A launch of the unit that it did not see (a restart by anyone, a crash and the unit's own restart, a reboot) counts as launched with what the files said, so it clears the pending state; the unit's start time (its monotonic timestamp and the boot ID) is how it notices. A machine with no record is taken as up to date.
  The agent reports **names only** (at most 16, each checked against the parameter name pattern by the daemon, which also drops a name the box did not declare as `restart`). `restart` asks the agent to restart the unit and wait, up to the unit's `restart_timeout`, until the application answers its check again; a unit that does not answer in time is reported with a short sentence (the check's own detail, cut), and the agent leaves the unit as it is: nothing is rolled back. The daemon never sends a unit name from a guest to the host, and the agent restarts only the unit it was asked to, as root, in the machine.

## Where an update stands

`agent.update` of a machine (the machine's page in the web UI, and `wei agent status`) says one of:

| State | Meaning |
|---|---|
| `current` | The machine runs the daemon's agent. Nothing is shown. |
| `waiting` | The agent is older and the update waits: for **jobs** to finish (a provisioner or a script runs), for an **operation** on the machine to end, for a **terminal** on a Windows machine to close, or because the daemon gave up for a while after repeated failures (**holdoff**; it says when it tries again). |
| `updating` | The daemon is replacing the agent now. |
| `failed` | The last attempt did not work. It says why and when the daemon tries again. If the new agent did not answer, the guest put the previous agent back (see below) and says `rolled back`. |
| `unreachable` | The daemon cannot reach the machine's agent at all. On a virtual machine, `incus_agent` means Incus's own agent in the guest does not answer; Windows guests are known for it (restart the machine or the Incus agent service in it). |
| `disabled` | The agent is older, and automatic updates are off for this machine. |

The page shows one line for it (for example "Agent update waits for 2 jobs to finish") with an **Update now** button.

## Update now

`wei agent update [MACHINE] [--force]` and the **Update now** button end any pause and start the update at
once, even when automatic updates are off. Jobs and operations still hold it back: they are never cut short.

On a Windows machine with a terminal open the update is refused (`terminal_open`): replacing the agent may end the
terminal. Close it, or say `--force` ("Update anyway" in the web UI).

## Turning automatic updates off

- For every machine: `agent.auto_update: false` in the [daemon's settings](configuration.md).
- For one machine: `config.vm.provider :incus do |i| i.agent_auto_update = false end` in the Vagrantfile.

Then only `up`, `agent update` and "Update now" replace an old agent. A feature that the old agent lacks answers `409` and
says the agent is being updated, or that updates are off and `agent update` does it.

## Rolling back

An update keeps the previous program next to the new one (`wei-agent.previous`). After the swap, the new agent
has to answer a health check within 25 seconds and keep answering for three more. If it does not, the guest puts the
previous program back and starts it, by itself (systemd, OpenRC, no init system, and the Windows service), and the daemon
reports `failed` / `rolled back` with the reason and does not try again for an hour (or until you ask).

## Updates over the network (on by default)

A machine whose Incus agent is unreachable cannot be updated by the daemon through Incus. So guest agents also fetch their
own update from the daemon, over the bridge of the machine.

**What it is.** The daemon listens on port 8470 on the gateway address of each Incus bridge that **it created** (the
bridge it sets up at first start and the private networks it makes). An agent asks that address, from time to time, for a
manifest of the agents the daemon carries, signed with a key that is made for each build. The agent checks the signature
with the public key that was built into it, then the size and hash of the program it downloads, and only then replaces itself
(and rolls back as above if the new program does not answer).

**What a guest can reach.** Only that port, on the gateway of its own bridge: two files (the manifest and its signature)
and the agent programs the manifest lists. Read only, no listing, nothing else of the host, a limit on how often one guest
may ask. A guest can download the agent programs, which are not secret. It cannot make the daemon do anything, and nothing a
guest says is used. A bridge that the daemon did not create is never listened on. The daemon creates no firewall rule: a host
firewall that blocks input from the bridge keeps guests out of this, and the daemon then updates agents through Incus as before.

**What it protects against.** A program that was changed on the way or on the daemon's disk is refused by the agent
(its hash is not the signed one), as is a manifest signed by another key or from an earlier build than the agent's own.
It does not defend against someone who has the daemon's own files (they hold the signing key of the build).

**Turning it off.** `agent.update_over_network: false` in the [daemon's settings](configuration.md); the daemon stops
listening. `GET /server` (`agent_updates`) says whether it listens and where, or why not (for example, the daemon has made
no bridge). A guest that finds nothing there keeps its agent and the daemon's own way updates it.

An agent from a build that had no signing key (a development build) takes no update over the network.

## The machine's names (the resolver)

On a Linux machine the agent runs a DNS server of its own on `127.0.0.57` (port 53, UDP and TCP; it answers only the machine itself) for the names of the
environment's zone (`<machine>.<zone>` and what is under it, the names a certificate grant adds), from records the daemon sends it. It points the machine's
resolution at itself and puts back what it found when the machine leaves the environment's way of working. `wei egress status` shows whether the machine's
programs reach it. What it answers, how a machine is pointed (systemd-resolved, a plain `/etc/resolv.conf`, or the hosts file as a fallback) and what it does
not cover (programs with their own DNS, containers on Docker's default bridge) are in [egress.md](egress.md#the-machines-names). The agent keeps what it was told in
its state directory, so it answers again at once when it restarts. Names outside the zone are the machine's own DNS's for one that is not isolated. For an isolated
machine the agent does not look them up: it sends each question (the name and the type, one line on a stream of its own over a channel it keeps open to the daemon,
`GET /v1/resolver/control`) and gives the program the daemon's answer, which is judged by the egress rules. It keeps no answers, joins identical questions in flight, sends at most
50 a second, and says in the answer (an extended DNS error) why a name is refused or why the daemon could not be asked. A name the daemon is asked about is not in the agent's
logs; the daemon's egress log has it. On a machine that is not isolated with systemd-resolved 255 to 257 (Debian 13, Ubuntu 24.04) the agent makes a dummy interface `weidns0`
(address `198.18.57.1/32`, alias `wei-agent resolver link`) through which resolved sends the zone, and only the zone, to the agent: it shows in `ip link`, goes
with the resolver, and an interface of that name that the agent did not make is left alone (the machine then has the hosts-file fallback); see
[egress.md](egress.md#the-machines-names). A Windows machine has the resolver when it is isolated (its interface's DNS server is the agent, set with `netsh`); one that is not isolated has none yet. Not run on a real Windows.

## Certificates for the machine

`wei-agent cert` gets the machine certificates for its own names from the environment's `certs` [plugin](plugins.md), and keeps them renewed. A
person must have granted the machine first (`wei certs grant`, [egress.md](egress.md#certificates-for-the-machines)); the command says so when it has not.

```
wei-agent cert get NAME [--name N]... [--dir DIR] [--owner USER] [--reload CMD] [--client]
wei-agent cert list [--json]
wei-agent cert rm NAME
```

Run as root. `get` makes an ECDSA P-256 key and a certificate request **in the machine** (the key is never sent), asks the plugin through the relay
the agent already makes (`/run/wei-agent-certs/certs.sock`), checks the answer (the key matches, the chain verifies, the serial agrees) and writes
`cert.pem`, `key.pem` (0600), `chain.pem`, `fullchain.pem` and `root.pem`, the key first and the certificate last, so a program that watches
`cert.pem` never sees a certificate without its key. `NAME` is a label (`api` is `api.<zone>`) or a name that ends in the zone; each `--name` adds one;
`--client` asks for client authentication too. The default folder is `/run/wei-agent/certs/NAME` (memory, root only); `--dir` and `--owner` put the files
somewhere a service can read.

The agent keeps what it knows in `/var/lib/wei-agent/certs/NAME.json` (0600) and every 30 seconds asks the plugin which of its certificates are
revoked. It renews at two thirds of a certificate's life, with a new key, and runs `--reload CMD` through `sh -c` (as root, 60 seconds at most, with `WEI_CERT_NAME`
and `WEI_CERT_DIR`) after a renewal and after it makes missing files again, not after the first `get`. A failed renewal is tried again after 5 minutes;
a plugin that is down changes nothing. A revoked certificate, or one whose grant is gone, has its files and record removed and does **not** run the hook.
A Windows machine's agent refuses `cert` and says why (its relay is a Unix socket, which the Windows agent does not make yet). The agent is still free of libc.

How to point a server at these files (nginx, Caddy, Traefik, Node, Go), with the reload hook, is in [certificates.md](certificates.md).

## Git for the environment's repository

`wei-agent gossip` sets Git up for the environment's own repository, the [`gossip` plugin](gossip.md), and is a thin wrapper of Git for the rest.

```
wei-agent gossip setup [-repo DIR] [-dir DIR] [-scope system|global]
wei-agent gossip push [-C DIR] [ARGS...]     # git push gossip ARGS
wei-agent gossip fetch [-C DIR] [ARGS...]    # git fetch gossip ARGS
wei-agent gossip gather [-C DIR]... [-notes PATH=NAME]... [-private NAME]... [-skip PATH]... [-dry-run] [-v]
wei-agent gossip status
```

`setup` prints the URLs it set (`fetch from https://gossip.<zone>:<port>/all.git`, `push to .../me.git`), which `git remote -v` shows too. `gather` snapshots the working trees and notes that the machine's spec names (or the ones given with `-C` and `-notes`), sends them to the machine's own
place and has the plugin compose `wei/notes`; it is the command for an AI agent's end-of-turn hook, and is described in [gossip.md](gossip.md#gathering-the-code-and-the-notes-of-a-working-tree).
It needs Git, reads the trees without changing them, keeps its snapshots in `/var/lib/wei-agent/gossip` (`~/.local/state/wei/gossip` for a user), and is not available on a Windows machine yet.
`gather: interval` in the spec makes the agent run it by itself.

For a relay with a name (the plugin's `git` endpoint) the agent keeps one line of `/etc/hosts`, `127.0.0.1 gossip.<zone> # wei-relay-gossip-git`, and
the file `/run/wei-agent-gossip-git/relay.json` with the name and the port; the line goes with the relay, and the agent removes a line a former agent
left when it starts. Only lines of that exact shape are ever changed. `setup` reads the file, asks the plugin for the environment's root through its
socket (`/run/wei-agent-gossip/gossip.sock`) and looks at the machine's system trust store. Gossip's certificate chains to the environment CA, which the agent puts in
that store (`wei-env-<tag>`) while the environment's `certs` plugin is on and replaces when the CA is rotated, so when the store has it `setup` sets **no** trust and
takes away a `http.https://gossip.<zone>:<port>/.sslCAInfo` that an earlier setup made (never one a person made). Where the store lacks it (a machine with no isolation, an agent too old
for it), `setup` has Git trust a root file for the URL alone (that setting, in `--system` Git configuration as root and `--global` otherwise): `/etc/wei/gossip/root.pem`, which the agent rewrites
within a minute when the plugin's root changes, or, with `-dir DIR`, a copy in `DIR/root.pem` that is not kept. It prints which it did.
With `-repo` it also makes the remote `gossip` there. The commands need Git in the machine and say so when it is not. The agent is still free of
libc, and a Windows machine's agent has no relays yet.

A machine whose spec says `gossip: {transport: mount}` ([the shared mount](gossip.md#the-shared-mount)) has two folders instead: `/mnt/gossip` (read-only, the plugin's
copy of the refs, a bare repository at `/mnt/gossip/repo.git`) and `/mnt/gossip-inbox` (its own). There, `setup` needs no certificate: it tells Git to trust the
export's path alone (`safe.directory`: its owner is the plugin's account) and, with `-repo`, makes the remote `gossip` the export's path with the usual refspec and no push URL.
`fetch` is then `git fetch gossip` from that folder. `push [-C DIR] [-full] [REFSPEC...]` makes a bundle of the commits the plugin lacks (all of them with
`-full`; nothing when it has them all) under temporary refs `refs/wei-push/*` that are removed again, writes it to the inbox under a name the plugin
does not look at and renames it when whole, asks the plugin to take it (`POST /v1/intake` through its socket) and prints what came of it; a bundle the
plugin refused is reported with its reason and exits 1. The refspecs are `SRC`, `SRC:DST` (a leading `+` is accepted) or none (the current branch); a
delete, and options such as `--tags`, are refused naming the option. Which of the two ways a repository uses is the URL of its remote `gossip`.

## Agent skills from plugins

A [plugin's skills](plugins.md#skills-for-coding-agents) (the three of [Gossip](gossip.md#skills-for-coding-agents), for one) are folders that the daemon puts
read-only in every machine while the plugin is on: `/usr/share/wei/skills/PLUGIN/SKILL/` (a Windows machine has `C:\ProgramData\wei\skills\...` and no link
command yet). A coding agent reads skills from a folder of the repository it works in, so `wei-agent skills` links them there.

```
wei-agent skills [list]
wei-agent skills link   [-repo DIR] [-home]
wei-agent skills unlink [-repo DIR] [-home]
```

- `list` prints the skills of the machine, one `PLUGIN/SKILL` per line.
- `link -repo DIR` makes `DIR/.agents/skills/PLUGIN-SKILL` and `DIR/.claude/skills/PLUGIN-SKILL` for each skill: symbolic links to the skill's folder.
  `-home` makes the links in `~/.claude/skills` and nowhere else; it is for when you want the skills in every repository of the user, and the command
  does nothing in your home folder unless you say so. One of `-repo` and `-home` is required.
- It **never overwrites** anything that is not a link it made: a folder, a file, or a link to somewhere else of the same name is left as it is, reported
  (`skipped ...`), and the command exits 1 after it has linked the rest. Run again, it changes nothing (`already linked`).
- It also removes its own links that point at a skill that is gone (the plugin was turned off), and only those.
- `unlink` removes the links that point into the skills folder, and only those: a link that someone else made, and anything that is not a link, stay.
- `wei-agent gossip setup -repo DIR` runs `link -repo DIR` after it set the repository up, so the repository's coding agents find Gossip's skills.

The links point into a read-only folder that the daemon writes: an upgrade of the plugin changes the text under the same links, and turning the plugin off
leaves them dangling until the next `link` or `unlink`. Add `.agents/skills/` and `.claude/skills/` to the repository's `.gitignore` if you don't want the links committed.

## The job queue

`wei-agent job` takes a turn at the environment's [job queue](plugins.md#jobs-the-job-queue) (the `jobs` plugin, which must be on) before heavy work, and caps the work's memory and processors. The queue is cooperative:
it holds back the commands that use it and nothing else. There is no `wei-agent job` on a Windows machine.

```
wei-agent job run [--slot heavy|light] [--memory SIZE] [--cpus N] [--wait DURATION] [--name TEXT] [--require] -- COMMAND [ARG...]
wei-agent job list
```

- `run` asks for a slot, waits for its turn (it prints where it stands: `ID is queued for a heavy slot: position 2`), runs COMMAND with the standard streams as they are, **heartbeats** while it runs, gives the slot back when COMMAND ends, and exits with COMMAND's own status (a command killed by a signal is `128` plus the signal's number; `127` and `126` are the shell's: not found, not executable).
  `SIGTERM`, `SIGINT` and `SIGHUP` are passed on to the command and the slot is given back before `run` exits.
- `--slot` is `heavy` (the default) or `light`. `--memory 6GiB` (a unit is required: `MiB`, `GiB`, `M`, `G`...) is what the work may hold; it is **counted** in the environment's memory budget **and enforced** as the command's own cap. `--cpus 4` limits the processors the same way.
  Without `--memory` or `--cpus` the command is not capped, but it still waits for its slot.
- `--wait DURATION` is how long to wait for a turn (`30m`; default 2 hours; `0` does not wait). When it is exceeded, `run` exits **75** and says so; the command did not run.
- `--name TEXT` is what the queue shows (the command's name by default, never its arguments, which may hold secrets).
- **The cap** is made in the machine's own cgroup: with `systemd-run --scope` where the machine has systemd (a `--user` scope for a user, a system scope for root), checked by reading the scope's own `memory.max` and `cpu.max`; else a child of the process's cgroup (cgroup v2, delegated); else no cap, and a line on standard error says why. The limits are inside the machine, so they never touch what Incus set for it.
- If the queue can't be reached (the plugin is off or down), `run` says so on standard error and runs the command anyway, **still capped**, unless `--require` is given: then it exits **78** and the command does not run.
- A person cancelling the job (in the web UI or with `wei jobs cancel`) stops the command (`SIGTERM`, then `SIGKILL` after a few seconds) and `run` exits **76**.
- A refusal of the queue names the flag it is about (`--memory`: more than the memory budget of 12288 MiB). Exit codes: **2** is a mistake in the command line or a refusal, **75** the wait ran out, **76** cancelled, **78** no queue with `--require`.
- `list` prints the slots, the memory and the jobs (the machine's own marked `*`). What other machines called their jobs is their text, cleaned of control characters.

```sh
wei-agent job run --memory 6GiB --name "e2e suite" -- make e2e
wei-agent job run --slot light --wait 10m -- go vet ./...
```

A coding agent that is not given a shell can use the MCP tools `job_acquire`, `job_status` and `job_release` ([plugins.md](plugins.md#for-an-ai-agent)); they give a lease and cap nothing.
