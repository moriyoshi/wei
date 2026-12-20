# incus-provision Development Journal

Findings, decisions and their reasons, in the order they happened. What the
product does now is in `docs/` and `api/openapi.yaml`; this file is for what
those can't tell you: what was tried, what turned out to be wrong, and what
looks odd but is on purpose.

Rules:

- Append new entries to the end. Don't rewrite old ones: if something turned out
  to be wrong, say so in a new entry.
- Say how a thing is known: measured, read in someone's source, or assumed.
- Give evidence for "it works": which command, on which environment.

The entries for 2026-12-15 and the first hours of 2026-12-16 were written
afterwards, on 2026-12-16, from the working notes. Times are JST.

---

## Why this isn't IncusOS in WSL (2026-12-15)

The request was "a WSL distribution of the latest IncusOS". IncusOS itself can't
run there: it is an appliance image that expects Secure Boot keys, a TPM,
encrypted disks, its own kernel image and ZFS, and WSL offers none of these.

What the team needed turned out to be something else: what Vagrant does, on
Incus, driven by their own Vagrant-compatible CLI. So the product is a
supervisor, `incus-provisiond`, for any Linux host with Incus. The WSL
distribution is one way to package it.

### Decisions that came from that

- **No "wsl" in product names, and no WSL-specific code in the daemon.** What
  differs per host is a setting. WSL specifics live in `packaging/wsl/`.
- **The guest agent is embedded in the daemon executable**, as a separate small
  static binary. One file to install, and the versions always match.
- **Incus is the source of truth.** Machines carry `user.provision.*` keys; only
  the specs the CLI sent are stored by us.
- **The daemon never reads a Vagrantfile.** The CLI sends the resolved result as
  JSON. Unsupported fields are refused by name, never ignored.
- **The IncusOS-compatible API is an optional subset.** It reports the host's
  real OS name, so nobody mistakes the host for an official IncusOS.
- **Bootstrap (pool, bridge, default profile) is off by default**, and on in the
  WSL image. On a host that already has Incus set up, we touch nothing.

### IncusOS mode is a folder

`incusd` enters IncusOS mode when `/var/lib/incus-os/` exists at its start, and
then proxies `/os/*` to `/run/incus-os/unix.socket`. We use that, which also
gives the provisioning API a TLS route (`/os/provision/1.0`). It costs some
Incus features (loop-backed pools, OVN, Ceph, LVM, iSCSI).

Consequence for the image: the folder must not be in it. The daemon creates it
with a marker file (`.incus-provision`) before it reports ready. A bare folder
looks like a real IncusOS, and the daemon refuses to start on one.

---

## Web UI decisions a future reader might "fix" (2026-12-15)

Vite + SolidJS, built with oganesson's `og`, embedded in the daemon.

- **No cookies.** The session token is in `sessionStorage` and goes in an
  `Authorization` header. Browsers share cookies between ports on `localhost`,
  so a cookie would be sent to an untrusted guest app on a forwarded port.
- **The login link carries its token in the URL fragment**, works once and
  expires after a minute. Only members of `incus-admin` can ask for one.
- **A small Go handler serves the files, not oganesson's runtime.** Nothing here
  needs server-side JavaScript in a root service.
- **The main socket's handler must not be reused through incusd's proxy.** It can
  hand out login links. The proxied route has its own kind (`Proxy`).
- **Vite is pinned.** 8.4.4 did not build with the `og` version we use.

---

## A real Incus in podman: what the fakes had hidden (2026-12-16)

Until then everything ran against a fake Incus. A rootless podman environment
(`test/incus/`) runs a real one with containers.

### Facts about Incus that the fake had wrong, or didn't know

- A missing command in `exec` is a failed operation with status 127 or 126 in its
  metadata, not an error on the request.
- The event stream needs its own connection.
- A host-path disk isn't allowed on a VM with `migration.stateful=true`. So a VM
  either saves its memory on suspend or has synced folders, not both.
- The `images:` cloud images have no SSH server.
- Incus itself freezes containers while it snapshots them on directory storage.
- Unprivileged containers need at least 65536 subordinate IDs starting at 65536
  or above. `raw.idmap` needs no `/etc/subuid` line of its own, so the
  `root:1000:1` lines were removed from the image.

### Bugs found by it, and by a code review around the same time

Waiting on an operation hung once its event stream had ended; resume failed; the
agent was never installed in some cases; large uploads broke the pipe; a machine
from a packaged box never became ready; leaked bridges; a box name could take
over a user's own image; code running as root followed symlinks.

**Rule since then:** a bug found on a real Incus is fixed in three places: the
product, the fake, and a test that fails without the fix.

---

## E2E harness (2026-12-16)

Modelled on Cornus's: Starlark scenarios in `e2e/scenarios/`, a runner in
`cmd/incus-provision-e2e`, and targets `fake`, `podman` and `host`. The builtin
reference in `docs/testing.md` is generated.

- **Skips are visible**, with the reason. `--require-no-skip` makes them fail, so
  a missing capability can't pass for success.
- **`host` refuses to run without `--allow-host`**, and only touches what it
  creates. Scenarios that wipe Incus are podman-only.
- **Every scenario ends with a leak check.** It also reports things that
  disappeared without the scenario's doing. See the gotcha on 2026-12-16, 12:00.

---

## Environment-wide snapshots (2026-12-16)

`snapshot save` without a machine covers all machines at the same moment.

- **No stored state of our own.** They are same-named snapshots on each machine.
- **All or nothing.** Snapshots get a temporary name (`provision-tmp-...`, which
  is reserved), and are renamed when all of them exist.
- **Machines are paused during the save** by default, and marked
  `user.provision.paused`, so that they are thawed even if the daemon dies.

### The flag that meant two things

After `kill -9` during a save, the snapshot could still appear later. One flag
meant both "this operation can be resumed" and "its result is decided".
`Op.Commit()` is now the one durable point of no return, separate from resuming.
`reconcile.go` finishes or removes what was left.

A second bug in the same area: a leftover temporary snapshot could overwrite a
newer snapshot of the same name.

---

## First import into a real WSL (2026-12-16, 08:54)

WSL 2.6.1, kernel 6.6.87.2, imported with
`wsl --install --from-file ... --no-launch`. The default distribution did not
change. The btrfs image, the pool, the bridge and the profile were created at the
first start, and the UI answered from Windows on `localhost:8460`. First full
suite there: 50 passed, 1 failed.

### Two leftovers of the container base image

`debian:trixie-slim` is made for container builds, and brought two files along:

- `/usr/sbin/policy-rc.d` returns 101, so **a package upgrade left the old daemon
  running**. The sign was a line in dpkg's output; the new binary was on disk
  and the old one still in memory.
- `/etc/dpkg/dpkg.cfg.d/docker-apt-speedup` makes dpkg skip fsync.

Both are removed, and `verify-tar.py` checks for them. podman tests could not
have shown this, because the image was never upgraded there.

### The one failure was the test's

`env_snapshot_same_moment` had limits made for directory storage, where a save
took about six seconds. On btrfs it took about half a second, with each machine
frozen for about 0.2 s. The check now compares each machine's freeze with the
times of the snapshots, and keeps the length limits for directory pools only.

---

## A VM that restarts itself at its first boot (2026-12-16)

The first real `up` of a VM failed: "the machine stopped while waiting for its
agent". A plain `incus launch --vm images:debian/13/cloud`, without our software,
showed why: the guest reboots by itself about 3 s into its first boot.

From Incus 7.7's source, and then measured:

- A reboot from inside the guest passes through `Stopped`, for about 2 s here.
  It sends neither `instance-stopped` nor `instance-shutdown`. Every real stop
  sends one of them.
- The lock Incus holds meanwhile isn't visible in the API. It only shows as
  `Instance is busy running a "restart" operation` on other requests.
- The status can also be `Error`: QEMU exists, but its monitor doesn't answer. In
  33 observed restarts, 27 showed only `Stopped` and 6 also showed `Error`.

So **a stopped instance isn't a stopped machine** until Incus said so, or until it
has stayed down longer than a restart takes (`Options.RebootGrace`, 30 s). The
logic is in `internal/engine/incusengine/life.go`. Changes refused as busy are
retried within a limit (`internal/incus/busy.go`).

### Lessons

- **One pass proved nothing.** Between two failures and the fix, the same build
  passed `vm_up` once. Timing bugs need a forced order in the fake and
  repetition on the real thing (`vm_first_boot`, 10 of 10).
- **The first fix was half a fix**, because the fake was taught `Stopped` and not
  `Error`. It now goes through every order that was seen.
- **The fix had a bug of its own:** a halt that we asked for could look like a
  guest reboot, and the machine read as `running` for 30 s.

### The cost, chosen deliberately

A crash that sends no stop event is reported only after the 30 s.

---

## WSL distributions share more than you'd think (2026-12-16)

They have separate filesystems and process IDs. But they share one kernel, one
network namespace and one cgroup tree. Two bugs came from that.

### Network: the bridge of a deleted distribution

After a distribution was unregistered, its `incusbr0` and its firewall table were
still there, because only a full WSL restart clears them. The next import found
the name taken and stopped, so machines had no network.

Bootstrap now takes the first free name of `incusbr0` to `incusbr9`. It marks the
network as its own (`user.incus-provision.bootstrap`), and picks a subnet that
no address or route uses. It **never adopts or deletes** a bridge it doesn't own,
since that may belong to a running distribution. A bridge name set explicitly is
never replaced by another one.

Read in the source, not tried: the nftables table `inet incus` is shared by every
Incus in the namespace, with chains named after the bridge. Two daemons with the
same bridge name would remove each other's rules.

### Cgroups: two users with UID 1000

systemd names a user's cgroup after the UID. Our first user and Ubuntu's both had
1000, so both systemds managed the same `user@1000.service`. When our user logged
out, our systemd waited two minutes for processes it can't see (they read as PID
0), and every login meanwhile printed "Failed to start the systemd user session".

The account now gets **UID 10000**. Don't change it back to 1000 because that's
what everyone else uses: that is the problem. Lingering was considered and
rejected, since two systemds would still manage one cgroup.

Ubuntu's processes were not harmed. From systemd 257's source, `cgroup.kill` is
written only on an explicit request. That does mean `loginctl kill-user` in one
distribution could reach another's processes.

---

## Unattended first-user setup (2026-12-16)

`oobe.sh --user NAME` with `--no-password` or `--password-hash-stdin`.

- **A plain password is never accepted**, and neither password nor hash is taken
  as an argument, where other processes could read it.
- **Passwordless `sudo` adds little risk here**: members of `incus-admin` already
  amount to root.
- **"Setup is complete" is read from the system**, not from a marker file: the
  account, its groups, WSL's default user, and a way to use `sudo`. WSL still
  runs the script without options at the first normal start, and that run must
  ask nothing.
- **`wsl --terminate` is needed afterwards**, because WSL reads the default user
  only when the distribution starts.
- **`wait-ready` exits 3 at once when first-start setup has failed.** Before, it
  waited the full five minutes for something that could no longer happen.

Run from inside another distribution, `wsl.exe` prints `Failed to translate
'\\wsl.localhost\...'`. It is harmless: it tries to keep the current folder.
`--cd /` avoids it.

---

## Full runs on the final engine (2026-12-16, 11:38 to 12:20)

| Where | Result |
|---|---|
| WSL, btrfs, first part | 57 passed, then the distribution was stopped from outside |
| WSL, the 10 remaining VM scenarios | 9 passed, 1 failed |
| WSL, the failed one again, alone | passed |
| podman, the 10 podman-only scenarios | 9 passed, 1 skipped (`bootstrap_on_btrfs`: no loop device) |
| `go test -race ./...` | 26 packages ok |

So all 77 scenarios passed except `bootstrap_on_btrfs`, but not in a single run.

### An unplanned test

The distribution was stopped in the middle of a VM's `up`. It came back by itself:
the pool was mounted with no btrfs errors, bootstrap changed nothing, and the
daemon resumed the interrupted `up` and finished it. That took almost three
minutes, because the guest's first boot had been cut off.

### Gotchas for the next person

- **Run one harness at a time, and don't clean up next to it.** The one failure
  above was the leak check noticing that someone deleted an unrelated VM.
- **WSL stops an idle distribution** soon after its last terminal closes, with
  machines running in it. Hold a process open during long tests.
- **In scripts, use `wsl.exe -e`, not `--`.** With `--`, a shell expands `$f`
  before your script sees it.
- **`incus` reads standard input.** In a script that is itself read from standard
  input, it eats the rest of the script. Use `</dev/null`.
- **Check that a background run has started.** One "running" suite had never
  started, because of a quoting mistake in the command that launched it.

---

## Open (2026-12-16)

Not tested:

- An import of the image with UID 10000, and the bridge fallback, on a real WSL.
  Both are tested in podman only.
- A password hash piped through `wsl.exe`.
- `bootstrap_on_btrfs`, anywhere. The WSL image's own first start covers much of
  the same ground.
- Two of our distributions running side by side. They would share UID 10000.
- The team's CLI against this API, and several clients at once.
- The CI workflow.

Known limits:

- A command typed right after resizing a VM's terminal can still see the old size.
- In VMs, files that root writes to a synced folder belong to root on the host.
- Suspended containers, and VMs with synced folders, are only paused. They don't
  survive a stop of the host or of WSL.

Not decided: the final product name (`incus-provision` is a working name), the
licence, the maintainer name, and where to host the downloads.

---

## Long names broke the layout, and the layout test looked away (2026-12-16)

A user saw a long name stick out of the web UI's sidebar.

**Cause:** a CSS grid column of automatic width is never narrower than its content.
One long unbroken name widened the whole list, so the ellipsis on the name itself
never applied. Lists whose names may be long need
`grid-template-columns: minmax(0, 1fr)`.

**Why no test caught it:** the layout test looked only inside `<main>`, and the mock
data had short names only. Once it covered the sidebar, the drawer, dialogs and
toasts, with names as long as the API allows, it found the same fault on the
environment pages. Without the fix it failed at all four window widths.

**Evidence:** 84 Playwright tests and 158 unit tests pass.

A terminal resize test was flaky as well: it asked for the size once, before the
resize had arrived. It now asks again until the answer is right.

---

## An idle daemon kept Incus busy, and every test passed (2026-12-16, 12:44)

A user noticed `incusd` at about 120% CPU and `incus-provisiond` at about 40%, on a
WSL distribution with no machines.

**Measured:** `incus monitor` showed about 1,000 `GET /1.0/instances?recursion=2` a
second, all from our daemon. Its CPU time fitted a start at about 12:04, when
`vm_suspend_incus_restart` had restarted Incus.

**Cause:** in `consume` (`internal/engine/incusengine/cache.go`), the wait for the
next event has a deadline, which is how the periodic full read is timed:

```go
ev, err := s.Next(ctx)
cancel()
switch {
...
case ctx.Err() != nil: // the resync timer, not a failure
```

After `cancel()`, `ctx.Err()` is never nil. So every error of the stream was taken
for the timer. Once the stream was lost, `Next` failed at once, a full read
followed, and it went round again with no pause.

**How it was confirmed:** restarting only our daemon, and not Incus, took both
processes from 119% and 41% to 0%, and the requests from 1,988 in 2 s to none.

### Why nothing caught it

- **The bug hid itself.** Reading everything 1,000 times a second is a good
  substitute for events, so every scenario that restarts Incus still passed.
- **A missing log line was the clue.** "lost the Incus event stream; reconnecting"
  should have been there at 12:04, and wasn't.
- **No test looked at what the daemon does when there is nothing to do.** "It
  works" and "it is quiet" are separate things to test.

### Lessons

- Read a context's state before calling its `cancel`, never after.
- A loop that can be driven by errors needs a lower limit on its pace that holds
  whatever the error is. The 1 ms minimum here only set the speed of the loop.

**State when this was written:** the cause is known and the fix is being made. Until
it is installed, any restart of Incus brings the load back, and
`systemctl restart incus-provisiond` stops it.

## 2026-12-16: Vagrantfile loader (`internal/vagrantfile`)

- **Decisions.** Ruby only evaluates and records; Go decides. `loader.rb` is sent to
  `ruby -e` on file descriptor 4 (no file on disk) and the result comes back on
  descriptor 3, so a Vagrantfile's `puts` and `warn` (which go to `Options.Out`)
  can't corrupt it. `Vagrant.configure` blocks and `define` blocks are queued and
  run after the file, as in Vagrant: that is why a loop variable captured by a
  `define` block behaves as it does there. Each setting is recorded as an
  operation with its line; a machine is the replay of outer operations, its own,
  then the `incus` provider's `override` operations.
- **Licence.** Written from the public documentation only. Where it is silent we
  chose, and `testdata/*/golden.json` shows what was chosen.
- **Test setup.** The host has no Ruby. `test/vagrantfile/run.sh` runs the
  package's test binary in podman with Ruby 2.7, Debian trixie's 3.3, 3.4 and 4.0.
  Goldens must be the same for all: error text that differs per version (syntax
  errors, frame labels) is normalised in the test, not in the loader.
- **Surprise.** Ruby 4.0 reports a call through `require` as a second backtrace
  frame at the same line; the loader drops repeated frames.

---

## The idle load is fixed in the code (2026-12-16)

Follows "An idle daemon kept Incus busy, and every test passed".

- **Fix:** `consume` reads the deadline's state before `cancel()`. A lost stream is
  now logged, reopened after `RetryInterval`, and followed by one full read.
- **Limit:** full reads are at least `MinResyncGap` (1 s) apart, whatever asks for
  them, with a warning when the limit takes effect.
- **A second loop, found while looking for others:** a failing reconcile pass that was
  asked for again reset its round counter and went round without a pause. It now waits.
- **Evidence:** with the bug put back, the new tests time out, and the Podman scenario
  `idle_after_incus_restart` counts 519 full reads in 8 s. With the fix it counts
  none, and a machine stopped outside our daemon shows up after about 1 s.
  `idle_daemon` checks the same without a restart.
- **Not tested yet:** the two new scenarios on a real WSL distribution.

---

## Launching a machine from a box (2026-12-16)

`POST /boxes/{id}/:launch` makes an environment and its one machine from a box and
starts it. Decisions and the reasons:

- **`launched_from` lives beside the spec, not in it** (`StoredSpec.LaunchedFrom`).
  A spec comes from clients; anything inside it could be set by a `PUT`. `PutSpec`
  clears the field, so a `PUT` makes the environment ordinary and destroy no longer
  forgets it. The contract says so.
- **Two launches of one name give one winner.** The spec file is created with a hard
  link (`Store.CreateSpec`: `EEXIST` is `ErrExists`), not stat-then-write.
  `TestCreateSpecRaceHasOneWinner` and the engine test with 8 simultaneous launches
  (one `CreateInstance`) hold this. A refused launch (unknown box, bad field, Incus
  down, name taken) leaves no spec, key or instance.
- **If the daemon dies between storing the spec and the `up`,** the environment is an
  ordinary stored one with `launched_from`: `up` works, so does delete.
  `TestCrashedLaunchLeftoverIsUsable` plants that state.
- **Forgetting is a wrapper around destroy runs** (`forgetsWhenDestroyed`), also for a
  destroy resumed after a restart. It forgets only when every machine of the
  environment is `not_created` afterwards, so a failed destroy forgets nothing, and a
  failed first `up` keeps the environment. The operation log is stored apart from the
  spec, so it stays readable; `environment_removed` tells the web UI.
- **A missing `owner` is 1000:1000, never root.** `EnvironmentSpec.UnmarshalJSON`
  seeds the default and remembers that it was absent (`ownerAbsent`), so that a spec
  with synced folders and no owner is still refused. `Owner` and `ProjectPath` stay
  value types so `internal/vagrantcli` compiles; an empty `ProjectPath` means "no
  project folder" and must never be taken for one. Specs written before this load as
  before (`TestSpecWrittenBeforeLaunchesStillLoads`).
- **Matching a machine to a box takes name and type.** Container and VM boxes may share
  a name. The fake engine's `ensureBox` had hard-coded `container` for a box added by
  a first `up`, so a VM machine matched no box; fixed, with tests. The real engine
  does not create a box on a first `up` from a remote name (`images:...`): such a
  machine matches no `Box`. `Machine` has no box version, so two versions of one
  name and type cannot be told apart from a machine.
- **Launching from a remote-named box** goes to the remote image reference (Incus
  reuses its cached image when the fingerprint is the same); the box version is not
  used for those.
- Scenarios `box_launch`, `box_launch_failed` (fake, podman, host), `box_launch_ports`
  (podman, host) and `vm_box_launch` (host). The Starlark builtin is `box_launch`.

---

## Launching uses the image of the box that was clicked (2026-12-16)

Corrects the "Launching from a remote-named box" point of the entry above: a launch
did not go to the remote reference "with Incus reusing its cached image". It resolved
the name again, so it could fetch a newer image than the box shown and failed offline.

- **Fix:** the id of the box is stored beside `launched_from` (`StoredSpec.LaunchedBoxID`,
  set only by a launch, cleared by a PUT). The first create looks the box up by id and
  name among our aliases and creates from that image's full fingerprint. The remote is
  never asked. This also holds for a box that only named an image that was already in
  Incus.
- **Box removed before a repeated `up`** (a failed first start, or a crash between
  storing and starting): `up` fails with an error naming the box and creates nothing.
  Adding the box again gives the same image and the same id, and `up` goes through. An
  ordinary environment (including one that was PUT) still follows its box name.
- **Evidence:** the fake Incus now records `volatile.base_image` like Incus does and can
  repoint or take down a remote (`SetRemoteImage`, `SetRemoteDown`). The new tests fail
  with the lookup put back. `box_launch_image` compares the instance's base image with
  the box id on Podman and host.
- **A race in the forget:** `forgetLaunched` read the record, checked the machines and
  then deleted by name, so a PUT in between lost its spec. The store now has
  `DeleteLaunchedSpec`, which under the store's lock deletes only the launched record
  that was read; PUT, create and delete take the same lock. The refused-launch cleanup
  uses it too. Tests interleave a PUT with both.

## 2026-12-16: the Vagrant-compatible command line (`cmd/incus-provision`, `internal/vagrantcli`)

- **Decisions.**
  - *Own parser, standard library only.* `--[no-]x`, bundled short options, options after
    arguments, `--` passing the rest on and Vagrant-style help are not in `flag`, and cobra
    (only an indirect dependency) would add many packages for this. The one new direct
    dependency is `golang.org/x/term`, which `incus-provisiond ui` needed anyway: its terminal
    check was "is a character device", which `/dev/null` passes (now tested).
  - *`ui` is shared.* The daemon's `ui` command moved to `internal/uicmd` and both programs
    call it; the daemon's tests moved with it.
  - *Machine IDs* are the first 7 hex digits of sha1(environment, machine); any prefix of 3 or
    more works, a name wins over an ID, and an ID uses the daemon's stored spec, so it needs no
    Vagrantfile (and skips triggers and host-side Ansible, which the CLI says).
  - *Environment name* is in `.incus-provision/environment.json` (own `.gitignore`, mode 0700).
    A copied folder is told from a moved one by asking whether the original path still holds a
    record with that name; a copy gets a new environment, a moved folder keeps its own. An
    empty `project_path` (an environment launched from a box) never matches a folder.
  - *Owner* is the owner of the project folder; for a root-owned one (`/mnt/c`) it is the
    `sudo` user, else the user we run as, else root.
  - *Mixing host and guest provisioners.* The daemon's `:provision` with `only` runs what is
    named whatever its `run:` says, so the CLI works out which to run (from the daemon's
    statuses) and names exactly those, one call per run of guest provisioners, with the host
    ones (`ansible`) in between. The `once` state of host ones is a file per machine, tied to
    the machine's creation time.
  - *Without an SSH server* (every `images:` cloud image) `ssh` and `ssh -c` use the API
    terminal. The command is typed into a shell (`bash -c`, so an `exit` in it doesn't end the
    shell that reports the status) between two marks, and the status is read from the end
    mark.
  - *`package --output`* is the name of a box on the daemon: the API gives no file.
- **Found by testing, not by reading.**
  - The terminal script had `exec bash ... 2>/dev/null`: the redirection stays for the whole
    shell, so stderr vanished. Found by running the script in a real bash on a real
    pseudo-terminal (`terminal_test.go`); the fake engine's echo terminal can't show it.
  - `runLines` set `Stdin = nil` and dropped the script of a remote trigger.
  - The states read before a command are stale after `up`: the SSH access and the Ansible
    inventory now read the machine's state again.
- **Tests.** Unit tests, and end-to-end tests of the CLI against the real daemon with the fake
  engine in the same process (`internal/vagrantcli`, about 80 tests, 14 s). The tests that read
  real Vagrantfiles (`real_test.go`) need Ruby and run in podman containers with
  `test/vagrantcli/run.sh`: they passed with Ruby 2.7.8, 3.3.14 and 4.0.10. Scenarios
  `cli_by_id` and `cli_boxes` run on the fake engine and the real Incus without Ruby;
  `cli_vagrantfile` needs Ruby (the podman image has it now).
- **Not tested.** The interactive terminal (a person typing in `ssh`) and window resizing;
  `ssh` to a machine with a real SSH server (a fake `ssh` program was used); Ansible on the
  host with a real `ansible-playbook`; Windows, macOS.

## 2026-12-16: the command line on a real Incus (podman), and what that found

- **`reload`, `provision` and `resume` stopped with an error on a machine that isn't created**
  (a Vagrantfile with an `autostart: false` machine, the usual case). Vagrant names it ("VM not
  created. Moving on...") and goes on, as `halt`, `suspend` and `destroy` here already did. Found
  by the scenario `cli_realistic`, not by the in-process tests, which had pinned the wrong
  behaviour. Now `TestCommandsGoOnPastAMachineThatDoesNotExist`; with the old code it fails.
- **`sudo` did not work in any machine of the podman test environment** ("effective uid is not 0 ...
  nosuid"). Not a product problem: podman mounts a volume `nosuid,nodev`, Incus's storage was on
  one, and every machine's root file system is under it, and sudo is setuid. An ordinary Incus has
  no `nosuid` there, and Vagrantfiles rely on `privileged: false` plus sudo. `test/incus/run.sh`
  now mounts the volume with `suid`; `cli_realistic` runs sudo in a `privileged: false`
  provisioner unless the storage is `nosuid` (the host target may be). Seen with `findmnt -T
  /var/lib/incus`.
- **The test image was not rebuilt when its Containerfile changed**, only when the package did, so
  adding Ruby and then `ansible-core` had no effect on a run that reused the image. The key is now
  the package and the Containerfile (`TestBootScriptImageKeyAndMounts`, with a recording podman).
- **Harness bugs in the first version of `cli_start`/`cli_wait`/`cli_signal`**, found only by
  running them:
  - a Starlark string formatted with `fmt.Sprint` is its quoted form (a literal `\n`, quotes), so a
    temp folder path and a status read back from a file were wrong, and failure messages showed
    `\n`; use `starlark.AsString`;
  - a command started with `&` from a non-interactive shell has SIGINT ignored, and a program
    can't enable it again if it is a shell script, so Ctrl-C did nothing; start it with `setsid -f`
    and `set -m` (a Go program can re-enable it, a bash fake can't, which is why the test's stand-in
    is bash);
  - `script(1)` waits for its stdin to end, so a `sleep 600` that keeps the pipe open kept the
    command alive after it had ended;
  - a variable set in one shell is not in a script run by another (`export d`).
  The unit tests are in `internal/e2e/cli_builtins_test.go`.
- **Learnt about the CLI against real services:** with a real sshd `ssh -c` returns the remote
  status, `ssh -F` with our `ssh-config` output works, the key file is 0600, and no host-key warning
  appears; the machines' API terminal runs as the SSH user, not root.

## 2026-12-16: Ruby without an installed Ruby

Question: can the CLI read a Vagrantfile with a Ruby of its own, in pure Go?

- **Goby** can't. It was archived in 2023, and at least 17 of our 33 example
  Vagrantfiles don't parse.
- **Full Ruby** (`ruby.wasm`, translated to Go with `wasm2go`) became 425 MB of Go
  source. Compiling just one of its packages passed 10.7 GB of memory and was stopped,
  twice, on a 12.9 GB machine. It never ran, so nothing is known about its speed.
- **mruby 4.1.1** works. There is no official WebAssembly binary, so we built one with
  Debian's clang and wasi-libc: 1.4 MB, 20 MB of Go source, 6 s to translate and 10 s
  to compile (1.5 GB of memory). The complete test program is 7.9 MB, where an empty Go
  program is 1.2 MB, and it starts in about 1 ms.

mruby parses all examples except the one that is wrong on purpose. `loader.rb` parses,
and runs until it sets up its output (`IO#binmode` is missing). No example has been
evaluated from start to end yet.

Missing in mruby: `require`, `require_relative`, YAML, JSON, `Dir.glob`, `__dir__`,
string encodings and gems. Running commands (backticks, `system`) doesn't work under
WASI. Most of this can come from Go; gems can't. Debian's mruby 3.3 also lacks `ENV` and
`Regexp`; 4.1 has both, so don't judge by the packaged version.

## 2026-12-16: graphical screens, the trial

Both halves work in pure Go, in `build/screen-trial/` (not in Git).

- **Client** (Go to WebAssembly, 1.12 MB gzipped): showed a real VM's login screen in a
  browser. Typing into the real VM worked from the native client only. Against our own
  SPICE server, the browser could type, click and resize. A changed full 1080p frame
  takes 20-30 ms; a key shows up after about 4 ms. Run it in a Web Worker: the page then
  stays responsive.
- **Compositor**: foot, GTK 3, GTK 4, Qt 6, Firefox and Chromium draw and take input. It
  adds 1.36 MB to the agent. An open, idle Firefox costs 0% CPU; scrolling at 1080p
  costs 45% of a core. No OpenGL, X11 applications or drag and drop.
- Japanese text reached foot, Firefox and Chromium (with `--enable-wayland-ime`) through
  text-input-v3, injected by a test tool, not typed in a browser.
- The compositor parses input from untrusted programs, so it must not run in the root
  agent process.
- The test VM was lost halfway because its distribution was replaced. `TODO.md` lists
  what has not been shown on a real VM.

## 2026-12-16: graphical screens, daemon part

Things that were not obvious, with the evidence.

- **Incus's "console in use" has no code.** Incus (`cmd/incusd/instance_console.go`) answers a
  second console with a plain error, "This console is already connected. Force is required
  to take it over.", which a client sees as a 500, and it does so for a text console too.
  Other refusals are 400s with plain text ("VGA console is only supported by virtual
  machines", "Instance is not running", "SPICE is not supported by the host"). The engine
  matches the message (`incus.IsConsoleInUse`) and maps it to `409` with the code
  `screen_in_use`; the others to `screen_unavailable`. If a later Incus words it
  differently, the test `TestConsoleRefusalsFromIncusAreExplained` is where to add the new
  text.
- **A VM's first start restarts it, and that ends a console.** The fake's first-boot restart
  (which models cloud images) made the console tests flaky until they turned it off; the
  restart ends the Incus operation, as a real one does. `TestVGAConsoleDoesNotSurviveTheFirstBootRestart`
  keeps it in view.
- **A WebSocket close reason is lost if the context is cancelled first.** coder/websocket drops
  the connection at once when the context of a pending Read or Write is cancelled, with no
  close frame. The first version of `screensession` cancelled its context when the session
  ended and the viewer saw a bare EOF (the REST test for "machine stops" failed with
  `failed to read frame header: EOF`). The close frame is now sent before anything is
  cancelled. `Close` also waits up to 5 s for the peer's close frame, so the adapter bounds it.
- **A copy blocked in `Write` is not woken by closing the other end of a `net.Pipe`.** The
  fakes' `Channel` ended its two copies by closing its own side only, and a channel whose
  peer wasn't reading stayed open after the session ended. They close `rw` as well.
- **`Run` of the SPICE client lives as long as its context.** The harness first passed it a
  context with the connection timeout, cancelled when the builtin returned, which closed the
  client at once ("the screen ended before a picture came: nil").
- **The wasm file is served gzipped from a cache**, not precompressed: the UI is embedded and
  does not change while the daemon runs, so each file is compressed once on first request
  (about a quarter of its size), with an ETag of the uncompressed content and `Vary:
  Accept-Encoding`.
- The ticket is not consumed on use (a SPICE client opens four channels, and reconnects), so
  the web listener only checks that an Origin and a ticket are present and the handler does
  the constant-time comparison. A test (`TestScreenSecretsAreNotInTheLog`, in `webui` and
  `rest/provision`) fails if the ticket, a session token or a query string reaches the log.

## 2026-12-16: graphical screens, guest part (desktop process, SPICE server, fonts)

- **The desktop does not use `/run/user/UID`.** logind may mount a tmpfs over it at any time
  (lingering users, `user@UID.service` stopping), taking the sockets with it. The desktop has its own
  `/run/incus-provision-desktop/UID` (0700, owned by the user). `TestPodmanSystemdDesktop` runs it
  with logind, `loginctl enable-linger` and stops `user@UID.service`: the desktop does not notice.
- **Survival works like jobs.** The desktop is a detached process (setsid, state file with pid and start
  time) and the unit has `KillMode=process`, so `systemctl restart/stop` of the agent and an upgrade
  leave it alone. Verified in podman (same pids before and after; foot too).
- **A crash must end the whole session.** A killed desktop left its private `dbus-daemon` (and any
  program that did not notice) running. That is also how it was found: the leaked daemons inherited
  the test runner's `flock` descriptor and blocked every other job for minutes. Two fixes, two tests:
  the watcher kills the session (`killSession`, by session id from /proc) when it finds the desktop
  gone, and the desktop process marks every inherited descriptor close-on-exec at start
  (`TestCrashedDesktopLeavesNothingBehind`, `TestProgramsDoNotInheritDescriptors`).
- **A container whose PID 1 is `sleep` keeps zombies**, and `pgrep` finds them: "foot outlived its
  desktop" was a zombie. The desktop podman test uses `--init`.
- **SPICE acks count messages, not bytes.** The display channel now also pings every 256 KiB and stops
  writing when 2 MiB are unanswered (`TestFlowStopsWithoutPongs`: a viewer that acks but never answers pings
  got 82 MB in 0.6 s without it, 7 MB limit with it). A SPICE client has to answer pings; ours does.
- **Clipboard text is not sent until somebody pastes.** The viewer's grab only registers an offer in the
  compositor; the text is requested from the viewer when a program asks for it (limit 1 MiB, 3 s). That
  needs agent messages of 1 MiB + header, more than `spice.MaxAgentMessage`: the server uses its own limit.
  An offer belongs to the viewer that made it and goes with it when it is replaced.
- **GTK 4 and Qt 6 text fields work with the private IME messages.** GTK reports a cursor rectangle of width
  0 for the caret. Qt enables text input as soon as the window has focus, but only reports a rectangle
  once a line edit has focus (the first widget of its example is a combo box): click in the field first.
- **Fonts.** Title bars and the empty-desktop notice use, per character, the guest's fonts (parsed lazily
  with `x/image/font/opentype`, no cgo), then the embedded Shinonome 16 dot font (public domain, JIS X 0208:
  6879 wide glyphs + 159 narrow ones, 136 KB compressed in the binary, generated by
  `compositor/fontdata/gen.go`), then `?`. The agent grew from 7.83 MB to 10.13 MB with the whole desktop;
  the font is 0.13 MB of that.
- **Do not call `t.Fatalf` inside `Compositor.Do`**: it runs on the compositor goroutine, `Goexit` skips the
  `close(done)` and the test hangs for the full timeout.

## 2026-12-16: desktop control socket, old agents, windows and pictures

- **The agent is root, the control socket is in the user's directory.** The user can replace
  `ctl.sock` by a link to any socket, and root would send its request (a launch, a quit) to it.
  `desktop.CtlDo` now reads `SO_PEERCRED` right after connecting and writes nothing unless the
  listener has the recorded uid and pid of the desktop process (the desktop is the listener, and
  it is the process the agent started). Test: a foreign listener and a link to it count the bytes
  they receive; they stay at zero.
- **An agent that predates the desktop is tested with a real one.** `guest/desktop_routes_off.go`
  (build tag `nodesktop`) leaves the desktop routes out; `TestPodmanDesktopOldAgent` installs that
  binary in a container and checks `ErrAgentTooOld` from every desktop call, then that the upgrade fixes it.
- **A window's picture is drawn again, not cut from the screen.** A covered window has no pixels on
  the screen, so `CaptureWindow` swaps `c.fb` for a scratch buffer of the desktop's size and draws only
  that window (frame, subsurfaces) and its own popups (popups whose root is the window), over the
  background colour. Other windows, and dialogs of the window, are not in it. The picture is cropped to
  the desktop and may be larger than the window where popups stick out; `x`,`y` say where it is.
- **Unknown window is 409 `no_window`, not 404**: the host takes every 404 of a desktop endpoint for an old agent.
  Same for `no_desktop`.
- **The host decodes what the guest sends as a picture**: the header's size is compared with the answer
  and the request before any pixel is decoded (a header that claims 100000x100000 would be 40 GB), then
  the PNG is re-encoded as 8-bit opaque RGBA, which drops text chunks and other odd formats.
- A GTK 4 demo window left open in `TestPodmanDesktop` covered the field of the later Qt text-input
  step; the test closes it.

## 2026-12-16: MCP step 1 (terminals), daemon side

- **The MCP server is stateless on purpose.** The 2026-07-28 spec has no protocol sessions; the Go
  SDK (v1.9.1, the newest; its licence file is MIT moving to Apache-2.0, see NOTICE) serves each POST
  with a throw-away session in `Stateless` mode, which also works for 2025-11-25 and older clients.
  So the daemon owns the terminals and hands out handles, and the stdio program
  (`incus-provision mcp`) is only a bridge that posts each line to `/mcp` on the Unix socket: it
  finds a restarted daemon again by itself. Two SDK facts that cost time: `PropagateRequestCancellation`
  covers only the new protocol, so `register` also watches the HTTP request's own context (the
  test `TestLongWaitsAreConcurrentAndCancellable` hangs without it, `httptest.Server.Close` waits
  for the call); and a stateless old-protocol call has no `initialize` info, so the audit line's
  `client` falls back to the User-Agent there.
- **The caller is never the web login.** Owner is `uid:N` on the socket (SO_PEERCRED through
  `http.Server.ConnContext`) and `token:ID` over HTTP. `/mcp` on the web listener is routed before the
  API prefix, shares the Host/Origin checks, answers 404 until a token exists, and accepts only a
  bearer token (a session token, a cookie or basic auth give 401). An unknown handle and somebody
  else's give the same text, so handles can't be probed. Tokens: `ipm_` + 16 hex id + 43 base64url
  secret; only the SHA-256 is stored; revoking calls `Manager.CloseOwner`.
- **Terminals need their own emulator.** A model must read a screen, not escape sequences, and vt10x
  has no wide characters while charmbracelet/x/vt was young and heavy: `internal/termsession/vt` is
  ~1500 lines on `go-runewidth`, fuzzed with a replay property (a snapshot repaints to the same
  screen). `top` does not use the alternate screen (procps-ng leaves its picture and scrolls on exit);
  `less` does; the podman scenario checks both. A wait's pattern only sees output after `from`, and
  one read returns everything up to the end, so a "wait for the prompt" after a read that already
  held it times out: scenarios use `run()` (send, then wait for the prompt in the same read).
- **Shutdown tells the watchers.** `Manager.Shutdown` ends the sessions, then waits (bounded) until
  the watchers have written the reason, because `d.cancel()` right after dropped the `ended`
  message. The watch socket sends `ended` (reason) and `exit` (status) both.
- **Fakes are not in the shipped daemon.** `enginetest` and `screentest` came in through
  `internal/daemon`; they are now behind the `fakeengine` tag (`internal/daemon/fakeengine` registers
  them, `bin/incus-provisiond-fake` is what `make e2e-fake` runs). `TestShippedDaemonHasNoFakes` and
  `scripts/check-release.sh` (run by `make release`) look at `go list -deps` and at the binary.
- **A screen opened while its login ends must not live.** `POST /screens` checks the login again
  after the engine returns and closes the session (401), test `TestScreenOpenedDuringLogoutDoesNotSurvive`.
- **Terminal variables, one path.** The engine's `Terminal` gives the shell the guest agent's own
  `DesktopStatus.Env` (the launcher and the ssh profile script use the same list), so web and MCP
  terminals agree. `XDG_RUNTIME_DIR` is not in it: Incus's exec runs no PAM, so the shell is started
  through a small `sh` that sets it only if unset, to `/run/user/UID` when that exists (systemctl
  --user, PipeWire), else the desktop's own directory. The fake guest's `Enabled`, `Missing` and
  install-deps behave like the agent's so the REST and engine tests mean something.

## 2026-12-16: graphical screens, the viewer (Go/WebAssembly client, ScreenView) against a real QEMU

- **The trial's agent capability numbers were wrong** (MonitorsConfigPosition 11, FileXfer 12). The BSD
  `vd_agent.h` has them at 12 and 13; checked, fixed in `spice/constants.go`. Debian's `spice-vdagentd` 0.22.1
  announces `0x38de7`: MouseState, MonitorsConfig, Reply, ClipboardByDemand, ClipboardSelection, Sparse,
  GuestLineEndLF, MaxClipboard, AudioVolumeSync and bits 15 to 17 (graphics device info, no release on regrab,
  grab serial). Not the plain Clipboard bit (3) and not MonitorsConfigPosition. We never announce Selection,
  so no 4-byte selection prefix is used, and the position flag of a resize is sent only to an agent that
  announced it.
- **Real QEMU (Debian trixie, virtio-vga, SPICE with no ticket) sends only `DRAW_COPY` with `LZ_RGB` images** for a text
  console and for Xorg with an xterm: no fill, no GLZ, no streams, nothing the client refuses
  (`unsupportedDraw` 0). So the other draw operations are implemented from the protocol headers and tested
  only against the scripted server; no real source of them exists until a QXL guest driver is involved.
- **spice-vdagent on a plain Xorg only prepares a resize.** It adds a mode of the asked size to the output and
  marks it preferred, and leaves switching to the desktop's display settings; `xrandr` by hand does switch.
  The test guest has a small `modewatch.sh` standing in for that. The mode appearing with exactly the asked
  size shows the client's monitors config (height before width) is right. `spice-vdagentd` outside a login
  session needs `-X` (no console-kit/logind integration), or it refuses the agent.
- **A server's SPICE notify is not always why a session ended.** QEMU sends "keyboard channel is insecure"
  right after connecting. The client keeps a notify's text as the close reason only when the server then
  says it is disconnecting (the compositor's "Another viewer took over this desktop."), and waits up to
  250 ms for that on the other channels before it settles on the transport's reason, since the daemon may
  close another channel first. The daemon's own reasons come as WebSocket close 1000/1001/1003/1008 with
  text: all shown as a clean end; other codes are a lost connection.
- **A 1 MiB clipboard message is 1 MiB + 8 bytes**, more than the old `MaxAgentMessage` (1 MiB): a guest
  copying the largest text ended the whole session as a protocol error. The limit is now
  `MaxClipboardText + 64` (`TestClipboardLimits` fails without it).
- **Playwright's `keyboard.type` does not press Shift**: the guest saw physical keys, so `$` came out as `4`.
  Tests that type capitals or symbols press `Shift+Digit4` and so on (`Guest.type` in the QEMU spec).
- **The serial log is the way to see what a guest received**: markers from a tiny guest (`LINE:`, `CLIP:`)
  beat reading pixels. Count lines as "complete lines so far" or the first new line is skipped.
- Build: the wasm is 4.2 MB (1.16 MB gzipped, limit 1.3 MB). `og` (the product's bundler) builds the module
  worker and the wasm as assets (checked on a scratch copy with an entry that imports the screen); the page
  loads the wasm only when a screen is opened (tested).

## 2026-12-16: programs started from any shell reach the desktop (guest part)

- **An absolute `WAYLAND_DISPLAY` works** in foot, GTK 3, GTK 4, Qt 6 and Firefox ESR, with an
  `XDG_RUNTIME_DIR` that is not the desktop's (`TestPodmanDesktopToolkits`, Debian trixie). Chromium
  needs `XDG_SESSION_TYPE=wayland` as well: without it it picks X11 ("Missing X server or $DISPLAY") even with
  `--ozone-platform-hint=auto` and the display set. With it (or `--ozone-platform=wayland`) it opens a window.
  So the shared list (`desktop.ShellEnv`) has it; programs started by the desktop and by shells get the same list.
- **"Enabled"** is `StateDir/desktop/enabled.json`: written by a start, removed by a stop. Only the agent's
  watcher starts a desktop that is enabled and not running (boot, crash), within 5 tries in 10 minutes
  (waits 0, 2, 10, 30, 60 s); then it says that it gave up and why. A restart that worked leaves a note
  (`restarted.json`) so that the crash is not lost.
- **Bug found while doing this**: `finish` killed the session of a desktop's pid even when the machine had
  restarted since (a stale `state.json` of the old boot), and the pid could be any process then. It now
  forgets state of another boot without killing or reporting, and does not kill when the pid has another
  start time. `TestRestartedMachineBringsTheDesktopBackAndKillsNoStranger` fails without it.
- **Login shells**: `/etc/profile.d/incus-provision-desktop.sh` (and `/etc/fish/conf.d/...fish` if `/etc/fish`
  exists), marked by a line that says we wrote it; never written over a file without the mark, never removed
  without it. It overrides `DBUS_SESSION_BUS_ADDRESS` (pam_systemd sets the user's own bus) so that a shell and
  the launcher share one session, and never `XDG_RUNTIME_DIR`: `systemctl --user` keeps working
  (checked over ssh on the systemd image). zsh on Debian reads no profile.d and its /etc/zsh files are
  conffiles: not handled; the web terminal passes the variables itself.
- A shell test needs a real login shell: `ssh host` with the script on standard input (a command given to ssh
  runs without reading /etc/profile), and the motd comes first, so the test prints a marker.
- D-Bus install: apt (`dbus-daemon`, then `dbus`), dnf, yum, apk, pacman, zypper; tried for real on Debian,
  Ubuntu, Fedora and Alpine containers, and a failing apk (no repository) returns the package manager's output.

## 2026-12-16: Vagrantfiles without an installed Ruby (mruby in the CLI)

The CLI now reads Vagrantfiles with an mruby 4.1.1 that is built into it, and uses the computer's
Ruby only when the Vagrantfile needs more. Code: `internal/mruby` (the engine; knows nothing of
Vagrantfiles), `internal/vagrantfile` (`prelude.rb`, `rblib/`, `hostops.go`, `builtin.go`). User
text: `docs/cli.md`, "Which Ruby". Rebuild with `scripts/ruby/build-wasm.sh` and
`scripts/ruby/gen-go.sh`; `scripts/ruby/check.sh` proves the committed Go matches the wasm.

**What was decided, and why**
- mruby is built to WebAssembly (Debian's clang and wasi-libc in podman, pinned), translated to Go
  with wasm2go (`-pure -step-budget`), and committed: a checkout builds with Go alone. The Go is 27 MB
  in a module of its own (`internal/mruby/wasm`, `replace` in go.mod), so `go vet`, `gofmt` and `go
  list ./...` skip it. Under `-race` it costs 133 s and 6.9 GB to build, so `engine_race.go` leaves the
  engine out and the tests that need it skip; `make test-builtin` (and a CI job) run them without
  `-race` and fail instead of skipping (`INCUS_PROVISION_REQUIRE_BUILTIN=1`).
- One host call (`host.call(op, bytes) -> bytes`); Go does require/library lookup, YAML (Psych 4 rules,
  `yaml.v3` underneath, own emitter), JSON (own parser), glob, stat, commands, hostname, time zones.
- The fallback: what mruby lacks is *named* (corelist of CRuby 2.7/3.4/4.0: methods, constants,
  libraries) and noted; unparseable syntax, an unknown library and a RegexpError are weak signals. The
  computer's Ruby is used only if no command ran, no file was written and no input was read, and the
  output held back is dropped, so nothing prints twice. Otherwise the error says what is missing and
  how to use the computer's Ruby. A plain mistake gives the same error as Ruby, with no fallback.
- Ruby code is written from Ruby's and Vagrant's public documentation; no Vagrant source was opened.

**Findings (evidence in the tests named)**
- `printf("%.Nf")`: CRuby rounds the decimal expansion to 15 significant digits first, then ties to
  even; mruby's C printf rounds the exact binary value. Validated on 70 000 values; `floatfmt.rb`.
  `Float#to_s` needs no work: mruby also switches to the exponent form at 1e15, as CRuby does.
- `$~` and `$1` are frame-local in mruby: `case`/`when` on a Regexp and `grep` blocks don't set them
  for the caller, and `/(?<n>..)/ =~ s` doesn't make locals. Not fixable in Ruby code, so a source scan
  (`Host.check_source`) sends such files to the fallback; `ex_regex_case` (`builtin-missing`).
- WASI has its own errno numbers and strerror text: `Errno::X.new` said "unknown error" until the
  Linux table was put in the prelude (`ERRNO_TABLE`); file errors read "No such file or directory @
  rb_sysopen - path" as Ruby's.
- Go-side operations must resolve relative paths against the Ruby program's working directory, not the
  CLI's (`Dir.chdir` tells Go with `setcwd`); a command's stderr must not go to the Vagrantfile's
  stdout.
- mruby's backtrace line is "file:line:in name" with no quotes: the loader's frame pattern wanted
  quotes and dropped every frame inside a method, so an error in a method was reported at the call
  site. `msg_raise_in_method` and `TestBuiltinEndlessRecursion` fail without the fix. mruby also puts a
  call on the line of its last argument; `patch-mruby.rb` moves it to the line of the method name (a
  heredoc argument made it wrong by two lines).
- On wasm mruby caps a string at 1 MiB and an array at 131 072 elements (`MRB_STR_LENGTH_MAX`,
  `MRB_ARY_LENGTH_MAX`: the defaults are unlimited only on `__linux__`). Both are 0 now; the 512 MiB
  memory limit is the cap (`TestBuiltinBigFile`, `TestBuiltinMemoryLimit`).
- mruby's GC clears the message of its pre-allocated SystemStackError, so it said just
  "SystemStackError"; the prelude restores "stack level too deep".
- `mrb_format`: after `%Y` every later `%s` is inspected (`"Integer"` in quotes); build the rest by
  hand (`patch-mruby.rb`, 5).
- `system("server &")` waited for the server: the shell exits but the server keeps the pipe. `WaitDelay`
  of 500 ms on `system` (`TestBuiltinBackgroundProcess`).
- Go's `encoding/json` can't read what Ruby's json reads: comments, `\q` as `q`, a lone low surrogate;
  and it turns bytes that are not UTF-8 into U+FFFD without a word. `json.go` is a parser of its own.
  Ruby 4.0's json differs again (stricter escapes, float format), so `json.rb` is for Ruby < 4.0.
- `Time` was rewritten in Ruby (nanoseconds in an Integer, zones from Go with the zone database built
  in): mruby's `Time` keeps microseconds, truncated `Time.utc(…, 9.5)`, and its `strftime` returned ""
  for several directives. A Float with sub-nanosecond digits can't be shown exactly: `inspect`,
  `subsec` and `to_r` fall back.
- `String#inspect` of U+007F is `\u007F` in a UTF-8 string and `\x7F` in a binary one.
- Wording of errors: CRuby 3.4 quotes methods ('foo'), says "for main" (3.3: "main:Object"); goldens
  of the `msg_*` cases are from 3.4 and compared with the computer's Ruby only when it is 3.4. mruby's
  own messages were changed in `patch-mruby.rb` (FrozenError shows the object, "no implicit conversion
  of X into Y", "key not found", "expected 1..2", "missing keyword: :a", "String can't be coerced into
  Integer", comparison errors). Two exceptions remain in words only (`Time < 1`, `[3, nil].max`).
- Cases that differ between Ruby versions are marked, not forced to agree: `# ruby>=3.0` and `# ruby<4.0`
  in `testdata/core/*.rb`, `ruby-min` in a corpus case. Hash#inspect changed in 3.4: the examples print
  hashes with their own `show`.

**Numbers (this machine, 12.9 GB)**
- `mruby.wasm` 2 004 121 bytes; generated Go 26 964 KiB (3 packages + data).
- CLI: 18.4 MB with the engine, 9.4 MB without (+9.0 MB). A Vagrantfile of four lines: 25 ms with the
  built-in Ruby, 54 ms with Ruby 3.4 in a container (the same binary, `INCUS_PROVISION_RUBY=host`).
  The built-in run needs about 19 MB of memory.
- `go build` of the engine package: 16 s, 1.25 GB; `go vet`: 19 s, 1.5 GB; `go test` of
  `internal/mruby`: 20 s, 2.4 GB. The rebuild of the wasm and of the Go takes 110 s, peak 0.9 GB.

**Left open** (also in TODO.md): `Psych::SyntaxError` lacks "while parsing …" and the column; `Hash`
changes during iteration don't raise; `pp` of a value that needs more than one line uses the computer's
Ruby. (Implicit `Exception#cause` was listed here and is done: see the next entry.)

**Correction (same day, see the entry below)**: this entry said the builtin matched Ruby on everything
that both have. It did not: `case/in` gave wrong answers, and mruby's `Module#refine`, `using` and other
methods that Ruby has were `NoMethodError` with no second chance.

## 2026-12-16: The built-in Ruby gave wrong answers for pattern matching, and what else was found

A realistic Vagrantfile and 200 000 lines of inline script matched Ruby 3.4, but `case/in` did not:
`case h; in { r: String => x }` raised NoMatchingPatternError, the subject was overwritten after a failed
clause, a value without `deconstruct` raised NoMethodError instead of not matching, and a binding made
by `x => {n: {m:}}` read wrong afterwards. A wrong result without an error is the worst case for the
built-in Ruby, so the cause was settled first.

**Where it came from.** mruby 4.1.1 compiled natively with gcc, no patch of ours, in a container, fails
the first example the same way; our patches, the compiler flags and wasm2go are not involved (the same
patched compiler gives the same output natively and in wasm). The cause is mruby's own `codegen.c`:
`codegen_pattern_1` reuses registers that still hold the subject, ignores the depth of an upvar, quietly
does nothing for pattern kinds it doesn't handle (`^(expr)`, `^@iv`) and its `known_array_len` is wrong.

**What was done**
- The pattern code of `codegen.c` is replaced (`patch-mruby.rb`, 7; the new code is `c/patmatch.inc.c`).
  It generates control flow and bindings, and calls private Kernel helpers `__pm_*` of the gem
  `c/gem/mruby-patmatch` through `OP_SSEND`; the helpers keep the reason of a failure in `$__pm_why` for
  the messages of Ruby 3.4 ("[1, 2]: [1, 2] length mismatch (given 2, expected 1)",
  `NoMatchingPatternKeyError` with key and matchee). `deconstruct` is called once per `case`;
  `deconstruct_keys` gets nil with a rest or `{}`; hash patterns test all keys first without a rest, and
  dup/key?/delete in turn with one, as CRuby does (found with a Hash subclass that logs its calls);
  Struct and Data deconstruct.
- A peephole of the compiler moved a loaded value out of the register that a later instruction read;
  every move in the pattern code that must stay is emitted with the no-peephole flag.
- Evidence: `generated` programs (`test/vagrantfile/gen_patterns.py`, 400 to 500 patterns each, flat and
  inside a block) give the same output as Ruby 3.4 and are in `testdata/core/pattern_gen_*.rb`; and
  hand-written `pattern_values|arrays|hashes|contexts|errors.rb`.
- Other mruby bugs found by the same kind of comparison, all fixed in `patch-mruby.rb` (8 to 17) or in the
  prelude: `super` without arguments lost the named keywords of its method (the dictionary was built in
  the wrong register in the first try; found when a test gave "no implicit conversion of Array into Hash");
  `$!` wasn't set or restored and `Exception#cause` wasn't implicit; `a, b = obj` and block parameters did
  not call `to_ary`; `defined?(nil)`, `defined?(a && b)` and `defined?(::A)` gave wrong words, and
  `defined?(String.new)` now is a compiler error (a reason for the computer's Ruby); `f(**{})` and `f(**nil)`
  raised; `nil&.x ||= 5` as a value wasn't nil; `Hash#inspect` of `:"a b"`; `Struct#to_h` and `Hash#to_h`
  with a block, `Array#pop(n)`, `min_by(n)`, a Range with Integer and Float ends, `Regexp#inspect` and
  `to_s` with `/`, `SystemCallError.new(2)`, `clone(freeze: false)`.
- `Proc#parameters` of mruby has no names or required marks for keywords, so `arity` and `parameters` of
  anything with keywords say "needs more than the built-in" instead of a wrong list.
- Not fixed, left as loud generator errors of the compiler (so: the computer's Ruby): flip-flop, `BEGIN`,
  `alias $a $b`, `A::B ||= v`, `//` match of `$_`. A flip-flop done with hidden state would be a wrong
  answer on some paths; an error is better.

**The missing-feature table** (`corelist.txt`, made by `scripts/ruby/corelist.sh` from Ruby 2.7, 3.4 and
4.0 in podman: 13 648 lines). It lists the public, private and protected methods and the constants of
Ruby's core classes (Module, Kernel, Object, String, Array, Hash, Integer, Float, Range, Proc, Method,
Comparable, Enumerable, Enumerator, Struct, Time, File, Dir, Process, ObjectSpace, GC, Data, Ractor,
Refinement, TracePoint, Thread's classes...), the methods of `main` (`using`, `include`) and nested
constants. `method_missing` and `const_missing` on a core class whose Ruby has the name now note a missing
feature (`TestMissingRubyFeatureIsAReasonForAnotherRuby`), and so do `respond_to?`, `method`,
`method_defined?` (and its three variants), `instance_method` and `const_defined?` when the answer would be
no where Ruby says yes; a typo still gives the plain NoMethodError (no fallback). The prelude's own calls
use `__native_respond_to?`.

**IPAddr** (`rblib/ipaddr.rb`) was written from the documentation, not from Ruby's source, and compared
with 3.4 and 4.0 by tests (`ipaddr.rb`, `ipaddr_messages.rb`); older Rubies differ in the zone, in
`::ffff:127.0.0.1` and in the mask of `ipv4_mapped`, so those files are `# ruby>=3.4`.

**The syntax differential test** (`test/vagrantfile/syntax`): 1 349 small programs in ten groups
(`ensure/retry/redo`, multiple assignment, op-assign, `&.` and rescue modifiers, arguments, strings, ranges,
classes, alias/undef, collections), each put in six places (statement, method, block, argument with live
temporaries, string interpolation, lambda), 6 626 lines that Ruby 3.4 accepts. The first run had 69 snippets
that differed; at the end 26 differ, and every one of them is one of: a reason for the computer's Ruby
(listed in `known_differences.txt`), a TypeError that is loud (`coerce`, `to_str`), `ErrorHighlight` in
`ancestors`, `String#crypt`. The rest, 6 470 lines, are in `testdata/core/syntax_*.rb` with goldens from
Ruby 3.4 (seven snippets of `collections` are left out because 3.4 and 4.0 differ).

**Wrong paths taken**: a `sed` that renamed `respond_to?` in the prelude also changed `loader.rb`, which runs
under the computer's Ruby too (it had to be put back; goldens were remade); a first `arity` from
`parameters` was wrong for keywords; the first zsuper patch used the register of the arguments array and was
believed correct without a test.

**Not tested**: Ruby code that is only in Vagrantfiles of people who haven't sent us theirs; the effect of
the 17 compiler patches on a program that uses a feature outside the six places above; pattern matching with
a `Ractor` or `ObjectSpace`; the Windows build (no Windows here).

**Numbers**: `mruby.wasm` 2 062 920 bytes (was 2 004 121); generated Go 27 372 KiB (was 26 964).

## 2026-12-16: MCP hardening and step 3 (screens), daemon side

**Three fixes to step 1 first**
- *Revocation raced with `terminal_open`*: a revoke that came between the check of the token and the
  registering of the session left a terminal that nobody could end. The check is now made again after the
  session is registered (`termsession.Options.OwnerValid`, and the same in `mcpscreen`), and the periodic
  sweep asks the same question of every owner, so a token that merely *expires* ends its sessions too
  (within the sweep, capped at 2 s). Tests `TestARevokeDuringOpenLeavesNoSession` and
  `TestAnOwnerWhoseTokenExpiresLosesItsSessions` fail without the second check.
- *A damaged `mcp-tokens.json` stopped the daemon.* It must never: provisioning matters more than MCP.
  `mcpauth.Open` now returns a store that serves no token and refuses to create one (naming the file),
  the daemon logs an error with the path and goes on, and the file is never rewritten
  (`TestDamagedTokenFileDoesNotStopTheDaemon`).
- *Guest text outside a fence*: `terminal_read` printed `matched:`; the screen title, an ended terminal's
  reason, engine error messages and the "tool failed unexpectedly" text could all hold guest text. All are
  inside a fence now and `TestNoGuestTextOutsideAFence` feeds hostile text to each path.

**Screens for MCP clients (`internal/mcpscreen`, `internal/mcpserver/screen_tools.go`)**
- The daemon is the SPICE viewer (`internal/screen/client` over an in-memory pipe per channel served by
  `engine.Screen.Channel`), so a screen lives in the daemon like a terminal: owner, limits (4 per
  owner, 30 min idle, ended ones listed 5 min), revocation/expiry, and a list for people
  (`GET /mcp/screens`, `DELETE /mcp/screens/{id}`).
- One screen is used by one party. A person's session and an AI client's exclude each other; only an
  explicit `take_over` takes it, on either side, and the loser is told why in words. A desktop that is
  taken over keeps running (nothing is stopped); a console is a single viewer anyway.
- Input is planned and validated completely before the first event is sent, so a refusal never leaves
  half a sequence behind; every key and button is released in a `defer`, so also on error, on
  cancellation and when the screen ends. Tests count the releases.
- Coordinates of a screenshot id are mapped back by the *scale and origin that were recorded when that
  picture was made*, not by the screen's size now. A region needs the edge-based mapping
  (`RegionToScreen`): mapping its corner pixels as points shifts the far edge by a pixel.
- "Which frame": every viewer event bumps a frame counter; after input the call waits for `settle_ms`
  without a change (cap `wait_s`) and says whether the screen settled. A clock on the desktop never
  settles, and the reply says so instead of pretending.
- A VM console has a keyboard and nothing else: a character that its keymap can't make is refused by
  name (`actions[2].text`, `U+00E9`) before anything is typed. On a desktop the text is committed as
  text when the guest announces the capability.
- `screen_window_resize` waits for the program to draw at the new size and reports the real one. The
  compositor's answer is the truth: foot snaps to cells, a fixed dialog refuses, a window is moved
  inwards. Fakes: `screentest.Display.Arrange` uses the real compositor with `wltest` windows that answer
  configures (`Follow`) and may snap or announce limits, so the fakes behave like the real thing.

**Scrollbars (`internal/scrollbars`)**
- A pure function image -> candidates with a confidence. It finds thumbs as the same colour run in a few
  neighbouring columns (3 to 28 px wide; wider is a background), then a track of another colour that
  touches the thumb's ends, bounded on both sides, and made only of those two colours. A thumb with no
  track of its own colour (overlay scrollbars) is found from the thumb alone, at most 0.55.
  Lookalikes (sliders, progress bars, selected rows, separators, text cursors, tab strips) are in
  `synthetic_test.go`; none reaches 0.6.
- Real pictures (`testdata/real`, taken by `capture_test.go` with `-tags capture`, which runs the programs
  in a podman container with the agent and uses `mcpscreen`): what failed on them, and was fixed, was
  not what the synthetic pictures predicted. Qt's gradient tracks and arrow buttons made a flush thumb
  look like a progress bar (penalty now only without arrows; arrow detection tolerates a gradient
  and thumb-coloured buttons). GTK 4's 4 px sliders and progress bars gave thumb-only candidates at
  0.45 (a 3 px overlay thumb is 0.45 as well: they cannot be told apart, so none is shown as more
  than "possible"). `GTK_OVERLAY_SCROLLING=0` works for GTK 3 and not GTK 4. GTK 3 and 4 draw no bar
  until the pointer has moved, so the `-wheel` picture is the first with one. Expectations are in
  `real_test.go` (thumb within 4 px, minimum confidence, nothing else at or above 0.6).
  Not captured: Chromium inner panes (a scrollable `div`), horizontal bars of real programs, Qt
  overlay mode, other themes.
- AT-SPI is not used: it needs the program to be started with accessibility on, a bus in the guest and
  D-Bus code in the agent, and a Wayland compositor gives no screen coordinates, so rectangles would be
  relative to windows that the toolkit places. The picture works for every program as it is.

**Smaller things found on the way**
- `cli_start` left `bash run.sh` and its child running for hours when a scenario failed before
  `cli_wait`: the cleanup sent TERM to the command only. A command that ignores TERM survived any
  cleanup. Now the whole tree (the small shell, the command, every descendant) gets TERM, then KILL
  after three seconds, and the folder goes last (`TestCLIStartedCommandsEndWithTheScenario`).
- `mcp_call` in the e2e harness turned a list into a string (`dictOf` falls back to `fmt.Sprint`
  when handed a Starlark value): `len(r["pictures"])` was 80.
- The fake said "the desktop was stopped" when a machine halted; the real engine says "the machine
  stopped". Aligned, with a test on the reason (`TestFakeScreensEndWhenTheMachineStops`).
- A window that is gone is `engine.NotFound("no such window...")`; `explain` turned that into "No such
  environment or machine". Screen tools now say "There is no such window".

## 2026-12-16: resizing windows (guest part)

- `compositor.Arrange` (arrange.go) sets the size of a window as a person sees it (`WindowInfo.Rect`): for
  windows we decorate the content size is the width minus 2 borders and the height minus title bar and
  2 borders, so `W x H` of the request is the frame. It sends one configure and then waits, outside the
  compositor goroutine (polling with `Do` every 5 ms), until the client has acked that serial *and* committed
  a buffer after the ack (`Window.drawnSerial`, set in `committed`). A client that never answers gives
  `Pending` after `api.ArrangeWait` (4 s) and the real, unchanged rectangle. The answer is what the client
  drew: foot snaps 805x503 to 804x502 (frame included), GTK 4 enforces a minimum of about 198x131, Qt's
  lineedits 435x341; none of that is an error.
- A request for the size the client already has (or was last asked for) sends nothing: a client that has
  snapped would not necessarily commit again. A move needs no configure either.
- Reachability: the top edge of the visible rectangle is kept on the desktop, at least a title bar's height
  of it, and 40 px sideways. The check runs again with the size the client really drew, because a client
  that draws smaller than asked can leave a window mostly outside.
- Maximize from fullscreen must keep the restore rectangle from before the fullscreen (it would otherwise
  restore to the fullscreen size); a first version overwrote it on every maximize, which the maximize,
  resize, maximize, move sequence in `TestArrangeMaximizeRestore` caught.
- A person's pointer move or resize of the same window gives `ErrUserBusy` (code `user_busy`); other windows
  are not affected. A fixed size (min = max in both directions) is refused for resize and maximize only
  (code `fixed_size`); moving is fine. Popups have no id, so they can't be named: an unknown id is `no_window`.
- `wltest` got a client that answers configures (`Window.Follow`, with an optional snap function), min/max
  sizes, and server-side decoration (`Client.Decorate`). A window without `Follow` never answers.
- `go test -race ./internal/agent/...` failed once at the coordinator's with a dump from a subtest goroutine
  (`go tRunner` in `t.Run`, testing.go:2260). Not reproduced in 108 runs of the race-built host test
  binary, 8-12 at a time with GOMAXPROCS 1-3 and other packages' tests running. Found and fixed: the lazy
  `cut` channel of `cuttingWriter` was created in `Write` while `Exec` read it (a data race, in a path no
  test used); and `TestCancelDeadlineCoversChildrenOfAnExitedMain` (guest, not host) took 12.35 s under
  that load against its 12 s limit: the limit is 16 s now.

## 2026-12-16: packaging the screen viewer, the built-in Ruby and the licences

- **`make packages` is one command** (`OUT_DIR`, `IMAGE_TAG`): screen viewer (wasm), web UI, agent,
  daemon, command line, then `packaging/deb/build.sh`, then `packaging/deb/verify.sh` (looks into the
  finished `.deb` and runs its programs), then the WSL image and `packaging/wsl/verify.sh`. Tried from a
  copy of the tree made of the files Git would list (no `bin/`, no UI, no agent, no wasm, `.tools` linked):
  it builds and passes, about 25 s for the `.deb` with warm caches and 3 minutes for the image.
  `build.sh` refuses: no command line; a daemon that links a fake (`scripts/check-release.sh` again, on the
  packaged file); a daemon with no `assets/screen-*.wasm` or `assets/worker-*.js` in its embedded UI; a
  licence inventory that was not reviewed. `make e2e-pkg` sets `PACKAGE_WITHOUT_UI=1`, honoured only when
  there is no UI at all, because CI cannot build one (no og).
- **`packaging/verify-binaries.sh` runs the programs of a finished package** (from the `.deb`, from the
  WSL archive and inside the install test): `serve --fake-engine` is refused, the UI is served with
  `script-src 'self' 'wasm-unsafe-eval'` and `worker-src 'self'` and no `unsafe-eval` or `blob:`, the wasm is
  `application/wasm`, starts with `\0asm` and is gzipped on request, the worker holds Go's loader and names
  the wasm, and the command line reads a Vagrantfile with **no Ruby anywhere** (`env -i`, empty PATH).
  The names of the viewer's files are read out of the daemon binary (go:embed keeps them), so a change of
  the bundler's naming scheme fails the build visibly instead of passing it.
- **A zsh completion file needs two lines the script doesn't have.** `incus-provision completion zsh` is made
  to be sourced (bashcompinit and `complete -F`). Put in `vendor-completions/_incus-provision`, compinit
  ignores it without a `#compdef` line, and with only that line the first Tab does nothing, because the file
  is a function body that only registers the completion. `build.sh` adds the header and a last line
  (`[[ ${funcstack[1]} = _incus-provision ]] && _bash_complete -F _incus_provision`); the install test drives
  zsh in a pty and checks that `incus-provision snap<Tab>` gives `snapshot` the first time.
- **Licences are inventoried, not just collected.** `packaging/notices/notices.py` takes the dependencies of
  the four programs from `go list -deps` (the viewer is built for js/wasm; the agent and daemon are separate
  lists, and the agent is embedded in the daemon), the npm packages from og's file, and the rest from
  `bundled.txt`. `inventory.txt` is the reviewed list: a new, removed or changed dependency fails the build until
  someone has looked and regenerated it. Things the first version got wrong, so that the tests
  (`packaging/notices/test.sh`) keep them in view: the MPL text names the GPL and LGPL as secondary licences
  (a first reading called filepath-securejoin LGPL); og's notices file puts a line of `=` inside a licence text,
  which looks like an entry separator; `solid-js/store` and `/web` are sub-paths of `solid-js` with no licence
  of their own; `go-proto` has no licence file, only an Apache-2.0 header in its source; apex/log's MIT text
  uses single quotes around 'AS IS'.
- **What is not permissive** is left `undecided` in the inventory and never decided by the script:
  `github.com/cyphar/filepath-securejoin` is BSD-3-Clause for its root package and `internal/consts` (the only
  packages the daemon links, by `go list -deps`) and MPL-2.0 for the rest, by its own COPYING.md. The
  `muhlemmer/gu` is under the Unlicense (permissive, listed as such). Open: ararat-web's own NOTICE
  file, if it has one; Unicode-derived tables in Prism.
- **The base image's dpkg configuration excludes `/usr/share/doc`**, so `dpkg -V` called every document
  "missing" in a `debian:trixie-slim` test container; the test adds a `path-include` for ours, as the WSL
  Containerfile does.

## 2026-12-16: The first upgrade test passed its checks against the old daemon

`packaging/deb/test-upgrade-env.sh` upgrades, removes and purges the package in the podman
environment while a machine runs. Its first run failed 6 of 25 checks. The package was right and the
test was wrong.

- **`/usr/sbin/policy-rc.d`.** Docker's Debian image has one that returns 101, so packages can't start,
  restart or stop services. The upgrade didn't restart the daemon, and removing the package didn't stop
  it. Every check after the upgrade passed against the old daemon, and only the check of the process ID
  and version showed it. The test now removes the file first. The WSL image already did. The
  environment of `make e2e-podman` still has it, which is harmless while its package is installed
  when the image is built, but a scenario that installs a package there must remove it.
- **`podman exec` without `-i` gives the command an empty standard input**, so `sha256sum -c` had nothing
  to compare.

After that, all 25 checks pass, from 0~dev to 0.1.0: the machine keeps its init process through the
upgrade, removal and purge, the state files are unchanged, and the new daemon handles the old project.
A check after an upgrade must first prove which daemon answers.

## 2026-12-16: the screens through a real browser, the web UI and a real Incus (`test/screen/incus.sh`)

- **The chain runs**: Chromium (Playwright image, `--network container:...` so that it shares the Incus
  container's loopback), the release daemon with its embedded web UI, a real Incus in podman, containers with
  the desktop. Seven tests in `web/e2e-incus/`: typing, Japanese input, clipboard, programs from the web
  terminal and ssh, a machine without D-Bus, resize/reload/take-over/stop, and the AI clients page with a
  real MCP client over HTTP. Screenshots in `build/screen-incus/shots`.
- **The compositor wants the plain clipboard bit (3) as well as by-demand (5)** before it turns the clipboard
  on (`mainChan.clipboardOn`). The viewer announced only 5, which is all QEMU's vdagent needs, so the first
  real run of the clipboard did nothing. The client now announces both (`TestClipboard` checks it).
- **A text cursor that appears before the canvas has focus never got the input method**: `placeInput` took the
  keyboard only if the screen already had focus, and nothing ran again when it got it. The canvas's `focus`
  now places the input.
- **A dialog gives the focus back to its opener after it has closed**, later than any timer: the old
  "focus the screen 100 ms after a launch" lost the race in about one run in three, and the keyboard went to
  the "Run a command" button, so Ctrl+A selected the page. `Modal` now asks its owner (`restoreFocus`) before
  it returns the focus to the opener.
- **The in-use notice of the Screen tab was the console's, for a desktop** ("incus console --type vga",
  "Take over the console", which opened kind `console`, refused for a container). It follows the kind now and
  shows the daemon's message.
- **Chromium drops a focus that was moved from inside a focus event.** The canvas's `focus` handler gave the
  keyboard to the input method's textarea at once; a frame later the textarea blurred by itself
  (`focusout`, no related target, nobody called `blur()`), the screen had no focus and the status stayed
  "Connected. Click the screen" (a real-daemon test of the page failed every time, the real-Incus test one run
  in eight). Found with a trace in the page (who called focus/blur, what changed). The handler now moves the
  focus in the next task, and the controller takes a dropped focus back (no click, no other element, no leave
  keys, the window still focused; at most 3 times in 2 s). A plain page with the same elements does not do it,
  so the cause is something in the page that a small test does not show; the guard is the net.
- **A commit can be lost by GTK** (about 1 in 23 runs): preedit, commit, preedit, commit sent a few ms apart
  left "語" without "日本" in a zenity entry. Likely the compositor's `done(serial)`, which uses the commits
  it has received, crossing a commit of GTK's own (GTK ignores a `done` with another serial). Left to the
  compositor's owner; the test pauses 400 ms between steps, as a person does.
- **Traps for scripted browsers**: a login link works once (new one per context); keyboard.type has no Shift;
  `getByLabel("Command")` matches the dialog as well as the input; "Run a command" is refused with 409 when the
  command exits at once (keep a probe alive with `; sleep 5`); the daemon needs a moment to see that a viewer
  went, so an MCP `screen_open` right after "Disconnect" can say that a person is using the desktop; the desktop
  and its windows outlive a session, so clean up (`pkill -x zenity`) and read the size by polling.
- **Open, not ours**: when a container stops, the viewer says "The session ended." and not "the machine
  stopped": the channel ends before the watcher says why, and `endGrace` (500 ms) in
  `internal/screensession/session.go` is shorter than that (the daemon log has the reason a moment later).
- **`packaging/deb/build.sh` stops on the licence inventory** (every Go and npm module "is new") while
  `packaging/notices` is being changed by someone else; `test/screen/incus.sh` then installs the last package
  it built and puts the binaries it just built over it, and says so.

## 2026-12-16: Whole-chain scenarios with a real browser (steps 1 and 2)

`chain_box`, `chain_desktop` and `chain_session` drive Chromium (Playwright, in a podman container) through
the web UI, the daemon and a real Incus. Ten runs each on podman passed (chain_box 15 s, chain_desktop
21 s, chain_session 18 s when Incus is not busy), and ten of chain_box on the fake engine (2.4 s). What
the work taught:

- **The screen canvas can't be measured from the page.** The viewer hands the canvas to a worker as an
  OffscreenCanvas, and after that its `width` and `height` stay at the browser's default (300 by 150), so
  the guest's size is not in the DOM. The guest's size comes from the viewer's own Screenshot button (it
  downloads the guest's picture at its real size); pixels come from the browser's picture of the canvas
  element, scaled by the page. Pressing that button takes the keyboard from the screen, so the driver gives
  it back.
- **A pixel check needs a program with exact colours.** foot with 24-bit background colours (red, green,
  blue blocks of 20 by 4 cells) is read back within 4 per channel after the page scales the picture, and a
  click in the middle of a block is reported by the guest (SGR mouse reports) in the right cell, also
  after the browser window got smaller.
- **A scenario that "passes" can be testing nothing.** Leaving out the step that gives the screen the
  keyboard still passed: the viewer already has it after the Apps dialog closes. The proof that typing is
  tested is a variant that puts the keyboard on a button: it fails with an empty file in the guest.
- **A script error inside `retry` is retried until the time runs out** (a `%.0f` format that Starlark does
  not have cost 60 seconds before it was shown). Check a new `retry` body once without it.
- **Prepared box.** The terminal, a GTK text field, fonts and D-Bus are installed once into a box named
  `e2e/prepared-<key>-<hash of the script>`. The harness neither removes it at the end of a scenario nor
  counts its alias as a leak, and `envctl save-images` keeps it (with the alias, which an exported image does
  not carry) in the image cache. Preparing it takes about a minute; later runs start from it.
- **`make e2e-pkg` failed on the licence inventory** (the web UI's npm packages were new to
  `packaging/notices`), so the e2e package was repacked from `bin/` for these runs. The inventory has to be
  brought up to date by whoever owns it.
- **Redaction.** Login links, tokens, tickets and passwords are cut out in the driver and again in Go;
  Playwright traces hold them, so they are kept only on the podman target.
- **Several elements with one role and name** (the page has four unnamed `status` and two `alert`
  regions): `page_expect` takes the ones whose text has the text asked for. `page_click` and the others
  still refuse an ambiguous match and list the candidates.

## 2026-12-16: terminal scripts, and what the hostile ones showed

`terminal_script` (MCP step 2) runs an mruby script against one of the caller's terminals. Decisions and
what they rest on:

- **The engine runs in another process, not in the daemon.** The engine is the translated Go of mruby.
  A runaway recursion that gets past its own depth check ends in a Go stack overflow, which is a fatal
  error that `recover` can not catch, and memory exhaustion is the same. The daemon starts its own
  program again as `script-worker` (marker variable in the environment; hidden command in
  `cmd/incus-provisiond`), talks to it in length-prefixed JSON over stdin/stdout, holds a pipe at fd 3
  that the worker leaves on, and kills it at the end of the call. The worker confines itself before it reads the
  script: it closes inherited descriptors (not the runtime's own epoll/eventfd, which closing killed the
  daemon binary's worker in a first try: packages that start before `Main` had made them), drops all
  capabilities, sets non-dumpable and no-new-privs, applies Landlock with no rules where there is
  one, and installs a seccomp **allow list**. **The first podman run showed what the daemon's own
  rights are:** the shipped unit has no CAP_SETUID/CAP_SETGID, `RestrictNamespaces=yes` and
  `SystemCallFilter=@system-service`, so `fork/exec ... operation not permitted` at every level that
  changes user or makes namespaces. Under the unit the worker runs as root without capabilities, and the
  allow list is what protects root's files (a root without capabilities still owns them). Widening the
  daemon's unit for this was refused as the wrong trade; the steps down to `nobody` stay for a daemon that
  has the rights.
- **The first filter was a deny list and let through the file calls**, `io_uring` (which opens and connects
  without passing the filter), x32 numbers (same audit architecture, number + 0x40000000), `tkill` and the
  rest; found in review. The allow list was made from a trace: a small ptrace program (outside the repo)
  ran the test corpus with the filter returning `SECCOMP_RET_TRACE` for everything and logged the numbers:
  read, write, fstat, mmap, mprotect, munmap, sigprocmask, sigreturn, sched_yield, madvise, nanosleep,
  getpid, fcntl, sigaltstack, gettid, futex, exit_group, epoll_ctl, tgkill, set_robust_list, epoll_pwait,
  eventfd2, epoll_create1, rseq, and **clone3**, which a cgo build's C library uses for threads
  (the pure-Go runtime uses clone). clone3's flags are in memory, where a filter can't read them, so it
  answers ENOSYS and the library falls back to clone, whose flags are checked (threads only). Both builds
  (CGO_ENABLED=0 and 1) pass the hostile corpus under the allow list.
- **Removing the constants is not enough.** `$stdout.class` is `IO`, which has `popen`, `sysopen`,
  `for_fd`, `fileno` and `read`. The prelude removes `File`, `Dir`, `IO`, `ENV` and the rest from
  `Object`, undefines `` ` ``, `open`, `eval`, `binding`, `instance_variable_get/set` from `Kernel` and its
  singleton, and cuts `IO`'s methods to what `puts` needs. `worker/surface_test.go` walks every constant,
  class and method a script can reach (and the classes of `$stdout`, `$stderr` and `term`) and compares
  them with `worker/testdata/surface.txt`, which is reviewed by hand; a second test names what must never
  be reachable, so that updating the list does not hide it.
- **The step budget is 4 billion** (about 300 to 600 million steps a second). The prelude alone is 400,000
  steps. 100 million (the first guess) is a fraction of a second of computing; waiting costs no steps.
- **Hostile scripts tried** (`TestHostileScriptsEndWithoutHarmingTheDaemon`, 43 of them, and the same
  list as a scenario): recursion through methods, blocks, `method_missing`, `inspect`, `flatten`, `==`
  and `to_s`; arrays nested 200,000 deep; source nested 20,000 deep; 4 GB strings and arrays; a hash and an
  array that grow until the limit; `'%2000000000d' %`; regular expressions that backtrack; endless loops
  in `ensure`, `rescue` and `sort`/`sort_by`/`min_by` blocks; fibers inside fibers; 100 MB exceptions. All
  end as `failed`, `out_of_steps` or `too_much_output` within the time limit, none takes the test process
  down, and the next script runs. `at_exit` does not exist in this engine. One case did end the worker
  (`crashed`, wasm "memory access out of bounds", from `'x' * (2 ** 62)`: the size overflows inside the
  engine) and is reported as such: the process boundary is what keeps it harmless. It is an engine bug
  for whoever owns `internal/mruby`; it would take down a Vagrantfile run the same way.
- **A hung child holds the call.** A worker that was killed but whose pipes stay open (a child of it)
  kept `cmd.Wait` waiting: `WaitDelay` of a second fixes that (test `TestAMisbehavingProcess...`).
- **Waiting is the common case, so it is cheap and cancelable.** A wait is a host call that blocks in Go
  on the terminal's output, not a loop in Ruby; cancelling the request, revoking the token, a person taking
  the keyboard and a closed terminal each end it in under a second (tests in `internal/mcpscript` and
  `internal/mcpserver`). Every call of the script looks the terminal up again (owner, token, environment).
- **The engine does not run under `-race`** (`mruby.Available` is false): its tests skip there, so run
  `go test` of `internal/mcpscript/...` and `internal/mcpserver` without it too. `INCUS_PROVISION_REQUIRE_BUILTIN=1`
  makes the skip a failure.
- Not built: `script_result` and `script_cancel`. A script that runs in the background has to outlive the
  request, which is what makes the owner, token and cancel rules hard; a script that is done within a
  request needs none of it.

Earlier the same day, from the review of the screen tools: `screen_scrollbars` is not read-only (`reveal`
moves the pointer and turns the wheel), a person's use of a screen is the time of bytes of keys and
mouse on the SPICE inputs channel (acks and keepalives do not count) and `take_over` is refused for 60
seconds after it, and `reveal` turns the wheel back only if the picture changed, with a context that
outlives a cancelled call.

## 2026-12-16: The pattern matching bugs of mruby were known and fixed upstream

We replaced mruby's pattern matching code (patch 7) without looking at mruby's tracker or its master
branch. Both had the answer:

- The bugs were reported and fixed on `master` in September 2026: #7507 (operands of `===` swapped for a
  value in a hash pattern), #7539 (five answers that differ from Ruby's, one of them "a register the
  peephole folded away"), #7562 (a capture in a block didn't reach the outer variable), #7563
  (`deconstruct` once per `case`).
- Neither 4.1.0 nor 4.1.1 (December 2026) has them: GitHub's comparison says so, and an unmodified 4.1.1
  gives wrong answers for eight of ten examples. An unmodified `master` of today matches Ruby 3.4 on all ten.
- The documentation in 4.1.1 (`doc/limitations.md`) says that `case/in` isn't supported at all, while the
  4.0 release notes announce it. `master` documents it as supported.

Our code stays for now, because it passes the comparison with Ruby 3.4 and is what we tested. At the
next release of mruby, try it without our patches first. Some of the others (`**nil`, `nil&.x ||= v`)
have commits of the same description on `master` too.

Lesson: before patching a dependency, search its tracker and run the failing example on its main branch.

## 2026-12-16: Screen scripts, and what shared viewing would cost

`screen_script` is `terminal_script` with a `screen` object instead of `term`: same worker, same
confinement and limits, the prelude split into a common part, one part per kind of script and the cut
(`Run.Mode`, one surface golden per mode). The host side, `internal/mcpserver/script_screen.go`, looks the
session up again for every operation (owner valid, reach, handle, not ended) and keeps the pictures: a
script gets small numbers (an id, a size), and pixels come back only as text of the few it asks for
(`pixel`, `pixels` at most 16,000, `find_color` points), so a picture never crosses into the worker.
Per script: 60 pictures taken, 8 and 128 MiB held (the oldest goes), 4 attached and 12 MiB.

Found on the way, with a test that fails without the fix: a control character in text typed with
`screen_input` (or from a script) went to the guest as committed text, which the guest's server takes for a
protocol violation and answers by closing the connection, so one NUL ended the whole screen. `typePlan` now
refuses control characters other than newline and tab and names the keys to use.

The screen tools' first input after `screen_open` failed twice on podman with "inputs channel not
connected", because the inputs channel links a moment after the first picture. `Open` and the first input
now wait for it (up to 5 s, best effort), and the retry in the scenario is gone. A test with a late channel
fails without the wait.

Shared viewing (a person watching what the AI does without taking the desktop over), what it costs:
- The guest's SPICE server, `internal/screen/spiceserver`, has one viewer at a time and a new viewer takes
  over (`TestSecondViewerTakesOver`), though docs/screens.md says "several viewers at once" (they follow
  each other, and the first is told it was replaced). A console is one session in Incus.
- Read-only watching is cheap and needs nothing from the guest: the daemon already has its own viewer for
  the AI's session (`mcpscreen.Session.Grab`), and could give the web UI its pictures (an endpoint that
  streams PNG or motion JPEG, a page), for desktops and consoles alike. About a week, mostly the page.
- Real several-viewer SPICE (the person's viewer next to the AI's, with input) needs the guest server to fan
  out display, cursor, inputs and agent channels per viewer, with a surface and flow control for each, one
  clipboard and one text-input state, and a rule for who resizes the screen. It is large, risky for the
  one-viewer assumptions of the compositor, and does not exist for consoles. Not built; it needs a decision.

## 2026-12-16: A screen channel that ends before the state stream says why

When a container stops, the channel to its screen ends before the engine's state stream reports the stop,
and by more than the 500 ms the channel waited for the session's reason, so the viewer got a plain close
and the page could only say "closed". Waiting longer only moves the problem (how far the watcher is behind
is not ours to know). Now a channel whose screen side ended without a reason asks the engine for the
machine's state every 50 ms for up to a second (`GetMachine` reads it afresh from Incus) and ends the
session with "the machine stopped" or "the machine was removed" at once. The fake had ended screens and
state together, which hid it: `Fake.SetStateLag` closes the screens' connections first and delivers the end
and the state event later, as the real engine does. `TestAChannelThatEndsBeforeTheStateStreamStillGetsTheReason`
fails without the question (the viewer gets code 1000 after the lag).

A slip while checking that: a backup copied over `session.go` was another package's file with the same name
(`/tmp/session.go.bak` already existed). The file was rebuilt from an older copy and the two later edits
(the input sniffing) put back by hand; its tests pass. Use unique backup names.

Also from running the confinement probe under a copy of the unit's restrictions on podman: an x32 call
does not get our EPERM there, the unit's own `SystemCallArchitectures=native` kills the process (exit 1
of `systemd-run`, with no `x32=` line); with our filter alone it is EPERM. The probe hung the first time
because it printed its lines at the end and the scenario read them through `systemd-run --pipe`: it now
prints each line as it is known, `--skip-x32` and `--x32-only` keep that call apart, and the scenario
writes the output to a file so a hang says where.

## 2026-12-16: the input method's steps wait for the program (compositor text input)

- Report: a burst (preedit, commit, preedit, commit, a few ms apart) into a GTK 4 entry sometimes left only the
  last commit. Suspected cause: `done` carries the number of commits seen so far, and the program's own
  commits (it answers each step with surrounding text) cross the next `done`, which is then stale.
- Read the toolkits' source (GTK 4.14 `gtkimcontextwayland.c`, Qt 6.8 `qwaylandtextinputv3.cpp`, Chromium
  `zwp_text_input_v3.cc`): none of them drops a stale `done`. GTK and Qt apply the commit and preedit, and
  only skip their *answer* (`notify_im_change` / `updateState`) when the serial is not theirs; Chromium
  ignores the serial. The protocol text only says a client "should not change the current state of the
  text input". So a lost commit is not explained by staleness in these three. GTK does drop `preedit_string`,
  `commit_string` and `done` when its IM context is not the current one (`!global->current`).
- Could not reproduce the loss with real programs: `TestPodmanIMEBursts` (compositor in the test process,
  the program in a container on its socket, `zenity`, `yad`, Qt's lineedits, Firefox and Chromium with a
  page that puts its field in the window title) gave 日本語 every time, about 2 000 bursts with 0, 3, 10 ms
  and random gaps, with the old behaviour (`INCUS_PROVISION_IME_PACING=off`) and with the new; also under
  CPU contention (`--cpus 0.5` and busy loops, up to 400 ms between steps), right after the program started
  (`TestPodmanIMEFresh`, Enter right after, 190 runs), a key whose answer crosses the text at 0..2.5 ms
  (`TestPodmanIMECrossing`, 260 runs per toolkit) and through the agent's desktop with a SPICE viewer, the
  keys on the inputs channel (`TestPodmanIMEViaDesktop`, 50 runs). Early "empty" results of my first runs
  were the test: Ctrl+A and BackSpace of the clear step are handled by GTK *after* the input method's text
  (GDK queues key events, text input events are applied at once), so the clear deleted the new text.
- What the compositor does now anyway (textinput.go): one ordered queue per seat. A step is sent, the next
  waits until the program has answered with a commit and been quiet for 4 ms, or 80 ms have passed (a
  program that never answered is not waited for again). A composition that is not sent yet is replaced by
  a newer one or dropped when a commit follows; commits are never merged. Keys (`Key`, `SetLocks`,
  `ReleaseAllKeys`) go through the same queue while steps wait, so Enter right after a commit cannot
  overtake the text. When the text field is disabled or loses the focus, the steps that wait are dropped
  and logged; the keys are not. Shown with a strict test client that ignores the commit of a stale
  `done` (`wltest.TextInput.DropStale`): the old behaviour fails it (5 of 20 timing combinations, and the
  random-mix test), the queue passes (`textinput_queue_test.go`).
- The `""` results in the Incus run logs (nothing printed) look like Enter reaching the compositor before
  the commit: the viewer sends text over the agent message channel and keys over the inputs channel, two
  TCP connections, and nothing orders them. The queue keeps order once both arrived; it cannot reorder what
  arrives in the wrong order.
- Found while reading: Firefox and Chromium don't report surrounding text after every change (Chromium
  not after an input method commit), so a test reads the window title the page sets; Chromium puts a new
  title on the window up to half a second late.

## 2026-12-16 text and keys in the order the person gave them (guest part)

- Keys come on the SPICE inputs channel, composed text on the main channel's agent connection: two TCP
  connections with no order between them. The compositor's queue (entry above) keeps the order of what
  has arrived, so the missing piece was the order of arrival. The viewer and the guest now agree on
  capability 49 on top of 48 (`spice.AgentCapTextOrder`). Preedit and commit bodies start with the number
  of key events the viewer sent before them; the guest waits for that many from the inputs channel (at most
  250 ms, `spiceserver/textorder.go`, counted after each key was handed to the compositor, restarted with a
  new inputs channel) and then applies the text. The other way round, the guest acknowledges every commit
  (`AgentMsgTextAck`, cumulative number of preedit and commit messages, dropped ones counted) and the viewer
  holds its keys until then.
- Decision: the acknowledgement is sent when the commit is in the compositor's queue, not when the program
  has been sent the `done`. The queue is first in, first out and holds the keys too, so a key that arrives
  after the acknowledgement cannot get in front of the commit, and a burst of commits (each waiting up to
  80 ms for the program) does not make the viewer hit its own 250 ms limit.
- Evidence: `spiceserver/textorder_test.go` (a real compositor, a Wayland test client with keyboard and text
  input, a probe viewer). With the wait removed, the text-before-keys tests fail; with it they pass.
- Found on the way: `compositor/capture_test.go` waited for a closed window with 100 turns of the event loop,
  which fails now and then when the close is slow to arrive; it waits up to 3 s for the real condition now.

2026-12-16, small follow-ups: `closeInherited` read `/proc/self/fd` once, so a process with more than a few hundred
descriptors kept the rest open; it now reads to the end, and a test with 2000 inherited descriptors fails with a
single read. docs/screens.md said a desktop could be shown to several viewers at once; the guest server holds one
viewer and a second takes its place, and the sentence now says so.

## 2026-12-16 finding applications and switching between them (guest part)

- Search runs in the guest: desktop entries carry names and keywords in dozens of languages, so a reply
  with all of them would be megabytes. Without a query parameter `desktop apps` answers as before (the old
  page keeps working); a search reply carries `Searched`, so an old agent (which ignores the parameter and
  returns everything) is told apart and gives `ErrAgentTooOld`.
- A window is linked to an application in four levels (`id`, `launch`, `near`, `exe`), and the level is in
  the reply. A terminal's child is not the terminal: a launch found through the process tree gives the
  launch wait a start but never an `App`. Programs with no entry keep the process name (`Unlisted`).
- Switch rule (decided with the coordinator): the keyboard goes to a child only if it is modal
  (`xdg_dialog_v1`, which the compositor now offers); otherwise to the window asked for, with its children
  in the reply. The switch goes through the same input queue as text: `TestSwitchTakesItsTurnWithText` fails
  if the switch skips the queue (checked by mutation). A text input is disabled on keyboard leave in text
  input v3, so the test client re-enables it on enter (`wltest.TextInput.ReEnable`).
- Real programs (podman, `TestPodmanDesktopWindows`): foot, GTK 4, Qt 6, Firefox and Chromium all use the
  activation token (every window above was linked through it). A second Firefox or Chromium start exits
  with 0 ("Opening in existing browser session") and the running process opens the window; the token is
  passed on, so the answer is a new window found through the token, with the first process as `Process`.
  GNOME Text Editor (libadwaita) asks "Save changes?" inside its window, not in a window of its own: close
  answers `nothing` and the picture shows the dialog; a GTK 4 `AlertDialog` is a real modal window and
  answers `dialog`. We kept both as tests; a program with no entry (a Python script) shows up as unlisted.
- Hostile replies: `host/desktop_find_test.go` (tables for every reply and `FuzzAppsAndWindowReplies`, 40 s,
  116 000 runs, no failures). Mismatched outcomes, duplicate ids, link levels without links, huge numbers and
  control characters are all refused or cleaned.

## 2026-12-16 finding applications and switching between them (daemon part)

- The tools decide by what the engine says, not by the screen's kind: `engine.Screen.HasWindows()` (a desktop
  yes, the console of a Linux VM no, a Windows VM's console later). `TestAConsoleWhoseGuestReportsWindowsHasThemToo`
  fails if a tool goes back to `kind == desktop`; the fake has `SetConsoleWindows`.
- The new calls are a separate optional interface (`incus.DesktopWindowAgent`), so an agent from before them is
  told apart: a search with words is refused ("the guest agent is too old") and not answered with everything,
  an empty list falls back to the old call, a start is made and says `nothing` (no window is known), switch and
  close are refused, the watch answers at once with no revision. `TestAnAgentThatCannotSearchOrSwitchSaysSo`.
- One fake for all: `screentest.Menu` is the guest's rules on a `Display` (search, link between a window and a menu
  entry that is never made up, an application with a window is shown and not started twice, commands that have
  no window or end at once, "Save changes?" on close). The engine fake, the fake guest of `incustest` and the
  REST, MCP and script tests all use it, so a test that passes against one cannot disagree with another.
- REST returns the guest's types field for field through `api` types; `TestTheAPIsDesktopTypesKeepEverythingTheGuestReports`
  fails when the guest adds a field the API lacks (it did: `Modal` and `Children` were found that way). The
  60-second rule is not applied to REST: a person at the web UI is who it protects.
- The window uses `int` for `window` in request bodies because `api.DecodeRequest` does not walk `uint32`.
- `consoleError` took "Incus is not available: incusd is not running" for a refusal of the console because it
  contains "not running" (`TestConsoleWhenIncusIsDown` failed); an outage is now checked first.
- Close answers `nothing` for programs that ask inside their own window (GNOME Text Editor), as the guest
  journal says; the reply tells the client to look at a picture.
- The REST wait for a change (`GET .../desktop/windows?after=&wait_ms=`) goes through `windowHub`
  (`internal/rest/provision/windowwatch.go`): one watch per machine whatever the number of tabs, ended 2 s after the
  last viewer stops waiting (a tab asks again a moment after each answer, so the watch is kept that long). A guest
  that can't hold the call is polled once a second for all viewers, and its lists are numbered by their content: with
  a counter per watch, a viewer coming back after the watch ended got a new number every time and asked again at
  once, in a loop (`TestTheNumberOfAListThatTheGuestDoesNotNumberIsTheSameInEveryWatch`). The first call to the guest
  must not ask to wait (no revision to wait for); the guest's validation refused it, which only the real engine
  and the fake with the same rule showed.
- A switch by application takes the window used last and names the others (decided with the coordinator), not a
  refusal.

---

## The agent for Windows guests: what was read, chosen and left unproven (2026-12-16)

Round 1 of [docs/design/windows-guests.md](.agents/docs/design/windows-guests.md). **No Windows program was run**: the build host
is a WSL distribution, so a `.exe` started from its shell would run on the user's real Windows. Everything below
marked "unproven" was written from documentation and checked with `GOOS=windows go vet` and `go build` only.

### Read in Incus 7.7's source (module cache) and in the Zabbly package

- Windows is `shared/osinfo.DetermineOS`: the lower-cased `image.os` **contains** `windows`. The design page said
  "starts with"; corrected. The daemon reads `image.os` of the instance (Incus copies the image's properties into
  `image.*`), never what the guest reports, and `host.Manager` takes the system from a resolver for that reason
  (`WithGuestOS`); if it can't find out, `Ensure` writes nothing (guessing Linux would put an ELF on a Windows machine).
- `driver_qemu.go` refuses to start a VM whose image has `requirements.cdrom_agent: true` without a disk device with
  `source: agent:config`, and one with `requirements.secureboot: false` while `security.secureboot` is true or empty.
  The fake Incus now checks both at start, and copies image properties to `image.*` as the real one does, so the
  engine tests fail without the device (tested: `TestWindowsImageGetsTheAgentDriveAndSecureBootOff`). We set
  `security.secureboot=false` automatically when the image says so, unless `incus_config` has the key.
- The agent CD is an ISO made at each start. It has `incus-agent.exe` only if `incusd` has `INCUS_AGENT_PATH` and that
  folder has `incus-agent.windows.<arch>`. **The Zabbly package (7.7) has `/opt/incus/agent/incus-agent.windows.x86_64`
  and its unit sets `INCUS_AGENT_PATH`** (looked at in the test environment's image, no program run). The Debian
  archive's package was not checked. The ISO needs `mkisofs` or `genisoimage`.
- Incus's file API prefixes `/` to the path; the pkg/sftp server on Windows drops the leading slash when what
  follows is a drive path, so `C:/Program Files/x` works. `instanceFilePost` calls `Chown` when a uid or gid is given,
  which fails on Windows: the host sends -1 (`FileMeta{UID: -1, GID: -1}`).
- Incus's agent on Windows exec returns 127 or 126 for a program that isn't found or can't be started, like Linux, so
  `ErrCannotRun` still applies, with a message that names Windows's causes (blocked by security software, 32-bit).
  Incus's Windows terminal ignores the requested user and runs as SYSTEM; our `incus-provision-agent shell --user NAME`
  runs inside Incus's console and starts PowerShell with the user's token.

### Choices

- **The local endpoint is an AF_UNIX socket**, not a named pipe: Go has no pipe listener and a dependency
  (go-winio) was not worth it. Access is by the protected DACL of its folder (SYSTEM and Administrators). Needs Windows 10
  1803 / Server 2019 or later. No check of the peer.
- **Upgrade while running**: Windows lets a running file be renamed but not overwritten. The file moves to `<name>.old-<n>`,
  the new one takes the name, the service restarts; old files are removed at the next install or start.
- **Jobs**: a detached runner process; the job object has no kill-on-close (background processes outlive the runner, as
  on Linux); the child is created suspended, put in the job, then resumed (`NtResumeProcess`); cancel = a file the runner
  polls every 200 ms, then `TerminateJobObject` (**no grace period on Windows**). Boot identity comes from
  `now - GetTickCount64` with a 15 s tolerance.
- **Users**: no password is stored or kept. The account gets a random password nobody sees. A job as the user takes the
  token of their signed-in session (`WTSQueryUserToken`) or else an S4U logon (`LsaLogonUser`). `sudo` is membership in
  Administrators, recorded so that only what the agent granted is removed. The design's "elevated administrator where a
  profile is needed" is **not built**: `privileged: true` is SYSTEM.
- **Scripts**: PowerShell through a wrapper (UTF-8 console, exit code passed), files UTF-8 with BOM and CRLF; `.bat` under
  `cmd.exe` with `chcp 65001`; arguments of a batch file with `"`, `%` or line breaks are refused naming `args` (they can't
  be quoted safely for `cmd`). Output is UTF-8 if the first non-ASCII chunk is valid UTF-8, else the OEM code page.
- **Boot wait**: the default 300 s boot timeout becomes 15 min for a Windows machine (an explicit different value is kept),
  and the agent waits say that a first boot restarts the guest more than once. `Ensure` waits 150 s (60 s) for the Windows
  agent instead of 45 s (20 s).
- **Folders**: virtiofs devices ARE attached to Windows VMs by Incus (the design page's "no shared folders" was
  wrong); round 2 builds them. Until then there is **one place** that decides: `machine.PlanFoldersFor` (engine) and
  `windowsFolder` (CLI): the default folder is skipped with one warning, an explicit one is refused by name.
- `api.GuestPath` now accepts `C:/x` and `C:\x` too; machines that are not Windows refuse them, naming the field
  (`machine.CheckSpecFor`). `ShellProvisioner.interpreter` (`powershell` or `cmd`) is new in `api/openapi.yaml`.

### Not proven

The service and SCM calls, the AF_UNIX listener and ACL, job objects, tokens and S4U, `NetUserAdd`, the registry boot state,
the rename-while-running upgrade, `shell` in ConPTY, SFTP paths against a real Incus, `icacls` on script folders.
Wine was not tried (no image of it here, and it would not prove these anyway).

### Sizes (measured with `-trimpath -ldflags '-s -w'`)

The Windows agent is 8.5 MB (the Linux one 10.6 MB). The daemon grows from 48.5 MB to 57.1 MB (+8.5 MB, +17.6%); compressed
with xz -6 from 13.1 MB to 15.8 MB (+2.8 MB), with gzip -9 from 18.2 MB to 21.8 MB (+3.6 MB). The package grows by about the
xz figure.

### Golden files

`testdata/windows/golden.json` and `testdata/unsupported/golden.json` were written from the built-in interpreter's output:
this computer has no Ruby. The comparison with real Ruby was done afterwards in the containers of
`test/vagrantfile/run.sh` (Ruby 3.3, 2.7, 3.4 and 4.0): all passed, so the golden files agree with Ruby.

## 2026-12-16 the keyboard focus of the screen, and text and keys in order (viewer part)

- Focus: in 100 real-daemon runs of the opening step, with 12 busy loops running, Chromium dropped the focus of
  the canvas to the body in 69 of them, about 16 ms after the viewer gave it (`canvas focus`, then `canvas blur`
  with the body active and no relatedTarget). The earlier failure ("Connected. Click the screen..." for 30 s) was
  this drop with nobody taking the focus back. What stopped the old guard in that one run I never saw (its log
  had no focus log), and the guess that a click within 500 ms exempted it is wrong: the controller attaches after
  the click and never sees it. So the cause of that run is not proven; what is proven is the drop and the rule
  that covers it, whatever stopped the old guard.
- Decision: one rule instead of conditions on events. From the moment the page asks for the keyboard (`focus()`,
  a click on the canvas) until the person leaves (the leave keys, a pointerdown outside the screen, the focus
  going to another element), the viewer holds the focus: when it falls to the body it is taken back (on the
  focusout, on the window's focus, and by a 250 ms check, at most 20 times a second). The 100 runs with it: 100
  passed, no failure of the opening step.
- The other failures of the 100-run test were the test's, not the viewer's: host ports computed from the process
  id and a counter collided after Playwright restarted a worker ("host port ... is already in use"), so the
  helper (`e2e-daemon/daemon.ts`) now takes numbers from a folder the runner shares; and the console-error check
  now names the URL of a failed load.
- Text and keys: the viewer side of capability 49 (`internal/screen/client/textorder.go`): key events wait for
  the acknowledgement of a commit (at most 250 ms), text carries the number of keys before it, and text queues
  behind a held key. Unit tests with a scripted guest that is slow on one channel (they fail without the hold),
  and a browser test through the real wasm client (`slowtext` variant of the scripted server).
- The first commit lost ("語" only in the entry, 1 in 23): I did not find where. The viewer's trace (composition
  events, text sends, the guest's cursor rect) showed nothing wrong in the runs I could capture. With the
  compositor's queue and the order protocol, the Japanese test without any pause between the steps passes 100 of
  100, and a burst test (compose, commit, compose, commit, Enter) 100 of 100, on a real Incus. These do not say
  which of the two changes fixed it.
- 2026-12-16: `mcp_screen_apps` passed on podman against a real desktop (foot, zenity): search, start by id and by command, a program outside the menu, switch by window and by application, order of use, close, and the REST calls.

## Windows guests, round 2: networks, firewall, synced folders (2026-12-16)

Written from documentation and Incus's source; nothing of it has run on a Windows.

- **Incus needs a `path` for a folder of a VM, and its `auto` bus may be 9p.** Incus's disk start refuses a host
  directory without `path` (`Missing mount "path" setting`), though on Windows its agent mounts nothing. So the device
  gets a neutral path, `/incus-provision/provision-folder-N` (a Windows path like `C:/data` passes today's check but is
  not a path of the Incus host, and a stricter Incus could refuse it), and `io.bus: virtiofs`, because with `auto` Incus
  falls back to 9p when virtiofsd doesn't start and a Windows guest has no 9p. The fake demands a `path` for every disk
  but the agent drive, as Incus does, which caught the first version (it left `path` out).
- **The mount tag** is `"incus_" + HashName(device, 30)` inside Incus (`internal/instance` is not importable). We copy
  the rule (`agentapi.MountTag`) and `TestMountTagIsIncusRule` reads the Incus module's source with `go list -m` and
  fails if the constants or the hash steps change; it skips with a reason when the go tool or the module source isn't
  there. The fake agent finds a share only by that rule, so a wrong tag in the engine fails `up` in the engine tests.
- **Fuzzers found one real bug** in the code that reads the registration of `VirtioFsSvc`: finding ".exe" in the
  lower-cased string and cutting the original with that index panics when lower-casing changes the length (any byte
  that isn't UTF-8 becomes three bytes). `indexExe` now looks at bytes. The mount-point fuzzer's first failure was the
  test being too strict (a component `..00` is a name), not the code.
- **The default `/vagrant` is optional on Windows (changed the same day).** The first version of round 2 made it a
  folder like any other, so an image without the virtio-win folder driver and WinFsp never became ready and could not
  be used at all. Now the spec has `optional` on a synced folder (API first), the Vagrant commands set it for the
  default folder only, the engine waits a minute for an optional folder, then goes on with a warning and a line in
  the machine's new `notes` (shown by the web page), and a folder the Vagrantfile names still fails `up`. A machine
  that isn't Windows refuses `optional`, naming the field. Tested both ways with a fake agent that finds no
  `virtiofs.exe` (`World.NoFolderDriver`).
- **Firewall rules** are made with `netsh advfirewall` (exit status only: 1 from `show rule` means none). The list of
  what the agent made is saved and is the only thing it removes; a rule with our name that isn't on the list is left
  alone (unit-tested with a fake firewall holding other rules). The Linux agent refuses `open_ports` and `/v1/shares`,
  naming the field, with tests.
- **Fixed addresses**: `MIB_UNICASTIPADDRESS_ROW` is 80 bytes with the LUID at 32 and the prefix length at 60 (64-bit);
  that layout is in an untagged file with a test of sizes and offsets, so a Linux run checks it against the header
  numbers. It still has never been passed to Windows.

## 2026-12-16: VMs of 2816 MiB or more on AMD under Hyper-V (WSL image)

- **Symptom and cause (as far as known).** "KVM: entry failed, hardware error 0xffffffff", EIP=00008000 SMM=1, the
  VM goes to ERROR while its system boots (an empty 4 GiB VM does not trigger it). 2816 MiB is where a q35 VM
  gets memory above 4 GiB. Incus's firmware (OVMF_CODE.4MB.fd) uses SMM; Debian's `OVMF_CODE_4M.fd` does not.
- **Why a drop-in with INCUS_EDK2_PATH does not work:** Zabbly's `/opt/incus/lib/systemd/incusd` is a wrapper that
  `export`s `INCUS_EDK2_PATH=/opt/incus/share/qemu/` itself, so an `Environment=` in the unit is overwritten.
  Incus tries that folder first, then /usr/share/OVMF, and the first pair (in list order) with both files wins,
  so the ovmf package alone never gets used.
- **Why the names are what they are:** Zabbly's secure boot and non-secure boot pairs share the code file
  `OVMF_CODE.4MB.fd` (they differ in the vars file), so the code file cannot be replaced for one of them only.
  The first GENERIC pair (secureboot=false) is `OVMF_CODE_4M.secboot.fd` + `OVMF_VARS_4M.fd`, which Zabbly's
  folder lacks; `incus-provision-firmware` links those two names to Debian's files without SMM. The SECUREBOOT
  list needs `OVMF_VARS_4M.secboot.fd`, never provided, so secure boot VMs keep Zabbly's firmware (no silent
  downgrade). Incus picks a VM's firmware by the name of its NVRAM file, so existing VMs keep theirs; moving one
  needs `volatile.apply_nvram=true` and loses its UEFI variables. If the links go away, a VM with
  `OVMF_VARS_4M.fd` gets Debian's secboot build (SMM).
- **Evidence:** `packaging/wsl/test-firmware.sh` (45 checks) includes a model of the lookup read from the Incus 7.7.0
  source in the module cache; a mutation (pointing a link at the SMM file) fails 8 checks. Not tested: a VM on the
  affected machine. The decision is a prefilter (Microsoft hypervisor and AuthenticAMD): a probe VM would not
  show the failure, because only a booting system triggers it.

## Windows guests, round 3: applications and windows (2026-12-16)

Written from documentation; nothing has run on a Windows.

- **The helper's channel is two pipes, not a socket.** The first idea was another AF_UNIX socket for the helper to
  connect to, but the folder of the agent's socket is closed to everyone but SYSTEM and Administrators, and a folder
  open to the user would be one more thing to get right. `CreateProcessAsUser` takes the standard handles, so the
  service makes two pipes, marks its own ends not inheritable, and hands the helper the others as stdin and stdout.
  Nobody else can open them. It also needs `lpDesktop = winsta0\default`: without it the helper lands on the service's
  own invisible desktop and sees no windows (Go's `os/exec` cannot set it, which is why the call is made directly).
- **Window numbers.** The api wants a number (uint32) that is not reused while the desktop runs, and Windows reuses
  window handles. The helper maps handle to number when it first sees a window, forgets the handle when the window is
  gone, and never gives the number again. A test makes a handle come back for another window and checks the number
  differs.
- **Modal** is the owner being disabled, as the api's text says for Windows; a child that doesn't disable its owner
  never takes the keyboard from it. `switch` then says honestly when Windows refused to move the keyboard (a background
  program may not take it); `Focused` is read back after the call, not assumed.
- **A fuzzer for the shortcut parser** and for the helper's protocol found nothing in 15 to 20 seconds each. The .lnk
  files of a Start Menu are writable by users, so the parser treats them as untrusted (lengths checked, only a plain
  drive path or nothing comes out).
- **`desktop_routes_off.go`** (GUEST's file) had `nodesktop || windows`; it is now `nodesktop && !windows`, because the
  Windows agent registers its own routes in `desktop_windows.go`. Nothing else of GUEST's was touched.

## 2026-12-16: kept web terminals (daemon side), and two test fixes found on the way

- **What was decided.** The web UI's terminal is a session held by the daemon, in a `termsession.Manager` of its
  own (`Options.Shared`: owner `web`, handles `wterm_...`, every viewer types, no idle limit while somebody looks, a
  countdown of 10 minutes from the last viewer leaving). `mcpserver` is never given it, and the REST handlers for
  `/terminal-sessions` (the AI clients page) use the other manager only, so a person's handle is no handle there
  and the counts stay right; a revoked token calls `CloseOwner` on the MCP manager and cannot reach the people's.
  Tests: `internal/termsession/shared_test.go` (the two managers share nothing), `internal/daemon/webterminals_test.go`
  (through a real daemon: MCP tools by a person's handle fail, a revoked token leaves the shell alone, shutdown
  tells the viewer), `internal/rest/provision/webterminals_test.go`, `internal/webui/webterminals_test.go`
  (attach needs the machine's ticket and an Origin).
- **Answers to terminal queries.** The daemon's emulator answers cursor-position and device-attribute queries for
  MCP sessions. A browser's terminal answers them itself, so in a shared session the daemon answers only while no
  viewer is attached; with a viewer both would type an answer into the shell.
- **Size.** A shell has one size. It is the size of the viewer that attached, resized or typed last (a viewer
  remembers what it asked for; typing applies it), and the other viewers are told with `{"size": ...}`.
- **"End session" asks only if it can be told cheaply.** It can't: the shell runs in an Incus exec session whose PTY
  is Incus's, and nothing in the guest agent reports the foreground process group (and Windows has no such thing).
  The API gives `full_screen` (the emulator is on the alternate screen) as a hint and nothing more; the page may
  ask when it is true. Not done: asking for a running build, which looks the same as a shell at a prompt.
- **Scrollback.** `vt.Screen` keeps the lines that scroll off the top of the main screen when the scrolling region
  starts at the top (2000 lines and 256k cells, whichever is first; trailing blanks trimmed; `3J` clears; the
  alternate screen and `DL`/regions below the top keep nothing). A reattaching viewer is sent them first, then as
  many line feeds as the screen has rows (so the last of them scrolls into the viewer's scrollback), then the
  snapshot. A raw replay of the ring was rejected: it can start in the middle of an escape sequence or inside a
  full-screen program. Tested by feeding the output to a second `vt.Screen` and comparing.
- **Not done.** A daemon restart ends the shells (the exec sessions go with the connection). Settings:
  `ui.terminals.detach_minutes|max|max_per_machine`; the packaged `config.yaml` files are not changed.
- **TestVMSuspendDependsOnSyncedFolders and port 2222.** The engine plans SSH's host port from 2222 up and asks
  `PortInUse` first; the test rig replaced `PortInUse` with a map that is empty unless a test fills it, so every
  run planned 2222, and the real forward that resume restores then needed the host's 2222. It passed on hosts where
  2222 was free and failed ("address already in use") where something held it. The rig now also asks the host (the
  same probe as the daemon), so the engine plans another port; `TestSSHPortSkipsAPortTheHostHolds` holds 2222 and
  fails with the old rig.
- **`TestHostileOutputIsFastAndBounded` failed under `-race`** (21.6 s against a 20 s limit; 5 s without). The
  race detector makes it about 4 times slower; the limit is a statement about the code's speed, so it is now 6
  times as long under `-race` (`race_test.go`/`norace_test.go`).

## 2026-12-16: the paste "lost Enter" was the scenario; a window button moved under the pointer; stale UI builds

- **`chain_clipboard` and the "lost" Enter.** The scenario pressed Enter, read the guest file at once, and on a miss
  retried the whole step, which pressed Enter a second time on no window; then "an Enter was lost" failed. On a real
  Incus the Enter is not lost: `web/e2e-incus/incus.spec.ts` ("an Enter pressed as soon as the pasted text is drawn")
  passed 15 of 15, and a read right after the Enter returned "" (the read took about 185 ms) while the text was in the
  file within the following poll. zenity needs a moment to exit and write the file. The viewer was not changed. The
  clipboard data (agent channel) against Ctrl+V (inputs channel) is still two channels with no ack; 15 runs did not
  show it, so it is not claimed to be safe, only not seen.
- **A click on a window button did nothing at 768 px.** Playwright's click is pointerdown, mousedown, then click; the
  click landed on the panel, not the button. Pressing in the screen area changes the status line ("Connected. Click the
  screen..." to "Keys go to the machine now"), which wraps to two lines at that width and one at others, so what is
  below it moves by a line between press and release. The switcher is now above the status line. Any control placed
  below that line has the same problem.
- **Stale UI builds.** The mock browser tests and the daemon tests serve `web/.og/client`, which only
  `npm run build:og` writes. A test could run an old page, failing for a fixed bug or passing for a present one.
  `web/scripts/fresh.mjs` (called by `playwright.config.ts` and `scripts/e2e-daemon.mjs`, so `npm run e2e`,
  `scripts/pw.sh` and the daemon tests) now refuses to run when `src`, `index.html`, `vite.config.ts` or `package.json`
  is newer than the build, and names `npm run build:og`. `E2E_STALE_OK=1` overrides it.

## 2026-12-16: the first picture of a real VM never appeared (QUIC before the preference)

- **What happened.** On the first real VM (QEMU, virtio-vga), the screen stayed black and only later redraws showed.
  `displayInit` sent the preferred compression after the init message, and only when an option was set. QEMU answers
  init at once with the whole picture in its default format, which is QUIC for photo-like content; this client can't
  decode QUIC (`decodeErrors` 1, "image type quic is not supported"). The coordinator's fix sends the preference
  first, always (lz4 if the server has it, else lz).
- **Scripted server now does what QEMU does** (`internal/screen/scriptspice`): it announces the preference
  capability, sends the whole picture on init in the format asked for before it, and QUIC (a stand-in, not a real
  stream) when it was asked for nothing it can use or too late. Options `NoPrefCompression` (an old server that can't be
  told) and `Quic` (a server that ignores it; flag `-quic`). Tests that fail without the fix:
  `TestFirstPictureIsWholeBecauseThePreferenceComesFirst` and the old `TestConnectDrawsFirstPicture`, which timed out
  waiting for the first pixel with the preference moved after init (checked by swapping the order).
- **Callers.** The wasm client's `compression` option and `Options.PreferredCompression` could still name QUIC, GLZ or
  an automatic mode, which makes the server answer with pictures that can't be drawn; `Run` now refuses them naming the
  field. The daemon-side users (`internal/mcpscreen`, the e2e builtins) pass no preference and get the default. The web
  page passes none.
- **Said on the page.** A picture that can't be decoded now raises one notice ("A picture from the machine can't be
  decoded here (...)"), which the screen page lists under "About this screen"; before, the area stayed black without a
  word (browser test with `-quic`).
- The old comment on `Options.PreferredCompression` said 0 sends nothing, which is what made this possible.

## 2026-12-16: the script worker "crashed" at random on a busy machine (seccomp and threads)

- **Symptom.** `TestAScreenScripts*` in `internal/mcpserver` failed now and then under load with `script: crashed`
  after 8 to 21 ms and no script output; it ran fine alone. The first report did not say how the process ended: the
  result kept the worker's stderr but the tools never showed it, and nothing noted the exit status.
- **Found by** running the tests 60 times in a row with one busy loop per CPU (16): 54 failed subtests of 351. Every
  one had the worker's own words, `script worker: not confined: system call filter: permission denied`, and exit
  status 2 (no signal: not SIGSYS, not the memory limit, not a trap). The worker refuses to run when it can't
  confine itself, and that is what it did.
- **Cause.** `confine` sets `no_new_privs`, drops capabilities and then calls `seccomp(SET_MODE_FILTER, TSYNC)`.
  `no_new_privs` belongs to a thread (so do capabilities and Landlock), and the Go runtime has threads by then and
  moves a goroutine to another one whenever it likes, mostly when the machine is busy. A filter put on by a thread
  that did not set `no_new_privs` itself is refused with EACCES. The comment said "before the runtime has started its
  threads", which has never been true. In production the same would have shown as a script that "crashed" on a busy
  daemon.
- **Fix.** `confine` calls `runtime.LockOSThread()` first and keeps it. Tests: `TestTheFilterNeedsNoNewPrivsOnItsOwnThread`
  (the mechanism: `dropCapabilities` on one thread, `installFilter` on another gives EACCES) and
  `TestConfiningUnderLoadNeverFails` (48 busy processes at once; 46 to 48 of 48 fail without the pin, none with it).
- **Also.** A crash now says how the process ended (`exited with status 2`, `killed by signal 9 (killed)`, or that it
  closed its pipes and stayed) in the daemon's log and in the tool's reply, with the worker's stderr fenced as
  untrusted text. Not changed, and worth knowing: Landlock and the capability drop affect only the thread that made
  them (and threads it makes later); the system call filter, with TSYNC, covers every thread and is what holds.

## 2026-12-16: Step 3 of the whole-chain tests (what the scenarios taught)

The scenarios `chain_japanese`, `chain_japanese_burst`, `chain_clipboard`, `chain_terminal_gui`, `chain_terminal_tabs`,
`chain_dbus`, `chain_mcp` and `vm_chain_console` (never run: no VMs) now hold the checks of the old
whole-chain script. Things that cost time and are not obvious:

- **GTK's text cursor blinks for ten seconds and then stops.** A picture that waits for stillness in a text field
  takes ten seconds, and "wait for the picture to change" returns at once because of the blink. `calm_cursor()` writes
  `gtk-cursor-blink=false` for the machine's user, so a change of the picture is a change of the text.
- **Copied text lives as long as the program that owns it** (zenity). A second field has to be opened while the first
  window is kept, or the paste gets nothing.
- **The viewer's Screenshot button took the keyboard focus** (the driver used it to learn the guest's size), so the
  input method lost the focus while a scenario polled. The page now has the size in `data-guest-width` and
  `data-guest-height` on the canvas (role application); the driver reads that.
- **A trace of a long scenario is larger than the reply cap** (48 MiB): it is fetched in pieces now.
- **A wrong conclusion, corrected:** `chain_clipboard` first said "an Enter right after a paste is lost". It was the
  scenario: it pressed Enter again and read the guest file at once, before the program had written it; the second Enter
  hit no window. The viewer keeps the order (shown by the viewer's own real-Incus test, 15 of 15). Press once, then wait
  for the file.
- **Texts committed one right after the other** need composition and commit as an input method sends them
  (`imeSetComposition`, then `insertText`, with nothing awaited between); a bare `insertText` burst got nothing
  into the field. 28 of 30 runs passed before the viewer's fix; the failures were a viewer that let go of the keyboard
  focus (the page said "Click the screen..."), so the scenario now checks "Keys go to the machine now" before the Enter.
- **Repeats share one daemon.** The AI clients page keeps what a client did for five minutes, so a second run saw the
  first run's rows (two links of the same name). The client in `chain_mcp` has a number in its name. `--keep` also
  leaves the environment, and the next repeat then finds it by name.
- **A box made by an older build has an older agent.** After `up` the daemon installs its own, and the running old one
  is supposed to be replaced when no job runs. In 5 of 10 runs of `chain_mcp` (and 8 of 20 of the Japanese ones) the
  machine stayed `agent.current=false` for more than three minutes and the desktop answered 409 "the guest agent is too
  old". `up_ready()` waits for it and says so when it does not happen. Reported; the product is not changed here.
- **A person is told who took the desktop** ("An AI client (name) took the desktop over."); the 60-second rule and the
  Screens section of the AI clients page are checked in `chain_mcp` with a real MCP client over HTTP with a token
  (`mcp_connect_web`; the token is revoked at the end and never logged).
- `attempt(fn)` runs one check and returns its failure as text, so a scenario can report a table. The RPM scenarios use
  it (`lib/rpm.star`). `windows-image`, `windows_image()` and `windows_memory_mib()` are for the Windows scenarios
  (2816 MiB or more crashes the firmware on AMD under WSL, hence the default of 2048).
- Stopping an e2e run with SIGINT while the environment container is going takes 20 seconds and a SIGKILL of the shared
  environment container; the next run rebuilds it. Withdraw a queued run by killing its waiting `flock`, not the run.

- **Real Incus, kept terminals: a shell that dies with its machine.** The podman run of `web_terminal_kept` showed a
  terminal listed as `exited` after `halt`, not `ended` with "the machine stopped": the shell's connection ends
  (status above 127, or an error) before the engine reports the stop, and the session took the shell's end. A session
  whose shell had spoken and then ended that way now waits up to 3 s (`Options.StopGrace`) to see whether the machine
  is no longer running, and says "the machine stopped" if so. Test: `TestAShellThatDiesWithItsMachineSaysSo`.

## 2026-12-17: the terminal page for kept shells

- **Which shell, and when a new one.** The tab keeps the id in `sessionStorage` per machine. A listed shell that is
  running, or that exited while the page was away, is attached as it is (the daemon repaints its last screen and says
  `exit`/`ended`). A shell that ended (state `ended`) is replaced by a new one with a note that says why the old one is
  gone: no question. When the page itself received `{"ended": ...}` it forgets the id, so a reload then starts a new
  one without the note (the page has already said why).
- **Why `exited` is not replaced silently.** A person who typed `exit` should see the last screen and the status, not a
  fresh prompt that hides it. New session takes the exited shell out of the list (a shell that ended any other way is
  already gone, and asking the daemon to remove it again is a 404 that the browser logs).
- **The configured keep time is not in the API.** The hint needs `ui.terminals.detach_minutes`. Nothing reports it, but a
  shell that nobody looks at has `detached_since` and `expires_at`, so the page uses the difference when it has seen one
  and says "10 minutes (unless the daemon is set otherwise)" until then. A race the test had to allow for: a shell that
  was just created has no viewer for a moment and also shows those two times.
- **Reattach after a drop.** The page asks for the session first (a 404 means the daemon forgot it: new shell, with a
  note) and then attaches with a fresh ticket; five tries, 0.5 s doubling to 8 s, then a Reconnect button. Every attach
  starts with `term.reset()`, because the first message is a full repaint with the scrollback.
- The mock (`web/mock/webterm.mjs`) models what the page depends on: viewers, `size` messages to the other viewer,
  `full_screen` (the toy shell's `vi`), `exit N`, a shell that outlives its connection, the limit (409
  `too_many_terminals`), a daemon that forgot a shell, and `webterm_old` for a daemon without the routes.

## 2026-12-17 an old agent that stays: the upgrade did not take

- Symptom: after `up` on a machine whose box holds an older agent, the daemon logged "installed the guest agent" and the
  machine stayed `agent.current=false` for good (5 of 10 runs of chain_mcp, 8 of 20 of chain_japanese). `up` took 1 minute
  where the good runs took 13 s.
- Cause: the old agent was a detached process (started by `connect` when `/run/systemd/system` did not exist yet, so
  `startAgent` fell back to `spawnDetached`), not the unit's. It holds `agent.lock`. `install` replaced the file and ran
  `systemctl restart`; the unit's new process found the lock taken, ended with status 0 (`ErrAlreadyRunning`), and systemd
  does not restart after status 0. Only the no-init branch (`restartDetached`) ever signalled the old pid. So the old
  process went on answering the socket. `Ensure` waited 45 s for the new hash and failed; the retry in the engine found the
  file current, saw an old answer, reinstalled, and waited for *any* answer (`waitInfo`, no hash) and so reported
  `Installed=true` with the old process's info, which the daemon recorded as the machine's agent. Nothing ever asked again.
- Reproduced deterministically with the old agent started by `setsid ... serve` next to the enabled unit
  (`TestPodmanUpgradeOfDetachedAgent`, with the agent taken from an older .deb as the old one). What I could not
  reproduce in podman is the way the stray comes about: 0 of 20 boots had one (a `podman exec` is slower than systemd
  making its run directory). The race on Incus (an exec immediately after the instance starts) stays unproven; the fix
  works whatever started the old agent.
- Fix: `install` ends a serving agent that is not the unit's (`agent.pid`, and its `/proc/PID/exe` must be the installed
  file: pids are reused and /run can be stale) with SIGTERM then SIGKILL after 10 s, before asking the service manager to
  restart, and waits until another agent pid serves (an error otherwise, so the old one is never mistaken for the new).
  `Ensure`'s "file current, process old" branch now waits for the hash too. At the origin, when our unit exists and PID 1
  is systemd that is not ready yet, `startAgent` waits up to 20 s for it and retries `systemctl start` instead of
  detaching (OpenRC is not covered: no evidence of the race there; TODO).
- Jobs: stopping the stray does not touch runners (own sessions); the podman test runs a job through a forced upgrade and
  reads its whole output afterwards.
- Evidence: the test fails without the `install` change (45 s, "the old agent is still running") and the fake
  (`manager_stray_test.go`) fails without the hash wait ("Installed" with the old hash).
- Left: a running `desktop run` keeps the old binary after an upgrade; new desktop operations then answer "unknown
  operation" until the desktop is stopped and started (TODO).
- Later the same day: the daemon reports `detach_minutes` in the list of web terminals, so the page no longer learns the
  keep time from a shell that was left. Only a daemon without the field gets "10 minutes (unless the daemon is set
  otherwise)". There was no "Kept shells" line in the web UI to remove.

## 2026-12-17: "it is upgraded when the running jobs finish" had nobody to do it

- Symptom: the desktop answers "the guest agent is too old; it is upgraded when the running jobs finish" (409), but
  nothing upgraded it later: `Ensure` is called by `up`, when the desktop is opened and after a reboot during `up`,
  and a deferred upgrade (jobs running) was never asked for again. After a daemon update the agents of machines that
  already run stayed old until someone ran `up`; a step of `agent_upgrade` (a terminal opened on an old agent) failed on
  a real Incus for the same reason.
- Decision: the daemon does it (`agentupgrade.go`), not the callers. One task per instance, started by a deferred
  `Ensure` (the engine wraps its agent provider), by a pass over Incus that finds a running, set-up machine recorded
  with another agent than the daemon's (the first pass is the daemon's start), and by the slow check below. A task
  waits 10 s first (operations that the daemon resumes take their machines first), asks `Ensure` (two at a time),
  records the hash that answers in `user.provision.agent` (this is what the page's "Outdated agent" reads) and logs one
  line. A failing machine is retried with growing pauses six times and then left alone for an hour. Opening a
  terminal does not upgrade and is not delayed by an upgrade.
- The slow check: the record is only the daemon's belief. An agent can be old while the record says current (a snapshot
  restored, the program replaced in the guest), so every two minutes each running machine's agent is asked for its hash
  (`Info`, not `Ensure`) and only an agent that answers with another hash than the daemon's is upgraded; one that
  doesn't answer is not repaired here (its operations do that).
- What an upgrade ends, from the guest agent's code and its owner's answer: nothing a person holds. Terminals (web, kept
  web, MCP) are Incus exec processes; job runners and `desktop run` are detached from the unit (KillMode=process, or the
  OpenRC pidfile); SPICE channels (`desktop connect`) are their own processes. What ends is what runs inside the agent
  process: its API streams (windows watch, following a job, uploads), which the callers retry. So a terminal or a
  desktop is not a reason to wait. The reasons to wait are jobs (`Deferred`), an operation holding the machine, and a
  terminal on a Windows machine (unproven either way, so cautious). A desktop that runs keeps the old program (new
  desktop operations answer "unknown operation" on it) until it is stopped and started: the log says so after the
  upgrade; the cure is the guest agent's (TODO).
- Evidence: fake tests (`agentupgrade_test.go`): start of the daemon, jobs and the last job's end, an `Ensure` from the
  desktop, a desktop left running, an operation holding the machine, failures and the hold-off, five machines, a Windows
  terminal, an agent that became old with a current record. The fake agent (`incustest`) now keeps a hash per guest,
  replaces it like `Ensure` does and defers while jobs run (`NewAgentRelease`, `RollBackAgent`).
- Found in the first draft of the tests: a task that wakes early from its first pause upgraded a machine under the
  daemon that was about to be restarted by the test; the first pause now ends only on its time.

## 2026-12-17: telling people that a desktop runs the previous program

- The agent upgrade does not replace a running desktop (`desktop run` is detached from the unit), so after an upgrade
  the desktop's program and the agent differ until the desktop is stopped and started. The guest agent now records the
  hash of the program a desktop was started from (`DesktopStatus.exe_sha256`; empty means unknown, e.g. an older state
  file or Windows). The daemon compares it with the hash of the agent that answers (`Info`), not with the daemon's: if
  the agent itself is still old, restarting the desktop would give the same old program, so nothing is said. The screen
  list says `outdated: true` and the page can offer "Restart the desktop". The daemon does not restart it: that would end
  the person's programs. The fake desktop records the hash too; test in `agentupgrade_test.go`.

## 2026-12-17: a person who had just taken a desktop over was not protected for a minute

- Symptom (chain_mcp run 15): a person took the desktop over from an AI client, and 0.6 s later the client's
  `screen_open` with `take_over` succeeded, though the rule says a screen is not taken from a person who used it in the
  last 60 seconds.
- Cause: `Session.lastInput` was set only by a key or mouse message on the inputs channel. A person who had just opened,
  taken over or reloaded the page had not typed yet, so `RecentInput` said no.
- Fix: opening a session and connecting any channel to it also set `lastInput` (`screensession/session.go`: `Open` and
  the channel link), so the minute starts then, for the desktop and the console alike. Terminals have no such gap: a
  person's take-over of a terminal moves the keyboard to them and the client is refused until they give it back (no
  timer). The refusal text now says "they opened it, or used the keyboard or the mouse, in the last N seconds".
- Evidence: `TestOpeningAndReconnectingCountAsAPersonBeingThere` (fake clock) fails without the change;
  `TestRecentInputCountsOnlyAPersonsEventsInTheWindow` now lets the clock pass the window first, because acks and pongs
  from an idle viewer must still not count after the opening.
- Proof on a real Incus (podman target, the box made by an older build, the fixed .deb): chain_mcp 19 of 20 (the one
  failure is in the scenario's take-over step, `chain_mcp.star:97`: a take-over by an AI client succeeded while a person's
  viewer was meant to hold the desktop; the agent was current), chain_japanese 10 of 10 (it failed 8 of 20 before),
  chain_dbus and chain_japanese_burst pass. chain_desktop (a block moved 2-4 px when the window shrank) and
  chain_clipboard (typed "guest-secret-1" arrived as "guest-ecret1") failed for reasons that have nothing to do with the
  agent; the second one loses keys while typing into a freshly started program and is not explained yet.
- Added with it: `DesktopStatus.exe_sha256`, the hash of the program a desktop was started from, so the page can say that a
  desktop runs older code than the agent (daemon side: `ScreenInfo.outdated`).

## 2026-12-17: "guest-secret-1" arrived as "guest-ecret1": the web page was not where keys were lost (as far as shown)

- GUEST showed that the compositor and a real zenity lose nothing at gaps of 0 to 10 ms, so the loss was before the guest.
  The viewer's `onKey` had one real hole: a key released while the focus was on something else inside the screen (the
  toolbar, the hidden text input in the middle of a move) was not sent, the code stayed in `held`, and the next press of
  the same key was taken for a repeat and dropped. That fits "the second press of a key pressed shortly before" and nothing
  else about the symptom.
- It could not be made to happen: `web/e2e-screen` "fast typing with a moving text cursor loses no key" types the same
  14 keys at `delay: 5` while the guest's text cursor moves or switches off every few milliseconds (30 rounds, 420 keys, the
  scripted guest, the real viewer and wasm client): every key arrived, down and up, in order. The listeners are on the host
  element in the capture phase, so a key that goes down on the canvas and up on the text input is seen either way.
- Both ends of the hole are closed anyway, each with a unit test that fails without it
  (`tests/screencontroller.test.tsx`): a release while the focus is elsewhere inside the screen is sent, and a press that is
  not a repeat while the code is still counted as held sends the release first. So this is not the proven cause of
  the loss in `chain_clipboard`; the cause there is still open.

## 2026-12-17: Two faults the image's suite found in the tests themselves

- chain_desktop used `%.1f`. Starlark's `%` has no flags, width or precision (`%.1f`, `%-12s`, `%5d` are
  "unknown conversion" errors, found in `go.starlark.net` `interpolate`), so the line failed only when it ran, after
  minutes on a real Incus. lib/rpm.star had `%-30s` in the same way (never ran). `--check` now reads every literal
  `"..." % args` in a scenario and its libraries: an unknown conversion, a lone `%` and a tuple of the wrong length are
  errors (`checkFormat` in `internal/e2e/meta.go`, test `TestCheckFormatFindsWhatTheInterpreterWouldRefuse`). The
  tolerance arithmetic was run in the interpreter with the failed run's blocks (red 95,140,119,50 then 97,136,121,52, at
  1920x1080 scaled to 960 and 490 wide): accepted; a block 12 pixels away or 41 pixels wider is refused
  (`TestChainDesktopScalingTolerance`).
- `screen_wait_picture` returns when the picture is there, and the SPICE inputs channel is opened after the display
  channel, so a first `screen_pointer` could find "inputs channel not connected". The first input of screen_type,
  screen_key and screen_pointer now waits up to 20 seconds for `InputReady()` (the harness, not each scenario). The
  product has the same window in the web viewer (reported, not changed).

## 2026-12-17: the viewer lost input without a word

The worker threw away what `key`, `mouseButton`, `wheel`, `releaseAll` and `ctrlAltDel` return, so every send error
(an unmapped key, an inputs channel that is gone) lost input silently. It now counts them (`inputErrors` in the stats),
logs the first one and then each tenth power, and tells the person once. Neither the log nor the notice has a key code or
text: it could be a password.

The inputs channel is linked after the display channel, so the picture is up and the page has focus while the client
still answers `inputs channel not connected`. `status("connected")` comes after all channels are linked, so the
controller now takes no keyboard or mouse input before `connected` (it counts it as `droppedInput`), sends no release for
a press it didn't send, and does not queue what was typed. Evidence: scriptspice `-inputs-delay` (the inputs link reply is
held back) and `/ctl/closeinputs`, with two browser tests that fail without the change.

## 2026-12-17: keys lost on the product page, never on the harness page

Cause: the viewer was hidden for a moment, again and again, by a Suspense fallback. `WindowSwitcher` and `AppLauncher` read
`query.data` of Solid Query results; when a query has no data (its first load, or a new key without placeholder data) that
read suspends the nearest boundary, and the nearest one is the page's own (the one that loads the viewer's code). The whole
screen panel left the DOM, the canvas lost the focus without a `focusout` target we could see (relatedTarget none, no script
called blur), and came back a few tens of milliseconds later when the query had loaded. The menu's names are a query whose key
holds the application ids it doesn't know, so it changed whenever a window of such an application came or went, which a
typing guest causes all the time. `holdFocus` could not help: the canvas was not in the page, so `focus()` did nothing until it
was back. That is why the timer "did not work" within 25 to 30 ms. Found by recording DOM mutations at each `focusout` in a mock
page test (`typing in the screen while the window list changes`: 3 of 105 keys arrived before the fix).

Fix: `quietData()` (reads `isSuccess` first, so `data` is only read when there is some) in both components; the list and the
dialogs have their own Suspense boundary inside `LiveScreen`, so no future suspend can hide the screen; and the controller
takes keys at document level (capture): while `hold` is on, the document has the focus, nothing else is focused and no dialog
is open, a key that finds the body is the screen's: it is sent (even if the canvas can't take the focus right then) and the
focus is taken back, at once in a microtask on `focusout` and by timer as before. Releases of keys that were sent go out
wherever they come up. The harness page never had a Suspense around the viewer, hence no loss there.

## 2026-12-17: ansible_local with one file in a provisioning path that did not exist failed to start

- Symptom (rpm_fedora, rpm_rocky9): "start: fork/exec /usr/bin/ansible-playbook: not a directory".
- Cause: the upload of an `ansible_local` that holds one file (`play.yml`) is a one-file tar. `InspectTar` classes it as a
  file, where `Contents` (which `PutUpload` forces for ansible) is ignored, and the agent's unpacker writes a file AS the
  destination unless that ends in a slash or is a directory. So `/vagrant/…` became the playbook, and the job's working
  directory was a file; the kernel's message names the program, not the directory. Only ansible passes
  `forceContents`; it has a single upload (inventory, roles, galaxy file and vault are paths inside it), so no other
  upload of ours has the shape. The file provisioner (`forceContents` false) keeps Vagrant's `cp` meaning: a file goes AS
  the destination unless it is a directory or ends in a slash (test `TestFileProvisionerOneFileKeepsItsDestination`).
- Fix in the daemon, so that older agents work: `Runner.PutUpload` adds "/" to the destination when the caller forces
  contents and the upload is one file. The agent now also says which directory is wrong: a job whose `dir` is missing or
  is a file fails with "the working directory X is a file, not a directory" / "does not exist" (Linux and Windows), and an
  upload into a path that is a file says "X exists and is a file, not a directory: remove it or choose another
  destination" and leaves the file alone (an earlier run's file is never deleted).
- The fake agent (`incustest`) now models what uploads make (files and directories per instance, `Path`, `PutPath`) and
  fails a job whose directory is a file, so the old behaviour fails in the runner tests. Tests: provisioner
  (`TestAnsibleWithOneFileUploadMakesTheProvisioningDirectory`, the existing ansible test now expects the slash) and
  guest (`TestUnpackFileIntoANewDirectoryAndOverAFile`, `TestJobWorkingDirectoryErrorsNameTheDirectory`). Both new
  runner tests fail without the daemon change. The agent changes need a rebuilt embedded agent (`make agent`) to ship.

## 2026-12-17: First runs of the rpm_* scenarios, and a package replaced under a queued run

- All eight rpm_* scenarios (Fedora 45, Rocky 9/10, Alma 9/10, CentOS Stream 9/10, openSUSE Tumbleweed, the Incus
  "cloud" images) passed every row except `ansible_local with install`: 12 of 13 rows (16 of 17 with the desktop rows on
  Fedora). Same error on all eight: `start: fork/exec /usr/bin/ansible-playbook: not a directory`. That is the job's
  working directory, not the program: an upload of one file (the playbook) with a `provisioning_path` that does not
  exist yet is written AS that path (`InspectTar` says KindFile, which ignores "contents"; `unpacker.file` writes to
  `dest` when there is no trailing slash), and the job then runs with a file as its directory. Not the distribution,
  not the test. The scenario stays red until the product is fixed.
- The message the table shows for a failed row is the tail of the output, which can be a package manager's "Complete!"
  and not the error; the daemon log in the same report has the real error.
- A package copied over `build/e2e/pkg` while a run was queued would have been tested without anyone noticing.
  `Podman.Up` now logs the package's sha256 and build time first, and refuses to go on when the image's label
  (sha256 of the package and the Containerfile) is not the one of the package it logged.

## 2026-12-17: first run on a real Windows Server 2025 (steps 1 to 8 of the first-run list)

- Setting: a Windows Server 2025 VM (Incus 7.7, virtio-win 0.1.285) in the development distribution under WSL. Two traps
  that looked like Windows faults: (a) the WSL distribution is terminated about 15 s after its last `wsl.exe` session
  ends, which powers off every VM in it; incusd then autostarts the VM on the next call, so Windows "reboots" (Kernel-Power
  41). Keep one session open while measuring. (b) the guests have no network on purpose (public image password).
- The Incus agent on Windows goes deaf (TLS handshake on vsock 8443 times out, a bare connect still succeeds) after about
  one in twenty `incus exec` starts: the viosock lost-wakeup in `accept()`, upstream issue 1684 / PR 1685 (fixed in tag
  mm327, 3 Dec 2026; ours is older). Evidence: a guest listener of ours on other ports answered through every stall; an
  unused port got ECONNRESET at once (driver alive); guest-to-host connects (500 in 0.4 s, one held 300 s) were unaffected;
  one exec session of 420 s and 64 MiB each way were fine. Restarting the `Incus-Agent` service revives it; restarting
  VirtioSocketWSP does not; `pnputil /restart-device` is refused (reboot pending). Raw vsock connect is not a health check:
  use a TLS handshake plus `GET /1.0`. Decision: see the design page (one long session per Windows machine).
- Real bugs in our code, found by running it: (1) `NetLocalGroupAddMembers` level 3 with `.\name` answered error 1387
  for an account that existed: the member is now given as a SID (level 0). (2) `LsaLogonUser` for the S4U token answered
  STATUS_INVALID_PARAMETER (0xc000000d) because the two strings of `MSV1_0_S4U_LOGON` were separate allocations: the
  request must be one buffer (`s4uLogonBuffer`, test `TestS4ULogonBufferIsOneBuffer`; a variant test on the VM showed
  absolute and relative pointers both work in one buffer). (3) a non-administrator is refused a batch logon
  (STATUS_LOGON_TYPE_NOT_GRANTED 0xc000015b), so the token falls back to a network-type logon (what OpenSSH for Windows
  does for local accounts). Unit tests cannot cover (2) and (3) beyond the buffer layout: no fake of LSA exists.
- Worked on first contact: the service (auto start, restart actions), install over the running agent (rename trick, no
  `.old` left), `version --json`, the ACL of `run` (SYSTEM and Administrators only; a non-administrator gets WSAEACCES,
  an administrator connects), `connect` through `incus exec` (stdin/stdout intact), user creation, jobs as SYSTEM and as
  the user (PowerShell and cmd), Japanese output, exit status 3, stderr, 10 MB of output, a process started by a job
  surviving it, cancel of `Start-Sleep 600` (gone within a second), and the host's `WriteFile` creating missing parent
  directories on a Windows guest through the real Incus.

## 2026-12-17: keys lost in chain_clipboard: how the guest was cleared and the page found

What was seen: `page_type(p, "guest-secret-1")` into a GTK 4 entry arrived as "guest-ecret1" or "gues-ecret-1"; on the old
package 17 of 32 rounds of a cut of the scenario were wrong, always in the field itself (the paste carried it faithfully).

How it was found (the method is worth keeping, nothing was added to the product: no key log, not behind a variable either,
those are passwords):
- Guest side, from outside: run the program as `WAYLAND_DEBUG=client zenity ...` and read `wl_keyboard.key` and the
  `text_input` events from its own log. The lost keys never arrive as `wl_keyboard.key`; the serials are contiguous; there are
  no commit_string or preedit events. So the loss is before the compositor, not in GTK or the input method.
- A lost release makes the next press of the same key vanish (the dedupe in `Seat.key` takes a press of a key that is down
  for a viewer's auto-repeat). That is how a second "s" and a second "-" go missing: the signature of the page losing whole
  down/up events, not of the guest.
- Guest cleared by tests that need no browser: `TestKeysArriveWhole` (spiceserver, random order, toggling text input),
  `TestPodmanKeysArriveWhole`, `...IntoANewProgram`, `...ViaDesktop`, `...ViaDesktopCopyPaste` (compositor, GTK 4 entry, the
  whole agent chain, gaps 0 to 10 ms, the guest starved to 0.5 CPU with 3 busy loops): 0 wrong lines in more than 300.
  `TestPodmanKeysFromABrowser` (real Chromium, the harness page, the real desktop in podman): 150 lines, 0 wrong. These guard
  against a regression of the guest side; none of them fails on the page's fault, which is in the page's own tests.
- Browser side, from outside the page: a copy of the e2e browser driver that records websocket `framesent`, window-capture
  `keydown/keyup/focusin/focusout/blur` with `target`, `relatedTarget` and `activeElement`, the stack of every
  `HTMLElement.focus/blur` call, and the HTTP requests. It showed 141 `blur` of `TEXTAREA.screen-ime` in one scenario with
  relatedTarget none, `activeElement` BODY and no script call, about every 95 ms, and every key in the 25 to 30 ms until
  `holdFocus` retook the focus had `target=BODY`: outside the viewer's listeners, never sent. See the entry above for why
  the focus went (a Suspense fallback hid the panel).
- Why the harness page never showed it: no Suspense boundary around the viewer.

Evidence for the fix: the same scenario, 4 x 16 rounds on a package built from the fixed tree (the daemon in the container
checked by hash): 64 of 64 right, 0 focus drops, 0 key events on BODY (before: 17 of 32 wrong, 141 drops). The original `chain_clipboard`, 20 runs on the same package: 20 of 20 passed. The page makes no
request loop: `GET .../desktop/windows` follows window changes (about 1.7 a second over a scenario that launches a program every
second, about 0.5 per typed line); the rest is on timers of 5 s or more.

For a person typing fast: they could lose the same keys on the old page (everything typed while the focus was off the viewer),
not repeat them; the loss was tied to window changes, not to speed. Nothing in the guest repeats or drops keys other than the
dedupe above, which is a consequence of a lost release.

A mistake of mine, kept so it isn't repeated: building a private copy of the tree, a symlink `build -> ../../build` stayed
in place (the `rm` was refused) and my copy of an older package overwrote the shared `build/e2e/pkg/*.deb` during the
queue. Build private roots from `tar` of the tree and check with `readlink` that nothing in it points into the shared `build/`
before writing.

## 2026-12-17: one long session per Windows machine (design and what the tests showed)

- Why: the Incus agent of a Windows guest goes deaf after about one in twenty new connections (previous entry), and every
  `incus exec` and file call is one. A daemon that makes an exec per HTTP connection to our agent breaks a Windows machine
  within minutes. Decision (coordinator, after measurements on the real VM): `incus-provision-agent mux`, started by one exec,
  carries all requests as streams (`internal/agent/mux`); the Linux path is unchanged unless `INCUS_PROVISION_AGENT_MUX=on`.
- Protocol choices: own framing (not HTTP/2) because our streams are byte pipes (event streams, uploads, the later terminal);
  hello with a nonce the guest must echo, the machine id and boot id; unknown frame types are skipped unless the critical
  bit is set; per-stream credit (256 KiB) so that a stuck reader holds up only its own stream; control frames before data and
  one 32 KiB frame per stream in turn so a typing terminal waits at most one frame (test: stuck reader + 1 GiB copy + typing,
  race detector, worst round trip a few milliseconds); the guest's frames are bounded in length, stream count and credit.
- Found by the tests: `validInfo` copies the agent's Info field by field and dropped the new `Capabilities`; the client then
  believed the agent had no session support after its first call and went back to an exec per call
  (`TestWindowsMachineDoesNotStallTheIncusAgent` failed with 21 execs). Unknown fields must be added to the copy.
- The model of the stall (`incustest.StallWindowsAgentAfter`, and `incusAgentModel` in the host tests) makes the
  regression visible: the exec-per-connection client stalls at the 21st exec, the session client does 100 calls over 1 exec.
- Recovery: the guest's watchdog (agent service) restarts the `Incus-Agent` service when no session has been connected for 90 s
  (3 times at most; pauses 3 and 6 minutes; never with a session, after a goodbye "stopped"/"halting", or while another
  program runs through the Incus agent; off with a file or an environment variable); the host's retry times (5, 35, 105,
  285, 645 s) follow the restarts (`TestMuxRetryMatchesTheWatchdog`).
- A restart of the daemon, or a lost session, still costs one exec start and has the same chance of leaving the Incus
  agent deaf; the watchdog turns that into a delay of a minute or two instead of a machine restart. Not covered: terminals
  and the engine's reads of a running Windows VM through incusd (both with DAEMON).


## 2026-12-17: the engine no longer reads a running Windows machine's state from Incus

- Why: on a real Windows Server 2025 VM the Incus agent in the guest stops answering after about one in twenty new
  connections to it (a lost wake-up in the virtio socket driver), and every read of an instance's live state
  (`recursion=2` list, `GetInstanceFull`, `/state`) makes incusd connect to it. The engine reads Incus all the time
  (every full read, every refresh after an event), so it caused the stall.
- What was done: `incus.WithoutGuestContact` (`internal/incus/quiet.go`) wraps the API under the engine. A running
  Windows machine (`image.os` windows in the expanded config, status Running) is read with `recursion=1` (new API calls
  `ListInstancesLight`, `GetInstanceLight`, `ListInstancesFullExcept`; the last is a request with a `name ne` filter,
  made by hand because the client's own filter can only say "equals"). The OS of an instance is learned from a light
  read (every full list starts with one; one instance costs one light read the first time). Everything else reads as
  before. The engine then fills the missing `State` from our own agent's `/v1/info` interfaces (`winstate.go`), which
  costs no new exec once the agent's session is up, and keeps the previous addresses when the agent doesn't answer.
  `NewAgentProvider` reads the image with a light read too. The engine's `Close` tells the agents' sessions that the
  daemon is stopping on purpose (`host.Manager.Shutdown(mux.ByeRestart, ...)`, through an optional interface).
- Not changed: the terminal of a Windows machine still uses `Incus.Exec` (one exec per terminal), until the agent
  offers a stream; the agent's periodic version check skips Windows machines.
- Evidence: `TestARunningWindowsMachineIsNeverReadWithItsState` (`StallWindowsAgentAfter(3)`, 6 refreshes and the
  resyncs, no contact, not deaf, addresses still known) fails without the wrapper with 9 contacts and a deaf agent.
  The real request of `ListInstancesFullExcept` is only unit-tested (its query), not run against Incus.

## 2026-12-17: Enter in the apps search did nothing while the list loaded

`AppLauncher` started `shown()[0]` on Enter, so Enter before the first answer (or while the text in the box was ahead of
the list asked for) did nothing, or started the first app of an older list (narrowed here, not by the guest's ranking).
Now the Enter is kept as the text it was pressed for, and carried out when the answer for exactly that text is there and
nothing is being fetched; typing on, closing, picking, an error or an empty answer drop it. Tests: vitest with a held
answer, and a mock page test with `apps_delay_ms`.

- Found by `INCUS_PROVISION_AGENT_MUX=on make e2e-podman` on a real Incus (scenario `agent_replacement`): over the
  session `Ensure` took the agent's `exe_sha256` for the installed file's hash. That is the hash of the program the
  running process was started from, so a file replaced under a running agent (an upgrade not yet restarted, a person's
  change) looked current and was never put back; the old `version --json` exec read the file. `Info` now carries
  `install_path` and `installed_sha256` (the file at the install path now, cached by size and time) and
  `installedHash` uses them (`TestInstalledHashOverTheSessionIsTheFileNotTheProcess` fails without it; the fake has
  `World.ReplaceAgentFile`). Lesson: anything the old per-exec probes read from the disk must be read from the disk
  again, not from the running process, when it moves onto the session.

## 2026-12-17: two tests that failed once in the whole-repo race run

- `TestAnAgentThatCannotSearchOrSwitchSaysSo` ("Incus is not available: not connected yet" right after `r.restart()`):
  both the test rig and the engine. `WaitSynced` returned as soon as the cache was stored, but the engine announces
  "connected" when the full read ends, a moment later (forwards are restored in between), and `requireReady` answers
  the 503-class "not connected yet" until then. Product: that 503 is what the page and the CLI retry, and it is what a
  person can see for a moment after a daemon start; it is not an error. Fix: `WaitSynced` now waits for the cache AND the
  connection, which is what every rig that restarts wants. 200 runs under CPU load with `-race`: no failure.
- `TestWaitStill` ("a new window was not seen: true 5 (was 5)"): the test opened a window through the engine and went on
  to `WaitStill` at once; the screen had been still for longer than the wait, and the window is drawn later, so the old
  picture satisfied the wait. The same thing happened to a client: it acts and waits for a still picture, but the old
  picture's stillness (since before the action) was counted. Product fix: `Session` records the time of the client's
  last action (input steps, launching, switching, closing, arranging windows) and `WaitStill` counts stillness from the
  later of the last change and the last action (`mcpscreen/session.go`, `actions.go`, `apps.go`, `capture.go`); the test
  waits for the change first. `TestStillnessIsCountedFromTheLastAction` fails without the change (returned after 5 us
  with 705 ms of "stillness"). Documented in docs/mcp.md (screen_do, and `screen.wait_still` counts the same way);
  200 runs of both under load with `-race`: no failure.

- Terminal over the session (2026-12-17): a terminal started with `Incus.Exec` is one more connection to the Windows Incus
  agent and brings the stall back, so the session has a second target, `shell` (`api/shell.go`, `host.Client.OpenShell`,
  `guest/shell.go`, ConPTY in `guest/terminal_windows.go`, a pty in `guest/terminal_linux.go`). Found while testing: a
  refusal answered and then closed with a stream reset lost the answer (a reset drops what the peer has not read), so the
  guest half-closes and waits for the host's close; and control frames overtaking data is fine only because the writer
  has already taken the data frame when the slot empties (reset after a reply arrives after the reply).
- Review fixes in the mux (GUEST): one pending pong, a cap on the control queue, a write that makes no progress for
  PingTimeout ends the session (a peer that pings but doesn't read held the writer for ever), a retired session after an
  install (`Client.RetireSession`: new calls get a new session at once, the old one says goodbye when its last stream is
  done), credit in int64, MinMaxFrame 512, the client ends the session before its 32-bit stream ids can wrap.
- chain_session over the mux failed once with a 409 on `GET .../desktop/windows` right after the machine halted: the
  daemon answers 409 (code screen_unavailable) for a poll made after the machine stopped or while its agent can't be
  reached (`desktopTargetOf`, `desktopAgent`); the page's list says "can't be updated now ... asked again by itself" and
  stops when the screen ends. It is a race between the page's poll and the end of the screen, not a transport fault.

## 2026-12-17: a Windows machine's terminal over the agent's session

- Each terminal through `Incus.Exec` was a new connection to the machine's Incus agent, which stops answering after a
  few dozen of them on Windows. `windowsTerminal` now opens the shell over the daemon's one session to the machine's
  agent when the client offers it (`incus.ShellAgent`, `host.Client.OpenShell`), and pumps the stream to it: keystrokes
  in, output back, resize, the shell's exit status. A client that leaves ends the shell and that is not an error; a
  lost session is an error (the machine stopped), not an exit status. `ErrShellUnsupported` (no session for this
  client, an agent without "shell/1") falls back to the exec as before; any other failure, including the stall, is
  reported and does NOT fall back, because a new exec is what brings the stall back. Linux terminals still use the exec.
- Test: `TestAWindowsTerminalRunsOverTheSessionNotAnExec` (typing, resize, exit, client leaving, lost session, zero
  contacts with the machine's Incus agent, not deaf with `StallWindowsAgentAfter(3)`); with the session path disabled
  it fails (the fake has no exec handler for it). The ConPTY half is the WINDOWS owner's and not run on a real VM yet.

## 2026-12-17: a locked form after an operation ended (a stale list overwrote the stream)

`layout.spec.ts` "long names stay inside their containers" failed 6 of 40 times with the machine loaded (18 of 40 with four
workers sharing the mock, which is not valid): after DELETE of the operation and a page load the snapshot form stayed
disabled ("busy with another operation"). The mock said the operation was `cancelled` and no machine had one, and a reload
unlocked the form, so the page had the old state. The page fills `environments` from `GET /environments` and from the
`/events` stream (snapshot, environment, operation events, which write the same cache). A request answered before the
operation ended can arrive after the stream delivered its end, and then overwrote it (TanStack Query does not drop an
in-flight fetch when `setQueryData` is called). A real daemon has the same window.

Fix (`fetchUnlessFed` in `api/state.ts`, used by the environments, running operations and single operation queries): the
stream counts what it writes into a list; a fetch that finds the count changed returns what the stream left in the cache. It
loses nothing, because each connection starts with a full snapshot and later changes are delivered in order; when the stream
is down at that moment the answer wins and the reconnect's snapshot settles it. The other queries fed by the stream
(snapshots, boxes, MCP sessions, web terminals) are invalidated by events, which cancels and restarts an in-flight fetch, so
they don't have the gap. An answer that carries a revision (an ETag or a counter on the environment list and the operations)
that the events also carry would order the two sources exactly and make the counter unnecessary: cleaner later, no API change
now. Tests: `tests/fetchunlessfed.test.ts` (8) and `e2e/stalelist.spec.ts` with the mock option `list_delay_ms`.

## 2026-12-17: the end of a script's output could be lost, and an upgrade test that waited for an answer

- `TestAMisbehavingProcessEndsTheCallNotTheDaemon` failed once in a whole-repo `-race` run: no word on how the
  script process ended. That path (the process is gone before it has taken the script) didn't ask. Repeating the
  test under load then showed two older faults in `internal/mcpscript/proc.go`:
  - the process's standard error was read while `exec` was still copying it (a data race);
  - the worker's messages were read from `cmd.StdoutPipe()` while `cmd.Wait` ran in a goroutine from the start.
    `Wait` closes that pipe when the process ends, so what it said last was lost if it had not been read yet: a
    script that had finished was reported as crashed, or without the end of its output. Now the pipe is our own
    and is closed when the call ends. `TestTheLastWordsOfAProcessThatEndsAtOnceArrive` failed in 7 of 24 test
    processes run at once with the old code, in none of 8 (25 repeats each) with the new. On an idle machine the
    old code passes it too: run it under load.
- `packaging/deb/test-upgrade-env.sh` stood still for 15 minutes: `config.yaml` is a conffile, the test edits it,
  and 0.2.0 is the first version that ships a changed one, so dpkg asked which to keep. That is right for a person
  (the default keeps theirs). The test now gives the answer (`--force-confdef --force-confold`), has an empty
  standard input and a time limit; `docs/install.md` says how to upgrade unattended.

- First run of the session tool on the real Windows machine (2026-12-17): `ensure failed: invalid reply from guest agent: bad
  MTU`. Windows reports the MTU of its loopback pseudo interface as 4294967295, and `host.validInterfaces` refused values
  above 1 MiB, so every `Info` of a Windows machine was an invalid reply. The MTU is only for display: the guest now
  reports 0 for values that mean nothing, and the host takes such a value as 0 instead of refusing the reply
  (`TestInfoWithAWindowsLoopbackMTUIsAccepted`, `TestReportedMTUHasNoMeaninglessValues`). Lesson: a validation of an
  untrusted guest's reply must refuse what is dangerous, not what is odd; the odd field is dropped.
- chain_session over the mux: 3 of 3 runs failed with the 409 on `GET .../desktop/windows` after `halt(e)`, with
  one exec per call 0 of 3 failed with it (one failed for another reason, `page_screen` "Element is not attached to the
  DOM" at chain.star:65, an old flake); with `page_allow` for that 409 in the scenario, 3 of 3 pass over the mux. agent_replacement passes 3 of 3 both ways.

## 2026-12-17: The old whole-chain tests are removed

chain_terminal_tabs, agent_upgrade and chain_mcp each passed 10 of 10 on a real Incus in rootless podman, run from the
frozen tree's own package (sha256 df10bcd8..., built 05:19) and runner, one run per lock hold (3m, 27m, 14m). With that,
`test/screen/incus.sh`, `test/screen/incus/`, `web/e2e-incus/` and `web/playwright.incus.config.ts` were removed, with
their mentions in `web/tsconfig.test.json`, `test/incus/run.sh` and TODO.md. Older entries still name them: they say what
was true then.

- Real Windows Server 2025 (virtio-win viosock 0.1.285), 2026-12-17, three more bugs only the machine showed:
  (1) `Info.Capabilities` was written in two places and the one in `info.go` had missed `shell/1` (a gofmt-aligned
  line my scripted edit did not match), so no terminal was ever offered; both now come from `guest.Capabilities()`
  (`TestInfoAndVersionReportTheSameCapabilities`, `TestShellOpensAfterTheClientHasSeenTheCapabilities`).
  (2) The ConPTY child inherited the standard handles of the session program (the pipes to the host): PowerShell's
  prompt was written into the session's byte stream ("PS C:\Users..." read as a frame header, length 0x6573555c) and
  ended the session, and the shell could also have read the host's frames from its stdin. The child is now created while
  the process's standard handles are empty (`withoutStdHandles`), as in a service where ConPTY is known to work. Fixed,
  then verified: whoami as the user, resize, 3000 lines, `exit 5` gives status 5 and EOF, Close gives EOF at once.
  (3) bad MTU (see above).
  Measured: 20 forced session losses twice: a lost session is replaced in 66 ms to 3 s (the next call's exec start); one
  in about 20 of those starts left the Incus agent deaf (as in the cause analysis), and the guest's watchdog brought it
  back after 43 s (restart after the 90 s grace of a session that had been up shorter) or 2 min 2 s; 4 induced stalls
  (deaf after 2, 9, 22 and 30 `incus exec`s) recovered after 1 min 58 s to 1 min 59 s each, with the open session working
  throughout. A 6 MiB random file through the session arrived with the same SHA-256.

## 2026-12-17: Review of the terminal code by an adversary (Linux run, Windows read)

Four faults with failing tests, all fixed: (1) `serveShell` could not see the host close the stream while it was
blocked in `term.Write` (a paste into a program that reads nothing), so the shell, its process group and a stream slot
stayed for the life of the session, and after 32 of them every open was refused: the stream is now read by its own
goroutine and `mux.Stream.Done()` tells it about a reset; (2) `master.Fd()` puts a pty master in blocking mode, so a
blocked `Read` ignored `Close` (the file left Go's poller): `SyscallConn().Control` is used instead; (3) Close sent
only SIGHUP, and a shell that ignored it (`trap '' HUP; exec sleep 100`) survived: SIGKILL after 2 s; also the
shell's background jobs, which have groups of their own and which dash does not hang up, were left (found by the
"Close leaves no child" test): the whole session is signalled via /proc; (4) a descriptor without close-on-exec in the
`mux` process reached the shell: `CLOSE_RANGE_CLOEXEC` before the start. Also: the pty is chowned/chmoded before it is
unlocked and a failing chown fails the terminal; a Windows terminal needs its job object (no silent downgrade); at most
8 terminals per session on both sides; the host closes the stream and gives the place back when the shell ended;
bounded empty messages; a resize of the wrong size is refused. Windows parts are reasoned from reading only:
nothing of this ran on the machine.

## 2026-12-17: "Element is not attached to the DOM" in chain_session: the page replaces the screen's canvas

- Failure seen without the agent mux (1 of 3): `page_screen()` at `chain.star:65`, `locator.scrollIntoViewIfNeeded: Element is
  not attached to the DOM`, in the second browser that takes the desktop over. Two causes, one in each half.
- The driver counted, checked visibility and then acted, with no retry: a re-render in between threw. It now looks the
  canvas up again (`isDetached` in `test/browser/backend.mjs`, test `backend.test.mjs`).
- The page does replace the canvas. Every page of the driver now runs a MutationObserver (`watchCanvas`) and
  `page_screen`/`page_screen_info` return `replaced` (removals of a canvas that showed a picture) and `reattached`;
  `page_canvas_events` lists them. In 20 real runs of chain_session every `open_desktop` had 4 to 14 removals: the whole
  `section.screen-panel` (with its canvas) leaves `div.screen-tab` and comes back about 100 ms later, even after the
  picture is there (`picture=true`). A person sees a flash and loses the keyboard focus and clicks made in between.
- Reproduced in the mock web UI without a daemon: `web/e2e/screen-canvas-stays.spec.ts` (fails until the page is fixed):
  with the list of screens answering slowly, an operation on the machine while the screen is open (installing D-Bus)
  takes the panel out for about 200 ms. Reason, from reading: the list's query key contains the machine's state, agent
  and operation (`useScreens`, `web/src/api/queries.ts:146`), so a change makes a query with no data, and
  `info={info(ph.kind)}` is read inside the `<Suspense>` around `LiveScreen` (`web/src/pages/machine/ScreenTab.tsx:201-218`),
  which then shows its fallback in place of the whole screen.
- With the agent mux off, `chain_session` also fails at its end: the 409 on `GET /desktop/windows` that it expects
  (`page_allow`) only comes with the mux ("which never happened", 20 of 20 here); that is that scenario's own design.

## 2026-12-17: Allowed but not required, and the driver's pieces for the tab scenario

- `page_allow(..., required=False, why=...)`: what a page may do (a 409 that comes only when a poll lands in the seconds
  of a halt) without the scenario failing when it does not. The reason is mandatory; the default is unchanged (an
  expectation that never comes true fails). chain_session uses it for `GET /desktop/windows` 409, so it passes with and
  without the agent mux. Test: `TestAnOptionalAllowanceNeedsNoOccurrence`.
- For a scenario that switches the machine page's tabs: `page_key_down`/`page_key_up` (a modifier held across a switch),
  `page_sockets` and `session` in `page_screen_info` (the id in `/screens/<id>/channel`, never the ticket: whether the
  page kept its connection or made a new one). Tests in `test/browser/backend.test.mjs`.

## 2026-12-17: the Screen tab is kept like the terminal, no query can take an open screen out of the page, and an idle screen closes itself

- **Why the Screen tab was "inconsistent".** `Machine.tsx` kept the terminal (`terminalOf`, hidden with `hidden`) but mounted
  the Screen tab inside a `<Match>`, so a switch unmounted `LiveScreen`, whose `onCleanup` closes the session. Both tabs now
  go through one helper (`kept(id)`); `ScreenTab` and `LiveScreen` take `active`. Leaving the machine's page, or going to
  another machine (the `keyed` `Show`), still ends the session.
- **A hidden screen is a screen that takes nothing.** `ScreenController.setActive(false)`: `releaseAll()` first (while still
  active, so the release reaches the machine: held keys, modifiers and mouse buttons), end a composition, `hold = false`,
  clear the resize timer, leave full screen and pointer lock, blur the canvas; then no key, mouse, size request, clipboard
  read or write, window poll or focus move until `setActive(true)`, which fits once and writes a guest text that waited.
  `layout()` does nothing while hidden (the box is 0x0, and "scale to fit" must not divide by it; `displaySize` already
  returned the guest size for a box under 1 px). The viewer keeps reading and drawing, so the picture is current on return.
- **The nine removals in 0.8 s (HARNESS's finding) are one cause, from reading plus the mock test.** `useScreens` has the
  machine's state, agent and operation in its query key. During `up` those change several times (starting, agent connects,
  the operation begins and ends, each live event), and every change makes a query with no data. `ScreenTab` read `.data`
  inside the `<Suspense>` that exists only for the lazy viewer, so each one showed the "Loading the viewer" fallback in place
  of the whole screen until the list answered. Fix at the root: `api/query.ts` wraps `useQuery` so that `data` is
  `undefined` while the query is pending instead of suspending (all the app's queries import it, none suspends any more),
  and `useScreens` keeps the previous answer as placeholder only for the same environment AND machine. Tests:
  `web/e2e/screen-canvas-stays.spec.ts` (HARNESS's, plus an operation, a stream reconnect, slow lists, typing, tab
  switches, and the terminal): fail on the old code (checked by putting the old code back), pass now.
- **Idle disconnect replaces the Disconnect button.** After `screenIdle.closeAfterMs` (10 minutes, the daemon's grace for a
  left terminal) out of sight (another tab, or `visibilitychange` hidden) the page closes the session in the orderly way and
  reopens the same kind when it is in sight again, with fit and clipboard as they were, without `take_over`. It compares
  `Date.now()` with when the screen left sight, so throttled timers and a sleeping laptop count. If somebody else has the
  screen, the in-use notice; if the desktop was stopped meanwhile or the screen isn't available, the chooser with a line
  saying why. The API has no "open only if running": the page asks for a fresh list first, so the window between that list
  and the open request remains (told to the coordinator; nothing added to the API).
- **A desktop starts with "Resize the machine's screen"** (the user first asked for the console, then corrected it). With
  `fit=resize` the picture is scaled to the area in every case (`displaySize`), so a guest that can't resize is never cut
  off; the size is asked for once the window settles, never under 640x480 (scaled instead), and a picture that is the
  area's size or one pixel less (made even) is drawn 1:1.
- **Tests that relied on removed things:** `Disconnect` (layout, shots, screen, windows, a11y, daemon, `chain_terminal_gui`)
  now reload the page, which closes the session as it goes; `getByText("Connected")` and `.desktop-hint` matched the kept,
  hidden copy too (`exact`, `:visible`).

## 2026-12-17: every keyboard layout of xkeyboard-config

- **What was wrong.** A desktop had two layouts, `us` and `jp`, as two 65 KB keymap texts in the agent, a fixed table of which
  key is which modifier (`modOfKey`: right Alt was always Mod1, so AltGr could not be level three), and the names `us`/`jp`
  written into the API enum, the agent's validation, the daemon, the MCP typing (`strokeFor`/`usPunct`) and the scripts'
  `screen_type`. A German, French or Swiss keyboard was impossible, and a person who asked for `de` got an error.
- **What now.** Every layout and variant of xkeyboard-config 2.42 from `evdev.xml` and `evdev.extras.xml` (737 compile; the
  `custom` placeholder does not and is left out), by xkb's own name (`de(nodeadkeys)`). One table, `internal/kblayouts`
  (names, descriptions, ISO 639-3 and -1 languages, countries, the extras flag), serves `GET /keyboard-layouts`, the API
  validation (field `/keymap`, a name that is no layout is refused) and the agent. The page has no list of its own.
- **The oracle is libxkbcommon, run once in a container.** `scripts/xkb/gen.sh` installs the Debian package versions pinned in
  `scripts/xkb/versions` (image digest, `libxkbcommon-tools`, `xkb-data`, the checksum of the package's md5sums) and runs
  `dump.py`, which compiles every layout (`xkbcli compile-keymap`, model `pc105`) and, with libxkbcommon through ctypes,
  records for every key, group and level the keysym and the modifier mask that gives it, and what each modifier key does when
  pressed, released, pressed, released. `scripts/xkb/encode` writes `keymaps.bin` and the table. The guest has no xkb parser and
  needs no `xkb-data`: the compositor sends the keymap text (rebuilt from the data) to clients and keeps the modifier state
  itself, from the per-layout effects of the keys (`keymaps.ModState`: set, lock, latch with "again" cancel or lock).
- **Size.** 545 KB for 737 layouts, one raw deflate stream per 16 layouts (the symbols as an edit script against the US ones,
  the key rows as deltas against the US rows, the other sections shared), and only the block of the layout in use is
  inflated. The agent grows by 0.55 MB for each architecture (amd64 10.84 to 11.39 MB, arm64 10.09 to 10.62 MB, stripped; gzip -9
  +0.53 MB; xz -9 +0.53 MB), the daemon links the data too (the MCP typing) and grows the same. The old `us.xkb`/`jp.xkb`
  are gone. Not 600 texts of 65 KB (that would be 40 MB raw).
- **Tests.** `keymaps_test.go`: for every one of the 737 layouts the rebuilt text has the sha256 libxkbcommon's had, the rows
  have its hash, the braces are balanced, and replaying every modifier key through `ModState` gives the snapshots of the
  oracle (depressed, latched, locked); every level that needs only modifier keys is reached by holding keys whose state is
  exactly the row's mask. Two braille layouts had keypad rows that no mask reproduces (libxkbcommon says the level in a state
  that is not a plain mask); `dump.py` drops those rows and lists them.
- **Non-Latin layouts get `us` as a second group** (268 of 737 have fewer than 20 Latin letters: `layout,us`, `variant,`), as a
  desktop's usual `ru,us`. No keymap has a group switch key; the group is only used by the compositor for typing Latin letters.
  GTK 4, GTK 3, Qt 6 and foot all find Ctrl+A / Ctrl+C on a key of a Russian, Greek, Arabic, Hebrew or Thai layout through that second group
  (`podman_layouts_test.go`: `TestPodmanNonLatinShortcutsInTextFields`, `TestPodmanLayoutsInFoot`).
- **AltGr and the others.** The modifier masks come from the layout: AltGr is Mod5 (level three) in most layouts and Mod1
  (Alt) in the 149 that bind right Alt as plain Alt (us). Caps Lock and Num Lock lock, the key stays "depressed" while held, and
  a second press unlocks on release; a few layouts have latching or latch-to-lock dead/shift keys. A change of layout keeps the
  held keys (their modifiers are put into the new layout's state; a held right Alt is Mod5 on `de`, Mod1 on `us`, none is
  stuck after the release) and the locks (`TestModifiersFollowTheLayout`).
- **Typing from a client** (`mcpscreen.strokeFor`, `screen_type`) uses the active layout: the first group's stroke with the
  fewest modifiers, the modifier keys of the layout (`ModKeys` among the keys the viewer has), so AltGr for `@` on `de`.
  A character that needs a lock, a second group (Latin on `ru`) or a dead key is committed as text as before on a desktop
  and refused by name on a console. Before, this table was a US table plus a refusal for every punctuation mark on `jp`.
- **Dead keys.** The keymaps carry them (keysym `dead_acute`) and the programs compose. GTK has compose sequences of its own,
  Qt and foot read the locale's Compose file of libx11 (`libx11-data`); the test image has it, and with `LANG=C.UTF-8` all
  three composed `´`+`e` into `é`, on `de`, `fr`, `us(intl)`, `br`, `cz`. Without that file a program types the dead key's own
  character; the agent does not need it and does not install it.
- **Default from the locale.** `kblayouts.ForLocale`: `de_CH` gives `ch`, `ja_JP` gives `jp`, `pt_BR` gives `br`, Latin American
  Spanish gives `latam`, `C`, `POSIX` and unknown languages give `us`. The guest uses it when a request names no layout (the
  request's locale, else the machine's); a request without a layout leaves a running desktop's layout alone (it used to put
  it back to `us`).
- **Older agents.** `CapKeymaps = "keymaps/1"`. The daemon refuses a layout other than `us`/`jp` for an agent without it,
  naming `/keymap` ("the agent in this machine is older ..."); a desktop that runs from before the update says the same
  when asked for a new layout. The fake agent has a switch for it (`World.OldKeymaps`).
- **Evidence in real programs** (podman, `TestPodmanLayoutsInTextFields` in GTK 4 (zenity), GTK 3 (yad), Qt 6 (lineedits), with
  the layout switched while the program runs; `TestPodmanLayoutsInFoot`): us, de (AltGr: `@ € { } ~ | \`, dead acute and
  circumflex), de(nodeadkeys), fr (AltGr and dead keys), us(intl) (dead acute, diaeresis, tilde, grave; AltGr letters), jp,
  ch, cz (the number row's letters and dead caron), ru, br (dead tilde), gr, kr (Latin and the Hangul/Hanja keys), all passing.
- **Not done / risk.** Windows browsers send AltGr as ControlLeft + AltRight; CLIENT filters the synthetic Ctrl in the page. The
  guest does not drop it, so a layout with AltGr as level three would see Ctrl+AltGr while it is held if the page does not.
  The keymap has no key to switch groups (the person uses the picker); the compositor sends group 0.
- **Follow-ups of the same day.** (a) `TestDragEndsWhenTheSourceClientGoes` failed under load: the test's `settleClients` ran
  100 round trips of the compositor's loop and stopped, but the compositor learns that a client went when it reads the closed
  socket, which with 8 busy loops can come later than that. Reproduced (`-race`, 8 spinning shells, 300 runs: 2 failures),
  the code was right and the test's wait was wrong; it waits by the clock now (up to 5 s) and passes 100 of 100 under the same
  load. (b) Negative control: `Layout.WithoutSecondGroup` (the keymap with no symbols in group 2) set with
  `Compositor.SetLayout`; `TestPodmanShortcutsFailWithoutTheSecondGroup` shows Ctrl+A and Ctrl+C do nothing on `ru` without
  the `us` group in each toolkit and foot, so the passing tests above prove something. (c) A desktop started again after a stop
  takes the layout it had (`keymap` file in the agent's state), before the request's locale, before the machine's.

## 2026-12-17: a machine that halts under an open request is not a server error

- **What was wrong.** On a real Incus (the chain_session runs, 25 of 25) the long poll of the window list
  (`GET .../desktop/windows?after=N&wait_ms=10000`), open when the machine was halted, ended with `500` and an ERROR line
  ("guest agent unreachable ... EOF (agent connect exited with status 143)"; over the mux "io: read/write on closed pipe").
  `desktopError` knew no case for `host.ErrUnreachable`, so it fell through to `wrap`. The connection is cut a moment after the
  stop was asked for and before the instance reads as stopped, so the cache still says running.
- **Decision.** `Engine.lostAgent` (`gone.go`) turns the loss of the agent connection (`ErrUnreachable`, EOF, a closed pipe) into
  `409 screen_unavailable` when the machine is leaving: it does not run, a stop was asked for or reported (`life`), it is
  restarting, or an Ensure replaced the agent in the last 5 s. A cut that nothing explains yet waits up to 2 s, after a re-read
  of the instance, for the answer; a machine that runs after that keeps the agent's error as it was (500 and the log line), so a
  real fault is not hidden behind "the machine stopped". A cancelled request gets its cancellation. All desktop, window, app,
  capture, keymap and stop calls go through `desktopErr`/`windowErr`; a terminal that ends this way is `terminalEnd` (the
  REST handler logs it as Info, not Warn). A first install of the agent (nothing recorded) does not count as a replacement.
  Connection errors are also no longer a `400` ("invalid") in `isRequestError`.
- **Fake and tests.** The fake agent's `WatchWindows` is cut when the instance stops or reboots, with the real error text. Tests
  (`gone_test.go`): halt, destroy and a guest that powers off by itself (no event) end the poll with the 409; a running machine keeps the
  agent's error; cancellation; an upgrade; a terminal. They fail with `lostAgent` made a no-op.

## 2026-12-17: The kept screen, the page's default size, and the runs from snapshots

- Runs now come from a snapshot of the tree (`build/freeze4`, `build/freeze5`: rsync without `build/`, `.tools` and
  `node_modules` hardlinked with `cp -al`), built and run there with `--out` in the main tree, so that others' edits do
  not change what is tested. Each run logs the package's sha256 first.
- With the page fix (the screen is kept across tabs, the canvas is never taken out) `replaced` and `reattached` were 0
  in every `open_desktop` of 100+ real opens, and `chain_screen_tabs` passed 20 of 20. The scenario's first run failed
  on its own mistake: it counted every WebSocket as a connection to the screen, and the Terminal tab opens one.
- The desktop now takes the size of the browser's area when a person opens it. chain_desktop assumed 1920x1080 (it now
  waits until page and daemon agree and then chooses "Scale to fit", since it tests a scaled picture), chain_box looked
  for the terminal link in a table that no longer holds it (the box page header does).
- chain_session failed 25 of 25 with a 500 and an ERROR line from `GET /desktop/windows` when the machine halted with the
  page's long poll open (the daemon did not map `host.ErrUnreachable`; with the mux the same, with a different
  message). After the daemon's fix (409 `screen_unavailable`, no ERROR line) it passes: 20 of 20 without the mux and
  5 of 5 with it, 0 ERROR lines about the window list.

## 2026-12-17: sidebar and box page, the layout picker, AltGr, and two test races

- **screen.spec "open the desktop" failed in every full run and passed alone.** It checked that Shift+Escape sends no key with
  `!/shift/i`, but the scripted SPICE server logs scancodes (`key down 0x2a`), so the filter never matched anything: the test
  passed only when the Shift event had not reached the server yet. It now looks for Escape's scancode (0x1). A filter written
  for a name cannot be checked against hex output; the same mistake is easy to repeat in the other `events()` filters.
- **flows "empty state" (failed once, at position 47) did not come back** in five full runs, 3 x 63 runs of a11y+ai+envsnapshots+
  flows in that order, 30 repeats under 6 busy loops and 270 repeats alone. Playwright's config now keeps a trace of every
  failure (`retain-on-failure`), so the next one shows what the page had instead of the heading. Not proven to be fixed.
- **Nine canvas removals in chain_session.** A probe in the mock (requests during the open of a desktop) shows one POST, two
  `GET /screens`, one apps and two windows requests, then nothing: no refetch loop. In the real run no operation or state
  change comes after `up` ends, and `agent` in the API is the version, not presence, so it cannot flap. So the removals were
  suspends from the queries that start with the connection (the ~100 ms cadence), which `query.ts` now cannot turn into a
  removal. Which query it was is not proven; HARNESS can record `performance.getEntriesByType("resource")` around `open_desktop`.
- **A desktop that is started is asked for the size of the viewer's area** (`stageSize`: tab width, 70% of the window height
  up to 48 rem, even, within 320..8192, nothing under 640x480). The mock's SPICE sidecar always shows 1024x768 first, so the
  viewer still asks there; the test checks that what it asks equals what the request carried.
- **Keyboard layouts, page side.** Order for a desktop that is started: the pick of this person in this browser; the machine's
  `last_keymap` (nothing sent, the guest keeps it: a layout in the request beats the machine's own, so a guess must not be
  sent over it); a guess from `navigator.languages` with the list's 2-letter language and country codes (`layoutFor`, a
  table test over the daemon's real list in `web/mock/keyboard-layouts.json`, made with a throwaway program from
  `kblayouts.All()`); else `us`. Only a pick in the toolbar is remembered. A few languages need a preference because
  several layouts name them (`en` gives `us`, `sr` gives `rs`, `ne` gives `np`).
- **AltGr.** Windows browsers send `ControlLeft` then `AltRight` for AltGr. The viewer holds a `ControlLeft` back 40 ms and
  drops it (with its repeats and release) when `AltRight` follows within 20 ms. Sequences are from documentation, not from a
  real Windows browser. A lone Ctrl arrives up to 40 ms late; Ctrl+C and Ctrl+click are unaffected (any other event sends it first).
- **Teardown race, seen twice in full runs:** `DELETE .../screens/{id}` or `GET .../operations/{id}/events` answered 404 for
  something that had just ended, which the browser logs as a console error that the fixture fails on (shots "screens",
  terminal-cta "shell goes on"). Each passed on a rerun; the traces are gone. Open: if it comes back, the daemon could answer
  an unknown session's DELETE with 204, which is what a delete of a vanished thing should be.

## 2026-12-17: the guest agent stays free of libc, and a test says so

Decided when bao (Rust libraries as `.syso`, linked without cgo) came up for the store of the
observability plan. `CGO_ENABLED=0` does not keep an agent free of libc by itself: a package with
`.syso` files and `cgo_import_dynamic` builds that way and then needs glibc. So
`cmd/incus-provision-agent/libcfree_test.go` looks at what the agent is built from (no cgo and no
`.syso` outside Go's own packages, for linux/amd64, linux/arm64 and windows/amd64) and at the embedded files
(no `PT_INTERP`, no `PT_DYNAMIC`, only `kernel32.dll`). A package with a `.syso` for arm64, added for a
moment, made it fail.

A process that follows the systemd journal in the guest has to do without libsystemd for the same
reason: read `journalctl`'s output, or the files, in Go.

## 2026-12-17: how to connect an AI client lives on the AI clients page

A separate page for "how to connect" was planned and dropped: the instructions are the first section of `/ai`,
the page now called "AI clients (MCP)", and its sidebar entry is **always shown** (it was hidden until a client
had a terminal or screen open, so nobody could find out how to connect the first one). The code is
`web/src/lib/connect.ts` (pure builders and quoting) and `web/src/components/ai/Connect.tsx`.

- **Open or folded is decided once.** Open when no terminal or screen is held and no token exists, else folded to a
  line with a button; computed when terminals, screens and tokens have all answered, and never again, so a client that
  connects while a person copies a command does not fold or move it. A person's own fold wins. Watching `/ai/:id`
  does not open it. A reload of `/ai` is served `index.html` by the daemon (`static.go` falls back for any client route;
  `TestStaticFiles` has `/ai` and `/ai/term_...` now).
- **The page never makes, receives or keeps a token.** It builds `incus-provision mcp token create ...` to run on the
  machine, and shows `ipm_PASTE_THE_TOKEN_HERE` where the token goes (VS Code: a `promptString` input with
  `password: true`, so it is not in the file). Environment names and the WSL distribution's name are untrusted text:
  sh quoting is single quotes with `'\''`; PowerShell quoting doubles the straight quote and also the four curly single
  quotes (U+2018, 2019, 201A, 201B), which PowerShell reads as quotes; a name with control, bidi or invisible characters,
  or a distribution name that starts with `-`, is refused; a token name that starts with `-` is given as `--name=VALUE`.
- **Real Claude Code check** (`web/tests/claude.integration.test.ts`, skipped when there is no `claude`): Claude Code
  2.1.351 with `HOME`, `CLAUDE_CONFIG_DIR` and the working directory in empty temporary folders, against a fake
  `incus-provision mcp` on stdio, a fake `wsl.exe` that checks its arguments, and a fake HTTP endpoint that wants
  `Authorization: Bearer ...`. `claude mcp add incus-provision -- wsl.exe -d 'My Distro' -- incus-provision mcp` stores
  `["-d","My Distro","--","incus-provision","mcp"]`: the second `--` survives and reaches the program. Over HTTP the
  right token gives "Connected" and the placeholder gives a 401 that Claude Code reports. Not run: a login, a model, a
  real Windows or WSL, a real SSH tunnel, Cursor, VS Code, Claude Desktop.
- **Client formats come from the clients' documentation, read on 2026-12-17** (sources in `connect.ts` and
  `docs/mcp.md`). Cursor's page moved (cursor.com/docs/mcp answers 308 to docs.grok.com/build/agents-window/mcp, which
  still names `.cursor/mcp.json`); VS Code's newer pages prefer "MCP: Add Server" for a new setup; Claude Desktop's page
  shows programs only, so the page says to use the program way for it and claims no URL-with-token setup.
- **The daemon's Host rule decides the SSH tunnel advice**: `allowedHost` accepts only `127.0.0.1:PORT`, `localhost:PORT`
  and `[::1]:PORT` with the daemon's own port, so the tunnel needs the same port at both ends. Not run against a real tunnel.
- **No inline `style=` in the page**: the production CSP has no `style-src-attr`, and the e2e fixture fails on the
  violation (four of them the first time). Use classes and Tailwind utilities.
- `npm run lock` with this npm (11.x) removes 49 lines (optional `@emnapi/*` entries) from `web/package-lock.json`
  without any dependency changing; the file was restored from the index and no dependency was added.
- The e2e checks `scan` (axe) and `clippedContent` moved to `web/e2e/checks.ts` so that three specs share them.

## 2026-12-17: review of the connect section, and the token hint

- Folded by default, with the same rules as the section: "What it may and may not do" and "If it doesn't work" are native
  `<details>`; the second lists only the failures of the chosen way (this computer: daemon and group; WSL: that and the
  by-hand check; HTTP: 404, 401, 403). "Check that it works" stays open. The empty terminals offer "How to connect a client"
  only while the section is folded.
- **Section titles**: `.stack:has(> .card)` gives 1rem between a title and its content but 0.6rem elsewhere, so titles sat
  closer to the card above than to their own content. Fixed with utilities only (`mt-5` on the title, `gap-2.5` on the
  section), since `styles.css` is not ours; `e2e/connect.spec.ts` measures it (above at least 12 px more than below), open and folded.
- **The intro is one sentence once something is held**; the longer one is for the first visit, and is chosen with the same
  once-only decision as the open section, so the page does not change under a reader.
- **`mcp token create` printed `http://127.0.0.1:8460/mcp` whatever the daemon listened on.** The daemon knows its listener, so
  `MCPTokenCreated` has `mcp_url` (`provision.Deps.WebURL`, set from `Daemon.UIBaseURL`; empty when the UI is off) and the CLI
  prints it; without it the CLI says "the web UI's address followed by /mcp" and gives no invented address. Tests:
  `TestTokenCommands` (a random port, so the old text fails it; it also fails without the daemon wiring) and
  `TestTokenHintWithoutWebUI` (`internal/mcpcmd`).
- `web/e2e/tmp-probe.spec.ts` failed in the full run (0 ms) and was gone by the time it was looked for: not ours.

## 2026-12-17: documents brought up to date, and split into users' and developers'

- **What was wrong.** Two days of fast changes had left `docs/` with statements that no longer matched: `mcp.md`/`screens.md`
  had duplicated items (the agent upgrade, the window switcher) and pointed to a test file; `windows.md` still said the agent
  "has not yet run on a real Windows" although the agent and its long connection had run on a Server 2025; `cli.md` said the
  `mcp` command had "the same code as the daemon's command" (the daemon has no `mcp` command; only `ui` is shared);
  `install.md` left `storage.path` out of the settings table (it is required when `bootstrap` is on) and told the
  `config.yaml` question twice; user pages linked to `testing.md`, `design/*` and `../api/openapi.yaml`, none of which exists in
  the package, so their links were dead after installation. The package shipped only some of the documents, and `screens.md` and
  `mcp.md` twice in the build loop.
- **Decisions.** `docs/` is for users and ships whole (`packaging/deb/build.sh` installs every `docs/*.md`). Everything for
  people who change the code is in `.agents/docs/` (`testing.md`, `design/`, `packaging.md`, `cli-internals.md`,
  `mcp-internals.md`, `screens-internals.md`, `windows-internals.md`). What a user needs from the test notes is one section,
  `install.md` "What has been tested", which the other pages link to. A user page never links outside `docs/`; the API file is named
  in text (`/usr/share/doc/incus-provision/openapi.yaml`).
- **Evidence and checks.** `scripts/check-doc-links.py` (links and GitHub-style anchors, confinement of `docs/`) runs in
  `make docs-check` and in `packaging/deb/verify.sh` on the installed folder; `scripts/test-doc-links.sh` plants a dead file, a
  dead anchor, a link out of `docs/` and a link into `.agents` and checks that each is found. `web/tests/connect-docs.test.ts`
  still passes: the "Connecting" section of `mcp.md` was not touched.
- **Honest limits written down:** RPM guests were tested as containers, not as VMs; Windows: see `windows.md` "What has been
  tested"; the console of a VM was driven through the daemon, not from the web UI's viewer; no Windows browser for AltGr.

## 2026-12-17: one test's operation reaching the next, and the full-width Screen and Terminal tabs

- **`terminal-cta.spec.ts` "the shell goes on while another tab...": 404 on `GET /operations/{id}/events`.** Not a timing
  problem and not the page. The mock now numbers every request, reset, operation start/end and stream open/close with the
  test's name (`GET /__mock/trace`, attached to every failed test as `mock-trace`). The order was: test A starts `up` on
  `shop/web`; the next test resets the mock (a new `state`, a new `ops`); A's script is still running and calls `pushEnv`
  with its OLD environment object, which broadcast "web is busy with operation A" into the NEW page's state stream; the
  page's Log tab asked for A's log; the new `ops` did not know it. It failed 3 of 3 loops of sidebar-and-box + terminal-cta
  (the first is the test that leaves an `up` running), and passed 6 of 6 after the fix: `pushEnv` ignores an environment
  that is not the current one, and a script has `ctx.live` (false after a reset) which the box import/remove and
  environment removal check before touching `state`. The same family as flows "empty state" (a stale broadcast reaching the
  next test) is plausible but was never reproduced; the trace is on for it now.
  Test: `e2e/mock-isolation.spec.ts` (fails without the guard).
- A person can meet the same 404 (daemon restarted, the page still shows a machine's operation). The page already stops
  quietly on 401/404 of the stream (`isFatal`); what it showed was "Waiting for output..." for ever. The log now says "The
  log stopped here: the daemon no longer has this operation, so nothing more will come." (test in the same spec).
- A box's import started and then lost by a reset did not leak in a test I tried (the import checks `cancelled`), so no test
  was kept for that part of the guard.
- **Full width.** `.content.wide` (set by Shell for `/machines/{m}/terminal|screen`) removes the 76 rem maximum; other pages
  keep it. Checked at 1280, 1920 and 2560 px: no horizontal scroll, one resize ask after hiding the sidebar, terminal gets a
  resize, "Scale to fit" stays inside the stage.

## 2026-12-17: Codex and Muse Code on the connect page

Added from the clients' documentation only; neither was installed or run (not approved), and the guide says so.

- **Codex** (OpenAI's MCP page): `codex mcp add NAME -- COMMAND ARGS`; `~/.codex/config.toml` (`.codex/config.toml` in a
  trusted project) with `[mcp_servers.NAME]`; for a URL, `url` and `bearer_token_env_var`, the NAME of the variable that holds
  the token. The page shows no token option for `codex mcp add`, so the URL way is the file, plus a line that sets the
  variable in the shell (PowerShell form always quoted: a bare word there is a command, not a string). It does not mention Windows.
- **Muse Code** (Meta's pages): `~/.config/muse/settings.json` (or `$XDG_CONFIG_HOME/muse/settings.json`) must say
  `"schema_version": 1` (or every command fails with "malformed settings file"); `mcp_servers` with `transport` `stdio`
  (`command`, `args`) or `streamable_http` (`url`, `headers`); `/mcp`; a server is required unless `mode` is `optional`. Not stated:
  the Windows path, an example of `headers`, scopes. `muse mcp add NAME --user -- COMMAND ARGS` (since 1.4.15) is only from
  other people's pages (a cheat sheet and a pull request) and the page says so next to it.
- TOML needed its own quoting (`tomlString`): basic strings, control and invisible characters as `\uXXXX`, a lone surrogate as
  U+FFFD. The tests read it back by hand (TOML 1.0 rules) and with Python's `tomllib` when there is one (a whole file with
  hostile names). The per-client text moved to `components/ai/ClientBlocks.tsx`.
- The order is Claude Code, Codex, Muse Code, Claude Desktop, Cursor, VS Code, another client; the folded line no longer lists clients.
- Heavy runs here go through `flock build/medium.lock`.

## 2026-12-17: an idle daemon used 17% of a processor with 20 machines

Found while measuring the idle cost of the resource charts, with the sampler off. A CPU profile of the real
daemon (podman, 20 idle machines, 40 s) had 64% in `embedded.SHA256For`: `agentInfo` asks for the hash of the
embedded guest agent each time it builds a machine's view, and each time about 10 MiB were copied out of the
`embed.FS` and hashed. The file can't change while the program runs, so the hash is made once per guest
system. `TestSHA256IsMadeOnce` fails without it. Building every view several times a second with nothing going
on is the other half of the question, and is in TODO.md.

## 2026-12-17: Arranging windows on a Windows machine (written against a fake, unproven)

`POST /v1/desktop/arrange` on Windows (`guest/windesk_arrange.go`, the calls in `desktop_helper_windows.go`) works on the
visible frame (DWM extended frame bounds) and turns it into the window rectangle with the borders the window has at that
moment, since they scale with the monitor; a window that lands on a monitor of another scale is placed once more. The calls never wait for the
program (`SetWindowPos` with `SWP_ASYNCWINDOWPOS`, `ShowWindowAsync`), the helper polls and answers `pending` after four seconds. A frame
that changed and then stood still for 300 ms is the program's own choice (a minimum size), not pending. Elevated programs
are told from their integrity level (or an unreadable process) and from the system's access denied. A fixed size is read
from the style only (no sizing border and no maximize box): `WM_GETMINMAXINFO` can't be asked across processes. The
helper is system DPI aware (`SetProcessDPIAware`), not per-monitor v2: on a monitor whose scale differs from the primary's the
list and the arrange share one virtualized coordinate space; no scale is invented. Nothing of it ran on a real Windows.

## 2026-12-17: the Screen and Terminal tabs fit the window

- The stage was `min(70vh, 48rem)` high wherever it started (520 of 800 px on a laptop), so the foot of the desktop's windows and
  their scrollbars were below the fold, and the wheel over the screen goes to the machine. Now the Screen and Terminal tabs are a
  chain of flex columns with `min-height: 100dvh` at the top (`.content.wide`), and the stage box is `flex: 1 1 0; min-height: 18rem`:
  it takes what the controls leave, with nothing measured in JavaScript. The stage is `position: absolute; inset: 0` in its box
  (a percentage height does not resolve in a column whose own height is not definite) and so is the viewer in it.
- A trap: a Tailwind utility class (`h-full`) is in a later layer than our `@layer components`, so it beats any component rule
  whatever the specificity; the terminal's host lost its `inset` to it. And `sr-only` texts (absolute) inside a scrolling strip
  must have the scroller as their containing block (`position: relative`), or they stick out of it and the page scrolls sideways.
- What comes and goes can't change the stage's size or it is asked for another size each time: a message about a start, a viewer
  notice, the clipboard's explanation and the D-Bus and out-of-date notices lie over the stage's corner; the windows are a one-line
  strip of fixed height that is there from the start; the status is one line that is cut, not wrapped.
- A new desktop is asked for the size of the stage *as measured*: the frame (toolbar, strip, stage) is on show from the press of
  Open, with an empty box where the viewer will be, and `stageSize()` applies the viewer's own formula (`wantedGuestSize`) to
  that box. Before it was worked out from the window's height and the tab's width, a second formula that could differ by a pixel.
- Below 640x480 nothing is asked of a guest, so how much the head takes matters: at 1280x720 the stage was 471 high (no resize,
  the picture scaled), and a few pixels less of padding made it 485.
- The picture compared in `screen-kept.spec.ts` is now the canvas's pixels, not a screenshot of the element: the note that lies
  over the stage is part of such a screenshot.
- The live screen no longer shows the "programs start from a terminal" hint (the terminal tab and the chooser still do).

## 2026-12-17: The clipboard of a Windows machine (written against a fake, unproven)

`POST /v1/desktop/clipboard` on Windows (`guest/windesk_clipboard.go`, the calls in `windesk_clipboard_windows.go`). The
whole of open, read or write and close runs in one worker that keeps its OS thread (OpenClipboard belongs to the thread
that made it); the helper gives up on the worker after 2 s for an open that another program blocks and 3 s for an owner
that does not render, and says so (`no_reply`; a set, clear or guard that can't be done is a 409). A worker given up on
still holds the clipboard, so later calls say so at once until it returns. A message-only window owns the clipboard,
since `SetClipboardData` fails after an `EmptyClipboard` with no owner; the text is rendered at once and stays. Private
is decided from the format names before any text is read (a mark that can't be read counts as private); no error or reply
other than a successful read carries clipboard text, which a test checks. A reply names no kind besides the outcome.
`guard` clears anything because Windows does not say where text came from. Nothing of it ran on a real Windows.

## 2026-12-17: A viewer told "The session ended." when the guest was slow to stop

The release round's `chain_session` failed once: after `halt` the page said "The desktop was closed. The session ended."
and not that the machine stopped. The channel to a screen ends when the guest's desktop or agent dies, and
`explainEnd` (screensession) asked the engine for the machine's state for one second (`endGrace`) and then gave up with
no reason; a guest that takes longer to shut down still read as running, so the viewer got a plain close (the page
only says "The machine stopped." on its own when its own copy of the state is no longer running). Waiting longer only
moves the problem, but the engine knows a stop was asked for (`stopPending`, or a stop event after the last sighting of
it running), as it already did for the 409 of a lost agent request (`machineLeaving`, gone.go).

- `engine.LeavingReporter` (optional on an engine): `Leaving(env, machine)` says Stopping, Restarting, AgentReplaced or
  nothing; the Incus engine answers from `life` (stop asked for or reported first, then a guest that went down with no stop
  asked for and is expected back, then an agent being ensured) and `machineLeaving` is now `Leaving != none`. The fake has
  it too, with `SetSlowStop(d)` (a halt whose guest takes d: screens' connections end at once, the machine reads as running
  and Stopping for d), `SetLeaving` and `DropScreenConns`.
- `engine.WaitGone` is the one function the three places use. Stopping: wait for the stop itself, as long as the halt
  takes, up to `engine.StopWait` (40 s: the 30 s clean shutdown the engine allows plus the forced stop), and say "the
  machine stopped" when the state does; after the bound "the machine is stopping". Chosen over ending at once with "stopping"
  because the picture is dead and about to go anyway, the wait is bounded and costs one goroutine and a connection, the
  words are the ones the state stream gives for a machine that stops, and the page's own wording for the end agrees with
  them; ending at once would have told the viewer less than is known a few seconds later. Restarting and AgentReplaced end
  the session at once ("the machine is restarting", "the guest agent was replaced"). Nothing known (a guest that powers
  itself off with no stop event, an engine that can't tell): as before, the 1 s grace, then the channel closes normally, the
  session lives and the state stream ends it with "the machine stopped" when the machine does.
- The same gap was in the shell (`termsession`: its connection ends with 137 before the state, and a wait of 3 s said
  "exit 137" for a slower guest) and the MCP screen ("the connection to the screen was lost"): both use `WaitGone` now.
- Tests that fail without the fix: `TestAChannelOfAMachineThatIsSlowToStopWaitsForTheStop`, the restart/agent and
  bound tests (screensession), `TestAShellOfAMachineThatIsSlowToStopSaysThatItStopped`,
  `TestAScreenOfAMachineThatIsSlowToStopEndsWithTheMachineStopped`, and `TestTheEngineSaysWhyTheMachineIsLeaving`
  (incusengine, against the real engine's bookkeeping). No change to the page or the API: the close reason is free text.

## 2026-12-17: launching on a VM's console, as on a desktop

- **One interface**: `screen_apps` / `screen_app_launch` and the script calls work on a console with the same arguments;
  the engine adds `Target=console` for a console screen and the agent finds the session itself. The new outcome is
  `started` (the program runs, its window is not visible from there); `running:true` is refused on a console with the
  advice to take a screenshot. An agent without `console-launch/1` is never asked: an old agent would have started the
  program on its own desktop (the wrong screen).
- **Where the session comes from**: logind's files (`/run/systemd/seats/seat0`, `/run/systemd/sessions/<id>`) for who and
  what type; the lock only exists on D-Bus (`LockedHint`), so the agent has a small D-Bus client (`internal/agent/console/dbus.go`,
  plain Go, hostile-bytes tested). The session files carry no LockedHint (checked in a systemd 257 container).
  A text login (type tty) is refused as "no graphical session"; the greeter as "nobody signed in".
- **Start way (b) over (a)**: a transient unit through the user manager's private socket
  (`/run/user/UID/systemd/private`, no Hello, EXTERNAL auth as the agent's uid, root is accepted) puts the program in
  `user@UID.service/app.slice`, outside the agent's cgroup and with the user's SELinux context. Way (a), a child put
  in the session scope with `CgroupFD`, is the fallback (no user manager); it keeps the agent's security context, which
  under enforcing SELinux is wrong, not tried. `StandardOutput=append:path` is Invalid over D-Bus; the properties are
  `StandardOutputFileToAppend` / `StandardErrorFileToAppend` with a file the agent makes (O_EXCL, O_NOFOLLOW, chowned)
  in `/run/user/UID`. A `CgroupFD` that clone3 refuses is retried without it.
- **A container has no seat0 session** (its session files have no SEAT, the seat file has CAN_GRAPHICAL=0), so the
  podman test (`TestPodmanConsoleLaunch`) bind-mounts a copy of logind's files with SEAT=seat0 over the agent's unit. A
  real VM adds a real seat; `vm_console_launch.star` is for that and has not run.
- **Environment** only from processes of the session and of the session's uid, leader's tree first, pid and start time
  re-checked, values validated (DISPLAY, WAYLAND_DISPLAY, XDG_RUNTIME_DIR must be /run/user/UID, paths absolute). Session,
  user and lock are checked again directly before the start.
- **Whose rights**: menu applications start for whoever is signed in; `command` also needs the `terminal` permission and
  that the session belongs to the machine's own user (the daemon sets `command_user` from its record, never from the
  caller); never root. The lock is refused when logind says so; some window managers never tell it, so it cannot be
  known (docs/mcp.md says so, and that a command is the machine's own user, who has a terminal anyway).
- **Found by the podman test (`TestPodmanConsoleLaunch`, passed 2026-12-17, 48 s)**: root without CAP_SYS_PTRACE (a
  default container) cannot read the environment of another user's process, so the session looked "still starting";
  the agent now says so (`System.Denied`, refusal and log line) and the test container has the capability, as a VM's root
  has. Debian's xterm is `debian-xterm` in the menu, and xterm replaces `-T` by the shell's title unless it runs `-e`.
  Proven there with real systemd 257: the lock hint through logind (`SetLockedHint`), the program in
  `user@UID.service/app.slice/incus-provision-app-*.service`, its window on the X display of the session, the program
  alive after an agent restart, the fallback process in `session-*.scope` after `user@UID.service` is stopped, and
  the refusals (nobody, a text login, locked, command for another user).
- **A Windows console's free command is checked too** (added after review): the daemon names the machine's own user as
  `command_user` also for a Windows console (which is its desktop, so with no `target`), and refuses the command with
  "agent too old" when the agent lacks capability `command-user/1` (`api.CapCommandUser`); menu applications need
  neither. The Windows agent compares the session's SID with the account's and refuses with `other_user`. Tests:
  `TestACommandOnAWindowsConsoleIsForTheMachinesOwnUser` and `...WithAnOldAgentIsRefused...` (fail without the daemon's
  part: the first got a started command in another user's session), `TestConsoleTargetIsRefusedOnWindows`,
  `TestFreeCommandStartsOnlyInTheNamedUsersSession`. Proven with fakes only.
- **Who holds the screen** is decided when the handle is made (the rules of `screen_open`: a person working there is
  never taken from, a person who is not is told and taken from, another client is ended), and a launch needs a live
  handle; a person or client who takes the console ends the handle, and nothing starts through it
  (`TestStartingOnAConsoleFollowsTheRulesOfTakingTheScreen`). There is no separate "person active" check per launch.
- **Our own desktop and the console's session at once** (`TestPodmanConsoleBesideOurDesktop`): a program that runs once
  per D-Bus name finds no owner on the other bus, so a start on each screen gets its own window on that screen, and a
  second start on the console meets the console's copy and is answered `exited` (status 0), with no new window on either.
- Not done and why: "picture changed" as an outcome (clock and cursor), `_NET_CLIENT_LIST` (estimate in TODO.md).

## 2026-12-17: the full read published each environment once per machine

The entry on the idle daemon's 17% left open why the views were built at all. Not several times a second, as
was written there and in the code's comment, but in bursts: the 30-second full read (`resync`) called `changed`
for every machine, and each call builds and publishes the view of the whole environment. 20 machines in one
environment made 400 machine views and 20 equal events to every open page, every 30 s, each with the hash of
the agent's 10 MiB. Now a full read publishes each environment once, at its end
(`TestAFullReadPublishesEachEnvironmentOnce`: 1 event for 5 machines, 5 without the fix).

## 2026-12-17: A scenario that times out left its operation running, which failed the next scenario

In the release round `rpm_opensuse` timed out (zypper in a provisioner, ten minutes) while `cli up` was running, and the
next scenario, `rpm_rocky10`, failed with "removed, although it was not made by the scenario: running operation". The command
line was killed by the timeout but its operation lives in the daemon and went on; the environment it had made was never
tracked, because `cli()` asks the daemon which environments exist after the command with the scenario's context, which the
timeout had cancelled; so cleanup did not know the environment, did not cancel its operation, and the operation ended in the
middle of the next scenario.
- `cli` asks for the environments with a context a cancelled scenario does not cancel. And when a scenario failed,
  cleanup adopts the environments that appeared during it, that nothing tracked and that are provably the run's
  (`adoptStrayEnvironments`): the name carries the run's id (`e2e-<run id>-`), or the project folder is inside a directory the
  run made (a project of `cli()` is named after its folder). Anything else may be somebody else's (with `--target host` people
  work on the same daemon), is left alone and is reported by the leak check; a scenario that passed and left one still gets the leak
  (TestLeakIsAFailure). The first version adopted every new environment: that would have deleted what we didn't create.
- Before the environments are removed, `settleOperations` cancels the operations on the scenario's environments that still
  run and waits (up to 2 min each) for them to end, so nothing is going on when the next scenario starts. Operations of
  other environments are not touched.
- For every operation of the scenario that did not succeed, the failure report has "operations that did not succeed": the
  operation's end, its error, and the last 15 lines of what its steps and provisioners printed, to tell a mirror that failed
  from a fault of ours.
- Tests: `TestAnEnvironmentThatNoBuiltinTrackedIsRemovedWithAFailedScenario` (fails without the adoption) and
  `TestAForeignEnvironmentThatAppearsDuringAFailingScenarioStays` (fails if anything is adopted).

## 2026-12-17: "Resize the machine's screen" did nothing in an ordinary laptop window

The fit work made the stage the room that is left, so a 1366x650 window, or 900x700 with a wrapped toolbar, has a stage under
480 high. The viewer asked for nothing under 640x480 ("scaled instead"), so on a real Incus the machine kept its old size
when the window changed (`chain_session`, line 32). Trimming the head to get 485 at 1280x720 had been the sign, not the fix.
Now one rule, for the size a desktop is started with (`stageSize`) and for following (`askResize`): the stage is asked for as it
is, and a dimension under the minimum is asked for at the minimum (320x200) and scaled into the stage. 320x200 is what the
guest's SPICE server (`spiceserver/main_chan.go`), the compositor and the API (`width` 320, `height` 200) already take, so
no daemon or guest change and older agents work. The viewer's own check (`client/agent.go`) was the second place that
refused under 640x480; `TestTheMinimumSizeIsTheSameInTheViewerTheServerAndThePage` reads the three and fails if they differ.
Found by the new `fit.spec.ts` sizes (900x700, 1366x650, 1280x600): at 900x700 the machine was asked for 388 and the stage was
390, because the status row was a pixel taller while its spinner showed and shorter after; the row has its own line height now.
Evidence: those three sizes and 390x844 fail with the old rule (nothing is asked), `fit.spec.ts` 22/22 and the unit tests pass with it.

## 2026-12-17: the Screen tab watches what an AI client holds

Design decisions and what bit while building the page side of `watch: true`:
- **Read-only is the viewer's too, not only the daemon's.** `ScreenController` takes `readOnly`: it drops every input, clipboard
  and size op in `send` (one list, `WRITE_OPS`), never takes the keyboard focus, leaves the browser's pointer alone and refuses the
  "resize" fit, so a bug in the page can't be what reaches the machine; the daemon drops the same input again.
- **The wasm grew past its limit by importing `api`.** `client/errors.go` imported the api package for the 4001/4010/4011 close
  codes: 1,389,634 bytes gzipped against the limit of 1,300,000 (1,176,384 without). The codes are written out in the client and
  `closecodes_test.go` keeps them equal to `api.ScreenClose*`.
- **"Announced once" means the clipboard line is outside the live region.** The status sentence ("NAME is using this desktop.
  You're watching.") is the only `role=status` text; "It read the clipboard 2 minutes ago" ages and lives in a sibling that is not
  live, or a reader would be told again every half minute. No alert anywhere: a 4001 goes over to watching without "Screen closed".
- **A close with the daemon's own code is the daemon ending the session**: the page does not DELETE it (a 404 each time, and a
  console error in the tests). A lost connection still deletes (mock control `drop`: sockets destroyed, session kept, as a network failure).
- **Tests waited on the wrong thing.** The watching sentence shows from the start of connecting, so a test that waited for it
  and ended the client's screen met "Could not connect to the screen". `data-state` on the status line says connected. The
  page's error-toast region is also `role=alert`: tests that mean "no alert in the tab" look under `.screen-tab`.
- **The tab opens with the watch once.** `armed` is spent by any choice of the person, by an ended watch and by the first look
  at the lists; opening on a stale list (the client closed a moment ago) lands in the chooser through `screen_not_held`.
Evidence: `web/e2e/watch.spec.ts` (fit, no input reaches the machine, 4001/4010/4011, full, lost connection, Watch link, clipboard
line), `web/tests/screenwatch.test.tsx`, controller and window-switcher read-only tests, the a11y scan of the watching state.

## 2026-12-17: watching a screen an AI client holds

The earlier note ("what shared viewing would cost") said a read-only view of the daemon's own viewer
needs nothing from the guest. It is built: `watch: true` on `POST .../screens` gives a session whose channels
are served by the daemon, from a copy of the picture the client's viewer has (`internal/screenwatch`). The
page's viewer is the ordinary one. Why SPICE from the daemon and not streamed tiles: scaling, the cursor
(shape and position), size changes and screenshots of the page's viewer work unchanged, and the new code is the
copy and the limits, not a second protocol.

Read-only is enforced twice, and tested with a viewer that does everything: the server (`spiceserver.Options.ReadOnly`)
drops the inputs channel and every main-channel message but the attach and the mouse-mode request, and the
source of a watch has no path to the client's viewer or the guest. `TestHostileViewerReachesNothing` compares the
counters of a spy guest after keys, buttons, wheel, clipboard, text, size requests, Ctrl-Alt-Del and raw bytes of
each kind; `TestReadOnlyServerNeverCallsItsSource` shows the same calls do reach the spy on a server that
isn't read-only (so the test can fail). `spiceserver` is also in the guest agent: a `Source` interface instead of
`*compositor.Compositor` and an `Encoder` hook cost 8,192 bytes of the static agent (11,575,456 to 11,583,648,
0.07%), nothing else changed, and the libc-free test and the existing server tests pass.

Found on the way, with a test that failed about half of the runs before the fix: a person whose desktop an AI client
took was told "Another viewer took over this desktop." (the guest server's words on the main channel, followed by
"disconnecting") and not the daemon's own close code on another channel, because the first channel to fail
decides. `Client.fail` now waits up to 250 ms for a close code of 4000 and over when the server has said it is
disconnecting (`TestAClientTakingAPersonsScreenEndsThemWithTheirOwnCode`, 40 runs).

Order of events on `take_over` by a client: `screensession.BeginTakeover` marks the person's sessions before the
engine opens the screen; after the client's viewer is attached and its session registered, the marks are
committed (the person gets 4001 and the words); if opening fails they are taken off and the person is left alone.
A watch that is opened before the client's first picture waits for it. A console taken from another Incus
viewer by force is ended by Incus itself, which can't be given back; written down, not solved.

Measured, 1920x1080, the server side (hub, a SPICE server and LZ4 encoder per watcher) in one process, 8 s per row,
the cost of making the changes subtracted, watchers (the page's own `scrclient`) in another process, delay from
the change to the watcher's picture (ms stamped in the first pixel), a 16-core machine with nothing else running.
CPU is a share of one core:

| change | watchers | CPU | delay p50 / p95 / max |
|---|---|---|---|
| typing, 16x20 px, 10 Hz | 1 / 3 / 8 | 0.5 / 0.7 / 1.3 % | 26 / 26 / 27 ms |
| scrolling, 1920x900, 30 Hz | 1 / 3 / 8 | 23 / 39 / 76 % | 14 / 31 / 51 ms (1), 17 / 35 / 62 ms (8) |
| video-like, 640x360 noise, 30 Hz | 1 / 3 / 8 | 12 / 20 / 39 % | 15 / 27 / 28 ms (1), 16 / 28 / 32 ms (8) |
| full-screen noise, 30 Hz (worst) | 1 / 3 / 8 | 46 / 98 / 144 % | 27 / 41 / 47 ms (1), 27 / 55 / 67 ms (8) |

The 25 ms floor of the typing delay is the hub's coalescing interval. Before two measures, 8 watchers on
scrolling cost 160 % and on the worst case 350-470 %: a profile of the scrolling case put 47 % of all CPU in LZ4
compression, repeated per watcher on identical pixels. (1) The encoding is shared (`encCache`, keyed by a keyed hash
and the length of the pixels themselves, so a changed picture is never taken for the old one; the first watcher
encodes, the others wait). (2) A watcher is sent at most 24 Mpx/s (`PixelRate`): bigger changes arrive as fewer,
larger updates, which cut the worst case by a quarter on its own. Not measured: the AI's own viewer (it is the
cost the client already has), real network instead of loopback, and a browser as the watcher. A watcher that
can't keep up costs nothing to the client or the others (`TestSlowWatcherCostsNothingAndNeverBlocksOthers`):
what it hasn't been sent is one list of at most 32 rectangles, and the newest picture is what it gets.

Does that load slow the AI client? No: with a real client viewer of a guest showing full-screen noise 30 times a
second (`TestMeasureClientImpact`), a screenshot (a copy of the whole picture, the work done under the viewer's
lock) took 0.9 ms at the median and 2.1 ms at the 95th percentile with 0 and with 8 watchers alike, and a key
press reached the guest in 1.1 ms (p50) with either, 330 frames arrived at the client in 10 s in all cases. The
watchers' copy takes the viewer's lock only for the rectangles it copies, in turns of at most 25 ms. On a machine
with few cores 8 watchers on such a picture would compete for CPU with everything else; the lever for that is the
watchers' pixel rate (`PixelRate`), never the client's.


## 2026-12-17: TestBurstKeepsItsOrder was not a flake: the time limit of held keys counted from the first key

`TestBurstKeepsItsOrder` failed once in a wide `-race ./...` run (a key press between a preedit and its commit),
and passed 10 of 10 alone; 180 runs under 24 busy loops at GOMAXPROCS 1, 2 and 16 did not reproduce it, so the
reason had to be read out of the code. While a commit is unacknowledged, the viewer holds back key events
(`internal/screen/client/textorder.go`) and sends them when the guest's acknowledgement arrives, or after
`spice.TextOrderWait` (250 ms) as a defence against a guest that never answers. The timer was started when the
first key was held and was stopped only when the queue became empty. In a burst that keeps the queue non-empty
(each commit's acknowledgement frees the next keys, and the next commit holds them again) it fired 250 ms after
the burst began, whatever the guest was doing, cleared `pending` and let the keys of the commit then outstanding
pass it: the guest got the key before the commit. The test's burst takes about 100 ms alone and over 250 ms on a
loaded machine, which is why it failed only in a wide run. A person can meet it: a guest that takes more than
250 ms to work through a continuous run of input (a slow machine, a long link, a paste-like burst of commits and
keys) while it acknowledges every commit well inside the limit gets one key in the wrong place per burst
(a letter before Japanese text, or an Enter before the text it should follow). Version 0.3.0 has the same code.

Fix: the limit is counted for the commit that is waited for. `armOrder` runs after every change: it keeps one
timer only while a commit is pending and input is held, stops it when nothing waits, and every acknowledgement
restarts the count for what is still outstanding. `TestALongBurstFromAnAnsweringGuestKeepsItsOrder` (a guest that
takes 80 ms per text message, so every commit is answered in about 160 ms and the burst lasts over 600 ms)
failed in 10 of 10 runs without the fix and passes with it; the other order tests, including the guest that never
acknowledges (keys held for `TextOrderWait`, no longer), are unchanged.

## 2026-12-17: step 1 of the observability plan, the daemon side: what Incus gives and what it costs

Measured on a real Incus 7.7 in the podman environment (16 processors, directory pool, no `io` or `cpuset` cgroup
controllers), then built (`internal/metrics`, `internal/incus/metrics.go`, `incusengine/metrics*.go`, the two routes, `client/metrics.go`).
Design and numbers are in `.agents/docs/design/observability.md` ("Step 1, as built"); what is worth knowing before you
change it:

- **`GET /1.0/metrics?project=...` is the source**, not the instances' state. Per request, incusd's thread CPU time was 17 ms
  (1 running container), 70 ms (20), 310 ms (100; 352 KB), about 7 ms plus 3 ms for each; `?recursion=2` on instances 89, 133
  and 651 ms. Incus keeps the answer 8 seconds per project: a second request in that time returns the same
  `incus_time_seconds`, and the sampler stores such a sample at the time Incus made it (not at the time of the request), or the
  rate would be wrong. Without `?project=` Incus answers for every project, so the daemon names its own.
- **The interval is 15 s or 0.6 s per running machine, whichever is longer** (100 machines: 60 s), so that incusd spends about
  0.5% of a processor on it whatever the number; it doubles up to 5 minutes when Incus fails or takes over 3 s.
- **A VM without Incus's agent is read from the host by QEMU** (source: `getQemuMetrics`): its processor time is only the
  hypervisor's overhead (utime minus guest time, plus system), not the guest's load; memory is QEMU's RSS (everything the guest
  touched, cache included); `boot_time`, `time_seconds` and the process count come out 0 in that case, which is how the sampler
  recognises it. Mixing the two sources would make counters look like resets, so a change of source is a break. Unproven on a
  real VM: there is no `/dev/kvm` here.
- **A Windows guest's Incus agent can't take the connections that `/1.0/metrics` makes** (see 2026-12-17, the stall after about
  20 connections). New Windows machines are made with `security.agent.metrics=false`; the sampler pauses, with the machine's name
  in the reason, while a running Windows VM has it on. Decided in the review that followed: a machine of ours that has no value of
  its own gets `false` the next time the daemon starts it (see the second entry), never over a person's value.
- **A reading is stored in the 15-second slot it falls in, rounded down.** First version rounded to the nearest, which put a
  reading up to 7 seconds in the future: an answer that ended now did not contain the newest sample until the next slot began
  (a test failed one run in three). `TestTheNewestReadingIsInAnAnswerThatEndsNow`.
- Rates use a clock that does not stop when the host sleeps (`Mono`), and a gap when the wall clock and it disagree by over 5 s,
  when a counter falls, when the boot time or the source changes, or after 10 minutes without a sample: a break, never a spike.
- Containers: disk traffic needs the `io` controller and the processor count `cpuset`; a directory pool gives no file system
  figures (and `disk.root.usage` is -1). The series are then absent with a reason, not zero.
- `metrics_basic` (podman): one busy loop was 1.00 processors, 200 MiB held was +208 MiB used, 300 MiB written was +302 MiB
  cache, 100 MiB sent was 102.7 MiB on both sides (the headers).
- **The cost of full reads (found while measuring the sampler's idle cost).** With 20 idle machines the daemon alone used
  17% of a processor, before the sampler. First cause, already fixed (the guest agent's hash was made again for every
  machine view, see the entry above). Second cause: `resync` (every 30 s) called `changed()` for every machine, and each call
  published the whole environment, so a full read built N views of N machines and sent N identical `environment` events to
  every subscriber (400 views and 20 events per environment per 30 s for 20 machines). Now each environment is published once
  per full read (`reactTo`; `TestAFullReadPublishesEachEnvironmentOnce`, 5 machines: 1 event, was 5). A single instance's
  event still builds one view of its environment, which is what it should do.
- **Measured idle cost with 20 running containers** (podman, 90 s windows with nothing else running, after the hash fix, before the
  publish-once fix; the rest of the matrix is still to run): sampler off, the daemon 0.36% and incusd 1.64% of a processor;
  sampler on (15 s), the daemon 0.32% and incusd 2.09%. So the sampler adds about 0.45% (incusd; the daemon's share is below the
  noise), as the per-request numbers predicted (70 ms every 15 s = 0.47%). The "below 1% together" budget can only be about
  what the sampler adds: incusd alone idles at 1.6% with 20 containers. Before the hash fix the daemon alone was at 17%.
  In a 60 s window an idle daemon asks Incus for about 32 things (server, resources, pool, profile every 10 s; the instance
  list twice a minute) and publishes 2 `environment` events.
- A lesson about measuring: `incus monitor --type=logging --loglevel=debug` makes incusd itself work hard with 20 containers
  (it formats and sends each debug line), so CPU must be measured in a window of its own, never while a debug monitor runs.

## 2026-12-17: step 1 of the observability plan, review: what a guest can make up

The figures of a container are read by Incus from the cgroup and from files in the container's namespaces; those of a VM with
Incus's agent come from a process in the guest. So what the daemon reads from `/1.0/metrics` is partly made by an untrusted
guest. Read in the source of Incus 7.7 (`internal/server/metrics/metrics.go`) and then pinned by tests:

- **Labels can't be forged.** Incus escapes `\`, `"` and the newline in a label's value (`labelValueEscaper`) and adds `name`,
  `project` and `type` to each sample after the sample's own labels. A device or mount named `x",name="victim"...` or with a
  newline is one value of the label `device`, never another line or another machine's name. Other control characters (ESC,
  carriage return, a bidirectional override, invalid UTF-8) pass raw, so device and mount names are made printable (`Printable`)
  before they are kept, and no reason or log line carries a guest's text. The parser also refuses a label named twice, and a
  series that comes twice (the group of figures then has no value, since which one is right is not known).
- **A container's root can make 100,000 interfaces.** A linear search per sample was quadratic; now each kind of device is found
  through a map, at most 256 of a kind per instance are kept, and an instance with more has no figure of that kind, with a reason
  that says how many were left out (a total of only some of them would be wrong). 100,000 interfaces parse in well under a second
  (the test has a 5 s limit).
- **Numbers.** A negative, NaN, infinite or over 2^60 value is refused with a reason for its group. 1e308 used to turn a sum into
  Inf. `MetricValue` already wrote `null` for a gap (so encoding/json never saw an Inf), and a property test now pins that every
  answer of the store, for random hostile readings, is valid JSON with no value over 2^60. Without the store's bound the test
  fails (`1e+300` for the file system's latest value).
- **Size.** The 64 MiB read limit was far too large (352 KB for 100 containers measured): now 8 MiB, and more is an error that
  makes the sampler back off. Incus can't be asked for one instance, so a guest that makes megabytes of devices can stop the
  charts of every machine in the project until it stops. Incus's own bound for the reply of a VM's agent is 16 MiB. Not avoidable
  from here; written in the design doc.
- **Windows (decision).** `security.agent.metrics=false` is now a default (`Built.Defaults`): set at creation, and by the start
  that already writes our keys (`Merge`) on a machine that has no value of its own; a value on the instance (a person's `true`) is
  kept, and while it is true the sampler stays paused with its reason. Before this, our `Merge` would have overwritten it on every
  start. `TestAWindowsMachineGetsItsAgentMetricsOffWhenItStartsNotWhileItRuns` fails (the kept `true` becomes `false`) without it.
- The project name in the request goes through `url.QueryEscape`. The Conn always uses the default project today, so this is for
  the day it does not.

## 2026-12-17: a client's screen could end with "the screen ended" when its machine stopped

The fake scenario `screen_watch` failed once under load: after `halt` the watch's end did not say the machine
had stopped. Not a flake. An AI client's session (`internal/mcpscreen/session.go`) listens for two things that end
together when a machine goes away: the engine's screen (`scr.Done()`) and the daemon's own viewer
(`viewer.Done()`). The viewer's branch asked the engine why (`whyConnectionEnded`: "the machine stopped",
"the machine is stopping", else "the connection was lost"); the engine screen's branch did not, and ended the
session with the generic "the screen ended". Both channels are ready at about the same moment and `select`
takes either, so the words depended on chance: in 5 of 25 runs of a probe (halt a machine whose console or
desktop a client holds, with a watch open), under 24 busy loops, the watch got "The screen ended." (close code
1001), and the client's next tool call the same: "The screen has ended: the screen ended." instead of the
machine's reason. Both branches now go through one function (`endConnection`), which asks the engine
(`engine.WaitGone`, up to `StopWait` for a machine that is being stopped) and says "the machine stopped", "the
machine is stopping", the restart or agent-replaced words, or, only if the machine is not going away, that the
connection was lost. What the engine screen said stays as the detail. Neither is the client's end (4010): a
watch is told by words only.

Test: `TestTheEngineScreenEndingFirstStillSaysTheMachineIsStopping` wraps the engine's screen so that only it
ends (the viewer stays up) while the engine says the machine is stopping: it failed 10 of 10 runs before the
fix ("the screen ended") and passes after. With the fix the probe passed 25 of 25 under the same load. The
scenario `screen_watch` now accepts "stopped" and "stopping", and prints the whole error. A person's own screen
was not affected: `screensession`'s `explainEnd` already asked the engine.

## 2026-12-17: the viewer test of a guest that ignores the size request counted too late

`web/e2e-screen/screen.spec.ts`, "a guest that ignores the request", failed once in a release round (53 of 54). It
took the index of the events after `connected()` had returned and then waited for the size request from there on;
on a busy machine the request had already arrived, and there is rightly no second one. Shown by putting a delay of
500 ms before the count: the old form then fails with the same message. Counting before the page opens would be
wrong too, since the rig clears the events when it opens and loads the page twice. The test now looks for the request from the start, lets
it settle and demands that no further one comes (10 of 10, and 54 of 54).

(JOURNAL.md: append at the end.)

## 2026-12-17: charts of what a machine uses (the web part of observability step 1)

What was built: the machine's **Usage** tab (four charts on one time axis, hand-made SVG, no chart library) and the latest
figures of each running machine in the environment's list. The daemon's API (`getMachineMetrics`,
`getEnvironmentMetrics`) was used as it is.

Decisions, with their reasons:

- **Its own tab, not a part of Overview.** Overview is already about a screen and a half tall at 1280x720 (status, ports,
  folders, provisioners, SSH), so four charts below it would be off screen, and the polling would run for people who never
  scroll to them; a tab leaves Overview as it was, gives the charts the full width, and asks for figures only while it is
  shown. The plots are as high as the window allows (`plotHeight`: 56 to 104 px each); at 1280x720 the four plots and their
  axis end within 40 px of the bottom of the window (test).
- **Colours.** Two series colours only (slots 1 and 2 of the dataviz skill's validated palette, which are the only adjacent
  pair the charts need; the validator was run for the page's own surfaces, #ffffff and #1a1f1e): CVD distance 26.6 and 27.5,
  normal-vision distance 35.2 and 33.3, all passing. One warning, and the rule that goes with it: the orange (#f47230) on the
  light surface is 2.88:1 (below 3:1), so no line is told apart by colour alone: a key, names at the line ends where they fit,
  the tooltip, the summary and the table all name the lines, and in print and in forced colours the second line is dotted.
  Text never wears a series colour; the limit is a dashed line in the muted text colour.
- **One axis per chart.** Processors (a number), memory (bytes), network and disk (bytes per second; receive/transmit and
  read/write are two lines of one unit). Memory is without the cache that can be given back, the cache a line of its own.
- **A limit that is far above the lines is not put on the axis** (more than 4 times the highest value): it would flatten
  the lines to nothing (a machine with a limit of 16 processors that uses 0.2). The key and the summary still say it.
- **A gap is a gap.** Lines are cut at every null and at every restart in `restarts`, even where there is a figure on both
  sides (the counter began anew); a point that stands alone is a dot; the time before `history_since` is shaded; a figure
  that Incus does not give says its reason where its chart would be, as small print (and once, not four times, when all four
  say the same). Everything that the daemon sends as words (reasons) is cleaned and shown as text; a test with markup and
  control characters in the reasons checks that nothing becomes an element.
- **The crosshair is a time, not an index of the figures.** New figures arrive every 15 seconds and the oldest leave the
  window, so an index would slide the crosshair by one step on each poll; a test moves the window under a crosshair.
- **Asking.** The first request is for the whole window (an hour: the default; a day: `since` a little short of 24 hours,
  `step=60`, which is what the daemon keeps); then only from the last kept step (it may not have been complete), every
  `sampling.interval_seconds` (15 by default, never faster than 5), never while the page is hidden, and once when it is
  shown again. Changing the window keeps the old figures on the page, dimmed, until the new ones are there.
  A `501` is told once and not asked again.
- **A Solid trap with the content security policy.** The page's policy is `style-src-attr 'none'`. A `style={{ ... }}` with
  a value that the compiler can see is constant (`top: "0px"`, `${CONSTANT}px`) is written into the markup of the template
  as a `style` attribute and the browser reports a violation; values that come out of a function call are set with
  `style.setProperty`, which is allowed. The charts take every length through `px()`; the mock browser tests fail on any
  violation, which is how it was found.
- **Size.** The tab and the charts are a lazy chunk: the main bundle is unchanged (index 78,296 B gzipped before, 77,936
  after, from the last build of the main tree), the stylesheet is 1.1 KB larger gzipped (8,710 to 9,817), and the tab brings
  12.5 KB gzipped when it is first opened (7.2 KB the charts, 5.3 KB the figures' arithmetic). Without the lazy chunk the
  main bundle was 89,162 B.

Two things that went wrong on the way, and are not in the patch:

- The daemon's patch (`build/obs`) was made against an older main: its `api/openapi.yaml` and `web/src/api/schema.d.ts`
  hunks also removed the text about watching, the close codes 4001, 4010 and 4011, `screen_not_held`,
  `screen_watchers_full`, `watch`, `read_only`, `client` and `watchers` (54 lines of the contract), so after the merge the
  main tree no longer type-checked (`ScreenTab.tsx` uses them). The patch of this entry puts those hunks back into
  `api/openapi.yaml` and regenerates `schema.d.ts`; the rest of the daemon's contract is as merged.
- A `cp -al .../node_modules web/node_modules` into a path that was a symlink to the main tree's `node_modules` made a second
  copy of it inside it (`web/node_modules/node_modules`) for about ten minutes; Playwright then found two versions of itself
  ("did not expect test.beforeEach() to be called here") for anyone who ran it in `web/` of the main tree meanwhile. It is
  removed. Never copy into a symlinked `node_modules`.

Evidence: `tests/usage.test.ts` (merging, what to ask for, gaps and restarts, scales, words, summaries), `tests/usage-charts.test.tsx`
(the components), `e2e/usage.spec.ts` (34 tests: the four charts, one unit each, the shared crosshair, the keyboard, the
table, gaps and restarts, marks, a fresh machine, a figure that is not given, a stopped machine, the sampler's states, a
limit nearly reached, 24 hours, hostile reasons, 501, polling with `since`, hidden pages, the stated interval, the environment
page, five sizes, axe in both themes), and a test through the real daemon in `e2e-daemon/daemon.spec.ts`.

(Separate, small entry for the same day; the change itself is already in the main tree.)

## 2026-12-17: the page said "the client has finished" twice

After a close with code 4010 the status line gave the daemon's whole reason ("the client closed it (closed by the client)")
after our own sentence, which said the same. Now it is our sentence, "<client> has finished with the <desktop|screen>.", and
the daemon's reason only where it says more than that: "Why: Idle for 10m0s." The reason is cut out of the daemon's text
(`finishedWhy`, `ScreenTab.tsx`) and shown as text; "closed by the client" and an empty reason are left out. Tests:
`screenwatch.test.tsx` (four reasons, markup stays text) and `e2e/watch.spec.ts` (both paths); the full mock run and the
daemon browser test pass with it.

Note for the daemon browser test of the charts: a machine that has just come up has no figures until the daemon's next
sample (15 s), so the test waits up to 45 s for the first chart, and does not count on exactly one first request.

## 2026-12-17: the Screen tab said "can't resize" of every guest, and our notices lay on the machine's picture

The last podman suite of 0.3.0 showed two faults on the Screen tab (pictures of a desktop that resized correctly, and of a
red block that a program drew).

1. **A notice that was not true.** A guest's agent connects first (`OnAgent(true)` with no capabilities) and announces what it
   can do a moment later (a second `OnAgent(true)`). The controller judged at the first message, so "can't change its screen
   size (no guest agent)" was given for every guest and stayed (0.2.0 as well). Now the viewer says when the announcement has
   arrived (`Client.AgentCapsKnown`, `agentState().announced`), and the page says "can't" only then, or after 3 seconds
   (`AGENT_GRACE_MS`) of silence; a notice that turns out wrong is taken back (`onNoticeGone`), also when the person's own
   choice (the fit, the clipboard switch) changes what matters. The words are a desktop's own ("The desktop can't change its
   screen size here: the screen is scaled instead."): its display server is ours, there is no "guest agent" to blame.
   Evidence: `tests/screencontroller.test.tsx` (six new cases), a Go test (`TestTheAgentsCapabilitiesAreKnownOnlyOnceAnnounced`),
   the scripted server's `-announce-delay`, the real viewer's browser tests with an agent that announces a second late (no
   notice; and with no resize: the notice only after the announcement), and the mock page's tests (`e2e/screen-notices.spec.ts`).
2. **Our notices lay on the picture.** `.screen-over` held the notice, the message about a started program and the notices of
   D-Bus and of an old desktop over the stage's corner: they hid the program and took its clicks. The rule now: nothing of ours
   lies on the machine's picture unless the person opened it. A short message goes into the status line for 6 seconds
   (`FLASH_MS`); what needs reading (a warning, what a program printed, D-Bus, a desktop from before an update, a viewer notice,
   why you are watching) is a notice behind a button at the right end of that line ("1 notice"), which opens them over the
   stage's corner and closes with Escape. The line is 1.5 rem high with or without the button, so the stage keeps its size. The
   "Watching" tag moved from the stage's corner into the status line, and the clipboard's explanation is shown only after the
   person switched it (a resumed session showed it by itself). Tests that failed on the old state:
   `e2e/screen-notices.spec.ts` asks `elementFromPoint` over a grid of the whole stage at five sizes, with a message and three
   notices present, and wants the canvas (or the view's own black) at every point, and the stage's rectangle unchanged.
   Scenarios that read a notice on a live desktop must open the button first (role `button`, name "1 notice"; then the region
   "Notices about this screen"); the clipboard setting is the switch (role `switch`, name "Clipboard").

## 2026-12-17: the latest figures ran over the next column of the machine's row

On the environment page the figures ("0.26 processors, 408 MiB memory") were one nowrap line in the 9 rem column of the
state, and ran over the ports and notes beside it. They are now two pieces that do not break inside and wrap between them
(`.usage-now-part`), the text read out is the same line, and `e2e/usage.spec.ts` measures every text of every row at 1280,
1024, 768 and 390 px, with the longest figures the formatter gives (12.8 processors, 1023 MiB), and wants no two to overlap.

## 2026-12-17: `up` from a remote image failed with "The requested image couldn't be found" after a release was published

What was wrong: `incus-provision up` (and `box add`) for `images:fedora/45/cloud` failed, three times in a row, with
"create the instance: Failed instance creation: Failed getting remote image info: Failed getting image: The requested image
couldn't be found", while `incus image info` for the same name worked. Cause: `Conn.CreateInstance` and `Conn.CopyImage` read
the image server's list fresh (`ConnectSimpleStreams` without a cache), turned the alias into a fingerprint, and named that
fingerprint to Incus. The client library does exactly this: `getSourceImageConnectionInfo` (client/incus.go) puts the
fingerprint into the request unless the caller set `Source.Alias` (and the image is public), and `CopyImage` always names
`image.Fingerprint`. Incus, however, keeps its own copy of the server's list: `imageDownload` in `cmd/incusd/daemon_images.go`
connects with `CacheExpiry: time.Hour` (and `instance_utils.go` the same for instances), and looks the fingerprint up in
that copy ("Failed getting remote image info" is its message for a miss). An image published after Incus last read the list
(up to an hour ago) is therefore unknown to Incus, though we, with a fresh list, can see it. The failing suite ran about 20
minutes after the image appeared on the server, which fits. So every `up` from a remote name could fail after each release
until Incus's copy expired. A fake could not show it: `incustest` has one list, and the client tests had no Incus that
downloads from a server.

What was decided:
- On exactly that answer (`incusLacksImage`: "image couldn't be found", not the "for instance type" variant) the request
  is made once more, by alias: `Source.Alias` for an instance (the client then sends the alias and no fingerprint), and a
  hand-made `ImagesPost` with `Source.Alias` for a copy (the client's `CopyImage` can't send an alias). Incus resolves the
  name in its own list, so the image it knows is the one that is used; the container or virtual-machine type is sent as
  before (the instance's `type`, the image source's `image_type`). The retry is logged (`slog.Warn`) and noted in the
  progress ("Incus's image list is older, asking by name").
- What is recorded is what was used. An instance records `volatile.base_image`, which Incus sets itself from the image it
  took. For `box add` the fingerprint is the one in the operation's metadata, so the box's alias points to the older image
  and the box's id is that image's. An image that was already in Incus keeps its properties, as before (the fingerprints are
  read before the second try, because only afterwards do we know which image it was). `box outdated` compares the box with
  a fresh list, so the box shows as outdated until Incus has read the list again: that is true, so it stays.
- If Incus doesn't know the name either (a release that is new altogether) the error says that Incus keeps its copy of the
  list for up to an hour, so a release published since is missing, and that trying again later helps (`incus.StaleImageList`).
  We don't try more than once, and don't touch Incus's cache (nothing of ours).
- Not done: refreshing Incus's copy (there is no API for it), and not naming the fingerprint at all (a fingerprint pins
  what `RemoteFingerprint` and the box's id promise; by name is only the second try).

Evidence: `internal/incus/staleimages_test.go` (a simplestreams server that publishes a newer image than the list the fake
Incus has; `CreateInstance` and `CopyImage` fail without the retry, with the exact message of the failing suite; the fake Incus
in `fakeincus_test.go` now takes instance and image requests from a server, looks the fingerprint up in its own older list as
the real one does, and records what it was asked), and in `incustest` `SetIncusImageList` (the fake's older list) with
`stalelist_test.go` in `incusengine` (up, the unknown name, box add). The asserted order of requests is: by fingerprint, then
by name, never a third. Incus's source is in the module cache (`github.com/lxc/incus/v7@v7.7.0/cmd/incusd`), so the one hour is
read, not guessed. The `var _ engine.LeavingReporter = (*Engine)(nil)` line of `incusengine/engine.go` is back.

## 2026-12-17: the clipboard for AI clients (`screen_clipboard`), and a person's passwords

- **The old `ClipboardGet` could hang for good.** It read the owner's pipe through `os.NewFile` on a blocking pipe,
  where `SetReadDeadline` does nothing, so an owner that never answers (or one that stalls half-way) blocked the
  reader and with it the compositor's call. Fix: our read end is non-blocking (`Pipe2`, then `SetNonblock` on the read
  end only: the owner's write end stays blocking, or a program writing 1 MiB would get EAGAIN), and the read stops at
  3 s. Tests that failed before: `TestClipboardLookOfAHostileOwner/never_answers` and
  `TestClipboardGetOfAnOwnerThatNeverAnswersEnds` (`internal/screen/compositor/clipboard_look_test.go`). The fake owner
  that behaves like the real ones is in `wltest/clipboard.go` (`ServeText`, `ServeNothing`, `ServeEndless`,
  `ServeThenStall`).
- **A person's text is marked where it enters** (`selSource.person`, set by `ClipboardOffer`), so that the guard can
  drop exactly that and nothing a program copied. No comparing of texts: a program that copies a text again is the
  program's. The guard is a call of the agent (`ClipGuard`) made by the daemon before a client's screen is handed
  out; it clears both selections and bars person offers for a lease that the daemon renews. If it fails with an agent
  that has `clipboard/1`, the open fails. Clearing is not done when a person leaves (they may come back).
- **Windows' agent cannot tell a person's text from the machine's own**, so its guard clears anything. Can the Screen
  tab's sharing reach a Windows console? Yes: a console goes through QEMU's vdagent, whose clipboard works (see the
  entry on the VM console clipboard), and the browser viewer announces the clipboard capabilities on the main channel.
  So `screensession` follows each main channel's framing (`clipSniffer`, like `inputSniffer`) and notes an offer by the
  kind of the agent message (grab, clipboard data) and nothing else; `mcpscreen` asks that (`ClipboardWitness`) and
  passes it as `personMayHaveOffered`, and the real engine calls a Windows agent's guard only then. Unknown (after a
  restart) counts as offered. `TestTheGuardOfAWindowsMachineClearsAnythingAndIsAskedOnlyWhenAPersonMayHaveOffered`
  and `TestAWindowsConsoleIsAskedToClearOnlyWhenAPersonMayHaveOffered` pin it. Today the real engine's
  `consoleScreen.HasWindows()` is false, so the tool and the guard are reached only in fakes for Windows, like
  `screen_window_arrange`.
- **No clipboard content in any log or error.** The audit line has `detail="clipboard read selection=clipboard
  outcome=text bytes=N"` (set: bytes of the text); a script's calls log `MCP clipboard ... bytes=N`. Tests look for
  the text in the log.
- **The tool's read gives 16 KiB** (at most 64 KiB), a script up to 1 MiB; "cut" is always said, with "of N bytes" only
  when the owner told us (an endless owner is "more than 1 MiB"). The request body limit (1 MiB per JSON body) is why
  `set` takes at most 128 KiB in one call (JSON may make text six times as long); scripts set up to 1 MiB.
- Not proven: a real Windows, a VM console's seat, SELinux enforcing, and GTK/Qt/foot against the real compositor only
  to the extent the podman scenarios `mcp_screen_clipboard` and `mcp_screen_clipboard_person` say (see TODO.md).
- **`Compositor.Do` waited for good on a compositor whose loop had ended** (found by a flaky hang in
  `TestAWindowsConsoleIsAskedToClearOnlyWhenAPersonMayHaveOffered`: the bar's lifting raced the closing of the fake
  display). `Do` now also returns when `Run` has returned (`stopped`); the test that failed before is
  `TestACallIntoAStoppedCompositorDoesNotWaitForGood`.

## 2026-12-17: a call into a stopped compositor says so (`Compositor.Do`, `ErrEnded`)

- Follow-up to the clipboard entry above. `Compositor.Do` first returned silently when the loop had ended, and its callers
  took the zero values for an answer: `Arrange` looped for good (it asks again every 40 ms and the deadline was only checked
  inside the function that never ran), a window list was empty, a clipboard read said "empty". Now `Do` says whether the
  function ran (it rechecks after seeing `stopped`, since the loop returns only after a function it runs), and
  `compositor.ErrEnded` ("the desktop has ended") is what `Arrange`, `Close`, both captures, `ClipboardLook`,
  `ClipboardGet`, `ClipboardGuard`, `ClipboardPut` and `ClipboardDrop` answer. `ClipboardLook` also stops waiting for the
  answer on `stopped`. `stopped` is closed once, by a defer in `Run`, whichever way it returns. In the agent, `handle` of the
  control socket answers "the desktop has ended" to any request once the compositor has stopped, which covers the plain
  getters that still return zero values inside the compositor package.
- Found by a flaky hang of `TestAWindowsConsoleIsAskedToClearOnlyWhenAPersonMayHaveOffered`: the lifting of the bar raced the
  closing of a fake display. Tests that fail without it: `TestACallIntoAStoppedCompositorSaysTheDesktopHasEnded`,
  `TestAnArrangeAndACloseThatWaitEndWhenTheDesktopDoes` (compositor) and `TestARequestToADesktopThatHasEndedIsToldSo`
  (agent/desktop). (The first version of the clipboard entry names `TestACallIntoAStoppedCompositorDoesNotWaitForGood`; that
  test became the first one named here.)
- The same patch makes the guard of a clipboard come before the people of a take-over are told (`finishTakeover`), and
  lifts the bar if it fails, so a failed guard leaves the person their screen (`TestAFailedGuardLeavesThePersonTheirScreen`).
  A watch has no clipboard: the main-channel sniffer skips watch sessions, and `screenwatch` asserts that no clipboard call
  reaches the machine for a watcher.
- The scenarios needed two corrections that the first podman run found: `wl-copy --type text/uri-list` also offers
  `text/plain` (so a read correctly returns text; the scenario uses `x-special/gnome-copied-files` for files), and a take-over
  is refused for 60 s after a person's last input (the scenario asks again until it is allowed).

## 2026-12-17: the test browser ended in the middle of a long run

`mcp_screen_clipboard_person` failed with "connection refused" to the browser driver: the driver ended itself after 15
minutes without a connection (a guard against browsers left behind by a killed runner), and the suite spends longer than
that between the `chain_*` and the `mcp_*` scenarios that need it. The driver now lives as long as its standard input,
which is a pipe of the runner: it ends at once when the runner goes, however it goes, and never before.

## 2026-12-17: a short message is shown beside the state, never in its place

The status line of the Screen tab showed "sh opened a window." INSTEAD of "Keys go to the machine now" for 6 s. That is
a product fault, not a test detail: whether the keys go to the machine, and how to leave, must always be shown (and read
out). The message is now its own element (`.screen-flash`, a status region named "Message from the screen") beside the
state; the state paragraph (`Screen state`) keeps its text, so a screen reader is not told the state again when the
message comes or goes; when there is no room the message is cut off with an ellipsis, not the state. Tests:
`screenlive.test.tsx` (the state keeps "Connected." while the message is there and after), `windows.spec.ts` and
`fit.spec.ts` (the state says "Keys go to the machine now" with the message up), `screen-notices.spec.ts` (at five
sizes: state, message and notices button do not overlap and stay in the row).

The scenarios that looked for the old page were adapted to what a person has now: `chain_clipboard` (the explanation of
the Clipboard switch is on show only while the switch has the focus or the pointer: the scenario focuses it),
`chain_desktop` (`page_count` has no `text`: the words are looked for in the page's text, and there is no notices
button), `chain_mcp` (a desktop that an AI client holds opens as a watch with no 409 and no Open; "Take over"; when the
client takes it back the page goes on watching, with the reason in the notices) and `mcp_screen_clipboard_person` (the
switch "Clipboard", and the page goes over to watching when the client takes the desktop).

## 2026-12-17: "no figures for this yet" in 24 hours, right after `up`: the fake gave less than the real store

The daemon browser run failed at `usage: the charts ...`: a minute after `up`, the 1 hour chart had figures and the 24 hours
chart said "There are no figures for this yet." The page was right to ask and to draw what it got. The REAL store already
gives the step that is not over (a 24-hour query by the minute has the minute the machine came up in, with what there is of it,
and asking again from that step's start gives it again: `TestTheMinuteThatIsNotOverIsInTheDayBytheMinute`, for every second of
a minute). The FAKE engine (and the mock of the web tests) left a step empty when it began before the machine's figures did
(`t < created`), so for the first minute (up to 59 s, depending on the second `up` ran in) the last and only step of the day
was empty. So neither of the two fixes asked for was needed in the daemon or the page: the fakes now behave like the store
(only a step that ended before the figures began has none), the contract says so in words (`api/openapi.yaml`: the last step
is not over), and the daemon test no longer depends on the moment it starts. Tests that fail without the fix:
`TestAMachineThatCameUpSecondsAgoHasFiguresInTheDayByTheMinute` (enginetest) and four mock cases in `web/e2e/usage.spec.ts`
(3, 29, 31 and 58 seconds into the minute; two of them fail without it).

Also in `mcp_screen_clipboard_person`: the client's field was taken as accepted once its output file existed, which the shell
makes when the program is started: the file was read before the paste and Enter had finished (about three runs in four got
""). The scenario now waits until the program has ended. (The scenario's `__windows(h)` was also missing its first argument.)

## 2026-12-17: a watch says that it connects, and the driver sees a watched picture

`page_screen` in `chain_mcp` failed three runs of three: the driver's lookup of the screen knew only the canvas of role `application`,
and the picture of a screen that an AI client holds, which a person only watches, is role `img` ("Desktop screen, a view that
takes no keys"). Decisions: the driver finds both; picture, hash, wait and the colour builtins work on a watched one, and the
ones that act (`page_screen_click`, `_move`, `_drag`, and `page_click`, `page_press`, `page_fill`, `page_check` on the canvas)
say "this picture is only watched". And the status line said "You're watching." while the watch still connected, so
`page_expect(text = "You're watching.")` waited for nothing true: it says "Connecting to watch the desktop..." until the viewer
has connected, then the sentence, once. (A press of "Take over" while the watch connects still makes the browser log "WebSocket
is closed before the connection is established"; the page cannot hide that, and the scenario waits for the picture.)

## 2026-12-17: the firmware choice forgot its status when the daemon restarted

Found after installing the package in a real distribution: the two firmware links were there, but `incus-provision-firmware
status` said "no decision yet". The status was in `/run/incus-provision/`, which is the `RuntimeDirectory` of
`incus-provisiond.service`: systemd deletes it when the daemon stops, so every upgrade of the package lost it. Only the report
was wrong, not the firmware. It is now `/run/incus-provision-firmware.state`, and `test-firmware.sh` checks that the file is not
in a folder that goes away with the daemon.

## 2026-12-17: our own code is under Apache-2.0, and filepath-securejoin is accepted for the files we link

The owner chose the Apache License, Version 2.0 (`LICENSE`); the API contract had said so already. `filepath-securejoin` had
been waiting for a decision. It is not a choice of two licences ("BSD-3-Clause AND MPL-2.0"): every file has one. The daemon
links four files (`doc.go`, `join.go`, `vfs.go`, `internal/consts/consts.go`), all BSD-3-Clause. It is accepted on that
condition, and `notices.py check` reads the licence line of each linked file, so an update that links an MPL file stops the
package build.

## 2026-12-17: the first real console launch: a program that systemd had not started yet was reported as ended

`vm_console_launch` ran on a real VM for the first time (lightdm, Openbox, Xorg on the virtual GPU). Starting a program from
the menu worked as designed: it ran as the signed-in user, with its window on the console. The second start was answered after
75 ms with "The program ended with exit status 0". `StartTransientUnit` answers when the start job is queued; until it runs, the
unit is `inactive`, which the agent took for ended. `ExecMainCode` tells them apart: it is 0 until a process has ended. The
fake user manager can now have a queued start (`TestAUnitWhoseStartIsStillQueuedHasNotEnded`).

## 2026-12-17: a Windows MSIX can carry the distribution unchanged

MakeAppx from SDK 10.0.26100.0 packed the x64 GUI launcher and image directly
from the WSL checkout through Windows PowerShell. A successful pack alone missed
a stale image without /usr/share/doc/incus-provision/LICENSE. The msix target
therefore runs wsl-verify first. Rebuilding in a fresh OUT_DIR passed the image
checks and the archived launcher and image matched their inputs by SHA-256.
The unsigned spike checks runtime status only. Signing, installation and
distribution registration remain untested.

## 2026-12-18: lifetime of the Windows tray supervisor

The image already has wait-ready and the first user belongs to incus-admin,
the API socket group. The launcher uses the default account, waits for that
check and holds a foreground client on a pipe so Quit can release it by EOF.
No automatic restart after a deliberate stop. Tests with a local subprocess
cover EOF and early exit. Windows interop failed with UtilAcceptVsock error
110 even for listing distributions, so the actual idle behavior is unverified.

## 2026-12-18: `wsl.exe` failed with "accept4 failed 110": fragmented memory, not Windows

In the middle of the VM tests every new `wsl.exe` call failed, even `wsl.exe -l -v`, while running sessions went on. `dmesg` in
the distribution had `page allocation failure: order:7` again and again: every new connection to Windows needs 512 KB of
memory in one piece, and after days of image builds the free memory was in small pieces (8 GB "available", nearly all of it disk cache,
90 MB free). Using 3 GB for a moment and giving it back made the kernel drop cache, and sessions opened at once. Nothing had
to be restarted. It concerns all distributions together, since they share one kernel.

## 2026-12-18: one running Windows VM, anybody's, made the daemon say that Incus isn't available

Seen while a Windows image was being built in the distribution with our daemon in it: `Incus isn't ready yet (Invalid filter:
unterminated quote)`, for as long as that VM ran. Since the Windows work the list of instances is read "except" the running
Windows ones (reading their state disturbs their agent), with `name ne "NAME"`. Incus's filter splits at spaces and looks for the
closing quote in the NEXT words only, so a quoted name without a space is refused; with two such names it takes both for one
value and leaves out nothing. The names are sent without quotes now (they have letters, digits and dashes only). Tried on Incus
7.7. The entry about the Windows reads had said that the request was "only unit-tested, not run against Incus", and the unit
test had the wrong text as its expectation; the fake took a list of names. The fake now reads the request that is really sent, by
the rules of Incus's parser (`incustest/filter.go`), and six tests fail with the old one.

## 2026-12-18: the Windows supervisor held WSL for two minutes and released it

The launcher now binds WslIsDistributionRegistered and WslLaunch from the
system wslapi.dll with PureGo, keeping cgo disabled. The default user ran
wait-ready and then cat on a stdin pipe. Closing the Windows writer released
the session. No global idle timeout change was needed.

The first run from a WSL share exited before readiness with code 0xffffffff.
Windows interop also timed out intermittently. Running the same test binary
from Windows-local storage passed in 135.24 seconds. An isolated import used
a separate user, a running Alpine container, and ports 28460 and 28443 to
avoid the existing distribution (the default Incus HTTPS port was occupied).
The UI returned HTTP 200 and the container interface was up at 121 seconds.
The running list showed the distribution stopped about 15 seconds after
release. Removed the test container, its managed network and the test
distribution. The test exercised the supervisor directly, not the tray UI.

## 2026-12-18: exercise the tray without interacting with the user's desktop

The native menu now sends WM_COMMAND to its owner. An opt-in test checks the
notification icon with Shell_NotifyIconGetRect, starts another Windows process
to exercise the single-instance mutex, posts the Quit command to the test
process's own window and checks that the icon disappears. This passed with a
simulated hold. The real WSL hold has separate coverage. Neither test checks
Start menu activation or signed package installation.

## 2026-12-18: test SignTool without changing certificate trust

The interactive Windows host had no user code-signing certificate. SignTool
signed a temporary copy of the full tray MSIX using a disposable PFX.
osslsigncode 2.8 verified the pinned certificate and package hashes, then
reported a data hash mismatch after one byte of the compressed launcher
changed. The original MSIX kept its SHA-256. This checks signing and tamper
detection independently of Windows trust policy and package installation.

## 2026-12-18: MSIX upgrade preflight and cleanup

The Windows SDK built 0.1.0.0 and 0.1.1.0 with the same x64 identity and
launcher. Windows PowerShell accepted that order and rejected equal and lower
versions and unsigned deployment. The fixture tests on PowerShell 5.1 and 7
kept a pre-existing registration, removed the baseline after a simulated
upgrade failure, and removed the updated version after success. No signed
deployment was attempted on the host without a trusted signing certificate.

## 2026-12-18: first run through the Windows .wsl association

The image already declares a default name and interactive account setup.
On this host the .wsl association points to the WSL file installer. The
launcher offers to open the exact sibling image through ShellExecute after
consent, checks again for an intervening registration and exits. A second
launch checks registration independently. The image verifier now requires
the same default name. Eight Windows tests with a simulated installer passed.
The actual interactive import and packaged launch still need a clean host.

## 2026-12-18: "cannot change locale (en_US.UTF-8)" in the WSL distribution

Reported by the owner: every shell warned. WSL starts sessions with a `LANG` from outside, unless the distribution has
`/etc/default/locale` or `/etc/locale.conf`, from which WSL's init takes `LANG` (`ConfigUpdateLanguage` in its `config.cpp`).
Debian's base image has neither, and no locale but `C.UTF-8`. The image now sets `LANG=C.UTF-8` there (as Ubuntu's does) instead
of installing `locales`: no language that we'd generate is right for everybody, and `C.UTF-8` is also in nearly every guest, to which
ssh hands the variable on.

## 2026-12-18: the console launch passes on a real VM

With the fix for a start that is still queued it passes on a real VM. The scenario had one more wrong assumption: it looked for an `xterm` by the title given with
`-T`, but Debian's `.bashrc` sets another one as soon as the shell starts. It now runs `sleep` in it instead of a shell.

## 2026-12-18: our own UDF reader, and what go-winio does with a WIM it doesn't trust

`internal/udf` (read only, standard library, from ECMA-167 and OSTA UDF 1.02/2.60) and `internal/winiso` (editions and
licence text of a Windows ISO; go-winio's `wim` for `install.wim`) are built. Findings, with the evidence:

- **go-winio allocates from the security block of an image before it checks it.** `readSecurityDescriptors` makes
  `NumEntries*8` bytes, then `NumEntries*24`, then one slice per descriptor of up to 4 GiB, and compares with the block's length
  last. A fuzz input of 76 KB (the metadata started with the letters of a file name: a count of 1.85 billion) made one worker
  allocate 28 GB; the fuzz run took the whole WSL machine down (global OOM at 10 GB resident, nothing could be saved). Now
  `checkSecurity` in `wimcheck.go` reads the first chunks of each image's metadata (stored, or LZX through go-winio's own `lzx`
  package) and refuses a block whose count, length or sizes don't fit (the block is at most 8 MiB). The input is kept as
  `testdata/fuzz/FuzzInspectWIM/ac31b783e18d2d19`. **Run every fuzz and test run under
  `systemd-run --user --scope -p MemoryMax=2G -p MemorySwapMax=0`**: without it, one bad input is a dead machine. Also: `go test`
  prints "0/sec" for long stretches and the engine's own process grows to hundreds of MB with inputs of 100 KB; neither is our bug.
- **go-winio's directory reader loses its place.** `Image.readdir` skips forward in its stream when the next directory is within 32 KiB
  and never updates `curOffset`; the next directory read then starts from the wrong byte and gives "size too short" or "could not find
  file data matching hash". The decompression is right (the SHA-1 of each decoded metadata resource matches the table). We call
  `Reader.Close()` before every directory read (drops the stream and the position; the security descriptors stay cached). With that,
  the whole tree of all four images of the Server 2025 evaluation disc reads without one error. `TestGoWinioDirectoryBug` logs whether
  v0.6.4's bug is still reproduced, so that the workaround can go when it is fixed.
- **A directory entry can make go-winio panic** (a security ID without a descriptor indexes past the slice): caught by a recover and
  returned as "the ISO is damaged". What no recover catches: a fatal out of memory, and the number of entries of one directory,
  which is bounded only by the metadata (256 MiB): about a gigabyte. The inspection should run in a process with a memory limit.
- **Fuzzing the UDF reader found work amplification, not crashes.** A crafted directory whose extents overlap makes a million entries
  from a few sectors; one `ReadDir` took seconds. Limits now: directory data 8 MiB, 65536 entries, continuation reads only the length
  they need (64 KiB at most), 8 ReadDir calls per fuzz input. The fuzz tests fail an input that takes more than 3 seconds, so that the fuzzer
  keeps a slow input as it keeps a crashing one.
- **Second opinion** (the trial copy of `udffs`, used only through `Open`, `ReadDir` and `Open`): the same 1167 entries, names, sizes
  and flags; the same SHA-256 for the 1065 files under 50 MB; `install.wim` (5,189,163,060 bytes in 5 extents) identical whole, in
  its first and last 64 MiB and across all four piece boundaries.
- **Checks**: 3000 damaged variants of the real disc (random bytes changed as pages are read; one in 3000 to one in 40 pages) under
  `ulimit -v 4000000` and a 2 GB cgroup: no crash, no panic, peak heap 35 MiB, 2 minutes; the UDF layer gave corrupt 987 and ok 2012, the
  inspection damaged 1289, unsupported 618, no licence 170, install.esd/split 110, incomplete 2, ok 810 (the damage missed what is read).
  Fuzz in a 2 GB cgroup, 2 workers: udf open 1.8 M execs, udf read 0.8 M, WIM 100 to 140 K, disc 220 to 270 K, RTF 5.7 to 10 M, no failure.
- Windows' UDF is revision 1.02 with one partition; no metadata partition is used on this disc. Names are OSTA compressed Unicode.

## 2026-12-18: a surface may get its role again (compositor)

- Report: Google Chrome on the desktop died with `wl_subcompositor#5: error 0: surface already has a role`
  (`bad_surface`). The diagnosis held: `GetSubsurface` refused when `s.role != nil || s.sub != nil`, and destroying the
  `wl_subsurface` unmapped and unlinked it but left `s.sub` and `s.role` set. Roles are permanent, but the same role may be
  given again once the role object is gone (Chrome does it on one `wl_surface`).
- The other roles were wrong the other way: `xdg_toplevel` and `xdg_popup` cleared `s.role` on destroy and kept nothing
  else, so the surface could then become *any* role (toplevel to popup, to subsurface) and kept its old buffer, and the
  `xdg_surface` kept `configured`/`acked`/geometry, so a recreated one skipped its first configure.
- Decision (surface.go `Surface.kind`, `roleFits`): a surface remembers the kind of role it has had (subsurface,
  xdg_toplevel, xdg_popup, cursor, dnd icon). A live role object refuses everything; a destroyed one allows only the same
  kind. Destroying a `wl_subsurface` now clears `sub`, `role`, the cached state and the focus. Destroying an
  `xdg_toplevel`/`xdg_popup` also does the xdg-shell unmapping (buffer dropped, pending state and xdg_surface
  state reset). Cursor and drag-icon surfaces never lose their role object, so they only got the kind check.
- Evidence: `role_reuse_test.go` (`TestSubsurfaceRoleReuse`, `...ReuseAfterParentDestroyed`, `TestToplevelRoleReuse`,
  `TestPopupRoleReuse`, `TestRoleChangeRefused`, `TestSubsurfaceTwiceRefused`); against the old code the first four and four
  of the five role-change cases fail. `FuzzRawWire` starts from the reuse sequence. No real Chrome or GTK client was run
  (none offline).

## 2026-12-18: Windows ISO from the page, what the build taught

- An ISO inspected in a child with RLIMIT_AS of 2 GiB works for the real Server 2025 evaluation ISO (4 editions, one licence, about
  0.13 s); an 8 GiB allocation in such a child is refused cleanly (`TestChildHasAMemoryLimit`). The nobody-user and namespace levels
  of the parent only apply when the daemon runs as root and were not run.
- The product key lives only in `winbox.Job`; operation params carry a redacted copy and errors are scrubbed. A test walks the state
  tree, the events, the operation record and the daemon log for it.
- Fakes live in their own packages (`winboxtest`, `isoinspecttest`) so that `scripts/check-release.sh` can forbid them in the shipped
  daemon; its regex lists them.
- Upload sessions are in memory with files under `uploads/.tmp/sess-<id>`; `state.Open` removes them, so a restart ends all sessions.
- go-winio entered the daemon's dependencies; `inventory.txt` has it (MIT).


## 2026-12-18: the real Windows box builder, first runs on a real Incus

What exists: `internal/winbox/winbuild` (stages prepare, install, drivers, finish, publish), `internal/isowrite` (small answers disc,
ISO 9660 + Joliet), scenario `vm_windows_box_from_iso` (capability `windows-iso`, `INCUS_PROVISION_TEST_WINDOWS_ISO`, needs
`--scenario-timeout 90m`; the runner's default is 10 minutes). One full pass on Incus 7.7 in the dev distribution: upload 19 s,
prepare 1 s (drivers cached), install 10 min 38 s, drivers 0 s, finish 1 min 31 s, publish 3 min 44 s, 20 min for the whole scenario
including `up`, a provisioner, a terminal, a synced folder and `destroy`.

- **Reading the screen of a running Setup.** A fresh SPICE session first shows an unfinished picture; hashing the first frame gave the
  same hash every time and the hang detector declared a working Setup stuck after 3 minutes (at 1.2 GiB, a screenshot showed
  "75% complete" with a moving spinner). Fix: read the picture once it has stayed the same for half a second (at most 4 s). The
  next three installs ran to the end without a false alarm; one false alarm was seen before the fix, none after. Not proven to be
  the only cause.
- **Sysprep through the agent.** Once, sysprep started with `incus exec` did not shut the machine down in 3 minutes (the trial and the
  four other runs: 59 to 90 s). The VM was gone before it could be looked at, so the cause is unknown. The failure message now carries
  sysprep's own output and the end of its setuperr/setupact logs. Open.
- **SetupComplete.cmd did not run** on the first start of a machine made from a generalized box (no log, Administrator still enabled
  after 7 minutes), although the file was in `C:\Windows\Setup\Scripts`; the trial had reported it working. We do not know why. The
  account is now disabled by a `Microsoft-Windows-Deployment` RunSynchronous command in the specialize pass of
  `oobe-unattend.xml`; the scenario checks `ADMIN-ENABLED=False`. SetupComplete.cmd stays for the cleanup it does, which is not proven.
- **virtio-win URL.** `.../virtio-win-0.1.285-1/virtio-win.iso` redirects to plain http; our download refuses that. The pinned URL is
  the final `virtio-win-0.1.285.iso`. The real download ran at about 0.75 MiB/s and was cut at 631 MB by the scenario timeout, so the
  full download plus checksum was not seen in a run; the cache was filled with the already-known ISO under the pinned name (the
  product hashes it on every use, and it matched the pinned sha256). WinFsp downloaded and matched its pin.
- **incus init/start read stdin.** Scripts that reach the distribution through `bash -s` must give every `incus` call `</dev/null`:
  `incus init` took the rest of the script as YAML.
- **A failed build's machine** is kept for 1 hour by the daemon, but the E2E runner removes it as "left behind" at the end of the
  scenario; to look at it, run the build through the CLI (`incus-provision box create --iso ...`).
- The leak check of the scenario looks for `AdministratorPassword><Value>`; the bare words appear in sysprep's own logs.
- `drivers` took 0 s: the guest agent first answers at the very end of `build.ps1`, so the install stage ends then.
- Later the same day: the `drivers` stage was merged into `install` (it ended 0 to 5 s after the agent first answered, so it told
  nobody anything) and the prepare limit went from 30 to 60 minutes (the virtio-win download ran at about 0.75 MiB/s). Stages are
  now prepare, install (40 min), finish, publish. A build script that never shuts the machine down now fails in `install`.

## 2026-12-18: the command line moved from the own parser to kong

- **Decision.** `internal/vagrantcli` reads its command line with `github.com/alecthomas/kong` (v1.17.0, MIT; the CLI
  is the only program that links it; its test-only modules are in `go.sum`, not in the build). The project prefers kong
  to cobra/pflag. The own parser (`flagSpec`, `parseArgs`, `parsed`) is gone; one struct per command, see
  [.agents/docs/cli-internals.md](.agents/docs/cli-internals.md) for how to add one.
- **Found by the move.**
  - `ssh --[no-]tty` never had a `--no-tty`: the global `--no-tty` was found first by the old parser, so the option was
    a switch that could only be turned on. kong refuses the duplicate name at build time. `--tty` is now a plain switch.
  - The old parser took the arguments of `box list`, `validate`, `version`, `status`-like commands that take none
    (`box list x`) and ignored them; kong refuses "unexpected argument". Kept: refusing is the project's rule.
  - kong's slice argument ends at the first option (`destroy web -f db` failed), and `--` joins what follows to the
    arguments (`ssh` needs them apart). Worked around before kong sees the line (`hoistArguments`, `splitArgs`).
  - A `passthrough:""` command can't have options of its own and gets everything after its name, including `-h`: `ui -h`
    and `mcp -h` now print the daemon command's own help (the old wrapper printed a page without those options).
  - Struct tags are raw strings, so a help sentence with a backtick can't be in one: the reasons of the Vagrant commands
    that don't exist here are `kong.Vars` (`help:"${why_rdp}"`).
  - kong runs `Exit` and expects it not to return; the parser is run with an `Exit` that panics and the wrapper recovers,
    so tests and `help COMMAND` can run it in process.
- **Completion** is generated from the model (`completion.go`): it now completes subcommands (`box add`) and their
  options, which the old script did not (it only knew the first word), and the `--no-` forms of every switch.
- Wording changed on purpose: errors read `PROG: error: MESSAGE` after the command's short usage; "unknown command" and
  "invalid option" are kong's "unexpected argument" and "unknown flag".

## 2026-12-18: the web UI at another address (`ui.public_urls`, `ui --public-url`)

- **Problem.** The UI accepted only a loopback `Host` with the listener's own port, and an `Origin` of exactly
  `http://`+Host. An SSH tunnel on another local port, a reverse proxy or HTTPS in front got 403 (`unexpected Host
  header`), and the printed link was always `http://127.0.0.1:PORT`.
- **Decision: widen the allowlist, don't loosen the check.** The Host rule is what stops DNS rebinding: a page on
  `evil.example` that resolves to 127.0.0.1 sends `Host: evil.example`. So `ui.public_urls` lists the addresses that are
  the operator's own, and a `Host` must be a loopback name with the listener's port or the host[:port] of an entry
  (default ports match with and without the port). A wildcard, a path, a query, user information and non-http(s) schemes are
  refused at load, with the entry's index, so nothing broader than a name the operator typed can match. `Origin`, when
  present, must be exactly the origin of the entry the Host named (scheme included: an `http` page on an `https`
  entry's host is refused), or `http://`+Host for loopback. X-Forwarded-* and Forwarded are never read.
  Two entries with the same host and port and different schemes are refused, because a request can't tell them apart
  (a same-origin GET carries no Origin) and the binding below needs one answer.
- **Logins and sessions are bound to the origin** (also those of static entries and of the loopback; all loopback names
  are one origin, "loopback"). A link made for A is refused, and spent, at B; a session is accepted only at the origin that
  made it; terminal tickets too. Reason: a token that leaks from a public address must not open the loopback or another
  public address, and a run-time URL that expires must take its sessions with it. Expiry (or removal) ends the sessions
  (`Auth.EndOrigin` -> the same `onEnd` as a logout: screens close), and cancels the context of every request in flight
  to that origin (event streams, terminal and screen WebSockets). Terminals the UI keeps stay, as after a logout.
- **WebSocket `Accept` "checks Origin against Host itself"** by comparing the Origin's host with `r.Host` and ignoring the
  scheme; a proxy that sends `Host: x:443` with `Origin: https://x` would be refused. The web listener has already compared
  both, so the handlers pass `OriginPatterns` = the exact origin (`scheme://host`) that it recorded in the request
  context (`provision.WithOrigin`); nothing is turned off (no `InsecureSkipVerify`).
- **Found by the tests: the MCP SDK refused public hosts on its own.** `StreamableHTTPHandler` has a DNS rebinding check
  that refuses any non-loopback Host when the listener is loopback, answering `403 invalid Host header`, which would have
  made `/mcp` unusable through a tunnel. `DisableLocalhostProtection` is now set: the web listener's allowlist runs before
  it and the bearer token is required anyway. `/mcp` follows the public URLs; it is the way an AI client on another
  computer gets in. `mcp token create` still prints the loopback address.
- **CSP.** `connect-src` for a public origin names `ws://` and `wss://` of the entry's canonical host (never the
  request's string); loopback is unchanged.
- **Run-time URLs** (`ui --public-url URL [--ttl]`, `--list-public-urls`, `--remove-public-url`): `POST/GET/DELETE
  /public-urls` on the socket only; TTL 1s..24h, default 1h; at most 16; memory only; re-adding sets the expiry without
  touching sessions, so a program (the tailnet helper) can renew by repeating the call and ask for a new link only with
  `POST /login-links?url=`. Expiry is noticed by every request and by a 5 s ticker. The config is read at start (there is no
  reload), so a restart drops run-time URLs, like sessions.
- `ui` with public URLs set prints the link at the first one on stdout and the loopback link on stderr, but opens
  the loopback link (it works where the command runs).
- Not decided for the user: `mcp_url` of a new token stays loopback. Not run: a real TLS proxy or Tailscale.

## 2026-12-17: logs of machines (step 2 of the observability design): what was decided, and what was found

- **journalctl as a child, not the journal files.** The agent reads `journalctl -o export --follow` (a child per machine
  that has logs on). The export format puts the size before each binary field, so an entry of any size is skipped
  without being read into memory (the first 16 KiB of its message are kept, `truncated`). Reading the journal files in Go
  would mean lz4, zstd, xz and the file format inside an agent that must stay small and free of libc. The child gets a
  fixed PATH, `LC_ALL=C`, no pager and nothing of the user's environment, and ends with the agent: `Pdeathsig` only fires
  when the *thread* that started the child ends, so the goroutine that starts it locks its OS thread and never
  unlocks it (`TestJournalctlEndsWhenItsParentIsKilled` kills the agent with SIGKILL and looks for the child).
- **The host owns the position.** The agent keeps no state and no queue; the journal is the buffer. The host stores the
  records and the cursor in one `Store.Append(..., cp)` and then acknowledges (`LogsAck`, cumulative bytes, a window of
  2 MiB). So a restart of the agent, of the machine or of the daemon neither loses nor repeats an entry. Entries with a
  sequence number not above the cursor's are dropped on the host too, because journalctl takes a cursor whose sequence
  number is right but the rest of it differs *inclusively* (the entry comes back).
- **A cursor that is gone** (measured with systemd 255 on Ubuntu 24.04, pinned in
  `TestWhatJournalctlDoesWithACursorThatIsGone`): journalctl gives nothing, and no error, for the exact last cursor; silence
  and no error for a cursor beyond the end of the same series (the same cursor with another `i=`); an error that mentions
  "cursor" for garbage; and *no error and no filter* for a cursor of another series. So "journalctl said nothing" can't tell
  "nothing new" from "the position is gone". The agent classifies the cursor against the journal's own tail instead (resume,
  behind = restored snapshot, gone = vacuumed) and reads the CURRENT boot from its start when it is gone; if that boot has no
  entries yet, the oldest there is. Times only size the gap. The `logs_cursor_*` scenarios check the same on Debian 13,
  Ubuntu 24.04, Rocky 9 and openSUSE (written; they need the podman run).
- **A person's choice is not part of the spec.** `MachineSpec.logs` is `*bool` (absent = the Vagrantfile did not say). A
  person's choice is kept in the daemon's state beside the stored spec (`StoredSpec.Choices`), so a new `PUT` of the spec,
  which the CLI sends at every `up`, does not undo it, and the spec's time does not change. An explicit value in the
  Vagrantfile applies at each `up` and clears the choice. `PUT .../logs/settings` needs `enabled` present in the body; `null`
  forgets the choice. The generic request validation refuses null for a pointer, so the handler takes the key out (after
  checking it is there) before it validates the rest.
- **Destroy deletes the records; there is no `keep_logs`.** The confirmation (CLI now, page later) says how many go
  (`LogStatus.records`).
- **Untrusted guests.** Limits are applied in the agent and again on the host with 1.25 times the slack: 500 records a second
  (burst 2000), 2 MiB a second (burst 8 MiB), message 64 KiB, 16 extra fields of at most 1 KiB, names 256. Everything cut or
  dropped is counted and gets a `dropped` record. `control` is counted again on the host, never taken from the guest. The
  machine name comes from the daemon. A time more than a minute in the future, or in the past on a live stream, sets
  `time_skewed`; catch-up entries (what the journal held when following began) are not flagged for being old.
- **Text is shown, not passed.** Records keep the text as it was and count control and bidi characters. Every output (the CLI;
  the page later) goes through `logtext.Visible` (marks such as `␛` and `<U+202E>`), `--json` escapes them as `\uXXXX`. A
  fuzz test pins that `Visible` never leaves a hidden rune in. Writing such characters into test sources with a tool
  that turns escapes into the characters bit us twice (a raw U+202E ended up inside a backtick string in a test): the
  sources use `\u` escapes, written through a script.
- **The mux, not an exec per stream.** `OpenLogs` opens the session even when the mux mode is automatic and the guest is
  Linux (every other call there uses an exec each); a stream that lives as long as the machine needs the session.
  `RetireSession` and `Shutdown` close it, so the follower reopens on the new session after an agent upgrade (the old
  agent's journalctl dies with it).
- **What is not done.** The real store (the engine agent's); with it the scenario "daemon restarts without a gap or a double"
  (the memory store loses the position with the records). The Windows event log (`unsupported`, said in words, without
  contacting the guest). An instance deleted outside our flow leaves its records until retention. MCP tools get no logs
  (step 3, with a permission of their own).
- **Found while testing.** A noisy-machine test that read the first 1000 records never saw the `dropped` records: they come
  after the entries; pages must be followed to the end. A severity filter lets records without a severity (started, gap,
  restored, dropped) through, by design: a hole in the log must not disappear when you look for errors.
- **A stream that is closed right after a refusal loses the refusal.** `Stream.Close` of the mux is a reset unless both
  sides have finished, and a reset can overtake the data before it: a refused logs stream ("already open", "another
  version", "no journal") reached the host as "reset by the peer", with no reason. Found by a flaky run of
  `TestOnlyOneLogsStreamAtATime` (once in a whole-repo race run, then 5 of 30 when repeated). Now the agent reads the open
  request before it refuses anything, ends its side with `CloseWrite`, and waits (at most 2 s) for the host to close.
- **A store that is not running is not "this daemon keeps no logs".** `logstore.ErrUnavailable` gives `503` with
  `metadata.code = log_store_unavailable` for reads, follows and deletes; the status (which still answers 200) says `failing` with the
  reason; the setting still works; the follower keeps what it has not stored unacknowledged, so what the machine wrote
  meanwhile is stored once each when the store is back (`TestAStoreThatIsNotRunningIsToldApartAndNothingIsLostWhenItReturns`).
- **Machine identity for the store** is Incus's `volatile.uuid` of the instance (never a value from the guest), sent in every
  checkpoint; a checkpoint with another id is ignored and the store removes the old records. Its behaviour through a
  snapshot restore on a real Incus is still to check; if a restore changes it, a key of ours written at creation replaces it.
- **journald and long entries.** A program that writes to a stream (`systemd-cat`) is cut by journald at LineMax (48 KiB), so
  an entry over the agent's 64 KiB cannot be made that way; `logger --journald` (the native protocol) can, and that is
  what `logs_journal` uses to check the cut.
- **The daemon takes the store by name.** `logs.store` is looked up in a registry (`logstore.Register`/`Open`) that the
  packages fill from init: "memory" here, "remote" by the store program's client, which a blank import links in. A build
  without the kind refuses to start and names the kinds it has. A store that can say why it is down (`logstore.Describer`)
  has its reason in the status; "no such file or directory" at the socket is put as "not installed, or not started".
- **The id of a machine for the store** (Checkpoint.Guest) is `volatile.uuid`; the fake keeps it through a snapshot restore
  and changes `volatile.uuid.generation`, and gives a machine made anew under the same name another, as Incus does
  (to be pinned on a real Incus by `logs_identity`). A checkpoint of another id is not followed: it would make a gap of
  what the new machine never had.
- **Rocky 9 (journalctl of systemd 252): the cursor was not "gone", the journal says no numbers.** The export format has
  no `__SEQNUM` and `__SEQNUM_ID` before systemd 254 (the probe of `logs_cursor_rocky9` printed `_BOOT_ID` and nothing else,
  and the journal is volatile, in /run). The agent read that as an empty-looking journal ("Gone") at every restart, read
  the current boot from its beginning and kept lines 0..9 twice. Now: a journal whose last entry has no sequence number is
  followed with `--after-cursor` as it is (journalctl finds the place by boot and time), no gap record, because nothing can
  be seen to be missing; and whatever the reason a cursor is gone, what of the same boot the host has is skipped by the
  entry's monotonic time (`__MONOTONIC_TIMESTAMP`, stored in `Checkpoint.Mono` with the boot id), never by the wall
  clock, which NTP can set back (test: same boot, gone cursor, clock an hour back, nothing lost).
- **A restore is told by Incus, not by the guest.** A restore of a snapshot keeps `volatile.uuid` and changes
  `volatile.uuid.generation` (real Incus, `logs_identity`); the container restarts with a volatile journal, so the guest
  can't tell it from a reboot (the first real run had no marker at all). The daemon keeps the generation in the
  checkpoint (`Checkpoint.Generation`) and writes one `restored` record when the same instance comes with another
  generation: by us, by hand, or while the daemon was down. The agent says nothing of restores. A restore with memory
  (CRIU or a VM) was not tried here.
- **Tests that bind the SSH port must not use 2222.** `TestSSHPortSkipsAPortTheHostHolds` failed when another process held
  the next port at the moment of the real bind; the engine now takes the first port to look at from `Options.SSHPortBase`
  and each test rig picks a random one.
- **Short pages are real.** The real store hands back pages with fewer records than asked for, even none, with a `next`
  and `searched_to`; the memory store can be made to do so (`logs.memory_scan_budget`) and the fake daemon uses it
  (`logs_short_pages`), the real store with `--search-budget` (`logs_remote_short_pages`).
- **The numbers (idle_logs, 20 containers, podman, systemd journal):** the logs add 0.008 % of a processor in incusd,
  0.0 % in the daemon and 0.25 % in the machines (all machines together; journalctl and agent: 0.3 % off, 1.4 % on,
  with logs on for all of them); the largest resident size of a journalctl or agent was 14.6 MiB.
- **A new store has no position, and the daemon follows from where it connects.** The first version of the "disk of the
  store full" step of `logs_remote` lost the first 850-930 lines on every run, whatever the size of the disk (600k or
  300k), the number of lines (1500 or 4000) or their kind (compressible or not). It looked like the store losing
  acknowledged records, and was not: the store alone does not (a Go program on a tmpfs that fills, then gets room: 1500
  of 1500 lines come back, and the problem list only says the seal failed for want of space), and neither does the guest's
  own journal (it has all of them). The test replaced the store by an empty one and wrote at once; the daemon, with no
  checkpoint to go on from, begins at the moment it connects, after its short wait, and what the machine wrote before
  was never asked for (about 90 lines a second times the wait). The step now writes one line and waits for it before
  the lines that count. The first thing to check next time is whether the daemon was following when the test began to write.
- **The unit of the store under systemd.** Installed from the package (`dpkg -i`, as a person would, with the socket
  started by the postinst), the store runs with all the sandbox lines of its unit in the podman environment (Debian 13
  host of the containers): `logs_remote` and `logs_remote_short_pages` pass, and a kill -9, a stop and a start of the
  program and of its socket are survived. `RemoveOnStop=yes` on the socket means a stop of the socket removes the
  file, so the scenario stops the socket and the service together and starts both.
  Proof: with the fix `logs_remote` passed 3 of 3 (1m12s, 1m09s, 1m08s) and `logs_remote_short_pages` 3 of 3 (about 58 s)
  on real Incus in podman with the store from the package (IMBH 0.10); before it, 0 of 9 for `logs_remote`.
- **A scenario that fails half way must not leave its mess to the next one.** The failed `logs_remote` left a 300k tmpfs on
  the store's directory and the next scenario ran on it; `logd_install` now unmounts first.
- **Whole-repo race run (after IMBH 0.10):** root module all ok except `internal/mcpscript` `TestTheExamplesInTheDocsRun`
  (the logs tree had docs/mcp.md from before the scripts moved to docs/mcp-scripts.md; the merge took main's docs and the test passes);
  logd module ok with `-ldflags=-linkmode=internal` (logd 6 s, imbhstore 105 s). The old compositor data race did not show.
  `go vet ./...` of the root module also reads `packaging/imbh/work/native-amd64` (a build directory, "possible misuse of
  unsafe.Pointer"); it is not in Git and goes away with the directory.
- **idle_logs again (20 containers, podman, new tree):** incusd off 2.09 % and 3.5 %, on 3.4 %; daemon off 0.34 % and
  1.29 %, on 1.27 %; machines off 0.49 % and 1.46 %, on 1.84 % of a processor; the logs add -0.1 % (incusd), -0.025 %
  (daemon), 0.38 % (machines), so under the noise except in the machines; largest resident size 14304 KiB.

## 2026-12-17: the Logs tab against the mock

Decisions, and what the first runs found:
- Newest at the bottom, as in a journal and in `journalctl -f`: the first request is `order=desc&limit=500`, reversed; older
  pages come by the contract's `next` when one scrolls to the top (the scroll position is kept by adding what was prepended).
  Follow is "at the bottom and not paused": scrolling away stops it, the lines that come are counted on a button, and the
  state of the list (a status region, said when it changes) never carries a count, so that a reader is not told of every line.
- The list has one fixed row height and renders only the rows in view (a grid with `aria-activedescendant`, one tab stop):
  100,000 lines are about 60 DOM rows. A message is cut to 400 characters for the row; the details show 20,000 and the rest on a
  press. Hostile text is rendered as text nodes only; control characters, bidirectional overrides and zero width characters
  are marks (`‹ESC›`, `‹RLO›`); `unicode-bidi: isolate` keeps natural right-to-left text from reordering its neighbours; copy
  puts the marks (or `\u` escapes in JSON) on the clipboard, never the characters.
- Fault found by the first run: the follow stream was restarted again and again. The effect depended on a plain function that
  read the status object; every connection starts with a `status` event, which replaced the object, which re-ran the effect,
  which reconnected. The decision to follow is now a memo (it notifies only when its value changes). Also: an object `style`
  with constant values is compiled into the template as an inline style attribute and is refused by the CSP (`style-src-attr
  'none'`); only values that change are set from code, the rest is in the style sheet.
- The existing tab "Log" (what the daemon's operations printed) is renamed "Operations": two tabs "Log" and "Logs" would be one too
  many for a person, and `getByRole("tab", { name: "Log" })` would match both. The address `/log` is kept.
- `follow` takes `q`, `severity`, `unit` and `boot` but not `since`/`until`: a view that ends before now is not followed, and a
  `since` is applied to the lines that arrive.
- A node mock server holds a hundred thousand lines as an index, not as data (`web/mock/logs.mjs`).

## 2026-12-17: the Logs tab, once logs are on, is about the list

A first look at 1280x800 found the list beginning at y=530: the switch, its explanation, where the setting comes from, the
counts, the delete button, the state, the filters and the "Live" link of the list were all above it, and a person saw ten lines.
Decisions:
- The page has one line (the switch, where its setting comes from, **Settings**) and one folded part, **Settings** (the
  explanation, the way back from a person's choice, how many lines are kept and the delete). It is open while logs are off, since
  that is when the explanation is needed, and folded once they are on, until a person decides.
- The line over the list has the search, a **Filters** button that says how many are set (the text is not counted: it is in view),
  how it goes, and **Follow**. The "Live" and "Follow" were two states side by side; Follow stays, and a state that is not
  "live" (connecting, reconnecting, catching up) is said beside it.
- The list takes what is left of the window (at least 300 px), also on a phone, where the header above it is taller than the
  window's third: there the page scrolls. The height is a CSS variable set from code (a constant inline `style` would be refused
  by the CSP, and a value that changes is set from code, not in the template).
- "notice (notice)" was the severity and its short name; "1 lines" was a plural without the singular. Words that count are one
  function now. What the limits cost is said as people say it: "5,300 lines came too fast and were not kept".
- Destroying a machine or an environment says how many kept log lines go with it, from `GET /environments/{env}/logs/status`
  asked when the dialog is shown (nothing is said when there are none, or when the daemon keeps no logs).

A page of the log can be short and still not be the last: the store stops a search that matches little at its time budget (5 s) and
answers with fewer records than asked for, even none, and a `next` that says where it left off (the field `searched_to` says how
far back it looked). The list used to take "fewer lines than asked" for "no more"; it now goes on asking until there is no
`next` (one request at a time, with the same query: another query makes the token a 400), while the list is short of what fills
the window, says "Searched back to 14:05, still searching…" with a **Stop searching** button (and **Search on**), says "No line
matches these filters." only when there is no `next`, ends the search when the filters change or the page is left, and does not
go on in a hidden page. The memory store never gives short pages, so the mock has a scenario that does (`sparse`: 700 lines a
request, 120 ms each) and four Playwright cases.

## 2026-12-18: the log store as a package of its own (incus-provision-logs)

**Decision.** The store program `incus-provision-logd` (Go, IMBH linked through bao's `.syso` files, `CGO_ENABLED=0`,
82 MB stripped, needs glibc 2.35) is the package `incus-provision-logs`; the daemon's package stays static and only
`Suggests: incus-provision-logs (= VERSION)`. The package says `Depends: libc6 (>= 2.35), incus-provision (= VERSION)`
(the program and the daemon speak a protocol with a version, and both are made from the same tree). Sizes: the .deb is
15.8 MB (xz), 80.8 MB installed. WSL image: 385 MB now (gzip'd tar). With the store inside it would be about 408 MB
(+23.1 MB, the stripped program gzip'd; the notices add about 0.2 MB), +6 %, and 81 MB more on disk inside the
distribution. Recommendation: put it **in** the WSL image. A Windows user has no apt repository from which to fetch a
package of ours, the page would tell them to install something they can't, and the cost when logs are never turned on is
only the disk: socket activation means no process and no memory. For a Debian host the package stays optional. The image
would also need `logs.store: remote` in its `config.yaml` (not done: a packaging decision of the owner).

**Socket activation** (`incus-provision-logd.socket` + `.service` without `[Install]`). systemd listens on
`/run/incus-provision-logd/logd.sock` (root, 0600, directory 0700) from boot; the daemon's first call starts the program;
a computer that never turns logs on never runs it. Measured in Debian 13 under systemd: before the first call the socket
is listening and the service is not active; the data directory does not exist yet; after the call the program runs as
`incus-provision-logd`. The program already took the socket from `LISTEN_FDS`, so no code change was needed. Consequences
worth knowing: a package that is installed always has the socket file, so "no such file" at the socket means the package is
not installed (or its socket is off) and the daemon's reason says so now; after `remove` the socket file must go too
(`RemoveOnStop=yes`, found by the container test: the stale file turned "not installed" into "connection refused").

**The sandbox in a container.** Every line of the unit was run, each alone as a transient unit (`systemd-run -p`) and then
all together as the real unit, in a privileged podman container with systemd (Debian 13): PrivateUsers, ProtectSystem=strict,
PrivateNetwork, PrivateDevices, MemoryDenyWriteExecute, SystemCallFilter=@system-service ~@privileged @resources,
RestrictAddressFamilies=AF_UNIX, CapabilityBoundingSet= (empty), ProtectProc=invisible and the others all work. None had to
be dropped and none fails only in the container. `SO_PEERCRED` with `PrivateUsers=yes`: root outside the user namespace is
still root (uid 0 is mapped to itself), so the program's `--allow-uid=0` check accepts the daemon; a call as root through the
socket gave `up=true`. Not proved by the container: the limits of a real cgroup hierarchy (MemoryMax is read back from
systemd, not hit), and a host whose kernel has user namespaces off (then PrivateUsers fails and the unit does not start:
a line to drop on such a host, not here).

**Things the tests found.** (1) The Debian container image ships `/usr/sbin/policy-rc.d` with `exit 101`; with it
`deb-systemd-invoke start` does nothing and the first run looked as if the socket did not work. Real hosts do not have the
file. The test removes it. (2) My first upgrade test installed the new daemon stand-in alone: because the logs package depends
on the daemon at exactly its version, apt took the logs package out. The system upgrade has to name both packages; the
test now does, and docs/install.md says so. (3) `RemoveOnStop=yes`, above. (4) The notices check wanted "DataFusion"
and IMBH's file spells the crate `datafusion`: the check now ignores case. (5) A Unix socket path holds 108 bytes and the
suite's test names are 76, so `go test` in `logd/` with a deep `TMPDIR` fails with "bind: invalid argument"; the test now
skips with that reason.

**Licences.** The owner chose the Apache License 2.0 for our own code; the package ships `LICENSE`, a DEP-5 `copyright`
(Apache-2.0 for our files, IMBH and bao stanzas) and `THIRD_PARTY_NOTICES.txt` (Go standard library and modules, IMBH's
licence and its list of the Rust crates with texts, the three notice files of bao, a note on libgcc and zstd). No
`NOTICE` file: the daemon's NOTICE is about code adapted from Incus OS that the store does not contain. Crates: 292 linked;
none is only copyleft. Choices taken: `self_cell` (Apache-2.0 OR GPL-2.0-only: Apache), `htmlescape` (Apache-2.0 / MIT /
MPL-2.0: MIT), `fastdivide` (MIT or zlib-acknowledgement: MIT). `zstd` 1.5.7 (C, BSD-3-Clause or GPL-2.0: BSD-3-Clause);
`libgcc` static, GPL-3.0-or-later with the GCC Runtime Library Exception; glibc (LGPL-2.1+) is the system's, not shipped.
Unclear or odd: our own shim crate `imbhbao` has no `license` in its Cargo.toml; IMBH's notices file (a superset of the
workspace) lists `vrl` 0.34.0 under MPL-2.0, which is not one of the 292 crates and is not in the program (checked: no path of it
in the binary). Not checked by a tool: the licence of every file inside the crates (cargo-about trusts the declared one).

**The native files.** `make native` takes `imbh-native.tar.xz` (23 MB, both architectures) from `NATIVE_URL` (a path, a
`file://` or an http(s) URL; nothing is published, so a path today), checks its sha256 against
`packaging/imbh/native.sha256` before it unpacks anything, checks the names inside, the tarball's own `SHA256SUMS` and the
glibc floor, and unpacks into `packaging/imbh/out/native`; when those files are already the right ones nothing is needed.
Tried: no source, a missing file, a wrong file (refused, nothing written), the right file, a tampered file (fetched again),
an http server on localhost. The same sources give the same tarball (sorted tar, fixed mtime, `xz -9e -T1`), so a rebuild is
a one-line change of `native.sha256` and `pins.env`. (First the `packages` target built the log package only when the native files were there and printed "NOT BUILT"; that is gone: a missing store package is an error, since the WSL image holds it.)

**logs.store: auto** (the owner's decision, built the same day). `auto` is the default (empty means it too); values `remote`
(always asked), `off` (the only one that makes the API answer 501) and `memory` (tests); others are refused at start.
`remote.Auto` (internal/logstore/remote/auto.go) stats the socket at the first call and at every call while it is missing,
creates a normal client when it exists, and answers `ErrNotInstalled` (an `ErrUnavailable`: 503, machine status `failing`,
the install command in the message) when the file is gone, dropping the connection so a returning package is found again.
Destroying a machine with no store is not an error. The fake engine keeps making its own memory store. Evidence: unit tests of
the three moves (not installed, installed while running, removed while running, installed but down, closed), a daemon test
with the real engine over a fake Incus (503 and the reason, then a store program appears at the socket and the next call works,
then it goes), config tests, and in the container test a single process using `Auto` across `apt remove` and `apt install`
(working, not installed, working). One cost to know: with the package installed the program starts when anybody first looks
at a machine's log status (the page), not only when logs are turned on, because the status shows what is kept.

**Open.** `lintian` was never run (not installed).
Debian 12 and Ubuntu 22.04 (glibc 2.36, 2.35) and arm64 were not tried for the package (the program ran on Debian 12 in the
trial). A real host (not a container) was not used.

**WSL image holds the store (2026-12-18).** Decision of the owner: the people who use the image have no package source to
fetch `incus-provision-logs` from, and `auto` means the image needs no setting. Both packages are installed in one apt command
(the store depends on the daemon at exactly its version), the build stops when the store package is missing or of another
version, and `make packages` builds both. The socket is listened on from boot and the service is not started, so a computer
that never looks at logs pays only disk space. Measured with version 0~dev: image 408,707,358 bytes against 385,514,468 (+6.0%),
unpacked +83 MB (+7.8%). The image check found two faults in my own checks, not in the image: two documents named
`THIRD_PARTY_NOTICES.txt` were taken out into one folder, so the second overwrote the first; and a comment in the unit file
contained the words "[Install] section" and failed a check meant for the section itself (now matched at the start of a line).

## 2026-12-18: IMBH v0.10.0 and bao v0.0.10

Pins moved from IMBH a7c02c4 (v0.9.0 + 4 commits) and bao 77396ac (a pseudo-version) to the tags v0.10.0 (ad476f7) and
v0.0.10 (95705e4); both old pins are ancestors of the tags.
- **bao no longer needs our patch.** bao 77396ac..v0.0.10 (bef8bff) chooses the `_cgo_init` slot by build constraint: without
  cgo, `bao_bootstrap_hooks_nocgo_linux_<arch>.s` holds plain NOPTR slots (no DUPOK), so the Go 1.27 linker keeps bao's 16-byte
  `_cgo_init`. `patch_hooks` in build-native.sh is gone; `check_hooks` only checks that file. With cgo on Go 1.27 the package
  imports runtime/cgo and needs `-linkmode=internal`: so `go test -race` (cgo on) of logd must pass
  `-ldflags=-linkmode=internal` (without it: "relocation target bao_elf_..._ctors_0_5 not defined"). The shipped program is
  CGO_ENABLED=0, unchanged. Also in bao: it prints the glibc floor itself (`linux_required_symbol_versions`: GLIBC_2.35,
  `_dl_find_object`), drops unused sections, merges sections past 65,279, discards `.note.gnu.property`, and fails the build
  when Go's findfunc buckets would overflow. None changed our output: 43 sections, 120/255 functions per bucket, floor 2.35 as before.
- **IMBH v0.10.0 fixed what logd worked around:** a damaged MANIFEST is refused at open (`CorruptManifest`, "corrupt manifest")
  instead of opening as an empty database that then deletes the segments. `TestEmptyLookingDatabaseIsSetAside` failed: the
  store returned the error but did not set the machine aside. `ensureOpen` now sets it aside when the open error is damage
  (`isDamage`). The "last row" check stays as a second defence. The other v0.10 changes (projection push-down, strict WAL/manifest,
  `verify_segments`, disk cap bounds the WAL) are not used by the shim; the shim's API did not change.
- Dependencies: Cargo.lock differs only in the imbh crates' versions; the 292 linked crates and their licences are the same
  (checked from `cargo metadata` against licenses-rust.txt). The shim reported "0.9.0" from a hard-coded fallback: pins.env
  has IMBH_VERSION now and build-native.sh passes it.
- **arm64 not rebuilt.** The fat-LTO compile of the shim for aarch64 was OOM-killed by rustc at 8 GB and again at 10 GB (anon RSS
  8.3 GB at the first kill); amd64 fits in 8 GB (4m43s). v0.9 needed about 5 GB per architecture (build/imbh/trial.md). The cap
  was not raised past 10 GB, so `native.sha256` names an amd64-only tarball (9246cf84...). The arm64 rebuild is open (TODO.md).
- Results (amd64): program 82,055,431 bytes (was 81,965,319), .deb 15,848,356 bytes, .syso 97,351,336 (was 97,240,160); start to
  socket 27-38 ms (was 26), RSS at rest 19 MB (was 19 MB); glibc floor still 2.35 (MIN_GLIBC unchanged). Logs: build/imbh/*v0.10*.

Addendum 2026-12-18 (arm64 memory): retried the aarch64 shim compile with JOBS=1 and CARGO_BUILD_JOBS=1 under a 10 GB cap
with heavy.lock held: OOM-killed again (scope peak 10.0 GB, 4 min CPU, only rustc running). The amd64 shim compile peaks at
5.4 GB (scope memory.peak, includes page cache). The tarball for amd64 is byte-identical across three
builds (9246cf84...). `go vet`'s unsafe.Pointer warning at logd/imbhstore/engine.go:65-66 is `unsafe.Pointer(uintptr)` in logd's
own code, which this work did not touch, so it is not new.

## 2026-12-18: `ui --public-url` through a VS Code / Microsoft dev tunnel, and diagnostics for the refusals

- **Report.** `--public-url https://NAME-8460.REGION.devtunnels.ms` "doesn't work"; the daemon logged only `public URL added`
  (refusals were not logged), and the browser showed nothing useful.
- **Cause (found from the response headers the user pasted).** The 401 at `POST /provision/1.0/sessions` was the dev tunnel
  relay's, not the daemon's: `server: Kestrel`, `www-authenticate: tunnel`, `proxy-support: Session-Based-Authentication`,
  `x-served-by: tunnels-prod-rel-...`, an empty body and no CSP. A private tunnel authenticates the browser with a cookie of its own;
  page navigations carry it, but the client's `fetch` calls had `credentials: "omit"` (session.ts, client.ts, screens.ts), so the
  relay refused all of them. A test of the installed daemon showed it accepts the tunnel's Host and Origin. Two earlier
  hypotheses were not the cause: login link expiry (a longer lifetime for public links was tried and removed), and Host/Origin
  rewriting as the reason for *that* 401. But Microsoft's troubleshooting page does say "the dev tunnel relay will rewrite the http
  host header to be localhost" (`devtunnel update --host-header unchanged`; not available in VS Code's port forwarding), so once the
  cookie lets calls through the daemon would see Host `localhost:8460` with the browser's Origin: POSTs and WebSockets refused, and a
  same-origin GET (no Origin) bound to the loopback. So the page now declares its origin (`X-Incus-Provision-Origin`) and the
  daemon takes the Origin or the declared origin as the effective one when it is a listed non-loopback-named address (argument in
  `.agents/docs/web-ui-security.md`). Whether the relay keeps the Origin is not documented; the rule assumes so. Not seen against a
  real tunnel. Lesson: the first 401 text of the daemon did not say
  who answered; look at the response headers first.
- **Fix.** Same-origin credentials on non-loopback names (the daemon ignores cookies; loopback still sends none). For identity-aware
  proxies: the token travels in `X-Incus-Provision-Token` off loopback (IAPs read `Authorization` as theirs; the daemon accepts both,
  the custom header wins; `/mcp` too); identity headers are never read; API calls use `redirect: "manual"` and a 401/403 that is not
  the daemon's JSON error, or a redirect, is shown as the proxy's (and the stored session is kept). Browser tests: a forwarder
  that wants its own cookie (401 `www-authenticate: tunnel`, or 302 to an IdP, refusing an unknown Authorization) with sign-in,
  API, terminal and screen. Not run against a real tunnel or IAP (needs accounts).
- **Diagnostics.** Refusals carry `host_not_allowed`/`origin_not_allowed`/`token_origin_mismatch`/`login_expired`, are logged once
  a minute per (rule, Host, Origin) with what the client sent and what would be accepted, a refused page load gets a
  self-contained HTML page, the sign-in page names the page's origin, the daemon's message and the command that
  allows the address, and `ui --public-url` says where the log is. Login refusals say used / expired (how long ago) /
  unknown (a restart) / made for another address.

## 2026-12-18: the logs work merged into main (no Git history: a three-way merge per file)

- **How.** The repo has no commits, so each file was merged from three states: ours (main), theirs (the logs tree) and a base
  (the round-3 snapshot, or main at about 11:00 for files that only exist after it). 1606 files were equal, 158 were changed only by
  the logs work (taken), 148 only by main (kept), 44 by both (merged with `git merge-file`; decisions in `build/logs-merge/decisions.tsv`).
  A wrong base gives wrong answers quietly: with the 11:00 snapshot as base, `docs/web-ui.md` would have gone back to the old tab
  table, so for files the logs work never touched in substance main's copy was taken whole.
- **The machine page.** Main had folded Usage and Log into the Overview, the logs work had renamed the Log tab to Operations and
  added a Logs tab. Now: tabs Overview, Terminal, Screen, **Logs**, Snapshots, Configuration; the operation output is the
  **Operations** section of the Overview (anchor `#log`, the old addresses `/log` and `/usage` still redirect). Logs stays a tab
  because it is a list that takes the window, with its own filters in the address, and a switch with a long explanation: as a
  section of a long page it would be a box inside a scroll.
- **The command line** was moved to kong in main; `observe` is now `ObserveCmd` with `logs` and `status` subcommands.
- **Tests that name a tab "Log"** match "Logs" too (Playwright names match as substrings): `exact: true` is needed.
- **A failure in main, not from the merge:** `e2e/screen-canvas-stays.spec.ts` "the terminal stays in the page, too, through an operation..."
  fails 3 of 3 on main's own tree (the terminal is taken out of the page four times).
- **The daemon browser test of logs** posted `:provision` right after the machine showed Running and got 409 (the `:up` was still
  running); it now asks again until the daemon takes it.
- **The store program's `go vet` warning** (`unsafe.Pointer(uintptr)` in `logd/imbhstore/engine.go` `take`) is a false alarm: the
  address comes from Rust's allocator, outside the Go heap, so the garbage collector neither moves nor frees it; the bytes are copied
  and the block is freed at once.
- **amd64 only.** The native tarball holds amd64; the Makefile builds `ARCHS=amd64`; `verify-native.sh` skips an architecture that is
  not in the package. The arm64 item stays in TODO.md.

## 2026-12-18: stray session buses from the guest desktop tests, and a spec that watched the wrong terminal

- **Stray `dbus-daemon` after test runs.** `TestRestartedMachineBringsTheDesktopBackAndKillsNoStranger` kills the desktop with
  SIGKILL to fake a machine restart; the session bus is no child of the desktop and outlived it, and the agent (rightly, for a real
  restart) does not look for it again. The product is fine: `stop` and `finish` kill the whole session. Fix: the test ends the old
  bus itself and asserts it is gone; `deskManager` also registers a cleanup that kills every process with the test's directory
  in its command line or environment, so a test that fails halfway or kills a desktop on purpose leaves nothing
  (`TestDeskManagerCleanupEndsStrayProcesses` fails without it).
- **`screen-canvas-stays.spec.ts` "the terminal stays in the page".** The spec was outdated, not the page: its observer counted
  any removed `.xterm`, and since Usage and Log moved into the Overview that tab shows the operation output in an xterm of its own,
  made and removed on each visit (4 visits, 4 "removals"). It now watches only `.term-host` (the terminal's own).
## 2026-12-17: second Tailscale trial, a machine as a full member of the tailnet

Decision of the user: full membership (incoming and outgoing, TCP, UDP, ping; a service sees the visitor's real
tailnet address; no Tailscale program and no key in the machine). Built in a copy of the tree
(a copy of the tree), on the first trial's host program. Shape: a TUN `incusprov0` made by the long-lived
agent (pure Go, no cgo), frames (u16 length + IP packet) over the agent's existing mux (target "api",
`GET /v1/link/stream`, upgrade `incus-provision-link/1`), the daemon, the narrow socket, and one tsnet node per
enabled machine whose `Tun` is our `vtun.Device`. Numbers and the rest are in `.agents/docs/design/tailscale-membership.md`.

What was found, with the evidence:

- **It works on a real Incus** (podman environment, a default unprivileged Debian 13 container, no device
  added: `/dev/net/tun` is there, 10:200, and the agent is root in its user namespace): ping v4 and v6, TCP both
  ways, a service in the machine reached from the tailnet and seeing the peer's own address. TCP 126 MB/s up
  and 116 MB/s down, round trip 1.0 ms median; peer to machine 106/111 MB/s. The sniffer on the only way out
  of the test namespace saw two packets, both the kernel's own router solicitation.
- **`/dev/net/tun` mode 0666 does not let an ordinary user make or use a TUN.** Creating a TUN needs
  `CAP_NET_ADMIN`. With uid 1000 and no caps: attaching to our interface is `EPERM` (the agent sets the
  owner to 0 with `TUNSETOWNER`; `IFF_TUN_EXCL`, single queue, not persistent), multi-queue and TAP attaches
  are `EINVAL`, making a TUN is `EPERM`, raw and packet sockets are refused. Root in the machine gets `EBUSY`.
  A kill of the agent removes the interface and routes at once; a new agent restores them from its state file.
- **The first lab run of the DNS part reached the host's real system D-Bus** (the lab did not set
  `DBUS_SYSTEM_BUS_ADDRESS`); polkit refused it ("Interactive authentication required"), so nothing was
  changed. The agent's own small D-Bus client (`internal/agent/console/dbus.go`) now honours
  `DBUS_SYSTEM_BUS_ADDRESS`, and every lab sets it to a path that does not exist.
- **The host never trusts a frame.** In `vtun.Device`, in this order: parse, link ready, source must be the
  machine's own address, no fragments, TCP/UDP/ICMP only, destination must be in the tailnet ranges and not
  the node's own address, the resolver address only for DNS (53) and a ping, then "incoming only". Tests with
  Tailscale's own control server and real tsnet nodes show each drop is counted by reason and that, with our
  checks off, WireGuard's allowed IPs still refuse a forged source and nothing leaves for a non-tailnet
  destination. Subnet routes and exit nodes are not used (`RouteAll=false`; the control experiment with it on
  does send traffic to the router). A stalled or flooding machine does not stall the engine (bounded queue,
  `Write` never blocks) or another machine.
- **tsnet's own listeners work with our Tun** (`TestNodeListenersBesideTheMachine`): a node listener (what
  `ListenSSH` and `ListenFunnel` make) answers on its port, other ports go to the machine, the node can dial
  out. A node listener takes its port from the machine (a machine's sshd on 22 would be shadowed).
- **When the host program is away the machine must not hang.** The agent answers ICMP "host unreachable"
  itself, rate limited: `connect()` fails in 3-4 ms, not after a timeout.
- **Names**: only systemd-resolved is touched, through D-Bus (`SetLinkDNS`, routing-only `~suffix` domain,
  `SetLinkDefaultRoute(false)`), and resolved forgets it when the interface vanishes. Plain resolv.conf and
  NetworkManager are left alone, with the status "not set". Never a default route for DNS.
- **An unknown JSON field in `PUT /v1/link` was ignored** (200): against "refuse and name the field". The
  link handler now refuses it (`TestLinkPutRefusesAnUnknownField`). The agent's other handlers still ignore
  unknown fields; that is the product's decision.
- **Where the speed goes** (lab, 300 MB, kernel TUN in a namespace, shared computer): the guest agent is at
  about 93% of one core while the host program is at 140-190% over several cores, the daemon (mux, stream)
  at 37-45%. So the limit is the agent's per-packet work (one read loop on the TUN and one on the mux, 1280-byte
  packets, about 100 000 packets a second), not the mux or WireGuard. Plain tsnet to tsnet on one computer
  does 820/690 MB/s; the member through a gVisor machine simulator 35 up/222 down (the simulator is slower than
  a kernel; not a limit of the product).
- **The program asked the router to open a port.** The first E2E run with a meter on the test namespace's only
  way out saw `udp 10.99.0.2 > 10.99.0.1:5351` (NAT-PMP) every few seconds: tsnet's port mapper (UPnP, NAT-PMP,
  PCP) talks to the default gateway and asks it to map a port. On a user's network that is a change to a device
  that is not ours, against the rule about objects we did not create. The program now sets
  `TS_DISABLE_PORTMAPPER=1` through `envknob` unless a person sets `INCUS_PROVISION_TS_PORTMAPPER`; the scenario
  `tailnet_hermetic` (meter must count 0) is what keeps it so. (A build with `ts_omit_portmapper` would remove it
  altogether.)
- **Tailscale's test control server has no "online" for a node it stores**, and it cannot tell a device that logged
  out: `AllNodes()` gives `Online` unset (only `AllOnline` marks peers), the logout request is not handled (the
  record stays, the key does not expire) and `AwaitNodeInMapRequest` stays true once a node polled (its channel is
  never removed). The first versions of `tailnet_enable` and `tailnet_disable` waited 60 s and failed. The
  simulation now answers "online / loggedout" from the host program's own log lines ("device is up", "device
  logged out"); against a real tailnet the first peer's status is used (`Online`).
- **Three real bugs the scenarios found in the member itself**: (1) the "host unreachable / prohibited" answer
  came from the address next to the destination, which was the sender's own address (the machine at .1 asking
  .2): its kernel dropped it as a martian and `connect()` waited 10 s instead of failing at once
  (`netframe.Unreachable` now never answers from the sender's address; test added). (2) The program served SSH on
  port 22 of every device (the first trial's feature), so a connection to port 22 of the node was answered by
  the node, not by the machine; it is now off unless `--ssh` is given. (3) A machine that was destroyed while
  its rule stayed in the policy kept its device (the daemon lists it as not_created); the supervisor now removes it
  (`TestReconcileDropsMissingMachines`).
- **A rule enabled a name, not a machine.** With the first version, a machine destroyed and made again under the
  same name (after `destroy`, from another box, by another project) got the old machine's tailnet access by
  itself, and kept its device and keys directory (the directory was named after the node name only). The rule now
  carries `instance` (Incus's `volatile.uuid`; `Engine.MachineID`), a mismatch or a missing one makes the machine
  "replaced"/"unbound" (listed as such, the program removes the device, every other request gets the same 403 as
  for a machine that does not exist), a person enables the new machine again, and `follow_recreate` is the
  explicit, weaker choice. The keys directory is named after the machine's identity as well. Tests:
  `TestAMachineMadeAgainIsNotEnabled`, `TestARuleWithoutAnInstanceEnablesNothing`,
  `TestMachineIDChangesWhenTheMachineIsMadeAgain`, E2E `tailnet_recreate`, `tailnet_copy`.
- **Keys of a destroyed machine need the control server to be logged out.** When it cannot be reached at that
  moment the program keeps the directory, marked `.logout-pending`, and tries again every 30 s (and for
  directories nobody uses, found after a restart); it deletes them when the logout has worked. The device stays
  listed (offline) meanwhile. Test: `tailnet_destroy_keys`.
- **"Can't tell" must never read as "not there" or as "enabled".** Two faults of the same kind, found by reading
  what the first fix did on a real Incus. (1) `Engine.MachineID` failing (the machine was being made again) was read
  as "enabled", so a machine under re-creation started a device of its own for a moment; it is now the state
  `unidentified` (not enabled; `TestAMachineThatCantBeIdentifiedIsNotEnabled`). (2) The mirror fault: while the
  daemon has not read Incus (it has just started; Incus restarts) it knows no instance, so every machine looks
  destroyed and the program would have logged every device out and deleted its keys at each restart of the daemon (a
  window of about 25 ms in the E2E runs, as long as the restart of Incus in real life). `MachineID` now answers 503
  until Incus is ready and `GET /machines` refuses the whole list with 503; the program keeps its devices when the list
  is refused (`TestMachineIDWhileIncusIsDownIsUnavailableNotMissing`, `TestAListThatCantBeToldYetIsUnavailableNotEmpty`).
- **A test harness fault that hid a real gap.** `tailnet_enable` returned as soon as the control server said
  "online" and the program log had *any* "link attached" for the node. A machine enabled again has a new device with
  the old one's name and the old lines are in the log, so the call returned before the new device's link existed and
  the first ping got the agent's own "host unreachable". It now waits for the last "link attached" of the node to
  come after its last "device is up" with no "link ended" after it (`tailnetWaitMember`).
- **The harness read the OLD device's address.** The control server keeps the record of a device that logged out;
  a machine enabled again has a new device with the same name. `findNode` took the first match (the oldest), so
  `tailnet_enable` returned the old address and the peer's ping went nowhere. It takes the newest now.
- **The simulated control server could not be made to go away.** `httptest.Server.Close` does not close connections
  that were hijacked from it, and the Noise sessions of the control protocol are hijacked, so "control server away"
  left every device's session open and the logout still worked. The simulation tracks the connections it accepted and
  closes them with the listener, and brings the server back at the same address (`tailnet_call("control", down=...)`),
  which is what `tailnet_destroy_keys` needs: the logout of a destroyed machine's device can't be done while it is
  away, so the keys stay in a directory marked `.logout-pending` until it can.
- **Cost, measured.** Daemon +147 KB of 60.5 MB, linux agent +193 KB of 11.6 MB, new program 24.7 MB stripped
  (9.7 MB gzip); idle program: 33.5 MB and 0.13% of a core with one machine, 91 MB and 0.14% with ten.
- **Licences**: `make e2e-pkg` fails in the tree with the trial's modules until
  `packaging/notices/inventory.txt` has entries for the new modules (and for godbus, still `// indirect`
  through tailscale); `filepath-securejoin` is undecided in the main tree already.

- **Rebase.** Main moved several times during this work (clipboard, usage charts, launcher, docs site). The patch is now
  made from a snapshot of main's source (`git ls-files -co --exclude-standard`) plus the work, by `mkrebase.sh` and
  `mkpatch.sh`, not from a hand-kept list; a file that both main and the work changed stops the script until it has
  an explicit edit (`go.mod`, `go.sum`, `Makefile`, three Go files; `testing.md` is regenerated). Every line the patch
  removes from a file of main is listed with its reason in `tailscale.md` ("Putting it into main"): 17 lines in 7
  files, all realignments, list extensions or the move of one `go.mod` line. A heuristic that failed once: telling the
  work's edits from main's newer files by file time; two files the work tree had refreshed from main later looked like
  edits. A file that is byte for byte what main had at a known time is main's. With the log feature (the log feature, merged before) the only conflict is one line, the capability list in `internal/agent/guest/shell.go`; the
  combination builds, vets and passes the tests of the packages that both touch.
- **Result.** On real Incus (podman environment, simulated control server only): all `tailnet_*` scenarios pass
  (12; `tailnet_real_member` skipped on purpose), and `tailnet_lifecycle`, `tailnet_destroy_keys`, `tailnet_recreate`
  and `tailnet_copy` passed three more times in a row. `go test -race ./...` passes on the rebased tree.

Not done or unproven: a real tailnet (Funnel, HTTPS, key expiry, tags and ACLs, the real DERP path), a VM
guest, Windows (refused with a message that names wintun), NetworkManager/resolv.conf images beyond reading
the code, memory against a large tailnet.

## 2026-12-18: what a person needs for a machine on the tailnet (API, daemon, program status, CLI, package)

Built on top of the trial above; the web page is left for later. What was decided and learned:

- **Only a person enables a machine.** Through the API (UI login or the socket) and `incus-provision tailnet enable`;
  never the Vagrantfile and never MCP, because a project that was only cloned must not be able to put a machine on the
  user's tailnet with that tailnet's tag. The daemon keeps the list (`tailnet.json`, 0600) keyed on Incus's
  `volatile.uuid`, builds the narrow socket's policy in memory, and the policy file and `--narrow-*` flags are gone. With
  the feature off there is no service, no file and no goroutine (tested).
- **A second package, built like the log package.** `incus-provision-tailscale` (static, 7 MB, no libc dependency),
  `Depends: incus-provision (= same version)`, Suggested by the main one. Installing turns nothing on and starts nothing:
  a unit that is skipped without the key file, that takes the key as a systemd credential (never an argument or a
  variable), runs as its own user with no capabilities. Purge deletes the keys and says so; the auth key file is the
  person's and is never touched.
- **SSH is per machine and off by default.** `ListenSSH` on the node shadows the machine's own port 22 from the tailnet,
  and the first trial found it has no SFTP and no forwarding. So the choice is a field (`ssh`), the question says all of
  that, and the daemon refuses a session (403, field `ssh`) for a machine that did not ask. Closing and listening again
  when the choice changes works on a real Incus. SFTP is built the cheap way: `subsystem sftp` runs the guest's own
  `sftp-server` through the same session, as the signed-in user, from a fixed list of paths; scp works with it (OpenSSH uses
  SFTP). A guest without it says so in words (status 127). The agent's file function is upload-only and was not a base for it
  (assessment in `tailscale.md`). Port forwarding stays out.
- **The web client of tsnet is left out of the program** (`-tags ts_omit_webclient`). `tailscale.com/client/web` embeds a
  JavaScript bundle and a font whose licences are not in the module's one LICENSE file, and the program never serves a web
  client. Building without it keeps the licence inventory honest. `notices.py` lists the program with the same tag,
  `build.sh` and `verify.sh` refuse a program that contains the module. All 29 modules that only this program links are
  permissive (BSD-2/3, MIT, Apache-2.0; gVisor is a mix of those); the one non-permissive entry, `filepath-securejoin`
  (MPL-2.0), is the daemon's and was accepted before.
- **A bug in `notices.py generate --no-ui`:** it dropped the npm entries from the inventory but not from what the build
  has, so it said "inventory.txt is out of date" whenever a built web UI was lying around. Fixed for all packages.
- **A correction to the earlier report:** the patch does change `go.mod` and `go.sum` (82 requirement lines added,
  `golang.org/x/text` moved from indirect to direct, no existing version changed). What the log feature's collision
  analysis found is that there is no *collision* in `go.mod` (the log tree's `go.mod` equals main's).
- **State words.** The overview has `off, pending, up, link_down, halted, replaced, missing, program_away, error`. An agent
  that is too old, and Windows, show `link_down` with the agent's own sentence rather than an extra code. The machine view
  does not embed the tailnet state: pages use the `tailnet` event and a `GET` per machine.

## 2026-12-18 (third entry): the SFTP run found that ListenSSH has no subsystems

- The SFTP scenario failed on a real Incus with "ssh: subsystem request failed" and no text from the machine. The reason:
  `tsnet.Server.ListenSSH` builds its SSH server with a session handler only, so a `subsystem` request is refused by the
  library before our code sees it. The unit tests of the session code passed because they never went through an SSH server.
  Decision: the program serves SSH itself (`tsnet Listen(":22")` plus `gliderssh.Server`, the library tailssh uses): same
  login-name check by WhoIs, own host key in the device's state folder, session channels and the `sftp` subsystem only, no
  port forwarding. New unit tests use a real SSH client against that server object (`sshserver_test.go`), with SFTP of a
  binary file.
- `tailnet_status` answers lacked `incoming_only`, `dns`, `ssh` and `follow_recreate` when false (`omitempty`), though they
  are plain booleans of the contract. They are now required in `api/openapi.yaml` and always sent;
  `api/tailnet_contract_test.go` compares what the Go type sends with the contract's required list and properties.
- **The device's name is a DNS label we make.** Machine and environment names (Vagrant compatible: capitals, dots,
  underscores) were joined and given to tsnet as they were. Read in the module and tried with the test control server:
  the client passes `Hostname` unchanged into the host info, and the test control server uses it unchanged, so
  `Web_1-My_Shop`, `web.1-shop`, `web-1-shop-` and an 80-letter name all joined and got a MagicDNS name that no resolver
  accepts. The real control server is known to sanitise names, but nothing here may talk to it. So the daemon derives a
  label (`narrow.DeviceLabel`: lower case, other characters become hyphens, 63 at most, with a six-digit hash when too long
  or when another enabled machine has the same text), keeps the label in `tailnet.json` so that it never changes while
  the machine is enabled (collisions are decided by what is stored, not by the order of events), and the program reports
  the name the network assigned (`assigned`), which is what `ssh` is given.

## 2026-12-19: Tailscale membership merged into main; the command line moved to kong; a restore looked like a destroy

- **Merge.** Main moved a lot while this was built (log storage, Windows boxes from ISO, kong, public URLs). No Git history, so a
  three-way merge per file (`git merge-file` on plain files). 16 files conflicted, all by both sides adding to the same list
  (error codes, tags, capabilities, caps of the E2E harness, settings, notices inventory, Suggests); each was resolved by keeping
  both. Three needed thought: `internal/config/config.go` (the work's `Tailscale` setting between main's `Logs` type and the
  struct), `internal/daemon/daemon.go` (`initTailnet` before the uploads and the ISO inspector), `packaging/deb` (Suggests now names
  both the logs and the Tailscale package; the check of the work said "and nothing else of ours", now untrue).
- **Kong.** `tailnet` is `TailnetCmd` with `status` (default, `default:"withargs"`), `enable`, `disable`, each embedding
  `machineArgs`; `--[no-]dns` and `--[no-]wait` are `*bool` with `negatable`. One consequence: a word after `tailnet` that is no
  subcommand is a machine name for `status`, so `tailnet funnel` is "no machine named funnel", not a usage error (the test says so).
  The inventory in `cli_model_test.go` has the four entries.
- **A snapshot restore looked like a destroy.** After the merge `tailnet_lifecycle` failed one run in three on a real Incus: the
  restore step ended with the device logged out and a new one with another address, and the scenario pinged the old one. The
  daemon said "no machine named web": while the restore operation runs, the engine's view of the instance is gone for a moment, and
  the policy treats "can't tell" as "not enabled" (a decision made earlier so that a machine being made again does not start a
  device), and then a missing machine's device is removed. Fix: `MachineID` answers 503 (unavailable, the program keeps its
  devices) when the instance is not in the view while an operation holds the machine; after the operation a machine that is not
  there is not there. Test: `TestMachineIDWhileAnOperationHoldsAMissingMachineIsUnavailable` (fails without the fix). The same
  scenario, five runs in a row, passes with it.
- **What "who may sign in" means for SSH, said plainly.** The program's own SSH server asks for no password or key and does not
  consult the network's SSH rules (the `ssh` section of a policy); a device that the access rules let reach port 22 gets a session as
  the machine's normal user, and any other user name is refused. The question of `tailnet enable --ssh` and the API text said
  "the network's access rules decide who may sign in"; they now say what is true. The docs say to write the rule for port 22 and the
  key's tag.
- **Docs.** `docs/tailscale.md` (overview, first steps) and `docs/tailscale-reference.md` (every command, setting, file, state, the
  life cycle, the API, limits, troubleshooting, security), with a "Tailscale" group in the site's sidebar. Reaching the web UI through
  a tailnet is a separate text in `docs/configuration.md` and stays there.

## 2026-12-19: OTLP in the guest agent, kept beside the logs; what the prebuilt store already did

- **Nothing was missing from the prebuilt IMBH library.** A probe showed ingest ops 1, 2 and 3 (logs, traces, metrics) and SQL over
  `spans` and `metrics_gauge|sum|histogram|exp_histogram|summary`, so the native part was not rebuilt. The probe's findings that
  mattered: `trace_id` and `span_id` are fixed-size **binary** columns, so a string comparison fails at planning
  ("FixedSizeBinary(16) = Utf8") and the error was hidden by a helper that treated any error as "table missing"; use `X'hex'`
  literals. Times are timestamps (`CAST(col AS BIGINT)` gives nanoseconds).
- **The agent forwards bytes; the daemon decodes.** An agent that decoded protobuf would be bigger and would parse what a guest
  sends with the guest's own privileges. Decoding with only the OTLP message packages kept gRPC out of the daemon too.
- **Two things that looked fine and were not:** the memory and IMBH stores disagreed on the case of a span's kind and status
  (`SERVER` against `server`, `UNSET` against empty): a conformance suite run on both (`storetest.RunTelemetry`) found it.
  `SetMachineLogs` rebuilt the person's stored choices from the logs setting alone and so would have forgotten the telemetry
  choice; it now keeps the other fields (test `TestSettingLogsKeepsTheTelemetryChoice`).
- **MCP got a permission of its own, `observe`.** A token for terminals need not read a week of logs. The tools are bounded
  in rows, bytes and range, fence everything a machine wrote (a test puts a forged end-of-fence line and an escape sequence in a
  span name and an attribute), and a test makes sure a token without the permission, or for another environment, reads nothing.
- Two failures that are not this work: `TestADaemonRestartNeitherLosesNorDoublesAnEntry` timed out once under a full-package run
  and passed alone; `TestOnlyTheStandardDescriptorsAndTheLifelineSurvive` fails on main.
- **IMBH's sort has a small memory pool (8 MB).** `SELECT * FROM spans ... ORDER BY` over spans with attributes failed with
  "Not enough memory to continue external sort", and the helper's "any error is an empty answer" hid it as an empty trace. Queries
  that fetch rows now sort in Go; only aggregates (small rows) sort in SQL, and the helper treats only "not found" as empty.

## 2026-12-19: the Tailnet web UI, and a path unit for the auth key

- **What is shown is what the API has.** The design (`design/tailnet-web-ui.md` part 2) listed a sign-in link, SSH users, enabled
  ports, refusals and Funnel. None of them is in the API (machines join with an auth key, a session runs as the machine's one
  normal user, ports and Funnel are not built), so the page has the host program's state, the tailnet's name, `auth_key_set`,
  `problems` and the members with `assigned`/`node`, state, message, addresses and settings. The plan says what was left out.
- **The key never rests in the page.** The dialog's field is a password input, emptied before the request leaves (not after the
  answer), and only the daemon's field message is shown. A unit test and a browser spec send a sentinel key and look for it in
  the page, storage, the mock's calls and its trace. The page also refuses to send over plain `http://` from another address,
  as the daemon does.
- **A path unit instead of a manual restart.** The program takes its key through `LoadCredential`, read when the service starts,
  so a key set through the API had no effect until `systemctl restart`. `incus-provision-tailscale.path` watches the key file
  (`PathChanged`) and starts `incus-provision-tailscale-reload.service`, which restarts the service only if a person enabled it
  and a key is there (removing the key must not stop devices that have joined). `Also=` in the service's `[Install]` enables the
  path unit with it, and the package's scripts stop and purge both. `verify.sh` checks the files, the `Also=` and the guard.
- Not done in this round: the per-environment auth key (API, CLI, program and storage). It changes the narrow-socket protocol and
  the program's node creation, so it gets its own round; TODO.md keeps the item.

## 2026-12-19: worker descriptor test failed on the runtime's poller

`TestOnlyTheStandardDescriptorsAndTheLifelineSurvive` began reporting "0 1 2 3 7 8".
The extra descriptors were an epoll and an eventfd: the Go runtime's own poller,
not anything inherited. The worker now links protobuf (via `api` -> `otlpintake`),
whose init opens the executable (detrand) and so starts the poller. Inherited
descriptors were all closed already; `closeInherited` has always spared the poller
(closing it kills the runtime), but the probe printed it. The probe now skips it
through the same `isRuntimePoller` check. Nothing leaked from the daemon.

## 2026-12-19: Four faults found on a real Windows Server 2025 machine

- Terminal hint: the screen list said `enabled: true` for a Windows machine's desktop (its agent's status says enabled), so
  the Terminal tab told people that programs started there open on the desktop. They don't (the terminal is a service's).
  `desktopInfo` now reports `enabled: false` for a Windows guest (`TestAWindowsDesktopIsNotOneThatTerminalsDrawOn`, failed
  before; mock e2e "on a Windows machine the terminal does not say ..." with `windows_guest` in the mock).
- `Get-ComputerInfo` / `GetBufferContents` in the terminal: "Access is denied" 0x5 reading the console output buffer.
  Cause found with a small C# harness run as SYSTEM through `incus exec`: a pseudo console made by SYSTEM with PowerShell
  as the user on it fails for every `ReadConsoleOutput` (also with the linked token, and with the token moved to session
  0); SYSTEM-to-SYSTEM and user-to-user work. Fix: the pseudo console is made by a helper that runs as the user
  (`conpty-host`), see windows-internals.md. Real check after the fix: `Get-ComputerInfo | Format-List`, `exit 5` gives
  status 5. A resize through the frames is covered by unit tests of the frames only (not run on the machine).
  `ShellMain` (the fallback over Incus's own console) still has the old limit: its console belongs to Incus.
- Elevation: `WTSQueryUserToken` gives the filtered token of an administrator, an S4U logon gives the elevated one, so
  `net user` worked while nobody was signed in and failed after the first sign-in. Decision: always the elevated (linked)
  token for the machine's user (`privileged: false` is the machine's user, who is an administrator; a Linux terminal as
  that user can use sudo). Checked on the machine with someone signed in: High mandatory level, `net session` succeeds.
  `net user vagrant *` prompts without echo (cancelled with ctrl-c; no password was changed, nothing was created).
- `config.vm.guest`: the CLI cannot know the box's system before mapping (it maps offline, and the box has no `os` field in
  the API), so both messages now name the setting: the daemon's "is a Linux path and this box is Windows ... add
  config.vm.guest = :windows", the CLI's "the guest path ... is a Windows path: if the box is Windows, add ...". Not
  auto-detected on purpose; documented in docs/windows.md.

## 2026-12-19: A key for each environment (Tailscale)

- Decision: an environment can have its own auth key; its machines join with it, others with the host-wide key. The key is
  used only when a device registers. Ephemeral follows the key. One control URL for all; keys of different tailnets give devices
  that cannot reach each other (documented). Each machine is its own `tsnet.Server`, so the key option is per node.
- Where the key lives: the daemon holds it in memory only, long enough for the host program to fetch it
  (`GET /env-keys/pending` on the narrow socket), store it 0600 in `<state>/.env-keys/` (0700) and acknowledge it
  (`PUT /env-keys/{env}/stored`). Only then does the daemon record "this environment has a key" in `tailnet.json`
  (`env_keys`; no version bump, old files load). If the program does not answer in 20 s the request is a 503
  `program_away` and nothing is kept; a key in a file the daemon wrote would have made it a second custodian.
- The program deletes key files of environments the daemon no longer lists, which is how both `key remove` and
  environment deletion take effect. The daemon forgets only on the explicit `EnvironmentRemoved` event, not on a snapshot
  that lacks the environment (an Incus not yet ready would lose keys). Destroying a machine keeps the environment and its key;
  the e2e scenario checks that.
- A refused or expired key is reported as "the auth key of environment X" or "the host-wide auth key", with the library's text
  cut of the key. Found with the real Tailscale test control server: it re-checks the key when an already registered
  device registers again, so a node always gets the key that applies (a wrong one would fail a restart).
- Found on the podman run: a device whose key was refused stayed in error for good, because `start` returned. It now tries
  again with growing waits (3 s to 30 s) and the key kept at that time, so setting the key again is enough (test:
  `TestADeviceWhoseKeyWasRefusedJoinsWhenTheKeyIsSetAgain`, fails without the retry loop).
- Completion: the generated shell completion handled two levels only; `tailnet key set` is the first third-level command,
  so the generator and its test now handle three.
- Evidence: `tailnet_env_keys` (two environments, two keys, the control server accepts one key at a time, sentinels found
  nowhere but the 0600 files); unit tests with the real test control server in `cmd/incus-provision-tailscale`; sentinel
  tests in the API, the CLI and the web UI (vitest and Playwright).

## 2026-12-19: Telemetry in the web UI, and protobuf out of the CLI

- **Why the CLI had protobuf.** `api` itself was already plain (no protobuf, no OTLP). What pulled `google.golang.org/protobuf`
  and the OTLP protos into `cmd/incus-provision` and the MCP script worker was the chain `engine` -> `logstore`, because the
  in-memory store (`Memory`) lived in `logstore` next to the interfaces and decoded OTLP for its traces and metrics. Fix: the
  interfaces, queries and the registry stay in `internal/logstore`; the memory store (and its OTLP decoding) moved to
  `internal/logstore/memstore`, which registers `"memory"` itself (the daemon links it with a blank import, as it does the
  remote store). Tests and the fake engine use `memstore.New`. Evidence, `go list -deps`: protobuf/OTLP packages 34 before, 0
  after for the CLI, the worker, the agent and `api`. Sizes (linux/amd64, same flags, before -> after): CLI 35.1 MB -> 32.4 MB;
  agent 17.27 MB -> 17.26 MB (it never had them); daemon 79.0 MB -> 79.0 MB (it needs them: the intake); the worker is part of
  the daemon binary (`worker.Main` re-executed), so its size is the daemon's, and its dependency list is what is guarded.
  Guard: `api/deps_test.go` runs `go list -deps` for `api`, `client`, the CLI, the agent and the worker and fails on protobuf,
  the OTLP protos, `otlpintake` or `memstore` (the same filter finds 36 packages for `internal/daemon`, which needs them, so it
  does bite).
- **Web UI decisions** are in `.agents/docs/design/observability.md`, "Step 3, the web UI": one Telemetry tab with Traces and
  Metrics views (the tab bar had six already); a waterfall of buttons in a list, not a canvas; histograms drawn as their mean
  because the API has no buckets; the daemon's "cut" values are only inferred from their length (the API has no marker).
- **Not done, and why.** The daemon-backed e2e harness cannot feed OTLP (no hook in the fake-engine daemon; `Fake.WriteOTLP`
  is for Go tests), so its spec covers the switch, the status and the empty lists against the real REST layer, not data; data is
  in the mock specs. The mock's traces and metrics are made up, so the page was not looked at with a real SDK's output.


## 2026-12-19: One header on every tab of the machine page, and the busy pill as a menu

- **What was odd.** `.content.wide` (Terminal and Screen only) put the page head and the action bar on one row, with tighter
  tab paddings; the other tabs had the actions on a row of their own below the title. Switching tabs moved the buttons and the
  tab bar. The "Full width" entry above explains why those two tabs are wide; the single-row header was a side effect of
  saving height there, not a decision about the header.
- **Decision.** Every tab uses the single-row header (`.machine-top`, no longer under `.content.wide`): title, state, busy pill
  and badges on the left, the action bar on the right, wrapping below on a narrow window; notes and notices keep a full-width
  row of their own on all tabs. Tab paddings: the tight ones (the old Terminal/Screen ones) everywhere, not the roomier default. A first try with the default ones everywhere cost the Screen tab 0.5 px to 20 px of stage height and broke fit.spec/screen-kept/screen-notices (stage starts at 250.5 px instead of at most 250, 460 px high instead of 480); the other tabs lose 0.4 rem of air, which is little. The header's own bottom margin is 0 because it collapsed into the tabs' margin on a block page but not in the wide tabs' flex column (a 4 px jump). Notices use the compact style everywhere for the same
  reason (a different notice height would move the tab bar).
- **The busy line.** "Up running" is now the trigger of a menu (View log, Cancel last, destructive) built on the same Kobalte
  menu as the action bar's More, so a running operation no longer adds two buttons to the header, the cards and the box rows.

## 2026-12-19: No desktop for any virtual machine

- **What was odd.** A Windows VM listed `desktop` as available, and opening it was refused by the guest agent ("its desktop
  is its console"). Asked whether a Linux VM's desktop made sense either, the user decided: a desktop is for containers only.
- **Decision.** `desktopRefusal` (one function, `incusengine/desktop.go`) says a VM, Linux or Windows, has none; the listing
  says `available: false` with "A virtual machine's screen is its console", and opening one, installing its dependencies,
  setting its keymap and the non-console launch routes are refused with `screen_unavailable` without asking the agent. The
  console's applications, launch and (Windows) windows routes are not touched. The web page shows a VM's Screen tab with the
  console only; MCP texts and docs say containers only. No test ever opened a desktop in a VM (no e2e scenario did; the
  Go rig for a Windows console opened one only to start the fake guest, which it no longer needs).
- **Why.** A VM already has a screen of its own; a Linux VM's desktop was never tried on a real one, and a graphical program
  in a VM runs in a desktop environment on the console, or in a container. The guest agent's VM desktop code stays, dead;
  TODO.md has the decision on removing it.


## 2026-12-19: console sign-in of Windows machines

- **What.** At `up`, a Windows VM gets a password for its user made by the daemon (crypto/rand, 28 characters of
  `A-X a-x 2-9 .`), set by the guest agent (`PUT /v1/signin`: `NetUserSetInfo`) and used for Winlogon's AutoAdminLogon with the
  password as the LSA secret `DefaultPassword` (`LsaStorePrivateData`), never as a registry value. On by default;
  `config.vm.provider :incus do |i| i.auto_sign_in = false end` turns it off (not part of the spec hash: no reload). Docs:
  `docs/windows.md#console-sign-in`.
- **Where the password lives (how it persists).** Three places: the host file `keys/INSTANCE/console-password` (0600, folder 0700,
  next to the SSH key; `/var/lib/incus-provision/keys/...` when installed; removed at destroy; the last three earlier ones in
  `console-password.earlier`), the account's password in the machine, and the LSA secret in the machine. The instance
  keeps only a record without the password (`user.provision.sign-in`). It is in no log, event, operation output, listing, note or MCP tool.
- **Change detection.** The agent asks `LogonUser` whether the host's password is still the account's (wrong password: 1326; the
  answers 1327-1331 and 1907 mean the password was right). If not, a person changed it (`net user vagrant *`, Ctrl+Alt+Del): the
  daemon does not overwrite it, switches sign-in off, says so in the machine's notes, and `incus-provision password --reset` takes the
  account back. The password is only replaced when the account still has the random one the agent made (`users.json` `random_password`),
  or the one the host holds, or one it held before (`Earlier`, for a restored snapshot: without this a restore of an older disk
  would look like a person's change), or on `--reset`.
- **Boxes.** `Package` of a Windows machine starts it, has the agent turn sign-in off, delete the secret and give the account a new
  unknown password, halts it, forgets the host copy, and only then publishes; a failure fails the packaging. A box never has the
  generated password. First `up` restarts a machine once ("Restarting so that the console signs in") when the console has no session.
- **Reveal.** `GET .../sign-in` (Unix socket and web listener; `no-store`; no MCP token, which `/mcp` alone accepts; refused over
  plain http away from loopback; ten a minute; logs "sign-in password shown" without the value). CLI `password`, Overview row.
- **Typing it.** The console has no clipboard sharing and the sign-in screen is the secure desktop, so pasting does not work. The
  Screen tab has **Type password**: `POST .../screens/{id}/type-password`; the daemon writes the key events into the inputs
  channel of the person's own viewer (`screensession.Session.TypeText`, between two messages of the viewer's own stream, under a
  lock), as keys of physical positions. That is why the set has no `Y`, `Z` (swapped on German), `-` (another key on German) and no
  other symbol: `A-X a-x 2-9 .` is the same physical keys on US, JIS and German. A password from before this (with `-`, `Y`, `Z`)
  is refused for typing and `password --reset` makes a good one. Same refusals as the reveal route, plus: not a watch, not a screen an AI
  client holds. Enter is the person's. Logged as "sign-in password typed", never the keys.
- **Copy button.** The label is "Copy" / "Copied" / "Copy failed" stacked in one grid cell, so the width does not change; the accessible
  name is the long one ("Copy password") and the status "Password copied".
- **Typing: the stream's framing.** The first real try said "the keyboard is busy": the daemon framed the viewer's
  inputs stream as mini-header messages because the viewer offers them, but SPICE uses the mini header only when the server's link
  reply offers it too, so the daemon lost the framing and (rightly) would not write into the middle of a message. The injector
  now reads the server's reply on its way to the viewer (`learn`, without any lock the up pump holds: the up pump waits for
  the screen while the screen may be waiting for the down pump) and takes the mini header from both. Injected writes have a 2 s
  deadline so a stuck screen can't hold the viewer's keys. Side effect: the "a person is at the keyboard" sniffer is now right on a
  real console too (it was in its "lost: treat as a person" mode).

## 2026-12-19: The Tailscale program is in the main package, and a person turns it on with one step

**Why it was separate.** The entry of 2026-12-18 chose "a second package, built like the log package. `incus-provision-tailscale`
(static, 7 MB, no libc dependency), `Depends: incus-provision (= same version)`, Suggested by the main one", and the build script
said it was so "that the daemon's package stays small and the computers that never use the feature do not carry a 25 MB program"
(the design note: "Who does not use it does not install it"). The log package is separate for a hard reason (glibc 2.35, 82 MB); this
one had no such reason.

**Why that changed.** Ergonomics, said by the owner: the WSL image left it out for being a separate package, and turning it on took
four steps in four places (install, config.yaml, restart, `systemctl enable --now`, plus a key file). The cost of carrying it is 7 MB
in the download. The safety reason stays, differently: the feature is off by default, and nothing of it runs or listens until a
person turns it on (no `[Install]` section, the narrow socket does not exist while it is off).

**What was built.**
- Program, three units, `tailscale.env` (a second conffile) and the sysusers line are in `incus-provision`; `Replaces`/`Breaks:
  incus-provision-tailscale (<< version)`. The upgrade is tested in a container (`packaging/deb/test-tailscale-upgrade.sh`): dpkg
  moves the files, the edits of `tailscale.env`, the state of the devices, the user and group stay, the old enable links are
  removed (`postinst`). Finding: the old package ends in state `rc`, not gone; purging it would run its postrm and delete the keys,
  so the docs say to `dpkg --remove` it. Nothing can change the old package's scripts.
- One step: `PUT /tailnet {"enabled"}` (`incus-provision tailnet on|off`, the switch on the Tailnet page). The choice is persisted
  (`tailnet-feature.json`); `tailscale.enabled` in config.yaml (now a tri-state) forces it and the switch is refused with
  `tailnet_locked`. The daemon opens or closes the narrow socket and starts/stops the units itself (it is root and already runs
  systemctl; no polkit).
- **Deviation from the lead's wording** ("never start while feature off; start when a key is there"): the service is started
  whenever the feature is on, key or not, because an environment's key can only be given while the program runs; with no key it
  contacts nothing. "Never while off" is enforced twice: the daemon does not start it, and the unit has
  `ConditionPathExists=/run/incus-provision/narrow.sock`, so `systemctl start` is skipped while off. A reconcile loop (20 s) restarts
  a stopped service while the feature is on (a manual `systemctl stop` lasts up to 20 s; off is how to keep it stopped).
- **Host key optional (bug).** The unit needed `tailscale.authkey` (`LoadCredential`, `ConditionPathExists`), so an environment-only
  setup could not run the program at all, and a machine without a key fell through to tsnet's interactive login. Now the service has
  no condition on the key; `ExecStartPre=+` copies the file (when not empty) to the service's own `RuntimeDirectory` (0400); the
  program reads `$CREDENTIALS_DIRECTORY/authkey` or `$RUNTIME_DIRECTORY/authkey`. Still never an argument or a variable
  (the container test and the scenario check `/proc/PID/cmdline` and `environ`). A machine with no key for its environment and no
  host key is `error`: "no key for this environment or host: ...", without contacting the network (`TestWithoutAHostKeyOnlyTheEnvironmentsWithAKeyJoin`).
- The e2e simulation runs the program itself, so its configuration says `manage_service: false`; it now gives the program a
  simulated host key unless `tailnet_start(host_key=False)`. New scenarios: `tailnet_env_keys_only`, `tailnet_switch`, `tailnet_service`
  (the real units in the podman container).
- Seen: `internal/tailnet` `TestAnEnvironmentKeyIsHandedToTheProgramOnce...` failed once under load (three hand-overs) and passed on
  rerun; not caused by this change, not fixed.
- The test container has no python3: helpers there are shell/perl.
  Second cause, found by the second real try: the viewer offers protocol auth selection, so it sends the chosen mechanism (4 bytes)
  before the 128-byte ticket; the sniffer expected the ticket at once and was off by four bytes. It now adds the four when
  both sides offer the capability.

## 2026-12-19: the screen viewer's painter: measured first, then WebGL2 with a fallback

**Asked:** see whether a GPU painter (WebGL2) would make the Console and Desktop viewer cheaper than `putImageData`, measure
before and after, and keep the 2D path where it wins.

**What was added.** Timing in the worker (`web/src/screen/perf.ts`: rings of 512 frames, upload and draw time, interval, damage
area, frames painted and joined) and in the wasm client (`Stats.DecodeNanos`, `LZ4Nanos`, `DamagePx`, `DamagedMsgs` and a bounded ring of
the last 1024 per-message times; the old `drawTimes` slice grew to 200000 entries and nothing in the page drained it). They are read
through `stats().perf` and shown in a "Performance" disclosure in the Screen tab. A measuring rig: `internal/screen/perfdesk` (our
compositor and SPICE server with a scrolling-text window, a full-window animation and a resizing screen), `web/e2e/perf-screen.spec.ts`
(`PERF=1 E2E_PAINTER=2d|webgl2 scripts/pw.sh e2e/perf-screen.spec.ts`), and the browser processes' CPU time from
`SystemInfo.getProcessInfo`, since the worker can only time its own calls and the GPU process's share is where raster and
compositing show up. Then the painter (`painter.ts`): `webgl2` (one texture, `texSubImage2D` straight from the wasm memory with
row length and skips, one triangle, the drawing buffer at the box in device pixels) or the old 2D path, chosen once in the worker.

**Numbers** (headless Chromium in the Playwright image, no GPU: WebGL is SwiftShader, so only the comparison between the painters
means anything; the page is 1160x658 in the stage; 8 s a workload, two runs each, means; "worker busy" is decode plus paint time of the
worker; CPU % is of one core, from the browser's own process times; the GPU process idles near 50% here on software
compositing, so look at the difference between rows):

| source / workload | painter | fps | upload p50 / p95 ms | decode p50 ms | worker busy | renderer CPU | GPU process CPU |
|---|---|---|---|---|---|---|---|
| compositor, idle | 2d | 0 | - | - | 0% | 3.5 | 53 |
| compositor, idle | webgl2 | 0 | - | - | 0% | 3.4 | 56 |
| compositor, terminal scroll (800x480 window, 30 Hz of scrolling, 60 messages a second) | 2d | 60 | 0.10 / 0.20 | 1.2 | 8.1% | 27 | 63 |
| compositor, terminal scroll | webgl2 | 60 | 0.10 / 0.20 | 1.2 | 8.3% | 51 | 213 |
| compositor, full-window animation (a window as large as the screen, 30 Hz) | 2d | 59 | 0.10 / 0.30 | 1.7 | 15.5% | 85 | 68 |
| compositor, full-window animation | webgl2 | 60 | 0.10 / 0.30 | 1.65 | 12.1% | 93 | 200 |
| compositor, guest resizes every 0.5 s | 2d | 6.4 | 0.25 / 3.35 | 1.8 | 2.1% | 13 | 66 |
| compositor, guest resizes every 0.5 s | webgl2 | 8.4 | 0.10 / 0.50 | 1.4 | 1.4% | 16 | 86 |
| scripted server, full repaint at 30 Hz (1000x600) | 2d | 29 | 0.30 / 0.50 | 2.05 | 7.3% | 78 | 63 |
| scripted server, full repaint | webgl2 | 28.5 | 0.25 / 0.45 | 2.1 | 7.6% | 90 | 127 |

Where the time goes: in this browser the wasm client's decode and draw (1.2 to 2 ms a message, 91 to 94% of it LZ4 on the compositor's
stream) is five to ten times the time spent handing pixels to the canvas (0.1 to 0.3 ms), and the wire is small (terminal 5.6 MB/s,
animation 42 to 57 MB/s of LZ4). The viewer re-sends the damage's bounding box, not its parts: a terminal scrolling one line at 60 messages a second
is given about 45 MB/s (175 Kpx a frame) while 5.6 MB/s came over the wire. Frame to frame is flat: a GPU painter does not change how often a
frame can be made, because the worker's budget is the decoding.

**What it says.** (1) Software WebGL is clearly worse than the 2D canvas: the GPU process's CPU is 2 to 3 times as high for the same
frames (213% against 63% on the terminal), which is why `auto` refuses a software renderer (`SOFTWARE_RENDERER`, plus
`failIfMajorPerformanceCaveat`) and uses the 2D path there; this container, and any browser without a GPU, gets 2D. (2) The worker's own
numbers hardly change (upload 0.1 ms either way): what WebGL2 can win is on a machine with a GPU, in the compositing the page does with a
canvas of the guest's size scaled by CSS and in the upload path, and **that was not measured**: there is no GPU here. The default
(`auto` is WebGL2 on hardware) rests on the design, not on a number; the Performance panel and the switch below are how to
get the number on a Windows machine, and if WebGL2 does not win there, `auto` should return 2D (one line in `choosePainter`).
(3) A decode that is two to ten times the paint says that moving the draw operations (`draw.go`) to the GPU is the later question, and only
if a real browser shows decode and not painting at the top: kept in TODO.

**Decisions and findings.**
- A canvas can have only one kind of context, so WebGL2 is tried on a throwaway `OffscreenCanvas` first (`probeWebGL2`: context,
  both shaders, link, renderer string); the real canvas gets the 2D context when the probe says no. After a probe that passed and a real
  context that then failed (not seen), nothing can be done; the worker logs it.
- `WEBGL_lose_context` must be taken while the context is alive: `getExtension` on a lost context returns null, so the first version of the
  restore test never got its restore event. `screen-painter.spec.ts` loses the context through a test op, draws while it is lost, and
  checks that the old and the new pictures are there after the restore (it fails without the cached extension). The guest's pixels
  stay in the client's memory, so a restore is a whole upload, not a re-render. No switch to 2D on loss: the canvas can't take one.
- The screenshot reads the guest's pixels from the wasm memory (`surface()`), so it is the same for both painters and not scaled;
  the test compares the PNG's size with the guest's. Playwright's `playwright test` empties `test-results/` at its start, so the measuring
  runs write elsewhere (`test-results-perf/`, ignored).
- The drawing buffer is the CSS size of the canvas times `devicePixelRatio` (a `view` message from `layout()`, and a `matchMedia`
  watch for a change of density). NEAREST for 1:1 and whole-number enlargement, LINEAR otherwise; no mipmaps, so a reduction below one half
  aliases, which the browser's own scaling of the 2D canvas does not. The Fit menu has no new choice: "Actual size" and a resized
  machine screen are 1:1.
- Chromium 137 and later allows SwiftShader only when asked: the Playwright config passes `--enable-unsafe-swiftshader`, so a forced
  `webgl2` run works in the container and `auto` still chooses 2D in it (a test checks the reason is shown).
- To compare on a real machine: open the Performance panel on the same workload (a terminal scrolling, a video in the guest) after loading the
  page as `...?screen-painter=2d` and `...?screen-painter=webgl2` (or `localStorage["incus-provision.screen-painter"]`), "Start over", wait 10 s,
  "Copy the numbers". Worth reading: frames a second, upload p95, worker busy. The browser's task manager (Shift+Esc) shows the GPU process's CPU.

## 2026-12-19: where the console's picture is held up: arrival timing in the Performance panel

**Asked, and why.** A real measurement of a VM console (QEMU virtio-vga over SPICE, Chrome on Windows with a Radeon 780M, density 1.5) with
both painters: about 47 frames a second, frame interval median 16 ms but 95th percentile about 60 ms (gaps of three or four frames), paint
at most 0.7 ms (95th), decode 0.03 to 0.06 ms on average, no LZ4. The painters were not the limit; the gaps come from before the browser, and
nothing said where.

**What was added.** Timing of the display channel's messages, at each link, only while somebody asks:
- the browser (`internal/screen/client/arrivals.go`, stamped in `wsdial_js.go` when the `message` event is delivered, before decoding): time
  between messages (median, 95th, largest), counts of gaps over 33, 50 and 100 ms, draw messages against other messages, draws per burst,
  bytes a second, and the time from arrival to the frame being taken;
- the daemon (`internal/screensession/relaystats.go`, `GET .../screens/{id}/stats`): per chunk, the wait for the machine's next chunk, the time
  to write it to the browser's WebSocket, the same gap counts, bytes a second each way, slow writes;
- the panel puts both next to each other and names the first link where gaps show (`web/src/screen/verdict.ts`), and "Copy the numbers" has
  both sides and the verdict.

**Decisions.**
- *Wait, not arrival gap, at the daemon.* The pump reads, writes, reads: the gap between two reads includes the write. If a slow browser connection
  made the write long, the daemon's input would look like a gap at the machine, and the verdict would blame QEMU for the network. So the
  daemon's gap is the time spent in `Read`, and the write's time is the relay delay. The order of the verdict is the data's: machine, then daemon,
  then network. "In the daemon" means that it waited to hand the data on (the connection is slower than the data, or the daemon is starved); it
  can't tell those two apart and says so.
- *Unit is the WebSocket message.* The daemon does not parse SPICE downstream: it writes what it read (up to 64 KiB) as one message, so a
  browser message is a daemon chunk and the two sides' gap counts are comparable. Draw messages are counted in the browser, where the client
  already parses them. A pause of 2 s or more is a still screen (`idle`), not a gap.
- *Cost.* Off, one atomic load a chunk (daemon) and a message (browser). On, a clock reading and a few array writes under a mutex; fixed rings of 1024;
  nothing logged. Turning on is the first request (the first daemon answer is empty), the daemon stops 10 s after the last, the worker 5 s after the
  last browser request. A daemon read already waiting when it turned on is not recorded (found by the first versions of the tests).
- The thresholds are guesses until a real console says otherwise: a gap is over 50 ms, three of them and 50 messages before a verdict, relay
  95th over 20 ms or three writes of 20 ms, machine if the daemon's rate of waits is at least half the browser's rate of gaps.

**Checks.** Go: `arrivals_test.go` (gap counts, still pauses, bursts, arrival to paint), `relaystats_test.go` (nothing recorded until asked, stops,
a gap at the machine is waits and not relay delay, a slow write is relay delay and not waits, only the display channel), the route test. Browser: `tests/screenverdict.test.ts`;
`e2e/screen-arrival.spec.ts` makes a gap at the scripted server (the machine), in the mock daemon's relay and after it, and checks the panel says machine,
daemon, network, and "no gaps" for steady drawing, and that nothing is asked while the panel is shut.
**Not measured:** a real VM console. The podman harness has containers only; a VM needs the Windows distribution's host target. The user's browser is the
measurement: open the console, the Performance panel, "Start over", use the console as before for 10 to 20 s, read "Gaps first appear", "Copy the numbers".

## 2026-12-19: a synced folder that stayed unmounted after a hard stop (Windows, WinFsp)

- **Symptom.** On a real Windows Server 2025 machine `up` warned "The synced folder C:\vagrant ... is not mounted: virtiofs.exe
  (tag incus_provision-folder-0) stopped: exit status 3"; the Application log had WinFsp "The service VirtIO-FS has failed to start
  (Status=c000003a)" every 30 s (the agent's longest back-off), which is STATUS_OBJECT_PATH_NOT_FOUND. It was not the sign-in
  restart, the terminal helper or the tag: a fresh machine from the same box mounted at the first `up`, after the sign-in restart
  and after a clean reboot (the new mount even replaced an old link).
- **Cause.** WinFsp makes a directory mount point as a reparse point (mount point) on C:\vagrant, pointing at the volume of the
  running program. A machine cut off hard while it is mounted (that day's WSL stop, `incus stop --force`) keeps it, pointing at a
  volume that is gone: `dir`/`Get-ChildItem` fail, `os.Stat` fails (so `Exists` says absent), `ReadDir` fails (so `Empty` says
  no), `mkdir` says "already exists", and `virtiofs.exe -m C:\vagrant` exits 3. The three-way retry of `mountAttempt` (leave,
  remove if empty, make) could never get out of this. `virtiofs.exe -m C:\vagrant` by hand: fine when absent, exit 183 when an
  empty plain folder is there, fine on `Z:`. `rmdir C:\vagrant` on the stale link (RemoveDirectory, as `os.Remove`) took only
  the link away, and the agent's next retry mounted it. Reproduced on a new machine: mounted, `incus stop -f`, `up`.
- **Fix.** `shareSys.Stale` (Windows: a directory reparse point that can't be read, looked at without following it);
  `mountAttempt` removes a stale mount point before every try, whatever the try number. Fake (`fakeShareSys.stale`): a stale
  mount point is absent to `Exists`, not empty, `Mkdir` fails, and the program exits with status 3 while it is there. Tests:
  `TestSharesMountOverAStaleMountPoint` (never mounted before), `TestMountAttemptRemovesAStaleMountPointAtOnce`. Also: a bare
  drive as parent (`C:`) is no longer "made".
- **Side finding, not fixed.** After the sign-in restart the Incus agent (`incus exec`) of the machine was unreachable for 30+ minutes
  ("Failed to connect to the agent"; our guest agent and `incus-provision ssh` worked), and `wsl.exe` calls failed now and then
  (accept4 110) while the VM booted.

## 2026-12-19: the Overview replaces "All environments" and "Host"

- **Decision.** The first page is **Overview** (`/`). Order: h1 Overview; a Host summary (a warning first if Incus isn't ready, then
  one line: Incus and daemon versions, memory and storage in use, guest agents up to date or N outdated, a link to `#host`); an h2
  "Environments" with the same cards and empty state; then an h2 "Host" section (id `host`) with the System, Resources and Guest
  agents cards (h3). Environments stay first and the host details come after them, so a long list never hides the list, and the facts
  that matter (not ready, outdated agents) are above it. No Host entry in the sidebar; `/host` redirects to `/#host`, which
  scrolls to the section once the environments have come (they push it down).
- **Independent data.** `HostSummary` and `HostDetails` read the server query (it arrives with the first `/events` message and has its own
  error and loading state); the cards read the environment list. Neither waits for the other. A host error shows in the host section only.
- **Small charts per machine.** A new route `GET /environments/{env}/metrics/trend` (processors and memory of the running machines over a
  window, one answer per environment, built from the same store as `getMachineMetrics`) serves a 30 minute sparkline of each running
  machine at 30 s steps, and also the figures now: it replaced the use of `GET /environments/{env}/metrics` on the page, so an
  environment costs one request every 15 s, not two, never one per machine, nothing while the page is hidden or under 641 px, and one
  `501` stops it. Lines use the scales of the big charts (`scaleFor`), gaps break the line, the chart is `aria-hidden` (the words beside it
  carry the numbers), reserves its height while loading (a row does not grow), and links to the machine's usage.

## 2026-12-19: a machine's Tailnet pane as a switch, and a whole environment on the tailnet

- **The pane.** The Tailnet section of a machine's Overview looked "lame": a button that opened a dialog. It now has the head of the
  Logs and Telemetry tabs (same `.log-switch`, "Put this machine on the tailnet", who set it, the state), then the device and the four
  settings as a form. The user first asked for a tab and then corrected it: the pane stays in the Overview, only its look changed; there is
  no new tab and no change to the header test. The switch is disabled with the reason and a link when the feature is off or locked
  off, when no key is set (host-wide, or the environment's), or when the machine is not made. Changing the settings of a member needs no rejoin:
  the host program reads the link policy and the SSH choice at every poll (`cmd/incus-provision-tailscale/node.go`, `update`/`applySSH`),
  so the pane says "applied within seconds". Switching off asks, saying what happens to the device and the keys.
- **Environment-wide.** `PUT|DELETE /environments/{env}/tailnet/members` and `DELETE .../tailnet/default` (api/openapi.yaml first). One
  request, one result per machine; a stopped machine is not a failure (it is a member in state `halted`), a machine that is not made is
  (`machine_not_created`). The daemon keeps the environment's default in `tailnet.json` (`env_defaults`), not in the Vagrantfile.
- **How "machines added later" works, and why not an event.** The engine has no "machine created" hook that the tailnet service
  could subscribe to, so the service looks at each environment that has a default every 3 s (`Reconcile`, from `Run`). What decides whether a
  machine is new is the instance (volatile.uuid) the default has *seen* under that name (`Seen` in the file): a machine that was there when the
  default was set, or that a person took off, is not put back; a machine made again has another instance and joins again. A machine
  that is not made yet is never marked seen, so it joins once it is made. The default ends with its environment. Alternatives
  rejected: re-enabling on every tick (would undo a person's "take off"), and a flag per machine (one more thing to keep in step).
- **Rules.** Same as the other tailnet routes: REST only, so an MCP token (which reaches `/mcp` alone) and an unsigned request are refused;
  the routes take no key, so the plain-http refusal that the key routes have does not apply (as for the single-machine route). Each
  change logs one line and sends the `tailnet` event.
- **Not run yet:** the podman scenarios (`tailnet_env_all` is new; `tailnet_api`/`tailnet_env_keys` unchanged apart from fields). See the
  report of the work for what was run.

## 2026-12-19: paint scheduling, and video streams in the screen viewer

**Asked.** Real numbers (Chrome 159, Windows, Radeon 780M, density 1.5) for a container Desktop playing a video: 25 to 29 MB/s, 320 KB a draw message, decode 2.1 ms (3.8
95th), 56 to 60 fps, no gaps; arrival to paint 7.1 / 29.6 / 84 ms (WebGL2), 6.4 / 16 / 22 ms (2D, short). Tighten that; study video streams.

**Part 1: scheduler.** The old rule in the worker was "paint now if more than 12 ms since the last paint, else ask for a frame callback". A burst of messages was painted
for its first message and again for the next, and a second burst within 12 ms waited for the callback with no regard for where in the refresh it was. Now
(`web/src/screen/scheduler.ts`): a paint is queued as a task behind the messages already waiting (one for a burst); at most one paint between two frame callbacks; while the
screen changes (and 250 ms after) a frame callback is asked for each frame and paints what waits, so damage waits less than a refresh; a still screen paints at the end of the burst. The
refresh is learned from callbacks asked for in a row and is for the record only: the paints follow the display's callbacks, so nothing drifts. **A first version learned the
interval from gaps between callbacks that had been asked for at the rate of the damage (33 ms at a 30 Hz source), took 33 ms for the refresh and painted at half the rate**
(terminal 30 fps); found by the numbers, and the test "keeps the refresh it learned when the damage comes at half the rate" covers it. Measured in the container (no GPU, SwiftShader,
the renderer near saturation, so noisy; arrival to paint p50/p95/max in ms, old rule then new):

| workload | 2D | WebGL2 |
|---|---|---|
| animation (60 fps) | 19.2/46.9/95.8 then 20.0/40.1/77.7 | 7.2/27.5/46.5 then 9.6/25.3/34.0 |
| terminal (30 Hz) | 4.2/10.4/11.1 then 4.1/18.7/19.0 | 3.4/18.4/26.1 then 4.3/16.6/23.7 |
| resize | 9.7/25.7/30.6 then 11.7/26.2/29.2 | 5.4/34.0/35.1 then 7.7/12.4/19.1 |

The maxima fall, the medians rise a little (a paint after the first in a refresh waits for the next frame instead of going at once), and the terminal makes 48 paints a second for 30 source frames
instead of 60 (two draws of one source frame are no longer two paints when they arrive in one burst). It is not the measurement that settles it: the user's browser is. **Not proved:** that the p95 of 29.6 ms on hardware drops; the
rig cannot show that.

**Part 2: video streams.** The viewer did not decode them: it advertised the sized-stream capability and ignored STREAM_* messages, so a server that streamed would have frozen that area (a QEMU
with `streaming-video=all` sent MJPEG streams to a viewer that advertised no codec). Now handled in Go (`client/video.go`, validated like draws), decoded in the worker (`video.ts`:
`VideoDecoder` for VP8, H.264, VP9; `createImageBitmap` for MJPEG) and drawn over the framebuffer by both painters (details and limits in `.agents/docs/design/screen-video.md`).
Tested: Go unit tests, vitest for key frames, codec strings and the decoder lifecycle with a fake `VideoDecoder`, Playwright with MJPEG frames from the scripted server on both painters. **VP8, H.264 and VP9
were not decoded against a real encoder here.**

**VM console, measured** (temporary Debian 13 VM, Chromium playing the video; destroyed): Incus leaves `streaming-video` at QEMU's default (off). With `all` only tiny areas become streams; the video's area
does not (QEMU reports the console as many small dirty rectangles: about 2600 draws a second). So streams do not help a VM console. Two facts to keep: QEMU's SPICE server **exits** (the whole QEMU process)
on PREFERRED_VIDEO_CODEC_TYPE, so the client does not send it; and it advertises no LZ4, no multi-codec, no sized stream (caps `1052`). `raw.qemu.conf` with a `[spice]` section works, with the VM stopped. A VM with
`security.secureboot` on failed to start under this WSL (KVM entry failed, SMM), so the temporary VM had it off.

**Recommendation.** Keep the viewer's stream support, leave VM streaming off, and for our Desktop try an MJPEG stream from the compositor (pure Go, about 20 times fewer bytes) only if the user's browser
shows a problem that bytes explain; H.264 or VP8 only through an optional helper. Sketch and estimates in the design note.
- **Same day, the cards.** An environment's heading is one row: a larger icon (document: from a Vagrantfile, i.e. it has
  `project_path`; box: launched from a box), the name, then small icons with the project folder or box/image and "sent ... ago" /
  "... ago". The words stay for screen readers (`sr-only`) and the title. A machine's pane is one link: the name's `::after` covers the
  pane, other controls sit above it (`z-index`), focus shows as a ring around the pane (`:has(a.name:focus-visible)`); the "Open"
  button is gone, and the small chart is only a picture (a link inside the pane would have fought the stretched name). Text in a
  pane can't be selected by dragging over the stretched link; accepted.
- The layout test of panel gaps now compares gaps with a heading between panels separately from those without one (a Tailnet
  section with a heading was added to the environment page).

## 2026-12-19: forty `environment` events a second once a machine was a tailnet member

- **What happened.** On a test distribution, with one machine on the tailnet, `/events` sent about 40 `environment` events a second
  (and the page's links could not be clicked: "element is not stable ... detached from the DOM"). Other environments were quiet.
- **Why.** A feedback loop of two reasonable things. The tailnet stream (`withTailnetEvents`, `internal/rest/provision/operations.go`)
  works out the overview after every event it sends, because stopped or removed machines change it silently; the overview reads every
  member with `Engine.GetMachine`; `GetMachine` re-reads the instance (its addresses change without an event) and `refresh` published
  the whole environment every time, whether or not anything had changed. Each environment event therefore caused the next one, at the
  speed of an Incus read. Only an environment with a member looped.
- **Fix.** At the source: `publishEnv`/`publishView` (`internal/engine/incusengine/cache.go`) send an environment only when its view
  differs from the one last sent (kept per environment, forgotten when the environment is). Test
  `TestReadingAMachineAgainPublishesNothingWhenNothingChanged` (30 reads, at most one event). The page too: `applyStateEvent` keeps the list and
  its objects when the same environment is said again, so cards and rows are not made anew; spec `e2e/event-flood.spec.ts` (the mock's
  `/__mock/flood` sends 400 identical events) fails without that and passes with it. Podman scenario `tailnet_env_all` counts the
  environment events over 10 s with a member that has traffic (at most 3).
- **Left alone.** The full read (`resync`) used to publish each environment once even when nothing changed; it now publishes only
  a changed one (the test says "at most one"). A client that connects gets a snapshot, so nothing depended on that.

## 2026-12-19: a running VM with no address when Incus's agent doesn't answer

- **What was wrong.** On a real Incus 7.7, a Windows Server 2025 VM showed no addresses in the UI, CLI and API while it ran;
  `incus info` said "Error: Failed to connect to the agent" (the viosock fault in `docs/windows.md`).
- **Why.** Incus fills a VM's instance state (network, addresses) only through its own incus-agent in the guest. With that agent
  deaf, the state has no network. Windows machines already took addresses from our own agent, but that needs our agent's session too;
  and any VM whose incus-agent is slow or missing had the same hole.
- **Decision.** For a running VM with no global address, `internal/engine/incusengine/leases.go` reads the DHCP leases of the managed
  network of each of its cards (`GET /1.0/networks/<net>/leases`, once per network per read, never written) and uses those whose
  MAC is the card's own (`hwaddr` of the device or `volatile.<nic>.hwaddr`). The API says where addresses came from:
  `address_source` per machine, `incus` | `agent` | `dhcp-lease`. The source is carried on the cached instance (in memory only).
  Containers are untouched. A lease-built state is not kept over when our agent can't answer, so the leases are read again.
- **Evidence.** The fake (`incustest`) got `SeedLease` and `SetAgentUnreachable` (state without network, as Incus reports it).
  `leases_test.go`: lease shown with its source, a lease of another MAC unused, a container unaffected, one lease request per network
  per full read; the first and last fail with the fallback switched off.
- **Not done.** Our guest agent's interface listing is already used for Windows; no new agent call for other VMs. The CLI prints no
  addresses of its own (JSON output carries `address_source`); the web page may say "from the DHCP lease" (follow-up).

## 2026-12-20 Guest agent updates: visible, safe, and over the bridge

- **Why a Windows machine kept its old agent.** The daemon's journal (dev distro) showed at 21:50 `up` failing after 15 minutes
  with "VM agent isn't currently running", and at 23:08 the upgrade task giving up after six attempts for the machine
  `ws2025-desktop-...` ("could not upgrade the guest agent; it is left alone for a while", retry in an hour), each attempt failing
  with `guest agent unreachable: exec failed: VM agent isn't currently running`. So Incus's own agent in that VM (the viosock
  fault in docs/windows.md) was down and our agent, reached only through Incus exec, could not be reached or replaced. The
  state now says `unreachable` / `incus_agent` for it, not a vague failure.
- **A state that flapped.** The first version of the upgrade task set `updating` before each `Ensure` and `waiting/jobs` after, so
  every poll changed the state and published an event; a test hung on it. The loop does not say `updating` again while the state
  is `waiting/jobs`; `TestTheStateOfAWaitingUpdateIsPublishedOnlyWhenItChanges` fails without that.
- **Rollback is in the guest.** The host cannot tell a dead new agent from a slow one and may not reach it at all, so `install`
  keeps `<path>.previous`, asks the new agent (unix socket, `/v1/info`) for its hash, wants it kept for 3 s within 25 s, and
  else puts the old file back and exits 75; the host maps that to `ErrRolledBack` and holds the machine off (no retry loop).
  Not covered: failure at a later boot.
- **A desktop that runs** is restarted by the guest when nobody uses it (no viewer, window or program), on Linux; on Windows the
  session helper dies with the service (job object), so nothing is needed.
- **Over the bridge, on by default.** Decision by the owner: `agent.update_over_network` is on. Because it faces guests the rules are:
  only `gateway:8470` of bridges we made, five fixed GET paths, per-guest rate limits, no firewall rule created, and the agent
  trusts only an ed25519 signature with a key made per build (`make agent`; the private key stays in `build/`) plus hashes and a
  serial that never goes back. Evidence: `internal/agentupdate/agentupdate_test.go` (wrong key, changed manifest, changed program,
  same-size program, no key, downgrade, foreign bridge not bound, off means silent, an agent updating itself through the
  endpoint with nothing from Incus). Not tried on a real Incus.
- **Process note.** A `rm -rf` in the Makefile agent target was refused by the tool's safety check; the target now has no
  removal at all: the sign tool overwrites the key and the manifest, and a key is regenerated each build.

## 2026-12-20: the machine pane as a grid with four small charts

- The pane (`li.mrow`) is a grid: name and the state pull-down, kind and figures, addresses (small, with the tailnet DNS name under
  them), four boxes of charts on the right across those rows, then ports and the notes as rows of their own. Under 1100px the
  charts are a row under the figures (also on a phone: they are asked for at every width now). Actions moved into the state pill's menu.
- `GET .../metrics/trend` has `disk_read`, `disk_write`, `network_receive`, `network_transmit` besides `cpu` and `memory`; the
  small disk and network charts draw both lines (as the big ones) and show the sum.
- A class named `.usage-charts` already belonged to the big Usage section: a second rule of the same name silently changed it.
  The pane's is `.mrow-charts`. A rule that sets `font-size` on an element that also has `.mono` loses to it (`.mono` is outside the
  layers): no `.mono` on such an element.
- The mock's `makeMachine` gave no addresses unless `state: "running"` was written out; the default state is running, so it now
  gives them too.

## 2026-12-20: the tailnet link could close a connection's channel twice

- Symptom: `go test -race ./...` panicked once in `internal/vtun` with "close of closed channel" (seen by a helper
  under load; five reruns in a row passed).
- Cause: `Device.end` is deferred by both the read loop and the write loop of an attached guest stream, and closed
  `attached.done` after a check-then-close (`select { case <-a.done: default: close(a.done) }`). When the stream fails
  and the device is closed at the same moment, both loops pass the check and both close. In the host program
  (`incus-provision-tailscale`) that panic ends the whole service, so every member's device.
- Fix: `attached.ended` (a `sync.Once`) closes `done`, in `end` and in `Attach`'s closed-device path.
- Evidence: `TestAConnectionEndedByBothLoopsAtOnce` (300 rounds of closing the stream and the device together) panics
  on the old check-then-close with the window widened by a 1 ms sleep, and passes with the fix; the package passes with
  -race.

## 2026-12-20: Krub bundled as the web UI's text font

- Files from google/fonts `ofl/krub` (OFL 1.1, "Copyright 2018 The Krub Project Authors"). The licence declares no Reserved Font
  Name (the clause only defines the term), so a subset in WOFF2 keeps the family name. Five faces (Regular, Italic, Medium,
  SemiBold, Bold; the CSS also asks for 550/650/800, which map to the nearest face), subset to Latin, Latin-1, Latin Extended-A,
  punctuation and the arrows we use: 64 KB in all. Thai is dropped.
- **og does not rewrite `url()` in CSS.** Importing the font from `src/` left `__VITE_ASSET__ogN__` in the built CSS, and every
  e2e spec failed on the browser's font-decode warnings. The files are in `web/public/fonts/krub/` and named by absolute URL
  instead (not fingerprinted; the daemon sends `no-cache` with an ETag for them). The CSP needs no change: `default-src 'self'`
  covers fonts.
- Krub is wider: the tables of the AI clients and Boxes pages overflowed by 10 to 16 px at 360 px; fixed with tighter heading
  spacing and padding at 400 px and below.

## 2026-12-20 Our own SPICE agent for Windows consoles (resize and clipboard)

- **What.** `internal/agent/vdagent` (the protocol, no OS code) and, on Windows, the port `\\.\Global\com.redhat.spice.0` plus the
  session helper's `display` and `clipseq` operations. Resize and a text-only clipboard (1 MiB, UTF-8, private formats respected),
  file transfer refused. Linux does not open the channel (documented next step). The page says "This machine can't change its
  screen size: ..." when no agent answers or the machine keeps its size; clipboard content and keys are never logged.
- **Bug 1: OVERLAPPED on a goroutine stack.** Host to guest data never arrived. The agent opened the port and logged nothing
  more; a raw C# read of the same port returned the viewer's 36-byte announcement, so the port and driver were fine. Go moved
  the stack, the kernel completed into the old address. Fix: a heap `opState`. After it the log showed
  "chunk for port 1, 28 bytes / message type 6 / viewer announced capabilities".
- **Finding 2: QEMU does not give a virtio-gpu agent the monitors config.** After the fix the agent got the announcement but never
  the viewer's `MONITORS_CONFIG`. QEMU's `interface_client_monitors_config` turns it into a UI-info change of the GPU.
  viogpudo then accepts the requested size as a single extra mode (probed with `CDS_TEST`: 1000x630 accepted after that ask,
  820x506 after the next, 1111x777 and 1400x900 never) on top of its 19 listed modes, but Windows does not switch to it by itself
  (viogpuap does that, and is not installed). Decision: the viewer also sends a private hint (cap 50, message `0x49500005`)
  that QEMU passes through; the agent applies it by trying the exact size for up to 1.5 s, then the closest listed one.
- **Evidence on the real VM** (Windows Server 2025, user session, console through the web UI): asking for 970x484, 770x360,
  1120x730 and 820x456 each gave exactly that guest size and no notice (the 970x484 ask before the driver had learned it got
  848x480, the closest listed size, with the log line "takes only some screen sizes"). With the old agent (no hint) the page showed "it did not take
  970x484 (it is still 1280x800)" and with the port closed "no guest agent answers on its console". The clipboard went both ways
  in Notepad with a fixed test string: guest copy arrived in the browser, browser text pasted into the guest.
- **Process notes.** Replacing the agent exe in the guest needs the service stopped and its desktop helper killed (the helper
  runs the same file). Later in the session the Incus agent in the VM became unreachable (cause not found; the known viosock fault looks the same),
  so clean-up of probe files in the guest (`C:\probe.ps1`, scheduled task `spiceprobe`, `C:\Users\Public\probe*.txt`) was not possible; they
  are harmless. Installing the new .deb restarted the daemon, which upgraded the agent of another machine by itself.

## 2026-12-20: Windows evaluation licence, and why the end date is "when plausible"

- The guest agent reports `license` in `/v1/info` (the registry's `EditionID`, and for an `...Eval` edition the end from
  `SLGetLicensingStatusInformation` in `slc.dll`, called through `golang.org/x/sys/windows` lazy procs: no cgo, no libc, so the
  libc-free rule holds). The WMI route (`SoftwareLicensingProduct`) was rejected as heavy, and `slmgr` as a program to run.
- The structure's `dwGraceTime` is minutes and `qwValidityExpiration` a FILETIME as documented, but this was not run on a real
  evaluation Windows. The host (`validLicense`) therefore keeps an end only between a year ago and three years ahead and the
  page says plain "Evaluation" otherwise. A FILETIME in nanoseconds overflows `time.Duration` (292 years): convert by seconds.
- The daemon reads the licence where it already asks the agent (`noteAgentInfo`, at up/reload and the agent checks) and counts
  `days_left` when the machine is read, so no refresh timer is needed. The guest caches its answer for ten minutes.
- Microsoft's pages answer scripts with 403, so the URLs were checked through a fetch tool; the locale-less
  `microsoft.com/windows-server/pricing` is served in the visitor's language.

## 2026-12-20 The console's mouse stopped when our SPICE agent opened the channel

- **Symptom.** With the agent of the entry above installed, the pointer of a Windows machine's console no longer moved.
- **Cause.** spice-server (`server/inputs-channel.cpp`, `MOUSE_POSITION`/`PRESS`/`RELEASE`) sends a client-mode pointer to the guest
  agent as `VD_AGENT_MOUSE_STATE` whenever `agent_mouse` is on (QEMU's default) and a vdagent device is registered, and to the tablet
  only otherwise. QEMU registers the device when the guest opens the virtio port, so it was our agent opening the port that
  switched the route. There is no capability that gates it (`grep CAP_MOUSE` finds nothing in `reds.cpp` and `inputs-channel.cpp`), so "not
  announcing mouse handling" does not bring the tablet back. Our agent dropped the messages as "not ours to do" (`MsgMouseState` in `handle`).
- **Evidence on the real VM.** With the installed build, the viewer moved the pointer to three places (25%/25%, 75%/50%,
  50%/90% of the screen) and a probe in the signed-in session read the cursor every 2 s: 640,400 throughout; the agent log
  showed `message type 1, 13 bytes` for each. With the fix the probe read 320,200, 960,400, 640,720 for the same moves.
- **Fix.** `vdagent` takes `MOUSE_STATE` (bounds-checked, truncated ones dropped), keeps a short queue with its own worker
  (moves of the same buttons are joined, a change of buttons is never dropped) and calls `Backend.Pointer`. Windows: the
  session helper's `pointer` operation (persistent pipe, no process per event) moves and clicks with `SendInput` (absolute
  0-65535 over the screen, left/middle/right/side/extra buttons, wheel from the up/down bits). The fake `scriptspice` has
  `AgentMouse` (positions go to the agent, not the tablet, like spice-server); `TestPointerGoesToTheAgentWhenOneHasTheChannel`
  and the `vdagent` tests `TestPointerStateIsGivenToTheBackend` (fails when `MsgMouseState` is ignored) cover it.
- **Not covered.** On the lock screen or a consent prompt the helper can't send input to that desktop (`errSecure`): the
  pointer stays where it was, as with `no-spice-agent` unset before this agent existed it moved through the tablet. The keyboard
  and Type password still work there. Making the agent give the channel up while no session is signed in (the tablet comes
  back when the guest closes the port) is possible and not done; see TODO. Linux is unaffected (the port is not opened).

## 2026-12-20: sound in the screen viewer

- **When Incus gives a VM a sound device.** Read in lxc/incus `driver_qemu.go`: `virtio-sound-pci` plus `[audiodev] driver = "spice"` is added when QEMU
  has the `virtio-sound` feature, the guest OS is not Windows, `migration.stateful` is not true and the architecture is not s390x. No config key. So the
  Debian VM had it and the Windows VM `win-desktop` did not, and no setting of ours changes that. The virtio-win ISO 0.1.285 has no sound driver
  (its top level: Balloon, NetKVM, amd64, fwcfg, pvpanic, qemufwcfg, qemupciserial, qxl, qxldod, smbus, sriov, viofs, viogpudo, vioinput, viomem, viorng,
  vioscsi, vioserial, viosock, viostor, listed by reading its ISO 9660 tree), so the box builder installs nothing and the page says there is no device.
- **The desktop's sound** needed no new transport: our desktop *is* a SPICE server (`spiceserver`), so a playback channel there reaches the same viewer
  code as a console's. The desktop process starts the user's sound server (PulseAudio, or PipeWire with pipewire-pulse) in its private runtime directory and
  captures `@DEFAULT_MONITOR@` with `parec`; no cgo, nothing in the agent decodes. The monitor delivers zeros for as long as nothing plays (190 KB/s of
  nothing, seen in the first run), so silence longer than half a second is not sent.
- **Real VM** (Debian 13, 2 vCPU, Incus 7.7, `audio-study`, destroyed afterwards): `virtio_snd` loaded, `aplay -l` shows the card; `play -n synth 25 sine 440` in the
  guest; a scripted Chromium on the page's Sound switch received 1 200 000 frames (exactly 25 s at 48 kHz) with no underrun and no drop, played at the
  context's rate; the steady state between frames received and played was 113 ms of buffer (jitter buffer target 120 ms). First data came 9.1 s after the click only
  because the guest started playing late in that run (the click opens the channel at once).
- **Real container desktop** (`audio-ct`, Debian 13 with pulseaudio and pulseaudio-utils, destroyed afterwards): the sound server and `parec` started with the desktop,
  3.0 s from the click to data on the page, 192 KB/s while the monitor ran, no underrun.
- **Bound behaviours** (each has a test): hostile START/MODE/DATA/VOLUME messages end the sound channel and not the session; the daemon closes a playback channel over
  1 MiB in a second; one playback channel per session; none on a watch; record (6) still refused (the e2e scenario `screen_session` and `client/screens_test.go` used type 5 as
  the refused example and now use 6).
- **A late sound device.** The channel list is read once at the start, and a desktop's sound server comes up a second after the desktop, so a screen opened at that moment
  saw no playback channel. `Client.RefreshAudio` (a second ATTACH_CHANNELS) is what the MCP capture does before it says "no sound device".

## 2026-12-20: sound without a sound server (our own, for the desktop)

- **Why the earlier design did not work in a container.** The desktop started PulseAudio, or PipeWire with WirePlumber and pipewire-pulse, and
  captured `@DEFAULT_MONITOR@` with `parec`. A container has no sound card, so PipeWire and WirePlumber made no output: no default sink, no monitor,
  no sound. WirePlumber also wants a session D-Bus (a hand-started one failed with D-Bus errors, which the owner hit in a terminal), and everything had
  to be installed in the guest first (pulseaudio-utils for `parec`, a server, wireplumber). And the web terminal's `XDG_RUNTIME_DIR` can be `/run/user/UID`
  while the desktop's server lived in its private runtime directory, so a program started from the terminal did not find it.
- **Decision (the owner's): bring our own**, like the compositor: a small PulseAudio-protocol server in pure Go inside the desktop helper
  (`internal/agent/pulse`). libpulse is what nearly every program uses, so speaking its native protocol on `$XDG_RUNTIME_DIR/pulse/native` covers Firefox,
  Chromium, mpv, GStreamer, SDL, `paplay`, and ALSA programs through the pulse plugin. The mixer makes 20 ms chunks of 48 kHz stereo s16 on a monotonic
  clock and hands them straight to the SPICE playback channel; no `parec`, no monitor. `PULSE_SERVER=unix:<rd>/pulse/native` joined `ShellEnv` (an absolute
  path, as `WAYLAND_DISPLAY` is), so terminals and login shells reach it whatever their `XDG_RUNTIME_DIR` is. Protocol subset, bounds and sources:
  `.agents/docs/design/screen-audio.md`.
- **What the real container taught** (Debian 13, nothing of PulseAudio or PipeWire installed): `pactl`, `paplay`, `pacat`, `sox play`, `aplay -D pulse` and
  Firefox ESR worked at once; **GStreamer's pulsesink did not**. It probes with a stream that names a format ("pcm", no properties) and sends an empty
  sample spec (`pa_stream_new_extended`), and our server validated the spec and refused it (the sink's "Could not create probe stream" then "not
  negotiated"). PulseAudio chooses the spec from the format's properties and the sink's default; so do we now (`negotiate`), and the reply names the
  choice in its format info. The libpulse client also insists that the reply's spec equals the request's unless the stream is format-based, so the reply
  echoes what was asked. Fake that behaves like it: `client_test.go` builds requests as libpulse 17 does, including the bare-format probe; the test
  `TestStreamsCreatedByFormat` fails without `negotiate`.
- **Measured** (real container, scripted Chromium on the page's Sound switch): `paplay` of a 44.1 kHz stereo tone, first sound received on the page 241 ms
  after `paplay` was started, 100 to 120 ms buffered on the page afterwards (its jitter buffer), no underrun, no drop over 12 s.
- **Fallback decision.** If something already answers on the socket (a real PulseAudio or PipeWire in the same runtime directory) we leave it alone and
  do not capture it: the page says "this machine's own sound server is in use". We did not keep the `parec` path: it would bring back the dependency
  this removes, for a case that needs the runtime directory to be shared (`/run/user/UID`) with a user session of the guest.
- **Chosen behaviours to remember.** The AUTH reply does not echo the version's SHM and memfd flags, so libpulse sends audio inline; any cookie is
  accepted because the socket's directory is 0700 and the peer's uid must be ours (or root). `PA_COMMAND_EXTENSION` answers NOEXTENSION, record and the
  sample cache NOTSUPPORTED. A stream's maximum buffer is 2 MiB and all streams hold at most 32 MiB.

## 2026-12-20: Lossy pictures for the desktop (phases 0 and 1 of screen-lossy.md)

- **What was built.** The viewer decodes SPICE JPEG; the desktop's SPICE server sends photograph-like areas as JPEG (Balanced q72, Fast q55), refines them to exact LZ4 after they are still, and
  a Picture setting (Sharp, Balanced, Fast) per viewer chooses. Private capability 96, client message 200, image flag 0x80; a viewer without the capability never gets JPEG; MCP screenshots
  and watchers are always lossless. Details and numbers: `.agents/docs/design/screen-lossy.md`, "What was built".
- **wasm JPEG decode was too slow, so the browser decodes.** Go's `image/jpeg` in the wasm build took 22 ms for 1280x720 (native 8.1 ms) and 24.6 ms for the 640x390 animation area in Chromium,
  against the 8 ms the plan allowed. Images of 64k pixels or more now go to `createImageBitmap` in the Worker (9.2 ms in the same rig, worker busy 29% instead of 57%) with the display goroutine
  waiting, so draw order is kept; smaller ones stay in wasm. A browser error falls back to Go's decoder.
- **Result.** Server side on the animation workload 26.0 MB/s (Sharp) to 1.00 MB/s (Balanced), exact 1.5 s after it stops; in the scripted browser 51.9 to 1.99 MB/s, arrival-to-paint p95 20 to 12 ms.
  A real video (YouTube weather bulletin in Firefox ESR, Debian 13 container, played in the guest only) saved only 2.7 times (10.15 to 3.75 MB/s): flat graphics and captions have few colours and
  stay exact by design, and LZ4 already handles them. A terminal beside it stayed sharp. Do not expect 25 times from slides and news graphics; that is for photographs and film.
- **Things that were wrong on the way.** (1) The first matrix ran with default settings only: `web/scripts/pw.sh` did not pass `PERF_*` into the container, and Playwright empties `test-results/`
  at start, so numbers go to `perf-out/`. (2) The Picture select in the toolbar made it wrap to two rows at 1280x800 (the stage started 5.75 px too low for `fit.spec.ts`); it sits in the status line
  before Performance now. (3) A compositor "terminal" test that repainted its whole window every frame was hinted as video, correctly by the rule; the real defence is that few-colour cells never go
  lossy. (4) The first lossy picture comes after 0.7 s, not 0.3 s, because 12 of 20 frames must be busy first.
- **Test-only mistakes worth remembering.** Test code that reads a draw log while the client's goroutine writes it fails under `-race`; a helper that locks and a caller that holds the same lock
  hung a test for the full timeout. A script left in the shared scratch directory by another task was run by mistake and started a stopped machine of another project; it was halted again.
- **Not checked.** JPEG_ALPHA against a real producer (our server never sends it), a QEMU console (no change: QEMU is not told), CPU of the encode in a guest, slow links (phase 2).


## 2026-12-20 Native Windows desktop preview

- The existing Go client works on both Windows architectures without cgo.
  A separate desktop module keeps the sibling Reactor source dependency
  out of daemon, CLI and guest builds. No API change was needed.
- Reactor's Window.Post reads the owning window. Use Window.Background to
  obtain the dispatcher on the UI thread and coalesce controller snapshots
  while one render is pending. Assign external text through SetText so
  names, output and log records never become XAML.
- The controller test against a private fake daemon exchanged a login link,
  started a machine and observed both streamed output and running state.
  Cross-compilation checks are independent of native window and terminal
  behavior, which still needs an interactive Windows desktop.

## 2026-12-20 Automatic local desktop connection

The packaged distribution already gives its default account access to the daemon socket. The desktop now uses that account to request a single-use link on startup. Specifying the packaged loopback origin with `ui --no-open --url` keeps public URLs out of the flow. Manual links remain available for custom setups. The fake-daemon test exercised the CLI invocation and session exchange through to a running machine. The Windows distribution launch still needs an interactive check.

## 2026-12-20 Local desktop connection diagnostics

The original startup error identified only a failed link request. Desktop assumed the registration was incus-provision and the listener was on port 8460. The installation guide also uses incus-provision-dev. Detect both registrations, allow a typed override and let the daemon choose its configured loopback link, including the local alternative when a public URL is configured. Show safe stage-specific errors without subprocess output. Tests cover UTF-16 enumeration, ambiguous registrations, overrides, custom ports and permission errors. Windows interop timed out during live enumeration, so the reported machine's specific cause remains unconfirmed.

## 2026-12-20 Windows link command timeout on the running development distribution

The reported generic launch error masked Wsl/Service/0x8007274c when reproducing the command. The kernel logged an order-7 allocation failure in vmbus_alloc_ring under hvs_probe, consistent with the December 18 fragmentation incident. The service output was localized UTF-16LE without a BOM. Extract the Windows code from either stream without printing credentials, start from the Windows system directory with piped stdin, and retry a timed-out link request once. No distribution restart or kernel tuning was performed. As contiguous memory became available again, two Windows-local runs of TestLiveDesktopLogin reached the installed daemon and listed environments (7.88 s and 0.13 s). This verifies connectivity after recovery, not that the client can repair kernel memory pressure.

## 2026-12-20 The console's pointer over elevated windows, consent prompts and the lock screen

- **Symptom.** On the signed-in Windows Server 2025 machine the console's pointer still did not move after the entry above, and the
  agent log had one "a screen that programs can't be driven on is showing" for a screen nobody had locked.
- **Cause.** The session helper that did `SendInput` runs with the user's token from `WTSQueryUserToken`: for an administrator
  with UAC that is the filtered, medium-integrity token. UIPI keeps such a process from sending input to a window of higher
  integrity, and Server Manager starts elevated at logon on a Server, so any pointer over it (and over a consent prompt or the
  lock screen, which are another desktop) went nowhere. (Microsoft's documentation of `SendInput` says it fails when blocked by UIPI and
  that neither the return value nor `GetLastError` says so; the agent logged nothing for those. The `SecureDesktop` check took any failure of
  `OpenInputDesktop` for a secure desktop, which is the one line that was logged.) The earlier verification was on a client VM with no
  elevated window.
- **Evidence on the real VM** (Windows 11 client `win-desktop`, user in Administrators, UAC on; a scheduled task with the highest
  run level showed a maximized, topmost, elevated window that logged what it received, and a probe in the user's session read the cursor
  every second). Old agent, elevated window up: the viewer moved the pointer to 25%/25%, 75%/50%, 50%/90% and clicked in the middle; the
  cursor stayed at 640,400 for 59 s, the elevated window saw no move and no click. Old agent, no elevated window (control): 320,200, 960,400,
  640,720. New agent, elevated window up: the same moves read 320,200, 960,400, 640,720 and the elevated window logged the same positions and
  the click at 640,400. On the lock screen (after `LockWorkStation`, then the Ctrl+Alt+Del button) the pointer, moved by the viewer onto "Switch user",
  made the button highlight, and the click changed the screen; no pointer error in the agent log. A UAC consent prompt was not raised (no way to
  do it unattended); it is the same Winlogon desktop that the lock screen is.
- **Fix.** The pointer is no longer the user helper's. `incus-provision-agent input-helper` (`internal/agent/guest/input_windows.go`,
  `windesk_pointer.go`, `pointer_input.go`) is started by the service as SYSTEM in the active console session (its own token copied, session set with
  `TokenSessionId`), over anonymous inherited pipes, and before each message attaches its locked thread to the desktop that has the input
  (`OpenInputDesktop`, `SetThreadDesktop`, only when its name changed). Fixed 16-byte messages, checked field by field (a bad one ends the process); it
  does the pointer and nothing else. The service starts it with the first message, again on a change of console session or a death (1 s, doubling to 30 s),
  and ends it with the agent. It works with nobody signed in (the sign-in screen is the console session's Winlogon desktop). Design: `.agents/docs/design/vdagent.md`.
  The helper's `pointer` operation and the `errSecure` answer for the pointer are gone; a failure is logged with Windows' own error.
- **Tests.** `TestPointerGoesToTheInputProcessNotTheUserHelper` (fails when `sessionBackend.Pointer` goes to the user helper, as before), codec and bounds, the
  input process's loop (a bad message ends it and nothing after it is done), the manager (start in the console session, follow a session change, restart
  after a death only after the wait, backoff to 30 s, refusal does not restart, Close ends it) and the framed pipe client with a silent process. The fake
  `fakeSys` models what the real call says (a refused `SendInput` as a Windows status). UIPI itself can't be modelled off Windows; the real run above is its test.
- **Process notes.** While the VM started and the agent updated, new `wsl.exe` launches failed for minutes (`UtilAcceptVsock ... 110`, `Wsl/Service/0x8007274c`) while
  open sessions kept working; `vd/dw.sh`-style retries and waiting were enough, no restart of WSL. zsh's `echo` turns `\r` of a path into a carriage return: send scripts to
  the distribution from a file.


## 2026-12-20 Native guest sessions

A desktop terminal previously connected to the transient shell endpoint. It now shares the daemon-kept sessions with the web UI. The fake-daemon test detaches, reattaches with a new ticket, reads back a marker and checks that only one shell exists. The same test decodes a SPICE frame via the existing Go screen client. The native renderer uses Reactor's SwapChainPanel and keeps at most one frame pending. An off-screen x64 Windows test presented and resized Direct3D textures. That does not exercise interactive XAML focus, monitor scaling or input. Reactor exposes key-down and character events, so the first viewer sends paired key strokes with modifiers.

## 2026-12-20 Checking desktop commands against the web UI

The native confirmation listed targets but lacked the web UI's typed environment name check. In ActionBar, the presence of a machine scope determines whether typing is required, even for an environment with only one eligible machine. Desktop now checks the exact name for environment Destroy in the UI and the controller, in addition to comparing the target list. Race tests cover a changed selection, mismatched case, extra spaces, missing input and a machine name.

## 2026-12-20 Native viewer input

A real Windows test with the display swap chain and a pointer move over the test window saw the focused key but no pointer motion on the empty ContentControl. Repeating with a transparent, focusable Grid gave both, and reverting the change lost motion again. Reactor focuses the surface on pointer press, so a missed press also prevents regaining keyboard focus. The viewer now waits for the SPICE input channel before declaring the first frame ready. A Linux test verifies coordinates and key press/release after decoding on the guest side. The Windows test targets its own process and restores the pointer when it has not moved. No input was sent to a live user guest.

## 2026-12-20 Built-in Windows terminal

The terminal required a separately installed DLL matching the architecture, and Reactor's terminal control consumed private frame types. Desktop now feeds kept shell bytes into github.com/northlighthq/vt v0.3.0 and renders its snapshots with DirectWrite and Direct2D. The terminal and guest display share DirectX swap chain creation. Only terminal replies go back to the shell. Guest escape sequences have no host clipboard handler.

Windows x64 off-screen checks passed at 100% and 150% scaling along with the guest display test. Both Windows archives contain a CGO-disabled executable with the Go VT module and no Ghostty references. Tests cover wide cells and concealed text. The new library stores one rune per cell, so combining marks and multi-code-point emoji can lose detail.

## 2026-12-20 Guest display corruption during live viewing

The reported window recording looked correct despite severe artifacts on the physical display. That is consistent with a presentation issue, but does not identify a driver or prove which stage failed. The viewer now uses an ordinary WinUI Image with a reusable WriteableBitmap, converts RGBA to opaque BGRA, and follows the input grid for uniform scaling. The old swap chain remains selectable with INCUS_DESKTOP_RENDERER=dxgi for comparison. Reactor gained BindBitmap and WatchSize, using generated Windows metadata bindings.

Windows x64 drew repeated and resized bitmap frames. The single pointer jump was intermittent with both renderers. The test now checks placement and attempts motion inside the picture after entry if the pointer stays still. A run delivered both keyboard and pointer events. The original physical monitor and sustained motion still need confirmation without recording.

### 2026-12-20 Guest display fix confirmed

The user confirmed that switching to the WinUI bitmap viewer resolved the live rendering glitches on the affected display. Keep it as the default. Sustained motion and transitions between monitors with different DPI settings remain separate checks.

## 2026-12-20 GPU acceleration for the composed guest image

The verified WriteableBitmap path converted every RGBA pixel on the UI thread. Desktop now prefers a hardware Direct2D SurfaceImageSource in the same XAML Image. The guest viewer copies and uploads the bounding rectangle from TakeDamage. Initial display and size changes require complete images. Keeping a complete CPU snapshot also lets the viewer restore the picture immediately through WriteableBitmap after GPU failure. The independent swap chain remains opt-in.

On Windows x64 the forced GPU and bitmap tests both captured a green patch surrounded by the original red image and completed resolution changes. A simulated lost surface restored the full bitmap. Reactor's new factory call has linked adapter coverage. A Linux amd64 microbenchmark of CPU snapshot copying at 1920 × 1080 measured 210 µs for a full frame and 0.41 µs for a 64 × 64 update, both with zero steady-state allocations. This excludes decoding, uploading and presentation. Capture cannot rule out the original physical monitor glitch.

### 2026-12-20 Accelerated viewer build confirmed

The user confirmed that the updated viewer works on the affected display. Keep Direct2D as the default with automatic bitmap fallback. The report confirms the visible result. It does not identify which renderer ran on that machine.

## 2026-12-20 Native interface fidelity

The Windows preview arranged most tasks as a vertical list of buttons. The web UI keeps identity, state and commands together. Desktop now renders a separate navigation pane, grouped inventory with monitored usage, a shared machine header and sections, scoped commands and compact lists. The header switches to a section selector in small windows. Native menus, ComboBox filters, user-selected theme and Windows accent buttons preserve platform interaction. A component comparison and fixture instructions are in desktop/README.md.

Reactor needed a MenuFlyoutItem Click binding. UI Automation invoked More and Destroy on a disconnected fixture. Immediate focus during the click did not reach the confirmation editor. Posting focus after layout did, and the fixture verified both selected machines without submitting. Live host updates retained the incomplete typed name. Windows x64 captures covered light and dark views at 150% display scaling, with effective widths of 1265, 685 and 465. The desktop race suite passed with the fake daemon. ARM64 was cross-built only.

The root module and web client changed to wei during this work. Desktop uses the current module, API prefix in request fixtures, and product name in its Windows build target.

## 2026-12-20 The rename to wei

The product, called incus-provision while it was a working name, is now **wei**: command `wei`, daemon `weid`, guest agent `wei-agent`, log store `wei-logd`, Tailscale host program `wei-tailscale`, packages `wei` and `wei-logs`, paths `/etc/wei`, `/var/lib/wei`, `/run/wei`, API `/wei/1.0`, headers `X-Wei-*`, Incus labels `user.wei.*`, environment variables `WEI_*`, Go module `github.com/moriyoshi/wei` (where the project will be published; nothing was pushed). Nothing was ever released, so the line of code is one: no compatibility freeze, but test installs exist, and they keep working.

What was decided, and why:

- **State moves in the package, not the daemon.** `weid migrate` (`internal/legacy/migrate.go`), run by the new `postinst` after dpkg has removed the old package, because it has to happen while every unit is stopped, it covers three programs' state (daemon, log store, Tailscale host program) and it can be tested without a daemon. It is idempotent, and refuses (naming both folders) when old and new both hold data; the daemon also refuses to start then (`legacy.CheckState`). Settings files a person edited are carried over with old paths rewritten; a file that is only the old default is left to the new package. A versioned `Replaces` would not have matched the old builds (all `0~dev`), so the new packages have unversioned `Replaces`/`Conflicts`.
- **Incus objects are adopted, never recreated.** Reads accept `user.provision.*` and `user.incus-provision.bootstrap` as the new labels (`incus.WithLegacyLabels`, so all engine code sees one name); the engine rewrites them on objects that pass the usual identity checks, only when the machine is idle (it holds the machine lock; busy means try later). An object with none of our labels is never touched (test `adopt_test.go`). The names of objects are **kept**: `prv*` bridges, `provision-*` device names and snapshot prefix, `provision-box/` image aliases and `provision.*` image properties say "provision" as the verb, and renaming a bridge or a device would cut a running machine off. New installs use the same names for those, so a new and an adopted object look alike.
- **The guest agent moves by the update path.** `install` of the new program (Linux systemd and OpenRC, Windows service) renames the state folder, runs the usual swap and health check, and only then deletes the old service and files; any failure takes the existing rollback road and starts the old agent again. The host probes the new layout and then the old (`api.LegacyLayoutFor`) so a machine with an old agent works until it is moved; running jobs defer the move. A bug the first host test showed: the probe for the old layout adds execs, so tests that counted calls were changed to look for the call by content.
- **The old API path answers 404 with a message naming `/wei/1.0`**, not a redirect (a client following it would send its token to a path it was not written for). Environment variables and Vagrantfile keys have no aliases: the provider key in the Vagrantfile is `incus`, never product-named. Browser keys `incus-provision.*` are copied once to `wei.*` (`web/src/lib/migrate-storage.ts`, imported before the modules that read them; the session token too).
- Kept on purpose: the Windows virtiofs tag `incus_provision-folder-N` (Incus builds it from `incus_` and the device name `provision-folder-N`, so renaming it would break mounted folders); WSL storage dirs of existing distributions (`/var/lib/incus-provision-storage`, `-images`: Incus recorded the path), joined to the new daemon by drop-ins; `incus-provision-dev`, the person's test distribution.
- The in-guest link interface is now `wei0` (the old tun disappears with the old process). The IncusOS marker is `.wei`; the daemon accepts `.incus-provision` as its own and replaces it.
- **Logo** (`assets/logo.svg`): inline SVG with CSS variables in the web UI (light: the circle takes the surface colour; dark: white circle and `--accent` face), the white-circle badge with 14% padding everywhere else (`scripts/logo/render.sh`: the tab icon, MSIX logos, the WSL `.ico` with 24/32/48/64/256 px, the README).

Evidence is in the test suites named in the entry above: `internal/legacy`, `internal/engine/incusengine/adopt_test.go`, `cmd/wei-agent/migrate_*_test.go`, `internal/agent/host/legacy_test.go`, `web/tests/migrate-storage.test.ts`, `web/e2e/logo.spec.ts`, `packaging/deb/test-rename.sh` and `test-rename-env.sh` (old `.deb` in, new `.deb` over it, a machine that keeps running). Not checked: whether `wei` clashes with a package or command name elsewhere (no archive index was consulted).

## 2026-12-20 Desktop after the module rename

The separate desktop module still required `wei` after the root moved to `github.com/moriyoshi/wei`. Its local replacement resolved the directory but Go could no longer resolve the API's imports. The desktop module, imports and replacements now share the full prefix so the desktop can also import the root's internal packages. Both Windows builds and the desktop race suite against `weid-fake` passed. Run the desktop checks separately after module changes because the root's `go test ./...` skips nested modules. The desktop sources were untracked at review time.

## 2026-12-20 Desktop follows Windows colors

The web palette and window theme picker overrode Windows preferences. Desktop now inherits the WinUI theme and uses built-in brushes for backgrounds, selection, accent, text, and status, including the terminal window controls. Keep chart series and guest content independent. Only the layout fixture forces light and dark modes. TestNativePages passed on Windows across ten views and states, and the overview captures showed the system accent and no theme picker.

## 2026-12-21: golangci-lint, and what it leaves out

Added golangci-lint (v2, standard linters; `make lint`, CI job `go`). On the tree as it was it reported about 2,050 findings,
almost all unchecked `Close`, `os.Remove`, `fmt.Fprintf` and similar, half of them in tests. `.golangci.yml` leaves those out
(cleanup and best-effort writes, errcheck in tests, staticcheck's QF style hints); the remaining 305 were fixed, and no real
bug was among them (a few loops that always ran once, a recomputed value never read). One conflict has no clean form: a bare
`<-errc` that waits for a goroutine is an errcheck finding, and `_ = <-errc` is staticcheck S1005; those 16 places carry
`//nolint:errcheck` with the reason. golangci-lint is built from source (`go install`, verified by Go's checksum database),
because a release binary built with an older Go than go.mod's refuses to lint the module.

## 2026-12-21: the log store's shim source was lost with build/

`packaging/imbh/build-native.sh` compiles our own Rust crate `imbhbao` (the shim between IMBH and Go) from
`packaging/imbh/shim/`, but the crate only ever lived in `build/imbh/shim`, which Git ignores; emptying `build/` to save
space removed the only copy. Nothing in Git could rebuild the native files after that. The pinned tarball itself survived:
re-packing `packaging/imbh/out/native` with the script's own tar and xz flags gave the pinned checksum (9246cf84...)
byte for byte, so `make native NATIVE_URL=packaging/imbh/out/imbh-native.tar.xz` still works here. Rule: sources never go
under `build/` or any other ignored directory; what a script reads as input is in Git.

## 2026-12-21: the lossy picture tests ran on the machine's clock

`TestLossyVideoCostsFarFewerBytesAndEndsExact` failed in CI (whole suite in parallel, `-race`) with "balanced 3.80 MB/s, 1.7x
less than sharp" and "257807 pixels differ" 900 ms after the video stopped; it passed alone. The same class failed in
`TestTextAreaIsNeverLossyBesideVideo`, `TestPictureSettingChangesAtRunTime` and `TestScreenshotViewerNeverGetsLossyPictures`
on a loaded machine (40 busy loops on 16 cores: every run of the first failed, "balanced sent no JPEG"). Cause: the tests played
a "30 Hz" video from a wall-clock ticker and read the byte rate in wall-clock seconds, while the server decides "video" with
its own wall clock (a cell must change at least 12 of 20 frames, each within 120 ms of the last, for 300 ms). A starved
machine delivers 5 to 10 frames a second, which is not video, so nothing went lossy; and the fixed 900 ms for the refinement
(250 ms delay plus 1 MB at 4 MB/s) is too short when the writer is starved. Not a product bug: the refinement is only late.
Decision: the tests drive the server's clock. `Server.lossyClock` (unexported; `TestSetLossyClock` in `export_test.go`) feeds
`lossyState.nowFn`, which the classifier tests already used; production keeps the wall clock. A test paints one frame, moves the
clock 1/30 s, and waits until the server has started a frame, so a painted frame is a presented frame on any machine; rates are
bytes per second of that clock; "ends exact" polls with a 2 minute limit and moves the clock 50 ms per poll, so the refinement
comes due however slow the machine is (the writer waits on a real timer of at most the refinement delay). Result: sharp 26.0
and balanced 1.0 MB/s every run, on an idle machine and under load.


## 2026-12-21: package the WinUI client with the tray supervisor

The sibling Reactor bootstrap checks for package identity and skips dynamic
framework attachment inside an MSIX. The optional Desktop build therefore
declares Microsoft.WindowsAppRuntime.1.8 and includes the client, license and
notices. The base package remains independent of the sibling checkout.
The Windows SDK built both packages with the same fresh image. Windows tests
rejected ARM64 input for x64 and dispatched the tray action only after readiness
with a simulated session. Payload hashes, the upgrade identity check and the
temporary signing test passed. Signed deployment and WinUI activation from the
installed package remain untested.

## 2026-12-21: the log store's shim rebuilt from the agent transcripts

The crate `imbhbao` is back in Git as `packaging/imbh/shim/` (Cargo.toml, Cargo.lock, signatures.json, src/lib.rs, 415 lines).
Nothing was written from memory: the first lib.rs and the Cargo.toml were written by a build agent through heredocs, and every
later change (request ids and `ib_cancel` with the SQL row/byte cut, `ib_version`, the `wal` and `maintenance_secs` options, ingest
through the async methods so that `WalMode::Always` is durable, one shared tokio runtime, the opt-level "s" / fat LTO profile,
the version fallback "unknown") was a python or sed command in the same transcripts. They were replayed in order, and the result
was checked against three listings that the transcripts hold of the finished file: lines 195-305 (after the last change) and lines
150-300 and the whole Cargo.toml (matching exactly), and lines 400-415 (matching except the `"0.9.0"` that a later sed turned into
"unknown"). Only the Apache-2.0 `license` line is new.
- **Lock.** IMBH v0.10.0's own Cargo.lock plus `cargo fetch` (which adds the shim's entry) gives a Cargo.lock whose sha256 is
  a087cb53..., the value `pins.env` already had: byte-identical to the lost one, so `pins.env` is unchanged.
- **API.** `bao-signatures-amd64.json`, `bao-bindings-amd64.json` and `bindings_linux_amd64.go` (and every other generated Go file
  but `symbols_linux_amd64.go`) are byte-identical to the old build: `ib_open`, `ib_call(h, op, id, req, len, &out, &outlen)`,
  `ib_cancel`, `ib_close`, `ib_free`, `ib_version`, `ib_uncaught_panic`. `symbols_linux_amd64.go`, `symbols_linux_amd64.s`,
  `bindings_linux_amd64.s` and the manifest/debug JSON differ only in the 12-hex-digit namespace bao derives from the sha256 of the
  stripped object (`bao_elf_<hash>_`, `bao_fixed_<hash>_`) and in the hashes of the .syso files; with those normalised they are
  identical. The .syso files differ (97,325,664 against 97,351,336 bytes) because panic messages and debug paths of the crates
  hold the build directory: the old one was `.../build/logs-all/tree/packaging/imbh`, the new `.../packaging/imbh`, 20 characters
  shorter, 1,087 times for the cargo registry alone. glibc floor 2.35, 43 sections, 120/255 functions per bucket, as before.
- **New tarball:** 591211b94fa0f9412304776c0826ff6f16dcc6705f473df51fd3303262d02dc0 (11,831,132 bytes; was 9246cf84...);
  `native.sha256` has it. A second build from nothing (out/ and work/ removed, cargo cache kept) gave the same checksum. amd64:
  8 min wall, rustc peak RSS 5.2 GB under `MemoryMax=8G`.
- **Evidence:** `make logs-test` (logd 5.5 s, imbhstore 42 s), `make logs-deb` with `packaging/logd/verify.sh` (42 checks, all ok)
  and `packaging/imbh/verify-native.sh` (`_cgo_init` 16 bytes, "unknown handle", version "imbh 0.10.0 ad476f7e... (shim 2)")
  all passed. The build lands at a different path than the old one, so the tarball is reproducible only from this checkout
  location (`packaging/imbh`); `--remap-path-prefix` would lift that and was not tried. arm64 is still open (TODO.md).

## 2026-12-21: the native files now build the same anywhere

The recovered shim reproduced its tarball only from the same folder: a copy built in another folder differed. Two causes.
Rust and C embed source paths in panic and debug strings: fixed with `--remap-path-prefix` (tree and cargo cache) and
`-ffile-prefix-map`. That removed every path from the strings, but the objects still differed by 12 KB: Cargo's crate
hash (`-C metadata`, which appears in every mangled symbol) uses the absolute path of a path dependency that lies outside
the workspace's folder, and the shim read IMBH from `../src/imbh`. Only the IMBH crates' symbols differed; registry crates
were identical. IMBH is now fetched into `shim/vendor/imbh` (ignored; `exclude = ["vendor"]` keeps its crates out of the
shim's workspace), so Cargo hashes the relative path. Cargo.lock does not record paths, so `SHIM_LOCK_SHA256` is unchanged.
Evidence: two builds, from the repository and from a copy in an unrelated deeper folder, both gave
43f8f9e975519408131bd13112dfaed8f9fc867bec20bb2d51d2c348139b7617, now in `native.sha256`; with it `make logs-test`,
`make logs-deb` (packaging/logd/verify.sh) and `verify-native.sh` pass. CI builds it the same way
(`.github/actions/imbh-native`), so a runner either reproduces the pin or fails.
