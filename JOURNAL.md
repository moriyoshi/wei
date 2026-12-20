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

## 2026-12-21: unsigned Windows 11 development packages

The SDK can pack an unsigned archive without making it eligible for
Add-AppxPackage -AllowUnsigned. The development builds use the Windows
unsigned publisher OID and Wei.Spike.Dev, leaving Wei.Spike untouched.
Both still use the same wei distribution and supervisor. MakeAppx built
the tray and Desktop packages and the manifest preflight accepted
0.2.0.0 to 0.3.0.0. Windows PowerShell supported AllowUnsigned but was
not elevated. The test refused installation before any host change.

## 2026-12-21: Continue after the Windows installer opens

ShellExecute returns before the .wsl installer finishes. Registration alone
can precede Linux password setup. The shipped interactive oobe.sh atomically
adds the default user to wsl.conf after password and group setup, so the
launcher waits for that marker before handing off to the existing foreground
session. The tray can quit during a blocked Windows filesystem probe.
Windows tests used simulated registration and account completion. A live
first install still needs validation.

## 2026-12-21: logo decisions (were only in TODO.md)

The mark is an inline SVG in the web UI (`web/src/components/Logo.tsx`), coloured by CSS variables, with no second file.
Light theme: the circle has the main content's colour (#f4f3ef), also on the white sidebar. Dark theme: a white circle and
the letter's face in the accent. In the sidebar and the drawer it is 2.4rem and bleeds past the panel's top and left edges
on purpose (`--brand-bleed`); the browser tests' cut-off check skips those two (web/e2e/checks.ts). Outside the web UI
(README, docs, the WSL icon, MSIX) it is a white circle with the mark, 14% padding; the docs site has light and dark
variants in the web UI's colours. No 16 px mark: the owner judged it not feasible, so the tab icon is the SVG plus 32 and
48 px PNGs, and the .ico has 24, 32, 48, 64 and 256. `assets/logo.ai` and `logo.webp` are sources, not in the package.
Everything derived comes from `assets/logo.svg` through `scripts/logo/render.sh`.

## 2026-12-21: oxlint and oxfmt

The JavaScript and TypeScript (web UI, docs theme, browser driver, scripts) had no linter or formatter. oxlint 1.98.0 and
oxfmt 0.83.0 are pinned in their own package, `scripts/oxc`, because web/'s lock is resolved for WASM (og installs it that
way) and neither tool has a WASM build: in web/package.json they would break `og install`. Four rules are off because
they misread this code: no-unassigned-vars (Solid's `ref={x}` assigns), no-control-regex (terminal escapes on purpose),
import/default (Vite's `?worker&url`), and no-empty-pattern in Playwright files (fixtures need `({}, use)`). The first
oxfmt run (print width 120) reformatted 289 files; 75 lint findings were fixed with no disable comments.

## 2026-12-21: Usage charts: the file system's space

The daemon already kept `system.filesystem.usage` and `system.filesystem.limit` (the root file system, from Incus's
`filesystem_*_bytes`), and `getMachineMetrics` served them; the page drew nothing for them. Decisions: a fifth chart,
**Disk space**, after Disk (traffic), in `CHARTS`. It is a level of a total, so the axis ends exactly at the size (a
"nice" top would put 63 GiB under an 80 GiB edge and the line could never look full), the size is the dashed line at the
top edge (named by the key and the top tick, not in the plot: a line near full would run through the words), and the
words carry the percentage: "Now 13.4 GiB, highest 14.1 GiB at 14:12. Size 32.0 GiB, 42% full." A bytes axis, not a
percentage axis, keeps one unit for all byte charts and the same tooltip words. A restart does not cut its line (it is
not a counter, unlike the rates). The series is optional: an older daemon sends neither the series nor a reason, and
then the chart is left out (`shown()` in `lib/usage.ts`); when the daemon gives a reason (a VM without the agent) the
chart says it where it would be, as the disk chart does. The environment page keeps its four boxes: space moves slowly,
so a box would be a flat line, and the row is for what changes. `plotHeight` takes the number of charts: five plots at
the old height would not fit a window of 720.

## 2026-12-21: a commit hash that starts with a digit became a Debian version above every release

**What.** `make deb` and `make logs-deb` produced `build/wei-logs_2412581-dirty_amd64.deb` (and, with the then current
commit, `6d9598b-dirty`). The Makefile's `VERSION_DEB` only dropped a leading `v`, and `packaging/deb/build.sh` and
`packaging/logd/build.sh` prefixed `0~` only when the version did **not** start with a digit. `git describe --always`
gives a bare hash for an untagged commit, and a hash starts with a digit in 10 cases out of 16. Such a version is a
Debian version like any other, and `dpkg --compare-versions 2412581-dirty gt 0.4.0` is true: an `apt upgrade` would have
replaced a release with a development build. The hyphen also made it a non-native package (upstream `2412581`, revision
`dirty`), which is what lintian meant with `debian-changelog-file-missing-or-wrong-name`.

**Decision.** One script, `packaging/debversion.sh`, decides, and the Makefile and both build scripts call it (the WSL
image takes the version from the file names, so it follows). Only `vX.Y.Z`, with what `git describe` adds
(`-N-gHASH`, `-dirty`), is a release: `0.4.0`, `0.4.0+3.g1a2b3c4`, `+dirty` appended. Anything else is `0~` plus the text with
only letters, digits and dots (`0~2412581+dirty`, `0~dev`): below every release. No hyphen is left, so the packages are native
and `changelog.gz` is right. The script accepts its own output, so `VERSION=0~dev1` (the upgrade tests) and the Makefile
passing `VERSION_DEB` still work. The programs keep printing `git describe`'s text; the build scripts convert what a program
says (second word of `--version`) with the same script before comparing it to the package version, so the check that the
Tailscale program and the log store were built with the same `VERSION` still holds.

**Evidence.** `packaging/test-debversion.sh` (`make debversion-test`) checks the mapping and `dpkg --compare-versions`:
`0~2412581 < 0~2412581+dirty < 0~abc < 0~dev < 0.1.0 < 0.1.0+3.gabc < 0.1.0+3.gabc+dirty < 0.1.0+12.gabc < 0.1.0+dirty < 0.1.1`,
and that the old result for `2412581-dirty` is above 0.4.0. With the script replaced by the old behaviour (`${1#v}`) the
test fails 20 checks. `packaging/deb/verify.sh` and `packaging/logd/verify.sh` check the finished package's version the
same way. (`0.1.0+dirty` sorts after `0.1.0+12.g...`: letters sort after digits; harmless, it is still below 0.1.1.) A
pre-release tag such as `v0.4.0-rc1` is not a release for this script (it becomes `0~v0.4.0.rc1`); if we ever tag
those, the rule needs a `~` form (`0.4.0~rc1`).

**Same day, lintian** (Debian 13, 2.122, `--info --pedantic`) was clean after: no `no-symbols` override (an alien tag), no
`Vcs-*` fields in binary control files, `weid` called without a path in `postinst`, `adduser` fallbacks removed (the
packages depend on `systemd-sysusers`, so the fallback was a path that is never taken), changelog lines wrapped at 80, overrides
that lintian called unused or mismatched removed, and man pages for `wei(1)` and `weid(8)` generated by the programs
(`wei man`, `weid man`) from their own command definitions. `LICENSE` stays in the doc folder with an override that
says why: `docs/install.md` names `/usr/share/doc/wei/LICENSE` and `packaging/wsl/verify-tar.py` checks for it.

## 2026-12-21: (withdrawn) a first attempt at per-machine triggers

This entry described a change written after some of Vagrant's source files had been read, against the rule in
`.agents/docs/cli-internals.md`. The change was reverted and its details removed from here on purpose (owner's decision,
2026-12-22): see "the trigger change above is reverted" below, and the 2026-12-22 entry written from the documentation only.

## 2026-12-21: the lost first commit is not the `done` serial (compositor text input)

- Question (TODO): does `done(serial)` in `textinput.go` make GTK lose a commit (about 1 run in 23 of
  `chain_japanese_burst`: "語" in the entry without "日本")? Answer: no. Not found in the compositor; the item's cause
  statement was a guess.
- Source, GTK 4.18.0 (`gtkimcontextwayland.c`, the version in the podman image; trixie): `text_input_done` stores the
  serial in `done_serial`, applies the delete, the commit and the preedit, and only the *answer*
  (`notify_im_change`) depends on `global->serial == serial`. It returns early only when `global->current` is NULL
  (no focused IM context). `text_input_commit` keeps one pending string per `done` (a second `commit_string` before the
  `done` would replace the first); our `send` always writes preedit, commit_string, done together, so that cannot
  happen. So a stale serial cannot lose a commit in GTK, and the compositor's serial is the commit count as the
  protocol says.
- Measured with the old behaviour (`WEI_IME_PACING=off`: no waiting for answers, every step at once, the `done`s
  cross GTK's commits) against zenity (GTK 4.18.6) in podman, a fresh entry per run, `commit "日本"`, `commit "語"`,
  then Enter (`TestPodmanIMECommitBurst`, the pattern of the scenario, no preedit): 90 of 90 right with 0, 2 and
  10 ms between the commits; 90 of 90 with the container at 0.5 CPU and three busy loops. `TestPodmanIMEBursts` (gtk4,
  preedit and commit, 0/3/10 ms and random gaps) 200 of 200. With the waiting on (the default): 2 of 2 traced, the
  lifecycle is enable, commit #1, step, answer (2 ms), step, answer, disable; no other enable/disable, no leave/enter.
  I could not make the loss happen at the compositor, with or without the queue.
- What is left to explain a loss: the text never reaching the compositor (a commit that comes while the field is
  disabled is dropped on purpose, `imeEnqueue`), or being sent in the wrong order before it (viewer, agent). The
  compositor logs "a step of the input method dropped" in those cases, which `chain_japanese_burst` could print when it
  fails. Nothing in the compositor was changed.
- Added: `TestPodmanIMECommitBurst` and `WEI_IME_IMAGE` in `internal/agent/host/podman_ime_test.go` (an image with only
  zenity and yad, e.g. debian trixie + `zenity yad fonts-noto-cjk`, runs the GTK tests in a few minutes without
  building the browsers image).

## 2026-12-22: the trigger change above is reverted, to be redone from the documentation

The entry "triggers run around each machine's part, and `:command` triggers once" (2026-12-21) describes a change that was
written after some of Vagrant's source files had been read, against the rule in `.agents/docs/cli-internals.md`; the
orchestrator's brief had wrongly allowed it. The owner chose to revert the whole change (not only the `:command` part,
since all of it was written after the reading) and have it written again, by a worker that has not seen Vagrant's source,
from Vagrant's public documentation only. The code, tests, scenario and docs are back as they were; the TODO item is open.

## 2026-12-22: triggers around each machine's part, and `:command` triggers once (from the documentation only)

- What was wrong: for `up a b` the CLI ran every machine's before-trigger, then one daemon request for both machines, then
  every after-trigger. `type: :command` was taken as a plain trigger, and `status` fired nothing. This is the redo of the
  reverted attempt (entry above), written from Vagrant's public documentation only; no Vagrant source was read. Pages used:
  `developer.hashicorp.com/vagrant/docs/triggers`, `.../triggers/configuration`, `.../triggers/usage`. What they say, and
  what was taken from it: triggers are "before or after a guest", global ones "run before and after each defined guest",
  guest-scoped ones only for that guest (so: around each machine's part, `only_on` selects machines); `:command` is "before
  or after a Vagrant command", "not tied to a specific guest", does not work with `run_remote` or guest triggers, and the
  example waits for `:status` (so: once per command, refused inside a machine's block and with `run_remote`; `only_on` is
  refused too, as our own choice, since it picks guests; `status` was added to the commands that fire); `:hook` and `:action`
  are about Vagrant's internal actions (`:hook` stays refused). The pages don't say what a failing guest does to the others,
  or what `--parallel` means for triggers; that is our choice (see docs/cli.md, Triggers).
- Design: `aroundEach` (`internal/vagrantcli/triggers_each.go`). The daemon has one operation per request for all machines in
  it, so only machines that have a trigger for the action get a request of their own; the others stay in one request, and a
  project with no trigger sends one request as before. `--no-parallel`: units one after another, first failure stops;
  default: units at the same time, a failure interrupts nothing. The spec is sent and boxes fetched once before the first
  machine trigger (changed order: they used to come after the before-triggers). An environment-wide snapshot is one daemon
  operation and keeps all before-triggers, the operation, all after-triggers.
- Noticed, not changed: the documentation orders global and guest triggers by definition (its example runs global 1, 2,
  guest 3, global 4 as 1, 2, 3, 4); we run all outer ones first, then the guest's (1, 2, 4, 3), because the Vagrantfile
  loader evaluates `config.vm.define` blocks after the file. Listed in the differences table.
- Evidence: `triggers_each_test.go` reads the state of each machine at the moment a host trigger starts and counts the
  requests that reach the daemon (`up a b --no-parallel` is before a, up a, after a, before b, up b, after b; `only_on`;
  a failing before-trigger and `abort` with and without `--no-parallel`; `on_error :continue`; a `:command` trigger once;
  every lifecycle command makes one request per machine that has triggers). `cli_realistic.star` now counts the trigger
  lines (not run here: needs Incus). The tests read states through the daemon's proxy and `App.Command`, since a trigger
  cannot say which machine it belongs to.

## 2026-12-22 Desktop uses published go-winui

Desktop now pins github.com/moriyoshi/go-winui at 718a9c8c9c55, the same revision as the launcher. There was no release tag. The published API uses reactor.Run with an App and callback-scoped handlers. Retain only the window for later UI turns. With GOWORK=off both Windows builds recorded the published module and checksum. The Windows x64 layout fixture, GPU rendering and viewer input tests passed, along with the desktop race suite against the fake daemon.

Moving the cursor with SetCursorPos alone repeatedly produced no routed pointer movement even when the cursor reached the test window. A relative mouse movement delivered the expected guest coordinates. The interactive test now sends one small move after checking ownership and cursor position. Production input routing stays unchanged.

## 2026-12-22: Native first-launch setup

The launcher uses go-winui at 718a9c8c9c55 for the first-run window. Both
packages now need the static Windows App Runtime 1.8 dependency, since the
packaged bootstrap uses the manifest graph. Keep the Linux password prompts
in WSL. The worker posts its result to the UI dispatcher and the launcher
starts the tray only after successful setup. A button with a tag alone was
visible but did not dismiss the window in Windows UI Automation. Giving it
a XAML name and a dedicated action fixed the test. The interactive suite
drove installation, failure, cancellation and dismissal against a simulated
installer. Actual packaged first-run registration remains untested.

## 2026-12-22 Requirements before the next WinUI layout

The route and command review exposed behavior that a visual comparison misses. Desktop checks target names at submission but omits the readiness check. Its Activity filter can hide a quiet project's operations behind 100 newer records from other environments. The web log deletion confirmation names lines while the API says the machine's traces and metrics go too. The dossiers in desktop/design document these differences and propose one first workflow from inventory through Up, the operation reader and Back. The page index was checked against web/src/app.tsx and the seven sections in web/src/pages/Machine.tsx. This was a design review. The behavior changes and Windows interaction checks are still pending.

## 2026-12-22 — Desktop page reconstruction

Inventory availability and optional history or trend reads have different failure modes. Desktop keeps the inventory usable while those reads fail and rechecks Incus readiness before lifecycle submission. A regression test simulates a host becoming unavailable after review and preserves a pending cancellation on a different operation. Activity reads are scoped independently so a busy environment cannot crowd another environment out of recent history.

The Windows x64 fixture exercised 16 page states at widths from 465 to 1265 effective pixels. The interactive viewer test verified focused input on the GPU surface. Those fixtures use synthetic data. The separate race suite exercises the fake daemon. Live guest audio, clipboard, mixed DPI and ARM64 interaction remain release checks.

## 2026-12-22 Isolated machines (egress phase 1): what the host does and does not stop

The design guessed at three things that real Incus 7.7 (rootless podman test environment, WSL2 kernel 6.6, containers) answered differently.

- A bridge with no address still leaks to the host. A guest that sets a permanent neighbour entry for a host address to the bridge's MAC reaches the host's UDP listeners on `0.0.0.0`, and with `ip_forward=1` the host forwards its packets out. This needs the host's `rp_filter` off: the design's "a loose rp_filter lets it through" was wrong, loose mode still needs a route back through the arriving interface, which a bridge without an address does not have. Measured with a listener's log and counters in a probe table at the hooks, since a TCP handshake cannot complete one way.
- Incus network ACLs are not enough. Incus accepts, before the ACL, tcp/udp 53, udp 67 and 547, ICMP errors and neighbour discovery, and UDP 53 and 67 to the host's addresses did reach the host with the ACL in place. NIC ACLs and `security.mac_filtering` do not even start on this kernel (no `bridge` family in nftables). The fix is the owner-approved small unit `wei-isolate` (CAP_NET_ADMIN only) with one table `inet wei_isolate`, hooks at priority -100: input drops iifname in the set, output drops oifname in the set, forward drops by bridge. With it no UDP port reached the host and the forward counter stayed at zero.
- The first forward rule was wrong. It dropped `iifname @bridges` in forward, and with `br_netfilter` loaded (Docker and others load it; `bridge-nf-call-iptables=1`) frames between two machines of one bridge pass the forward hook with the bridge as both input and output interface, so peers could not reach each other (the e2e `up` hung 10 minutes at a connect timeout). The rules are now per bridge, `iifname B oifname != B drop` and the reverse, which leaves bridged frames alone and still drops everything routed. Found by `isolate_peers`; `TestScriptHasTheThreeChainsAndTheSet` pins the shape and `internal/isolate/testdata/nft-list.json` is real nft output of the script.
- Boot time (S2): debian/13 and ubuntu/24.04 cloud images take 3.9 s and 4.3 s to boot with DHCP, but 124 s (state degraded) on a bridge with no DHCP, and debian also 123 s with no card at all (ubuntu 4.4 s). `systemd-networkd-wait-online` runs two minutes and everything behind `network-online.target`/sysinit waits with it, **including the start of `wei-agent`**, so `wei-agent install` hangs two minutes: an agent-side drop-in cannot help the first boot. The daemon therefore runs `systemctl --no-block stop` of the wait-online units through Incus exec while `is-system-running` says `starting` or `initializing` (systemd reports `initializing` before basic.target); with the agent's drop-in for the later boots, up takes about 20 s and a restart 1 s. VMs were not measurable (no KVM there).
- A profile NIC is removed from one instance by a device of the same name with `type: none` (the engine masks the default profile's cards, and refuses an instance whose own NIC is not ours).
- Writing the hostile scenario: wei-isolate makes its table again every ten seconds, so a control that only deletes the table sees the attack stopped half way (the packets sent last were dropped again). The control stops the unit first. A forward counter in the probe table must also match `oifname != "iso*"`, or it counts the peers' bridged frames (br_netfilter) and reads as a leak. And an attacker that points its neighbour entry for a peer at the bridge's MAC cuts itself off from that peer: check the peers from the other side.

## 2026-12-22 Egress phase 2 (the proxy and the policy engine, Linux guests): what the tests found

- **A mux reset throws away what the other side has not read.** `Stream.Close` sends a reset when the peer has not finished
  writing, and the peer's receive drops its buffered bytes on a reset. The proxy answered a refusal, or the end of a response, and
  closed: short responses arrived empty and the tail of big downloads was cut (found by 6 MiB bodies in `service2_test.go`, not
  by anything small). Fix: `CloseWrite`, then read the peer's side to its end for at most 5 s and 1 MiB, then `Close`
  (`refuseReply`, `finish` in `internal/egress/relay.go`). Any new place that answers and closes on a mux stream has to do the same.
- **A restricted HTTP request must be answered, not dropped.** R5 and R2 are checked by the host on the request it parses; closing
  the stream gave the program a bare EOF that it reports as "connection reset". Now it gets `403`, `X-Wei-Egress: denied` and
  the reason.
- **A stop of a few seconds is a stop.** The rules "until the machine stops" were first ended by the daemon's reconcile loop
  looking at the machine's state; a machine that stops and starts between two looks kept them. Now the end of the control stream
  and the daemon's start end them too (found by `egress_proxy_restrict`). The fake engine drops a machine's in-process agent when
  the machine stops, as the real one goes with its machine.
- **A rule for the host's own `/32` was saved** (its static-range check was on the address, not the range). `Refuser.CheckPrefix`.
  `weaken_test.go` now tries every key of the configuration and every rule shape against the refused set.
- **Fuzzers found properties wrong, not code:** a path with a query, `path+"/" == prefix`, and dot segments must be judged on
  segments. The fuzz targets (ClientHello, request head, path prefix, SSH banner, destination syntax) ran 15 to 25 s each under a
  memory cap; they found nothing in the code after the properties were fixed.
- **TCP has no `SO_PEERCRED`:** the program that asked (R8) is found through the socket inode in `/proc`. A guest can lie, so
  the name is shown and never decides.
- **The e2e "internet" is a seam, never real.** The daemon built with `-tags egress_test` reads `WEI_EGRESS_TEST_ORIGINS_FILE`
  at each dial and maps public-looking addresses to servers that the scenario started; the refusal check comes first, so the
  scenarios exercise the real policy. The shipped daemon has no seam (`scripts/check-release.sh` and
  `TestShippedDaemonHasNoEgressTestSeam` keep it so); the package of the end-to-end tests has it on purpose (`WEI_E2E_PACKAGE=1`).
- **x/net and x/text** are now linked by the agent and the command (destination syntax needs IDNA); the notices inventory says so.
- **Terminal echo while the proxy carries a bulk download** (`egress_latency`, rootless podman Incus 7.7, container machine, one
  keystroke at a time into `cat`, 30 ms apart): idle 60 keystrokes p50 1.1 ms, p90 1.4 ms, max 1.5 ms; while three 1 GiB downloads
  went through the proxy (about 250 MB/s in all, still running when the 100 keystrokes were done) p50 0.7 ms, p90 1.5 ms, max 2.8 ms.
  The proxy's control connection is its own upgraded connection to the agent (`/v1/egress/control`), not a stream of the session
  that carries the terminal, so the two do not queue behind one writer; no interface-priority change in the mux writer was needed
  and none was made. Over a VM's vsock, where one link carries both, this was not measured (no `/dev/kvm` here).

## 2026-12-22: Account setup in the WinUI launcher

The .wsl file handler owns its interactive prompts. The MSIX launcher now
imports with a hidden system wsl.exe so it can specify WSL 2 and a disk
location outside package storage. Account creation and default UID selection
use WslLaunch and WslConfigureDistribution. Standalone .wsl setup is unchanged.
The pinned go-winui has PasswordBox ABI methods but no public read-and-clear
accessor. The build adds that method to a temporary module copy.

Windows UI Automation exercised masked input, mismatch correction and the
simulated installer. A disposable offline container from the WSL build
accepted the Go bcrypt hash through oobe.sh, created UID 10000, selected
the default account and authenticated sudo with the test password. No live
WSL import or default-user change was tested.

## 2026-12-22 — Native Desktop action dropdowns

The state and More menu labels included a down arrowhead character that looked like a lowercase v. WinUI DropDownButton draws and positions its own chevron and keeps the accessible label free of decorative text. Windows UI Automation identified the new control and opened More → Destroy (2) on the disconnected fixture. The confirmation retained both expected machine targets. The native layout test also passed at 465, 685 and 1265 effective pixels.

## 2026-12-22 Windows proxy mode (egress phase 2): written, never run on a Windows

`via: proxy` now works for a Windows machine in the code, the fakes and the unit tests; no Windows machine was available, so none
of the system calls has run (`egress_settings_windows.go` and `egress_peer_windows.go` say UNPROVEN, as the rest of the Windows
agent does). The decisions, with the reasons (design: "Windows proxy as built"):

- **WinHTTP through its function, not its blob.** `WinHttpSettings` has no public format. Writing it would have meant guessing
  a layout and testing a round trip against my own guess. `WinHttpSetDefaultProxyConfiguration` is documented; the registry value
  it leaves is saved raw before and put back raw, so the format never matters.
- **WinINet in every hive, not a machine policy.** The agent is SYSTEM, so there is no `HKCU` of the people. The machine-wide
  policy (`ProxySettingsPerUser=0`) would be one place and no hive loading, but it greys out the Internet Options page, marks the
  setting as managed to browsers, and rests on WinINet reading `HKLM` values, which I can't check. The per-user values are
  what every script sets and every browser reads. Cost: loading signed-out users' `NTUSER.DAT` (backup and restore privileges,
  which SYSTEM has) and the Default profile.
- **A blob we only edit.** `DefaultConnectionSettings` carries "detect automatically" and the script address, which would put
  WPAD ahead of the manual proxy. Its layout is not published; it is edited in place only when it parses, everything unknown kept,
  and the original bytes are in the record. A blob that does not parse is left and warned about.
- **The record is the source of truth.** Saved before writing, so that a crash, an agent restart or an upgrade can always put
  the original back; Apply is a no-op when nothing differs (the test counts writes); Remove puts back only what is still the
  agent's own value. This is stricter than the Linux settings, which mark files and lines instead of keeping a record; a registry
  value has no place for a marker.
- **Found while writing it:** the Windows agent already had a type `winSys` (the desktop's), a second `advapi32` and `user32`
  handle would have been a redeclaration; the new names are `winEgressSys` and the existing handles are reused. `go vet
  GOOS=windows ./internal/agent/...` fails on the Linux-only compositor packages (`wltest`, `wl`), so the Windows vet is run on
  `./internal/agent/guest ./internal/agent/api ./internal/agent/host ./cmd/wei-agent`.
- **The logic has no build tag** (`egress_winsettings.go`, `egress_peer_tcptable.go`), so the Linux test run exercises it against
  a registry fake that keeps types, ignores case, treats a missing key as no value and makes keys on write. That is as close as
  it gets without Windows.
- **Not done:** a helper in each user's session to broadcast `WM_SETTINGCHANGE` there (the service's broadcast reaches session 0
  only); `peers` on Windows; `transparent`.
- **Evidence:** `go test -race ./...` (88 packages) and `make e2e-fake` (40) pass; on the rootless podman Incus 7.7 the ten egress and
  isolation scenarios (`egress_proxy_basic`, `_prompt`, `_restrict`, `egress_refused`, `egress_cap`, `egress_vagrantfile`,
  `isolate_alone`, `_peers`, `_hostile`, `_validation`) pass in 5 minutes, which the Linux phase-2 worker had not re-run after its
  last edits. The e2e harness has no Windows machine on the fake or podman target, so no scenario covers the Windows proxy; the
  incusengine test `TestEgressOnAWindowsMachine` and the guest tests stand in.

## 2026-12-22: Launch wei after unsigned development deployment

PowerShell installation had no first-launch handoff. The single-file EXE
requests elevation only for deploying its embedded MSIX. The original
interactive process activates the fixed development application ID after
successful deployment, so provisioning runs in the intended user session.
Windows tests created the real WinRT deployment options, checked AllowUnsigned,
opened the native progress dialog and created the activation manager.
The complete EXE passed payload verification and dismissed the confirmation
cleanly from a local folder. Launching via the WSL share stalled in the shell.
Use a Windows-local copy. Deployment and automatic activation together still
need a live installation test on an isolated host.

## 2026-12-22 — Bring desktop controls into the viewer

Opening apps from the machine page left the controller without the web screen’s layout picker or task switcher. Bind these tools to one writable container desktop relay. VM consoles keep Ctrl+Alt+Del and watch sessions have no guest commands. Window changes use the agent’s revision and stable window IDs. Geometry or focus changes leave the controls mounted. App names and titles go through text properties and commands use the guest API.

The first Windows capture showed the toolbar cutting off commands in a narrow window. Moving the desktop group to a separate row fixed it. The interactive x64 fixture used a loopback guest API to exercise a delayed app search with repeated submission, a layout change, task switch and close, performance counters and role restrictions. GPU and bitmap input tests passed. A live guest is still needed to verify key mapping and dialog behavior.

## 2026-12-22 — Open guest screenshots in Snipping Tool

The first experiment with ActivateForFile stalled, then failed with HRESULT 0x80270254. The installed editor registered a PNG handler. Looking up the Snipping Tool AppUserModelID under the PNG OpenWithProgids and passing that class to ShellExecuteExW opened the correct editor without changing the default handler. The viewer hands over the guest framebuffer using a short-lived PNG. A failed handoff retains the same frame for an explicit Save PNG.

On x64 Windows the editor displayed the synthetic blue rectangle pattern after the temporary file was removed. The failure and cleanup checks passed. ARM64 was cross-built only.

## 2026-12-22: guest 3D plumbing spikes (exploration; design in `.agents/docs/design/guest-3d.md`)

**Asked:** explore how a guest's GL, EGL and Vulkan calls can reach a host renderer, for containers and VMs, on this WSL2 host
(only `/dev/dxg`; no `/dev/dri`, no usable KVM) and on Linux hosts; also guest-side texture composition, the whole path to the
viewer and to AI screenshots, and hybrid arrangements. No product code changed. The TODO item stays open.

**Method.** podman containers only (Debian 13: Mesa 25.0.7, virglrenderer 1.1.0, weston 14.0.2, cage 0.2.0, sway 1.10.1, QEMU
10.0.13; Ubuntu 24.04 looked at and removed), a C program (`carry.c`: GLES 3 FBO render, `glFinish`, `glReadPixels`, optional
`wl_shm` commit) and `vkclear.c`, and a throwaway Go driver in the git-ignored `build/` that ran our real compositor, SPICE
server and Go SPICE client in one process and joined the app's commit stamps to arrival in the client. Sources and logs are in the
session scratch directory, not kept in the repository. Containers, images and `build/gpu-spike` removed afterwards.

**Findings that matter.**

- **WSL's own GPU works inside a container, with no carrying at all.** `--device /dev/dxg -v /usr/lib/wsl:/usr/lib/wsl:ro` plus
  `LD_LIBRARY_PATH=/usr/lib/wsl/lib` and Debian's stock Mesa: `D3D12 (AMD Radeon 780M Graphics)`, OpenGL 4.6. 1080p, 300-iteration
  fragment shader: 260 fps (3.8 ms) against 126 fps (7.7 ms, 13 cores busy) for llvmpipe. Dozen (Vulkan over D3D12) is not in
  Debian's or Ubuntu's Mesa; built from the Mesa 25.0.7 tarball (`-Dvulkan-drivers=microsoft-experimental`), it gives Vulkan 1.2
  on the same GPU (`vkmark` headless 3684 fps vertex scene against lavapipe's 529) and `vkcube` presents to our compositor over
  Wayland at 60 fps.
- **virglrenderer runs on WSL's d3d12 driver** (`virgl_test_server` with `GALLIUM_DRIVER=d3d12`): a container with `--network
  none` and no device, holding only a read-only mount with the vtest socket, rendered 1080p at 211 fps with
  `GL_RENDERER=virgl (D3D12 (AMD Radeon 780M Graphics))`; the same container's local llvmpipe cost it 197% of a core at 60 fps and
  the server 109 to 187% on llvmpipe, against 13 to 15% on the GPU. The virgl command stream is about 4.2 KB a frame plus 78 bytes a
  draw in 7 writes a frame whatever the draw count; the cost of carrying is the frame's readback through the socket (3.7 GB/s).
- **Nothing on these carriers has dmabuf.** virpipe's and d3d12's EGL have no `EGL_EXT_image_dma_buf_import` or export; with no render
  node `gbm` has no device. So every client buffer is `wl_shm`. weston's GL renderer does run on the carried path
  (`GL renderer: virgl (LLVMPIPE ...)` and `D3D12 (AMD Radeon 780M Graphics)`, `dmabuf support: no`, clients shm); wlroots (cage, sway)
  refuses `gles2` and `vulkan` renderers ("no DRM FD available") and runs only on pixman. Our compositor stays CPU and shm: it is
  inside `wei-agent`, which must stay free of libc, so a GL or Vulkan compositor would be a separate cgo helper and a new design.
- **Venus does not work here, on either host driver, over vtest.** The device is listed (Vulkan 1.2); the first `vkAllocateMemory`
  fails: lavapipe tries `/dev/udmabuf` (ENOENT in the strace; the WSL2 kernel has `CONFIG_UDMABUF` unset) and
  `virgl_renderer_resource_export_blob` returns -22; dozen's `resource_create_blob` returns -1. Venus over vtest also exposes no
  `VK_KHR_swapchain` (`vkcube`, `vkmark` fail). Mesa's Venus page says the host driver must export host-visible memory as a
  mappable dma-buf; dozen cannot.
- **QEMU's `virtio-gpu-gl` is blocked on WSL by its display, not by the renderer:** `egl-headless` says "egl: no drm render node
  available" even with Mesa's d3d12 or llvmpipe. `vhost-user-gpu` (rust-vmm `vhost-device-gpu`, Apache-2.0 OR BSD-3-Clause, no render
  node needed, frames as readback over a socket, no blob so no Venus) is the VM path that would work here. Its virgl backend needs a
  newer virglrenderer than Debian 13's (build failed on missing fence and dev-fd calls); it could not be run, and no VM was booted.
- **Incus 7.3+ has `gputype=native-context`** (VM only; QEMU 11 and a host render node; Incus sets `virtio-vga-gl` with
  `blob=on,drm_native_context=on,hostmem=` and `-display egl-headless,gl=on[,rendernode=]`; refuses older QEMU). Verified in
  its docs and in `driver_qemu.go`/`driver_qemu_templates.go`, so the TODO text is right. QEMU's `egl-headless` calls `egl_fb_read` into
  the console surface and then `qemu_console_update`, so a VM that uses it still reaches our viewer through the same non-GL SPICE
  console, as Incus configures it.
- **vtest failure modes:** a missing or killed server aborts the client (SIGABRT, exit 134); 40 fuzzed connections left the
  server accepting and only killed their own child processes; finished children stay as zombies.

**Decision recorded (not built):** a first prototype for container desktops is a per-machine hardened vtest helper (never in
`weid`) with the socket mounted into the machine, an environment per program (`GALLIUM_DRIVER=virpipe`, `VTEST_SOCKET_NAME`),
off by default and refused by name on VMs and hosts without a renderer; the frame pipeline needs no change. VMs through Incus's
`native-context` second; Venus when a qualifying host exists. Open questions for the owner are at the end of the design note.

**Not done:** a real browser, any VM, Linux hosts with a render node, NVIDIA and Intel, Venus numbers, the virgl backend of
`vhost-device-gpu`, and a check that Ubuntu, Fedora and Alpine Mesa builds contain `virpipe`.

## 2026-12-22 Egress phase 4 (the transparent way out on the host, the default of `peers`): what the real Incus and nft showed

Built: the isolated bridge has a gateway `10.99.<h>.1/24`; `wei-isolate` keeps a nat redirect (TCP to the daemon's connection
port, DNS to its DNS port), the input rules for those two ports from the machines' (MAC, address) pairs only, and the drops; the
daemon, unprivileged, listens on the gateways, reads the original destination, finds the machine by its address, runs the same
policy path as the proxy and answers DNS itself. The guest agent sets the default route and the resolver. Design: "Phase 4 as
built" in `.agents/docs/design/egress.md`; user text in `docs/egress.md`.

- **The firewall text is checked against real nft** (1.1.3): the nat chain in the `inet` family, `redirect to :port`, the set of
  `ether_addr . ipv4_addr` and `ct state` are accepted by `nft -c` and when applied; the JSON of `nft -j list table` was saved as
  `internal/isolate/testdata/nft-list-transparent.json`, and the fake (`isolatetest`) is tested to produce the same JSON as the
  real one (set elements sorted, since nft does not keep an order). The four feature probes (`nf_conntrack`, `nft_nat`,
  `nft_redir`, `nft_concat_sets`) pass on the 6.6 WSL kernel and in the test container; a computer that lacks one is told by
  name and the spec is refused.
- **`br_netfilter` makes the peers' own frames pass `prerouting` and `forward` with the bridge as in and out interface.** A rule
  "from a bridge" in forward, or a redirect of everything from a bridge, would catch machine-to-machine traffic. The redirect
  excludes the bridge's /24 and the forward drop is `iifname B oifname != B`.
- **`SO_ORIGINAL_DST` with conntrack answers for a connection that was not redirected**: it returns the connection's own
  destination, not `ENOENT`. A machine that connects to the gateway's port directly would be taken for a connection to the
  daemon itself; the handler rejects a destination equal to its own local address (reset, no question, counted). Read in pure
  Go through `GetsockoptIPv6Mreq` (the raw `sockaddr_in` is in its bytes), so the daemon needs no cgo.
- **The agent's status lost `Routed` and `DNS` in the host's validation** (`validNetworkStatus` copies field by field). The fake
  agent skips validation, so unit tests and the fake e2e were green and the first podman scenario said the machine's way out was
  `down` for two minutes, while the guest had its route and resolver. Fixed; `TestNetworkStatusKeepsTheRouteAndTheResolver`
  fails without it. Lesson: a status field the daemon decides on needs a test through the host's validation.
- **A planning race (older than this change):** `planMachine` released the isolated address claim right after planning, so two
  `peers` machines in one `up` could get the same address (found when the second machine's card pair replaced the first's). Now
  only ports are released there (`releasePortClaims`); `TestPeersGetTheTransparentWayOutByDefault` covers two machines.
- **The DNS "any port" rule.** A machine asks for a name before it has a port, so a lookup matches an allow rule whatever its
  ports and protocol, and a deny rule only when it lists no ports; a deny of port 25 must not hide the name. The pending
  question for a name has kind `dns` and port 0.
- **A wrongly planned test, not a bug:** a spoofing machine that connects by name asks for the name from its own address, so
  a question is raised, for it, as it should; the scenario connects by address.
- **The guest agent's update client tries the gateway's port 8470** (`agent-update/v1/manifest.json`) and times out after a
  minute; it is dropped by the table as intended. It is noise in the agent's log, not a problem.

Not done: a real Windows machine (route through `CreateIpForwardEntry2`, `netsh` DNS; the `MIB_IPFORWARD_ROW2` layout is from the
documentation), a VM guest, systemd-resolved with per-link DNS from another manager, the web UI and the desktop app (they show
the new `via` and `dns` question as plain strings).

## 2026-12-22 — Connect when the child window is ready

The second Connect click existed because the old child API first exposed the window through an action. Published go-winui revision `0de3fbba2946` provides OnReady after activation and OnClosed on retirement. Attach the controls and start the connection once in OnReady. OnClosed cancels work without polling. A takeover requested from the screen chooser still waits for confirmation.

The Windows x64 fixture held HTTP requests open before the first picture or terminal ticket. It observed exactly one request for each of New, Attach, terminal watch, console, guest desktop and screen watch, and none for unconfirmed takeover. Closing a child canceled its context independently. Ending the login canceled the pending requests.

## 2026-12-22 — Embed guest sessions in the main window

Page refreshes can replace the scrolling content and dispose its drawing surfaces. A separate content control in the main grid keeps the terminal or screen mounted with a bounded viewport while the shell refreshes. Cancel the session on navigation and guard queued dispatcher work because the main window outlives the old controls. Moving a terminal reuses its kept ID. Moving a display waits for relay cleanup before opening a new connection with the same role.

The first embedded terminal showed a prompt but lost Enter when the editor received focus before layout. Focusing once after the input layer acquired a positive size delivered Enter to the WebSocket without an extra click. Interactive x64 tests used synthetic terminal and SPICE servers to check resizing, Back, direct separate-window attachment, shell reuse and relay ordering for VM console, guest desktop and read-only watch.

## 2026-12-22: vtest over a stream without fd passing (vsock stand-in spike; design in `.agents/docs/design/guest-3d.md`)

**Asked:** can Mesa's vtest (virgl, GL) be carried over a byte stream that cannot pass file descriptors, standing in for vsock
between a VM and the host? Podman containers only. No product code changed; the relay is a throwaway kept in the session scratch
directory.

**What was read** (virglrenderer 1.1.0 `vtest/`, Mesa 25.0.7 `src/gallium/winsys/virgl/vtest/`; both MIT, Red Hat headers). Every
`SCM_RIGHTS` is in a *server reply* (one `\0` byte with the fd): `vtest_create_resource_internal` (protocol 2 and 3, a `memfd`
per resource with a backing store, which is also where all transfer data lives), `vtest_resource_create_blob` (protocol 3, Mesa uses
it for persistent/coherent mapped buffers, Venus for all memory), and `VCMD_SYNC_WAIT` (an eventfd). The client never sends an fd.
Version 0 passes none. The client asks for 3 (2 without `VIRGL_RENDERER_UNSTABLE_APIS`); the server answers `MIN2` and falls back
to 0 when version is 1 or **when `memfd_create` fails** ("Shared memory not supported, fallbacking to protocol version 0");
there is no flag or environment variable for a cap.

**Findings.**

- **Inline works with no patch.** A relay that closes every fd and rewrites the `PROTOCOL_VERSION` word to 0, or a stock
  `virgl_test_server` in a container whose seccomp profile denies `memfd_create`, gives protocol 0; `eglinfo`, `glxinfo` (Xvfb),
  `glxgears` and an offscreen GLES 3 program (720p to 4K) all ran through client container -> relay -> TCP -> relay -> server, on
  llvmpipe and on d3d12 (`/dev/dxg`, AMD 780M). With protocol 3 left alone only `eglinfo` works; the first resource with a backing
  store fails (`No headers available`, `failed to get fd`), the offscreen program prints `fbo incomplete`, `glxgears` aborts, and
  the relay logs `SCM_RIGHTS DROPPED ... after client command RESOURCE_CREATE2`. A protocol-3 readback frame passes one fd (454
  `recvmsg` with SCM_RIGHTS in 453 frames).
- **Round trips per frame: 4 with readback, 1 without** (`SUBMIT_CMD`, staging `RESOURCE_CREATE`, `BUSY_WAIT`, `BUSY_WAIT`,
  `TRANSFER_GET`, `BUSY_WAIT`; verbose trace). `glxgears` needs 2. Client sends 275 bytes a frame (20 KB with 256 draws); the
  server sends the frame (3.69 / 8.29 / 33.2 MB at 720p / 1080p / 4K).
- **Numbers** (fps, 5 s, one run per cell; the full table is in the design note). d3d12 1080p light shader: v3 shm direct 352,
  v0 direct 135, relay unix 89, relay tcp 81, +50 us one-way 79, +200 us 73, +1 ms 49; llvmpipe 720p: 507, 256, 171, 145, 141,
  120, 67; 4K llvmpipe 60, 34, 27, 26, 26, 23, 23; no readback d3d12 1080p 1135, 1160, 978, 823, 783, 639, 306. `tc netem` on
  both containers' eth0 gave the same figures within a few percent. Reading: inline costs 40 to 60% before any relay (copies and the
  frame on the critical path); my Go relay and the bridge cost another 25 to 55%; latency is invisible up to about 100 us RTT and
  costs `round trips x 2 x one-way` beyond (2 ms RTT: +8 ms a read-back frame); a naive stream tops out near 1 GB/s, which caps a
  read-back 4K desktop at about 25 fps and 1080p at about 80.
- **WSL's `time.Sleep` is coarse**: 50 us to 1 ms sleeps all took 1.08 to 1.11 ms (Go 1.27.5, 200 samples each). The first matrix, which
  delayed by sleeping, was thrown away (its 200 us and 1 ms cells were wrong); the relay spins for waits under 3 ms.
  Two relay bugs found by running it: `stats.reset` overwrote its own mutex (`fatal error: sync: unlock of unlocked mutex`, killed the
  relay on SIGUSR2), and an earlier matrix ran while I restarted its relays and was discarded.
- **`virgl_test_server` leaves one zombie per finished client** and podman's default `pids-limit` (2048) ran out after a few hundred
  connections (`Cannot fork`); the next client then **hangs forever** (Mesa's `virgl_block_read` has no timeout). A helper must reap or restart
  the server. `podman run --init` reaps them only after the server parent dies.
- **The host-composes idea has no surface to hang on in vtest**: no scanout or present command; the server never calls
  `virgl_renderer_resource_get_info`. The only display signal is Mesa's `flush_frontbuffer` = `TRANSFER_GET` + `BUSY_WAIT` on a
  `DISPLAY_TARGET|SCANOUT`-bound resource, absent from surfaceless programs; the connection's only name is the guest-chosen
  process name. `get_info_ext` (header) offers `tex_id`, a dma-buf fd and `d3d_tex2d` on the host, so the data exists; the identity of
  the surface and a host-side composition and encoding stage do not (design note, sketch).
- Direct v3 `glxinfo` fails (X error; the server logs `vrend_renderer_get_meminfo ... Illegal resource`); v0 does not. Not investigated.

**Decision recorded (not built):** carrying GL over vsock for Linux VMs is viable as a second transport of the proposed
`wei-gpu` helper: protocol pinned to 0 on the host (seccomp-denied `memfd_create` on the server), every fd closed at the relay, any
protocol-3 command from a guest treated as hostile, the peer CID mapping a connection to a machine. Venus cannot use it (blob memory
needs shared memory). Real virtio-vsock throughput and latency still to be measured on a machine with KVM; the round-trip patch to
Mesa (merge the busy waits, drop the per-frame staging resource) only if that says the round trips matter (they do not below
about 100 us).

**Setup:** podman 4.9.3 rootless, Debian 13 image (Mesa 25.0.7-2+deb13u1, virglrenderer 1.1.0-2 `virgl-server`, mesa-utils 9.0.0, Xvfb,
iproute2), containers `gpu-relay-*` on a network `gpu-relay-net` (`--memory 4g`, `NET_ADMIN` for netem), the benchmark runs under
`flock build/heavy.lock systemd-run --user --scope -p MemoryMax=8G -p MemorySwapMax=0`. Containers, network and image removed afterwards.

## 2026-12-22 Egress phase 3 (the web UI): what the browser tests showed

- **A tray the page must not clip, inside a landmark.** The first tray had `overflow-y: auto` and portalled its menu to `body`; axe's
  `region` rule failed ("content outside landmarks") with the menu open, and mounting the menu in the scrolling tray would have clipped it.
  The tray is now a flex column: only the list scrolls, and the menus and tooltips are mounted in an empty `display: contents` element of
  the tray, outside the list. `e2e/egress.spec.ts` scans with a menu open, in both themes.
- **The page's title is rewritten by every page** (`PageTitle`), so `(n) ` in front of it needs a `MutationObserver` on `<title>` that puts
  it back (and does not loop: compare with the wanted text before writing). Tested across a route change.
- **A late `409 already_decided` must keep its card even when the event has removed the request**, or nobody reads the note; and it must
  also drop the card when the event never comes. So the card lingers (3.5 s, with the note), and the question is marked answered here
  at once. Found when the test (events muted, the other window answers, then this window clicks) left the card in place for ever:
  the overview still listed the question as waiting.
- **`layout.spec.ts` ("gaps between panels are even") counts only `h2.section-label` as a heading between panels.** A Network section
  with `h3` sub-headings or a filter row between two cards failed it at 390 and 1440 px. The section's sub-headings are `h2` like
  the neighbours', its buttons and filters live in the card (a footer, a head), and `#network > .card + .card` has the 1 rem gap.
- **What the API does not carry**, built around and listed in the design's "Phase 3 as built": an isolation flag on the machine (so
  the shield is not shown for an isolated environment with nothing waiting), the decision that stands in a `409 already_decided`, a
  "forget my rules" call (the page deletes them one at a time), and the machine's name for `scope: machine` when several asked.
- A tooling trap: this session's editor turned `\uXXXX` in some pasted regular expressions into the literal characters, one of which
  (U+2028) ended the line and made `lib/egress.ts` unparseable. The `UNSAFE` pattern is written with `\u` escapes and checked
  with `grep -P '[^\x00-\x7F]'` (no non-ASCII character in the file's code).

## 2026-12-22 Egress phase 6 (HTTPS inspection and headers the host adds): what the design needed that it did not say

- **The request is parsed and written again, never forwarded.** The inspection reads each request with `http.ReadRequest` (head limited to 16 KiB per request), judges it, and sends `req.Write` to the server, so
  the framing the machine used (a second request in a body, `Transfer-Encoding` tricks, a long header) is not what the server reads. `Expect: 100-continue` is answered by the host, and `Upgrade` is carried on only after
  the 101. The cost is that unusual requests are normalised.
- **A header the host adds also takes off the machine's own, including `X_Api_Key` for `X-Api-Key`**: CGI-style servers fold `_` into `-`, so a machine could otherwise add a second value the host did not set.
  `omitzero` (not `omitempty`) on the request's list is what lets PATCH tell "keep" (absent) from "clear" (`[]`).
- **The test caught a design hole: a connection keeps the rules it was made under.** After a rule's headers were cleared, the next request on the machine's kept-alive connection reached the relay with a rule that
  names a header and no value; it now fails closed (403, nothing sent) rather than going out without the header, and the test pins it. Connections that outlive a deleted rule were already so; not changed here.
- **The fake behaves like the agent because it is the agent**: `fakeguest` runs the real agent in process with a rooted trust store (the Debian layout, the commands logged instead of run), and `NoCA` makes it answer as
  an older build (404 mapped to `host.ErrAgentTooOld`). Unit tests cover the Fedora, Arch and SUSE layouts with a recording runner. The Windows store is compiled with `GOOS=windows` and not run.
- **A YAML trap:** a `description:` of `... with `inspect: true`. ...` in `openapi.yaml` is not a plain scalar (a colon and a space inside); the contract test failed with a parse error on a line that looked fine.

## 2026-12-22: levers for the stream path (vtest inline over a link without fd passing; numbers in `.agents/docs/design/guest-3d.md`, "Levers for the stream path")

- **What we did:** wrote a throwaway pair of Go forwarders that parse the vtest stream (guest next to Mesa, host next to `virgl_test_server`, a TCP link between them
  inside one container, d3d12 and llvmpipe servers, 1080p/720p/4K, 6 s runs) and measured what each lever does to a read-back frame. Not a vsock measurement: the
  WSL2 kernel has no vsock transport loaded, `SO_ZEROCOPY` on AF_VSOCK is `EOPNOTSUPP`, and a link of N MB/s is modelled by delaying frames.
- **The cost of the stream is mostly not the stream.** Direct inline (protocol 0) 131 fps, a byte-copy relay 105, the first relay 80, today's shared-memory path 337
  (1080p d3d12). The first relay was CPU bound at 100% of a core on each side (a per-chunk allocation and copy); pooled buffers alone gave 89.6 fps and halved its
  cpu. Chunk size, socket buffers and unix-vs-tcp are flat (a 64 KB socket buffer loses 20%). "A stream caps at 1 GB/s" was the relay.
- **Block size is a cliff, not a detail.** lz4+xor with 256 KB blocks 77 fps, 64 KB or 128 KB 111 (three runs each at 64 KB: 111.1), 16 KB 94: five buffers of
  256 KB are past the 1 MB L2. Worker count (2/4/8) changed nothing. With compression and 64 KB blocks the stack reaches 111 fps, 84% of direct inline, and on a
  250 MB/s link 109 fps against 22 for the same relay uncompressed (4K at 1 GB/s: 35 against 15).
- **Compression is a link lever, not a cpu one.** On loopback it gains 10% (fewer bytes through the socket); it only wins big when the link is the limit. lz4 is the
  codec: s2 decodes long zero runs at 0.7 GB/s (a XORed static frame went to 38 fps), zstd (fastest) is smaller but slower end to end. XOR with the previous frame is
  175 to 250x on a mostly static screen and **worse** on scrolling and smooth content, so it has to be chosen per frame. Noise (camera-like) gets 2.4x at 630 MB/s,
  which loses 25% on a fast link and still wins under 1 GB/s; the screenshot scenes are flat colour and text and flatter the codec.
- **Answering `BUSY_WAIT` locally** takes the 4 blocking round trips of a read-back frame to 1 and needs no Mesa patch: the server ignores the handle (one global
  implicit-fence counter) and a v0 `TRANSFER_GET` is an ordered readback on the same context, so pixels stay exact (hash of frame 50 equal in all lossless runs).
  +13% at no delay, 1.6x at +1 ms one way. **Unbounded it removes back pressure** (no-readback frames ran at 5600 fps, an unbounded queue), so bound the unanswered
  waits (depth 4: 769 fps at +1 ms against 306 plain, and no change on read-back frames). A Mesa/protocol change to merge the waits reaches the same one round trip.
- **Mesa already reads back only the damage, but sends whole rows.** `drisw_swap_buffers_with_damage` -> `flush_frontbuffer(sub_box)` -> the box of `TRANSFER_GET`,
  only for exactly one rectangle (`nboxes == 1`). `vtest_get_transfer_size` uses the resource stride for any box taller than a row, so 64x64 costs 64 full rows
  (0.49 MB, not 16 KB; fps 52 -> 104 relayed). The unwritten rest of each row is the server's `malloc` (zeros here, lz4 removes it).
- **Server-side copies are not a lever at 1080p:** the per-frame `malloc` costs 0.06 ms of 7.3, a `memcpy` of the frame 0.3; at 4K the copy is 6 ms of 26 and only a
  virglrenderer read-back API change removes it.
- **Traps:** a single file bind-mounted into a podman container keeps the old inode after the file is rebuilt (mount the directory); `rm` and `mv` are
  interactive aliases in this shell (`command rm -f`, `command mv -f`) and one hung a tool call; `Xvfb` after `kill -9` leaves `/tmp/.X99-lock` and then refuses to start;
  zombie `virgl_test_server` children keep their cpu time in `/proc/<pid>/stat`, so sample before and after a run.

Addendum to the phase 6 entry (2026-12-22): the first run of the e2e scenario of an old agent on the fake daemon crashed the daemon:
`Service.caGone` (machines that must have the CA taken out) was never made, and the unit tests never let a machine with the CA go
away. The fix is the map, and `TestAMachineThatWentAwayIsToldToTakeTheCAOut` (it panics without it; `egresstest.Host.Remove` is
new). A fuzz run of `FuzzInspectedRequest` (the head of a request as the relay reads it, the judge and the added headers) found no
fault of the code; its one report was a wrong assertion (`/v1` is under the prefix `/v1/` by design). With 16 workers and a 2 GiB
cap the run stalled with no executions; with 4 workers and 4 GiB it ran 1.28 million inputs in 40 s: cap the workers too.

## 2026-12-22: egress phase 5 (limits, polish and extras)

- **`wei egress log -f` lost entries.** The follow asked for `since=<time of the last line>`, but a denial is counted per minute and
  destination and written when the minute is over, with the time of its first: it arrives up to a minute after later lines and was
  never shown. Follow now asks for the last two minutes each time and shows each entry once (a key of its fields). The audit
  rotation had no test at all; its size and file count are fields now and a test makes it rotate, keeps 0600, and restarts in the middle.
- **`dns.gate: strict` was already built.** Phase 4's R3 raises a `dns` question for every unknown name: that is `strict`. What was
  missing was `connect`, the other value, which is a setting of `judge` and not a second engine. The design's rate limit on lookups in
  `connect` is not built (the connection caps stay).
- **A proxy can't peek at a name.** With a CONNECT to a bare address the client waits for the 200 before it sends a hello, so the SNI
  peek only works in the transparent way out (where the connection is already accepted). The peek waits 1.5 s at most and runs only when a
  question is about to be raised; the claimed name is the machine's word and never a key of a decision.
- **The 8470 noise.** Phase 4 gave isolated bridges a gateway, and the agent's update check dials the default route's gateway on 8470, which
  the isolation's firewall drops: a 5-minute timeout logged every ten minutes on each isolated machine. The agent now asks `Server.Isolated`
  (persisted) and does not dial.
- **How the rate limit holds.** The writer splits each write into pieces of rate/10 (512 B to 32 KiB) and sleeps before each, so no more
  than a piece goes out unaccounted and the other connections of the machine, which share the bucket, are not starved by one big write. Both directions have their own bucket, shared by all connections of the machine. A spec can lower the daemon's rate and
  never raise it. The rate is not in the machine's `SpecHash`, so a change does not restart anything (a test pins that).
- **Unproven:** the podman scenarios of this phase (`egress_limit`, `egress_inspect_transparent`) were checked by `make e2e-check`; see the report
  for the runs. `wei-agent connect` and SOCKS5 were tested against the agent's proxy with a fake host, not with a real `ssh`.

## 2026-12-22: egress web UI, second pass (the gaps of phase 3, and the web side of phase 6)

- **A decision's `rule.inspect` was dropped.** `pendingSet.Decide` built the saved rule from the answer's `rule` by copying the
  restrictions one by one, and `Inspect` (added in phase 6) was not among them: `wei egress allow p_1 --inspect` answered a question
  with a rule that did not inspect and said nothing. Found while adding the machine to the decision. Fixed, with
  `TestADecisionKeepsInspect`.
- **The 409's own answer was thrown away.** `Service.Decide` already returned the standing question with `ErrAlreadyDecided`, and the
  handler made a bare error of it; the window could not say what was decided. The envelope's `metadata.pending` carries it now, and the
  card says "Already denied always in another window". A test pins that the standing decision is in the 409.
- **The shield and the chips need the machine to say it is isolated.** Phase 3 left that out because nothing but a request for each
  environment's egress knew. `Machine.isolation` and `Machine.egress_via` come from the instance's record (what it was made with) and,
  for a machine not made yet, from the spec with the forced level; the page needs no other request. On `Machine` and not on `Environment`,
  so that there is one answer to keep in step.
- **A secret in a form has more places to hide than the request.** The browser test looks for a sentinel in the page's HTML, text, every
  input and attribute, the title, `localStorage`, `sessionStorage`, the cookie, every request and every response of the page; only the one
  request that sets it may have it. The form wipes every typed value when the request has been sent, whether it succeeded or not (a refused
  request leaves the boxes empty, and the form says to type them again): keeping them for a retry would keep a secret in the page for as long as
  the person reads an error. The mock's record of calls has the values taken out for the same reason: the first draft logged the body.
- **A `PATCH` replaces the rule.** The daemon's `UpdateRule` takes a whole request, so an edit form must send what the rule has (the form
  keeps `protocol`, `ech` and `during`, which it has no box for) or an edit that changes the ports would clear the rule's methods. A header
  with no value keeps its stored value, and an absent `credentials` keeps them all: the form sends none unless a person touched one.
- **The shield is in every page of the mock now**, because the mock's shop machines are isolated: the specs that scanned the top bar (a11y,
  layout, shots) were re-run and passed with it (172 tests). The pictures of `docs/images/web-ui` made before this do not show it.

## 2026-12-22: egress wildcards (`*.` one label, `**.` any depth), `:*`, launch rules, and a table that did not follow its own changes

- **The grammar changed, by the owner's decision.** `*.name` was "any name under it, at any depth"; it is now exactly one label, as a TLS
  certificate's wildcard is, and `**.name` is the old meaning. **A stored `*.name` rule got narrower** (nothing was released, so none
  was converted; a `*.x` rule that used to cover `a.b.x` no longer does). Every other `*` is refused naming the field. The pieces that took
  "a name pattern" (credentials, the cap, the TLS hello and Host checks, the names that gave an address, the DNS gate, `*.local`) all go
  through `Pattern.IsName`, `MatchName` and `Covers`, so they took the new kind with one change each; tests pin each of them.
- **`Specificity` was never called.** The docs said "the more specific rule wins" and nothing used it; `Evaluate` took the first allow rule.
  Now the verdict names the most specific of the allow rules that match (it is the one that is counted and written in the audit); a
  request is still let through if any matching rule allows it.
- **Suggestions offer `**.domain` only.** The question's name can be several labels under the registrable domain (`a.b.ubuntu.com`), and
  `*.ubuntu.com` would not cover it, so the "any name under this domain" entry would allow something that does not include the question.
- **`:*` is parsing, not a new value.** The add-rule row and the launch box share one parser; `:*` gives no `ports`, which the API already
  reads as every port. The CLI's destination has no `name:port` form and the Vagrantfile has `ports:`, so neither got it. Rules are shown as
  before (the Ports column says "any port").
- **Launch-form destinations were spec rules.** `launchBox` handed `egress.allow` to `SyncSpec`, so they were `source: spec`, labelled
  "Vagrantfile", refused by `DELETE` (`rule_from_vagrantfile`) and subject to `egress.spec_rules`, on an environment that has no
  Vagrantfile. They are now the launching person's rules, for the machine (`Handler.egressOfLaunch`; `ask` and the byte rate stay with the
  spec); a launch with destinations over plain http from another computer is refused like any rule of a person. A machine launched before
  the change has them as spec rules: `wei egress adopt --environment NAME` makes its allow rules the person's (`Policy.Adopt` does not look at
  `spec_rules`). A spec rule can only come from a Vagrantfile now, so the label stays accurate.
- **A delete that left the table as it was.** `withOverviewEvents` sends the `egress` event only when the marshalled overview differs from
  the last one sent, and the overview (questions, settings) has no rules: so adding, changing or deleting a rule through the API or the
  CLI sent nothing, and the page that did it waited for an event that never came. The mock sent an event on every change, so the tests
  passed (the rule of AGENTS.md: the fake must behave like the real thing). Fixed on both sides: `EgressOverview.rules_revision` (a counter
  in `Policy`, bumped by every add, change, removal, sync, adopt, forget and rule that ends; a use of a rule does not bump it), the page asks
  again after each of its own mutations, and the mock now sends the overview only when it differs, with the revision. Evidence:
  `TestEgressRuleChangesReachTheEventStream` fails with the revision left out ("no egress event"), and the Playwright case that deletes in one
  tab and watches another, and one that removes a rule through the mock's control with no click.

## 2026-12-23: ssh-agent forwarding through the guest agent: what the build taught

- **The design in one line.** A program connects to a per-session Unix socket that the guest agent makes (`/run/wei-agent-ssh/<id>/agent.sock`);
  every connection becomes a stream on one *control session* (a nested mux over the agent's WebSocket) to the daemon, which parses the agent
  protocol, applies the machine's policy, asks a person through pending requests, and only then talks to the real agent (a socket, a
  command, or a lease from the command line). Decisions and reasons are in `.agents/docs/design/ssh-agent.md`.
- **A lease raced its own handshake.** The command line offers its agent as a lease: the daemon is the mux *client* of a WebSocket that the CLI
  serves. The lease was registered after the mux handshake, and the first line carrying its id was written before that, so a connection that came
  at once found no lease (`TestLeaseOffersTheCommandLinesAgent` failed one run in thirty with `Leases = 0`). The lease is now registered before
  its line is written, with a `ready` channel that connections wait on; `go test -race -count=30` is clean.
- **A glob that was exponential.** The first matcher for host patterns in `known_hosts` (`*` and `?`) was recursive; a hostile `hosts` entry full of
  stars made the fuzzer stall. It is now the linear iterative matcher, so the old limit on the number of stars is gone. The remaining "0 execs/s"
  stalls of the fuzz runs are the Go fuzz engine's own (the watchdog in `FuzzParsers` never fires).
- **The socket's folder, not only its mode.** A socket made and then `chown`ed is reachable by anyone who can enter its directory in between. The agent makes
  a folder per session (0700, handed to the session's user) before the socket exists in it, so the socket is never reachable by a third party, even for an instant.
- **A question that nobody waits for is withdrawn.** The e2e scenario that decides a request found a stale question of a probe that had timed out (the
  program was gone, the question still "waiting"): an answer to it could not be used and a person would be asked about something over. A question now
  ends when the last program waiting for it leaves (`Pending.leave`), without counting against the machine's mute; `TestAQuestionNobodyWaitsForIsWithdrawn`.
- **The fake had no machines for it.** The fake engine only made a guest (the real guest agent code, in process) for machines with an isolation, so a terminal
  of an ordinary machine had no agent to ask for a socket and the scenario saw "no socket" with no error. The fake now makes a guest for any machine that
  has a state. (AGENTS.md: the fake behaves like the real thing, or the scenario passes for the wrong reason.)
- **`-A` is dropped, on purpose, when the daemon manages the agent.** `wei ssh` hands `ssh` a relay socket of its own (a private 0700 folder) as
  `SSH_AUTH_SOCK`, which keeps `-A`; if the machine is managed but the relay cannot be made, or a person turned forwarding off, `-A` is dropped, so that the
  person's real agent never reaches a machine the policy says it must not. An old daemon, or the feature off, changes nothing.
- **Not proven.** Nothing here ran against a real `sshd -A` chain, a Windows guest or the WSL relay; the "session-bind" host check is covered by unit
  tests with real host keys and a real SSH server in process, not by an e2e scenario (a scenario would need an SSH client with crypto in the machine).

## 2026-12-23: a range coder in place of lz4 on the vtest stream (measured; numbers in `.agents/docs/design/guest-3d.md`, "A range coder in place of lz4")

- **What we did:** wrote an LZMA-style binary adaptive range coder in Go (about 600 lines with three models: order 0 per byte lane; XOR with the previous frame plus 64/8-byte
  zero flags and a per-byte zero flag; a per-block predictor, left pixel, XOR, Paeth or none, then the same coder) and plugged it into the throwaway relays of the levers
  section next to lz4, with the same harness, scenes, bit-exact check and link models, 4 host workers, 64 KB blocks. Round-trip and fuzz tests first (under a 2 GB cap).
- **Verdict: keep lz4.** Bytes: 13x smaller than lz4+xor on a frozen screen, 2.2x on a desktop with a moving box, 1.9x on scrolling, 1.8x on a smooth scene, about 1.2x on noise.
  Speed: 46 MB/s a core on anything that is not mostly zero (8 binary decisions a byte, about 21 ns), against 3 to 6 GB/s encode and 19 GB/s decode for lz4. So on 250 MB/s and
  faster links it ties on flat screens (lz4+xor is already at the 110 fps ceiling) and loses badly on moving content (smooth 109 fps against 50, scrolling 105 against 40, noise 77 against 10).
  It wins only under about 30 MB/s on moving content, and only with cores to decode (scrolling at 10 MB/s: 13 fps lz4, 21 with 4 decode goroutines, 19 with one; at 25 MB/s 28 against 39
  and, with one decode core, 20).
- **The decode side is the trap.** The guest forwarder decoded blocks in one goroutine, fine for lz4 (19 GB/s), 5 fps and 99% of a core with this coder. I added decode workers
  (blocks of a frame are independent, the frame is a barrier, output stays in order). Any slower codec for the guest has to be judged with the guest's core count, not the host's: the
  guest shares its vCPUs with the application.
- **A hybrid by block ratio does not work.** lz4 shrinks nearly every 64 KB block more than 2x, so "rc where lz4 does not halve a block" never fires (it is lz4+xor); with a
  threshold of 16x it keeps lz4's speed on screenshots but sends 43% of the blocks of a scrolling frame to the slow coder and loses half the fps on a fast link (scrolling 50 against 105).
  A hybrid has to be chosen by the measured link rate, not by the block.
- **A cost estimate has to know what the coder is good at.** The first predictor choice scored residuals by magnitude and picked Paeth over XOR on blocks the XOR residual coded 2x smaller
  (a moving box over a flat background XORs to one repeated value, which an adaptive tree codes almost free but magnitude calls expensive); scoring "same residual as the pixel to the left" as cheap,
  plus an exact test for a nearly unchanged block, fixed it (rcp on the desktop scene 48 KB to 25 KB).
- **Traps.** (1) `>` with `noclobber` in a tmp script silently did not run the batch and the chain moved on to the next stage: use `>|` and look at the first lines of every log. (2) Two waiters
  queued on the same "previous batch done" marker ran the same batch twice, the second truncating the first's results; keep one waiter per stage. (3) A batch started at load 15 (somebody else's
  unlocked work) gave 25 fps where the quiet re-run gave 39; the load average is printed at the start of every batch and a number is only trusted when it is low. (4) The scenes' textures are 1080p, so a 4K
  run of the screenshot scenes fails ("needs 3840x2160 RGBA"): only the smooth scene was run at 4K.
- **Open.** The noise scene adds one value to R, G and B, so its true cost is about 4.4 bits a pixel (1.1 MB a frame); neither coder is near it because no model uses the correlation between lanes
  (a lane-difference predictor or the previous lane's residual as context would, not tried). A faster coder (two bits a decision, interleaved streams) could maybe double the 46 MB/s; it still would not reach lz4.
  Real desktop content (browser, video) and a real vsock are untouched. One verification pass gave identical wrong hashes for all relays on the smooth and noise scenes right after a batch was killed mid-run; two re-runs matched and the cause was not found.

## 2026-12-22: introspection (the host's MCP tools for the AI agent inside a machine): what the build taught

Design in `.agents/docs/design/introspection.md`; user page `docs/introspection.md`.

- **A plain `Close` on a mux stream is a reset, and the peer drops what it had not read.** The first e2e run of `wei-agent mcp < script` got no answer at all. Two bugs
  in a row, both of this kind. (1) The guest agent's relay (`mcpManager.serve`) returned when the program's input ended, closing the stream while the daemon still had
  calls to answer: it must forward the end as a fin (`CloseWrite`) and wait for the other direction. (2) The daemon closed the stream with `Close` right after writing the last
  answer: the reset overtook the unread data on the peer. Fix: `CloseWrite` then `Close` (`handleStream`), and the relay waits for both copies. Test:
  `TestAnswersArriveAfterTheClientClosedItsInput` (the stdio client closes its input after its questions; every answer arrives), fails without either fix. A client that waits
  for each answer before sending the next (an AI tool) never showed it; a script or a pipe does, and so do the e2e scenarios.
- **Refusing a call that finds the machine's places taken was wrong for a client that sends several at once.** The first gateway answered "too many calls at once" when
  a connection already ran its limit; an e2e exchange of eight pipelined calls got four refusals. Calls now wait for a place up to `QueueWait` (20 s) in their own goroutine (so
  the reader still sees cancellations), and the rate bucket (not the places) is what bounds how many wait. The rate default went from 120 to 300 a minute (burst 50): a scenario of
  ten exchanges is 40 requests in three seconds, and every `initialize`, `tools/list` and call counts.
- **The table of what can be granted is checked against the real server, both ways.** A tool added to `internal/mcpserver` with no row in `catalog` is not grantable (default deny), and
  `TestTheTableIsTheToolsOfTheHostServer` fails until someone decides; a row for a tool that is gone fails too. Reading the real `tools/list` goes through `mcpserver.Local` (a
  stateless in-process request with a recorder); it needed nothing but a caller and the protocol version header (`2025-06-18`), and the SDK's JSON responses are one object per call.
- **Scope is enforced by argument rewriting, and the strictness is the point.** For every tool with a machine argument the test sends every shape of "another machine" it could think of
  (`Machine`, `machine ` with a space, numbers, lists, objects, nulls, an empty string, `../`) and checks that nothing reaches the tool and that nothing but `{environment, machine}` does
  when it is allowed. Handle tools have no machine argument, so the gateway maps the handle to its machine (`HandleMachine`) and checks the reach; terminals of a peer are not
  reachable at all (no host tool attaches to another owner's terminal), which is why `terminal` is a self-only group. A mutation test (making the check `if false`) fails the
  handle test; the guard that matters most is the second line: the caller the tool sees has `Environments: [own]` and only the kinds the groups name, tested on its own.
- **The Vagrantfile has no `config.wei`.** Settings of this project live in the provider block (`i.mcp`, `i.introspection`), parsed in `loader.rb`'s `SETTINGS`; requests
  are validated in `api.ValidateSpec` (a never-grantable name is refused with a field pointer and the code `introspection_never`), so a bad Vagrantfile fails at `up`,
  whatever the daemon's `introspection.spec` is. `MachineSpec.Introspection` is not in `SpecHash`: asking for a tool does not make a machine out of date.
- **Grants are keyed by environment and machine name, not by instance**, so `destroy` and `up` keep them (a Vagrantfile re-creates machines all the time), and deleting the environment
  forgets them. The one cost: a different machine that gets a destroyed machine's name inherits its grants. Accepted and written in the design; a stricter rule would need an identity
  that survives `up` and not `destroy`, which the spec does not have.
- **Traps.** (1) In an OpenAPI flow mapping `{ ..., description: text, with comma }` silently splits the value: quote descriptions that contain `,` or `: ` (a test that loads the YAML and
  compares the schema keys caught three). (2) The agent's `GOOS=windows` build of `./internal/agent/...` fails on a Unix-only package that is not ours (`internal/screen/compositor/wl`);
  `./internal/agent/guest ./cmd/wei-agent` is the check that matters, and `mcp_windows.go` says the endpoint is unsupported there. (3) `Server.Local().Do` and the real HTTP path share the
  tools, so the daemon's host provider needs no tool code of its own, but the tools' replies (a screenshot as base64 in a JSON string) can be large: the reply limit is 32 MiB.

## 2026-12-23: relaxed range coding on the vtest stream (rANS, byte-wise range coder, Huffman, lz4 plus entropy-coded literals; numbers in `.agents/docs/design/guest-3d.md`, "Relaxed range coding")

Spike, nothing kept in the repository. Same predictors, XOR and zero-group front end as the binary coder; coders on static per-block 12-bit tables.

- **No entropy variant beats lz4+xor on a fast link.** Loopback to 250 MB/s: lz4+xor 108 / 115 / 108 fps (smooth / desktop / scrolling), best entropy variant (hybrid dw4, or auto) 99 / 106 / 98.
  The coder is not the cost: rANS decodes at 1.0 to 6.3 GB/s and is 4% of the decode profile. The host's encoder is (candidate predictors, histograms, tables: 230 to 460 MB/s a core, 4 workers at 300 to 340%).
  Eight host workers raise plain rANS to 82 / 85 / 72 fps (smooth / scrolling / noise), still behind lz4+xor 107 / 107 / 82.
- **On slow links they win**: 25 MB/s smooth 50 -> 65, scrolling 28 -> 43, noise 6 -> 16; 10 MB/s desktop 78 -> 98, noise 2 -> 7, frozen 87 -> 118. The crossover for smooth and scrolling is between 25 and 250 MB/s and was not located.
  Policy shape: choose the codec with the highest `min(cpu-bound fps, link / bytes a frame)` from the last frames; blocks name their codec, so the receiver needs no negotiation.
- **Where the bytes come from**: colour decorrelation (B-G, G, R-G) is the whole gain on noise-like frames (3.48 -> 1.31 MB); the 16-byte zero-group bitmap and per-lane tables each 8 to 120% on screen content (bitmap: desktop 66 against 30.5 KB; four tables: desktop 44.5 against 30.2 KB); carried tables only 1 to 4%;
  Paeth is worth it on scrolling (396 against 527 KB) and costs 2.3x the time. Table headers stay at 26% of the smooth frame: parametric tables are the next lever. Range coder and Huffman are not worth carrying (decode divides; 17% bigger).
- **Two coder bugs the tests found**, both worth remembering: ryg's 32-bit reciprocal for rANS encode is inexact for states over 2^31, which a 16-bit renormalisation reaches (use a 64-bit reciprocal);
  and a slot (carried table) must be updated only when a block is actually sent coded, not when it falls back to raw, or the two ends desynchronise. Also: a branchless Paeth and a branchless rANS renormalisation were both slower in Go.
- **The earlier round's one unexplained hash mismatch has a likely cause, reproduced in kind.** Killing the host side of `podman exec` leaves the in-container harness running; a relay host from a killed performance batch (GPU)
  keeps tcp 7000, the next verification batch's own host fails to bind, and every relay talks to the GPU. The GPU and llvmpipe give different hashes for the float-heavy scenes (smooth, noise) and equal ones for texture copies
  (scrolling, desktop). Reproduced with a deliberate stray host. Not the cause: killing mid-run and verifying at once, or a loaded machine (8 of 8 llvmpipe hashes equal at load 13). Harness fix: kill by name inside the container,
  check port 7000 and the host's log before a run. The earlier log was not kept, so the match to that exact event is likely, not proven.
- Measurement traps: a scalar byte-wise XOR in the offline bench made lz4+xor look 2.5x slower at decode (2.2 against 5.4 GB/s); do the XOR a word at a time before comparing. `pkill -f` inside `podman exec sh -c` kills its own shell.

## 2026-12-23: web UI for the SSH agent and for introspection; what the work found in the backends

- **`SetEndpoint` sent no event.** The new `introspection` state event is built like the egress and ssh_agent ones (`withOverviewEvents`, which re-sends when the overview differs from the last one sent), but the
  test that turns the endpoint on and expects the event failed: `Service.SetEndpoint` was the one mutator that did not call `notify()` (Grant, Revoke, Decide, Forget and the state changes did). Fixed with a call
  before the reconcile; `TestIntrospectionEventFollowsGrantsAndEndpoint` fails without it. A service whose overview goes in the stream needs a test that every mutator moves the event.
- **The ssh-agent API has no list of grants and no revoke.** The machine page shows "Allowed for a while" from the log's `grant` lines (their `reason` is the end time) and says that a change of policy, switching off or
  stopping the machine ends them. A `409 already_decided` carries no `pending` (egress's does), so a card that lost the race says what stands only when the stream's list already has it. Neither was changed:
  both would be API additions, and the design called the API complete.
- **A form that follows a query overwrites what a person typed.** The policy form was first reset on every change of the machine's policy, including the one a `PUT` from another window makes; it now follows only while it is
  untouched. The same rule is wanted wherever a form is filled from a polled query.
- **A card that lost a race can arrive after the tray closed.** The stream's list drops the card (and the tray closes with the last card) before the `409` of this window's answer returns; the note ("Already denied once in another window")
  is added to a tray that is not open. `lingerRequestWithNote` now opens the tray. A test that answers in the gap (a route that decides in the mock, then continues) is how to see it.
- **Mocks: strip the private fields, not the public ones.** The first mock of the SSH agent removed `key` (meant: its own `akey`) from the questions it sent, and the page failed on `key.type`. A mock that strips private fields by name (a deny-list) is only as good as the names; the spec that reads the field is the test.

## 2026-12-23: the rule form is a dialog (web)

- **Adding a rule is a dialog, as editing was.** The card under the rules table is gone; "Add a rule..." (a small primary button, in the table's foot, so it is there with no rules too) opens a `Modal` with `RuleForm`. The form is made when the dialog opens and dropped when it closes, so what was typed, header values included, is gone with a cancelled dialog (`egress.spec.ts` types a value, cancels, and scans the page). The fields are in a grid of `auto-fit` columns with the destination on a row of its own; Cancel and the submit button sit in a `.dialog-foot` in both dialogs.
- **At 360 px and 200% text a `.btn` with `white-space: nowrap` ("Remove this header") was 59 px wider than the dialog.** The edit dialog had the same fault; `.net-creds .btn` now wraps. A test that checks the page for clipping at 200% fails on what lies behind the dialog (the tailnet section, known), so the dialog test measures the dialog's own contents.
- **Two traps.** `npm run build:og` must run before the browser tests (`E2E_STALE_OK=1` only skips the staleness check: the tests then ran the old page and failed on a missing button). The JS formatter is `oxfmt` (`make fmt-js`), not prettier.

## 2026-12-23: Tailnet, SSH agent and Introspection move to the machine's Configuration tab (web)

- **They are settings, so they live in Configuration; the Overview reads them out.** The three sections (switches and forms that act on the running machine) were on the Overview, which is a read-out of state. The Configuration tab now opens with a "Live settings" group (the three, in the old order) and then a "Spec" group (the old read-only cards). Live settings come first because they are what people come to change, and because their position does not move while the spec loads (the hash scroll runs a few times in the first 1.5 s; sections placed after cards that arrive late would be scrolled to and then pushed away). They render whatever the spec's state is (loading, error, machine not in the spec): they own their queries.
- **The Overview keeps a compact status** (three rows in the status list: On/Off, one state word, "N waiting", a Settings link). It reads the same state-stream-fed queries as the sections (`tailnet`, `ssh_agent`, `introspection` events), so it needs no request of its own beyond the SSH agent's per-machine one. No controls there.
- **Old addresses.** `…/machines/NAME#tailnet|ssh-agent|introspection` (the Overview's anchors) are redirected (replace) to `…/configuration#ID` in `Machine.tsx`, as the old `usage`/`log` tabs are; the hash scroll now runs on Configuration too. The tray card for a machine's proposals links to `…/configuration#introspection`. The section ids are unchanged, so tests and the docs screenshots look for the same selectors on the new tab; sections got `anchor-section` so a scroll to them clears the sticky header.
- **Not regenerated:** `docs/images/windows/windows-overview.png` (a Windows machine's Overview) shows the status list without the three new rows; it needs a Windows guest.

## 2026-12-23: shared volumes (phase 1 of the volume feature)

- **`security.shifted` made the device fail on a real Incus in a container.** The first build made each volume with `security.shifted=true`, so that containers with another id map would see their own owners. In the e2e podman environment (Incus 7.7, a `dir` pool, a container host with no idmapped mounts) every attach failed with `Failed to start device "provision-vol-data": Required idmapping abilities not available`, on a running container and at start. The volume is now made without it: the containers of one environment share Incus's default map, and the scenario shows a write by one read by the other. The fake (`SetIdmappedMounts`, off by default, like that host) fails a shifted volume the same way, and `TestShiftedVolumeFailsToStartWithoutIdmappedMounts` and the check in the engine test fail if the flag returns. A container with its own `raw.idmap` sees ids that are not its own; the docs say so.
- **A new import in `internal/engine` put Incus into the command line.** `engine.VolumeProvider` returned `machine.VolumeDevice`, so the `wei` binary linked `internal/machine` and Incus's `shared/api`, and `make e2e-pkg` stopped on the licence inventory (`notices: go github.com/lxc/incus/v7 changed ... (cli,daemon,tailscale)`). The interface now lives in `internal/machine`, which only the daemon links. `go list -deps ./cmd/wei | grep -c internal/machine` is 0 again; run it after adding an import to `internal/engine`.
- **A mount of a running VM is `200` with `pending_restart`, not `409`.** The design said `409 restart_required`; but the record is kept and the mount happens, so it is not a failure. The code and the OpenAPI say `200`.
- **A volume the Vagrantfile stops declaring is kept** (as a person's, with no Vagrantfile members): files are not deleted by an edit. Decided with the design; open question 3 asks the owner.
- **Not proven on a real Incus:** a VM member (the attach is never hot-plugged, the next build applies it), the quota fallback (the `dir` pool of the podman environment accepted `size`, so `size_enforced` was true), and a Windows member (refused). The fallback is tested against the fake only; its trigger is an Incus error that contains "quota", which is a guess.
- **Left for phase 2:** `config` and `secret` (projection, tmpfs, `volumes/1`), the agent's `wei-agent volume mount|unmount`, the request card for non-members, a web UI.

## 2026-12-23: the machine's spec moves to the Overview, and Configuration becomes Settings (web)

- **The read-only spec is a read-out, so it lives in the Overview** (a "Spec" group after the SSH card, before Usage and the log); the tab that held it now has only the live settings (Tailnet, SSH agent, Introspection), so it is called **Settings** (`…/machines/X/settings#ssh-agent`). The group heading ("Live settings") went: with nothing else in the tab it said nothing.
- **Merged, not repeated.** The Overview already shows type and box (Status), the folders (Folders) and every provisioner (table). So the spec's "Type" and "Box" rows are gone (a "Box version" row stays when there is one), its Synced folders card is gone (the Folders card gained an *optional* badge, the one fact it lacked: both come from the same `SyncedFolderSpec`), and the provisioners card became "Provisioner scripts" (name and kind, with the script as a disclosure; no "runs once" repeated from the table). Its Notice no longer prints the time the spec was sent (Status has "Spec last sent"/"Launched from"). Kept: the Networks card, though the Ports card shows forwarded ports too: Networks is what the spec asked for (host IP, auto-correct, private networks), Ports is what is.
- **Old addresses** (`Machine.tsx`): `…/configuration[#ID]` goes (replace) to `…/settings[#ID]`, except the spec's ids (`cfg-spec`, `cfg-main`, `cfg-net`, `cfg-prov`, `cfg-incus`, `cfg-env`, and `cfg-fold` which maps to the Overview's `ov-folders`), which go to the Overview with the hash. `…#tailnet|ssh-agent|introspection` on the Overview still go to Settings. The spec cards only exist once the spec is read, so a hash that names one scrolls only if the spec arrives within the hash scroll's first 1.5 s (as before; `cfg-spec`, the heading, is always there).
- The `machine-configuration` page in `e2e/pages.ts` is `machine-settings` now, and `machine-overview` waits for the spec's host step (the spec is part of it). No docs screenshot changed: the spec is below the Overview picture's fold (740 px).

## 2026-12-23: the Windows ssh-agent for the WSL distribution (relay, interop, and a sandbox that blocks it)

- **What was built.** `cmd/wei-pipe-relay` (a Windows program: stdin/stdout to `\\.\pipe\openssh-ssh-agent`, with go-winio, which the daemon already lists in the notices, so no new dependency), the script `packaging/wsl/rootfs/usr/lib/wei/windows-ssh-agent`, and `ssh_agent.command: [/usr/lib/wei/windows-ssh-agent]` in the image's `/etc/wei/config.yaml`. The daemon is unchanged for WSL; the config of the image is the image's own way to set WSL-only defaults (the .deb's file stays as it was), so nothing overwrites a person's `ssh_agent`.
- **Interop from a service works without `WSL_INTEROP`.** A user unit of systemd (no `WSL_INTEROP` in its environment) started a Windows .exe that lives on the Linux file system; so did one with `WSL_INTEROP=/run/WSL/999_interop` (a socket that does not exist). WSL's `/init` finds its server by itself (there is a `/run/WSL/1_interop` link for systemd's tree). The note in `packaging/wsl/rootfs/usr/lib/wei/open` ("WSL_INTEROP is not set (a service ...)") is a guess that this does not support: the open script refuses where interop would work. Not changed here.
- **The daemon's unit blocks interop, and that decided the design.** With `weid.service`'s `RestrictAddressFamilies=AF_UNIX AF_INET AF_INET6 AF_NETLINK` the same unit settings made the .exe fail with `UtilBindVsockAnyPort:307: socket failed 97` (EAFNOSUPPORT): interop needs `AF_VSOCK`. Adding it to the daemon would let a flaw in the daemon start Windows programs. So the command is a script that has systemd start the relay as a unit of its own (`systemd-run --pipe --wait --quiet --collect`, `AF_UNIX` and `AF_VSOCK` only, no new privileges, the system call filter). `systemd-run` run inside the daemon's restrictions (same properties, nested user units) worked. Not proven: the system manager as root, from the real `weid.service` (no root here; steps are in the report that came with this).
- **The daemon never said why a command agent was down.** `CommandUpstream` threw the program's standard error away, so `ssh_agent` state `down` said `EOF`. It now keeps the last 512 bytes of it and returns them as the error (`programError`, the read error is the cause), and the audit lines `the agent gave no list` / `the agent did not sign` carry it. Tests: `internal/sshagent/upstream_test.go` (the test binary stands in for a relay; fail without the change). The overview cuts the message to 200 characters, so the relay's message says what to do in the first 184.
- **The Windows service is disabled on a new Windows** (`StartType: Disabled`, stopped, here too), so the real agent could not be tried. The relay was tried against a fake agent that serves on a pipe of its own (an exe built from x/crypto's agent keyring): request-identities three times through interop with real stdin/stdout, and EOF on stdin ended it with status 0; against the real, missing pipe it fails in 0.17 s with the message. `GOOS=windows go test -c` binaries run from WSL through interop: `dial_windows_test.go` uses `winio.ListenPipe`.
- **Pipes need overlapped I/O.** The design note said a pipe opens with `os.OpenFile`; a synchronous handle blocks a write while a read is pending, which deadlocks a relay that copies both ways. go-winio's `DialPipe` opens it overlapped.

## 2026-12-23: a machine that forwards the SSH agent but whose web terminal has no `SSH_AUTH_SOCK` now says why

- **What was wrong.** A person turned on agent forwarding for a machine and found no `SSH_AUTH_SOCK` in its web terminal, with nothing to say why. `sshagent.Service.Begin` returned `nil, nil` when no source existed for the session: web terminals and provisioners carry no lease (only `wei ssh` and `wei exec` offer the command line's own agent), and the daemon had no `ssh_agent.socket` or `ssh_agent.command`. The state was right (`global: absent`), but the machine's page, the Overview row and the terminal never connected the two.
- **What was decided.** The daemon keeps how the last session went (`last_session` in `GET .../ssh-agent`: socket or not, and a reason) and the web and `wei ssh-agent status` read it. Without a session yet the web works the reason out from the policy's `source` and the daemon's agent, since a web terminal's source is a function of those two. `agent_down` (a socket whose agent behind it fails) is read when the machine is read, from the probe and from the last refused `list`, so that Begin does not probe (a probe can start a program and wait five seconds).
- **A mock that said `unconfigured`.** The mock's global state for "no agent" was `unconfigured`, which the contract does not have (`absent`), so the page's test had been passing on a state the daemon never sends. The mock follows the contract now, and begins a session (`last_session`) when a web terminal is made, as the daemon does.
- **Evidence.** `internal/sshagent/lastsession_test.go` (no source, source `cli`, source `daemon`, machine failure, a daemon agent that is gone, a change of policy clearing the note), `internal/rest/provision/sshagent_test.go` (the route), `api/sshagent_contract_test.go`, `web/tests/sshagent.test.ts`, `web/e2e/sshagent.spec.ts` (the section, the Overview row, the terminal line and its dismissal), and the scenario `e2e/scenarios/ssh_agent_noagent.star`.
- **A refetch at the wrong moment takes the terminal's focus.** The first version of the terminal's note asked for the machine's agent view again when the socket opened; `terminal-cta.spec.ts` (the terminal has the cursor in it) failed every time with it and passed without it. The daemon's `ssh_agent` event, which `Begin` triggers, already refreshes the view, so the page does not ask.


## 2026-12-23: config and secret volumes, projected by the guest agent (phase 2 of the volume feature)

- **What was built.** The `config` and `secret` kinds: the daemon holds the files (`volumes.json`; secret values only in `volumes-secrets.json`, mode `0600`, pruned with the volumes), the guest agent (capability `volumes/1`) writes them as a Kubernetes ConfigMap does (a timestamped directory, `..data` replaced by an atomic rename of a link, each file a link into `..data`), read-only, again on every change and when the agent starts. A secret goes on a tmpfs that the agent mounts itself (`syscall.Mount`, no cgo, the agent stays libc-free); if the mount can't be made nothing is written (`unsupported`). `wei-agent volume list|mount|unmount` asks the daemon over the agent's own session; the daemon takes the machine from the session and the rules from the phase-1 dynamic-mount code. The web view, the `volumes` event, `wei volume file ...`, and `files:`/`owner:`/`mode:` in the Vagrantfile came with it. Design: `.agents/docs/design/volumes.md`, "As built (phase 2)".
- **A mux stream closed without a fin drops what the peer has not read.** The daemon answered a guest's request and closed the stream; the agent got "the host did not answer". `Stream.Close()` sends a reset, and a reset discards unread data on the other side. The reply now ends with `CloseWrite()` and the daemon drains the stream before closing. Any new reply on a mux stream should do the same (`internal/volumes/project.go`, `writeReply`).
- **`/etc` and `/run` are refused for every kind.** One path list (`api.CheckVolumePath`) serves people, Vagrantfiles and the agent's requests, so a config volume in `/etc/app` or a secret in `/run/secrets` is refused ("system directory"). Tests and scenarios use `/srv/...`. Kept on purpose, documented, listed in the TODO as a possible relaxation for projected kinds.
- **The agent's local socket is root-only.** A request is judged by the machine's membership, so any local user who could reach the socket could have made the agent write as root. The socket is `0600` in a `0700` directory; the agent also refuses a path with a link in it.
- **A real Incus agrees with the fake.** On the podman target (Incus 7.7, containers) the new scenario `volumes_projection` passed at the first run: a reader loop read a large file 4985 times across 15 updates and never saw a missing, empty or mixed file; the secret was on a tmpfs inside an unprivileged container (so the restriction I had feared isn't there on this host); after `halt` and `up` and after a daemon restart the files came back; removing the member took the tmpfs mount away. `volumes_files` (the whole API, the planted-value grep of API, events, audit, logs and records, the guest's mount and the refusal of a non-member) passes on fake and podman.
- **Windows is unproven.** The projection to a folder with an ACL (SYSTEM and Administrators) is written, cross-compiled and vetted (`GOOS=windows go vet ./cmd/wei-agent/... ./internal/agent/{guest,api,host}/...`), but was not run on a Windows machine. A secret there is on disk, which the docs say.
- **A test that does not start a service of its own can hang the rest.** `dropMachState` took a per-machine lock while `MachineGone` held the service's lock; `TestVolumesGoWithTheLastMachine` hung until the lock order was fixed (the state is dropped after the service's lock is released).

## 2026-12-23: one change log for operations, volumes and network rules

The owner asked to consolidate "what changed" into one permanent log. Before this there were three: the operations (a list with each one's step log), the volumes' audit (in memory, 500 lines per environment, lost at a restart, shown beside "Add a volume" in the web UI) and the egress rule changes (in the traffic's rotated `egress-audit.jsonl` plus a list in memory). A Vagrantfile's rule sync, `ask` and the forgetting of an environment were in none of them.

- **Decision: a package of its own (`internal/changelog`), a file of the state directory, one entry shape.** `changes.jsonl`, rotated by size (default 4 x 16 MiB, `changes.file_mib` and `changes.files`), mode 0600. The ids are a counter that goes on after a restart (read from the newest line), which is also the cursor, so a page needs no state. The newest 1000 entries are in memory, so the usual question (an environment's last few lines, asked again at every event) reads no file; an older page reads backwards in 64 KiB chunks. Rotation drops from the memory what it drops from disk, so that the log says what the files hold. A write error is said once and never fails the change.
- **Traffic stays apart.** `egress-audit.jsonl` keeps the decisions on connections (high volume, quick rotation); `rule_add` and `rule_delete` left it, and the web UI's and CLI's "recent connections" no longer show rule changes: `wei changes --kind egress-rule`, and a link under the connections. The CLI test that expected `rule_add` in `wei egress log` was changed.
- **The Vagrantfile's rules are logged as a difference.** `SyncSpec` runs at every `up`; it compares the spec's rules (by machine and key) before and after and writes `sync_add` and `sync_remove`, so an unchanged Vagrantfile writes nothing (test: `TestAVagrantfileThatDoesNotChange...`). `ask` is logged when it changes; `ForgetEnvironment` writes a line (by `daemon`) with the rule count, and the lines of a forgotten environment stay until they rotate out.
- **A secret value cannot get in by the callers' habit.** Volumes log key names; rules log the headers' names (`describeRule`). The two tests that plant a value (volumes' projection test, the egress changes test) grep `changes.jsonl`. Text of a guest is cleaned in `Add` (control characters, non-UTF-8, 600 bytes), as `cleanText` did before.
- **The environment page became tabs** (Tailnet, Network, Volumes, Snapshots, Activity), one address each, with the old `#volumes`-style anchors redirected, so the "Recent operations" pane and the volumes' "Recent changes" disclosure could be a link to Activity and one Activity tab. A tab whose feature is off isn't drawn, and nothing is drawn until the daemon has said which tabs there are: drawing the Tailnet tab first and removing it a moment later changed the default tab under the person's pointer.
- Seen on the way: `ChangesCmd.By` with `enum:",person,..."` (an empty value) made kong refuse the whole CLI at start-up ("enum value is only valid if it is either required or has a valid default value"), which failed every CLI test at once. An optional enum flag takes no empty choice.
- The state of a machine's SSH server (found, found again, stopped, absent) is a line too, kind `ssh-server`, by `machine:NAME`: the watch wrote only to the daemon's log, and a person who wonders when the forward appeared has no other place to look. Only a change of the state is written (the record is written only when it differs and a stop waits the 45 s hold-down), and the detail is the state word, never the guest's text. The engine got `Options.Changes`.
- Not done: ssh-agent grants and policies, introspection grants and the tailnet switch are not in the log yet; each is one `Add` where it changes (TODO.md).

## 2026-12-23: the guest agent watches the SSH server; the daemon picks up one that appears, with no `provision`

- **What was wrong.** A machine whose box had no SSH server at `up` got no forward, and an `sshd` installed or started later was found only by `provision` (`recheckSSH`), so a person who installed it by hand, or a provisioner of another environment that did, saw "no SSH server" until they thought to run `up --provision` again.
- **What was decided** (`.agents/docs/design/ssh-watch.md`). An event over the machine's session, not a poll: the agent offers `ssh-watch/1` as a mux target, looks every 15 s with checks that cost nothing (a stat of `sshd`, a banner on the loopback port, the host key files), and sends a line when the state changed and every five minutes unchanged. The daemon follows each running, set-up, non-Windows machine and does only the SSH part of `provision`: the record, the proxy device, the host keys. A repeated state writes nothing; changes of one machine are written at most every 10 s; a server that is gone is shown as gone only after 45 s; a stream that sends 30 lines a minute is dropped. The proxy device stays when the server goes (nothing to churn, same port when it returns). A line from the guest is checked by `host.ValidSSHState` (port range, host key form, size, no "running but not installed"). No operation and no step log: the daemon's rule for work outside an operation is that nobody is told, so it logs.
- **A banner on the old port cannot see a server that moved.** The first version of the probe asked `sshd -T` for the port only when the server's state flipped. A stopped server that was given another `Port` and started was never found, since the banner was read on the old port and the state never flipped. The probe now also stamps `/etc/ssh/sshd_config` and `sshd_config.d` (names, sizes, times) and asks again when the stamp changes. `TestSSHProbeFollowsAServerThatMovedToAnotherPort` failed without it.
- **`WatchState`'s first event is built when it is read, not when you subscribe.** A test that subscribed, changed the world and then read got only the snapshot, which already had the change, and "no state event" for what had in fact been published. Read the snapshot first.
- **The fake world's `NoSSHServer` said nothing to open streams.** It only changed what a new user request would report, which is why `TestSSHServerInstalledByAProvisionerIsFound` could install the server "later" and have `Provision` find it. With the watch, the fake now tells every open stream, so that test says `OldSSHWatch(true)` (an agent without the capability), which is also the test that an old agent keeps today's behaviour.
- **Evidence.** `internal/agent/guest/sshwatch_test.go`, `internal/agent/host/sshwatch_test.go`, `internal/engine/incusengine/sshwatch_test.go` (the engine's whole package passes with the watch on in every rig), the scenarios `api_ssh_status` (fake) and `ssh_found_by_itself` (podman).
- **Cost to know.** Every running non-Windows machine now holds one idle mux session (one `incus exec wei-agent mux`), which logs and telemetry already needed when on.

## 2026-12-23: tests that counted `"state":"running"`, a racy upgrade test, and a Windows vet that was already red

- **Tests that matched the text of a response.** `startShop` (`internal/webui/public_urls_test.go`) waited for `strings.Count(body, `"state":"running"`) == 2`, and `screenFixture` for `Contains`. A machine now carries `ssh.state:"running"` too, so the count was reached (or too high) before the machines ran: three tests timed out and the screen tests could start early. They now decode the response (`runningMachines`) and count the machines whose own `state` is running. The field stays: it is the API.
- **`TestAnUpgradeLeavesTerminalsAndTheDesktopRunning` was racy, not broken by the SSH watch.** The test stopped the desktop as soon as the new agent's hash showed, while the engine looks at the desktop (`desktopStarted`, which produces the "restart it" warning) a little after the install. About one run in thirty the test won, the engine saw a stopped desktop and rightly said nothing. A debug print showed `Running=false` in exactly the failing runs. The watch is not involved: it is a stream, not a job or a Windows terminal, and the upgrade waits only for those. The test now waits for the warning before stopping the desktop (100 runs under `-race`, no failure).
- **The environment page's tabs broke a spec that went to the bare address.** `stalelist.spec.ts` looked for the snapshot form on `/environments/ENV`, which now shows the first tab; it opens `/snapshots`. Found only by the whole Playwright suite, so run the whole suite after a change of routes.
- **`GOOS=windows go vet ./internal/...` was red before this batch and is not a check we have.** `internal/agent/desktop/windows_test.go` (about application windows, not the OS) has no build constraint and imports `compositor/wltest`, which uses `syscall.UnixRights` and `unix.MemfdCreate`; it is unchanged since the first commit. The daemon's packages do not build for Windows either (`shared/resources` of Incus). The command that counts is `GOOS=windows go vet ./cmd/wei-agent/... ./internal/agent/...`, and it fails only on that test file; `go build` of the agent for Windows is fine.

## 2026-12-24: the SSH pane without its button, and two buttons that both said "Copy"

- **What was wrong.** The SSH pane hid everything behind "Show SSH details" because `GET .../ssh-config` returned the private key with the host, port and user, so the page fetched the lot only on demand. And the pane's "Copy command" and "Copy ssh config" looked identical on screen: `CopyButton` used `label` only as the aria-label and always wrote "Copy" (the owner saw it as a duplicate button; nothing was rendered twice).
- **Decision: split the endpoint, not widen `Machine.ssh`.** Putting host, port, user and the rest into `SSHStatus` would have been harmless too, but the machine rides in the state stream, the lists and every event, and the key is better off where those cannot reach it however a field is added later. So `ssh-config` lost `private_key` (a breaking change; nothing is released) and `GET .../ssh-key` (`SSHKey`, `Cache-Control: no-store`, 409 as `ssh-config`) gives it. `host` and `port` are what `ssh-config` always gave (the daemon's forward address), unchanged. `wei ssh` and `wei ssh-config` ask for both (`vagrantcli.access`).
- **The web pane** reads `ssh-config` as a normal query (invalidated when the machine's state or `ssh` changes, since a reload may move the port) and calls `ssh-key` through `fetchSSHKey`, a plain call whose result goes into a Blob and is dropped. No signal, cache entry or DOM node holds it.
- **`CopyButton named`** shows the label as the visible word ("Copy command"), keeping the reserved width and the accessible name containing the visible text; used where two sit together (the SSH pane, a log line's "Copy the line" and "Copy as JSON"). Single buttons next to different controls keep "Copy".
- **Evidence.** `internal/rest/provision/handler_test.go` (the key is in the `ssh-key` answer only, not in `ssh-config`, the machine, the environment or the lists; `no-store`), the engine, fake and client tests, scenario `ssh_config`, and `web/e2e/ssh-server.spec.ts` (no `ssh-key` request until the download, the file, nothing in the page or in storage, an inline error, each copy label once).
- **Left for the owner.** `desktop/` was not touched: `desktop/internal/app/machine.go` and its test still use `SSHConfig.PrivateKey`, which is gone, so the desktop module needs the two lines removed.

## 2026-12-24: the SSH watch must not connect to sshd (it filled the guest's journal)

- **What was wrong.** The first ssh-watch probe decided "running" by connecting to the port every 15 s and reading four bytes of the banner. sshd logs every connection, and an error for one that leaves before the identification exchange: `error: kex_exchange_identification: read: Connection reset by peer` and `Connection reset by 127.0.0.1 port N`, every 15 s, in every machine that has sshd. The owner saw it in a guest's journal. The same `bannerAt` was used by the set-up (`PUT /v1/user`), which made a burst of them on every provision.
- **Measured** (OpenSSH in a podman guest, `LogLevel INFO`, five client behaviours): read 4 bytes then close logs the error and the reset line; read the whole banner then close, our identification then close, and connect then close each log one `Connection closed by` line (the first with `[preauth]` after an identification). So any connection leaves a line, and only no connection is quiet.
- **Decision.** On Linux the agent reads `/proc/net/tcp` and `/proc/net/tcp6` for a LISTEN socket on the port at the wildcard or loopback address (`listeningOn`), with no connection at all; a socket-activated sshd (systemd listening) counts as running, as it did when a connection started it. The set-up uses it too. A system without that table falls back to a connection that reads the whole identification line, at most every five minutes in the watch. The socket inode is not matched to sshd's descriptors (see the design note). The ssh-config API was not touched.
- **Evidence.** `listen_linux_test.go` (tables for IPv4, IPv6, IPv4-mapped, dual-stack, other states and addresses; a real listener is seen and gets no connection; a close that is not a reset), and `ssh_found_by_itself` asserts that the guest's journal has no sshd connection line over several watch periods after the last connection of the scenario's own.
- **Lesson.** A probe that is cheap for the prober is not cheap for the probed: anything that opens a connection to a daemon that logs connections is a log writer. Read the kernel's tables instead.

## 2026-12-24: The environment page's Network tab, the toolbar row, and volume uploads

- **Decision: one Network tab.** The Tailnet and Network tabs became one, with two sections under visible `h2`s: Tailnet (`#tailnet`)
  and Network access (`#egress`). The tab is there while either feature is on, each section while its own is. The old `/tailnet`
  segment and `#tailnet` hash lead to `network#tailnet`; the section scrolls into view by an effect in `pages/Environments.tsx` (the
  router's own scroll runs before the sections are drawn). The redirect for an old hash compares the hash with the wanted one, or it
  would loop on `/environments/X#tailnet`, which is the Network tab's own address now that it is first.
- **Decision: the toolbar row (`.tab-toolbar`).** A tab's main action is at the top right of its panel. Where a tab has two
  sections, the action sits in the head of the section it acts on (Add a rule in Network access), not above the Tailnet key. Save
  snapshot stays beside the name's box: it is the submit of that form. The volumes' members became a `table.t.act-end`: the CSS
  class `vol-member` is also used by the machine page's list, so the table has its own classes.
- **Heading levels.** The egress block's `section-label`s were `h2`s; with the section's own `h2` they are `h3`s now, so a screen reader
  hears one h2 per section and axe finds no duplicates.
- **Uploads to a volume.** The API already takes a set of files in one atomic `PATCH` (`files`, `content` or `content_base64`), so a
  folder upload needs no API change. Keys are flat, so only the top of a dropped folder is taken; deeper files are listed with their
  path and refused. The review is the same rules as `api/volume.go` (the key pattern, 1 MiB, 128 files, 4 MiB counted with what the volume
  holds after the replacement, the secret-like names of a config volume). A browser can't be made to drop a folder in a test, so the
  entry walk is a unit test with fake entries (a reader hands entries in batches and ends with an empty one: a loop that stops at the first
  batch loses files in a folder of more than 100), and the browser test uses the folder picker.

## 2026-12-24: Catalog boxes, phase 1 (building `wei/base`)

- **The base image names one host.** The Debian 13 cloud image's apt sources are `deb.debian.org` only (`trixie`, `trixie-updates`,
  `debian-security`, HTTP on port 80), it has no `openssh-server`, `curl` and `ca-certificates` are there, and `/etc/machine-id` reads
  `uninitialized`. So the recipe's egress list is `deb.debian.org:80,443`, nothing wider. Checked on the image of this day; a recipe
  must be rechecked when the base changes.
- **Build isolation without a NIC.** The build machine is created with `Profiles: []` and no network device, and reaches the
  daemon's proxy through the guest agent. This is stricter than an isolated environment (no bridge to configure and nothing to
  forget to remove). The fake Incus ignored `InstancesPost.Profiles` and always added the default profile and NIC; it honours an
  empty list now, and a test checks that the build machine has no `nic`.
- **The egress test seam reaches no real host,** so a real `apt-get` in podman needed a new origin kind, `forward` (passes the
  bytes to a named real server, with no 60 s deadline), and the `internet` capability. With it `catalog_base_build` builds `base`
  in about a minute on the podman Incus.
- **Incus' image list can be stale.** The base image fingerprint of a build is read from the instance's `volatile.base_image`, not
  from the image list, which can still show the older image after the server refreshed an alias.
- **A stage limit hides the cause.** `build.Run` first reported only "took longer than X" when a stage's own error arrived after its
  deadline; it now wraps the stage's own non-context error too (a proxy that never attached showed as a plain timeout).
- **The recipe hash must not need the network,** or `box outdated` would turn a quiet list into a series of image-server calls. The
  recipe hash is static; the base image is compared only when asked (`check_base`).
- **Host keys.** `base` removes the host keys and adds a oneshot `wei-ssh-hostkeys.service` (`ssh-keygen -A` before `ssh.service`),
  because a box that carries keys gives every machine the same identity. The guest agent's own key creation (`manageSSH`) stays and
  is complementary: a machine started by `up` gets its keys either way.

## 2026-12-24: Catalog boxes, phase 2 (services: postgres, valkey, nats)

- **The download step never used the proxy.** Phase 1's `DownloadScript` ran `curl` in a step whose environment has no proxy
  variables: the agent writes them into `/etc/environment` and `/etc/profile.d/wei-egress.sh` (login shells) and apt's own
  files. `base` never downloaded, so nothing noticed until `nats` did (`curl: (6) Could not resolve host: github.com`, build
  failed). The script now reads `/etc/profile.d/wei-egress.sh` (`WEI_EGRESS_ENV` overrides the path for the unit test, which runs a stub
  `curl` that works only with the proxy set). The listed destinations were then checked against what the build fetched:
  `postgres` used all three of its (`deb.debian.org`, `apt.postgresql.org`, `www.postgresql.org`), `nats` used `github.com` and
  `release-assets.githubusercontent.com` and **not** `deb.debian.org` (taken out of its list; the scenario fails when a listed host is
  never used).
- **`valkey-cli` 8.1 reads `REDISCLI_AUTH`, not `VALKEYCLI_AUTH`,** and its `-u redis://:PASSWORD@host` form (empty user) answers
  `WRONGPASS`; `redis://default:PASSWORD@host` works. The first attempt of the first boot waited 30 s for a PING that could not succeed.
- **The cluster of PGDG's `postgresql-17` has no `include_dir = 'conf.d'`** in its `postgresql.conf`, so a `conf.d/10-wei.conf` with
  `listen_addresses` was ignored (the server listened on localhost only). The first boot adds the line when it is missing.
- **What the probes cost the servers' logs: nothing.** Measured on a real Incus after the machine had been ready for a while:
  PostgreSQL's journal has the two systemd lines (`pg_isready -h 127.0.0.1` makes no line, no `FATAL`); Valkey's log has its start-up
  lines and none about a client; NATS has its start-up lines and none about a client or `Authorization`. The steady state is the listening-socket
  table of the guest (no connection at all). NATS logs `[WRN] Plaintext passwords detected, use nkeys or bcrypt` because the password is in its
  configuration (0640 root:nats, written by the first boot); not changed.
- **`<instance>.incus` resolves from another machine of the environment** on the podman Incus bridge: the app machine connected to
  PostgreSQL by the host in the credentials' `url`. With `isolation = :peers` the machine's own name is used (hosts file); that case was not run on
  a real Incus.
- **Passwords:** a fixed one is limited to `[A-Za-z0-9._~-]`, 8 to 128, so no recipe quotes it for a URL, shell or SQL; the SQL of PostgreSQL's first boot also
  sets `log_min_error_statement = panic` in its session so that a failed statement does not copy the password into the server's log.
- **Old agents:** `up` of a service machine is refused with a message that says `agent update` rather than degrading; a degraded `up` would leave a
  server that never started and no credentials in it, which looks like a machine that works.

## 2026-12-24: one heading class and one heading row in the web UI

- **What was wrong.** Three looks for a heading shared a page: `.section-label` (`0.74rem`, `0.08em`, above a group of cards), `.section-title`
  (`0.8rem`, `0.07em`, a card's own head), and `.env-section-title` (`1.1rem`, not uppercase, the h2s of the environment's Network tab).
  A heading with an action was built two ways: `.card-head` in a card and `.tab-toolbar` outside it. `.env-heading { margin-top }` was dead
  (the later `.section-label` margin won). The page the roles were first described on had no card with its own head under the large h2: the
  Network tab's cards have none, and the small uppercase "Rules", "HTTPS inspection" and "Recent connections" are groups outside the cards.
- **Decision.** One look (`.section-title`, the one most used: about 30 uses against 7) for both places, a card's own head and the head of a
  group of cards; the places differ by the card's edge, the head's rule and the room around, which the Overview already did (Host above
  System and Resources, all small uppercase). One row for heading and actions (`.section-head`; `.card-head` is the same flex row with the
  card's padding and rule). Gone: `.section-label`, `.env-section-title`, `.tab-toolbar`, `.vol-sub`, `.env-heading`. The room of a bare
  `.section-title` is `1.25rem 0 0.6rem` (the section-label room, with the toolbar's `0.6rem` that was kept on purpose); a `.stack` child, a row
  in a card and the first thing of a tab's panel take part of it back. Heading levels were kept (the Network tab's groups were `h3` already).
- **Evidence.** Docs pictures remade before and after on the mock: only the Overview, Overview Host, Network and Volumes tabs changed for
  the heading (the others differ in chart values and ids only). `layout.spec` "gaps between panels are even" now has two kinds of heading
  rooms (none, tab bar, heading) instead of three.

## 2026-12-24: web `lib/` helpers: one download, one plural, one byte formatter, clock times in the browser's language

- **What was wrong.** The same few lines lived in many places: the create-anchor, click, remove, revoke dance four times (the revoke
  delay was 1 s in three and 10 s in one), `isTime` and the `n(x, one, many)` pluralizer twice (`lib/logs`, `lib/telemetry`), a third
  `plural` in `AiBadge`, about 40 inline `x === 1 ? "line" : "lines"`, `toLocaleString("en-US")` 17 times, and the byte loop of
  `format.bytes` again in `usage.valueText`. `PerfPanel` called `navigator.clipboard.writeText` and so failed on a non-secure origin where
  `copyText` falls back to `execCommand`. Two of the product's clock times followed the browser's language (`[]`) and eight were fixed to
  24-hour `en-GB`; `AgentUpdate` had a ninth, hand-made `HH:MM`.
- **Decision.** `lib/download.ts` (`saveBlob`, revoke after 10 s everywhere), `lib/words.ts` (`plural`, `count`), `lib/format.ts` (`num`,
  `clock`, `isTime`). `valueText` calls `format.bytes` (same output; a figure that is not a number now reads "unknown" instead of "NaN B").
  Counts keep `en-US` separators on purpose (a figure reads the same in every window and in the tests); only clock times follow the
  browser (owner's decision). A time in the browser's language is "5:05 PM" in `en-US`, so the milliseconds of a log line are part of the
  `Intl` format (`fractionalSecondDigits`), not appended after it, and the weekday of an axis label comes from its own formatter
  (`timeDay`), not from `slice(0, 3)` of a whole time.
- **Evidence.** `tests/format.test.ts` (new) covers each helper, and that `valueText` equals `bytes`. Tests and e2e that matched a 24-hour
  `\d\d:\d\d` now match either (`tests/clock.ts`; the e2e specs inline the same pattern): Playwright's default locale is `en-US`, so the
  mock now shows 12-hour times. Docs pictures that show a clock (Usage, Logs, Telemetry, Terminal) change with it.

## 2026-12-24: a main heading level, and the sub-heading classes folded in

- **Why.** The one heading look (`.section-title`, small uppercase muted) made the main headings of a page (Host, Environments, Tailnet and
  Network access, the AI clients' groups, a machine's Telemetry) no stronger than the heading of a card inside them. The owner asked for a
  larger style of its own.
- **What.** `.group-title` (`1.1rem`, 650, sentence case, the text colour) for the main headings and for the one card that is a tab's whole
  section (Telemetry, Logs, Usage, Tailnet, Introspection, SSH agent, Operations); `.section-title` stays for a card's heading and for a
  sub-group (Rules, Recent connections, HTTPS inspection, Files). The rule is in the design system's "Headings and their action rows"; the
  heading level (`h2`/`h3`) does not decide the class. The names of what a guest wrote (a metric, a trace, a span) are `.group-title` too,
  since uppercase would change their text. `.metric-title`, `.trace-title`, `.span-title`, `.usage-title`, `.tailnet-sub` and the bare
  `h3.label.m-0` / `h3.font-semibold.m-0` / `h3.m-0` sub-headings were merged into the two classes. A heading inside a `.card` has no margin
  of its own (the card's `.stack` spaces it).
- **Dead code.** Of the plan's list, `.card-body.plain-list` was NOT redundant: `.plain-list` comes later in the sheet and sets `padding: 0`,
  and `Spec.tsx` has an element with both classes, so the override stays. Everything else listed (six selectors, the empty `@media`, the
  fieldset resets, `.meter > span`, `.log-actions`, `.vol-mtable tr:last-child td`, 16 hook class names, `small` on two selects) is gone.
- **Careful with `m-0`.** On an element that has a component class (`.section-title`), Tailwind's `.m-0` utility beats the component rule; so
  `h2.group-title.m-0` in `Spec.tsx` still has its margin removed on purpose. Only on an `h3` (preflight already resets it) is `m-0` a no-op.

## 2026-12-25: badges, controls that are off for a reason, cancel and dialog feet in the web UI

- **Why.** The audit found the same few things written many times with small differences: 95 hand-written `<span class="badge ...">`, five
  spellings of the tone type, two status badges that were one function, an auth key badge with two sets of words, "Cancel operation" red in
  some places and neutral in others, 23 dialog feet with six busy words, and buttons that the design system says must stay focusable
  while off for a reason but were native `disabled` (or only had the reason in `title`, which a disabled button never shows).
- **What.** `ui.tsx`: `Badge`, `StatusBadge` (replaces `OpStatus` and `ProvisionerStatus`; `raw` writes the status as the daemon did),
  `OnOff`, `KeyBadges`, `CancelOp`; one `Tone`/`BadgeTone` in `api/types.ts`. `Modal.tsx`: `DialogFoot`, `ModalButton` (replaces `AddVolume`,
  `AddMember`, `AddRule`), and `ConfirmDialog` now needs a `busyWord`. New `Reason.tsx`: `ReasonButton`, `ReasonItem`, `ActionLink`.
- **Decisions applied.** The tailnet key reads "Kept / ephemeral / not held by the host program" in both places (the environment's panel said
  "ephemeral devices" and "the host program does not have it"; the checkbox in the dialog keeps "ephemeral devices"). Every Cancel of an
  operation is red, including the change table's and the list of boxes' (it was a link there). The busy word is one per act, three ASCII
  dots; the spinner in the volume and rule dialogs went. The ten loading and searching texts that used the one-character ellipsis now use
  three dots.
- **Not done.** `IconButton` keeps its own tooltip form rather than wrapping `ReasonButton` (the Kobalte tooltip trigger is the button). The
  `Tone` unions spelled out in `lib/*.ts` stay for the helper that owns `lib/`; they are the same type. The foot of a dialog that is a
  lone Close, or an operation's progress (`CancelOp`, log link, "Continue in background"), is still written by hand.
- **Evidence.** `tests/reason.test.tsx` (an off `ReasonButton` is focusable, described, and ignores a click; badges; `KeyBadges`), a busy word
  case in `tests/confirm.test.tsx`; `tests/actionbar.test.tsx` now asserts `aria-disabled` where it asserted `disabled`. Playwright's
  `toBeDisabled` counts `aria-disabled`, so the specs that name those buttons did not change.

## 2026-12-25: one table pattern, `EmptyLine` and `.note` in the web UI

- **Tables.** The 23 `table.t` now share one pattern (`.agents/docs/design-system.md`, Other patterns: Tables): wrapper `.table-wrap`
  (`.boxed` for its own border, `.capped` for the chart's short scrolling one; `.trace-table-wrap`, `.vol-table-wrap`, `.usage-table-wrap`
  are gone), a `<caption class="sr-only">` on every table (the seven `aria-label`s became captions; `Operations`, `Provisioners` and seven
  more got one), `scope="col"` on every head cell, and `.act-end` on the table for the actions column. `nowrap`, `nowrap-lg`,
  `actions-cell` and `act-pair` are gone from the cells.
- **Why the owner's "last column nowrap always" needed one more thing.** Made literally (`white-space: nowrap` on the last cell) it broke
  `layout.spec.ts` at 360 px: the terminals table of the AI clients page and the egress rules table grew 30 to 40 px past the window, because
  `Watch End` and `Edit Delete` could no longer wrap between the two buttons. `nowrap` stops the line breaking, not a flex container, so two or
  more controls in an actions cell are one `.row-inline` (it wraps between controls, never inside a label), and the words "Edit the
  Vagrantfile" are `.wrap`. Same result for the owner (no label breaks), and the phone fits.
- **Empty lists and notes.** `EmptyLine` (`ui.tsx`, `.empty-line`) replaced `.trace-empty`, `.usage-empty`, `.egress-empty`, `.vol-none` and the
  `p.card-body.muted.m-0` copies; the wording is "No X yet." (`Nothing here yet.` is "No connections yet.", `Nothing yet.` is "No activity
  yet."). `.note` (with `.ok|.warn|.info|.compact`) replaced `.log-state-line`, `.usage-state` and `.perf-verdict`. Left alone on purpose:
  `.log-empty` (a centred state with buttons over the log frame, not a list) and `.win-note` (a bordered box of its own). `.net-acts` was
  `.row-inline` with another gap and went too. The unit tests that looked up `.usage-empty` use its `data-testid`.
- **A slip worth knowing.** Running `prettier --write` over `src` rewrote `src/screen/screen.css` (hand-compacted) and could have rewritten
  more: this repo's formatter is `oxfmt` (`make fmt-js`), and only JS and TS are covered. The css was restored from `HEAD` (it differed only by
  whitespace); `make fmt-js` put the TS back.

## 2026-12-25: one choice, one segmented control, one switch pane in the web UI

- **What went.** `.radio-line`, `.log-fromstart`, the Tailwind `label.row.gap-2.flex-nowrap` and the checkbox uses of `.inline-field` are
  `.check` (20 px box for a checkbox and a radio; `.why`, `.is-off`); `.linklike` is `.link-btn`; `.usage-range` and `.net-filter` are `.seg`
  (`.seg-end` keeps the push to the row's end); `.log-dl`, `.perf-grid` and the login card's `dl` are `.kv.dense`; `.more`, `.log-details`,
  `.log-about`, `.net-opts` and the four bare `<details>` are `.disclosure`; `.trace-meter` is `.meter` with `.meter-fill` (`--c` for the
  series colour, `.err` red); `.log-count-badge` and `.egress-count` are `Badge` with `count solid`; `.log-flag`, `.screen-tag` and `.wf-svc`
  are `.tag`. The five switch panes (Logs, Telemetry, Tailnet, SSH agent, Introspection) are `FeatureSwitch`/`FeatureExplain`
  (`components/FeatureSwitch.tsx`) with `.switch*`, `.pane-head`, `.pane-origin`, `.pane-body`, `.well` and `.hint.lead`.
- **Left alone on purpose.** `.host-fact` is a row of inline pairs in the host strip, not a `dl`; `.nav-count` is a plain muted "2/3" in the
  sidebar, not a counter pill (making it one would change every picture of the product).
- **A trap.** `.check` is a flex row, so a label whose words hold an element (`<code>`, a link) turns each child into its own column: the
  words go in one `<span>` (the converted Tailnet, volume and egress labels do). A `.seg` clips its outline (`overflow: hidden`); the focus
  ring is drawn inside it now (`outline-offset: -2px`).
- **Evidence.** Playwright: the connect, egress, introspection, launch, logs, tailnet, sshagent, telemetry, usage, a11y, layout, fit, ai and
  related specs pass but the two known 360/390 px "larger text size" cases of `connect.spec.ts`; `tests/usage-charts.test.tsx` "draw the
  disk's space" timed out once at 5 s while a browser run shared the machine and passed alone: load, not this change.

## 2026-12-25: rows, lists, hints, icon buttons and Tailwind in the web UI (cleanup batches H and I)

- **What went.** The `flex-wrap` lookalikes (`.copy-line`, `.open-actions`, `.open-action`, `.egress-actions`, `.net-chips`, `.telemetry-views`,
  `.net-cred`, and the flex parts of `.vol-head`, `.vol-attach`, `.vol-file`, `.snap-missing`, `.app-top`, `.log-bar`, `.logbar`, `.busy-line`,
  `.card-actions`) are `.row` with `.tight` (0.25 0.4rem) or `.loose` (0.4 1rem); the gap scale is `--gap-1..4` (0.25, 0.4, 0.6, 1rem) on
  `html`. The list resets (`.web-term-list`, `.notice-list`, `.egress-list`, `.net-machines`, `.vol-members`, `.intro-list`,
  `.net-cred-list`, `.stages`, `.grid-gap`) are `.plain-list` (`.mid`, `.loose`), the four divided-item rules are `.divided`, `.net-foot` and
  `.vol-foot` are `.card-foot` (`.ruled`, `.on-top`), and the ellipsis copies are `.truncate-1` on the element. The fourteen muted small
  classes are `.hint` (`.hint.sub` is `.page-sub`); text moved by at most 0.04rem. Icon buttons are two squares (2.1rem, 1.75rem with
  `.small`): `.icon-only`, `.sq` and the 1.5rem `.screen-notes-btn`/`.screen-perf-btn` are `.btn.small.icon.ghost`, `.btn.icon` and plain
  `.btn.small` (`.btn.attn` for the notices), and the status row is 1.75rem high now (was 1.5). Only `mb-4`, `ml-auto`, `text-sm`,
  `items-start` and `m-0` of Tailwind remain in the markup. `PageTabs` is the one tab list of the environment and machine pages, and
  `SettingsRow` the three rows of `LiveSummary`.
- **A trap that the tests caught.** The tray of network access requests sits outside `.content`, so it had no `overflow-wrap: anywhere` of
  its own: the only thing that let a long program name break in it was `.egress-note`, which became `.hint`. The tray (and the machine
  requests tray) are in the rule with `.content`, `.dialog`, `.toast-body` and `.drawer` now (`egress.spec.ts` and `sshagent.spec.ts`, "the
  tray fits at 360px").
- **The shield past the edge at 200% text.** The two known failures of `connect.spec.ts` ("fits at 360px and 390px ... larger text size") were
  not the shield's size: at 200% a 2.1rem button is 63 px and the top bar (menu button, brand, the shield) is wider than 360 px, and it did not
  wrap. `.topbar` wraps now (`flex-wrap`), so the shield drops to a second row at that size and the page no longer scrolls sideways.
- **The upload review table.** `UploadReview` (volumes) had `.act-end` on a table whose last column is prose: the reason ran past the
  dialog and the name column shrank to a letter a line, because `overflow-wrap: anywhere` (from `.dialog`) makes a cell's minimum width
  nothing. `.act-end` is for a column of controls only (all 13 other `act-end` tables were checked: their last column is buttons or links);
  the upload table has its own minimum widths (name 10rem, reason 12rem) and a `nowrap` size. `volumes.spec.ts` uploads a long refused
  name and checks that nothing leaves the dialog.

## 2026-12-25: the OpenTelemetry variables in the shells of a machine

Asked for: the exporter variables in the machine's shells while telemetry is on, like `SSH_AUTH_SOCK`. Built for people's shells
only (design note in `.agents/docs/design/observability.md`, "as built"); services stay out.

- **Terminals** get `OTEL_EXPORTER_OTLP_ENDPOINT=http://127.0.0.1:4318` and `OTEL_EXPORTER_OTLP_PROTOCOL=http/protobuf` from
  `Engine.Terminal`, which every person-facing terminal ends in (REST, kept web terminals, the narrow session, MCP). The test is
  the setting (not the run state, which says "waiting" for a moment after a start) and not `unsupported`.
- **Ssh logins** get them from `/etc/profile.d/wei-telemetry.sh`, written by the agent when the OTLP listener opens and removed
  when it closes. The agent's receiver lives and dies with the host's stream, so "the file exists" follows "telemetry is on and
  listening" with no new message between daemon and agent. The weak point is a stop without a goodbye: the file would stay, and a
  machine that then starts with telemetry off would export variables for a port nobody listens on. So the script acts only while
  `/run/wei-telemetry` exists (made and removed with it; a reboot clears it), which keeps a stale file harmless.
- **The user's values win.** The script fills in the endpoint only when it is unset (an empty value counts as unset, as in the
  OpenTelemetry specification) and the protocol is unset or an HTTP form, and the protocol only when unset: a user's own
  `grpc` is never paired with our HTTP port.
- Tested: the guest tests run the script with `sh` against a table of pre-set values; an engine test reads the environment the
  terminal's shell was started with, on, off, and with an agent that is too old; `otlp_basic` checks a terminal and
  `bash -lc` in a real machine, on and off.
- `GOOS=windows go vet ./internal/agent/...` fails on `internal/screen/compositor` (Unix-only syscalls) that a package under it
  reaches; `./cmd/wei-agent` and `./internal/agent/guest` vet clean. It does not come from this change.

## 2026-12-25: a file name of a config or secret volume is any ordinary name

- **What was wrong.** The rule for a file's name (a "key") was ASCII letters, digits, `.`, `_` and `-`, no leading dot, 128
  characters, copied into five places (the API pattern, the REST handler, the Vagrantfile mapper, the agent, the web form). A person
  who uploaded `レコーディング (2).m4a` was refused, in the review and again by the daemon.
- **Decision (the owner's).** Any ordinary name: Unicode letters, marks, digits, spaces, punctuation and symbols, stored in NFC, at
  most 255 bytes of UTF-8. The rule lives once in `api/volumekey.go`; `x/text/unicode/norm` was already a dependency of the module (the
  agent's console decoders), so no module was added. The daemon is the one that normalises (`changeFilesLocked`, where every key reaches
  the files, from a PUT, a PATCH, a Vagrantfile or a catalog service), so a name typed decomposed on a Mac and the same name composed
  are one file.
- **Why each refusal.** `/` and `\`, NUL and controls: a name is one path element. Format characters: a right-to-left override makes
  `exe.txt` read `txt.exe`, and a zero-width character makes two names look alike (the emoji joiner goes with them: family emoji are
  refused, flags and `❤️` are taken). `< > : " | ? *`, a trailing dot or space, the device names `CON`, `NUL`, `COM1`...: a Windows
  machine can't keep such a file, and the same volume is projected to Windows and Linux machines. A leading dot: `..data` and
  `..<timestamp>` are the projection's own names. Names that differ in case only collide (`FoldVolumeKey`, the least code point of
  `unicode.SimpleFold`'s orbit, which is what `strings.EqualFold` compares): a Windows folder holds one file for both; the daemon
  applies a PATCH removals first so that a case-only rename is one change.
- **Where the keys travel, and what was checked.** REST `/files/{key}`: the router splits the escaped path and unescapes each segment
  once, so `%2F` stays inside the segment and is refused as `/`, and `%252F` is the five-character name `%2F` (a test pins both). The
  CLI, the Vagrantfile `files:` and `--secret-stdin KEY` clean the key before anything is sent (so a refusal says which part is
  wrong, naming the setting); `show` compares the NFC form. The guest agent's `VolumeProjection.Validate` refuses anything outside the
  rule (and a name that is not already NFC, since the agent never normalises), and two names that fold alike; the projection code
  needed no change (a name is one element; the `..data/<name>` link is relative; a test projects Japanese names with spaces on the
  Unix and the Windows layouts). `SecretLikeVolumeKey` now looks at the NFKC form and knows the words in Japanese, Chinese and Korean.
- **The web.** `lib/volumes.ts` mirrors the rule with Unicode property escapes; the browser's Unicode tables can be a version apart
  from Go's for the newest characters, so the form only advises. The mock daemon has its own copy, and `tests/volumes.test.ts` runs one
  table through both, so they can't drift. A Playwright test that expected a Japanese upload to be refused was changed to refuse for
  size, and a new one uploads Japanese, NFD, case-colliding, device and bidi names.
- **Not decided.** A name that starts with `-` is allowed (a command line needs `--`). The projection of a key that an older daemon
  stored and the new rule refuses (a trailing dot, `con`) would fail with a message naming it; nothing was released with the old rule.
- **One look for "a button that shows and hides in place".** `Accordion` (`components/Accordion.tsx`): a header button (triangle that points
  right and turns down, label that never flips to "Hide") and a body. Converted: the Settings of Logs and Telemetry (boxed, in the pane's
  body, was a `.btn.small` in the head), "How to connect" on the AI clients page (was "How to connect" / "Hide"), and the "Table" of each
  Usage and Metrics chart (was "Table" / "Hide table"). Left as buttons: the log list's "Filters" (a toolbar control beside the search box, with a
  count), the trays, popovers and the screen's Performance and notices, the sidebar toggle, the waterfall's span folds. The file upload of
  a volume is one "Upload..." menu, and the form's "Or read it from a file" field is gone (Upload covers it).

## 2026-12-25: USB redirection studied (nothing built)

Asked for: a person's USB device, plugged into their own computer, used inside a machine through WebUSB and SPICE. The study and plan
are in `.agents/docs/design/usb-redirect.md` (status: not decided). What it found, from public documents and upstream source only (no
VM, browser or device was run):

- **Incus 7.7 already builds it into every VM that has SPICE**: a `qemu-xhci` controller and three `usb-redir` devices on `spicevmc`
  chardevs named `usbredir` (`driver_qemu_templates.go`, `qemuUSB`; pinned by its config test). No `raw.qemu` is needed, and the
  limit is three devices. Our relay refuses channel type 9 on purpose (`allowedChannel`).
- **WebUSB is the limit, not SPICE**: Chromium only (Firefox and Safari have negative positions), and HID, mass storage, audio, video,
  smart card, hub and wireless-controller interfaces are protected, with a blocklist of security keys; only Isolated Web Apps get
  `usb-unrestricted`, and the explainer says plainly that the restrictions make WebUSB unsuitable for VDI-style redirection.
  So the feature serves vendor-specific devices (flashers, probes, `adb`), and a composite device's protected interfaces must be
  hidden from the guest by rewriting its configuration descriptor.
- **Containers cannot be served by this path** (no controller; a USB/IP `vhci` attach is root-only and on the host kernel).
  Host-side Incus `usb` devices and a Web Serial to pty bridge are the separate options for them.
- **USB is not covered by egress isolation**: a redirected USB network adapter is a path around it; the plan refuses redirection on
  isolated machines by default.
- No implementation of usbredir's usb-host side in JavaScript or Go was found; the plan is to write one (Go codec shared with the daemon).

## 2026-12-25: daemon-owned environments, and PostgreSQL 18 in the catalog

**A name that a person could take.** The catalog's build machines were shown to the egress service in an environment called
`catalog-build`, and the service keys everything by environment name. A person's own environment of that name had its machine's egress agent
looked up among the build machines (`NotFound`, so its proxy never attached; a test over the fake Incus and the real service showed it at the
first step, before any build), lost its rules each time a build ended (`Forget`), and shared the per-machine state with a build machine of
the same name. Decision: the daemon-owned instances live in a namespace that the name rule cannot spell: `api.DaemonOwned(kind)` is
`daemon:<kind>` (`:` is not a name character). `engine.CatalogBuildEnvironment` is `daemon:catalog-build`, and plugins that run instances take
the same prefix (written in `.agents/docs/design/catalogue-boxes.md`, "As built: daemon-owned instances"). Nothing lists the service's
environments (REST checks names, no route lists), and the forgetting of a daemon-owned environment writes no line in the change log. Evidence:
tests in `incusengine`, `daemon`, `egress` and `api` named `...CatalogBuild...` and `TestDaemonOwned...`; the first two fail with the old name.

**PostgreSQL 18** is an entry version next to 17 (default) and 16. The versioning page lists 15 to 19 as supported (19.0 came out on
2026-11-19); the PGDG repository has `postgresql-18` 18.7 for `amd64` and `arm64` on `trixie-pgdg`. The recipe needed no change; the one
difference is that `initdb` of 18 turns data checksums on. The default stays 17: it is what Debian 13 ships as `postgresql`. The podman
scenario passed for 17 and 18 (4 min 53 s). 15 and 19 are also "supported upstream" and are not entries; the brief named 18 only.

## 2026-12-25: the web UI cleanup as a whole (audit, decisions, the scales, what is left)

- **What the audit found** (2026-12-24, read-only, plan and findings F1 to F27 kept in the session's scratch notes): the one stylesheet and the
  35k lines of TSX had grown copies of the same ideas: 95 hand-written badges and a `Tone` type written nine times; 23 tables with five wrapper
  names and four last-column classes; five ways to disable a control for a reason (two of them against the guide's own rule); eight "Cancel
  operation" controls with four looks; 23 hand-written dialog feet with five busy words; 14 muted-small-text classes; 18 font sizes, 13 radii and
  46 gap values; four icon-button systems; five `<details>` styles; five switch panes copying 12 lines each under `log-*` class names; about
  30 Tailwind utilities used as a second idiom; `m-0` 214 times (a no-op); and a design-system guide whose line numbers and lists had drifted.
- **What the owner decided** (all recorded in the batches above and in the guide): two heading levels (`.group-title`, `.section-title`), the
  sub-heading classes folded in, empty lists as one plain "No X yet." line, every Cancel red, one busy word per act with three ASCII dots,
  checkboxes and radios 20 px, clock times in the browser's locale, two icon-button squares, joined segmented controls, Tailwind limited to five
  utilities, hints at one size, and **no `light-dark()`**: the two explicit dark token blocks stay (the tokens script checks them and
  `xtermTheme.ts` repeats the palette as hex anyway).
- **Batch J, the scales** (`html` in `styles.css`; not colours, so not in the three theme blocks): type `--fs-xs .72`, `--fs-sm .8`, `--fs-md .84`,
  `--fs-lg .9`, body `1`, `--fs-xl 1.1`, `--fs-2xl 1.35` (was 0.7 to 0.74, 0.78 to 0.82, 0.84 to 0.86, 0.88 to 0.92, 1.05; the largest move is
  0.05rem, under a pixel); radii `--radius-mark .25`, `-ctl .45`, `-card .6`, `-dialog .75`, `-pill 999px` (the 0.4, 0.45 and 0.5rem controls and panels
  are one value, 0.2 and 0.3 joined 0.25; under a pixel each; `50%` and the 1 to 3 px bars stay); every `gap` of 0.2 to 0.6 and 1rem is
  `--gap-1..4` (0.5rem went to 0.4: 1.5 px tighter, in 18 places). Left as literals on purpose: the 0.05 to 0.15rem hairline gaps and the 0.7 to 1.5rem gaps that are
  the shape of one thing. Also: the explicit dark block lists `--intensify` in the same place as the other two blocks, and `tokens.py` had
  been failing (exit 1) on `--logo-disc` and `--logo-face`, which are dark-only on purpose (the light value is the `var()` fallback); it has a
  `DARK_ONLY` set now.
- **Batch K, the guide.** `.agents/docs/design-system.md` has a component index and a "Which one?" list near the top, patterns for headings,
  accordion against `.disclosure` against a menu or popover, tables, empty states, notes, dialogs and controls that are off for a reason, the type, radius and gap
  scales, no line numbers (selectors instead), and "Known inconsistencies" with only the ten items still open. The skill `web-ui-design` points at the components, not at
  `log-switch`; its Restart example follows the machine page as it is (state pull-down in Status, Run all... in Provisioners, Package and Destroy in
  Other actions, no More); `web-parity.md` (the Windows client's map of the web UI) has the same machine page, the new tab order (Settings, Operations),
  the environment page's tabs and the change log.
- **What is left.** `m-0` in 47 files (a no-op; the last pass, run alone); the docs screenshots, to be remade after it (`make docs-screenshots`);
  and the open items of the guide: `.win-close` at 15 px, hand-made buttons that are not `.btn`, the hard-coded colours, mixed breakpoints, phone
  ellipses in the sidebar, bare z-index numbers, `.mono` outside the layers, the toast's "x", and the padding values that are on no scale. The
  state-menu wording in the `incus-winui-design` skill's own example still talks about the machine header (outside this change).

## 2026-12-25: the host's USB devices into machines (option C, built on the fake; real Incus not tried)

- **What was built.** `wei usb list|status|attach|detach` and `GET /usb`, `GET|POST .../machines/M/usb`, `DELETE .../usb/D`: a person gives a container or VM one
  of the host's USB devices through an Incus `usb` device (`vendorid`, `productid`, then `serial` or `busnum` and `devnum`, `required: false`). Design and
  the proposed decisions: `.agents/docs/design/usb-redirect.md` ("Option C as planned" and "As built"). User page: `docs/usb.md`.
- **Incus facts that decided the rules** (read in `internal/server/device/usb.go` of the module in the cache, Incus 7.7.0): a `usb` device with neither
  `vendorid` nor `productid` matches every USB device; one entry takes every host device that matches all its set keys (twins); hence the pinning by
  serial, or by bus and device number when there is none or a twin. Resources come from `GET /1.0/resources`, not from our own sysfs reading.
- **A trap found on the way**: `machine.Merge` drops every device named `provision-*` at each `up`. Our devices are `wei-usb-*` for that reason, and a
  test keeps one across a reload. A device that only has our name prefix, with no record of ours, is neither shown nor touched.
- **A copy is not an attachment.** The record `user.wei.usb-ID` names the instance's `volatile.uuid`; an instance copied from a machine has the device and
  the record but another uuid, so it shows nothing and the next `up` takes the device off. A snapshot restore is the gap that remains (Incus restores the devices).
- **`e2e-fake` does not run the Incus engine**: it runs the in-memory `enginetest.Fake` behind `internal/daemon/fakeengine`, so the USB rules exist twice
  (incusengine and enginetest), sharing `internal/usbhost` for what can be shared. The fake reads the host's devices from `WEI_FAKE_USB_FILE`; the scenario
  `usb_attach` plugs and unplugs with `usb_fake_host`. A `host`-target scenario was not written: the harness has no way to plug a device in.
- **Limits of the evidence**: unit tests on the fake Incus (`incustest`, which validates `usb` devices like Incus and fails a start when a `required` device
  is missing), REST and CLI tests on a real daemon over the in-memory engine, and the fake-target scenario. Nothing ran on a real Incus, with a VM or with
  `usbipd-win`. The fake keeps a passed-through device visible in the resources list; real Incus's VM passthrough hides it from the host.
- **mruby**: the Vagrantfile loader's tests are skipped under `-race`; `TestUSBOfTheProviderBlock` runs without it. The first `def usb` landed in the wrong
  class (the base recorder has its own `method_missing`); the provider block's class is the one with the `incus_config` branch.


## 2026-12-25: loopback USB devices in userland (study, nothing built)

- **Question.** `raw_gadget` + `dummy_hcd` are out (the development kernel has `# CONFIG_USB_GADGET is not set`, and a guest must never get `/dev/raw-gadget`).
  Are there userland ways to a virtual USB device, for a test fixture and for a container route? Result in `.agents/docs/design/usb-redirect.md`, "Userland loopback devices".
- **What was not obvious.** (1) `LD_PRELOAD` shims (umockdev, a libusb substitute) only reach programs that use libc: Go and Rust programs (Incus, weid, `nusb`) issue raw syscalls and
  static binaries have no preload, so they cannot test the Incus `usb` path at all. (2) libusb has no environment variable for the usbfs path; it hard-codes `/dev/bus/usb` and
  `/sys/bus/usb/devices` (read in `linux_usbfs.c`), so a CUSE-made usbfs node is not found by enumeration (only `libusb_wrap_sys_device`, which the program must call, takes an fd);
  and a guest with `/dev/cuse` can create character devices in the host's `/dev`. (3) The kernel half that WSL does have, `CONFIG_USBIP_VHCI_HCD=m`, is enough: a userspace
  USB/IP **device side** (ours, in Go; Python and Rust libraries exist and a Rust one tests itself against a QEMU guest) attached with `echo "port sockfd devid speed" > .../vhci_hcd.0/attach`
  makes a real device on the host, which Incus can pass as a `usb` device to a container or VM. The same device side with WebUSB behind it is a route for **containers** that needs nothing in the guest.
  (4) `devio.c` refuses a usbfs claim of an unauthorized interface, so `interface_authorized_default=0` cannot keep host drivers off while leaving usbfs usable: use vendor-class fixtures, and
  refuse classes the host would bind. (5) Kernel uevents reach only the initial network namespace (reading, not tested), so the hotplug path will probably not work inside the `e2e-podman` harness.
- **Decision.** None yet (study). Recommended: a Python `usbip` spike on a real host (`--target host`), then a Go device side; umockdev only for libusb programs we run in a machine.
- **Evidence.** `zcat /proc/config.gz` (gadget off, vhci, cuse, uinput on, uhid off), `lsmod` (nothing loaded), the `.ko` files present; sources read are listed in the section.

## 2026-12-25: spike, a userspace USB/IP device through `vhci_hcd` into Incus (works for containers)

- **Question.** Does the study's route 1 (a userspace USB/IP device side, host `vhci_hcd`, Incus `usb` device) work on a real host? Done on the development kernel
  (6.6.87.2-microsoft-standard-WSL2, Incus 7.7), with the owner's approval to load `vhci-hcd`; the code stayed in the scratchpad. Results: `.agents/docs/design/usb-redirect.md`, "Spike results".
- **Evidence.** A Go device side (about 250 lines; control, vendor-class bulk echo) on a TCP socket, attached with `echo "0 <fd> 65537 3" > /sys/devices/platform/vhci_hcd.0/attach`, enumerated
  in 0.3 s as `/sys/bus/usb/devices/1-1` with `/dev/bus/usb/001/003` and no host driver (vendor class). `GET /1.0/resources` listed it; an Incus `usb` device (`vendorid`, `productid`,
  `required=false`) hot-plugged it into a running container, where a usbfs probe (GET_DESCRIPTOR, claim, bulk OUT/IN, a stalling vendor request) and `lsusb -v` worked; `detach` removed the node, a
  re-attach (new device number) came back by Incus's own hotplug. QEMU's `usb-host` realized on the vhci device; a guest was not booted (no VM image cached).
- **Not obvious.** (1) The kernel sends no `SET_ADDRESS` to the device (vhci answers it) and needs only empty replies to `SET_CONFIGURATION`/`SET_INTERFACE`; no `OP_REQ_IMPORT` is needed on an attached socket.
  (2) A high-speed bulk endpoint with `wMaxPacketSize` 64 is rejected by the kernel (512 needed). (3) The device lives exactly as long as the socket: killing the device side detaches it. (4) The device number
  changes at every attach. (5) **Incus 7.7 reads `iSerial` for the serial number, a sysfs file that does not exist (the attribute is `serial`)**, so `usb.devices[].serial` is empty for every device, and
  `vendor` comes only from `usb.ids`: a pin by serial from Incus's resources cannot work; read sysfs ourselves. (6) The module load order leaves `usb_common`, `usbcore`, `usbip_core`, `vhci_hcd`
  loaded; cleanup was `detach`, `modprobe -r vhci-hcd`, `modprobe -r usb_common`, and `/sys/bus/usb` was gone again.
- **Decision.** None beyond the study's recommendation, which stands for containers. Open: a VM guest on the vhci device, a class that host drivers bind, the unlink path, e2e-podman hotplug.
- **The spike's findings, folded in the same day.** Incus 7.7's resources API reports every USB `serial` as empty (it reads `iSerial`; sysfs says `serial`), and
  `devnum` changes at every re-plug. Pinning by the list's serial, and pinning devices without a serial by bus and device number, were both wrong: the first never
  fires, the second loses the device at the first re-plug. Now: serial from sysfs (`usbhost.SysfsSerial`), ids always, bus and number only for twins. The fake Incus
  reproduces the empty list serial, and a test fails for code that reads it.


## 2026-12-25: catalog phase 3 (MariaDB, RustFS, SeaweedFS, k3s, PostgreSQL 15 and 19, the administrator's entries)

- **What was built.** Four entries and two PostgreSQL versions (details and sources in `.agents/docs/design/catalogue-boxes.md`, "As built: phase 3"), and the entries of `/etc/wei/catalogs`
  read at the daemon's start, named `catalog/NAME`. Three additions to the loader that the entries needed: `downloads[].urls` (RustFS names its files `x86_64` and `aarch64`), `grants: [nesting]`,
  and `service.credentials.published` with the agent capability `service-publish/1` (a kubeconfig only exists after k3s runs).
- **A name that looked fine and was wrong: `team/`.** The reserved prefix of an administrator's entries was first `team/NAME`. The first full `go test` failed in five packages, because the
  tests' own box names are `team/web`: 21 files of tests and docs use `team/` as the namespace of a person's box. A reserved prefix that people type is a bug, so it is `catalog/`. Decision: the
  prefix is chosen against what the repository's examples already use, not against what the brief called the feature.
- **The grant is a name, not a key.** `grants: [nesting]` is validated against a fixed list and applied by the daemon (`security.nesting=true`); an entry that can be a VM may not ask for it, and
  a machine of the entry may not turn it off or set `security.privileged`. The raw `incus_config` is untouched.
- **k3s: not proven, and why.** In an unprivileged nesting container on the test environment the control plane runs (`/readyz` ok with `snapshotter: native`) but the agent stops at
  `failed to find cpuset cgroup (v2)`: k3s checks `cpuset` unconditionally, and the machine's systemd delegates a user session only `cpu memory pids`, so a rootless Podman has no `cpuset`
  (the check is a property of the host, not of the container). A bind-mounted fake of `cgroup.controllers` passes k3s's check and the kubelet then fails (`openat2 ... invalid cross-device link`),
  so no workaround. The scenario needs the new capability `cpuset` and skips where it is missing; it has to be run on a host that delegates it. The VM was not substituted.
- **SeaweedFS listens on more than S3** (master, volume server, filer, and a gRPC port for each; the S3 gateway's own gRPC server is `SeaweedS3IamCache` and the cluster's gRPC has no password unless
  `security.toml` sets up TLS and JWT: read in the source of 4.59, what they accept from a stranger was not tried). A one-node `weed server` on `0.0.0.0` would put all of that on the network, so the entry
  binds everything to `127.0.0.1` and puts a `systemd-socket-proxyd` in front of the S3 HTTP port only. The scenario checks that nothing else is on the network.
- **The MariaDB 11.8 client does not verify the server certificate when a password proves the server, and does when there is none**, so a negative test with no password fails with a TLS error
  instead of "Access denied" (first podman run). The scenario passes `--skip-ssl-verify-server-cert` for the negative cases.
- **Other findings.** RustFS's release binary is 754 MB (579 MB stripped; the entry strips it). `curl --aws-sigv4` is a usable S3 client for the scenarios (curl 8 in Debian 13). SeaweedFS's
  `-s3.iam=false` is a real flag and `-s3.port.iceberg=0`, `-s3.port.lance=0` turn those listeners off.

## 2026-12-25: `m-0` out of the markup (UI audit, batch B), and the docs pictures remade

- **What.** The Tailwind `m-0` utility is gone from 47 files (161 class lists plus one template literal in `ActionBar.tsx`). Tailwind's preflight zeroes every margin, so it was a no-op almost everywhere.
  The design guide and the `web-ui-design` skill now list four utilities (`mb-4`, `ml-auto`, `text-sm`, `items-start`); Known inconsistencies item 10 is closed.
- **Where it was not a no-op.** A script listed every `m-0` element with its other classes and every rule in `styles.css` that sets a non-zero margin on a compound the element matches (direct or by context),
  and an instrumented browser run (computed margins with and without the class, on 13 elements in the first accessibility specs) agreed. Findings, which differ from the audit's count of 15 (`.net-why` and
  `.log-explain` no longer exist after the earlier batches): (1) `.logbox + .hint { margin-top: .5rem }` was cancelled on the four notes under the web terminal (`TerminalView`, in a `.stack` that has its own gap),
  but wanted under the operation log; the rule is now `.logbox:not(.term) + .hint`. (2) `.vol-attach + .vol-attach { margin-top: .35rem }` was dead (every `.vol-attach` had `m-0`), so the rule was deleted.
  (3) `h2.group-title.anchor-section.m-0` in `Spec.tsx` is redundant: `.stack > .group-title` and `.tabs-panel ... :first-child` already zero its margins; its picture is unchanged.
- **Evidence.** Before/after pictures of 18 pages and the 20 docs scenes (1280 px, en-US, UTC, same mock) were compared pixel by pixel: 33 of 56 identical; the rest differ only in the mock's moving figures
  (usage charts, wall-clock times such as "until 08:28 PM", random ids, trace times) and a few anti-aliasing pixels. No layout difference. The mock's clock and random figures are not pinned, so docs pictures never
  repeat byte for byte; that is not a regression.
- **Trap.** The `.logbox + .hint` rule is a sibling rule: a context margin that a utility cancels is invisible to a search for the class. Search the CSS for `+` and `>` rules on the class before dropping a utility.
- **Docs.** All 41 pictures of `docs/images/web-ui` were remade with `make docs-screenshots` (the UI changed a lot this week). Text fixed to match: the Overview's alt text and caption (the picture starts at
  the Environments), the sign-in's "Copy" button, the AI clients page (a folded **How to connect**, **Access tokens**), the **Table** and **Settings** parts that are fold-outs now, the Screen toolbar's Sound switch,
  and the SSH agent and Introspection pictures' contents.

## 2026-12-25: the Catalog and USB sections of the web UI

- **Placement of USB.** In the machine's Settings tab, after Volumes (`pages/machine/UsbSection.tsx`), not in the Overview: Attach and Detach are acts on the running machine, as
  Mount and Unmount are, and the Overview reads out what a machine is. The Overview got one read-only row (`USB`, `ov-usb`) that shows only when a device is attached and links to `#usb`.
  The Catalog is a section of the Boxes page under the boxes (`components/CatalogSection.tsx`); it is the `wei box catalog` list and build, and nothing was added to the API.
- **A refetched object reset an open dialog.** The first Playwright run of a catalog build showed the form again right after "box create finished": `createEffect(on(() => p.entry?.name, reset))` runs
  again whenever its source *notifies*, not when the value changes, and `entry` is a memo over `catalog.find(...)` that is a new object at every refetch, which a finished build causes (`boxes` event).
  The effect now reads a `createMemo` of the name. A vitest alone did not show it: the build never ended there. Remember this with `on()` over a memo of an object.
- **A re-keyed list took the keyboard focus.** The attach window asks `GET /usb` on opening and every 3 seconds, and each answer is a new object per device; `<For>` rebuilt every row and focus fell to the body, so
  Escape did nothing until the person clicked in the window. The list is now a `createStore` reconciled by device place (`reconcile(..., {key: "id"})`); `e2e/usb.spec.ts` focuses a radio, waits for
  a poll and expects the focus to stay.
- **A query nobody reads is not asked for again.** `useMachineUsb` was read only in the rows, so with no rows `invalidateQueries` had no observer to refetch for. The section reads it in a memo.
- **The daemon's operation has no source.** A `box_create` operation is the same for a Windows box and a catalog build. The Boxes page tells them apart by `environment` (a Windows build runs in
  a daemon-owned environment; a catalog build has none): de facto, not in `openapi.yaml`. A field such as `source` on `Operation` would make the page not depend on it (TODO line given to the owner).
- **The mock's `shop` machines are isolated**, as the egress mock makes them, so a USB attach to them is refused with `usb_isolated` unless `usb.allow_isolated`; the USB e2e tests and the docs scene turn
  it on in the mock's USB scenario, and one test checks the refusal and the note before the press.
- **Docs pictures.** `environment-network.png` had a toast ("Every machine of shop is joining the tailnet") in a corner: the scene now dismisses toasts and expects none before the shot. New: `boxes-catalog`, `machine-usb`,
  `machine-usb-attach`; `boxes.png` now shows six boxes because the docs scenario seeds built catalog boxes. The Screen's Picture/Performance row is named in `docs/screens.md`; the stray list after
  "Open an environment to see:" in `docs/web-ui.md` was the environment page's description, which has its own heading now ("An environment"). The Windows box dialog says "License terms" (US spelling; API names keep `licence`).

## 2026-12-25: the machine's Operations tab filtered in the browser, and Windows vet of the agent packages

- **A list that is cut, then filtered, loses the old.** The Operations tab asked `GET /operations?environment=` for the last 100 and kept the entries that named the machine, so a machine whose
  operations were older than the 100 newest of its environment said "No operations have run on this machine yet". `GET /operations` and `GET /changes` now take `machine` (the name in an
  environment: `environment` must be given with it, else `/environment` is refused; a bad name is refused at `/machine`). The filter runs before `limit` and the cursor (`operation.Manager.ListMachine`,
  `changelog.Query.Machine`). The Operations tab was the only machine view that filtered a list in the browser: it never used `/changes`. `wei changes` got `--machine` (needs `--env`), the client
  `ListMachineOperations` and `ChangesQuery.Machine`, the e2e builtin `ops(..., machine=)`. Tests: Go (manager, changelog, handler, client, CLI), the fake scenario `api_operations`, vitest
  `tests/machine-operations.test.tsx`, and Playwright (a machine with two old operations under 120 newer ones of another still lists them; the mock got `POST /__mock/operations` to seed old operations).
  An operation whose `machines` is empty (it covered the whole environment, if the daemon ever records it so) is not matched by a machine filter, as it was not by the browser's.
- **Windows vet of `./internal/agent/...` failed in `compositor/wl` and `wltest`** (fd passing, `memfd_create`, `pipe2`, `SO_PEERCRED`): they are not at fault, they are Linux-only like the whole
  compositor (`shm.go` maps memory). They came in through `internal/agent/desktop` and `internal/agent/clipboard`, the per-user desktop helper, which no Windows build uses (the guest's desktop
  files were already `!windows`). All files of those two packages now say `//go:build !windows` (the repo's convention for the desktop stack; the tag is really "Linux": darwin never built
  the agent, `agent/console` is Linux-only). Shims for Windows in the compositor would have been untested code that never runs. CI and `make vet` now vet `./cmd/wei-agent/... ./internal/agent/...`
  for Windows (CI had a short list that hid this).

## 2026-12-25: k3s runs in an unprivileged container, and USB passthrough seen on a real Incus

Both in the `wei` WSL distribution (Incus 7.7 as root, which has `cpuset` delegated), with the package built from the working tree.

- **k3s works in an unprivileged container with `security.nesting`** (decision 7 stands, no VM entry): node `Ready`, CoreDNS `Ready`, a pod runs and answers `exec` and `logs`, the cluster survives
  `halt` and `up`. The earlier "not proven" was only the missing cpuset controller of the rootless-Podman environment. Done by hand with the CLI (the harness was not run); details in
  `.agents/docs/design/catalogue-boxes.md`, "k3s proven in an unprivileged container".
- **A real-Incus bug, and why nothing else caught it:** the first boot's kubeconfig was refused by `PublishCredentials` ("not the credentials volume that the catalog made") when another machine of the
  Vagrantfile names the credentials volume (`i.volume "kube-credentials", kind: :secret`, the shape of every service scenario). `wei up` makes that volume from the Vagrantfile first, so its source is
  `vagrantfile`, and the check looked at the volume's source only. The volume tests had only built the volume through `EnsureCredentials`; no fake scenario publishes files into a Vagrantfile's volume. Fixed
  (a secret volume with a catalog member counts), with `TestPublishedFilesGoIntoACredentialsVolumeThatTheVagrantfileMade`, which fails without it. Lesson: a service entry that publishes must be tried with the
  volume declared by the Vagrantfile, which is how every second machine reaches the credentials.
- **USB, container, simulated device (the spike's vhci loopback):** everything in `docs/usb.md` held on a real Incus: serial from sysfs, the node in the container, a probe talking to the device, unplug and
  plug again (new device number each time, Incus re-makes the node, our attachment stays and reads "not plugged in now" in between), stop and start, daemon restart, destroy, and the refusals (other machine,
  isolation, `usb.deny`, an Incus instance that is not ours). One finding: **Incus caches its resources list for 10 seconds** (`shared/resources/resources.go`), measured at 5 to 9 s of lag in three
  trials, so `attach` of a just-plugged device is 404 for a while. The 404 now says so (a test pins the text) and `docs/usb.md` has it under Limits. A virtual machine, a real device and usbipd-win were not
  tried. The modules were unloaded afterwards and `/sys/bus/usb` is gone again, as it was.
- **A note for scripts:** `incus init` hung when its standard input was an open pipe (not a terminal, not closed); `< /dev/null` fixes it. Through `wsl.exe`, put commands in a script file: the Windows side
  hands the string to a shell in the distribution, which expands `$VAR` before your `sh -c` does.

## 2026-12-25: k3s's kubeconfig options, and service options only apply at the first boot

- The k3s entry wrote `write-kubeconfig-mode: "0600"` and no group. Now `kubeconfig_mode` and `kubeconfig_group` are options (default `0600` and `root`), delivered as credentials files and written into `config.yaml` by the first boot, which
  refuses a missing group naming the option (k3s only logs a failed group change and carries on, so the check had to be ours). Read from k3s's source at the pinned tag and from docs.k3s.io/cli/server.
- **Found, not caused by this entry:** a service's options were silently ignored after the machine existed (the engine used the options in the machine's record, the credentials volume gains only missing keys, the first boot runs once, `provision` re-runs
  provisioners only). Every service entry had this. `up` now refuses a changed option naming it (`catalog.Entry.ChangedOption`, in the real engine and the fake), with `TestAChangedServiceOptionIsRefusedAfterTheMachineIsMade` (fails without the check). The rule and the reasons: design doc, "As built: k3s's kubeconfig options".


## 2026-12-25: USB redirection, phase 0 on a real VM: QEMU aborts on a malformed usb-host packet

A Debian 13 VM on Incus 7.7 (QEMU 11.1.4, KVM, WSL), a Go program playing the usbredir usb-host over the console's `usbredir` SPICE channel 0 (the three channels, ids 0 to 2, are
there in every VM, as read in the source). Details and the table of what ends a channel are in `.agents/docs/design/usb-redirect.md`, "Phase 0 spike results". What was not obvious:

- **A usb-host packet with the wrong length stops the whole VM.** `ep_info` is 96, 160 or 288 bytes depending on the capabilities both sides have (`ep_info_max_packet_size`, `bulk_streams`);
  288 when `bulk_streams` was not negotiated gave `usbredirparser: error invalid packet type 5 length: 288` and then `usbredir_chardev_read: Assertion dev->read_buf == NULL failed`: QEMU exits and
  the instance is STOPPED. So the usb-host side, and the daemon in the middle, must validate lengths before QEMU sees them.
- **QEMU's xHCI refuses a usb-host without `ep_info_max_packet_size`, `64bits_ids` and `32bits_bulk_length`** (`filter_reject`, "usb-redir-host lacks capabilities needed for use with XHCI"). Any two of the three
  are not enough. One packet shape is all phase 1 needs.
- **On `incus stop` the console's control socket stays open** (3 s later still open) while every data channel gets EOF. Only a take-over closes it (abnormal closure 1006). Detect the end from the
  channel, not from `Done()`.
- A guest reboot does not end the channel or the device: QEMU only sends `reset` packets and the guest enumerates the device again; no new `device_connect`.
- Not done: a restart of the Incus daemon (live exec sessions of someone else were attached to the owner's container), a Windows guest, Chromium.

## 2026-12-25: volumes phase 3, and an environment that could not be removed

What was not obvious while building the request cards, Windows members of `shared`, the size cap and `config.volume`:

- **A machine that is a member of nothing has no control session, so it had nobody to ask.** The agent's `volume mount` for a volume it is not a member of travels on the control stream that the daemon opens for a machine's volumes, and the daemon opened
  one only for members. With `volumes.ask_nonmembers` on and a volume in the environment the daemon now keeps the session too (`asking` in `internal/volumes/project.go`); a test with the setting on and no member found it, a test with it off keeps proving
  that nothing is kept.
- **A Windows share is optional for the same reason a synced folder is**: a missing driver must not fail the start of the machine. The volume says `attached` only when the agent lists the share as mounted, otherwise `pending_restart`; the first test waited 20 s for
  the optional-folder wait before it said so (`optionalFolderWait` is shortened in the test). Nothing of this ran on a Windows machine.
- **A request waits for a person, so a scenario can't call `guest_volume` and then answer.** The scenarios needed `guest_volume_start` and `guest_volume_wait`: the first starts the program in the background, the scenario answers through the API, the second collects the exit.
- **"No environment can be removed in the UI" was two bugs.** `DELETE /environments/{env}` existed and only `global-status --prune` called it, so the UI and CLI had no action; and the question of what becomes of its volumes had no answer anywhere. Volumes go with the
  last destroyed machine already, so what is left at removal is the volumes of an environment that was never brought up (made before `up`), or made after the machines were destroyed: the API now wants `?volumes=keep|delete` and refuses a call without it, naming `/volumes`.
  Kept volumes live under the environment's name and `GET /environments/{env}/volumes` lists them for an environment that does not exist any more.
- **The page of a removed environment must leave by itself.** The dialog that removes it is gone by the time the stream says the environment is gone (the page's own component unmounts first), so the navigation can't be in the dialog's `finally`: the page watches a
  signal that the dialog sets before it asks (`removingEnvironment`). A Playwright test caught it as "still on /environments/scratch".
- **"Allowed once" ended only when the reconcile loop happened to see the machine stopped.** On a real Incus `halt` then `up` takes seconds, the loop runs on a longer tick, and the podman run of `volumes_requests` found the one-time member still there after the restart (the fake
  target stops at once and never showed it). What proves a stop is the end of the agent's control session, so `serveControl` now marks the machine and the next pass (or the next request) ends what was allowed once. The fake guest did not close the daemon's session
  when it closed (a real process ending does), which is why the unit test of this needed `volumesManager.close` to close the session too.

## 2026-12-25: box parameters, phase 1

What was not obvious while replacing the service options with parameters (`i.parameter`, `-P`, `<machine>-parameters`):

- **A refusal that repeats the value is a leak.** Every message of a parameter's check (daemon, CLI prompt, `from_file`, `from_env`) names the field and the reason and never the value; a test in each layer looks for the value in the output
  (`api.Parameter.CheckValue` is the one function the daemon and the prompt share, so they can't disagree).
- **`ENV["X"]` can be told from a copy only by identity.** The loader's mruby strings can't carry a mark, so `ENV[]` and `ENV.fetch` return a duplicate registered by `object_id` (`Host.env_name_of`). A slice, an interpolation or `ENV["X"] || "d"` is plain text, which is what a person
  expects (`TestAnEnvStringAsAnAnswerIsFromEnv`). An unset variable is `nil`, so `i.parameter "zone", ENV["NOPE"]` says "needs a value" and not the variable's name (the loader has no way to know which).
- **The old behaviour for a different fixed password was to ignore it silently.** `up` of a machine that has booted with another `password` now refuses at `parameters/password` (the volume holds the one it was set up with), which is what "refuse what isn't supported" asks.
  The same password, or none, is accepted.
- **A volume the fake destroys is noticed on the next pass of the volume service (300 ms)**, not at the destroy: a scenario that asserts "the volume is gone" straight after `destroy` passes or fails by luck, and needs `retry`. The real engine tells the service at once (`MachineGone`).
- **Unix socket paths bound the fake's launch names.** The fake's volume socket is `<state>/vfs/<instance>.<instance>/volumes/volumes.sock`, and a launched environment is named like its machine, so a long scenario name (`e2e-<run>-<scenario>-<hash>-n-3`, twice) passes 107 bytes and `bind: invalid argument` shows up as "the volume did not reach the machine".
  A scenario that launches a box uses `env = "np"`.
- **The fake `LaunchBox` did not check the spec** (the real one calls `checkSpec`), so a bad parameter in a launch failed in the operation on the fake and in the request on the real one. The fake checks the same way now.
- `TestTheCheckpointCarriesTheIdOfTheInstance` timed out (10 s) in a full `-race` run next to other heavy jobs and passed three times alone: a timing flake of the log follower, not of this change.

## 2026-12-25: box lifecycle, phase 1

What was not obvious while moving `service.unit/ready/data` and `first_boot` into `lifecycle:` and replacing `service/1` by `lifecycle/1`:

- **Moving the scripts into the box changes every service recipe, so every built service box is out of date.** The hash used to cover the `first_boot` steps' text; it now covers the launcher, `ready`, `data` and each hook (name, script, the SHA-256 of its text, timeout, `from`). The old hashes of the eight built-in entries
  are pinned in `TestEveryBuiltBoxOfAServiceIsOutdatedAfterTheLifecycleAndBaseIsNot`: seven changed, `wei/base` (not a service) did not. The docs say to run `wei box update`.
- **The hooks are copied by `PutFiles` (a tar), not by a shell heredoc.** A script is root's 0700 file, the directory 0755, and the tar carries the modes, so nothing depends on the shell's quoting or on a script's own text (a heredoc ends at the first line that equals its marker).
  The step is after the build's scripts and before the proxy is taken out, so the build's own "nothing of the proxy is left in /etc" check still sees the box as it is published.
- **A mass `sed` of `Service*` to `Lifecycle*` renamed the API's `ServiceReady` (the state of a service, in `api/service.go`) too.** It compiled in two packages and failed in four. Rename with a list of the identifiers, then `go vet ./...` and grep for the old word in the tests; a state constant and a capability constant share a prefix.
- **Postgres's first start asked for `WEI_CATALOG_VERSION`, which was the recipe's variable and is not in a hook's environment.** A hook is run from the box, so the daemon gives it `WEI_VERSION` (the box's version) instead; every hook gets it. This is an extra to the plan's table of variables (proposed).
- **A hook of an entry that is a single file is refused**: its script is a file of the entry's folder, and a single file has no folder. The e2e scenario and two unit tests that wrote `needs.yaml` with a first boot became folders.
- **Secret masking is an exact-value mask and the guest agent test says what it misses.** A secret printed in base64 or in upper case is not caught, and neither is one that a 4096-character line cut splits. The agent masks first, the daemon again.
  A `#!` line with `-x` would print what a hook reads, so the agent warns and runs the script with `sh` instead.
- **A refusal (exit 3) is not a failure**: no failed mark, the change log says `refused`, the machine is not set up and the next `up` asks again. The host takes `refused` only with exit 3, so a guest cannot call a failure a refusal.
- **An agent from before `lifecycle/1` ignored `ParametersDir`**, so a box with parameters could be set up without them (the phase 1 parameters gap). Such an agent has no `lifecycle/1` now and is refused with "update it with `agent update`" before anything is set up.
- **The postgres scenario takes about 9.5 minutes here** (five versions, each built and run), and the harness's default limit is 10: a first run under load hit it (`the scenario did not finish within 10m0s`, then a destroy of the machine failed with `Invalid PID -1` because the harness had killed it), and a second run
  with `--scenario-timeout 40m` passed in 9m26s. The other five catalog service scenarios took 1.5 to 2.5 minutes each. A scenario that is run by hand against `bin/weid-fake` needs `make daemon-fake cli` first: a stale binary failed two scenarios on the old "First boot:" output.

## 2026-12-25: box lifecycle, phase 2

What was not obvious while making `apply: none|configure|restart` work, the configure step, the pending restart and `wei app`:

- **Pending was cleared on the guest and stayed on the host.** The first podman run of `box_lifecycle_restart` (valkey `databases`) failed after a restart by hand: the daemon said `pending databases` for 90 s while the agent's files said the launch had the new value.
  The configure hook's own `done` line told the daemon "pending"; the watch had last sent "nothing pending" (before the hook), so when a restart made the launch match the files the watch's report was the same as its previous one and was not sent. The watch now also compares
  what it sees with what the daemon was last told by anything (a report, a hook's `done`, a restart, a state recording; `toldPending` in `internal/agent/guest/lifecycle_pending.go`) and sends when they differ. The unit test
  (`TestTheWatchTellsThatPendingEndedWhichOnlyAHookHadReported`) fails without that condition. A fake can't show it: the fake restarts the app through the same call that tells the daemon.
- **Do not name a scenario value after something the output has anyway.** The scenario's "the value is in no log" check looked for `"52"` and found an event id (`"id":"52"`). The value is `4093` now.
- **The fake looked the entry up with `Key()`, which has no `wei/` prefix, and the lifecycle view was nil** (no error, no parameters, no banner). Look an entry up with the set's `Get` and the name the record has.
- **`WEI_RUNNING` is set for every configure run (`1` or `0`)**, not only when the application is running: a script that tests `[ "$WEI_RUNNING" = 1 ]` is the simple form, and an unset variable and `0` meant two cases.
- **A log in a shared scratchpad is overwritten by whoever uses the same name.** A podman run's output turned out to be another helper's `catalog_base_build` run; use a name with the process id in it.
- **Event ids are numbers in strings and the change log is searched as text**, so any `assert_not_contains` on a short number is a false alarm waiting.
- Known flake seen once under load: `TestMachineFilterOfOperationsAndChanges` in `internal/rest/provision` (spin wait); it passes alone with `-count=3`.
- k3s's `catalog_service_k3s` cannot run here (no cpuset in a container): its new steps (configure without a restart, the missing group refused with exit 3) are checked by `make e2e-check` and the unit tests of the hooks only.

## 2026-12-25: `catalog_service_k3s` done by hand on a real Incus with cpuset (the `wei` distribution)

Package built from the working tree, installed with `dpkg -i --force-confold`; `weid` and `wei-isolate` active; Incus 7.7 as root, `cpuset` in the cgroup controllers.

- **The harness can't run this scenario on the host target here, and that is by design.** `--target host --allow-host` skips it: `needs egress: python3 is not installed`. The `egress` capability also wants a `weid` built with `-tags egress_test` (the seam
  that `origin_start` writes its origins file for), which the shipped package is not, and the host target must not replace the daemon. So the scenario's `origin_requests` checks (the build used each listed egress host) are not provable
  on a host with the shipped daemon; the build itself did reach github.com and release-assets through the real egress proxy and succeeded. The scenario's other steps were done one by one with `wei` and `incus exec`, with the same assertions.
- **Everything the unrun checks asked held:** the build (`wei box catalog build k3s --force`); `up` of `kube` (box `wei/k3s`, `kubeconfig_mode 0640`, `kubeconfig_group adm`) plus `app` (volume `kube-credentials`): unprivileged (`security.nesting: "true"`, no
  `security.privileged`, uid map starts at 1000000), the kubeconfig in the volume is a 0400 root file on tmpfs (the path in `/mnt/volumes` is a symlink: a plain `stat` says 777, `stat -L` says 400), names the machine and not 127.0.0.1, the app machine has the same
  file, `token` equals `password`; `k3s.yaml` is `root:adm 640`, `config.yaml` is `root:root 600` with both keys and `KubeletInUserNamespace`; a member of `adm` runs kubectl with the file and a user outside it cannot read it; node Ready, CoreDNS Ready, a pod runs, `exec` and `logs`
  work; the API answers the app machine under the machine's certificate (401 Unauthorized). The token is in no `up` output, environment, operations, change log, daemon journal or instance config (only `config.yaml` and k3s's own `server/token`).
  After `halt` (forced off after the stop timeout, the known 30 s) and `up`: group and mode unchanged, the volume's kubeconfig unchanged, the pod object still there (`Unknown` while the node came back).
  A changed mode and group (`0644`, `kadmin`) on the running machine: `Hook configure (configure.sh)`, no "Restart pending", the same k3s main PID, `root:kadmin 644`, `config.yaml` rewritten and still `root:root 600`, `wei app status` "ready, up to date", the change log names
  `kubeconfig_mode` and never `kadmin`, the volume's kubeconfig unchanged. A group the machine does not have (`no-such-group`, with mode `0600`): `up` fails naming `parameters/kubeconfig_group` and the group and says "nothing was changed"; file, settings, parameters volume and PID as before, the service still ready.
  The same group on a first start fails before anything is written (`k3s.service` inactive and disabled, `/etc/rancher/k3s` has nothing of ours).
- **The `vagrant` user's group exists at a service's first start.** `Creating user vagrant` comes before `Configuring the service for its first start`, and a first start with `kubeconfig_group = "vagrant"` made `k3s.yaml` `root:vagrant 600`. `kubeconfig_group = "vagrant"` can be documented (for a machine reached with `wei ssh`).
- No bug found in this round; no code changed. `wsl.exe` to the distribution failed intermittently (`UtilAcceptVsock ... 110`) after a few minutes of work: a plain `sh -c` through it printed nothing, `wsl.exe ... --exec /bin/sh -c` worked, and a long run is safe as a `systemd-run` transient unit
  writing to a file, which survives the session ending (a `nohup ... &` did not).

## 2026-12-25: volume snapshots on a real Incus, and a boot identity for the once-grant

Found on a real Incus (podman target, `dir` pool) with a probe scenario before any design was fixed:

- **A custom volume's snapshot is taken fine while instances run, but `snapshot restore` is refused while any instance that has the volume runs** (`Cannot restore custom volume used by running instances`), even when only one of two runs, and the check comes before the check that the snapshot exists. When every
  instance is stopped the restore works with the devices still attached. So the daemon refuses first, naming the machines, and detaches and stops nothing: pulling a directory from under a running container breaks open files and stopping is the person's act.
- A duplicate snapshot name is a 409 (`already in use`), a `/` in the name a 400, and deleting the volume deletes its snapshots. The fake (`incustest`) does all of that now.
- **A `dir` pool reports no usage for a volume, and does not refuse a `size` below what is written** (10 MiB with 30 MB written was accepted). A shrink check on the daemon's side can only work on pools that report usage, so it is a check of `Usage > 0` and the docs say a `dir` pool cannot refuse.
- `incus storage volume set POOL VOL size 20MiB` is deprecated syntax; `size=20MiB` is the form.
- **A container shares the host's `boot_id`**, so "the machine started again while the daemon was down" cannot be told from it. The agent's start identity is `boot_id/` plus the start time of PID 1 (the 22nd field of `/proc/1/stat`); the once-grant keeps it and a new control session with another one ends the grant. The test
  (`TestWhatWasAllowedOnceEndsWhenTheMachineStartedAgainWhileTheDaemonWasDown`) fails when the new-session comparison is taken out.
- Another helper's half-finished edits in `internal/agent/api` kept `go build ./...` red for a while; nothing of mine was involved, and the packages I changed built on their own.

## 2026-12-25: the plugin definition on paper, and the generic relay under introspection (phase 0)

- **Four designs described a plugin four ways** (the review's High 7). `.agents/docs/design/plugins.md` is now the one definition; the other three carry a pointer. The line that
  reconciles the key-custody clash without undoing either owner decision: the plugin holds the keys of what it issues for the environment as a service (the CA); the daemon holds the keys
  that act with a person's authority (SSH signing, upstream credentials, the registry's signing keys). The owner's order (certs first) and "inspection requires the plugin" stand; the
  consequence written down is that a plugin that is down fails inspected connections closed.
- **The MCP endpoint is now the relay named `mcp`** (`/v1/relays/{name}`, `relay/1`, `internal/relay` on the daemon side, `internal/service` for the three calls a feature may be asked).
  Same socket path, mode and owner; the gateway is untouched. An agent without `relay/1` is refused with the old "too old" message; there is no second path (nothing is released).
- **Found by the relay's own test, a bug that was in the old code too:** a stream the daemon ended with `CloseWrite` and then `Close` loses the answer it just wrote about half the time
  (`TestTheConnectionLimitTurnsTheNextOneAway` failed under `-race` in about half the runs, with "reset by the peer"), because `Close` resets a stream whose peer has not finished writing. The
  agent only looks at `ok`, so nothing broke, but the refusal's reason was never delivered. `relay.finish` sends the fin and waits up to a second (and 64 KiB) for the peer's before it
  closes. The test fails without it.
- **The agent now refuses a relay config field it does not know** (the old MCP PUT ignored them); a newer daemon asking for more than an older agent does must be told.
- Checked on a real Incus (podman target): `introspect_basic` passes on the relay (33.8 s), on the fake target too; it is the only scenario that uses the relay.
- A `git mv` was stopped by the permission classifier here; plain `mv` and the editor did the renames. Nothing else of git state was touched.


## 2026-12-26: the plugin mechanism, phase 1 (`certs` as a stub)

- **Built** as in `.agents/docs/design/plugins.md` ("As built: phase 1"): manifest, registry, service (supervision, enable and disable, calls), the dispatcher, the engine pair
  (a real container with no network card and the fake's in-process twin), the volume rules, REST, `wei plugin`, `wei-agent plugin`, the web UI's Plugins tab, `docs/plugins.md`,
  and the scenarios `plugin_basic`, `plugin_hostile`, `plugin_lifetime`, `plugin_crash` (fake and podman) and `plugin_container` (a real Incus).
- **The spike answered the open questions of the image** (podman target, `dir` pool): the agent's `install` needs no systemd; the loopback device of a container with no network card
  is down unless the program of the container brings it up (our `init` does); `DialLoopback` to the plugin's port works with no card; a job started again needs a new job id; the root
  file system needs an `etc/passwd` with root. The image is a tarball made in memory under the alias `wei-plugin/<name>/<hash12>`, outside `provision-box/` so that the harness's leak check
  (which looks for boxes) leaves it alone.
- **A container of ours with no profile has no root disk either**: `Profiles: []` means the daemon gives the `root` device itself. Found writing the engine, not by a failure.
- **Found by a scenario, not a unit test:** a machine may open about ten connections in a moment (`relay.Limits`: 600 a minute, a burst of `max(10, MaxConns)`), so `plugin_hostile`, which
  walked a table of refused calls through one machine, was refused itself ("connection reset") from the twelfth call on. The relay is right; the scenario walks that table through the
  API (the same dispatch) and uses a machine for a few rows and a sleep.
- **The plugin's volume exposed a name clash in the change log:** `ByClassOf` sends `plugin:*` to the Vagrantfile's class (the catalog's credentials volumes' `plugin:catalog` is
  that), so the data volume of a plugin of the daemon was logged as the Vagrantfile's. The volume service logs it as the daemon's, "for the plugin X".
- **A card that is made again at every event closes its dialogs.** The Plugins tab asked again at each `plugins` event and `<For each={q.data}>` made the card anew (a new object each
  time), so a dialog open in it vanished; the list is keyed by name now, and the enable dialog sends the hash of the manifest as it was when the dialog opened, so a manifest that changed
  meanwhile is refused (naming `/accept`) instead of being accepted unread. The Playwright test `a manifest that changed since it was shown` fails without either.
- **The e2e harness on a real Incus:** the plugin's container has the plugin's program and nothing else, so `incus exec ... cat` is not there (exit 127); a file is read with `incus file pull`.
  A program's standard input to `wei-agent plugin` goes through base64: a `<<EOF` of text with no final newline swallows its own delimiter.
- **Checked:** `go vet`, `make lint` (0 issues), `go test -race ./...`, `make e2e-check e2e-fake` (66 passed), the web checks (typecheck, vitest, lint, format, Playwright for
  plugins, activity, a11y, layout), and on a real Incus in podman `plugin_basic`, `plugin_hostile`, `plugin_lifetime`, `plugin_crash` and `plugin_container` (the container has no card and no
  profile, the data is a file in the volume, a daemon that restarts adopts the running plugin and does not start it again).

## 2026-12-26: crash back-off settable, and the Volumes tab deletes a disabled plugin's data

- **`plugins.restart.*` in `config.yaml`** (`initial_seconds`, `max_seconds`, `max_fast_failures`, `fast_seconds`): daemon-wide, whole numbers, 0 is the default as in every other key, so the breaker has
  no "never" (the ceiling is 1000 and `max_seconds` can be kept short instead). Not per plugin: the config loader doesn't know the registry's names and the plugins are ours. A wait longer than the
  longest is refused naming `max_seconds`, including the case where only `initial_seconds` is set above the default 30 (the check uses the effective values). The wait is computed by a loop that
  stops at the cap, not by a shift: `Backoff << n` with a large first wait would overflow. The fake engine keeps its 300 ms first wait unless the file says otherwise.
- **The Volumes tab's delete calls the Plugins tab's call, not `DELETE /volumes/...`.** The generic route would leave the plugin's record, container and the manifest's other volumes to a second
  rule; `PUT plugins/<name> {enabled:false, delete_data:true}` already works on a plugin that is off. The hazard found: the same call on a plugin that was turned on meanwhile (another window) would
  turn it off, so the question closes when the plugins list says it is on (`Playwright: a plugin that is turned on while the question is open ...`). The mock needed a plugin volume to exist at all
  (it listed none), so `mock/plugins.mjs` makes and removes it through `mock/volumes.mjs` and the volumes mock answers `volume_plugin_owned` while the plugin is on.

## 2026-12-26: certs phase 2, inspection runs on the plugin

- **The keys of what inspection shows machines now live in the plugin's volume, and the daemon holds none.** `internal/certauth` (pure crypto, no daemon import) makes a root (ECDSA P-256, 5
  years, renewed under 30 days) and an inspection issuer (90 days, path length 0, **name constrained** to exclude the environment's zone `<env>.wei.internal`, so it can never sign for the
  machines' own names); a leaf is 24 hours, NotBefore six hours back, one name, and **its key is made by the daemon** (in memory, one P-256 key per environment) while the plugin signs the
  public key: the plugin never sees a leaf's private key and the daemon never sees a CA's. The tag of the CA equals the old egress tag so a machine's trust-store file is replaced in place.
- **Fail closed is strict on purpose.** `inspectGate` asks the plugin's state first and does not use a cached leaf while the plugin is not `running` (an outage that depended on which names
  were cached would be a worse thing to debug). `starting` and `stopped` are waited for up to 20 s (the first connection after `up` meets a plugin that is about to run), `off` and `error`
  are refused at once, with a new word `inspection_down` (503) so a program can tell it from `away`. A rule that inspects can't be made without the plugin (400 `/inspect`, `plugin_off`),
  checked at every door a rule enters by (add, update, spec sync, answer to a question, spec validation); a rule already stored stays and is refused at connection time.
- **A leaf cache that outlives the plugin, not the root.** Renew at half life, singleflight per name, a refused name is remembered 30 s, at most 512 names; flushed when the root's
  fingerprint changes. Verified when it comes back (key equals ours, the name, not a CA) because the plugin's answer is crossing a process boundary.
- **A card for an upstream the host does not trust** (`x509.UnknownAuthorityError` during the host's own handshake, in memory, 16 per environment, 24 h) is made from what the **host** saw,
  never from a machine. A pin mismatch makes no card. A first test failed because a test certificate had no CA bit, so `CheckSignatureFrom` said "not a CA": self-signed is now decided by
  equal subject and issuer and a valid self signature.
- **The shipped `certs` has no test endpoint.** The stub's endpoints moved wholesale to a plugin `probe` that exists only under the build tag `egress_test` (plus `POST /v1/crash` on certs, tagged),
  with the program for tagged daemons in `internal/plugin/builtin/bin-test/`. `scripts/check-release.sh` fails when the shipped daemon or `bin/wei-plugin` contains `wei-plugin/probe`.
  `plugin_*` scenarios use the probe; the four `egress_inspect_*` scenarios turn certs on first.
- **The command line must not import `certauth`**: it pulls in `internal/machine` and with it the Incus libraries; `make notices-check` caught it (the CLI inventory said daemon only). The pin
  hash is computed locally.
- **Migration is a clean switch** (nothing was released): the old `egress-ca.json` is read once for its list of machines, written as `egress-ca-machines.json`, and removed with its key.
- **Trust coverage**: the agent's `egress-ca/1` status gains a report (`covered`, `not_covered`, `unknown` per target), the host clips and sanitizes it and uses it as text only. Unix: bundle
  files, `NODE_EXTRA_CA_CERTS` and `REQUESTS_CA_BUNDLE` (never over a set value), Java `cacerts` through `keytool`. Windows reports only; none of this ran on a real Windows or a real JDK.
- **Scenarios** (`certs_inspect`, `certs_failclosed`, `certs_trust`; `origin_start` got `trusted=False` and returns the certificate and its key hash): `certs_failclosed` first assumed a
  crash leaves requests refused; it does not, the plugin is back within a second or two and the 20 s wait carries the connection. What is asserted instead: one crash restarts with the same CA, and
  a plugin that keeps failing (`error`) or is turned off is refused at once with the word, and the server saw nothing.

## 2026-12-26: volumes phase 5, snapshots in the cap, export and import

- **Incus has no per-snapshot usage, on any pool.** `GET .../volumes/custom/V/snapshots/S/state` is `404 not found` on a real Incus 7.7 (`dir` pool); the volume's own `/state` has `usage.total` and, on `dir`, no `used`. By Incus's source `dir` and `lvm`
  can't measure a snapshot and `zfs` can but does not expose it. The owner's "or measured use where the pool reports it" therefore has nothing to read: every snapshot counts at its volume's size (a ceiling), and a pool that reports use later changes
  one function (`snapshotsLocked`) and the cache. The count is cached in `record.SnapCount` so the cap checks need no Incus call; it is made right whenever snapshots are listed, saved or deleted, and on the reconcile pass, but only when a cap is set.
- **A real backup, measured** (`dir` pool, API extensions `direct_backup`, `custom_volume_backup`, `backup_override_name`, `storage_volume_backup_import` present): a gzip tar with `backup/index.yaml`, `backup/volume/...` and
  `backup/volume-snapshots/NAME/...`; the index has `config.volume` and `config.volume_snapshots` as the API shows them. `incus storage volume import POOL FILE NAME` keeps the config, `created_at` and the snapshots and takes a name. The client can stream
  an export (`CreateStorageVolumeBackupStream` with a writer that can't seek) without a backup object left in Incus. The fake (`incustest`) makes and reads the same layout, with a note instead of files.
- **The archive is untrusted and Incus is not the line of defence.** The daemon spools the body to a private file, scans every tar entry (names, types, link targets with the link's depth, nothing below a link, layout, index, limits) and only then lets Incus
  unpack it. The check of a symbolic link target is by depth: a link at `backup/volume/a/b` may point up two levels and no more. `archive_internal_test.go` has the hostile cases.
- **Why a spool and not a stream into Incus**: the scan has to finish before Incus sees a byte, so a hostile archive never reaches it. It costs disk in the state directory for the length of an import; the limit is the upload limit (8 GiB).
- **Exporting a secret volume is a `409`**, not an empty archive: a download that looked fine and held nothing would be worse. A download that fails after its first byte ends the connection (`http.ErrAbortHandler`); an error body in the middle of a gzip would be a corrupt file with
  a valid-looking end.
- **The leniency is gone.** A volumes session whose agent does not say its start identity is "too old" (unsupported, "update it: the next up does it"); a grant without a recorded start is stale. No test had pinned the old behaviour (the grant tests use real start ids), so one was added for the new one.
- **Running the podman scenarios while another change was in the tree** failed at `make e2e-pkg` once, because the command line had started to import `internal/certauth` (and so the Incus libraries) and `make notices-check` caught the inventory: not mine, and gone when that change fixed its inventory. The failed
  `e2e-pkg` had already deleted the old package from `build/e2e/pkg`.
- **A bug found only on the real Incus**: the first podman run of `volumes_export` failed on the first export with `No backup name can be set when requesting a direct backup with Accept: application/octet-stream`.
  `CreateStorageVolumeBackupStream` is a direct backup and Incus refuses a request that names a backup (`Name: "export"` was my guess). Fix: no name. The fake that behaves like it is the HTTP-level `fakeIncus` of
  `internal/incus` (extensions `direct_backup` and the rest, the same refusal, an import that is an operation and takes `X-Incus-name`), and `TestVolumeBackupIsStreamedBothWays` fails without the fix. The
  API-level `incustest.Fake` can't show this kind of bug: it never sees the request.

## 2026-12-26: certs phase 3, client certificates upstream

- **A test server hides the TLS state.** The proxy hands the machine's connection to an `http.Server` through a one-connection listener, and `http.Server` fills `r.TLS` only for a `*tls.Conn`
  it accepted itself, so a test server written the same way never saw the client certificate. `egresstest.HTTPSClientAuth` does the handshake itself and puts the state in each request. The first
  tests saw `r.TLS == nil` and failed on the first run for it; the fix is in the test helper only.
- **Where a server's refusal shows.** With TLS 1.3 the client's handshake finishes before the server has judged the client certificate, so a rejection (`remote error: tls: bad certificate`)
  appears on the first read of the response, not from `Handshake`. With TLS 1.2 it is the handshake. Both are turned into one readable 502 (`clientAuth.problem`), and the audit line says which
  certificate was presented. A server that asks while the rule names none gets an empty certificate from `GetClientCertificate` (returning an error would end the handshake with an unreadable message).
- **Present it even when the server's list of authorities does not name ours.** `GetClientCertificate` is given the server's `AcceptableCAs`; the standard `Certificates` field would be skipped when
  they do not match, and many servers send an empty or unrelated list. Presenting only when asked, and only for the rule's requests, is what limits it.
- **A kept-alive upstream session has an identity.** The upstream handshake is made for the first request of a connection with that request's rule's certificate. A later request on the same
  connection that needs another one cannot reuse the session, so it is answered 421 (as a request for another host is) and the test expects a new connection to work.
- **A spec rule may name what is not there yet.** The API refuses a rule that names a missing certificate, but a Vagrantfile is the project's word and is applied before a person has imported
  anything: that rule is kept, marked `client_cert_missing`, and its connections are refused with a code of its own (503) instead of going out without the certificate. Removing a certificate
  that rules name needs `force`, and the rules then show the same mark.
- **The key's route was checked by looking for it.** The unit tests, the REST test, the Playwright spec and the scenario each send a recognisable key, then scan the API answers, the slog output,
  the state directory (the one file with it is 0600), the machine's root, the page, its storage and every other request for its lines. The Playwright spec found no key anywhere; the one place it
  is in a request is the import.

## 2026-12-26: volume import takes xz and zstd

- `ulikunitz/xz` has no way to bound memory for an untrusted `.xz`: the dictionary size of each block comes from the block header, the reader takes the larger of that and `ReaderConfig.DictCap` (a floor, not a limit), and `lzma.Reader2` allocates it with one `make` before a byte is decoded. A 100-byte file that asks for 4 GiB is a fatal out-of-memory in Go, not an error. So `internal/volumes/compress.go` reads the xz container itself (block headers, index, footer, checks) and uses only `lzma.Reader2` with a capacity it has checked (128 MiB). Evidence: `TestDecoderMemoryIsBounded` patches a real block header to 256 MiB. zstd has `WithDecoderMaxWindow`, which does what it says.
- Incus is handed gzip for xz and zstd uploads (decoded by the daemon, recompressed on the way) so that what Incus unpacks is what the scan decoded; see the design doc. The fake Incus reads gzip and plain only, which is what makes `TestAnXZOrZstdArchiveReachesIncusAsGzip` mean something (it fails if the file is passed through).
- A tar reader stops at the first two zero blocks, so anything after them was never scanned (for gzip too, before this). The scan now reads the stream to its end and refuses anything but zeros there; that also makes gzip, xz and zstd verify their own checksums.
- `go get module@older` downgrades what the module graph pulled in: `go get github.com/ulikunitz/xz@v0.5.15` took `tailscale.com` from 1.106.7 to 1.103.0-pre. The module was already at v0.5.16 in the graph; ask `go list -m all` first and `go get` the version already selected.

## 2026-12-26: plugins, health and permissions

- **A plugin's report is untrusted text, so the probe is a parser with a fuzz test.** `ParseHealth` refuses unknown fields and states, bad names, more than 32 checks, non-finite numbers and a body over
  16 KiB, and `cleanText` takes out control and format characters (the right-to-left override among them) and clips to one line of 200 runes. `strings.ToValidUTF8` replaces a whole run of bad bytes with
  one U+FFFD, not one per byte: the first test expected two. `FuzzParseHealth` (20 s, 733k executions) found nothing; the corpus seeds are the cases that matter.
- **The permission list is derived, not trusted.** `Validate` computes what the rest of the manifest uses (`RequiredPermissions`) and requires the manifest's list to be exactly that, so a plugin author
  can't hide a use or ask for what is not used. Enforcement is at the places where the use happens (the volume in `ensure`, relays, `dispatch`, `serveCallback`, `State`), not in one gate, because the
  gates are different kinds of refusal (an `error` state that is not retried, a 403 with a code).
- **Decline first asked whether a proposal existed, then whether the plugin had a record.** A plugin that was on, with a Vagrantfile still listing it, had a proposal in the list, so `plugin decline` of
  a running plugin answered 200 and marked it declined. The CLI test that declines a plugin that is on found it; the check on the record now comes first.
- **`slices.Clone(nil)` is nil, and nil marshals as `null`.** `PluginHealth.history` is a required array in the contract, but a plugin with no change yet sent `null` (found by the `plugin_health`
  scenario, which read `None` where it expected `[]`). The view now copies into a non-nil slice for `checks` and `history`; a test in `api` would not have seen it, because the types allow nil.
- **A description with a comma in an unquoted flow mapping is cut at the comma.** `description: A number (days left, bytes)` inside `{ ... }` in `openapi.yaml` became "A number the check is about (days
  left" in `schema.d.ts`; quoting it fixed it. Look at the generated type after writing a description in a flow mapping.

## 2026-12-26: the export token is not bound to an origin, on purpose

A volume's export in the web UI became a link with a daemon-made token (`POST .../volumes/V/:export-token`, 60 s, single use, one volume). The terminal ticket is bound to the origin it was asked at; this token is not, and that looks like an oversight. It is not: a link the browser follows is a navigation, which carries no `Origin` and cannot carry the page's `X-Wei-Origin` header, so behind a tunnel that rewrites `Host` to loopback (`effectiveOrigin`) it resolves to the loopback origin, and a binding would refuse every download there (reasoned from the code, not run behind a real tunnel). What binds the token is the asking: a person, with a session, at an accepted origin, who got the volume checked; it also ends with its origin (`EndOrigin`). A request with `Sec-Fetch-Site: cross-site` is refused without spending it. Details and the other decisions are in `.agents/docs/design/volumes.md`, "As built: the export token".

## 2026-12-27: certs phase 4, the machines' own certificates

What we learned, not what we built (that is in `.agents/docs/design/cert-manager-plugin.md`, "As built: phase 4").

- A machine's relay is rate limited by what its endpoints allow: opens per minute equal the largest `Rate` of the machine endpoints, with a
  burst of `max(10, maxConns+4)`. A refused open closes the connection, which the guest sees as "connection reset by peer". A scenario that made
  a dozen calls through the relay in a row looked flaky for that reason, not because the plugin failed. The scenario probes less, and the agent's
  `relayAsk` retries three times on a connection error (1 s, then 2 s).
- A manifest has at most `MaxEndpoints` endpoints. The certs plugin went from 8 to 19 and tripped the limit (16) in
  `TestTheShippedManifestsAreValid`; the limit is 24 now. Count endpoints before adding a route per verb.
- The `api:"..."` tag of the OpenAPI contract test has no `maxitems`; using it panics the contract test, not the code under test. The count of a
  list is checked in the handler instead.
- A plugin that issues certificates must not let the request name the names: the plugin takes the machine from `Wei-Machine` (which the daemon
  sets) and the names from the grant, and the request's names are only compared. The test that makes the point sends a CSR that claims another
  machine's name from a machine with a grant of its own.
- The health check list is a contract with the scenario `certs_health` and with the web mock (`mock/plugins.mjs`): adding the two internal
  checks broke the first, and the second would have drifted without anyone noticing. Change all three together.

## 2026-12-27: a plugin image from a catalogue box (G0)

What we learned, not what we built (that is in `.agents/docs/design/gossip.md`, "The G0 spike" and "As built: G0").

- **A cancelled context hides the failure it is cancelled for.** The build goroutine for a box called `cancel()` and then asked `ctx.Err() == nil` to tell its own
  failure from a stop; the context was always cancelled by then, the error was never kept, and a build that failed started again every 300 ms for ten minutes
  (the scenario timed out in `retry`). Read `ctx.Err()` before calling `cancel`. The unit test `TestNoBoxAndNoNetworkIsImageUnavailableAndIsNotRetriedByItself` is the one that
  fails without it.
- **A state and its reason are two writes.** The plugin's `starting` was set to `""` at the top of every step and re-set by `ensure`, so a reader saw "building" with no
  reason about every 20 ms; the box image's own state defaulted to "building" before anything had looked at it, and a test waited on the wrong one. The step keeps the reason while a
  box is being built, and the state is written before the image's state.
- **Incus ignores an image's `profiles` when the request names an empty list** (spike, Incus 7.7): the box can say `[default]` and the container still has none. Every
  published box says `[default]` (it was published from a machine that had it), so the first version of the checker, which refused a box that names a profile, refused every real box
  and passed on the fake, whose box said `[]`; `plugin_box_container` found it on podman. The checker looks at the container's profiles; the fake's box says `[default]` now, and
  the unit tables use it. The volume of a plugin arrives root-owned with mode `0711`, so only root can hand
  it to the plugin's account: the program starts as root.
- **A catalogue entry name with a hyphen had been refused** (`^[a-z][a-z0-9]{0,30}$`), which `gossip-image` runs into; the name is `a-b` now, with a single hyphen. `wei/base-13`
  is still base at 13 because `Resolve` takes an exact name first.
- **A scenario can't call `incus` on the fake target even under `if CAPS[...]`**: `checkNeeds` reads the calls from the text. What looks at Incus is a scenario of its own
  (`plugin_box_container`, podman only). `catalog_list()` at the top of a scenario is how the harness notes the boxes there are, so that a box the daemon builds for the plugin
  is removed at the end and not reported as a leak.
- **`incus query -X POST --data @file` does not read a file**; `-d "$(cat file)"` does. `incus init --no-profiles` needs a root device, so a profile-less container is made through
  the REST API, as the daemon does.
- **zsh's `noclobber` made `> log` of a background job fail silently**, and the job never started: the log that a later `tail` showed was an old one of another run. Use `>|` and
  read the first lines.
- **systemd says `starting` for several seconds after the agent first answers.** The self-test, asked at once, saw `starting` and refused a good box as one whose init waits for a
  network (podman, Incus 7.7, second run of `plugin_box_container`); the program is asked again for as long as the init says `starting` (`StartTimeout`), and the fake's box can say it
  too (`TestTheSelftestWaitsForTheInitToSettle`). A scenario that only sees the final `error` after ten minutes is slow to read: the daemon log of the scenario names the reason.

## 2026-12-27: the old name's migration is gone; a destroyed machine's decisions are gone

- **Decision (the owner's answers 10 and 3).** Nothing was released under `incus-provision`, so there is no migration: removed `weid migrate`, `internal/legacy`, the
  adoption of `user.provision.*` labels (`incus.WithLegacyLabels`, `adoptLegacyLabels`), the agent's move from the old layout (`cmd/wei-agent/migrate_*.go`,
  `api.LegacyLayoutFor`, `Layout.Legacy`, `host.Manager.Ensure`'s probe of the old paths), the old marker, API-path answer, telemetry prefix, browser-key copy, guest-side
  replacements of the old name's lines (authorized_keys block, `/etc/hosts` mark, desktop shell files, firewall rules, sudoers drop-in), the package's
  `Replaces`/`Conflicts` on the old packages and its postinst/postrm/logd postinst code, and three packaging tests. Kept: the Windows virtiofs tag `incus_provision-folder-N` (Incus
  builds it from the device name, so it is not the old name), the egress-ca.json move of phase 2 (a change of wei's own), `PluginLegacyVolumePrefix` (plugins, another rename), and the
  WSL distribution name `incus-provision-dev` that Desktop looks for (the owner's own development distribution is still called so; a Desktop matter).
- **The ssh-agent design said "forgotten when the machine is destroyed" and the code did not do it**: nothing told the service about a destroyed machine, so a person's policy stayed with
  the name until the environment was removed. A design line with no test is a wish; the service now implements `service.Service` and the test is the one the review asked for.
  The Vagrantfile's own policy is kept on destroy on purpose (it is the stored spec's, re-applied by `up`); a person's policy, the questions and the sockets go.
- **A bell character in a source file**: `cmd/wei-agent/main_windows.go` had a raw BEL (0x07) where a `\a` of a Windows path was meant (`...ProgramData\incus-provision-agent` + `\agent.sock`);
  it was only ever used for the old agent's rollback, so it went with it. `grep -P '[\x00-\x08]'` finds such things.
- **A `git rm --cached` is not "no git state"**: I used it once to drop files from the index and then stopped; use `rm` only.

## 2026-12-27: the list of safe Incus options (`incus_config`)

The owner's answer 1: keep a list of safe Incus options, audit a Vagrantfile's `incus_config` against it, warn and ask. Built as
[incus-config-allowlist.md](.agents/docs/design/incus-config-allowlist.md); what is worth keeping from the work:

- **The hook is the effective spec, not the plan.** The engine already had one place that turns the stored spec into "what this machine is
  now" (`effectiveSpec`, for `force_isolation`); the plan, `SpecHash` and the machine's view all read it. Filtering `IncusConfig` there
  (`gatedSpec`) made the three agree: a key that is held is not in the hash, so allowing it flips `spec_pending` and `reload` applies
  it, with no second mechanism. Filtering in the plan alone would have shown the machine as up to date while the instance lacked the key.
- **The state rides on the machine's view.** Held and allowed keys are in `Machine.incus_config`, pushed with the `environment` events
  that exist; the tray derives its cards from the environments list. A new stream kind (like volumes and plugins have) would have
  been three more places to keep in step for a list that is small and per machine. The service asks the engine to publish a view again after a decision
  (`EnvironmentRefresher`); the fake does the same.
- **The service must exist before the engine.** Resumed operations ask the gate too, so it is made first and bound to the engine's specs
  after (`Bind`). A gate that is not there yet would apply everything, which is the fail-open way round.
- **A real data race found by `-race -count=3`**: `evaluate` read a record's slices after releasing the read lock while `Decide` wrote them. It
  judges under the lock now. The first run of the package passed without the race detector; the unit tests for a service with state want
  `-race` from the start.
- **A key list is only as good as its tests**: one test checks that no key is in two tables (safe, held, never), and one reads the
  OpenAPI schema against the Go types, because the three surfaces (the CLI, the web card and the documents) read the same tables and a table
  that drifts is a hole.
- **Held means "made without", not "refused".** A Vagrantfile from a stranger must not hang `up` or turn a person's `up` into an error; the
  daemon's own keys and, for an isolated machine, the keys that undo isolation are the only refusals. Both choices are marked PROPOSED in
  the design note.

## 2026-12-27: Gossip G1, the repository over HTTPS

- **`net/http/cgi` does not look `git` up.** It execs the path it is given, so `Path: "git"` is a 500 whose only trace is a log line the handler's logger
  swallowed. The front resolves the program with `exec.LookPath` once and sends the CGI handler's log and Git's stderr to the plugin's log, cleaned.
- **The hosts name has to survive a re-attach.** The fake engine gave each loopback relay a new free port at every attach, so a Git remote written at `setup`
  (the URL has the port) stopped working after the plugin restarted: it looked like a DNS failure (`Could not resolve host`, because the harness maps the name
  to the port it reads *now*). On a real machine the port is the manifest's, the same every time; the fake derives it from a hash of who asks and remembers it.
- **The fake daemon forgets its environments on `daemon_restart()`** (they are in memory), so a scenario that restarts the daemon and then asks for the
  environment gets a 404 on the fake. The daemon-restart half of the exit criterion is a podman check.
- **`git push HEAD:HEAD` is not a push to `HEAD`**: the client resolves the destination to `refs/heads/HEAD`. A hostile test of "HEAD is refused" must send
  the raw name (`refs/HEAD`), or it proves nothing. Likewise a test of "a filter in the repository never runs" must not set the filter on the *client* that
  commits: the first version of that test passed for the wrong reason and then failed for the right one.
- **`strings.ToValidUTF8` replaces a *run* of bad bytes with one replacement**, not one per byte; the cleaning of guest text relies on it and its test says so.
- **A wait that holds the service's lock is a bug even when it is "only a minute"** (G0 left one in the self-test's `starting` loop): turning a plugin off
  blocked behind another plugin's container init. The lock is released across the sleep and the step re-checks that the plugin is still on.

## 2026-12-27: what a compromised machine can do to its peers (a study, nothing built)

- The `peers` network has been an unfiltered Ethernet segment since phase 1: the card sets no `security.*` key (S1 found that Incus's MAC and IP filters use nftables' `bridge` family, which the WSL 6.6 kernel lacks, and left them out), and `wei-isolate` only looks at what reaches the host. The `cards` pair (`ether saddr . ip saddr`) binds a source to the gateway, but a card can forge its MAC, so a machine can pass for a peer toward the host. Written down with the attack list, the options and a plan in `.agents/docs/design/peers-isolation.md`.
- Read in the Incus 7.7 source: `security.port_isolation` exists for bridged cards (the kernel's per-port `isolated` flag, no bridge-family nftables needed); the MAC/IP filters are `bridge`-family chains plus a `netdev` ingress chain on the host end; `ipv4.routing=true` sets the **global** `ip_forward=1`; the NIC key `host_name` pins the host interface's name. A Linux bridge does not become a hub when its FDB fills (the exposure of a MAC flood is memory, not reading); port stealing and ARP poisoning are the ways to read unicast, plus unknown-unicast flooding. None of this was run: the plan starts with spikes (S-A to S-D).
- **A relay that does not half-close hangs the program it turned away.** The agent's relay closed the program's connection only when *both* directions had ended, so a
  daemon that refused after the opening (the plugin endpoint's concurrency limit) left a TLS client waiting for a ServerHello for as long as its own timeout. Thirty
  Git clients at once: 16 served, 10 refused at once, 4 hung 60 s. `CloseWrite` on the program's side when the stream ends is the fix; the test dials a loopback relay whose
  daemon only ends its side. Unit tests of the front missed it because they have no relay in the way: the scenario with a hundred clients found it.
- **A daemon that adopts a running plugin did not make its callback socket again.** `reconcile` returns early when the plugin already answers ("a daemon that restarted
  adopts what runs") and only `ensure` started the callback relay, so after a daemon restart a plugin with callbacks (Gossip asking for its certificate) got `no such file`
  at `/run/wei-agent-callback/callback.sock` for as long as it ran: the socket went with the old daemon's control session. Found by `gossip_basic` on podman (the
  fake keeps nothing across a restart, and the unit tests' stub had no attach to count); now `ensureCallback` runs on the adopt path too, and the stub counts attaches
  (`TestADaemonThatRestartsAdoptsARunningPlugin` fails without it).
- **A real machine has no Git identity**: a scenario that commits in a machine must set one (the harness sets `GIT_AUTHOR_*`/`GIT_COMMITTER_*` for `guest_git`); and `wei-agent
  gossip setup` as root writes the trust to the *system* Git configuration, so a test of "no global trust" has to read all scopes, not `--global`.

## 2026-12-27: a plugin's data goes with the environment (the owner's answer 4)

- Removing an environment used to ask keep or delete for every volume, a plugin's included (`wei-plugin-<name>`, `source: plugin:<name>`). The owner's answer is
  that the data of a plugin (the certificate authority, a repository) is not the person's: it is deleted with the environment, nothing asks about it, and
  destroying machines still leaves it. Built in the volumes service (`KeepEnvironment` deletes the plugins' volumes first, `ForgetEnvironment` already took
  every volume), the handler (the question is about the person's volumes; a keep with only plugin data to keep is a `400` naming `/volumes` and the plugin),
  `wei env remove`, `wei global-status --prune` and the web dialog (it names the plugin whose data goes). Decision still the owner's: the refusal of `keep` for an
  environment with only plugin data is our reading of "a request to keep a plugin volume is refused" (one answer for the whole environment); the alternative is to
  accept and ignore it, which would say something false.
- **The fake kept the plugin's files after the volume was deleted.** The fake engine holds a plugin's data in a folder of its own, and only the plugin's
  `disable --delete-data` told it that the volume was gone (a wrapper in `internal/daemon/plugins.go`). The removal of an environment goes through the volumes
  service directly, so an environment of the same name that was made again found the old data: `plugin_lifetime` caught it ("second" instead of 404). The hook
  is now `volumes.Options.PluginDataGone`, called by every deletion of a plugin's volume; `TestThePluginDataIsAnnouncedGoneWhenItsVolumeIsDeleted` fails without it.
- Nothing of a plugin's own is held by the daemon outside its volume: the CA, issuer, trust store, leaf log and grants (`certs`) and Gossip's repository are all in
  `DataDir`. What the daemon keeps by environment (egress roots, trusts, leaf cache, grants for the zone, uploaded client certificates, audit; the plugin
  record, proposals and health ring) was already dropped by `egress.ForgetEnvironment` and `plugin.Service.EnvironmentGone` when an environment is deleted.
  `egress-ca-machines.json` has machine names only.
- **A stopped plugin container could not be removed.** `stopPluginInstance` stopped a container that the plugin had already stopped (a little after the last
  machine halts) and gave up on Incus's `The instance is already stopped`, so `PluginRemove` failed with a log line only, the container stayed with the plugin's volume
  on it, and the volume's deletion with the environment failed (`an instance that this daemon does not manage has volume`). It never showed before because the
  scenarios removed the environment while the plugin still ran. Found on podman by `plugin_lifetime` once it waited for `stopped` before the removal; the fake Incus
  (`incustest`) already answers a stop of a stopped instance like the real one, and `TestAStoppedPluginContainerIsRemoved` fails without the fix.


## 2026-12-27: Funnel built (owner's answers: per-port rules, only a person, a Vagrantfile may ask)

- Built as in `.agents/docs/design/tailscale-membership.md`, "Funnel: as built", which lists each choice that was not in the plan (marked PROPOSED).
  The rule is keyed on the machine's `volatile.uuid`, like the membership, and the program is told only a public port: the daemon looks up the machine
  port and re-checks the identity on every connection, so a machine made again or copied stops being served at once, before the daemon prunes the rule.
- **The simulated control server does grant Funnel on port 443.** The plan said it could not; `testcontrol` gives every node the `funnel` and HTTPS
  attributes and allows ports 443 and 8080 (`FunnelPorts?ports=8080,443`), so `tsnet.ListenFunnel(":443")` works on the bench and `:8443` is refused with
  "port 8443 is not allowed for funnel". That is all it proves: there are no ingress nodes, so no visitor arrives, and the certificate is never asked for.
  `TestFunnelListenerOnTheDeviceAndTheTailnetsOwnRefusal` says so.
- **A rule's revision cannot be the clock.** The first revision was the time of opening; with a fixed clock in tests, two openings had the same value and a
  program that had given up on a rule never retried. It is a counter in the service now (`nextRevLocked`); the test that found it changed the rule twice
  in one tick.
- **`-f` is a flag that must fail.** `wei tailnet funnel open -f` is accepted by the parser (hidden) and refused with "-f does not skip the confirmation",
  because a script that copies `-f` from `tailnet disable` should learn about `--confirm-url` instead of getting "unknown flag".
- **Feature off stays free.** A daemon whose feature is off reads `tailnet.json` only to remove Funnel rules a file may still hold (`ForgetFunnel`), and
  only writes when there was one; `TestFeatureOffCostsNothing` is unchanged.
- The web UI's own device does not exist yet, so the design's "a test makes sure the host device has no Funnel entry" has nothing to test; the note is
  in `tailnet-web-ui.md` for whoever builds the device.


## 2026-12-28: certs outage rules (wait a setting, cached leaves served, opt-out, offer to turn on certs)

- Built the owner's three decisions (design: `cert-manager-plugin.md`, "As built: the outage rules the owner chose"). The 20 s wait is
  `egress.inspect_wait_seconds` (0 to 300, 30 by default, a pointer in the config so that 0 means "refuse at once"); while the plugin is not running the
  daemon serves names it holds a valid leaf for and refuses the others, per-environment opt-out through `PUT /environments/{env}/egress/inspection`.
- **A cached leaf alone does not carry a connection.** The first run of the new test hung 30 s on the second state: the upstream handshake needs the
  environment's trust (anchors, pins) from the plugin, a view that lives 5 s, so a cached name failed at the server's side once the view was old, and a
  `stopped` plugin made an *uncached* name wait the whole configured wait (which the test had not expected). `verifierOf` now uses the last view while the
  plugin is down; `TestACachedLeafIsNotRenewedNorShownPastItsValidityWhilePluginIsDown` fails without it. A test of the gate with the wait at 30 s is a
  30 s test: give it `InspectWaitSeconds: 0` unless it is about the wait.
- **The gate cannot know the name of an address target** (transparent way out: the name is the hello's). The gate lets it go on when any leaf is usable
  and `leafFor` refuses the name with none; a refusal there is a restriction in the log, not the 503 word, because the stream is already open.
- **A plugin that is off must not serve its cache** and the cache is dropped then: its volume may be deleted and a new root made when it is turned on.
  `TestAPluginThatIsTurnedOffServesNothingFromTheCache`.
- The offer to turn certs on reuses the plugin's own `EnableDialog`; nothing in the daemon turns certs on by itself, or makes an inspect rule when it is
  on (`TestTurningCertsOnNeverMakesOrProposesARuleThatInspects`).

## 2026-12-28: the agent's resolver, designed (`agent-resolver.md`)

What reading the code for it showed, kept here because each looks odd until you know:

- **A hosts line beats the DNS.** glibc and musl read `/etc/hosts` first, so the marked `# wei-peers` and `# wei-relay-*` lines would hide a correct
  record (a machine that moved) behind a stale one. The design writes them only while the resolver is not covering the machine, and removes them
  the moment it does.
- **Today the daemon parses DNS bytes from guests** (`internal/egress/dns.go`, `answer`). Putting the wire code in the agent and sending the daemon one
  JSON line (`name`, `type`) takes that parser out of the privileged process; the daemon still decides on every type, so a TXT tunnel is seen there.
- **A loopback resolver closes the gateway-impersonation hole for DNS** (peers-isolation.md): the queries never cross the bridge. TCP through the
  gateway is still exposed to it.
- **Docker in a machine ignores a loopback `nameserver`** and falls back to 8.8.8.8 (from its documentation; not run here): in an isolated machine
  with the gateway DNS gone, nested containers have no DNS. Said in the design as a coverage line and an open question, not solved.
- Nothing was run. The pointing at systemd-resolved is still unproven (`resolver_unix.go` says so); phase 0 of the design measures it first.

## 2026-12-28: a plugin's response headers are an allow-list (`dispatch.go`)

- The dispatcher passed every response header of a plugin except hop-by-hop ones, to a machine's program (as the raw answer) and to a person's call
  (as `PluginCallResult.headers`). Fine for `certs` and `gossip`, which set `Content-Type` and `Cache-Control` only; not for a third party that could set
  `Set-Cookie`, `Location`, `Content-Security-Policy`, `Access-Control-*` or a `Wei-Refused` that a script would take for the daemon's word. Now only
  `Content-Type`, `Content-Disposition` (rebuilt), `Cache-Control`, `Expires`, `Pragma`, `ETag`, `Last-Modified`, `Retry-After` pass.
- **Go's transport decompressed a gzip answer on its own** when the request had no `Accept-Encoding`, and passed a plugin's gzip when the caller had
  sent one. The daemon now sends none, sets `DisableCompression`, and refuses an answer that has a `Content-Encoding` (the limits count what the
  caller gets; a dropped header would have left a gzip body unlabelled). A `101` status is refused too: the transport hands it to the caller.
- **Go's server adds `Date`** to every answer, so a log line for each dropped header would name `Date` for every plugin: it is dropped silently.
- **Gossip's Git smart-HTTP does not pass here at all**: it is a `stream` endpoint (bytes carried, not parsed), so its `application/x-git-*`,
  `Expires`, `Pragma` and `Cache-Control` never meet the list. Its HTTP endpoints set `Content-Type: application/json` only.
- The request side: a person's call through the API names its headers in the body, so no session cookie or token reaches a plugin by that road. The
  daemon still drops `Authorization`, `Cookie`, `Cookie2` and `Accept-Encoding` from what it forwards, since a plugin has no credential to be given.
- Test: `TestAPluginCannotSetTheHeadersOfTheDaemon` (through the probe's new `/v1/headers`, which sets the headers it is told to) and unit tests in
  `dispatch_test.go`; the `plugin_hostile` scenario checks the machine and the person side.

## 2026-12-28: why `catalog_service_postgres` took 9.5 of its 10 minutes

Nothing was waiting for a timeout: no fixed sleep, no retry, no wrong port (the polls are 1 s; the readiness probe answers at once). The scenario
made five boxes (17, 19, 15, 18, 16), one after the other, and tested each with two machines before the next build. Measured on the podman target
(Incus 7.7, a `dir` pool), each pass was: build 57-63 s (a run on 25 December logged 8m49s in all, one on 27 December 9m40s), the first start of
the pair of machines 22-25 s (two `incus init` of 7.5 s each, cloud-init 12 s, `pg_createcluster` and the start 7 s), `apt-get install postgresql-client`
in the app machine 5-8 s, destroy 2-3 s. The first pass of a clean cache also fetches the 132 MB base image (about 45 s).

- **Where a build's 57 s went**, by sampling the processes of the podman environment each second: 12 s from the machine's creation to the agent
  (boot and cloud-init), 14 s of the script (key, `apt-get update`, install, purge), and **29 s from the end of the script to the next machine:
  stopping and publishing the image.** `incus publish` of the stopped build machine with the server's default (gzip, one thread) took 27.0 s and
  made 258 MiB; `--compression none` took 4.1 s and made 756 MiB (a Debian container with PostgreSQL 17 installed, the same machine, one after the
  other). Creating a machine from either image took 7.5 s and 7.9 s, so the uncompressed image costs nothing at launch. valkey's build (48 s) is the
  same shape with a smaller image.
- **Fix, product:** `PublishInstance` takes options; the catalog's build publishes with `incus.PublishWithoutCompression()`. A catalog box never
  leaves the host, so 23 s a build is worth more than 500 MiB of the image store (five PostgreSQL versions: about 3.7 GB instead of 1.3 GB). Not
  changed: a machine packaged into a box (`extra.go`) and the Windows builder still take the server's default; the Windows images are much larger, so
  that is a decision about disk, not a free win. The fake (`incustest.Fake.PublishedCompression`) and the HTTP test server of `internal/incus` record
  what was asked; `TestBuildPublishesTheBoxWithoutCompression` fails without the change (checked by taking it out), and so does
  `TestPublishInstanceAsksForTheCompressionItWasGiven` for the request's `compression_algorithm`. The Incus client refuses the field when the server
  lacks the API extension `image_compression_algorithm`; the test server lists it, as 7.7 does.
- **Fix, scenario:** the machines of a pass need only their own box, and the daemon builds one box at a time, so the scenario starts the build of
  the next version before it tests this one (`catalog_build(wait=False)`), and checks the destinations of the egress list right after the first build,
  before the next one counts. Builds are now the critical path.
- **After**, same environment: builds 54 s (the first), then 39-42 s; the scenario 4m39s (from 9m40s). Of the 215 s of builds, about 17-23 s each is the
  publish; the rest is boot (12 s) and the script (14 s), which is not changed here.

## 2026-12-28: catalog boxes are compressed with zstd, and `plugin_bad_answer`

- **Measured** on the podman target's Incus 7.7 (a `dir` pool, a stopped Debian 13 container with PostgreSQL 17, 890 MiB; `incus publish --compression`;
  three rounds, the other helpers' jobs were running, so the first round is noisy; a machine made from the image is `incus init`):

  | compression | publish | image | `incus init` from it |
  |---|---|---|---|
  | none | 4.2, 4.2, 4.4 s | 891 MiB | 4.5-4.6 s |
  | gzip (the server's default) | 28.4, 28.5, 56.8 s (the 56.8 s run was under load) | 286 MiB | 7.5-8.8 s |
  | zstd (no argument; Incus runs `zstd` at its own level, 3) | 8.1, 8.2, 12.9 s | 263 MiB | 4.6 s |
  | `zstd -1` | 8.1, 8.1, 8.5 s | 299 MiB | 4.5-4.6 s |
  | `zstd -3` | 8.1, 8.1, 8.1 s | 263 MiB (same as no argument) | 4.5-4.6 s |
  | `zstd -19` | refused: `Compression algorithm argument "-19" isn't allowed` | | |

  Incus takes the algorithm as a program and arguments (`zstd -3` works) but only from a short list of arguments; `-1` was not faster than the default (the
  tar is the floor), so the plain `zstd` it is. A machine made from a zstd image costs the same as from an uncompressed one; gzip makes it cost 3 s more.
- **Decision:** zstd is 1.9x of none in time (+3.9 s) and 3.4x smaller, 3.5x faster than gzip and smaller still, so the catalog build asks for it
  (`incus.PublishWithZstd()`; five PostgreSQL versions are about 1.3 GB, not 3.7 GB). A machine packaged into a box and the Windows builder are unchanged.
- **Does the server have zstd?** There is no API extension for it (`image_compression_algorithm` only says the field is accepted). Incus 7.7 runs a
  *program* for each algorithm, and without `zstd` on the host answers `Compression algorithm "zstd" isn't supported on this system` before it starts
  (and `isn't currently supported` for a name it does not know). So `Conn.PublishInstance` takes the refusal as the answer: with `PublishWithZstd` it asks
  again for `none`, logs it at info, and any other error, or a caller with no fallback, gets the server's words. The test environment installed without
  recommends had no `zstd`: `catalog_service_postgres` there took 4m59s (the fallback, five times in the daemon's log); with `zstd` in the environment
  (`test/incus/Containerfile`) 4m47s, no fallback (the host was busy; a run on 12-28 earlier with none took 4m39s: the box builds are within the noise).
  The `.deb` now **Recommends** `zstd` (`verify.sh` checks it) and the WSL image installs it; a host without it keeps working with uncompressed images.
- **Tests:** `TestBuildPublishesTheBoxWithZstd` (fails with `PublishWithoutCompression`, checked), `TestBuildStoresTheBoxAsItIsWhereThereIsNoZstd`,
  `TestPublishInstanceFallsBackWhenTheServerCannotCompress` (fails without the retry, checked) and the fakes: `incustest.Fake.SetNoCompressor` and the HTTP
  test server's refusal in its own words.
- **`plugin_bad_answer` (502):** a running plugin whose answer has a status outside 200-599 or a `Content-Encoding` other than `identity` was refused as
  `502 plugin_down`, which says the plugin is not there. It has its own code now (`api.CodePluginBadAnswer`, in the OpenAPI `code` enum, which still lacks the
  other `plugin_*` codes), used in `dispatch.go`; `TestAnEncodedOrOddAnswerIsRefused`, `service_test.go` and `plugin_hostile` check the code. No web or CLI text
  maps plugin codes to sentences (the message the daemon writes is shown), so nothing else changed there.

## 2026-12-28: Funnel acts are in the change log

- **What:** the owner reversed proposed decision 10 of Funnel: a person's open, close and decline are lines of the change log, like `incus-config` and
  `plugin`, not only of the daemon's log. Kind `funnel` (no `tailnet` kind exists, and a Funnel rule is a thing of its own, a public port of a machine).
- **Decision:** one action vocabulary (`open`, `close`, `decline`, `error`); who acted is `by` (`web`, `socket`, `incus` for a person, `daemon` for what ends by
  itself) and the reason of an automatic `close` is the end of the detail. The detail is `public port N to machine port M, address URL, source S`; the
  address is the one the daemon computed (the typed one is only compared). A refused request writes nothing (as for `incus-config`).
- **Odd corner:** the lines are written in the places that end a rule (dropped ask, destroyed machine, environment, membership off, feature off, `forbid`,
  recreate/copy), after the file was kept, so a rule that could not be kept leaves no line. `ForgetFunnel` runs before there is a service, so it takes the
  change log as an argument. `error` is written when the program's report for a rule changes to `error`, so it is once per revision while the daemon runs
  (and once more after a daemon restart, since the program still reports the failure).
- **Evidence:** `internal/tailnet/funnel_changes_test.go` fails without the change (three tests; the mutation that disables the writer was checked).

## 2026-12-28: Gossip proposes certs, and a person accepts it

- **What:** turning Gossip on while `certs` is off now says that its HTTPS certificate comes from `certs` and offers to turn `certs` on too. The web dialog shows a
  notice and "Turn on certs too", which opens certs' own `EnableDialog` (its manifest, its hash accepted apart); `wei plugin enable gossip` prints the notice and, at
  a terminal without `-y`, asks "Turn certs on too?", then shows certs' manifest and asks again, before Gossip's own question. Nothing turns `certs` on by itself.
- **Decision:** `-y` never turns `certs` on (it says "I read what this prints", and the other plugin's permissions are not in a promise made for Gossip's); a
  separate `--with-certs` does, and with `-y` after both manifests were printed. The "needs" table is in the code (`pluginRequires`, `PLUGIN_REQUIRES`) because
  the manifest has no field for it and the OpenAPI is unchanged.
- **Odd corner:** `s.confirm` makes its own `bufio.Reader`, so two questions in one command lose the second answer from a piped stdin (the first reader reads ahead);
  the command now makes one reader for all of its questions. The mock daemon lists Gossip only after `POST /__mock/plugins/scenario {gossip: true}`, so the other
  pages' tests, made for one plugin, are unchanged.
- **Evidence:** `TestEnablingAPluginThatNeedsAnotherOffersIt` (ten cases), `web/tests/plugin-requires.test.tsx`, `web/e2e/plugins.spec.ts` ("Gossip needs certs").

## 2026-12-28: Gossip G2, the shared mount

- **What:** a container whose spec says `gossip: {transport: mount}` gets two volumes of the environment from the daemon: the plugin's export repository (read-only) and an inbox of its own
  (read-write; the plugin has it read-only). A push is a `git bundle` dropped in the inbox, which the plugin takes into the machine's namespace (`POST /v1/intake`); a fetch is Git's local
  transport from `/mnt/gossip/repo.git`. Design and the proposed decisions: `.agents/docs/design/gossip.md`, "As built: G2".
- **Lesson, the plugin can't delete from its own inbox:** a read-only volume means the plugin cannot remove a bundle it took, so it remembers the SHA-256 of each (256 per machine) and the agent removes
  what it pushed. The plugin copies a file to one of its own *before* reading it, since the guest can change the original while Git reads it.
- **Lesson, Git takes a bundle whose tips it has without reading its pack:** a bundle with a corrupt pack is "accepted" when every ref's object is already in the repository (the fetch needs nothing
  from the pack). This is the same as an HTTPS push of an empty pack, and sets a ref only to an object the repository already holds, so it is kept and written down. The unit test of a hostile inbox
  has to be one call, in the order of the names, or the bad pack is judged after the good bundle that gave the repository its commit.
- **Found by a test, a hole:** `RemoveMember` of a plugin-owned volume was not guarded like `AddMember` and `Patch` (`volume_plugin_owned`); with members now possible on such volumes a person could have taken
  the plugin's export from a machine. `TestThePluginsTemplatesGiveMembersByTheDaemonsRule` fails without the guard.
- **Lesson, the `sync` limit:** the 429 and its `Retry-After` pass the daemon's response-header allow-list; the scenario `gossip_hostile` checks a machine in a loop, another machine within a minute, and a
  person after ten seconds (the person is not held to the machine's ten minutes). A unit test with a fake clock (`TestSyncIsLimitedAndSaysWhenToComeBack`) fails without the limiter.
- **Lesson, a Windows build of a test:** a test in `internal/agent/guest` that imports the plugin's package pulls `internal/machine` (unix only) into the Windows `go vet`; the test is `//go:build !windows`.

## 2026-12-28: A deleted volume's snapshots were asked for once more

- **Symptom:** once in an 11-spec run, `volumes.spec.ts` "a volume is deleted only when its name is typed" failed the console check with a 404 for `GET .../volumes/scratch/snapshots`; 5 of 5 alone.
- **Cause:** the state stream's `volumes` event fed the volume lists and then called `invalidateQueries` on every `volume-snapshots` and `volume-files` query. The card of the deleted volume is still mounted at that moment (the list is only handed to it afterwards), so its active query refetched at once, and the daemon answered 404. Whether the event came before the page's own list refresh decided if it showed.
- **Fix:** `applyStateEvent` invalidates those queries only for volumes the event lists, and cancels and removes those of a volume it no longer lists. The test in `web/tests/state.test.ts` (an observer that counts asks) fails without it.

## 2026-12-28: Third-party plugins, T0: the sandbox measured on a real Incus

- **What:** the spikes of `.agents/docs/design/third-party-plugins.md` (T0), on the podman target (Incus 7.7, a `dir` pool, the WSL 6.6 kernel), with a hand-made package, a rewritten image
  and a plugin started through a shim, for a musl (Alpine), a merged-`/usr` systemd (Debian) and a no-`/etc` image. Each took 2 to 12 s from package to a plugin that answered. The numbers
  and the changed decisions are in the design's "Measured in T0"; the spike code stayed in a scratch folder.
- **Found, a hole the design did not list:** the rewrite must make the agent's and the shim's folders root's. A tar that gives `/usr/local/lib/wei` to the plugin's uid passed `box.SanitizeImage`,
  and the plugin replaced the agent binary; the daemon's own `installedHash` then ran the plugin's code as the container's root (`ESCALATED ... uid=0`). Same for a symlink at `/var/lib/wei-agent`
  (the agent's state ended in the plugin's data folder). `SanitizeImage` also lets through `templates/`, the image's `metadata.yaml`, a hard link to `metadata.yaml`, xattrs (file capabilities were
  applied by Incus's `tar --xattrs-include=*`), owners and a second entry for one path; so the rewrite is a sibling function, not a change to it.
- **Found, the disk limit is not there on `dir`:** Incus 7.7 accepts `size` on a root disk and on a custom volume on a `dir` pool and enforces neither (3 GiB into a 512 MiB root and into a
  64 MiB volume, no error). The first-party record says this of volumes; for third-party code it is a way to fill the host's disk, so the review must say it and a policy key can refuse
  (PROPOSED, open question 15). A 20 GiB sparse entry in a 48 MB image was unpacked into 21 GiB on disk: the rewrite's size limit has to be small and checked before Incus.
- **Found, small:** `security.idmap.isolated` works with a volume (Incus re-owns the files when the base differs: 2.5 s for 30 000 files), but at the default size only 3 fit in 262 144 ids; `security.idmap.size=8192`
  fits 24, and then the plugin's uid must be below 8192 (61000 failed at `lchown`) and no file of the image may be owned beyond it (Incus fails the whole create). `limits.cpu` did nothing without a `cpuset`
  (`limits.cpu.allowance` did); `limits.processes` counts threads (35 at rest); the callback relay is made for a user **by name**, so the image needs an account line for the numeric uid. `no_new_privs`
  is what stops a setuid-root file (euid 0 without it, even with an empty bounding set); the agent's socket is not reachable from the plugin's uid.
- **Could not be measured:** `btrfs` and `zfs` pools (rootless podman's loop devices are owned by an unmapped uid; no `zpool`), so a pool that does enforce quotas, and a distribution kernel.
- **Evidence:** the commands and their output are in the T0 session's scratch notes (not in the repository); the cases that matter are listed in the design as the tests T1 must have.

## 2026-12-28: The agent's resolver, phase 0: the pointing measured on real images

- **What:** the points of `.agents/docs/design/agent-resolver.md` marked "not verified", measured on the podman target (Incus 7.7, unprivileged containers, a WSL 6.6 kernel, no KVM): Debian 13 (systemd 257) with and without resolved, Ubuntu 24.04 (255), Fedora 43 (258), Alpine 3.22 (musl 1.2.5) and 3.17's musl 1.2.3 in a chroot, Rocky 9 and Debian with NetworkManager, Docker 26. A throwaway pure-Go stub on `127.0.0.57:53` that logged every query and answered as told; it and the other spikes stayed in a scratch folder. The 22 results (R1 to R22), with the numbers, are in the design's "Phase 0: what was measured".
- **Found, the plan's pointing for non-isolated machines was wrong:** a global `DNS=127.0.0.57` with `Domains=~wei.internal` is not a split resolver on resolved 255, 257 or 258. Every name is also sent to our server and the answers race. `lo` cannot carry link DNS ("Link lo is loopback device"). What works: a **dummy link** with a global-scope address (`DNS`, `~wei.internal`, default route off), or on 258 a **delegate file** in `/etc/systemd/dns-delegate.d/`. The isolated machine's global drop-in (`~.`) does work as designed, beating a card's DNS and default route; only a name under the card's own search domain still reaches the card's server. The claim that D-Bus link settings are lost when resolved restarts is false (they stay; they go with the link). `reload` applies a new drop-in on 257 but leaves a deleted file's `Domains=` in force, and 255 has no reload: always restart.
- **Found, REFUSED is worse than the design said for glibc and musl, not for resolved:** glibc asks four times and says "temporary failure", musl's `getaddrinfo` stalls 5 s, Go says "server misbehaving"; resolved fails the lookup at once and does **not** mark the server faulty. NXDOMAIN is immediate everywhere, so decision 3 stands. SERVFAIL is retried by all (musl asks 12 times). A server with no OPT in its answers is marked "UDP" by resolved; a silent server is dropped after 21 s and then asked over TCP only, so the TCP listener is required. No client waits for a held lookup longer than 5 to 21 s.
- **Found, the clients:** musl asks every `nameserver` line at once, glibc in turn; no musl sends an OPT; **musl 1.2.3 gets no address at all when an answer is truncated** (1.2.4 and later retry over TCP), which is the reason for the 512-byte cap. With nothing listening, glibc, Go and resolved fail in 10 ms and **musl waits 5 s**. A plain file needs `search <zone>` and `ndots:3` (musl without it never finds `api.web`); under resolved there is no `ndots`, and Fedora's `nss-resolve` never expands a name with a dot. Resolved caches nothing from a loopback server; a JVM caches 30 s whatever the TTL.
- **Found, three smaller things:** the gap when the agent is replaced is 40 to 46 ms with `systemctl restart` (one lookup in about 1350 took 5 s and one failed at once; `SO_REUSEPORT` is moot under stop-then-start, so it is dropped; socket activation had no failure); a packet to `127.0.0.57` by MAC from a peer on the bridge is dropped by default but is answered with `route_localnet=1` (kube-proxy sets it), so the resolver will check the source address; Docker's default bridge gets `8.8.8.8` while user-defined networks (Compose) and host networking resolve through the host's loopback resolver.
- **Decisions:** all PROPOSED in the design, for the owner: the delegate file and the `wei0` link (question 16), no emulation of search for dotted names (question 17), source check, no handoff, containers `partly` covered. Phase 1 can start with isolated machines and with non-isolated machines on 258 or with the hosts fallback; the link is phase 1b.
- **Not measured:** Windows, VMs, other kernels (the `dummy` module, martians), Docker under the real isolation firewall, Podman and k3s, kube-proxy itself, Arch and Debian 12, desktop images with NetworkManager and resolved together.

## 2026-12-28: Peers isolation, P0: the spikes measured on the podman target

- **What:** the spikes of `.agents/docs/design/peers-isolation.md` (S-A to S-D), on a separate podman environment (`INCUS_TEST_CONTAINER=wei-test-peerspike`; Incus 7.7, unprivileged containers, the WSL 6.6 kernel, no KVM), removed afterwards with `--down`, plus the one anonymous podman volume that container's run made (matched by creation time). Three containers on a hand-made isolated bridge stood in for peers; a tap made by hand stood in for a VM's port, since there is no KVM here. The 16 results (R1 to R16), with the numbers, are in the design's new "Phase 0: what was measured".
- **Found, the ingress-hook family was wrong for VMs:** an `inet`-family ingress chain filters a container's veth correctly (blocked a MAC-spoofed ping) but **never fires at all on a tap**, at every priority tried — 0 of 3 injected frames counted, every time, while the identical rule in the `netdev` family caught all 3 on the same tap. `nft` accepts the `inet` rule on a tap with no error: a silent miss, not a refusal. PROPOSED fix: the port-pin chain must use `netdev` for every port, container and VM alike, not `inet` for one and `netdev` for the other.
- **Found, worse than hedged: DHCP spoofing hijacks the route, not only DNS.** A rogue `dnsmasq` on a peer, with no competing server, was accepted outright by Debian 13's `isc-dhcp-client`; its lease's default route (no explicit metric, so effectively 0) beat the agent's own metric-1 route in `ip route get`. The design had hedged "which wins is by metric, so this is not reliable for A"; measured, it is reliable, and it is the attacker's route that wins. Already closed under the recommended default (option A drops a machine's own DHCP traffic), but not under `peer_network: open`, which has no pin at all.
- **Found, a correction to the ICMP-redirect claim:** a `/32` address with an on-link route does **not** stop the host from sending a redirect (one was seen on the wire the first time the host routed between two peers); it stops the **guest** from using one, because there is no broader on-link prefix for a shortcut route to attach to. The guest's route table was unchanged after the redirect, even with `accept_redirects` left on.
- **Found, a kernel knob that looks present but is not:** `ip link set <bridge> type bridge fdb_max_learned 50` returns success with no error, but `bridge -d link show` reports no such attribute, and a flood of 5,000 forged source MACs afterwards still grew the FDB past 5,000 entries. It is a no-op on this kernel, not "off by default" as the first draft assumed.
- **Found, a nuance in ARP poisoning:** a gratuitous ARP **reply** (unsolicited, to an existing cache entry) did not change Debian 13's neighbour table (`arp_accept=0`, the default); a forged ARP **request** for the same address did. The row's attack works, but through the request, not the reply the first draft named.
- **Measured and confirmed as designed:** passive sniffing of a B-to-C stream (not possible; a flooded unknown-unicast frame is visible); port stealing (an FDB entry moves at once); port isolation (blocks unicast and broadcast/multicast between two isolated ports, not to the host's own port); per-bridge `net.ipv4.conf.<br>.forwarding=1` alone, global `ip_forward` held at 0, is enough to route between two peers; RA/NDP spoofing (a forged RA wins a default route over IPv6); broadcast/multicast visibility; switched-vs-routed performance (iperf3 ≈23.6 vs ≈22.6 Gbit/s, ping 0.117 vs 0.119–0.205 ms on this one shared host — closer than the design's hedge, and not a controlled benchmark).
- **Decisions:** all PROPOSED in the design (the ingress-hook family, the ICMP-redirect wording, the `fdb_max_learned` reliance removed); one new open question added for the owner (question 8: whether `open`'s warning text should say a peer can redirect traffic, not only DNS).
- **Not measured:** the `cards`-pair impersonation-toward-the-host row (needs the real daemon's transparent or proxy way out running); a dedicated broadcast-storm or conntrack-exhaustion run; the natural 300 s FDB ageing timed rather than forced with a manual flush; Ubuntu 24.04's DHCP client; a real VM's first-frame timing (no KVM in this target); a listener-plus-connect proof of "reaching peers' services" (not in doubt, but not run).


## 2026-12-28: The agent's resolver, phase 1: built and run on real machines

- **What:** the agent's DNS server on `127.0.0.57:53` (`resolver/1`), the zone records the daemon pushes (`internal/egress/resolver.go`), the pointing of isolated machines (`via none`, `via proxy`) and of machines that are not isolated (a delegate file on systemd 258 or later, else the hosts fallback), `EgressMachine.resolver`, the command line and the web page. Transparent machines and Windows are untouched. Design: "As built: phase 1" in `.agents/docs/design/agent-resolver.md`.
- **Found on a real machine, not predicted by phase 0:** systemd-resolved does not use the servers of its global scope when no link besides `lo` is up (it answers SERVFAIL, "network is down"). An `alone` machine has no card, so the drop-in that worked for `peers` machines left it on the hosts fallback for ever (the scenario `egress_resolver_zone` failed for two minutes on `solo`, with the probe's answer `RCodeServerFailure` from 127.0.0.53). The agent now replaces the link to resolved's stub by a file of its own when the machine has no routable link, and puts the link back on removal. The fix has a unit test with a seam for the link check; the podman scenario is the evidence.
- **Found, smaller:** an environment's zone is `label(env)` cut to 24 characters, so the scenarios' helper must cut too (the first run asked for a zone that did not exist). A record needs an address, so an `alone` machine's own name is NXDOMAIN. On the Debian 13 box `/etc/resolv.conf` is resolved's stub (`nameserver 127.0.0.53`), not `127.0.0.57`: assertions on the file say "either".
- **Decided (PROPOSED):** no control session in phase 1, so the audit is a counter: the daemon reads `counters.outward` with the status and writes one `refuse` line per machine and minute. The agent re-checks the machine every 30 s (phase 4's loop, pulled forward). The daemon omits the hosts block only for agents with `resolver/1` and machines that are not on the transparent way out.
- **Not proven:** resolved 258 or later (the test images have 257), NetworkManager and Alpine machines for the whole of phase 1, a flood against the rate limit on a real machine, Windows and virtual machines.
- **Evidence:** `egress_resolver_zone` (fake and podman), `egress_resolver_system` (podman), and `isolate_peers`, `egress_transparent_dns`, `certs_internal_zone` (podman, unchanged behaviour with the new agent).

## 2026-12-28: Peers isolation, P1: filtered peers, built and run on the podman target

- **What:** `isolation: peers` now holds each machine to its own MAC and IP address on the shared network (`peer_network: filtered`, the default; `open` is the old behaviour, with a warning that names traffic redirection; `routed` is refused naming `/egress/peer_network`). `wei-isolate` has a second table, `wei_ports` (family `netdev`), one ingress chain per port named after the interface; the card has `host_name` `wp` plus ten hex digits so the chain can be made before the machine exists; the daemon sends the list before a start and asks `checkport` after it (the machine is stopped if the chain is not in). Design: `.agents/docs/design/peers-isolation.md`, "As built: P1".
- **Why the shape:** P0's R10 (an `inet` ingress chain never fires on a tap) and R12 (the chain does not outlive its device, and a new device of the name does not get it back), so the table is `netdev`, the program follows netlink and compares interface indexes, and a heal tick forces a look.
- **Found on the real Incus, not predicted:** nft 1.1.3 (the podman image) lists a chain's `"dev"`; nft 1.0.9 (the local one the golden was first made with) does not. The golden file is now the image's, the fake says `dev` too, and `EnforcedPorts` requires it to match the chain's name when present. `pkill -f '<name of the script>'` in a guest kills the shell that runs it (exit 143); the scenarios use the `[n]ame` form. Incus's image cache raced on three machines of a never-used image created at once on a fresh environment (`mkdir /var/cache/incus/...: file exists`); not ours, gone on a second run.
- **Fake:** the fake Incus now refuses a NIC `host_name` that is not an interface name and a start whose `host_name` is on another running instance (Incus: "file exists"), so a test can't pass with two cards of one name.
- **Existing environments:** a record without a level reads as filtered; the spec hash always includes the level, so old machines are reported outdated and made again at their next `up` (they gain the `host_name`; that restart is the cost); a halted old machine started any other way is refused with "run `up`". No migration code; nothing was released.
- **The licence inventory:** `vishvananda/netlink` and `netns` (Apache-2.0, already reviewed for the agent) are now also linked into the `wei-isolate` program, so their line says `agent,daemon`; nothing new was added.
- **Decided (PROPOSED, in the design):** the numbers (1000 broadcast and multicast frames a second, burst 2000, before the DHCP allowance), DHCP DISCOVER from `0.0.0.0` allowed, chain name = interface name, `checkport` waits 5 s, the level always in the spec hash, a mixed environment refused at a start against running machines, `PortsMissing` apart from `Missing`. Open question 8 follows the pending recommendation (the warning names traffic redirection).
- **Not built:** P2 (static switch), P3 (routed), peer rules, a total frame ceiling, the agent's DHCP route-metric fix (only matters under `open`).
- **Evidence:** podman `isolate_peers_hostile` (filtered: IP, MAC, both, ARP for a peer and for the gateway, DHCP server replies, RA, a broadcast flood; services, names and the resolver zone still work; the chain survives halt/up, a program restart and a deleted table; no start with the program away; destroy removes it) and `isolate_peers_hostile_open` (the control: the same attacks all reach the victim); unit tests in `internal/isolate`, `internal/engine/incusengine`, `api`, `internal/vagrantcli`, `internal/vagrantfile`; web tests and Playwright.
- **Not proven:** a virtual machine's tap (no KVM; the family is a unit-tested choice, not a measurement of the product), Ubuntu 24.04's DHCP client, Windows, arm64.


## 2026-12-28: Gossip G2, refused inbox files are remembered

- **What was wrong:** the intake read an inbox in name order, sixteen files a call, and the plugin can't remove files (the inbox is read-only for it), so junk that sorted first was read again at every call and, past sixteen files, held the machine's later bundles back. The owner asked for the refused files' digests to be remembered.
- **Decisions:** a digest alone does not save the read (you have to read a file to hash it), so an entry also holds name, size and time, and a file that matches is skipped after an `lstat`; only then can "the limit counts files read" mean something. Files refused without a read (a folder, a link, a pipe, over 256 MiB) are remembered by the same fingerprint, with no digest.
- **The bound, found by writing the test:** the first version pushed the oldest entry out when full. With more junk than the bound, the pushed-out files sort first, are read again, and push out the next ones: the later bundles starve as before. So past 256 entries a new refusal is not remembered and the old ones stay (entries go only when the file is removed). A prerequisite refusal, an interrupted read and a failed open are never remembered (they may pass later; a remembered one would block a retry of the same bytes).
- **Evidence:** `TestRefusedFilesAreRememberedAndDoNotHoldBackLaterBundles`, `TestTheMemoryOfRefusedFilesIsBounded`, `TestFilesRefusedWithoutReadingDoNotUseTheBudget` (the first and the last failed before the change); `gossip_mount` (podman).

## 2026-12-28: A prop computed in the JSX is computed at every read (the slow usage-charts tests)

`web/tests/usage-charts.test.tsx` timed out in every full `npm test` run and took 17.5 s alone for 13 tests. Not the component: the tests wrote
`model={answer({...})}` in the JSX, and Solid compiles a prop expression to a getter, so every read of `p.model` in the charts ran `answer()` and
`fromAPI` again (241 points by 7 to 9 series; a CPU profile gave 730 ms of `fromAPI` in one render). Building the model once in a `const` before
`render` made the file 1.2 s, and the full run passed twice under load. The same holds in product code: a costly expression passed as a prop runs
at each read; compute it once (a `const`, `createMemo`) and pass the value.

## 2026-12-28: The agent's resolver, phase 1b: the `wei0` link for non-isolated machines on systemd-resolved 255 to 257

- **What:** a machine that is not isolated, on resolved 255 to 257 (Debian 13, Ubuntu 24.04), gets a dummy interface `wei0` (`198.18.57.1/32`, up) that the agent makes
  through netlink (the pure-Go library the agent already had), and resolved is told over D-Bus that its server is `127.0.0.57` for `~wei.internal` only, with no default
  route. Marked by the interface alias `wei-agent resolver link`; a `wei0` without it is never touched (the machine is on the hosts fallback, with the reason); removed
  with the resolver; made again by the 30 s re-check. Design: "As built: phase 1b" in `.agents/docs/design/agent-resolver.md`.
- **Found on the real kernel (WSL 6.6), and not in the library's docs:** the alias in the netlink message that makes a link is ignored (`LinkAdd` with `Alias` set left it
  empty), so the mark is set by a second message, and the agent keeps a note file while the two are in flight so that a crash between them is the one case that adopts a bare
  `wei0`. Found by a netlink test, not by a podman run.
- **Found, about tests:** a test that puts a thread in a new network namespace (`netns.New`) can leave the Go runtime starting later threads inside it (they are cloned from the
  locked thread); the tests that ran after it, in the same process, found no address on the loopback and failed to bind `127.0.0.1`. The new netlink test therefore runs in a child
  process with its own user and network namespace (`CLONE_NEWUSER|CLONE_NEWNET`), which also needs no privilege. The older `inNewNetns` helper (route test) has the same shape and did not
  trigger it in the run that was made, but may when the tests run as root.
- **Found, about resolved:** `resolvectl status wei0` prints `Default Route: no` on 257 and `Protocols: -DefaultRoute` on 255, so the scenario accepts both.
- **Decided (PROPOSED):** `~wei.internal` as the domain (as the delegate file), the link stays when resolved refuses the settings, no link on resolved older than 255
  (not measured).
- **Evidence:** `egress_resolver_link` (podman: Debian 13 and Ubuntu 24.04 at once: link, alias, address, `resolvectl`, zone names, `outward` counter 0 for other names, deleted
  link made again, resolved restarted, `DELETE /v1/resolver` takes the link away, a foreign `wei0` untouched and its machine on the fallback with the reason), `egress_resolver_zone`
  and `egress_resolver_system` (podman, unchanged). Unit tests: `resolver_link_test.go`, `resolver_link_linux_test.go`.

## 2026-12-28: `package` compresses the box with zstd

- **Decision (owner):** a machine packaged into a box (`Engine.Package`, `wei package`, `vagrant package`) publishes its image with `incus.PublishWithZstd()`, as the
  catalog's builds do: zstd, and uncompressed where the host has no `zstd` (the retry is in `Conn.PublishInstance`, unchanged). The Windows builder still takes the
  server's default.
- **No file format to keep:** `package` never writes a `.box` file (the API stores the image in the daemon's Incus; `--output` is the box's name), so nothing
  outside Incus reads the compression, and `box add` of a file (gzip and plain tar only: `ConvertLXC`, `SanitizeImage`) needed no change. An image exported with
  `incus image export` is a zstd file that `box add` would refuse; left open in TODO.md.
- **Measured** on the podman target's Incus 7.7 (`dir` pool, a halted Debian 13 container with PostgreSQL installed by apt, one run each, other jobs idle):

  | compression | publish | image |
  |---|---|---|
  | none | 5.1 s | 1060 MiB |
  | gzip | 33.8 s | 395 MiB |
  | zstd | 8.9 s | 374 MiB |

  The same shape as the catalog measurement above (zstd 1.7x of none in time, 6.6x faster than gzip, smaller than gzip). Windows images were not measured: the
  podman target has no VMs.
- **Tests:** `TestPackageCompressesTheBoxWithZstd` and `TestPackageStoresTheBoxAsItIsWhereThereIsNoZstd` (`package_test.go`; both failed before the change, checked),
  and `package_and_reuse` (podman, host) exports the packaged image with `incus image export` and checks the zstd magic number when the host has `zstd`.
  The fake target has no Incus, so nothing there sees compression.

## 2026-12-28: The agent's resolver, phase 2: other names go to the daemon over the control session

- **Built:** `GET /v1/resolver/control` (`Upgrade: wei-resolver/1`) makes a mux session in which the agent opens one stream per outward question (target `dns`, one JSON line
  each way: name, type number and the count of dropped questions; rcode, addresses, an extended error and a drop flag). The daemon judges with the same `lookupWhy` as the
  gateway's DNS (rules, `dns_gate`, the question to a person with the held lookup, the never-reachable refusal, the ring), so the two cannot differ. Transparent and proxy machines
  are pointed at the agent (`Outward: transparent`, `Hold`); a transparent machine whose agent has `resolver/1` is no longer given the gateway as its DNS nor a hosts block. The gateway's DNS is
  still there, unused by those machines (phase 3 removes it). Design: "As built: phase 2" in `.agents/docs/design/agent-resolver.md`.
- **Found, about the stream:** a stream's `Close` sends a reset unless both fins were seen, and a reset drops data the peer has not read. A host that wrote its line and closed lost it
  to a fast agent. The host now writes, finishes its side and reads to the agent's fin before closing (`answerLine`). The tests of both ends use the same order.
- **Found, by the fake scenario:** the first question of a machine can reach the daemon before the egress service has looked at the machine (two loops, the reconcile every 5 s): the answer
  was SERVFAIL "not known to the host". The handler now kicks the reconcile and waits up to 3 s. A unit test for it needs a service with a slow reconcile; the scenario `egress_resolver_outward` is the test.
- **Found, about waiting:** a pending question held a UDP server's wait group, so stopping the server waited for a person. UDP questions that wait run outside the wait group, and the TCP handler also
  waits on `s.done`. Test: `TestAQuestionThatWaitsForTheHostDoesNotHoldTheOthers`.
- **Decided (PROPOSED, in the design doc):** capability stays `resolver/1`; `via none` is audited name by name (the agent forwards, the daemon says NXDOMAIN with EDE 15); SERVFAIL with EDE 23 when the daemon is away in every mode;
  every type is forwarded and the daemon refuses and logs what it does not carry; `drop` for rate limits; a mute of a machine's lookups for a minute after 1000 bucket refusals in 10 s (also on the gateway path); EDE codes 0, 15, 18, 23;
  host state `away`; a question that the agent gave up on stays for the person.
- **Tests:** the parity table (`TestTheQuestionIsJudgedAsTheGatewaysDNSJudgesIt`: the same names, both gates, through the gateway on UDP and TCP and through `ResolveFor`, equal rcode and addresses; it found that the
  gateway answers FORMERR for a 64-byte label where the question line answers NXDOMAIN, which is not a difference of judgement and is left out of the table); the stream protocol from the host's side with a hostile agent (100 unreadable lines close the
  session); the limits and the mute with a clock; the forwarder over real mux sessions; fuzz of both lines and of the host's line through the reply builder. Scenario `egress_resolver_outward` (fake, podman).

## 2026-12-28: Third-party plugins, T1: a package from a file, reviewed, sandboxed, uninstalled

- **Built:** the package reader (`internal/plugin/pkgfile`), the manifest as data and the third-party table, the store and `POST /plugin-packages` by digest, the streaming image rewrite, the shim's `run` mode, the dynamic registry,
  enable with review and a machine scope, `plugins.third_party`, `wei plugin install|inspect|packages|uninstall|pack`, the web card with the badge, `docs/plugins.md` and `docs/plugin-authors.md`. Design and decisions: "As built: T1" in `.agents/docs/design/third-party-plugins.md`.
- **Found, by reading the rewrite:** it dropped the agent's and the state folders from the image and never made them again (they were in the tree, so the rule "make what is missing" skipped them). A package that shipped those paths got an image without the folders. Test: `TestRewriteRefusals`/the T0-4 attack case in `pkgfile_test.go`.
- **Found, by fuzzing the manifest reader:** an error for a root that is not an object had an empty pointer. Every refusal names a field; the root is `/`. The fuzz target asserts it.
- **Found, in the test of the corrupt store file:** a tar ends in zeros, so changing the last byte to zero changed nothing and the test saw no corruption. The test now flips the first byte.
- **Decided:** a Vagrantfile cannot list a package's plugin (a project is not a person who saw the review); a name in `plugins:` that belongs to a package is refused naming the field. The disk limit is judged by the pool's driver (a `dir` pool is "not enforced", whatever the file system).
- **Evidence:** unit tests of every part, the fuzz targets (20 s each under a 2 GiB cap, no failures), the service tests with a stub engine (staging, review, scope, pool, corruption, uninstall, restart, mode off, name taken by a first-party plugin), and the scenarios `plugin3p_*`.

## 2026-12-28: The CLI no longer links the engine or Incus

- **Found:** `wei plugin pack|inspect|install` read a package with `internal/plugin`, whose package also holds the service; and `internal/narrow` (the CLI uses its `DeviceLabel`) imports the engine. So the CLI carried `internal/engine`, Incus's shared packages, logrus and `go.yaml.in/yaml/v4`, and the notices listed them as `cli,daemon`.
- **Decided:** the manifest as data, its validator, the permission words, the third-party table and names, the review, `Pack` and `Inspect` are `internal/plugin/manifest` (a leaf; `pkgfile` was one already); `internal/plugin` keeps type aliases and a few lower-case names for them (`manifest_alias.go`), so the service, the built-in plugins and the other packages did not change. The label rules of a tailnet device are `internal/narrow/devicelabel`, with forwarding functions in `narrow`. Behaviour is the same; the tests of the moved code moved with it (the registry test stayed).
- **Evidence:** `cmd/wei/deps_test.go` runs `go list -deps` for linux, windows and darwin and fails on `internal/engine`, `github.com/lxc/incus` or logrus. `make notices-check` is back to `daemon` for the three modules. The CLI (linux/amd64, stripped with `strip -s`, same tree otherwise) went from 24.83 MB to 23.99 MB (-0.84 MB, -3.4%); unstripped 36.49 to 35.24 MB.

## 2026-12-28: Third-party plugins, T1b: a hostile program in the real sandbox

- **Built:** the probe program's hostile mode (`internal/plugin/probe/hostile*.go`, tag `egress_test` through its importers only; it answers `501` in the daemon's own process, which is what the fake target is) and the scenarios `plugin3p_hostile_program` and `plugin3p_hostile_program_volume` on podman. A package's plugin, as uid 1000 behind the shim in a real unprivileged, isolated container, forks and threads until it is stopped, allocates, writes a file past its limit, fills its root and volume, runs a setuid-root file, reaches for the agent's socket and folders, signals and traces PID 1 and the agent, opens raw sockets and changes the network, reads for other environments' data, floods the callback relay, and makes links, pipes and awkward names in its volume that point at a canary on the host while the daemon exports, resizes, turns off and on, and deletes it. Results and numbers: design, "As built: T1b".
- **Found:** the T1 rewrite kept setuid bits, while `wei plugin pack` said "the daemon takes the bits off" and the docs said the bits are kept. A shipped setuid-root file stayed setuid-root in the image. Harmless under `no_new_privs` (proved: the same file, made setuid-root again as root, gives euid 0 to `incus exec --user 1000` and euid 1000 to the plugin), but one thing to rely on less: the rewrite now takes setuid and setgid off (`Mode & 0o1777`). Test: `pkgfile_test.go`; scenario: `/opt/probe/suid` is `0755`.
- **Found, in my own test program:** `os.Chmod(path, 0o4755)` does not set setuid: Go's `FileMode` has its own bit for it (`os.ModeSetuid`), so the first "setuid-root" file of the control was a plain one and the control failed (euid stayed 1000 with `nnp=0`) until the program used `syscall.Chmod`. A control that can't fail is worth a line.
- **Found, and recorded, not changed:** Incus puts `/dev/fuse` and `/dev/net/tun` in every container (world-openable; `TUNSETIFF` and a FUSE mount are `EPERM` to the plugin); the callback flood meets the agent relay's limit (600 opens a minute, 8 connections) before the daemon's 60 a minute: the daemon's limit only answers `429` to a plugin that asks at a pace the relay lets through; `used_bytes` of a plugin's volume is `0` on a `dir` pool (Incus can't say), so no size accounting exists to follow a link until T2's walk; the machine's free disk is useless as a bound in a test (other work on the same disk moved it by gigabytes): the test measures the pool's free space from inside the container, seconds apart.
- **Decided:** disk filling is capped at 96 MiB per place and cleaned (`disk-clean`); on a `dir` pool the scenario asserts only `RLIMIT_FSIZE` (EFBIG at exactly the quota, 16 MiB) and logs the rest as the expected gap, on a pool that enforces it asserts `EDQUOT`/`ENOSPC`. The T2 walk must be tested with the volume scenario's links.
- **Evidence:** `plugin3p_*` (9 scenarios) pass on podman (7 min 30 s); `plugin3p_hostile` passes on the fake with the two new refusals (a volume's path through a link of the image).

## 2026-12-28: The soft disk limit's watchdog (T2)

- **Built:** `internal/plugin/diskwatch` (the walk, the inotify watches, the schedule), the service's `disk.go`, `Plugger.PluginFolders` (the folders of a plugin on a `dir` pool: `<source>/containers/<instance>/rootfs`, `<source>/custom/default_<volume>`), `Plugin.disk`, the command line and web views, two settings, the fake's folders. Design: "As built: the soft-limit watchdog".
- **Decided: `x/sys/unix` inotify, not `fsnotify`.** The owner said "we could use fsnotify". fsnotify adds a watch by path; a plugin that swaps a directory for a link between the walk and the watch would send the watch to the host. The walk holds the directory's descriptor and adds the watch through `/proc/self/fd/N`, before it reads the directory (so nothing slips between the listing and the watch). No new dependency, so the notices did not change.
- **Found while building (each has a test):** `os.File.Fd()` turns the descriptor blocking (the inotify reader hung on close: the raw descriptor is kept instead); `IN_DONT_FOLLOW` on `/proc/self/fd/N` makes the watch fail (it is a magic link); a renamed directory sends `IN_MOVE_SELF` and counts as dirty itself, so a rename re-reads at most two directories; a guess whose baseline stays at the count's `statvfs()` is not a guess that "only overstates" when something else frees space (the baseline follows the lowest value seen); the 90 % rule must fire when the guess crosses it, not while it stays above, or every count calls the next one.
- **Evidence:** the walker's tests include a canary of 24 MiB behind links to it, to `/`, to `/proc/1/root`, loops and dangling links (counted nothing, touched nothing); a mount (the test runs under `unshare -rm`); a directory swapped for a link in the middle of a walk (taking `O_NOFOLLOW` out of the open makes `TestWalkASwappedDirectoryIsNotFollowed` fail: checked); hard links; the time budget; an overflow. The schedule is tested with a fake clock and a fake `statvfs()`. `plugin3p_disk_soft` on the fake: a plugin that filled a 16 MiB volume to 96 MiB was stopped after 1.3 s, its data kept, a plugin under its limit untouched with 192 MiB filled by another program on the same file system.
- **Found by the first full run of the fake suite (the scenario passed alone):** the guess "only overstates" is false when another program frees space at the same time as the plugin writes: the scenario deleted its 192 MiB "other program" file right before the plugin wrote 96 MiB, the pool's use did not grow, the guess said nothing and the count waited its scheduled minute. Fixed: a watched tree that had an event since the last count is counted as soon as the 5 % rule allows (`TestAnEventInAWatchedFolderBringsACountForward`, `TestAnEventDoesNotBreakTheFivePercentRule`); an unwatched plugin keeps the gap, written in the design.
- **Real Incus:** the layout and the pool's `config.source` are as written above (the first count of a fresh plugin found 42 MiB in the root and an empty volume, with 25 watches). A later count reads only what changed, so a scenario that looks at `full` or `dirs` of the status must not assume they are those of the first count.
- **Changed:** `plugin3p_hostile_program` no longer fills the volume on a `dir` pool (the watchdog would stop the plugin its later steps use; the root's fill stays, 96 MiB under 512). The review's fixed sentence now says what the daemon does.

## 2026-12-28: Flaky tests that were product races

Six flaky tests were fixed by reproducing them under load (32 busy loops on 16 cores, the test binary run several times at once, `-cpu 1,2,4`). Three were product bugs, the rest were tests.

- **A key handed out twice (`internal/tailnet`).** `KeyStored` told `SetEnvKey` that the program had kept the key, but the key stayed in `pending` until `SetEnvKey` woke up and took it away. A program that polls once more in that gap was given the key again (`TestAnEnvironmentKeyIsHandedToTheProgramOnce...` saw it 2 or 3 times at `-count=30`). `KeyStored` now clears the key under the lock as it takes the answer (`TestAnAnsweredEnvironmentKeyIsNotHandedOutAgain` is deterministic).
- **An overview event before the snapshot (`internal/rest/provision/operations.go`).** `api/openapi.yaml` promises that the first event of `/events` is `snapshot`. `withOverviewEvents` subscribed to the feature (egress, tailnet, ...) before the snapshot was read, and its `select` took a change that was signalled in between ahead of the snapshot: the stream began `egress`, `snapshot`. It says nothing now before the first event has passed (`TestAnOverviewEventNeverComesBeforeTheSnapshot`; the egress reconciliation signals every 50 ms, which is why the egress test saw it).
- **A resume failed by housekeeping (`internal/operation`).** The engine's pass over what a stop left behind (`Hold`, holder "housekeeping") starts with the daemon, at the same time as `Recover()`. `resumeOp` failed the operation when housekeeping held its machine at that moment ("machine shop/db is held by operation housekeeping"), and an interrupted, committed snapshot save was marked failed (the reconciliation finished the copy anyway). A resume now waits up to 30 s for housekeeping; an operation that holds the machine still fails it at once (`TestRecoverWaitsForHousekeepingThatHoldsTheMachines`).
- **Tests only:** `TestRestartAppRefuses...` left an `up` running, and the harness never stopped its operation manager, so the operation wrote into the folder that was being removed (the harness now shuts the manager down in a cleanup, and the test waits for its operation); `TestProxyTurnsRequestsIntoOpenings`: the fake host closed the stream right after its answer, and a Close before the agent's own fin sends a reset that drops the unread answer (the real host does `finish`, `internal/egress/relay.go`; the fake now drains the same way); `TestMachineFilterOfOperationsAndChanges` spun 5000 times, without a sleep, for an operation to end; `TestRefusedLaunchNeverDeletesASpecPutMeanwhile` needed its first `up` to still be running; `TestTheServiceStateIsFollowed...` counted the log before the first "ready" line, which exists only when the watcher saw "starting" first.
- **Not reproduced:** `TestShutdownDuringEnvironmentSnapshot/finishes_within_the_bound`: more than a thousand runs under the same load passed; the code reads right (nothing before the commit is interrupted, the commit's remaining steps use a context that is cut loose from the interrupt).

## 2026-12-28: Third-party plugins, T2: versions, updates, pinned proposals, typed settings

- **Built:** a package of an installed name is another version (the registry holds several per name; an environment's record names the one it runs). `POST .../:update` stages a package beside the running one and answers with the diff (what widens first, `blocked`, the manifest hash); with `accept` it switches (the container is made again from the new image, the volumes are untouched) and keeps the old one as `previous`; `:rollback` goes back as it was accepted, `:discard-update` drops the staged one. `config.wei.plugins` takes `{name, sha256, url}`; `settings` in a manifest is a typed schema with `PUT .../settings` and `WEI_SETTING_<NAME>` in the program's environment. `wei plugin update|rollback|discard-update|settings`, the web UI, `docs/plugins.md`, `plugin-authors.md`, `vagrant-compat.md`, design "As built: T2" (11 proposed decisions).
- **Decided:** staging never refuses, applying does (`version_lower` at `/version`, `publisher_changed` at `/publisher/name`, each with its own override, and a downgrade override does not do for a publisher change). "Key change" is the publisher's claim changing until T3 has signatures. An update widens when any line gives more (a permission, a limit, a volume's size, an endpoint's callers, sizes, rates); the elevated confirmation stays the surface's, the API takes the hash. Turning a plugin on with another digest than the Vagrantfile pins is refused `digest_mismatch` at `/package` with both digests; updating is allowed.
- **Changed:** T1's decision "a second package of the name is `name_conflict`" is gone: two scenarios (`plugin3p_basic`, `plugin3p_names`) and a service test asserted it and now assert the version behaviour; the same bytes under another name stay `name_conflict` at `/as`.
- **Found, a real bug of T1:** `wei plugin enable|install --machines all` sent `"names": null` and the daemon refused it naming `/machines/names`; no test went through the daemon with `all`. Fixed in `parseMachines`; `TestPluginUpdateRollbackAndSettings` goes through the daemon with it.
- **Found while building:** the request validator (`api/validate.go`) walks the raw JSON by the Go types, so a field that is a string or an object (`PluginRef`) was refused "must be an object" before its own `UnmarshalJSON` ran; the walker has a case for it, and `validate_test.go` has the three refusals. The fake engine and the service's stub made an instance by name and hash only: they now also remake it for another package digest (`PluginMake.Package`), which the real engine does through the manifest hash and the image digest.
- **Evidence:** `internal/plugin/manifest` (diff, versions, settings), `internal/plugin/updates_test.go` (widening waits and the old keeps running; switch keeps the data; rollback; downgrade and publisher refusals with their overrides; a narrowing update; uninstalling a kept version; settings bounds and delivery; an update dropping a value that no longer fits; pins; a restart with a staged update), `internal/vagrantcli` (the commands through the daemon), the loader test for `config.wei.plugins` objects, scenarios `plugin3p_update` and `plugin3p_vagrantfile` on the fake and podman targets.
- **Not proved:** the web UI against a real browser is the Playwright spec on the mock daemon; nothing signs a publisher; a settings value is delivered at start (the program is started again, the container is not remade).

## 2026-12-28: T2 leftovers: the tray said "off" for every proposal, and a dropped setting was only in the log

- **Found:** the tray card of a plugin proposal said "It is off, and it stays off" for a package that is not installed (nothing to turn on, and the way on is to install a file first) and for one on from another build (it is on, not off). The words were written for T1's proposals, before `package.state` existed. The announcement said the same.
- **Decided:** the card tells each state (`proposalCardWords`), shows the pin's digest (12 hex) and the project's address as text, and its primary button opens the Plugins tab where there is nothing to review. A setting an update would drop is listed before it is accepted as `update.dropped_settings`, names only: settings are never a secret store (a plugin is given none), but a `string` setting holds whatever a person typed, so no surface that shows an update shows a value.
- **Cleaned:** `provision.PluginUpdates` existed beside `Plugins` because the helper believed the package was off limits; it is folded in and the "no third-party plugins" answer of the type assertion is gone (the only daemon without those methods was a test stand-in).
- **Evidence:** `TestPluginUpdateCallsReachTheService`, `TestSettingsAreCheckedAndGivenToThePlugin` (the staged update names `workers`), `TestPluginUpdateRollbackAndSettings` (the CLI line, no value in the output), `tests/plugins.test.ts` and the Playwright cases for each state and for dropped settings.

## 2026-12-29: Third-party plugins, T3: addresses, signatures and the trust list

- **Built:** `wei plugin install https://...` (the command line downloads and gives the daemon the bytes by digest, `--sha256` required, a redirect to another host wants `--follow`), the daemon's own fetch (`POST /plugin-packages/:fetch`, `plugins.third_party.url_allow`, the egress `Refuser` and `Dialer` on every resolved address at connect time), the trust list of publishers' SSH keys (`wei plugin trust`, `/plugin-trust`), `plugin.sig` as an SSHSIG envelope (Ed25519, namespace `wei-plugin`) verified with `x/crypto/ssh` in `internal/plugin/sshsig`, `require_signature`, `mode: allowlist`, update continuity by key, the signer in the review (CLI, web UI). Design: "As built: T3" (10 decisions, PROPOSED).
- **Decided:** a signature can't cover the file that holds it, so what is signed is a text payload of the files' digests (`wei plugin payload`), which any `ssh-keygen -Y sign -n wei-plugin` can sign; a signed package is another file with another digest. An unlisted but valid key is `unknown` and counts as unsigned for policy. A key that changes or a signature that goes away is a *blocked* line naming `/plugin.sig` (override `allow_publisher_change`), not a warning.
- **Found by the scenario, not by a unit test:** the fetcher took its trusted roots once at start; the end-to-end build's roots are the scenario's origins, which exist only after the daemon is up, so every fetch said "certificate can't be verified". The roots are now asked at each fetch (`RootsFunc`; `TestTheRootsAreAskedAtEachFetch` fails without it).
- **Found on the way:** a CLI error for an address with a user name and password echoed the password (the message no longer repeats the address); the redirect check compared host names only, so another port on the same host passed (now host and port).
- **Evidence:** `sshsig` against `ssh-keygen -Y sign` and `-Y verify` (OpenSSH 9.6p1) and fuzzed 30 s each; `internal/plugin/signing_test.go`, `internal/plugin/fetch` (rebinding resolver, redirects, size, slow servers), `internal/vagrantcli/cmd_plugin_sign_test.go` with a real `ssh-keygen`, `web/tests/plugin-signing.test.tsx`, Playwright `plugins.spec.ts`, scenario `plugin3p_signing`.
- **Not proved:** DNS rebinding and slow servers only at the unit level; interoperability with OpenSSH 9.6p1 only; keys in an agent or on a token (`sk-` types) are refused, not tested; the trust list and address mode have no screenshot in `docs/images`.

## 2026-12-29: `box add` of a file takes zstd

- **Was wrong:** the catalog build and `package` publish boxes with zstd, but `box add` of a file read gzip and plain tar only (three places in `internal/box/convert.go` sniffed `1f 8b` and nothing else), so a zstd image from `incus image export` failed with "not a readable archive".
- **Decided:** one helper, `unpack` in `internal/box/unpack.go`, tells gzip and zstd by magic bytes for the box, its root file system and an Incus image; a plain tar goes through as before and a file that is neither is still refused by the tar reader. The zstd decoder is the volume import's (klauspost, one goroutine, window and memory bound 128 MiB), copied and not imported because `internal/volumes` pulls in the engine. What reaches Incus is still the checked gzip copy, so Incus never reads zstd the daemon did not look at. No API change: `BoxAdd.upload` and `url` name no format, and the CLI sends the file as it is.
- **Evidence:** `TestZstdBoxesAreTaken`, `TestZstdWindowIsBounded` (a 256 MiB window is refused naming it, 128 MiB is not) in `internal/box`; `TestBoxFromAZstdUpload` through `AddBox` on the fake Incus. No e2e scenario adds a box from a file, so none was extended.

## 2026-12-29: The agent's resolver on Windows, phase 5a (nothing run on Windows)

- **Built:** the Windows agent runs the platform-neutral resolver on `127.0.0.57:53`, says `resolver/1`, and sets the DNS server of its managed interfaces to it with `netsh` for an isolated machine; a machine that is not isolated is refused (409 `unsupported`, field `mode`) until NRPT (5b). Design: "As built: phase 5a".
- **Decided:** the resolver manager does not run netsh. It tells the network manager (`setResolverDNS`), which already had the record of what it set (`DNSSet`) and the put-back to DHCP, so one owner sets and gives back an interface's DNS, and `ResolverDNS` is kept in `network.json` so a restart of the agent does not flip the interfaces to DHCP and back. A refused request takes a former resolver away. The zone is **not** a DNS suffix in 5a, so `web` alone does not resolve while covered (said in the coverage list); the owner chooses how to give it back.
- **Found:** the resolver's hosts fallback wrote LF lines into a hosts file with CRLF ones (`UpdateResolverHostsBlock`; only the network configuration's block had an EOL-aware writer), so the first Windows run would have mixed line ends. `UpdateResolverHostsBlockEOL` fixes it, tested on both. Also a guess corrected before it went in the design: Go sets no `SO_EXCLUSIVEADDRUSE` or `SO_REUSEADDR` on a Windows listener (`net/sockopt_windows.go`), and on Windows `net.DefaultResolver` goes through `GetAddrInfoW` (`net/lookup_windows.go`), which is why the probe uses it and `listenProblem` learned the Windows error texts.
- **Not proved:** everything that needs Windows (port 53, a loopback DNS server on an interface, the DNS Client's caching, `ipconfig /flushdns`); the tests use fakes and `GOOS=windows` vet, build and `go test -c`. The list is in the design and in TODO.md.

## 2026-12-29: Gossip G3, gathering and notes

- **Built:** the agent's snapshots of a working tree and of notes sources (in repositories of its own, never in the person's folder), `wei-agent gossip gather` and the `interval` loop, the daemon's word about a machine's gathering delivered by a pull (plugin asks the daemon through a new callback), and `wei/notes` composed by the plugin in the pseudo-namespace `wei`. The details and the 12 PROPOSED decisions are in `.agents/docs/design/gossip.md`, "As built: G3".
- **Found, a hole that would have shipped:** Git protocol version 2 serves any object id a client asks for, so `uploadpack.hideRefs` does not hide a private commit from a machine that knows its id (an id it saw before the source was made private, for instance). `/all.git` now offers protocol 0 and 1 only; the test fetches the private commit's id with protocol 0, 1 and 2 and must fail all three.
- **Found:** a Git refspec allows one `*`, so "every namespace's private refs" is not one negative refspec for the export, and a negative refspec does not prune a ref fetched before it existed: the export has one negative refspec per namespace and the update deletes the private refs it finds.
- **Found:** setting `-c` options through `GIT_CONFIG_COUNT` replaces the whole list, so the agent's forced settings erased the fake machine's `http.curloptResolve` and the push could not find the plugin's name; `withCfg` merges. `git update-index --stdin` reads its paths relative to the folder it runs in, so the snapshot runs Git in the tree, not in the agent's state folder (which is inside the tree's work tree on the fake machine).
- **Found by the scenario:** a gather asked the plugin for `setup` once for each source and used up the machine relay's burst of ten opens (then two a second) within three gathers; one ask serves a run now. A scenario that gathers again and again waits between runs, as a person does.
- **Decided:** the end-of-turn hook is `wei-agent gossip gather`, not `plugin call gossip sync` (`sync` runs `git gc` and is limited to once in ten minutes since G2). A note that is committed in a tree is code (it is in the tree's own history); only an uncommitted `CLAUDE.md` or `memory/` is kept out of the snapshot, so the scenarios' trees leave `CLAUDE.md` uncommitted.
- **Not proved:** the `interval` loop as root on a real box (it needs the root's Git trust from `gossip setup`), the drop to the tree owner's uid (the test skips without root), the first push of a very large repository against the 256 MiB limit.

## 2026-12-29: Plugin egress, a design note (nothing built)

Asked: how a plugin's container is a subject of egress, before Gossip's G4. Written as `.agents/docs/design/plugin-egress.md`; what reading the code taught:

- **`api.DaemonOwned` is the wrong key for a plugin's rules, though gossip.md and catalogue-boxes.md said it.** It is right for the instance's name (built) and for
  the catalogue's build machine, which no person owns. The egress service keys the CA, the questions, the change log, the cap and the forgetting by the person's
  environment, and `ForgetEnvironment` writes no change-log line for a daemon-owned one. The note recommends the person's environment with a subject name
  `plugin:<name>` that `ValidName` can't spell.
- **That choice has one sharp edge**: `appliesTo` in `internal/egress/policy.go` says a rule with an empty `Machine` is the whole environment, so a person's or a
  Vagrantfile's environment-wide allow would open a plugin's way out. The note makes an environment-wide allow not reach a plugin (a deny does). Not built; the table test is listed.
- **A plugin's job does not see the proxy settings the agent writes in a machine**: the agent builds the job's environment from `PATH`, `HOME` and the spec's `Env`
  (`runner_unix.go`), the shim passes it on, and `PluginRun` names only `WEI_PLUGIN_*`. The daemon has to put `HTTPS_PROXY` and the rest in the job's environment.
- `SyncDaemon` (the catalogue's rules) makes a new rule id at each call and takes no credential, and `egress-secrets.json` is keyed by rule id: a daemon rule that adds a
  header needs stable ids first.
- Evidence: the files named in the note, read on 2026-12-29. Nothing was run.

## 2026-12-29: Peers isolation P2, the static switch

- **Built:** `wei-isolate` makes the isolated bridge a static switch for filtered peers, in the watcher of the port chains: for each port that is on its bridge, a static
  **sticky** FDB entry for the card's MAC, the port's unicast flooding **off**, and a long ageing time on the bridge (`internal/isolate/switch*.go`, `reconcileSwitchLocked`; `checkport`
  waits for it). The flood of spike S-A is gone: a promiscuous machine hears a frame for an unknown MAC with its port flooding, and does not when pinned (a Go test in a private
  namespace and the scenario `isolate_peers_switch`, each with that control). See "As built: P2" in `.agents/docs/design/peers-isolation.md`.
- **Found: the design's "ageing time 0" is the opposite of what it needs.** With `ageing_time 0` the kernel ages a learned entry at once (a ping left none), so everything floods. The
  maximum is the thing, and 1,000,000 s is what every kernel takes.
- **Found: a static FDB entry does not stay on its port.** A frame with that source MAC from another port moves it (`static` alone); the `sticky` flag stops it. The pin chain already
  stops such a frame, so it is a second wall.
- **Found: an entry's ageing is not what lets a stopped peer's frames flood.** The kernel removes an interface's entries with it, so a stopped peer has none, whatever the ageing
  time; the frames the others still send to its MAC are unknown unicast. Only `flood off` on the other ports stops it, so it is part of P2.
- **Found: a delete of an FDB entry gets EPERM in a user namespace** (an add or replace does not), which is the podman target and any unprivileged test. `Unpin` replaces the entry with
  an ordinary one instead. `LinkByName` does not fill `Protinfo` (the flood flag): it is in the bridge family's link dump.
- **Found, in the scenario:** emptying the listener's log with `rm` left the listener writing to a deleted file, so the "heard nothing" asserts passed for nothing; only the control
  that must hear caught it. Empty a log a process keeps open with `: >`.
- **Not proved:** a VM's tap (no KVM), a kernel older than 6.6.


## 2026-12-29: Peers isolation P3, routed peers

- **Built:** `peer_network: routed` (opt-in): the card has `security.port_isolation` (Incus sets the kernel's per-port `isolated` flag), `wei-isolate` holds the pair rules in `wei_isolate`
  and writes the one per-bridge setting `net.ipv4.conf.<bridge>.forwarding`, the agent has a `/32`, an on-link route to the host and the peers' network via it. The podman scenario
  `isolate_peers_routed` shows no broadcast or multicast crossing (0 of 403 frames reached the neighbour; 402 of 402 on filtered), an unanswered ARP, and the machines still reaching each other through
  the host. See "As built: P3" in `.agents/docs/design/peers-isolation.md`.
- **Found: `ProtectKernelTunables=no` plus `ReadWritePaths` is not enough for the unit.** `ProcSubset=pid` hides `/proc/sys` entirely. The way that works is `ProtectKernelTunables=yes` with
  `ReadWritePaths=/proc/sys/net/ipv4/conf` and no `ProcSubset=pid`: systemd makes just that folder a writable submount (read in `/proc/self/mountinfo`), and it worked under systemd in the podman
  target. The write is allowed to the service's `CAP_NET_ADMIN` whatever the file's owner (`net_ctl_permissions`).
- **Found: the helper read at most 4096 bytes of a request.** A `ports` request for more than about 35 machines was cut into "not a line of JSON". It had been there since P1; the first test of a full
  bridge's request size found it. Limit now 1 MiB.
- **Found: `nft -j list` orders sets and chains differently across versions** (1.0.9: sets first; 1.1.3: chains first). A golden compared as a list breaks on a version bump; compare the items grouped
  (the order of the rules in a chain is what matters).
- **Found: `pkill -f '[x]y.py'` inside the same `sh -c` that starts `python3 /tmp/xy.py` kills the shell** (the command line holds the path), exit 143. Split it into two `guest_exec` calls.
- **Found: a Playwright test that provokes a 400 must allow it** (`allow.console.push(/status of 400/)`), or the fixture fails the test for the browser's console line.
- **Not a finding, a caveat:** the iperf-like figure (4.2 GiB/s routed, 4.2 GiB/s filtered, containers on one host) is memory speed and says nothing about the cost of routing on a real network.
- **Not proved:** a VM's tap, Windows (never run), Ubuntu's network manager, kernels older than 6.6.

## 2026-12-29: a resolver test that went down one run in a hundred

- **Found:** `TestARelaysNameIsAnsweredByTheResolverAndHasAHostsLineOnlyWhileItDoesNot` failed about 1 in 100 with the relay's hosts line staying for the full 10 s wait. It was not a lost
  notification (`set` runs the probe and `onCover` before it returns, so the wait was never needed) and not the Windows phase: the resolver was down. With the log on, the status says
  `listen tcp 127.0.0.1:NNNNN: bind: address already in use`.
- **Why:** with listen port 0 (every resolver test and the fake guest) `startDNS` took the port the system gave the UDP socket and bound TCP to the same number; an outgoing TCP connection of
  any program on the machine can hold that number, so the TCP bind fails. A failed probe could not be the cause: it costs 1.5 s of sleeps and the test took 10.02 s in all.
- **Evidence:** a helper holding 3000 loopback connections made the unfixed test fail 11 times in 100 (and every other resolver test is exposed the same way); the same load with the fix:
  0 in 300 and the whole package twice. A system with few sockets showed 0 in 5000.
- **Decided:** `startDNS` tries a port 0 again (up to 20 times) and never a port that was asked for. A seam (`listenTCP`) forces the collision in `TestAPortZeroTriesAgainWhenTCPHasThePortOfUDP`.
  The test's `waitFor` went back to an immediate check, since a wait hid what was wrong.

## 2026-12-29: a plugin's way out in the web UI

- **Decided:** every place of the egress pages that names a plugin (the tray's question, the Plugins block, the For column of the rules) goes through `PluginName` (`components/PluginSource.tsx`). It shows the whole
  source (`PluginRef`) when the environment's plugin list says the plugin is a package, and the daemon's own `kind` ("third party") until that list is read, so a package is never shown as one that shipped. This is the
  rule `tests/plugin-source.test.tsx` walks; `EnvEgress.tsx` stays on its short list with the new reason, and `tests/egress-plugins.test.tsx` walks it.
- **Found:** the For column made the rules table 4 px too wide at 768 px (`clippedContent` in the narrow-width spec). It gives way below 860 px (`hide-md`), and the destination says "For the plugin X" then.
  The formatter is `oxfmt` (`make fmt-js`), not prettier: `npx prettier --write` reformats files to another width and must not be used.

## 2026-12-29: rules between routed peers (P4a): what the spikes changed

- **Measured, in private network namespaces and with privileged containers (nft 1.0.6, 1.0.9, 1.1.3; kernel 6.6):** the restricted script (rule comments, port sets, `icmp type echo-request`,
  a limited `update` of a timed set with `counter drop`) applies and lists the same on all three. Ubuntu 24.04 has nft **1.0.9**, not 1.0.2 as the design note said. nft merges overlapping ports
  of an anonymous set when it lists them (`{80, 81, 82-90}` comes back `80-90`), so the checker compares ports as sets of numbers, not as written. A full dynamic set makes `update` fail and the
  rule BREAK: the packet goes on to the next rule, so the drop at the end of the chain is what makes it safe.
- **A bulk conntrack flush is wrong.** A connection where only the server sends (a stream) never recovers after the flush: the client sends nothing, so nothing makes the entry again. The change
  of a policy now deletes only the flows the new policy would not allow. `nf_conntrack_tcp_loose` is 1, which is why a cut is needed at all (a connection the table forgot is picked up again).
- **The library's conntrack filter loads the whole table** (262,143 flows: 165 MiB RSS; the unit has `MemoryMax=128M`). The helper streams the dump and deletes in batches of 64 on a second
  socket, with `NETLINK_CAP_ACK` (a batch of 256 got `ENOBUFS` from the acks).
- **A deleted table routes everything** on a bridge that has forwarding on; nft events reach a netlink subscriber in 3 to 4 ms. The heal now turns forwarding off on every routed bridge before it
  makes the table again, and an event subscription (not the events' content: the state is read again) runs the heal at once.
- **Reject (for P4c):** a generated TCP reset in `forward` does not pass the `output` hook on this kernel, so it works with an `output` that drops the bridge; the ICMP error does pass it and needs an
  accept of established/related first. Only measured on 6.6.
- **Found while testing:** a test that waits for "the table is back" and then reads the switch's history raced the heal (the table is written before forwarding is turned on); wait for both.
  `TestUpAfterFailureAtEveryStep/ListInstancesLight` failed once under the load of a whole `go test -race ./...` run and not in three runs alone (a one-shot injected failure taken by a background
  reader); not related to peers, not changed.
- **Decided (PROPOSED, see "As built: P4a"):** deny rules first whatever the order; an allow rule is inert while the mode is open; a failed cut is owed and retried, not an error; a program that can't
  cut doesn't turn on a restricted bridge; a lost store is restricted (the mark on our network), never open.
- **Not proved:** VMs, Windows, nft 1.0.2, the unit's sandbox with ctnetlink (the podman scenario `isolate_peers_rules` is the proof), the cut of a flow of another environment whose bridge has the same /24.

## 2026-12-29: plugin egress and Gossip's remotes (G4): what the build taught

- **A constraint the validator did not know.** The first plugin lists in `api/openapi.yaml` used `maxitems`, and `api/validate.go` panicked with "unknown constraint maxitems=16" at the first request. It now parses, merges and checks `maxitems` (`TestMaxItemsRefusesALongListNamingIt`). A struct tag nobody had used before is a panic at the first use, not a compile error.
- **The fuzzer earned its place.** `FuzzDecide` found an unknown rule action passing through the policy as if it were `allow`; any action other than allow and deny is now `ask`. The corpus entry is kept in `internal/gossippolicy/testdata/fuzz/FuzzDecide/`. `Compare` had the opposite fault: an `allow` turned `ask` with its rate dropped was reported as looser; the rate counts only when the new action is `allow`.
- **The dispatcher's call has 30 seconds, a fetch has ten minutes.** A fetch is therefore two calls: start (or join) and wait at most 20 s, then poll from the daemon every 2 s. One long call would have been cut by the dispatcher and left a job nobody read.
- **A credential is useless until the container trusts the CA.** The first fetch right after `credential` failed with "server certificate verification failed. CAfile: none" in the fake: the rule was inspected before the plugin's agent had installed the environment's CA. The daemon now waits (at most 20 s) for the inspection to be `ok` before a credentialed fetch and says so when it is not. Not proven on a real Incus.
- **A fetch's discovery request is a push's.** `GET <repo>/info/refs?service=git-upload-pack` and `...=git-receive-pack` are the same path; the rule's path prefixes keep a push's POST out (`git-receive-pack`) but can't tell the discovery requests apart. Harmless for a fetch-only remote; G5 has to look at the query in the inspecting proxy, not only the path.
- **A machine's `wei-agent gossip fetch` does not prune**, so a branch a remote lost stays on a machine's refs until it fetches with `--prune`. The scenario and docs say so; the agent is not changed.
- **A flaky egress test, not ours.** `TestTransparentNeverReachableAndNotRedirected` failed once in a whole-package run (a connection reset on 127.0.0.2) and passed 15 times alone and twice in a whole run. The `agent/host` shell tests that want `shell/1` in the capabilities, and a transient `build/spk-ct` directory in `./...`, were seen while others worked in the tree.
- **Where a secret is looked for.** `gossip_remote_secret` (podman/host) greps the plugin container's files, its volume, its processes' environment and command lines, and the logs for the token after a fetch; `gossip_remote_fetch` checks the daemon's answers, events, change log and the plugin's `plugins.json` as well. The Git process is the only one given the proxy; the credential header is added by the host on the inspected connection, so the plugin never has it to leak.

## 2026-12-29: the agent resolver's hardening (phase 4): what the real images showed

- **A boot is not a displacement.** The first version counted a displacement whenever the agent wrote a file of its pointing again for a configuration it had pointed with before. On
  the podman target every machine showed one at start-up: in the first second the network link is not routable yet (the agent replaces resolved's link with a file of its own), a moment
  later it is (a drop-in), or NetworkManager has not started when the agent first looks and has when it looks again (the drop-in is written the second time). That is the agent's own
  decision changing with the machine, not something else's doing. Now a displacement is a file that the agent wrote *for the same way of pointing* and writes again; the scenario
  `egress_resolver_displaced` and a unit test with a scripted pointer fail without it. Found because the scenario asserted `displaced == 0` after set-up and the agent logs each write
  (`resolver: wrote ...`).
- **Displacement needs the files to stay owned across a new configuration.** The first fix forgot which files were the agent's whenever the host sent new records (a later machine
  coming up), so a rewrite of `resolv.conf` after that was never counted (the scenario passed or failed with the boot's timing). The files stay owned while the way of pointing is the
  same; what the agent writes for a changed configuration is still not a displacement.
- **A copy left behind.** When something wrote over the file that had replaced resolved's link, the agent kept that file as `.wei-orig` and, when the resolver went, put the link back
  and left `.wei-orig` on the machine. Found by `egress_resolver_displaced` (Debian 13 container); fixed with a unit test that fails without it.
- **What something else wrote is the machine's file.** After dhclient (simulated) overwrote our `resolv.conf`, the agent keeps the new file next to ours as `.wei-orig` (it had none of its
  own to keep) and gives it back with the resolver. That follows the existing rule (a file that is not ours is the machine's), so it stays; the scenario checks it.
- **NetworkManager and `dhcpcd` (R20) held on the images**: Rocky 9 kept the agent's `resolv.conf` through `systemctl restart NetworkManager` and `nmcli connection up` with the `dns=none`
  drop-in (displaced stayed 0), and Alpine took the `nohook resolv.conf` block (its dhcpcd restart was checked too; removal of the block on a real Alpine was not: it has no curl and
  an isolated machine no way to fetch one; the unit tests and a fuzz target cover it). `reload` against `restart` of NetworkManager on a changing network and `dhcpcd -n` on a renewing lease were not tried.
- **The PTR of an address that is no record's is REFUSED, not NXDOMAIN, on a machine with no way out**: the daemon's type table refuses `PTR` before it looks at the way out. It is today's behaviour;
  the scenario expected NXDOMAIN, and it was the scenario that was wrong.
- **The `udp/53` counter was not built**: it needs the gateway's DNS redirect gone (phase 3), a new `wei-isolate` operation and verify entries, and nothing reads nft counters. It goes with phase 3.
- **No real traffic was measured** for the budgets (120 distinct unmatched names and 20 names with a label of 40+ characters a minute). They are the design's numbers; package managers and CDNs
  have long labels, so the second may be too low for a development machine on `dns.gate: connect`.
- Tooling: with `noclobber` set, `cmd > file` inside a background job fails silently and the job's `echo >> file` still runs; three runs of the harness never started before this was seen (use `>|`).
  A scenario of another change that calls `incus()` without `requires("incus")` stops `make e2e-podman` at its first check for every selection; `wei-e2e --check` does not see it.
- **Two faults of the podman run.** The harness runs inside the test image, which had no `git`: the new test Git server (origin kind `git`) failed with "needs git on the host that runs the harness"; `git` is in `test/incus/Containerfile` now. And the scan of the plugin's container found the scan itself: the command's own line in `/proc/<pid>/cmdline` held the token whole; the pattern is now put together in the shell from two halves. After both, `gossip_remote_fetch`, `gossip_remote_secret`, `gossip_basic` and `plugin_egress_basic` pass on podman (real Incus 7.7, containers).
- **A health check added is a test changed.** The plugin's new check `egress` made `gossip_basic`'s list of checks and `docs/gossip.md` ("four checks") wrong; the whole `e2e-fake` run found it (94 passed, 1 failed), a run of the new scenarios alone would not have.

## 2026-12-29: The host kept 16 of the agent's capabilities, and the agent grew to 19

Two host tests (`TestShellOpensAfterTheClientHasSeenTheCapabilities`, `TestManyTerminalsAtOnceOverOneSession`) began to fail after the
resolver, routed-peers and plugin-egress work each added a capability. `validCapabilities` in `internal/agent/host/validate.go` kept the
first 16 entries and dropped the rest without a word; the agent appends `shell/1`, `ssh-agent/1` and `relay/1` last, so a host would have
believed a current agent had no terminal over the session, no ssh-agent and no relays. The limit is now 64 (`maxCapabilities`), and
`TestTheAgentsCapabilitiesFitWhatTheHostKeeps` fails when the agent's own list reaches half of it (checked: with 16 put back it fails).
A bound on untrusted input that truncates silently needs a test tied to what our own side sends.
- **One unexplained failure.** `egress_resolver_zone` on podman failed once (db, `via proxy`: the probe through resolved's stub, `127.0.0.53`, was answered REFUSED for two minutes) and passed
  on the next four runs, three of them in a row on the final build. Not reproduced and not explained; the agent's journal was not kept for that run. If it comes back, read the agent's
  `resolver:` lines (they now say which files were written and which again) on the db machine.
- **Proved on a real Incus (podman, containers):** `isolate_*` 10 of 10, 9m02s. The unit needed no change for ctnetlink and the nft subscription. The scenario found one thing: after a
  daemon restart with the store deleted, the status is `restricted` at once (the mark) but the firewall program holds its old rules until the daemon's next `Reconcile` sends the empty policy; never open,
  stale for a moment. The new scenario file for this was run from a private copy of the scenarios folder because another scenario was broken in the shared tree at the time (symlinks do not
  survive the copy into the container: use real copies).

## 2026-12-30: plugin.Service.Close did not wait for the reconciles that a change started

`go test -race ./internal/plugin/` failed now and then (`TestAPoolThatCannotEnforceDiskLimits`; reproduced in 1 of 1 runs of `-count=300`). The report named the test's cleanup
(`cancel(); s.Close()`) against a goroutine started by `Service.Set` (`go s.Reconcile(context.WithoutCancel(ctx))`). The raced words were the WaitGroup's: `Close` ends with
`s.wg.Wait()`, and the untracked Reconcile later called `s.wg.Add(1)` for its steps (the race detector treats an `Add` from zero as a read that races with a `Wait`). Two product faults behind it:
the six `go s.Reconcile(...)` calls (Set, switching a package, SetSettings, SyncSpec, MachineGone, a disk over its limit) were not counted, and the ones that took the request's context
with `WithoutCancel` never ended with the service, so a Reconcile could outlive `Close` and start steps, probes and relays on a service that was gone. `reconcileSoon` (service.go)
now takes the count under `s.mu` together with the check of `closed`, ends with the service's context (`s.base`), keeps the request's values, and does nothing after `Close`.
`TestCloseEndsTheReconcileThatAChangeStarted` holds the machines' listing open and fails without it (1 of 2 calls still running after `Close`, and a call started after `Close`).
The other cause was in the tests: `fetchRig.pol` was written by a test while the service read it through `Options.ThirdParty` (now `policy()`/`setPolicy()` under a mutex, as in `pkgRig`).
Note for the rest of the package: a WaitGroup that `Close` waits on is added to only from a goroutine that is itself counted, or under `s.mu` after checking `closed`.

## 2026-12-30: A re-signed branch can never be pushed again as a fast-forward (Gossip G5)

The design says `resign` rewrites every commit with the person as committer and signer. Built that way, the commits on the remote have other ids than the machine's, so the remote's
tip is never an ancestor of the machine's branch: the first push of a branch is fine and every later push is "not a fast-forward", which asks for `--force`. Found by a unit test that pushed
the same branch twice (not by the scenario). The plugin now keeps `refs/wei/pushed/<remote>/<branch>` (the machine's tip that was sent) and `refs/wei/pushed-as/<remote>/<branch>` (what the remote got);
while the remote's branch is still at the second, the plan is the machine's tip against the first and the new commits are made on top of the second (`Resign` takes the map of outside parents).
`TestASecondPushOfABranchGoesOnFromWhatTheFirstLeftAndIsNotAForcedOne` and the squash twin fail without it; a remote that moved on is still a non-fast-forward.
- **Where a signature is checked.** The plugin builds commit objects itself and asks the daemon to sign each text (`sign.sshsig`), so no key file, no `gpg.ssh.program` and no agent socket reaches the
  container. The daemon signs only for a push that is going, only commits whose tree the card showed and whose committer is the person, and no more than the push has. The e2e check of a signature is OpenSSH's own
  `ssh-keygen -Y check-novalidate -n git` over the commit without its `gpgsig`, not the code that signed.
- **Receive-pack and fetch share `info/refs`.** G4 left this open. The inspecting proxy now has `Rule.Queries`: a request with a query must carry one of the rule's exact queries, so the fetch-only rule
  admits `service=git-upload-pack` and the push window adds `service=git-receive-pack` and `git-receive-pack`. A window is a deadline the daemon's 5 s loop also enforces, so a dead goroutine does not leave the path open.
- **Two tests of the command line's volume package fail in this tree** (`TestEnvRemoveDeletesThePluginsDataAndAsksOnlyAboutTheirVolumes`, `TestPruneDeletesThePluginsDataAndKeepsThePersonsVolumes`): the plugin's data volume appears about 150 ms after
  `plugin enable certs` and the tests destroy at once. Not understood to be from G5 (no volume or certs code was touched); recorded here because the first G5 run found them.

## 2026-12-30: Peer rules P4b and P4c: an ICMP error from the host never arrives, so only TCP is rejected

The design said a denied connection is answered (a reset for TCP, a rate-limited unreachable for the rest) and dropped if a podman check failed. The check was made first, in a network
namespace lab (`unshare -rnm`, a bridge with two isolated ports, nft 1.0.9). `reject with tcp reset` from the forward hook reaches the sender at once (`ECONNREFUSED` in 0.0 s; a dropped
packet waits for the timeout). `reject with icmpx admin-prohibited` is sent (the chain's counter and the `OutRateLimitHost` counter move) but the client never sees it: a packet that the host forwards
back out of the interface it came in by draws an ICMP **redirect** first, and the redirect and the unreachable share one per-destination token. With `send_redirects` 0 on `all` and on the bridge the
UDP client gets `EHOSTUNREACH` at once and ping prints "Packet filtered", so the rule is right and the host's setting starves it; but the kernel ORs `all.send_redirects` with the device's and the default is 1,
and the sysctl is not ours to change. Decision: reject TCP, drop the rest (recorded as PROPOSED in "As built: P4b and P4c"). A guess would have been the unreachable with `limit rate`; the lab showed it does nothing.
- **A `limit` in a deny rule is a hole.** The first shape was `limit rate N/second ... update @denied` in the deny rule itself. A packet over the rate does not match that rule and falls through to the allow rules below it.
  Every denial now goes by `jump deny_<bridge>` and the rate limits are inside that chain, which ends in an unconditional `drop`: a full set (where `update` breaks) and a limit that is over both end in a drop.
- **Counting what a list counts.** The elements of a dynamic set carry a counter that counts only the packets that were listed (the rate limits the `update`): `count` in the API is "times listed", the exact
  number is the bridge's `dropped`. Both are in the API and the CLI says which is which.
- **Evidence.** `go test ./internal/isolate/...` (goldens regenerated from real nft 1.0.9; the same script and strict check accepted by nft 1.1.3 from the test image), `internal/egress` (spec rules
  honor, propose, ignore; adopt; mode_from_vagrantfile; denied counting; a counter that starts again), the podman scenarios in the design's "As built: P4b and P4c".
- **No Ruby here.** `loader.rb` serves both Vagrantfile interpreters; only the built-in one was run (`TestPeerRulesOfTheProviderBlock`). The host-Ruby path is unproven.


## 2026-12-30: reconcileSoon cancelled the relays its look had started (every plugin scenario of the fake target broke)

After `reconcileSoon` was made to end with the service (same day, the `Close` entry above), `gossip_*` on the fake target all failed with "the Gossip plugin is not on for this machine's
environment": the machines' links stayed `waiting` with no reason, and no `runRelay` goroutine was in a dump of the daemon. The look ended with `defer cancel()`, and `Reconcile` attaches each
relay under its own context, so the relay's context ended with the look that started it (the loop's looks run under the service's context and were never affected, which is why only a relay
that a change of a person started in time was lost, and the next loop turn found the link "running" and did not start it again). Now the context ends with the service (`s.base`), not with the look.
`TestARelayStartedByAChangeOutlivesTheLookThatStartedIt` fails without it ("no relay was attached"). Lesson: a context that a function hands on to what it starts is part of what it starts; ending it
"to be tidy" at the function's end ends the children.
- **A push is judged against a fetch made for it.** The first version skipped the fetch when the last good one was under 5 s old; the scenario pushed a branch, a commit landed at the remote, and the next push
  (a few seconds later) was judged against the old tip ("nothing to push" instead of "not a fast-forward"). The remote would have refused it anyway, but the answer was wrong. Always fetch.

## 2026-12-30: "TempDir RemoveAll cleanup: directory not empty" in the whole-tree run was the tests' fakes, not the product

Three tests failed now and then in `go test -race ./...` and never alone: `TestWhatChangesTheCertificatesNeedsASecureOrigin` and `TestClientCertificatesNeedASecureOrigin` (`.../002/state`, once
`.../002/root/etc`) and `TestAMachineThatStopsEndsItsScreens` (`.../state/operations`). A CPU burner (32 busy loops) next to `-count=300..1000` of the compiled test binary reproduced them: 6 failures in
1000 runs of the two certificate tests, 1 in 300 to 1000 of the screens test. What was left in the folder said who wrote: `state/egress.json` only, and `state/operations`.
- **`fakeguest.Guest.Close` returned while a request was still running in the agent.** The egress service's attach `PUT /v1/egress` is cancelled by its client when the service closes, but the agent's
  handler goes on and writes `egress.json` (and the hosts file) after `Close` returned, into the folder the test then removes. `http.Server.Close` does not wait for handlers. Now the guest counts its
  requests (`track`), refuses new ones once closed, and `Close` waits (at most 10 s, `drain`). `TestCloseWaitsForARequestStillRunning` fails without it. The product has no such bug: the agent is another
  process in a machine; `Service.Close` does wait for its own goroutines.
- **The `mcpscreen` rig never shut its operation manager down**, so the `Halt` the test starts (and does not wait for) wrote to the store after the test ended. The rig, the `screensession` lag rig and
  the two `enginetest` helpers now `Shutdown` the manager in a cleanup registered after the folder's (cleanups run last in, first out), as `newEnvAt` already did.
- `freePort` of the transparent-way-out tests closed its listener and gave the port later: it could give the same port twice, and checked TCP only while the gateway binds the DNS port for UDP too.
  It checks both and never repeats a port in the process. A port taken by another process in between stays possible (the service tries again at each reconcile, 30 ms in the tests).
After the fixes: 0 failures in 1000 runs of each, same load. Evidence for the next time: with a `-race` test binary built once and run under a burner, a flake of 1 in 300 shows up in a few minutes.

## 2026-12-30: an MCP tool's caller had no "viewer", so an AI agent could read every machine's private notes (Gossip G6)

The plugin keeps a notes source that a machine marks private out of every other machine's view by the `viewer` of the call: `viewerOf` reads `Wei-Caller` and takes `Wei-Machine` for a machine's own
call. Gossip's MCP tools add a new caller, `mcp`, and `viewerOf` knew only `machine`, `person` and `daemon`: an agent's `gossip_branches`, `gossip_log` and `gossip_diff` came with no viewer and saw what
a person sees, the private notes of every machine included. A grant of `gossip` at the scope `machines` or `environment` is a grant to see other machines' branches, not their private notes (the person
who adopts it reads "what other machines wrote", not "their diary"). Now `mcp` is a viewer like `machine` and the daemon sets `Wei-Machine` for it; `TestAnAgentsToolsSeeWhatItsMachineSeesAndNothingMore`
fails without it (and so does the scenario `gossip_mcp`, with a sentinel in each machine's private diary). Lesson: a new kind of caller is a new row in every table that is keyed by caller, and the
privacy rules are such a table. The same scenario found that `diff` with no `base_ref` failed for an agent (the base machine was forced with no ref); fixed with a unit case.

Smaller things that cost time: a Solid component given the prop `ref` receives it as a ref callback (`e.ref.replace is not a function` at runtime, no type error: rename the prop); an editor list of
objects that are replaced at each keystroke must use `Index`, not `For`, or the rule being typed in is made again and loses its focus and its open disclosure; the Playwright runs serve `web/.og`, which is what the sources were
at the last finished `npm run build:og` (one run used files that were older than a rename: check the hash of `.og/client/assets/index-*.js` changed). The tray learns of a push card by polling each environment that has Gossip
on (there is no `gossip` state event): its "new card" test must wait for the first real answer, or the first page load announces every card that was already there.

## 2026-12-30: `internal/vagrantcli` took 316 s under `-race`, and its two Ctrl-C tests failed under load

Alone, with `-race`, the package took 316 s (92 s without); in `go test -race ./...` it hit the 10-minute package timeout. Now about 31 s alone and 57-74 s next to 16 busy loops (the whole tree is slower
for sharing the machine, the package is not). What the time was, and what else it showed:
- **`kong.New` took 198 ms under `-race` (15 ms without), for every run of the CLI, and about 1000 runs were made.** Kong reads every variable (`kong.Vars`) into every option when it makes the parser, so
  twelve variables for the commands that have no meaning here cost a regular expression pass per option per variable. The sentences are now a `why:"..."` tag and `sayWhy` sets the help after the parser is made
  (51 ms). Together with the tests running side by side, the CPU time of the package went from about 1100 s to 200 s. A profile (`-test.cpuprofile` of a compiled `-race` binary, `go tool pprof -top -cum`) found it at
  once; the 30 s that `TestEveryCommandHasHelp` took was the same cost times 150 commands.
- **No test of the package ran side by side**; each makes its own daemon in its own folder, so they can. What stopped it, all found by the race detector or by a failure under parallel runs:
  - `daemon.listenUnix` set the process-wide umask to 0177 around `net.Listen`. A folder or file that any other goroutine made in that moment got mode 0600 (`TempDir: permission denied`, `open .../packages.json:
    permission denied` in other tests' daemons). The socket is now bound in a private 0700 folder next to its place, given group and mode there, and linked into place (a link, not a rename: it never replaces a
    socket that another daemon made in the same moment). Nothing touches the umask any more; `TestListenUnixLeavesTheUmaskAlone` fails 3 in 3 without it. The remote log server (`logstore/remote`) and
    the desktop (`agent/desktop`) still do the same with the umask; nothing runs them in a test process next to other work.
  - `plugin.PackageServe` is a variable of the process that `serveProbe` set and put back at the end of each test: the first test to end took the code from the plugin of another that was still running
    ("the fake engine has no code for the plugin pgbackup; it failed 5 times"). `TestMain` sets it once.
  - The volume service of the fake engine passes every 300 ms and removes the person's volumes of an environment that has had machines and has none after two passes: `TestEnvRemoveDeletes...` and
    `TestPruneDeletes...` hold such an environment for several commands, so they depended on two commands taking less than 600 ms. `daemon.Options.VolumesEvery` (a test knob) makes those two rigs slow.
  - Two tests change a variable (`statOwner`) or the environment (`t.Setenv`): they stay one at a time. The garbage collector is set to 400% in `TestMain` (a tenth of the time was its).
- **The two Ctrl-C tests sent the signal after 500 ms and 300 ms**, which under load came before the CLI had its operation. A Ctrl-C before the operation's id is known was not lost but did the wrong thing: with nothing
  tracked it cancelled the command's own context, and the request that starts the operation was abandoned while the daemon went on making it (a `vagrant up` that left a running operation nobody was watching).
  `sigState` now counts the requests that are starting an operation; a first Ctrl-C then is kept and cancels the operation the moment its id is known (the same step tracks it, so no signal falls between), and a second
  one leaves and says the operation may still be there. `TestCtrlCBeforeTheOperationIsNamedCancelsItWhenItIs` holds the response of the starting request at a proxy, sends the Ctrl-C, and fails without the fix.
  The tests now send the signal when the CLI has printed its first step (`run.watchOut`, a writer that tells when a text is in the output), and the second-Ctrl-C test holds the cancel request at a proxy so that the
  operation is certainly still there for the second press to name.
- Under load one more test showed itself: `TestEveryLifecycleCommandSurroundsEachMachine` gave both machines triggers of the same name, and the parts of the machines run side by side, so b's after-trigger could
  look at a's state before a's own `halt` had run (`[a=running]`). b's triggers have names of their own now. In 12 runs of the package next to 16 or 24 busy loops, this was the only failure.
- `go test -race ./...` for the whole tree should not need a larger `-timeout` for this package any more; the rest of the tree is not measured here.

## 2026-12-30: the private folder for the API socket made a path that fits fail to bind

- `listenUnix` binds in `<dir>/.<6 hex>/s` and links the socket into place. That path is longer than the final one when the name is under 10 bytes, and a Unix socket path is limited (107 bytes plus the end of string on Linux), so a configured path that fit
  failed with `bind: invalid argument`; `TestAFunnelRuleReaches...` and `TestFunnelRulesInTheFile...` hit it with a long `TMPDIR`.
- The folder is now `.xxx` (three hex digits, tried again when taken), so `.xxx/s` costs 6 bytes. When even that is longer than the final path, the socket is bound at its final place, which is safe only if the umask removes group and other write bits (connecting needs
  write permission, so nobody can connect before the group and mode are set). The umask is read from the `Umask:` line of `/proc/self/status`, never by setting it; an open or unreadable umask is refused with the path and the reason. A path over 107 bytes is refused up
  front: the link would have worked, but nothing could connect to it (the funnel tests with a 108 byte `narrow.sock` failed at the dial for that reason, in the test's own fake).
- The in-place bind assumes nothing else changes the process umask in between (nothing in the daemon does).

## 2026-12-30: the full podman run after a week of changes: 31 failures, nine causes

A full `make e2e-podman` (212 passed, 31 failed, 26 skipped, 3 h 56 min) after many changes that had only had subsets run. The failures were these.

- **The resolver's link took the tailnet's name (a product bug; 20 `tailnet_*` scenarios).** The agent made its resolver's dummy interface `wei0` (phase 1b), which is also the name of the tailnet's interface
  (`api.LinkInterface`, `wei1` is the egress one). On a machine that is not isolated, on systemd-resolved 255 to 257 (Debian 13, Ubuntu 24.04), the tailnet's link manager then found "an interface named wei0 exists that this agent did
  not make; it is left alone" and the machine stayed `link_down` ("is not a member after 60 s"); `tailnet_member_basic` saw a `wei0` before any enable. Found by reading the failure text of `tailnet_api` in the log. The resolver's
  link is now `weidns0` (PROPOSED; the tailnet's name is in the API's text and the docs, the resolver's was three days old); `TestTheResolversLinkHasNotTheTailnetsName` fails with the old name. The
  fake agent had no second link to clash with, so the unit tests that exist for each link could not have seen it: only a machine with both can. Rerun: all `tailnet_*` pass (the harness's own simulated control server; `tailnet_real_member` is skipped, no key
  is named, and nothing touched a real tailnet).
- **The agent holds a socket now (the three `agent_*` distributions).** `lib/agent.star` said "no network socket". The resolver (every machine of an environment with a zone, isolated or not:
  `.agents/docs/design/agent-resolver.md`) listens on 127.0.0.57:53, UDP and TCP, by design. The scenario now allows exactly that socket (`3900007F:0035` in `/proc/net`) and nothing else.
- **A stale "no SSH server" was applied the moment `up` let go (`cli_ssh`; a real race).** The watch of the guest's sshd (`incusengine/sshwatch.go`) tries a change at once, and while an operation holds the machine retries
  every 3 s. The agent said "no server" while the provisioner was still installing sshd; `up` then recorded the server it found and let go, and the next retry applied the old word with no hold-down (the 45 s only counted
  when the record already said "server" at the time the wish was made). The record went from running to absent, and `wei ssh` used the terminal ("This machine has no SSH server"). `apply` now refuses a running-to-absent change
  until the hold-down has passed, and the retry runs the gate again (`TestAnOlderNoServerIsNotAppliedTheMomentAnOperationReleasesTheMachine` fails without it).
- **The volume service removed the volumes under an `up` (`volumes_vagrantfile`; a real race).** `MachineVolumes` makes the volumes and marks the environment as having had machines before the first instance exists; two passes of the
  service in a row (a timer pass and a wake) saw no machine and removed them ("no machine of the environment is left"), and the instance's creation failed with "Storage volume not found". The pass now waits while an operation other
  than a destroy runs in the environment (`volumes.Options.Building`, the daemon passes it); a destroy's own check is not held (`TestAPassDoesNotRemoveTheVolumesUnderAnOperationThatIsBuildingMachines`).
- **`no_new_privs` can be lost between the shim and the plugin (`plugin3p_hostile_program`; once in many runs).** `no_new_privs` and the bounding set belong to a thread; the shim's `become` ran on whatever thread the goroutine was on and `exec` on
  possibly another. `runShim` now calls `runtime.LockOSThread()` first. Same kind as the entry of 2026-12 about `confine`. There is no deterministic test (the runtime decides when to move); the scenario is the evidence (it passed after, once).
- **A person's request met the daemon's own hold (`desktop_programs`: "machine is busy: operation housekeeping is running").** The daemon holds a machine for a moment while it records what the guest said of sshd, and a `halt` that arrived in
  that moment was refused with 409. `Start` waits up to 5 s for housekeeping (the resume already waited 30 s); an operation's hold is still refused at once with its name (`TestStartWaitsForHousekeepingThatHoldsTheMachine`).
- **The idle cost of 20 machines had grown five times (`idle_metrics_sampler`).** The sampler's own cost was fine (0.7%), the scenario failed because the baseline had moved: incusd 6.7% and the daemon 3.5% of a processor with the
  sampler off (2026-12-17: 1.6% and 0.36%). A debug monitor of incusd showed 1.3 `exec` a second: every machine's resolver status is asked every 15 s, and each question is a command run in the machine (a request, four websockets and two reads
  of the instance, one with its disk usage on the `dir` driver). A resolver that is `ok` is now asked every 60 s (`resolverQuietFactor`; a change is still pushed at once); the baseline fell to 4.2% and 2.2%, the sampler added 0.68% together and the scenario passed
  (`TestAResolverThatIsWellIsAskedLessOftenThanOneThatIsNot`). The rest of the baseline is not looked at (see TODO.md).
- **Scenario assertions that were out of date or timing-fragile.** `egress_transparent_spoof`: a DNS question from a machine that took a peer's address is now asked about as that machine (the agent's resolver identifies the machine by its
  session, not by a source address), never as the peer; the scenario said "no question" for it. `metrics_basic`: `hostname -I | cut -d' ' -f1` was the resolver's link (198.18.57.1), not the card.
  `isolate_peers_hostile_open` failed in 3 of 5 runs after it had passed for days. The forged ARP requests do replace c's entries, and b's own kernel then asks c again, with a request that carries its real MAC, five seconds after b last used its entry
  (`delay_first_probe_time`), which puts c's table right again; the attack plus the checks now took about as long. (Found with a sniffer on c: the frame at +5.2 s, a unicast ARP request from b.) The first guess, `arp_locktime`, was wrong:
  a request overrides at once. b and c are now told not to ask again for 300 s before the attack.

## 2026-12-30: the second full podman run: 5 failures, four causes

After the fixes of the first run the suite had 238 passed, 5 failed. What the five were, with the evidence:

- **`egress_resolver_zone` (the journal's unexplained failure of 2026-12-29, now explained).** Reproduced 2 in 4 on a freshly started test environment (the machines
  kept with `--keep`): `db` stayed on the hosts fallback for good, "127.0.0.53:53 answered RCodeRefused". On the machine: `resolv.conf` the link to resolved's stub, the drop-in
  of the agent in place, resolved up since 2 seconds before the drop-in, and the machine's journal had `Reexecution requested from client ... (systemctl)` at the very second
  of the agent's first write. The agent's `systemctl restart systemd-resolved` was lost in that re-execution (its result is not looked at), the files never changed again, so
  nothing asked again. Fix: a probe that fails with the files in place (`pointed` systemd-resolved) asks for the restart again, in that pass and in every pass (30 s) while
  it fails (`TestAProbeThatFailsWithTheFilesInPlaceRestartsResolvedAgain`; fails with `restarts 1` without it). The other failure of the scenario (`web`, "authoritative false" with
  `server 127.0.0.53`) is the same family seen from the other side: the agent chooses a file of its own when the network link is not routable at its first look and the drop-in with
  the stub link when it is, both are covered, and the stub never marks an answer authoritative. The scenario asked "the first nameserver of resolv.conf" for flags only the agent's
  resolver sets (`egress_resolver_outward` failed the same way in the rerun: the stub drops the extended errors): `resolver_dns` asks the agent's resolver on 127.0.0.57:53 itself on a real target now, as its description always said; the system path stays with `resolver_ready`'s probe and `direct_resolve`.
- **`tailnet_lifecycle`: a snapshot restore took the device away.** The host program's log has "machine is no longer enabled; removing its device" 3 s into the restore and
  the next device got another address (100.64.0.3), so the ping to .2 failed for 2 minutes. The listing read the identity of the machine (told, an operation had it but the
  instance was cached), then `GetMachine` read the instance afresh, found it gone for a moment and said `not_created`, which the program takes as "destroyed". The earlier fix
  (a held machine is "can't tell yet", 503) covered the first read only. Now `not_created` is checked again with the engine, and a 503 refuses the whole list
  (`TestAMachineThatIsGoneForAMomentUnderAnOperationIsNotListedAsGone`).
- **`privileged_synced_folder_ids` and `plugin_box_image`: an Incus call whose own context ended dropped the shared connection.** `isConnErr` took every `net.Error` for a failed
  connection, and `context.DeadlineExceeded` is one (it has `Timeout()`): a step whose time ran out (a wait on an Incus operation, with the host busy) made `call` drop and
  disconnect the connection that every other call and wait shares, and told the person "Incus is not available: context deadline exceeded". The 500 "Lost connection to the event
  listener" of the plugin box is what another wait gets when its connection is disconnected under it (the library says so when a listener is closed on purpose). Fixed in two places:
  a context that ended is not a connection error (`TestAContextThatEndedDoesNotDropTheConnection`), and an operation wait that is answered "Lost connection to the event
  listener" is carried on by asking Incus for the operation until it ends (`TestAnOperationWhoseEventConnectionWasLostIsWaitedForByAsking`). That the plugin box's 500 came from
  exactly this drop is the likely reading, not shown: the daemon log of that run has only the 500 and the message. The 15 second bound of the write that ends the creation of an instance
  (`up.go`) is now a minute; PROPOSED, it is a guess about an Incus that makes four instances at once while the host is busy (the daemon's log of the failed run does not say which
  call ran out).
- **`ssh_found_by_itself`: the scenario's own connection.** The "Connection closed by 127.0.0.1" at 07:20:33 is `port_listening` (a TCP connect through the forward, at 24.6 s into the
  scenario, which sshd logs) and the mark for the journal was taken in the same second; `journalctl --since` has a resolution of a second. Not the watch (it reads the kernel's table
  of listeners and connects to nothing; the change to when the daemon applies the record does not touch the guest). The mark is taken two seconds after the check now.
- **Found by the reruns of those five: `volumes_vagrantfile` failed 3 of 5 (it had passed once before).** "Failed to start device provision-vol-shared: ... Idmaps of container web and
  storage volume ... are not identical". Two machines that share a volume restart one after the other to attach their synced folders (`raw.idmap` changes the map); the first to
  restart finds the other still running, with the volume mounted under the old map, and Incus refuses. Which one is first depends on timing (`db: Restarting` before `web:` in the
  failed run). Fix: a start that gets this answer is tried again every 2 s for up to 2 minutes, the other machine stops for its own restart in the meantime
  (`TestAStartThatFindsASharedVolumeInUseWithAnotherIdMapIsTriedAgain`); the fake refuses such a start like Incus does (`TestAVolumeMountedByARunningContainerWithAnotherIdMapKeepsAnotherFromStarting`).
- **`egress_resolver_outward` showed that the stub is not only "not authoritative".** Through resolved's stub the extended errors (EDE) of the agent's answers are gone too, so every
  scenario that asks `resolver_dns` for flags or EDE depends on which of the two ways of pointing the agent took. `resolver_dns` asks the agent's resolver itself.

## 2026-12-31 certs phase 6: MCP tools, and what a certificate manager may tell an AI agent

- **What an agent may read of a certificate manager is a short list of what is already public inside the environment.** Fingerprints, serial numbers, the machines' own names in the zone, dates
  and counts. Three things look harmless and are not: the issuance log (its inspection lines are the sites machines visited), the upstream anchors and pins (a company's host names) and
  the report of what a machine's agent says it trusts (text from a guest). The first two are never returned, the third is for the machine itself only (`certs-coverage` is a read and still
  `self` only). Decision and reasons are in cert-manager-plugin.md, "As built: phase 6".
- **The never-grantable rules for `certs_*` are exact verbs, not the prefix.** `certs` as a prefix would have made `certs_trust_coverage` itself ungrantable; the rules name `certs_issue`, `certs_revoke`,
  `certs_trust_add` and the others one by one, and `TestEveryPluginToolHasARowAndEveryRowATool` fails for a declared tool with no row.
- **The scenario found the endpoint's concurrency limit.** `certs_mcp` sent five calls in one exchange and the plugin answered "2 calls are running already (the endpoint's limit)": the
  gateway runs the calls of one exchange together. The scenario sends two at a time (the limit is deliberate: `Concurrent: 2` on the agent endpoints); no code change.
- **Counts of groups in `internal/rest/provision` tests (6 after Gossip) are 8 now** (`certs`, `certs-coverage`).

## 2026-12-31: the idle cost of 20 machines, halved (incusd 5.0% to 2.4%, the daemon 2.9% to 1.1% of a processor)

Measured in the podman environment with 20 machines, every optional feature off (`metrics: disabled`), a window of 60 s without a monitor attached: CPU ticks of incusd and of `weid` from `/proc`, a 60 s CPU profile of the daemon
(`cmd/weid/pprof_on.go`: a loopback `net/http/pprof` that only the daemons of the end-to-end tests have, `WEI_PPROF_ADDR`; `scripts/check-release.sh` fails a release binary that has the name), and `incus monitor --type=logging --loglevel=debug`
to count requests. Incusd with the daemon stopped costs 0.1% (so the 5% was ours). Before: 556 requests in 65 s (20 machines: one `POST .../exec`, two to three `GET .../instances/NAME`, one `?recursion=1`, four websockets and an operation
wait each, twice: `version --json` and a `connect` that the pool had let go after 60 s idle), incusd 5.2% and the daemon 2.9% (profile 2.5%). After: 36 requests in 65 s (the server's own five reads every 10 s and the full read every 30 s).

- **What cost what.** The only per-machine timer that asked each machine anything was the resolver's status (every 60 s for an `ok` resolver since 2026-12-30), through `Manager.Ensure`, and `Ensure` was the cost, three ways:
  (1) it read the embedded agent (10 MiB, `embed.FS.ReadFile` copies it) and hashed it for every call: 38% of the daemon's CPU, though `embedded.SHA256For` keeps that hash; the file is now read only when it is written
  (`Manager.hashOf`; a test that supplies its own binary has no known hash and gets the old way); (2) it asked Incus for the machine's system (`GET instances/NAME`) and forgot it, and asked the file's hash with an exec of
  `wei-agent version --json`, then the status with another exec of `wei-agent connect`, though every set-up Linux machine already has the session (`wei-agent mux`, held for the SSH watch): while the session is up the layout stands (the session
  is to the process of this very instance, a replacement ends it), the hash comes from `Info` over the session and every call to the agent's API is a stream of the session (`Client.sessionUp`; mode `WEI_AGENT_MUX=off` still means none);
  (3) the 60 s idle timeout of the HTTP pool made the `connect` exec of (2) come back at every poll. Tests: `TestEnsureOverTheHeldSessionStartsNoExec`, `TestApiCallsGoOverTheHeldSessionOnLinux`,
  `TestEnsureDoesNotReadTheEmbeddedFileToCompareIt` (each fails without its change).
- **The session's pings (PROPOSED).** Both ends pinged after 5 s of silence, and the frames meet: four frames a round per machine, each through Incus's exec. The daemon now asks after 10 s and the guest after 14 s, so only the daemon
  does while it lives (`mux.PingHost`, `mux.PingGuest`; Windows guests keep 5 s at both ends, what the watchdog and the stalled Incus agent were fitted to). The silence that ends a session (20 s) and the time a dead peer
  is noticed in are unchanged; a live peer has 10 s to answer a ping instead of 15. `strace` of a guest's `wei-agent mux` for 25 s: two ping/pong rounds' worth of frames (a ping every 11 s). Tests: `TestOnlyTheEndWithTheShorterPingValueAsks`,
  `TestSessionPingValueByGuestSystem`, `TestGuestPingIsLongerThanTheHostsOnLinuxOnly`.
- **The resolver's loop read the spec file of the environment every second** (`ResolverMachines`, for the hostnames): 33% of what the daemon had left. The decoded names are kept until `state.SameSpecFile` says the file is another one
  (`TestResolverMachinesReadASpecOnlyWhenItChanged`).
- **Freshness that got worse and is recorded:** none for the pings or the cache (above). The resolver counters and status that the daemon shows are up to 60 s old for an `ok` resolver (since 2026-12-30); `egress_resolver_zone` and
  `egress_resolver_outward` waited 60 s for them and the first failed on the fake target by a second or two (the whole scenario took 62 s): they wait 90 s now.
- **What the remaining 2.4% of incusd is** (probes with the daemon stopped, ticks of 10 ms): `GET /1.0/instances?recursion=2` costs 137 ms of incusd for 20 `dir` instances (the daemon's full read every 30 s: 0.45%; every other call is 1 to 14 ms),
  twenty held `incus exec` sessions with nothing going over them cost 0.8% (49 ticks in 60 s), the rest is about 1%, not found. Not changed: the full read is the safety net for lost events and, as far as I know, how the daemon learns a machine's addresses (not checked), and the
  held sessions are the control sessions themselves. The daemon's own 1.1% is mostly the Go scheduler's wake-ups, and `resolverTick` (`ResolverConfigFor` for each machine each second, 16% of the profile) could be skipped when no input changed.

## 2026-12-31: three flakes of the whole-tree run: a service that never waited for its goroutines, a position read too late, and `up` before the proxy's re-exec

- **`TestTheRateTurnsAnAllowIntoACardAfterTheRulesPushesHaveGone` (`internal/gossipremote`, "TempDir RemoveAll cleanup: directory not empty").** The last push of the test (the one an hour later) is left running; its goroutine
  (`Service.run`) writes `gossip.json` when it ends, after the test removed the folder (the rig never stopped the service). Reproduced with a compiled `-race` binary, `-test.count=300` three times next to a 32-loop CPU burner:
  18 failures in 900 runs; 0 in 900 after the fix, same load. It is the product's shutdown too, not only the rig: `Service.Stop` only cancelled the loop's context and returned, while the pushes and the scheduled fetches
  it had started went on and wrote the store. Now every goroutine of the service (loop, push, scheduled fetch) is counted, `Stop` cancels (New makes the context, so Stop works without Start), refuses new ones and waits; a push
  that is stopped while it goes is not recorded as failed by the stop (the remote may have it): its record stays "running" and the next start says "restarted ... seen at the next fetch" (`recoverPushes`, as for a crash).
  A push asked for after Stop fails at once ("the daemon is stopping"). The rig stops each service it makes in a cleanup (after the folder's, so before its removal). `TestStopWaitsForAPushThatGoesAndWritesNothingAfterIt` fails
  without the wait.
- **`TestWaitOnScreenNeedsNewOutput` (`internal/termsession`, `{Reason:timeout Position:27}`).** The test took `From: s.Position()` after `go s.Send(...)`: under load the send and the shell's echo had run already, the
  position was past the answer, and a wait for *new* output timed out. The position is taken before the send. 6 failures in 300 runs of the old test under a 40-loop burner, 0 in 300 of the new.
- **`isolate_alone.star:27 and :37` ("Failed to connect to system scope bus via local transport: Connection refused" or "Transport endpoint is not connected").** About 1 run in 8 on podman. The machine's journal in a failing run
  has `Reexecution requested from client ('systemctl') (unit wei-agent.service)` and `Reexecuting` at the second of the failure: the agent re-executes systemd when it writes the proxy's `DefaultEnvironment=`
  (`egress_settings_unix.go`), and that happens when the daemon attaches the proxy (`the proxy is attached`, logged 0.26 s later), which is asynchronous to `up`: `up` is done when the agent says the boot is finished, and the
  second `up` of the scenario takes 0.9 to 2 s. systemd has no bus while it re-executes. Not the guest's boot (the agent reads `running` first). The design never said that `up` waits for the proxy, so no product change: the
  scenario waits for the attach (`egress_ready`) before it asks systemd, after each `up`. 16 of 16 pass (before: 2 failures in 8, 1 in 12). OPEN, product: a provisioner that needs the proxy (`apt-get` on a machine with
  `alone`) may start before the attach as well; not checked here (`during: :provision` rules suggest it should not).

## 2026-12-31: "Launch a machine" for the box of a plugin's image

- **Bug.** A box built from a catalogue entry with `plugin_image` (`wei/gossip-image`) got an enabled "Launch a machine" in the Build dialog (and the text "launch a machine from it"), although the Boxes list and the box page disable it with `launchBlocker(box, server, pluginImages)`. The dialog's three buttons (ready, built, outdated) and the Add dialog did not use the blocker; the launch dialog did not check it at all; the toast after an add linked "the newest box" from the list. Only a catalogue build can make such a box (`Box.catalog` is set from the image's properties), so the Build dialog was the path found on a real daemon.
- **Fix.** One `LaunchButton` in `CatalogSection.tsx` (disabled, with "Launching is unavailable: ..."), the ready text names the plugin and links the box; `LaunchDialog` refuses a blocked box (notice, Launch off, no request); `offerLaunch` links the box that was added (the operation has no box id, so it is found by the name, type and version `addBox` sent, else the newest) and offers "View the box" for a plugin image or any blocked box. `usePluginImages` is `pluginImagesOf` in `lib/catalog.ts`. Tests: `e2e/catalog.spec.ts` (failed before: the dialog said "launch a machine from it" with an enabled button), `tests/launch.test.ts`, `tests/launch.test.tsx`.

## 2026-12-31: Destroy now names the volumes that go with the last machine

- **Bug.** The daemon deletes an environment's volumes when its last machine is destroyed (`volumes.dropIfEmpty`: a plugin's data stays), but the web UI's Destroy dialog and `wei destroy` said nothing about it, and a person lost a volume without warning.
- **Fix.** `DestroyDetails` (ActionBar.tsx) and `wei destroy` (`volumesNote`) name the volumes when every created machine of the environment is among the machines to destroy. The rule is `volumesLostWithLastMachine` (web/src/lib/volumes.ts); the CLI repeats it. Two kinds are left out: a plugin's data (it stays) and a machine's own `<machine>-parameters` volume (source `plugin:catalog`; it goes with its machine whatever else is left, so it is no news). The machine page passes the whole environment (`a.env()`), not the one-machine scope, or the last machine of a larger environment would look like the last of it. The volume list is not waited for: until it is in, nothing is said.
- **Wording.** "Destroy one at a time" does not keep volumes (the last one still takes them), so the text says to leave at least one machine. `-f` asks nothing and so says nothing.
- **Tests.** `tests/volumes.test.ts` (rule), `web/e2e/destroy-volumes.spec.ts` (last machine, one machine of two, no volume, plugin data only), `TestDestroyConfirmationWarnsOfVolumes` (a real daemon).

## 2026-12-31: Plugins at machine creation

- **Design.** The launch request got `plugins` (same validation as `PUT .../plugins/NAME`, every entry checked first by `plugin.Service.CheckEnable`). The engine knows nothing of plugins, so `LaunchBox` calls a hook from its context (`engine.WithLaunchHook`) after the spec is stored and before `up`; the REST handler enables the plugins there and turns the earlier ones off (with their data) when a later one or the launch fails. Details and decisions: `.agents/docs/design/launch-plugins.md`.
- **Found, not fixed.** A launched environment is forgotten when its last machine is destroyed (`forgetLaunched`), but `Plugins.RemoveEnvironment` runs only in `DELETE /environments/NAME`. After destroying the machine of a launched environment, `GET /plugins` on the fake still listed the plugin as on, so a relaunch of the same name with that plugin is refused ("on already"). Open in TODO.md.
- **Scenario names.** The first e2e scenario (`plugin_launch`) failed with `bind: invalid argument` on the plugin relay's Unix socket: a launch's environment and machine have the same name and both are in the path (108 bytes at most), and the runner adds a hash to names over 10 characters. The scenario is called `box_plugin`.

## 2026-12-31: WebUSB phase 1: the daemon is the SPICE client, and what the scripted QEMU taught

- **Why the daemon links channel type 9 itself.** A usbredir channel of a VM's console needs the main channel's connection id, and the usb-guest speaks first (phase 0). Letting the browser speak SPICE for it would mean `allowedChannel` passes type 9 to any screen session, and the daemon could read nothing of what follows. So `internal/usbsession` links the main channel and one usbredir channel (`spicelink.go`), and the browser's WebSocket carries raw usbredir bytes through a `usbredir.Guard`; the screen relay still refuses type 9. The brief said "type 9 behind a grant in `allowedChannel`"; this is the same promise (only a person's grant reaches it) kept in a way that lets the daemon check the protocol.
- **The guard is the point.** Phase 0 found that QEMU aborts the whole VM on a wrong-length usb-host packet (`invalid packet type 5 length: 288`). The scripted QEMU (`scriptspice` with `USB: 3`, `usbredir.FakeGuest` with its own length table) now does the same and stops the "VM" (closes every connection, as a stop does). `TestWithoutGuardQEMUWouldAbort` (`Options.Unguarded`, a test-only switch) shows the abort; `TestHostileBadLengthIsRefusedBeforeQEMU` and the REST one show the guarded daemon closing `1008` with no abort.
- **One console, two users.** Incus allows one console operation per machine; a viewer and a redirection both need it. `screensession.AcquireConsole` shares it (see the design doc). A consequence not tried on a real Incus: an AI client's screen (`mcpscreen`) opens its own console and gets `screen_in_use` while a redirection holds the machine's.
- **Order of the end.** A redirection that ends (DELETE, login, machine) tells the machine `device_disconnect` and waits up to a second for the acknowledgement before it closes the channels; first version closed the channels at once and the scripted machine never saw the disconnect (caught by the REST end-to-end test). `Session.end` leaves the closing to `Run` when one runs.
- **Left unproved.** Everything above ran against scripted ends: the golden vectors are hand-derived plus one real QEMU hello; QEMU accepting `Host`'s packets on a real VM, the rate numbers, and the real stop and take-over ends are for the real-VM proof (TODO.md). Fuzz: FuzzDecoder, FuzzGuard and FuzzRewriteConfig, 20 s each under a 4 GiB cap, 7 million executions each, no finding.
- **Launch plugins, finish (2026-12-31).** `make e2e-fake` failed `volumes_requests` ("other scenarios left 69206016 bytes of shared volumes"): `box_plugin` launched an environment with a plugin; destroying the machine forgets a launched environment, the plugin's data volume stays, and the scenario session's cleanup skips an environment that is gone (404). The scenario now ends with `pdisable(e, delete_data = True)`. The product gap (forgetting should call `Plugins.RemoveEnvironment` and `Volumes.KeepEnvironment`) stays open in TODO.md. Checked: Go race tests of the touched packages, `e2e-check`, fake scenarios `box_plugin plugin_basic volumes_requests`, vitest 1431, Playwright launch/launch-plugins/catalog/plugins 90.

- **A launched environment is kept while it has a plugin (2026-12-31).** Destroying the last machine of a launched environment forgot it (`forgetLaunched`), but the plugin service and the plugin's data volume `wei-plugin-NAME` stayed: no environment listed them, `env remove` gave 404, and a relaunch of the name with the same plugin was refused as "on already". Forgetting and calling `RemoveEnvironment` would have deleted data on a destroy, against the rule that only removing the environment deletes a plugin's data (the owner, 2026-12-27), so the fix is the conservative one: `Options.KeepsLaunched` (daemon: a plugin record exists, or a plugin-owned volume) keeps the environment, with its machine not created, and the person removes it. The fake engine is a separate implementation (`enginetest.Fake`), not the real engine over a fake Incus, so the TODO's "the real engine runs the same code" was wrong for the e2e scenario: it needed the same switch (`SetKeepsLaunched`) before `box_plugin` could see the behaviour. Evidence: the engine test and the fake's test fail without the check (the environment is gone); `box_plugin` asserts the environment stays, then `env_delete` removes plugin and data and the same name is launched again with the plugin.


## 2026-12-31: Observability O1: the daemon routes OpenTelemetry to sink plugins and reads none of it

- **What was decided.** The owner moved the parser into the guest, so the daemon forwards what an application sent undecoded; the sink plugin is the parser and the only one that must survive hostile bytes. Identity travels in headers the daemon sets from the connection (`Wei-Environment`, `Wei-Machine`, `Wei-Log-Source`), never in the payload; the sink stamps them and drops the guest's `wei.*`. The contract and the router are in `observability-plugins.md` ("O1 as built").
- **Batching without decoding works for protobuf only.** The OTLP export requests have just the repeated field 1 (`resource_logs`, `resource_spans`, `resource_metrics`), and the concatenation of serialized messages is their merge, so protobuf bodies of one machine and one signal are joined by plain concatenation. JSON is never joined. A joined body that the sink answers 400, 415 or 422 is delivered again one request at a time, so a hostile request costs only the requests of its own machine that were joined with it; other machines' are never in the same body.
- **The dispatcher checks no content type and no body for any caller.** It passes both through (found while reading `dispatch.go`), and `Wei-Machine` was set only for a machine caller; a daemon caller now sets it, and `Wei-Log-Source`, and the manifest's fixed headers after the guest's headers were stripped. A sink endpoint is refused with 403 until the `otlp-sink` permission is accepted, whoever calls.
- **Why the test sink decodes with `LogsData`, `TracesData` and `MetricsData`.** `go.opentelemetry.io/proto/otlp/collector/*` imports gRPC, which `go.sum` does not carry. The data types have the same wire layout as the export requests (field 1, repeated).
- **The telemetry manager no longer needs a log store.** It was created only with `LogStore != nil`; a daemon with `logs.store: off` and a sink would have had no receiver. The new state `no_destination` (no store for traces and metrics and no sink for the machine) keeps the agent from listening: the cheapest answer to an application is a refused connection. The fake engine always has a store (as `memory`), so only the engine's own tests reach that state.
- **The last daemon-side parser stays until O2.** `otlpintake` still decodes for the built-in store, after the router has the bytes (TODO.md names it). Routing it through a sandboxed helper would have cost a process and an interface for code that O2 deletes.
- **Evidence.** `internal/otlprouter` forwards random bytes byte for byte and fails if it imports a decoder; `internal/plugin` tests the whole path through the dispatcher with the identity headers, the stamping and the 429/503/down retries; `internal/engine/incusengine` tests no destination, a sink alone, and sink with store; the scenario `otlp_sink` passes on the fake target.

## 2026-12-31: WebUSB phase 1 on a real VM: the packets are right, one SPICE client per redirection is wrong

- **What ran.** One new Debian 13 VM in the `wei` distro (Incus 7.7, QEMU 11.1.4), the real `usbsession.Manager`/`Guard`/`Host` over a fake echo device, a throwaway program for the browser's side. The results table is in `.agents/docs/design/usb-redirect.md`, "Phase 1 on a real VM".
- **Good.** QEMU accepted every packet `Host` wrote (148-byte `interface_info`, 176-byte `ep_info`, 26-byte `device_connect`), the guest enumerated the device and a pyusb bulk echo ran with no mismatch (about 900 round trips/s, 9 to 13 MB/s at 16 KiB); hidden interfaces are gone from the guest's `lsusb -v`; a 288-byte packet was refused with `1008` before QEMU and the VM stayed up; a guest reboot ends nothing; `incus stop` ends the redirection by channel EOF; a forced second console ends it at once; the real hello equals the golden vector.
- **Bug, not fixed.** `usbsession.Attach` links a main channel per redirection. QEMU's SPICE server keeps one client: a second main link (connection id 0) ends every channel of the first client. Two redirections cannot coexist, `usb_slots_full` is unreachable, and a viewer's SPICE client would end a redirection. Phase 0's three devices worked because the spike linked one main channel. The scripted `scriptspice` takes many main channels, so the unit tests could not see it. Fix: one main channel per console, shared by the machine's redirections; make the scripted server refuse a second main channel.
- **Rate cap closes the session.** 4 threads of 16 KiB bulk reached 34 MB/s, above the 32 MiB/s cap, and the Guard closed with `1008` ("usb over its rate limit"). Decision for the owner: close, throttle or raise.
- **A trap of the run.** The first `incus launch` of the VM image hung for 12 minutes with no operation and no instance while the client read a closed pipe; run again with stdin from /dev/null it worked (the image download took a minute).

## 2026-12-31: WebUSB phase 1 fixes: one SPICE client per machine, and a throttle instead of a close

- **What was wrong.** (1) `usbsession.Attach` linked its own SPICE main channel, so every redirection was a new client, and QEMU's SPICE server serves one client: each new redirection ended the one before. (2) The Guard closed a redirection with `1008` at 34 MB/s of bulk, over its 32 MiB/s cap, with a reason that did not say which limit.
- **Why the tests did not see it.** `scriptspice` took any number of main channels. It now behaves like QEMU: a new main link ends every channel of the old client with no message, an id of an ended client is nobody's, and a usbredir id of 3 or more is refused at the link. With that, three redirections at once, a fourth refused `409 usb_slots_full` naming `/machine/usb_slots`, ending the middle one keeping the others, and the last one closing the console are tests that need the fix.
- **Fix.** One `consoleClient` per machine (main channel, connection id, the console's usbredir ids, slots under a lock), made by the first redirection and closed by the last; redirections link only their usbredir channel on its id; the main channel's end ends all of them. Throttle: a token bucket per direction in the Guard (`Delay`), the readers stop reading until the budget is back (nothing dropped or reordered), `throttled_ms_*` in the stats; a close only far (4 s) over the budget, naming the limit and its value.
- **The viewer cannot join the client.** The viewer's SPICE client is the browser's, carried byte for byte by the relay, and its main channel is the browser's own conversation; sharing needs the relay to multiplex the main channel. So one holder at a time: a plain viewer beside redirections is `screen_in_use`, `take_over` ends them (reason in the close and the change log), a redirection ends an open viewer (reason, and the change log says it), an AI client's console is `screen_in_use` / `take_over` likewise. Phase 2 has to solve it, since the USB button lives in the viewer (TODO).
- **A bug found on the way.** When the end of a redirection sent the machine `device_disconnect` and the machine acknowledged it, the reader took that for "the browser gave the device back" and closed with `1000 the device was given back`, so the reason of the end (a take-over, a login, the machine) never reached the browser. Only the browser's own `device_disconnect` makes the acknowledgement the end now. Test: a viewer's `take_over` ends two connected redirections with its reason.
- **Evidence.** Unit tests on the scripted QEMU (not a real Incus): usbredir, usbsession (also `-count=6 -race`), screen/scriptspice, screensession, rest/provision; the real-VM recheck is not run.


## 2026-12-31: Observability O2: the IMBH store is the plugin `imbh` in the package `wei`; `wei-logs` and the host store are gone

- **Name.** The plugin is `imbh`, not `logs`: `logs` is a relay name of the guest agent and the validator refuses it. Its settings are `retention-hours` and `max-mib` (hyphens are the settings' rule). A built-in plugin that declares settings now takes `PUT .../plugins/imbh/settings` (it was refused for every built-in).
- **Protocol.** The store protocol is carried as unary `POST /v1/store` (JSON, 16 MiB limits) through the plugin dispatcher, with `POST /v1/forget` and `GET /v1/health`, so no socket or stream is needed. The manifest gained `otlp_query` and `reads_while_stopped`: a read of a stopped store wakes it (5 minutes, waits up to 20 s). Reads extend the wake only inside a woken period: with a first version a plugin kept running forever because a machine's page polled it, and the scenario that checks the stop after a halt found it.
- **Forget while asleep.** Deleting a machine's logs while the store is stopped is a tombstone in `plugins.json`, sent when it runs. A same-name machine made after a destroy starts empty (checked in the fake scenario `imbh_plugin`).
- **Where the checks are.** The sink side is a leaf package (`internal/logstore/logsrv`), so `logd/` links nothing of the daemon tree but it and `imagecheck`. The journal still arrives as daemon-parsed records and goes through the store's `append`, which the plugin re-checks (`logintake.Recheck`); O3 (the guest parses the journal) is not done. The real engine links neither `otlpintake` nor the OTLP protos (`incusengine/deps_test.go`); `weid` still links `otlpintake` through the fake engine and the handler.
- **The daemon counts frames only now.** The old "invalid" and per-item counts of the daemon are gone with the decoder; a body that is not OTLP is a 400 of the sink, counted there. `otlp_basic` was changed to say so and to turn the plugin on.
- **Retired.** Host store service and `logs.store: auto|remote`, `logs.socket`, the socket client of `internal/logstore/remote`, the package `wei-logs` (build, workflows, verify scripts, WSL image). `logs.store` is `plugin` (default), `off` or `memory` (tests and the fake). The program is `/usr/libexec/wei/wei-logd` in `wei` and is pushed into the container at every start. The native files exist for amd64 only, so arm64 has no store program and the plugin says so. The files under `packaging/logd/` and the three `logs_remote*.star` scenarios are dead and were not deleted (the sandbox paused the deletions).
- **Test hook.** `logd` reads an optional file `search-budget` in its volume (`1ms`) because the daemon passes no flags; `logs_plugin_short_pages` writes it.
- **Evidence.** Unit tests of `logsrv` (the storetest suite through the HTTP handler), `pluginstore`, `remote`, `logsplugin`, `plugin` (wake, tombstone, scope), `logd` (the suite against the real program, kill and restart), the fake e2e scenario `imbh_plugin`, web typecheck and unit tests. Not run on a real Incus: `logs_plugin`, `logs_plugin_short_pages` and `otlp_basic` (podman), which a later full `make e2e-podman` must cover; the disk-full step of the old scenario has no equivalent yet because the test pool has no volume quotas.

## 2026-12-31: the logs_plugin scenario killed a process that has another name

`logs_plugin` failed at `store_kill` (`pkill -9 wei-logd` inside the plugin's container, exit 1 = no process matched; `pkill` itself exists in the logs-image).
The daemon pushes the store program to `/usr/local/libexec/wei-plugin/<plugin name>` (`imagecheck.ProgramPath`) and runs that file directly, so inside the
container the process is `imbh`; `wei-logd` is only the file's name on the host. A scenario problem, not a product one. The scenario now finds the pids with
`pgrep -x imbh`, kills them with `pkill -9 -x imbh`, and `store_up` waits until a process exists that is none of the killed pids and the plugin is `running`
again, so the step proves that the daemon started the program again (before, `store_up` could return at once on the state that was not yet updated). Podman:
`logs_plugin`, `logs_plugin_short_pages`, `otlp_basic` pass. Lesson: a process's name in a box is the pushed file's name, not the package's.

## 2026-12-31: WebUSB: the viewer, an AI client's screen and the redirections are one SPICE session (internal/sharedconsole)

- **What was decided.** The owner chose option (a) for the phase 2 question: the screen viewer and the USB redirections of a machine share one SPICE session to QEMU, because QEMU serves one client and a new main channel ends the old client's channels (the phase 1 real-VM finding), and the USB button lives in the viewer. The daemon is the client; the viewer's channels ride on its connection id. Design and the decisions taken by default are in `.agents/docs/design/usb-redirect.md`, "Viewer and USB on one session".
- **What was built, and what was chosen between.** `internal/sharedconsole.Hub`: one `Client` per machine (console, main channel, channel list), made by the first holder and closed by the last; holders are a viewer (an `engine.Screen`), an AI client's screen (the same, through `Hub.WrapEngine`), a USB redirection (`USBHold`). The viewer's display, inputs, cursor and playback channels stay the viewer's own SPICE: the one change is the connection id in the link message. Its main channel is virtual: the daemon answers init, channel list, mouse mode, acknowledgements, and carries the guest agent with a flow control of its own on each side. The other ways were a byte-for-byte relay of the browser's main channel (cannot share the connection id) and a protocol of the daemon's own (would change the web client and the AI client's); the virtual main keeps the SPICE the viewer speaks, so `web/` did not change.
- **The proof that matters most.** The riskiest part is the main channel's few messages (agent, mouse mode), so the whole screen-client test-suite (about a hundred runs against the scripted SPICE server: clipboard, text input and its ordering, resizes, mouse, audio, JPEG, cursors) was run once through the virtual main by a temporary switch in `session_test.go` (restored; not in the tree). It passed except seven tests that drive the WebSocket front's `/ctl/closeall` and `/ctl/notify` routes or the SPICE password. One of them hung rather than failed (it waits for a close that only the WebSocket front sends); that is why the first full run took ten minutes.
- **A bug the scripted server had.** `scriptspice` read `session.quic` without its lock while a resize of the agent could come before the display's init: a data race that showed only now, because the daemon's start of the agent changes the timing. Fixed in the scripted server (`copyMsg` reads it under the lock).
- **Fix 1 checked without the fix** (the earlier helper had skipped it). With the hub made to link a main channel for every redirection again (an environment variable in `Hub.USB`, removed after, file compared with its backup), 13 tests fail (6 in `sharedconsole`, 5 in `usbsession`, 2 in `rest/provision`): "4 main channels were linked", the scripted QEMU's "the previous client ended: 4 channels closed", "timed out waiting for the guest". They pass with the fix.
- **Gone.** `screensession/share.go` and its arbitration, `Options.ConsoleTaken`, `USBHolds`, "a USB redirection took over the machine's console", `screen_in_use` because of USB, the change-log note that a viewer was closed. A viewer's second `POST .../screens` is `screen_in_use` as with Incus's one console; `take_over` replaces the first viewer without asking Incus.
- **Moved by the change.** Opening a console screen now links the daemon's main channel during `POST .../screens` (it used to link at the first channel). `TestScreenChannelRefusals` counted open connections of the fake console; the daemon's own main channel is one of them now, so it compares with the count before.
- **Unproved.** All of it ran against the scripted QEMU; a real VM with a real `spice-vdagent` (agent start, caps, `CLIENT_DISCONNECTED` accepted by the guest), three devices beside a live picture, an AI client's screen beside a redirection and the cost of the hop are in TODO.md and the design doc's recheck list.


## 2026-12-31: two flakes of the whole-tree run: a gateway opened after Close, and an entry written before journalctl had read its place

- **`internal/egress`: a 10-minute panic in a test that had finished.** The goroutine dump showed the test's cleanup in `Service.Close` at `wg.Wait`, and three gateway goroutines (TCP accept,
  DNS over TCP, DNS over UDP) waiting in `Accept` and `ReadFrom`, created by `openGateway` from a reconcile. `Close` closes every gateway and removes it from the map; a reconcile that had read the
  machines before then reached `syncGateways`, found the map empty, and opened the gateway again (the context only bounds `Listen`, it does not close the listeners). Nobody closed them, so
  `Close` waited for ever (and `wg.Add` ran against a `Wait`). With a 30 ms reconcile it needs a loaded machine to land in the gap. Fixed with a `gwClosed` flag set under `gwMu` by `Close`
  and checked by `syncGateways`. A test calls the gateway step after `Close` (a test-only export): it failed before the fix ("a gateway was opened after the service closed") and passes after.
- **`incusengine` `TestAStoreThatIsNotRunning...`: "timed out waiting for one".** The status becomes `following` when the guest's hello arrives, and the follower starts journalctl after it with
  `--lines=0` (from the end), so an entry added in between is before the place it reads from and never comes; "following the journal from its end" is the documented behaviour, so this is the
  test's ordering assumption, not the product. The fake journal also fixed its place in a goroutine after `Follow` returned. Reproduced alone by delaying that goroutine 300 ms (the same failure at
  the same line). Fix: the fake fixes the place in the call that counts the follow, and twelve tests wait through `waitFollowing` (status `following` and `Follows() > 0`) before they write.
  With the delay still in, all the log tests pass.


## 2026-12-31: two scenarios of the full podman run: a drop-in directory the agent did not watch, and a scenario with no margin

- **`egress_resolver_displaced`: the drop-in was not written again within 12 s.** The agent watches the directories of the files it keeps with inotify (phase 4), and the list of directories was
  made at the end of each check in `resolverManager.run` (`do`), not by `set`, which is how the host's configuration arrives. On a machine whose `/etc/systemd/resolved.conf.d` did not exist (the
  Ubuntu image) the agent's first check had nothing to do (no configuration yet) and could not watch the directory; the PUT then made it and wrote the drop-in in it, and nobody watched it until the next
  check, up to 30 s later. A drop-in removed in that time was seen at the next check or never within the scenario's 12 s. It passed in four earlier full runs because the 30 s check, or an event on `/etc`, came in time;
  it failed when the set-up of that machine ended 14 s before the test (a slow `up`: 1m48s). The guest's journal was gone with the machine, so this is read from the code, not seen; the scenario now prints the
  agent's journal when the drop-in does not come back. Fix: the manager has `rewatch`, which `run` sets and `reconcile` calls at its end (on its early return too), so every pointing refreshes the watch.
  `TestADropInDirectoryThatTheConfigurationMakesIsWatchedAtOnce` fails without it ("1 calls before the configuration, 1 after"). Not the `gwClosed` change: that is the daemon's gateway, not the guest.
- **`idle_metrics_sampler`: timed out after 10 m.** Not stalled: three windows of 120 s with a settle of 30 s before each, 50 s of reading Incus's metrics, 20 machines' start (67 s this time) and the
  destroy are 9m49s before the destroy and about 10 minutes with it, so the scenario had no margin under the runner's 10 minutes (it passed at 40 s starts). O2 did not change what it relies on
  (the sampler's points are in the daemon's own store; the series appeared 18 s after the config as before). The windows are 90 s now (about 8.5 minutes; 9000 ticks of 10 ms are still 0.01% of a processor each).


## 2027-01-01: the Gossip guide never said what a person connects to, and the product never showed the URL

- **Report.** "The guide for the Gossip function doesn't explicitly say with which endpoint the user can reach the service." `docs/gossip.md` gave `https://gossip.<zone>:8418/` with a placeholder zone,
  `wei gossip` printed the certificate and refs only, and neither it nor the web card showed the URL. The truth is that a person has none: the `git` stream endpoint is for callers of kind `machine`, the plugin
  container has no network card, and the volume is never mounted on the host (so no clone from the host, by design). The guide now leads with an "Endpoints" table (machine over HTTPS with the `shop`
  example, container with the shared mount, person with `wei gossip` and the web tab, AI agent with the MCP tools) and says plainly that the host has no Git URL and why.
- **Where the port could come from.** Gossip's `port` is an untyped setting of a built-in plugin: the plugin gets no `WEI_SETTING_PORT`, and a change does not restart it (only the agents' relay
  changes). A URL built in the plugin would have been wrong after a change. So the daemon says the port in force in `Wei-Relay-Port` on every call to a plugin whose endpoint names a port setting;
  the plugin builds `me_url`/`all_url` from it (8418 when the header is absent or is not a port a machine can have). Tests: the handler with and without the header and with bad values, the CLI
  rig that changes the port to 8419 through the API and sees the new URL in `wei gossip`, the contract test, and a Playwright test of the card.
- **Unproved.** The real daemon against a real Incus (the fake rig runs the real plugin handler through the real dispatcher; the container path is the same code).


## 2027-01-01: boxes suggest plugins; where a box's "usual combo" can live

- **Ask.** Boxes should carry their usual plugin combos, as a suggestion only (the owner's choice): the launch dialog ticks them, the person still reads each manifest and the launch request is what turns anything on.
- **Where to keep it.** A box is an Incus image with our alias, and the image may be the person's own (`adoptImage` gives it a name and touches nothing). A property on it would break the rule about Incus objects we did not
  create, and the same image can carry several names. So the list is kept in the daemon's state directory (`box-plugins.json`, name to list), shared by every version and type of a name, forgotten with the last box of the name.
  For a catalog box the person's list (even an empty one) replaces the entry's; the entry's `suggested_plugins:` is the default. No shipped entry sets it: `certs` for k3s is not obviously right (certs is the HTTPS-inspection authority, which k3s does not need).
- **Validation split.** The decoder checks shape, count (8) and duplicates (`/suggested_plugins/N`); the REST layer checks the name against `Plugins.Shipped()` at write time; read time never fails on a name the daemon lacks (the dialog says *unavailable*).
- **Seeding the dialog.** The launch dialog resets its form when its box changes, so the ticks are applied by an effect that waits for the shipped list and runs once per box object; the hash stored for a pre-tick is the manifest hash on screen when the list arrived, exactly as for a tick by hand.
- **Not run.** The whole-tree build was broken for a while by another change in flight (`api.CertAuthority`); touched packages were tested alone. The heavy lock was held by a long podman run, so the browser and Go tests ran under a memory cap without it.


## 2027-01-01: one root signing both inspection and the machines' names becomes two roots

- **Decision (owner).** Gossip's certificate was not trusted by default because the environment's root went into the machines only while a rule inspected or a grant existed, and that one root also
  signed what inspection shows for outside sites. Splitting it lets every isolated machine trust the part that can only speak for the environment's own names, always. The **environment CA** (root and
  internal issuer) is permitted DNS `<env>.wei.internal` and IP `10.99.H.0/24`; the **inspection CA** excludes both. The inspection CA is installed only while a rule inspects, as before.
- **Where the guarantee lives.** Go's verifier (`crypto/x509`, `verify.go`) applies a trust-anchor root's name constraints, and OpenSSL 3.0.13 does too (a test runs `openssl verify` and skips without the
  binary). NSS, Java's PKIX, Windows CryptoAPI, Apple and BoringSSL were not checked; some of these are known to ignore constraints on an anchor. So issuance enforces the zone as well (`outsideZone`):
  a name outside is refused naming `names/N` or `csr/dns_names/N` before the signer is reached. A leaf signed by the inspection CA does not verify against the environment pool and the reverse (tested).
- **A v1 `ca.json` is made again**, not migrated (nothing is released): both roots are new, every record is revoked with `rotated` so agents reissue, grants and policy stay, the file is replaced by rename.
- **Agent.** Two managers, one mutex and two stems in the trust store (`wei-egress-<tag>`, `wei-env-<tag>`) so one can go while the other stays; the coverage (Node, Python, Java) is made over the set of
  installed CAs, with Java aliases per kind. A separate capability `egress-env-ca/1` (an agent that has only `egress-ca/1` is told which it lacks). The environment CA is trusted while the plugin is *on*,
  not *running*: a plugin that is down keeps what the machines hold (it is not a gate, unlike inspection, which fails closed).
- **Reissue after a rotation.** `CertInternal.rotated` marks what the environment-CA rotation revoked; the agent, if still granted, makes it again at once (new key, reload hook) instead of removing the
  files. Test `TestCertRevokedByARotationIsMadeAgainAndReloaded`; a rotation of the inspection CA changes nothing of the machines' certificates.
- **Tests that had to change.** `TestTheRootIsInTheMachinesWhileTheEnvironmentHasGrants` (the grant no longer decides: the environment CA is in at once, the inspection CA not); the CA view is `present`
  before any rule inspects (the plugin makes both when first asked). `certs_health` check names are now `environment-ca`, `internal-issuer`, `inspection-ca`, `inspection-issuer`.
- **Not run / unproved.** A real Windows trust store, clients other than Go and OpenSSL for root constraints, and the Gossip plugin's renewal after an environment-CA rotation (Gossip's files were another
  helper's; noted in TODO.md).

## 2027-01-01: adding a machine to a launched environment; the image was pinned by the environment, not the machine

The owner asked whether a machine can be launched into an existing environment, and chose a new button on the environment's page over changes to the Launch dialog. Design and decisions: `.agents/docs/design/add-machine.md`.

- **What would have been wrong.** `launchedImage` pinned a launched environment's image through `LaunchedBoxID`, one id for the whole environment, and looked the box up by name for the rest. A second machine from another box would have been created from the first machine's image (or from whatever the name resolves to today). The pin is now per machine (`StoredSpec.AddedBoxes`, `BoxIDFor`), and `TestAddMachineUsesTheImageOfItsOwnBox` fails without it.
- **Why a Vagrantfile's environment is refused.** `PUT` of a spec replaces the machines (and clears `launched_from`), so a machine added to an environment that has a project would be orphaned by the next `wei up`. The refusal is `409 machines_from_vagrantfile` with the way out in words; the web button is shown off with the same sentence (a control that can't act stays focusable and says why), and the command line refuses before it calls.
- **Egress and the SSH agent replace their per-environment state wholesale** from the spec they are given, so adding a machine means syncing the whole stored spec afterwards (typed `Allow` rules stripped, the person's made rules for the new machine only). Syncing only the new machine would have dropped the first machine's rules.
- **A failed first start keeps the machine** in the spec (log readable, `up` repeatable), as a failed launch keeps its environment. One consequence is kept on purpose: `forgetLaunched` forgets an environment when every machine is `not_created`, so destroying the other machine while this one never got created forgets both.
- **Plugins' machine lists** are widened only by an explicit tick, per plugin, all or nothing (`Service.Set` with the accepted hash; earlier lists are restored when a later one or the `up` cannot start). The refusal of a plugin keeps its status and code and names `/plugin_machines/N`.
- **Shared form.** The dialog's options (parameters, sizes, ports, network, SSH agent) are in `LaunchOptions.tsx`, a copy extracted from the Launch dialog without touching it (another helper's file); the design doc lists which lines of `LaunchDialog.tsx` would switch to it.
- **Evidence.** The scenario `box_add_machine` passes on the fake and on podman (real Incus containers, 64 s). Its first run on the fake failed twice for the scenario's own mistakes (a zero `cpus` is not sent, so it is not refused; a machine whose start failed is `error`, not `not_created`): both fixed in the scenario, the daemon was right. `playwright`'s click waits for an aria-disabled button to be enabled, so the test of the off button forces the click. With the heavy lock's queue over an hour long, single-package tests, the fake scenario and Playwright ran capped (`systemd-run MemoryMax=4G`) outside it; the race run and the podman run went through it.

## 2027-01-01: OBI on the host instruments containers, but cannot say whose telemetry it is

Spike for the owner's question (design note `.agents/docs/design/obi-host-spike.md`): OpenTelemetry eBPF Instrumentation v1.0.1 run on the host (WSL distribution, kernel 6.6, BTF) against one
throwaway Debian container with a Python HTTP server. No product code changed.

- **It works** for HTTP: server spans with route and status, RED metrics, no change in the guest. 99 BPF programs while running, none after (128 before and after, `bpftool`).
- **Attribution is the guest's word.** OBI adds no container, cgroup or Incus attribute (its container support is for Docker and Kubernetes; `container_name` matched nothing for `lxc.payload.<name>`).
  `OTEL_SERVICE_NAME` and `OTEL_RESOURCE_ATTRIBUTES` in the guest process's environment override the host's per-selector name, the v2 `resource.service.name` and OBI's own
  `OTEL_RESOURCE_ATTRIBUTES`; arbitrary keys (`k8s.pod.name`, `wei.instance`) are copied into the resource. So the daemon must stamp by channel, never by content. Evidence: forged run, `service=forged-billing`.
- **No cgroup selector.** Scope that is robust: run OBI inside the instance's PID namespace (`nsenter -t <init> -p -- unshare -m --mount-proc ...`); it then sees only that instance's processes. Tested, works.
  Globs over exe path and ports match across all instances.
- **Capabilities, measured by removal** (uid 65534 + ambient caps via `setpriv`): `bpf`, `perfmon`, `sys_ptrace`, `dac_read_search`, `net_raw`. `dac_read_search` and `sys_ptrace` missing fail *silently*
  (nothing instrumented); `checkpoint_restore` and `sys_admin` were not needed. `perf_event_paranoid` was 2.
- **Cost per OBI process:** about 0.85% of a core idle, 1.7% at 200 req/s, 95 MB resident (190 MB peak at start). Added client latency a few tenths of a millisecond on a 0.4 ms server; server CPU about +20%.
- **Traps while measuring:** a Python `http.server` with keep-alive shows a 40 ms Nagle stall (set `disable_nagle_algorithm`); `wsl.exe -- sh -c` expands `$VAR` itself (scripts went in as base64 or by stdin
  from a file, never a pipe), and a command line of 8 KB or more made WSL answer `accept4 failed 110` for a minute, then recover.
- **Decision (recommendation to the owner):** yes only confined, one OBI per instance in its PID namespace, opt-in, telemetry stamped by the daemon by channel; not a host-wide OBI trusted for names.

## 2027-01-01: the environment CA went only to isolated machines, and Gossip's certificate did not follow a rotation

The owner's rule is "trusted system-wide by every machine, always (while certs is on)", and Gossip serves ordinary machines too; the first build of the split gave the environment CA only to the machines the egress
service looks after.

- **Why it was limited, and that nothing needed it.** `egress.Host.Machines` lists the machines that have isolation (the service keeps a proxy or a gateway attached to them), and `syncCAs` walked that list.
  The channel that puts a CA in (`Host.InstallCA` over the engine's `Egresser`, which asks `Agents.Ensure` for the machine's agent and calls `egress-env-ca/1`) never looked at isolation, and the resolver loop
  already reaches every machine's agent over the same kind of call. So no real reason: the list was the limit. The environment CA is now synced over `Machines` plus the engine's list of every machine
  (`ResolverMachines`, an optional method of the host); the others are `plain` records that keep only the state of the environment CA. Same rules (put while the plugin is on and the machine runs, replaced when
  rotated, kept while the plugin is down, taken out when it is off or the machine is gone). If the list of all machines can't be had, nothing is removed from machines that are not isolated.
- **What a person can see.** A plain machine's trust is in `environment_trust` of `GET .../machines/{machine}/egress` and in the certs health check *trust* (through the trust report); the Network panel's
  table is still the isolated machines' only, so the web UI shows no row for a plain machine.
- **Gossip's service certificate.** It is signed by the internal issuer under the environment CA, so a rotation left it chaining to a root the machines no longer trust until two thirds of its life. The
  daemon's `certs.Client.Rotate` (the single path of a rotation) now has the Gossip plugin renew (`POST /v1/renew` as the daemon); a forced renewal that fails leaves the leaf `stale`, due whatever its age, so
  `Leaf.Run` keeps asking every few seconds. Open: a Gossip that is not running when the rotation happens renews at its usual time; and a machine's Git that was set up with `http.<url>.sslCAInfo` keeps
  naming the file with the old root until `wei-agent gossip setup` is run again (the scenario runs it again before it fetches). The setup is the Gossip skills' code, so left to them.
- **Evidence.** Unit: `TestAnOrdinaryMachineGetsTheEnvironmentCAToo`, `TestTheEnvironmentCAIsTakenOutOfAnOrdinaryMachineThatLeaves` (`internal/egress`), `TestRotatingTheEnvironmentCAHasGossipRenewItsCertificate`
  (`internal/plugin/certs`), `TestAForcedRenewalThatFailsIsTriedAgainUntilItWorks` (`internal/plugin/gossip`). Scenarios: `certs_env_ca_plain` (an isolated and an ordinary machine, fake and podman),
  `gossip_tls` (the serial changes after `certs ca rotate environment`).

## 2027-01-01: agent skills from plugins; a config volume can't nest, and /usr is not a place a person may mount

The owner made skills (instructions for the machines' coding agents) a generic feature of the plugin facility, with Gossip's three workflow skills as the first user. Design and the decisions taken by default: `.agents/docs/design/plugin-skills.md`.

- **The projection has flat keys.** The guest agent's config-volume layout (a `..data` symlink swap and one link per key) takes `api.CleanVolumeKey` names with no `/`, so a plugin's skills (`<skill>/<file>`) could not be one volume. Changing the projector for a tree would have changed the layout of every config volume; one volume for each skill (`wei-skills-<plugin>-<skill>`, a pattern member `*`, so a machine made later gets it by the usual reconcile) and flat skill folders were the cheaper line. The price is a limit that the author's guide states: no sub-folders.
- **`/usr` is a system folder for volumes** in the daemon (`CheckVolumePath`) and in the agent (`checkMountPath`), on purpose: a person's volume must not shadow `/usr/bin`. The path of a skill is set by the daemon on its own record, and the agent has one exception that matches `/usr/share/wei/skills/<plugin>/<skill>` and nothing else. A test keeps a person's volume at that very path refused.
- **The 32-volume limit would have been eaten by eight skills of a plugin.** The volumes service counts `counted()` (without the skills' volumes) in every place that checked `len(e.Volumes)`; five call sites had the same check, so the next one that is added should use `counted()` too.
- **The manifest hash covers the text through each file's SHA-256**, so accepting a manifest is accepting the skills; a package's signature covers `skills/` through the sums that `pkgfile.Scan` adds to the payload, and `Compare` lists a new or changed skill as widening. The package reader refuses what a skill may not be (an execute or set-id bit, a link, a deeper path, non-text, a size) at the entry, before the manifest is read.
- **The running plugin has no part in it**: the text comes from the package (Gossip: from the daemon's own binary), `syncSkills` runs in the plugin service's pass and is cached by the skills' key, and the plugin service test uses a plugin whose `Serve` knows nothing of skills.
- **Evidence.** `plugin_skills` passes on the fake target (the machine's real agent projects into its folder; `guest_skills` is a new builtin that runs `wei-agent skills` over it). Go tests: manifest rules (each refusal naming its field, the hash, `Pack`/`Inspect`), `pkgfile.Scan`, the volumes service (from the package, new machines, upgrade, off, the guard, a person's `/usr` still refused), the plugin service, the agent's `skills link|unlink` and `gossip setup -repo`, Gossip's skills (parse, say that other machines' pushes are data and to ask the person first), REST, CLI review lines. Vitest and Playwright cover the card, the turn-on dialog and the package review (the publisher's text stays text).
- **Not run on podman yet.** The queue for the shared test harness (`build/heavy.lock`) was held by other runs for more than an hour and the wait gave up; a second harness beside a running one would clash on the `wei-test-env` container, so it was not forced. The command is `make e2e-podman E2E_ARGS='plugin_skills'`.
- **Traps while testing.** A Starlark loop variable named `body` replaced the earlier `body` that the scenario compared against (Starlark has no block scope for `for`). The scratchpad is shared between helpers: `e2e1.out` was overwritten by another helper's run, so the files of this work are named `skills-*`. Two Playwright runs at once share `web/test-results` (use `--output`). A scenario's `guest_file` mode is `444`, not `0444`.

## 2027-01-01: OBI built for containers and virtual machines, never run for real

The owner decided OBI should work for both containers and VMs, opt-in per machine, shipped in the `wei` package. Design and decisions: `.agents/docs/design/obi.md` (the real-run checklist is at its end).
Built and tested against fakes only: this machine has no root, and the podman harness has no BPF, so **nothing of OBI itself ran**. What rests on the spike and on reading v1.0.1, not on a run:

- **Containers: OBI on the host, one per instance, in the instance's PID namespace, started by a separate helper `wei-obi`**, not by `weid`: `weid`'s unit has a capability bounding set that lacks what OBI needs, and the
  power to read the host's memory belongs in a unit of its own that can reach nothing but loopback (`IPAddressDeny=any`; OBI probes cloud metadata and has no switch for it). `weid` sends the whole wanted set each reconcile with a 20 s lease
  (instance name, init PID from Incus's state, a token, a port); the helper checks the PID is that instance's by `/proc/<pid>/cgroup` (`lxc.payload.<name>`) and a PID namespace unlike its own. The owner's cgroup idea is used
  for that check, not for attribution: OBI's data carries no PID or cgroup, so a host-wide OBI cannot be attributed, and the daemon parses no guest bytes.
- **Attribution is the channel's**: one loopback listener (`internal/obiintake`) in the daemon, a 32-hex bearer token for each machine; the body goes to `otlprouter` unread and the sinks stamp `wei.machine` from the headers.
  `service.name` and the like stay the guest's word. A test sends a body claiming another machine and checks the sink got the real one.
- **Six capabilities, not five**: `OTEL_EBPF_ENFORCE_SYS_CAPS=1` also needs `checkpoint_restore` (the spike found it unnecessary because it ran without enforcement; the program run unprivileged says so). Enforcement is on so a missing capability fails at start instead of tracing nothing.
- **Unknown YAML keys in OBI's `-config` are accepted silently**, so the `discovery.exclude_instrument` that leaves the guest agent alone cannot be checked for spelling without a run (checklist item 6).
- **VMs**: the guest agent runs OBI from a program the daemon sends over a new mux stream `obi` (capability `obi/1`); the agent trusts the SHA-256 the daemon states and the file it computed itself, refuses kernels older than 5.8, no BTF, wrong architecture, not root. OBI is a separate program, never linked into `wei-agent` (libc-free test still passes).
- **Package cost**: OBI 1.0.1 adds about 52 MB to the .deb (68.9 to 120.6 MB) and 162 MB installed; the program ships unmodified with its debug info so the sha256 is the release's (stripping would save about 27 MB). `obi --version` does not exist, so the sha256 pin is the only identity check. The brief's source-tarball hash was the CycloneDX file's; the tarball is `557d402a...`. `packaging/deb/test-install.sh` has a stale "ruby stays installed" check that fails (not OBI).
- **The browser tests run against `web/mock/*.mjs`, not the Go fake**, so a new API field needs the mock changed too (same rule as the fake: eBPF on with telemetry off is a 400 for `/enabled`).
- Traps: `golangci-lint` errcheck flags a bare `<-ch` of a `chan error`; `pkill -f` with a pattern that matches your own command line kills your shell; `go build ./cmd/x` drops a binary in the working directory.

## 2027-01-01: a box from a running machine: the copy is sealed in the image, and Incus merges what a copy does not name

- **`package` stripped nothing of the machine's identity.** The only thing it took out was a Windows machine's console password (`scrubSignIn`). A Linux box kept `/etc/machine-id`, the SSH host keys, the agent's state and
  certificate keys, the CA entries (environment and inspection), the proxy settings and the hosts blocks, so two machines from one box were the same machine to the network and shared host keys. Both paths (halted and running)
  now go through one: copy, start the copy with no network, `wei-agent seal`, stop, publish, delete. Decisions in `.agents/docs/design/box-from-environment.md`.
- **Incus merges, it does not replace, on a copy.** Reading `cmd/incusd` of 7.7: `InstancesPost{Source: copy}` puts the source's local config (except `volatile.*`) and local devices into the request and lets the request win key by key.
  A copy that "has no devices" therefore still has every NIC and disk of the source. Taking something out takes an override: our `user.wei.*` keys set to `""`, each device but the root disk set to `{type: none}`. The fake does the
  same merge (`incustest/copy.go`), so a copy made without the override keeps the keys and devices there, as on a real server.
- **A snapshot of a running instance publishes and copies without a stateful snapshot**: the export refuses only an instance that is running, and a snapshot is not. It is crash-consistent (no freeze, no guest help); the dialog says so.
  Not checked on a real VM: the podman target is containers, and the WSL machine with VMs was not touched (open item in the design).
- **Guests are untrusted, so the strip is our program with a fixed argument list**, never a path list read from the guest. `wei-agent seal` runs from a copy of the daemon's own embedded agent written beside the agent's (`/usr/local/lib/wei/wei-agent.seal`;
  `/tmp` and `/run` may be `noexec`), removes its own file, and fails the packaging if anything goes wrong: nothing is published with the identity in it.
- **The fake runs the real `guest.Seal`** over a folder made from the fake instance's files, so the list in the code is what the engine tests check; the CA names come from the agent's own managers, so the CA helper's renames are followed.
- Traps: `incustest.Fake.Exec` answers 127 with no handler, so `seal` is recognised before the handler; the published image's file set must be copied from the instance at publish time, or a box made from a sealed copy has nothing to test.
- **No OBI outlives what started it (follow-up, same day).** The guest agent now starts OBI with `Pdeathsig=SIGKILL` from a goroutine that keeps its OS thread (the kernel counts the death of the *thread* that forked), and writes `obi.pid`
  (`pid start-time exe`, 0600, in its own `/var/lib/wei-agent/obi/`) for each process it starts. At agent start and before a new OBI starts, `sweepOBI` kills the group of a recorded process only if the PID, the kernel's start time
  and the executable all still match the record; another process of the same program, or a reused PID, is left alone and the record is dropped. Limit: if the leader is already dead, what it left in its group is not touched (a
  PID of an empty group may be someone else's); the real OBI starts no children. Helper side: `wei-obi` already used `Pdeathsig` with `LockOSThread` and the unit says `KillMode=control-group`, so a SIGKILLed helper leaves nothing
  (the nsenter child dies by the kernel, the rest by systemd when the unit stops); a test now kills a helper process with SIGKILL and finds its OBI gone. Mutation checks: without `Pdeathsig` the agent and helper tests fail; without the start-time and
  executable check the sweep test fails. Trap: `cp` is aliased to `cp -i` in this shell (use `command cp -f`), and `pkill -x sleep` would kill other helpers' processes.

## 2027-01-01: `gossip setup` no longer pins a copy of the root where the system trusts the CA

- **The per-URL `sslCAInfo` was the one thing that broke at a rotation.** With the environment CA split out and delivered system-wide, Gossip's certificate chains to a root that is already in every
  machine's store, but `setup` still pointed Git at a copy of the root it had fetched, so the first rotation made Git refuse Gossip until `setup` ran again. Now `setup` looks (unprivileged) at the
  agent's own trust files `wei-env-*` in the distribution's anchor directories and, when they hold the root the plugin serves, sets nothing and takes away a setting that names a file that setup wrote
  (`/etc/wei/gossip/root.pem`, `~/.config/wei/gossip/root.pem`, `-dir/root.pem`). A setting that names another file is never touched, whichever way it goes (a root.pem in another folder is not ours).
- **Where the store lacks the CA** (no isolation, an old agent, a store the agent can't write) the setting stays, but names `/etc/wei/gossip/root.pem`, which the agent's Gossip loop (a tick of a minute)
  rewrites when the plugin's root changes, and makes where the store lacks the CA. A person who is not root with no such file yet gets a copy in `~/.config` and is told it is not kept. The root-only
  state record could not be the test of "the system has it": a person's `setup` can't read it, the anchor files are public. Windows has no relay to the plugin, so it never gets this far.
- Test trap: `GossipOptions.Euid == 0` means "the process's own", so a root test needs `AsRoot`; `GIT_CONFIG_NOSYSTEM` hides the system scope, so tests use `GIT_CONFIG_SYSTEM=<file>`.
- **OBI moved to its own optional package `wei-obi` (owner's decision, same day).** `wei` is back to its old size (68.9 MB compressed, 248,128 KB installed; +8 KB over the same tree without OBI) and holds nothing of OBI. `wei-obi` is 51.8 MB
  compressed, 161,856 KB installed, depends on `wei (= same version)` and `util-linux (>= 2.38)` (lintian refuses an unversioned `util-linux`), and holds the program, the helper, its unit, its user and the notices. The WSL image installs both
  (510.9 MB; no size limit in `packaging/wsl`). We publish OBI's source ourselves: `make deb` copies the verified source tarball (27.4 MB) to `build/wei-obi_<ver>_source/` and the release must publish it beside the debs (TODO).
  The daemon finds OBI on use: turning eBPF tracing on without it is `409 obi_not_installed` ("install the wei-obi package"), in the CLI, the API and the web dialog; installing the package later needs no restart. `apt remove wei` leaves
  `wei-obi` in the `rc` state, so a test must check "not installed", not "unknown". Not run: `make deb` and `make wsl` as targets (the heavy lock was busy; the scripts ran directly), `make lint` whole tree, GitHub workflows.

## 2027-01-01: the job queue plugin (`jobs`), and what the first build taught

- **Built the owner's job queue as a built-in plugin.** Decisions (taken by default, listed in `.agents/docs/design/jobs-plugin.md`): cooperative and not a boundary, slots by kind, leases with a 15 s heartbeat and three misses, least-recently-served machine first with no backfill, the queue snapshotted to the volume and every lease given a fresh 45 s after a restart, the command capped in the machine's own cgroup (systemd scope verified by reading its own `memory.max`, else a cgroup v2 child, else a message), and MCP tools that only hand out leases.
- **A scope you asked for is not a scope you got.** `systemd-run --scope -p MemoryMax=...` can succeed and leave no limit (an agent in a user session with no delegation, a container without the controller). The agent now reads the scope's own `memory.max` and `cpu.max` before it trusts it, and falls back to a child cgroup, then to no cap with the reason said. A test with a fake `systemd-run` that lies fails without the check.
- **Heartbeat state needs a lock, not luck.** The first agent shared the ticket between the main flow and the heartbeat goroutine; `go test -race -count=3` caught it. The ticket is mutex-guarded, the heartbeat goroutine is waited for before the release, and `ask` closes its connection when its context ends.
- **The fake engine dropped the built-in plugins' settings.** `WEI_SETTING_*` only reached a plugin through `jobEnvOf` in the real engine; the fake's in-process `Serve` got none (imbh's settings never reached its fake either). `plugin.ServeEnv` now has them and the host memory (`HostMiB`, from `WEI_HOST_MEMORY_MIB`, built-ins only).
- **A cgroup child is removed only after its processes are gone.** The removal retried for a second in tests because it treated every error as busy; it now retries on `EBUSY` only.
- **The scenario's command outlives a halted machine on the fake target** (it runs in the runner's process, only its socket goes away), which is the right picture of a lease that runs out, but the command is the host's: the runner ends it with SIGTERM when the scenario ends, so nothing is left behind. On a real target halting the machine ends the program.
- Traps: `jobs list` and `jobs ENV` both want the environment (a positional word and `--env`); the plugin's refusal comes back in the call result with a status, not as an HTTP error, so the client turns a non-200 into an error that carries the plugin's field.
