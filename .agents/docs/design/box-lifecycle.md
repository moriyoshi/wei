# Box lifecycle: the application inside a machine, its launcher and its hooks (plan)

Asked for on 2026-12-25, after the k3s options: "the box itself should be aware of the application's lifecycle inside, and be able to advertise the launcher".
Status: **phase 1 is built (2026-12-25, see *As built: phase 1* at the end); the rest is plan.** It replaces phase 5 (`reapply`) and open question 12 of [box-parameters.md](box-parameters.md), and it **absorbs** the catalog's `service:` section
and `first_boot` ([catalogue-boxes.md](catalogue-boxes.md)): they become one use of this, not a second mechanism. Nothing is released, so there is no alias for the old spelling.
Numbered questions for the owner are at the end.

## Decisions (the owner, 2026-12-25)

| # | Question | Decision |
|---|---|---|
| 1 | What a box knows | The box declares **how its application is launched** (the *launcher*: a systemd unit, or a command that the agent makes a unit of). Purpose: when a parameter changes after the application was launched, wei **prompts the user to restart the application**. Today such a change is refused. The prompt is in the web UI and in `wei up` on a terminal; without a terminal the change goes into files and "restart pending" is shown (what exactly is decided below). |
| 2 | Hooks | **First start / configure**, **upgrade**, **backup / restore**. No before-stop or destroy hook now. |
| 3 | Who | **Every box**, catalog entries and packaged boxes, with the declaration where parameters are (`entry.yaml`, the image property). The catalog's `service:` is migrated into it. |

## What exists

- **The first boot** (*As built: phase 2* of the catalog plan): the daemon sends the entry's scripts (up to 4 MiB) to the agent's `service/1` stream; the agent writes
  each to a 0700 file, runs it with `sh` as root with `WEI_CREDENTIALS_DIR` (and `WEI_PUBLISH_DIR` with `service-publish/1`), streams the lines (4096 characters, 4 MiB in all),
  keeps `first-boot.done` / `first-boot.failed` in `/var/lib/wei-agent/service`, kills the process group on cancel; 15 minutes by default. The daemon cleans the output of
  the credential values. **The scripts come from the daemon, so they are not in the box.**
- **The watch** (`service/1`, mode `watch`): `starting` until the first boot is done, `failed` when the unit is failed, `ready` when the declared port listens and the declared
  command has answered; reported on change and every 300 s; the host checks every report (`ValidServiceReport`) and writes a change-log line on a change of state only.
- **What is missing, found by k3s** (*As built: k3s's kubeconfig options*): an option is fixed at first boot, a change is refused (`Entry.ChangedOption`), there is no re-apply path, and
  nothing knows how the application was launched, so nothing can say "restart it" or "it was restarted since".
- **The architecture review** (2026-12-25, finding 4, "no common service contract") said that five side services are wired five ways; this design adds no sixth: it
  replaces `service/1` and puts the guest side of every box's application behind one capability.

## The declaration

One shape in both homes: `lifecycle:` in `entry.yaml`, and the image property `provision.lifecycle` (canonical JSON of the same, at most 8 KiB; written by `wei package --lifecycle FILE`,
read from a box file's `metadata.yaml` by the strict loader, a refused declaration refuses the box: all as for `provision.parameters`, and a foreign `provision.lifecycle` is dropped
like the other `provision.*` properties of an archive).

```yaml
lifecycle:
  launcher:                          # how the application is launched; exactly one of unit and exec
    unit: k3s.service                #   a unit the box has (was service.unit)
    # exec: [/opt/app/bin/serve, --port, "8080"]   a command: the agent writes wei-launcher.service from it (see below)
    # user: app                      #   exec only; default root
    # dir: /opt/app                  #   exec only; an absolute path
    restart_timeout: 300             # seconds the application may take to be ready again after a restart; default 300, at most 1800
  ready:                             # was service.ready: how the agent tells the launched application answers
    tcp: 6443
    exec: [/usr/local/bin/k3s, kubectl, --kubeconfig, /etc/rancher/k3s/k3s.yaml, get, --raw=/readyz]
  data: /var/lib/rancher/k3s         # was service.data: where its state is (backup, upgrade and the snapshot note use it)
  hooks:                             # scripts the box ships; each is {script, timeout}; all optional
    configure:  { script: configure.sh,  timeout: 120 }
    first_start: { script: first-start.sh, timeout: 900 }
    backup:     { script: backup.sh,     timeout: 1800 }
    restore:    { script: restore.sh,    timeout: 1800 }
    upgrade:    { script: upgrade.sh,    timeout: 1800, from: ["1.36"] }
service:                             # what other machines consume; only for a box that is a service (ports, credentials, connection, published)
  ports: [{ name: api, guest: 6443 }]
  credentials: { files: {...}, published: [kubeconfig] }
  connection: "https://{{host}}:{{port}}"
```

`first_boot:` and `options:` of an entry are gone (`first_boot` is `hooks.first_start`, `options` is `parameters`). `service:` keeps what *other machines* use; the entry loader refuses `unit`, `ready` and
`data` under `service:` saying they moved (`/service/unit`: "moved to /lifecycle/launcher/unit"), so nothing is read twice. A box with a `lifecycle` and no `service` is valid (a packaged web application:
launcher and health, no credentials volume); a box with neither is as a box is today.

**Hooks are scripts the box ships, in the box.** The script is a file of the box's file system under `/usr/lib/wei/hooks/NAME` (`NAME` matches `^[A-Za-z0-9][A-Za-z0-9._-]{0,63}$`). For a catalog entry the build
copies the files the entry names into the image there (root, 0755 directory, 0700 files) and the scripts are in the **recipe hash** (as they are today, so a changed script is an `outdated` box); the daemon stops sending script text.
For a packaged box the author put them there; the host never sees the text. The declaration holds names, not paths: the agent opens `/usr/lib/wei/hooks/NAME` itself, refuses a name that is a link leaving the directory or a file that
is not a regular file, and runs it with `sh` (a script with a `#!` line is run as `execve` of that file, which is the owner's choice of interpreter).

**Where a hook runs, as whom, with what.** Only in the guest, as root, by the guest agent; one hook at a time per machine (the agent holds one lock for the whole lifecycle target, so a `configure` waits for a `backup` and
a second `restart` is refused as busy). The working directory is `/`. The environment is the agent's tool environment (as for the first boot) plus:

| Variable | Meaning | Hooks |
|---|---|---|
| `WEI_HOOK` | the hook's name | all |
| `WEI_PARAMETERS_DIR` | the parameters volume ([box-parameters.md](box-parameters.md)); one file per answered parameter, the latest values | all |
| `WEI_CREDENTIALS_DIR` | the credentials volume, when the box has `service.credentials` | all |
| `WEI_PUBLISH_DIR` | where to leave files for the credentials volume (`service.credentials.published`; the limits of `service-publish/1`: 4 files, 8 KiB each, 24 KiB) | `first_start`, `configure` |
| `WEI_CHANGED` | the names of the parameters that changed since the application last was configured, comma-separated (at the first start: every answered one) | `configure`, `first_start` |
| `WEI_RUNNING` | `1` when the launcher is active now | `configure`, `backup`, `upgrade`, `restore` |
| `WEI_VERSION`, `WEI_FROM_VERSION` | the box's version, and the version of the machine or backup being moved from | `upgrade`, `restore` |
| `WEI_BACKUP_DIR`, `WEI_BACKUP_FORMAT` | an empty directory to write the dump into, or the directory of the backup to load and the `FORMAT` word its hook wrote | `backup`, `restore` |

**Inputs are files, never values in arguments or the environment** (the rule of the parameters design): a secret is read from `WEI_PARAMETERS_DIR/NAME` or `WEI_CREDENTIALS_DIR/NAME`.

**Exit codes.** `0` done. `3` **refused, nothing was changed** (the hook looked first and says no: the machine stays as it was and its state is not `failed`; the first line the hook writes to standard error is shown as the reason).
Anything else, or the timeout, is **failed**: the hook may have changed things; the machine's lifecycle state says `failed` with the hook's name and the exit code, and the next action says what to do (below). A hook that is killed gets
`SIGTERM` to its process group, ten seconds, then `SIGKILL` (as the first boot does).

**Timeouts.** The declaration's `timeout` (seconds) is clamped by the host: `configure` at most 600 (default 120), `first_start` 3600 (default 900, today's value), `backup`, `restore`, `upgrade` 7200 (default 1800). The request the
daemon sends carries the clamped number; the agent clamps again.

**Output.** Streamed as the operation's output, a line at a time (4096 characters, 4 MiB in all). The daemon cleans each line of **every secret value of the machine** (`CredentialValues`, which grows to the secret parameters), exactly as
for the first boot; the agent also cleans the lines before it sends them (it holds the same files), so that the guest's own log of the stream is clean. It is a mask of exact values: **a hook that prints a secret in another encoding
(base64, URL-encoded) is not caught**, so the author's guide says: do not echo a secret, and never `set -x` (the agent runs `sh` without `-x`, and refuses `-x`/`xtrace` in a `#!` line of a hook it can see, as a warning in the output). The text is the box's
word, shown as text only (never HTML or Markdown), and never stored in the change log.

**Outputs of a hook** are published files (above) and, for `backup`, the dump in `WEI_BACKUP_DIR`. The host takes only the listed published names, checks them (`host.ValidPublished`) and puts them into the volume it made; it takes nothing else
from the guest.

### The launcher

- `unit`: the agent uses `systemctl` (`is-active`, `restart`, `show -p ActiveEnterTimestamp`); the name pattern is today's `unitRe`. The unit is the box's own and is **not edited** by wei.
- `exec`: the agent **writes** `/etc/systemd/system/wei-launcher.service` from the declaration (`ExecStart` from the argv, `User`, `WorkingDirectory`, `Restart=on-failure`, `WantedBy=multi-user.target`; no `Environment=` with a value: the
  application reads its settings from files or `WEI_PARAMETERS_DIR`), `daemon-reload`s and enables it, at the first start and whenever the declared text differs. A file of that name that does not carry the agent's marker line is **not** overwritten (the
  agent says `unsupported: wei-launcher.service exists and is not ours`). It needs systemd; a guest without it answers `unsupported`, and every action that needs the launcher says so ("restart is not available: the machine has no systemd").
- After `first_start` succeeds the agent makes sure the launcher is running (starts it if not active). A box that needs it running *during* `first_start` (k3s, which waits for `/readyz` and publishes the kubeconfig) starts it itself.
- The agent never stops the launcher except for a restart, a `backup` or `upgrade` that the host asked for.

## Parameters: how a change is applied

Each parameter of the box says what a changed answer needs, in its declaration (an addition to [box-parameters.md](box-parameters.md)):

```yaml
parameters:
  - name: kubeconfig_mode
    apply: configure       # refuse (default) | none | configure | restart
```

| `apply` | Meaning | Example |
|---|---|---|
| `refuse` (default) | The answer is fixed at the first start. A different one is **refused**, naming the parameter, before anything is changed: `/machines/N/parameters/NAME: the machine was set up with "A"; destroy it and make it again`. This is what `ChangedOption` does today for every option. | PostgreSQL's `database` and `user` (they name data that exists), NATS's `user`, the object stores' `access_key` |
| `none` | The file in `WEI_PARAMETERS_DIR` is the whole change: the application, or the machine that reads it, takes the file when it likes. No hook runs. | a value an app reads on each request |
| `configure` | The `configure` hook must run; **no restart**: the hook makes the change take effect itself. The box must declare `configure` (`/parameters/N/apply`: "needs hooks.configure"). | k3s's `kubeconfig_mode` and `kubeconfig_group` |
| `restart` | `configure` runs first (when declared), then the **application must be restarted** for the change to take effect: this is what the prompt is for. | a setting an application reads only at start |

- **Defaults.** Omitted means `refuse`, so every parameter of the seven built-in entries behaves as today until someone reviews it. `password` (the daemon's own) is `refuse` and **stays** so: a different one given for an existing machine is refused at
  `/machines/N/parameters/password` (today it is silently ignored; the AGENTS rule says to refuse and name the field). Rotating a service's password is its own feature (question 12).
- **k3s.** `kubeconfig_mode` and `kubeconfig_group` are `apply: configure`. Its `configure` hook rewrites the two keys of `config.yaml` (atomically, 0600, the way `first-start.sh` does), then `chmod`/`chgrp`s `/etc/rancher/k3s/k3s.yaml`
  directly (k3s only rewrites that file at its own start, so the change is effective now; the config keys make the next start agree). It re-runs the checks that `first-start.sh` makes today (mode pattern, `getent group`) and exits `3` when the group
  does not exist, so a wrong group is a refusal with nothing changed and not a half-applied cluster. A `restart` is not needed, and the prompt never appears for these two.
- **The set of changes.** A change of several parameters is applied together: any `refuse` among them refuses the whole `up` (nothing written); otherwise the files are written (one generation), `configure` runs **once** with `WEI_CHANGED` naming all of them
  (only if any needs it), and the machine is pending restart if any is `restart`.
- **Build-time parameters** are not here: they pick another box (a variant); a machine never changes box by `up`.
- **Secrets.** A changed secret is applied as any other (`***` means keep). `WEI_CHANGED` carries names only.
- **A Windows machine** has no hooks (the agent answers `unsupported`): a parameter whose `apply` is `configure` or `restart` is refused for it at `/machines/N/parameters/NAME` (`none` and `refuse` work).

### What "pending restart" is

The **agent** decides it, from files it already holds, so nothing secret leaves the machine:

1. After `first_start` and after each `configure`, the agent records `applied.json` in `/var/lib/wei-agent/lifecycle` (root only): for every parameter whose `apply` is `restart`, the SHA-256 of the value file **and the time** (a stamp of the last run
   hook), and the launcher's start time (`ActiveEnterTimestamp`) when the hook ended.
2. The application is **pending restart** when some `restart` parameter's file differs from the stamp **recorded at its last launch**, and the launcher has not started since the last `configure`. A restart done by anyone (`systemctl restart`, a crash
   and the unit's own `Restart=`, a reboot) clears it by itself: the agent compares the unit's `ActiveEnterTimestamp` with the time of the last `configure`.
3. It reports **the names** (and each one's `apply`), never a value or a hash, in the watch stream; the host checks them against the declaration (a name the box did not declare as `restart` is dropped) and publishes `Machine.lifecycle.pending`.

A machine whose agent is too old to say (no `lifecycle/1`) shows `pending: unknown`, and a change of a parameter whose `apply` is not `refuse` or `none` is **refused for it**, naming the parameter and "update the guest agent" (never applied to the file only).

## The restart prompt

**API** (first, in `api/openapi.yaml`):
- `Parameter.apply` and `LifecycleDecl` (`CatalogEntry.lifecycle`, `Box.lifecycle`, `PackageRequest.lifecycle`).
- `Machine.lifecycle`: `{supported, phase, launcher: {kind: unit|exec, state}, pending: [{name, apply}], backups: [...], last: {hook, ok, exit, at}}`. `phase` is `idle`, `first_start`, `configuring`, `restarting`, `backing_up`,
  `restoring` or `upgrading`; it is the operation in progress, set by the daemon. `ServiceStatus.state` stays and is the same watch's `ready`/`starting`/`failed`/`unknown`; a box with no `service:` has the state in `lifecycle.launcher.state` only.
- `POST /environments/{env}/machines/{machine}/:restart-app` (202, an operation `app_restart`; body `{}`): the agent restarts the launcher, then waits until the watch says `ready` (up to `restart_timeout`). It is **not** the machine's restart
  (`:reload`), and a machine that is not running or has no `launcher` is refused at `/machine/lifecycle/launcher`.
- `PUT .../spec` and `:up` take the change as today. `:up` gains `restart_app: bool` (default `false`): when `true` and the machine is pending restart after the apply, the operation continues with `:restart-app`. The operation's result names
  what is pending, so every client can show the same prompt from one answer (`Operation.result.lifecycle_pending`).
- Events: `Machine` changes (the existing `machines` state event) carry `lifecycle`; operations `app_restart`, `backup`, `restore`, `upgrade` appear in the operation list with steps and Cancel; **the change log** gets kind `lifecycle` lines (`configure`, `restart`, `pending` set or cleared, `backup`, `restore`, `upgrade`) with a hook name, a result and the names of parameters, never a value or the hook's text.

**Order inside `wei up` for a changed parameter** (the machine runs):
1. Refuse any `refuse` change, any unknown name, any value that fails its pattern (`ParameterErrors`): before anything is written.
2. Write the parameters volume (one generation) and the stored spec (secrets held as designed).
3. Run `configure` (if any needs it) through `:configure` of the agent; its output is the operation's. A failure is `up`'s failure with the hook named (exit `3`: a refusal naming the reason, the files are put back to the old values; any other failure leaves
   the new files in place and says so: *the answers are saved and the application is not configured; run `wei up` again or change the answer*).
4. If `restart` is pending: the CLI asks, the web shows the banner (below). The operation ends `ok`, with `lifecycle_pending` set.

**`wei up` on a terminal** (the CLI asks after the operation, with the names from the result):

```
db: kubeconfig_mode applied. The application needs a restart for: log_level
Restart the application on db now? It will be unavailable for up to a minute. [y/N]
```
`y` calls `:restart-app` and shows its output; anything else leaves it pending and says `wei app restart db` does it later. `--restart-app` answers yes without asking, `--no-restart-app` answers no; **no terminal is "no"**.
(`wei app restart MACHINE`, `wei app status MACHINE` are the new commands; `wei status` shows `restart pending` next to the machine's service state.)

**Without a terminal** (stdin not a terminal, `--no-prompt`, a REST client, an AI client): the change is applied to files and by `configure` as above, and **the application is never restarted unasked**. Cautious here means: the person's data is
in the application, a restart may drop connections and, on a bad configuration, may not come back, so restart is an explicit act. `wei up` says `restart pending for: log_level (db)` on standard error, exits `0` (the Vagrantfile was applied; a
non-zero exit would make a script fail on something it cannot fix), and the state stays visible until a restart happens. Whoever wants it automatic (CI) passes `--restart-app`.

**The web.** The machine page shows a **banner** under its header when `lifecycle.pending` is not empty: "log_level changed. The application needs a restart to use it. **Restart application**  Not now"; the button calls `:restart-app` (a confirmation
that says what is unavailable and for how long: the box's `restart_timeout`), then follows the operation. The same word is on the machine's row in the environment page and in the **Settings** tab beside the changed parameter ("applied after restart"). A change made in
the web's Settings (a spec `PUT` and `:up`) ends in the same banner; the web never restarts in the same click as the save. The state is in `Machine`, so a second window and the CLI show it too; a restart by anyone clears it.

**If the restart fails** (the unit does not start, or is not `ready` in `restart_timeout`): the operation fails, `service.state` is `failed` or `starting`, the banner says "the application did not come back: <detail>" with the operation's log. wei does not
roll back (the previous configuration is not kept): the person changes the parameter back and runs `up` again, which makes it pending again; a pre-change snapshot is the person's own (a button "Take a snapshot first" in the confirmation dialog, off by default).

## Status and health: `service.ready` and the lifecycle

- `lifecycle.ready` (the old `service.ready`) is the **health of the launched application**: the agent's check is unchanged (the kernel's table of listening sockets and the command that has answered once; it asks the box's command quietly).
- The watch reports one state for the application: `starting` (first start not finished, or the launcher is not active yet, or its `ready` has not answered), `ready`, `failed` (unit failed, a hook failed, or a first start failed), `unknown` (machine not running or agent silent). `ServiceStatus.state` and `lifecycle.launcher.state` are that value.
- **During a hook the application's state is not shown as failing**: `Machine.lifecycle.phase` says what is going on, and the change log's `not_ready`/`ready` lines made by a restart say so in their detail (`restarting`), so a restart is not a page of incidents. The first observation is still a baseline.
- **A restart resets the agent's memory that the `ready` command answered**, so a restarted application is `starting` until it answers again, and `:restart-app` returns when the state is `ready` (or fails with the last detail).
- A **failed hook** is `failed` with `lifecycle.last = {hook, ok:false, exit}`; it clears when the next action of that hook succeeds. A refused one (exit `3`) is `last.ok:false, refused:true` and leaves the state as it was.
- A box with a `launcher` and no `ready` is valid: the state is `ready` while the unit is active (a unit that is active is the only thing known); wei says so in `wei box catalog show` and in the author's guide, and recommends a `ready`.

## Hooks in detail

### First start / configure
- `first_start` is today's `first_boot`: **once per machine**, after the machine starts and the credentials and parameters are in it, before the Vagrantfile's provisioners; the agent keeps the mark `first-start.done` (a retry after failure clears
  `first-start.failed`). It must be **idempotent up to the point it fails**: the next `up` runs it again.
- **`configure`, if declared, runs first at the first start**, with `WEI_CHANGED` listing every parameter, then `first_start`. One piece of code puts parameters into the application's files, once, for the first start and for every change (question 1).
  A box that must create something before it can configure it does that in `first_start` and has no `configure` (PostgreSQL today).
- After a change, `configure` runs while the application runs (`WEI_RUNNING=1`); it must not stop or restart the launcher, and it must leave the application working with its current launch (it writes for the *next* start, or, for `apply: configure`, makes the
  change live itself, like k3s's `chmod`). It may be run when nothing changed in a way it cares about (`WEI_CHANGED` is the list); it must be idempotent.
- On a **halted** machine the change is files and a stored `pending configure`; the next `up` starts the machine, then runs `configure` and, if `restart` is pending, restarts the application **without a prompt** (the person's act is the `up`, the application has been running for
  seconds, and nothing is to be lost). A brief start with the old settings is the cost (the launcher is the box's unit, which systemd starts before the agent can run `configure`); a box for which that is not acceptable makes the unit not start by itself until
  `first_start` or `configure` has marked it (`ConditionPathExists=/var/lib/myapp/configured`), and says so in its guide.

### Backup / restore
- **`backup`** writes a consistent dump of the application's data into `WEI_BACKUP_DIR` (`pg_dumpall`, `mariadb-dump --single-transaction`, `k3s etcd-snapshot save`, `valkey-cli --rdb`, a file copy after the box's own flush) while the application runs
  (`WEI_RUNNING=1`; a box that needs it stopped says so by its own script, which stops and starts the launcher itself). It may write a file `FORMAT` (a word, at most 64 characters, `^[A-Za-z0-9._-]+$`) that `restore` is given. Exit `3` when it can't now (the
  application is not ready).
- **`restore`** loads a backup into the application. The agent gives it `WEI_BACKUP_DIR` (read), `WEI_BACKUP_FORMAT`, `WEI_FROM_VERSION` (the backup's box version) and `WEI_VERSION`. It is **destructive** (the application's current data is replaced): the host asks for it explicitly (`restore`
  needs `confirm: true` in the request; the CLI and the web ask), takes an Incus snapshot named `wei-pre-restore-<id>` of the machine first (the person may say `--no-snapshot`), and the restore runs with the application running unless the hook stops it. A failure leaves the snapshot
  and says so; wei does not restore it by itself (the person decides).
- **Where a backup is.** The agent makes `WEI_BACKUP_DIR` = `/var/lib/wei-agent/backups/<id>` (root only; `<id>` is `YYYYMMDDThhmmssZ-N`), writes `manifest.json` (id, time, box, box version, the application's `FORMAT`, size, `ok`) after the hook succeeds, and keeps the last **3**
  (more by a machine setting later; the oldest is removed first, never one that a restore uses). `lifecycle.backups` lists id, time, version, size and ok (the agent's word, validated: counts and sizes bounded). **The host never reads a dump**: it is the guest's data, large, and
  untrusted. A person who wants it out uses what they have (`wei ssh`, `wei cp`, a shared volume). A machine may be given a **backup volume** (a `shared` volume of the environment, mounted by the person at a path, named by `i.backup_volume "NAME"` in a later phase) and then
  `WEI_BACKUP_DIR` is a directory in it, so the dump outlives the machine; until then a destroyed machine takes its backups with it, and `wei destroy` says so when any exist (a note, not a refusal).
- **Secrets in a backup.** A dump holds the application's data, which may hold secrets of its own. It is the machine's disk, as a snapshot is: root-only directory in the guest, **no secret parameter or credential is written into `manifest.json`**, and restore takes
  its own machine's parameters, not the backup's. A backup of version V is restored only into a machine of the same box lineage and a version that the box says it can load (`hooks.restore.from`, default: the same version only; `/machines/N/restore/version` refuses otherwise,
  naming both versions).
- **What it is not.** It is not the machine snapshot: an Incus snapshot is the file system at one moment, crash-consistent for the application and including `/var/lib/wei-agent/backups`, and it does not include volumes ([volumes.md](volumes.md)). It is not packaging either
  (`wei package` publishes the machine's disk as a box). The three together:
  - **Machine snapshot and environment snapshot** stay as they are. Phase 4 adds `--app-consistent` to `wei snapshot save`/`push` (and the web's snapshot dialog): run `backup` first, so that the snapshot contains a dump, then snapshot. In an environment snapshot it applies to
    every machine that has a `backup` hook; one that refuses (exit 3) fails the snapshot naming the machine unless `--best-effort`. Off by default (it can take long and writes to the disk).
  - **Packaging** (`wei package`): the agent's lifecycle state (`first-start.done`, `applied.json`, backups) is **removed from the image before it is published** by a `reset` request to the agent (a new mode, no hook; the machine is stopped first as packaging does), so that
    the new box's machines run their first start. The application's own data is on the disk and goes into the box, as for any package: the request warns, naming the box's `data` path and the secret parameters, as for secret answers (question 6 of the parameters design).
  - **Volumes.** A `shared` volume is not in a backup; the credentials and parameters volumes are the daemon's and are made again for a new machine. `lifecycle.data` that lies on a mounted volume is noted: a machine snapshot does not contain it, and `backup` is then the only
    consistent copy.

### Upgrade
Today a machine never changes box: `config.vm.box = "wei/postgres-18"` for a machine made from 17 is `spec_pending`, the machine is unchanged, and `up` says so. **This design keeps that and makes "moves" an explicit act**:

- **`wei upgrade MACHINE [--box NAME]`** (`POST :upgrade`, an operation; the web's machine page offers it when the box the Vagrantfile now names, or a newer build of the same box, is built and `from` allows it). `up` never upgrades; it says `box wei/postgres-18 is not
  what db was made from; wei upgrade db moves it` when the box has an `upgrade` hook that accepts the move.
- **What it does**: (1) preflight, see *refuses*; (2) `backup` of the old machine (its `backup` hook, required); (3) an Incus snapshot `wei-pre-upgrade-<id>`; (4) stop; **replace the machine's root file system
  with the new box's image, keeping the Incus instance, its devices, volumes, addresses and the volume memberships** (Incus's `rebuild`; it is not in the engine yet and is the first thing to try on a real Incus); (5) start, the agent installs, the daemon marks the first start
  as done for the new root (the new image has none of the old marks; the application's data comes back by `restore`), `configure` runs; (6) `restore` of the backup of (2), with `WEI_FROM_VERSION` the old version; (7) the **`upgrade` hook**, run in the new system after the data is
  there, with `WEI_FROM_VERSION` and `WEI_VERSION` (PostgreSQL: `ALTER EXTENSION ... UPDATE`, `vacuumdb --analyze-in-stages`, a check that the data directory is the new major; k3s: nothing) and the application's launcher restarted; (8) wait for `ready`.
- **On failure at any step** the machine is `failed` with the step named, **the snapshot is kept**, and the operation's last line says `wei snapshot restore db wei-pre-upgrade-<id>` returns it (the person decides: a failure after the data is loaded may be fixable).
  The rebuild replaces the root, and the backup is in the old root, so the backup must be somewhere that survives it: for the move the daemon makes a daemon-owned
  `<machine>-upgrade` volume (mounted at `/var/lib/wei-agent/upgrade`, `WEI_BACKUP_DIR` of step 2 is in it), deleted when the move ends well and kept on failure. This is one reason upgrade is last.
- **It refuses** (a refusal names its pointer, nothing is changed): `/machine/box` the machine's box has no `upgrade`, `backup` and `restore` hooks all three (a box that cannot take its data out and in cannot be rebuilt over); `/machine/upgrade/to` the target is the same version
  and recipe (nothing new), is **older** (a downgrade is never done), or is not in the target's `hooks.upgrade.from` (an explicit list of versions it can take; no ordering is guessed from version strings); the target box is not built, or is another lineage (a different catalog entry or
  a different box name); the machine is not running (the application must be up to be backed up), is `failed`, is pending a restart (a change is not finished), has `spec_pending` for anything but the box, or has an operation in progress; the agent lacks `lifecycle/1`; the machine
  is a Windows machine, or its box is an image of an image server (no declaration). Preflight is host-side only: it reads the declaration and the machine's state and never runs the box's code to decide.
- **Waits.** The mechanism needs Incus `rebuild` in the engine, a fake that behaves like it, and a real-Incus run: phase 5. Phases 1 to 4 do not move machines, and the `upgrade` hook is declared and validated from phase 1 so that boxes can ship it. The alternative that needs no `rebuild` is
  "make a new machine from the new box and `restore` the backup into it" (a person can do it today with `backup` and `restore`; the machine's name is the only thing lost).

## The agent: `lifecycle/1`

`service/1` and `service-publish/1` are **replaced** by one capability, `lifecycle/1` (target `lifecycle`, `api.CapLifecycle`; the Go identifiers, the stream, the follower in `incusengine/service.go` and the fakes in `incustest` are renamed and extended; nothing is released, so the old names are removed).
Modes of the stream: `watch` (as today, plus `launcher`, `pending`, `phase`, `backups`), `hook` (one of `first_start`, `configure`, `backup`, `restore`, `upgrade`, with the clamped timeout, the environment names above and the list of published names), `restart` (the launcher), `reset` (package).
The request carries **no script text**: the hook name only (the script is in the box). One stream carries one request; the agent's lock makes them one at a time.

- **An older agent** (no `lifecycle/1`): the existing rule (`Engine.agentOldText`): `up` of a machine whose box declares a launcher or hooks fails **before** the application is set up, naming `wei agent update` (a box with only `parameters` and `apply: none` or `refuse` is unaffected);
  a running machine shows `lifecycle.supported: false`; `:restart-app`, `:backup`, `:restore`, `:upgrade` answer 409 with the agent-too-old text; a changed parameter whose `apply` is `configure` or `restart` is refused for it (above).
- **Windows**: no capability; the declaration of a box that would run on Windows is read but `lifecycle` actions answer `unsupported` (as the service does).
- **Limits** the agent enforces: one hook at a time, 4 MiB of output a hook, 4096 a line, a clamp on timeouts, 3 backups, the published-file limits, no hook name outside `/usr/lib/wei/hooks`.

## Untrusted boxes

A packaged box is someone else's code, and it **already runs as root in the machine** (its init, its agent-visible files, its `provision.*`). A hook adds no power inside the guest, but a hook *does* receive things a boot script does not: the parameters volume, the credentials volume and the
published files. So:

- **The host never**: runs, reads or interprets a hook or a dump (it sees names and numbers); takes a path, a command, an address or a unit name from the declaration for anything on the host (the unit and the hook names are used only in the guest, by the agent, and checked there);
  lets a box ask for an Incus setting (`grants` is a catalog-entry-only list of names, `/lifecycle` has none: a packaged box that has one is refused at `/lifecycle`); trusts a published file beyond the list and the limits; puts a hook's text in the change log, the operation list
  of an AI client or an event; lets a declared timeout exceed the clamp; or counts a guest's report of `ok` as verified (the UI says "the box reports it ran", not "verified").
- **The declaration is hostile input**: sizes capped (8 KiB; five hooks; names matching their patterns; `from` at most 16 versions of 64 characters; the argv of `exec` at most 32 words of 1024; no control character in any text); parsed by the one strict loader that parameters use (`catalog.ParseLifecycle`);
  a declaration that fails refuses the **box** at add, naming the pointer. A box that claims every parameter is `apply: none` hides a pending restart: harmless. A box that claims `restart` for everything only shows a prompt the person may decline.
- **A box's author receives the answers** a person gives for it (including secrets, through `WEI_PARAMETERS_DIR`). That is what a box that asks for a licence key is. The launch dialog and `wei up` show **where the box came from** (built-in, the administrator's catalog, a file or a URL the person added,
  packaged by the person) next to the form and the prompt, and for a box that is not the catalog's, a line that says its author's code receives what is typed.
- The hooks run **in the guest only**, so a hostile hook can damage that machine and read what the machine's agent can read (its volumes), and nothing on the host. The pre-restore and pre-upgrade snapshots are the host's, made by Incus, and so cannot be altered by the box.

## MCP and AI clients

- The new actions are **not tools** and are not reachable by the introspection endpoint (a guest's AI asks the host for nothing here; it can already run `systemctl` in its own machine). `machines_list` and `observe` may show **state**: `lifecycle.phase`, `pending` names with `apply`, `last.ok`
  and the backups' ids and times: names, never values; any text of the box (a hook's detail, a title) is quoted as data and cut, as `screen_apps` does.
- A new grant kind `lifecycle` (`MCPAllow`, the way `terminal`, `screen` and `observe` are; existing tokens do not get it) would allow, per machine allow-list: **restart** (`restart_app`) and **backup** (`backup_run`): they interrupt or write but destroy nothing. **Restore and
  upgrade are never tools**, for any grant: they replace the person's data, and a restore asks a confirmation that a tool cannot give. An AI client that drives `wei up` through a terminal tool answers the prompt as it would for `sudo` (the no-terminal rule does not apply: it sees a
  terminal), which is the same as the rule in the parameters design; the prompt says what will be unavailable. No tool gives a parameter value or a secret.

## How it fits the parameters phases

[box-parameters.md](box-parameters.md) phases 1 to 4 stand (the declaration, secrets, build-time answers, packaged boxes); this design **replaces phase 5** (`reapply`, the `service.reconfigure` steps and `engine.ParametersChanged`). `ParametersChanged` stays as the one function that
tells `up` which names changed, and returns, for each, its `apply`. The hook needs `ParseParameters` to accept `apply` (**defaulting to `refuse` in phase 1, which is today's behaviour**, so the `reapply` key is dropped from the parameters design and `apply` takes its place).
The parameters volume and `WEI_PARAMETERS_DIR` are what the hooks read (phase 1 of parameters), so the lifecycle phases below start after parameters phase 1.

## Phases

1. **Declaration and migration** (no new behaviour): `catalog.ParseLifecycle`; `service.unit/ready/data` and `first_boot` move into `lifecycle` (the seven entries edited once, hash tests updated); hooks are copied into the image at build (`/usr/lib/wei/hooks`); `lifecycle/1` replaces
   `service/1` with the old modes (`first_start`, `watch`) over the new names; `Box.lifecycle`, `CatalogEntry.lifecycle`, `provision.lifecycle`, `wei package --lifecycle`; `apply` accepted and `refuse` enforced as `ChangedOption` does. Done when every existing service scenario passes unchanged.
2. **Configure and restart**: `configure` hook, `apply: none|configure|restart`, `ParametersChanged` through the agent, pending detection, `Machine.lifecycle`, `:restart-app`, `up --restart-app`, the CLI prompt and `wei app restart|status`, the web banner, the change-log lines. k3s's two options become `apply: configure`; the refusal test for them is replaced.
3. **Backup and restore**: hooks for postgres, mariadb, valkey, nats, k3s; the agent's backup directory, retention, manifest; `:backup`, `:restore` with confirmation and the pre-restore snapshot; the web and `wei backup|restore`; `--app-consistent` snapshots; the package `reset`.
4. **Exec launchers** and packaged boxes' lifecycle (`wei package --lifecycle`, box-file metadata reading, the provenance line) if not done in 1; MCP grant `lifecycle`.
5. **Upgrade**: engine `Rebuild`, the daemon-owned `<machine>-upgrade` volume, `:upgrade`, the web's offer, the hooks for postgres (17 to 18) as the first real case.

## Refusals

| Pointer | When |
|---|---|
| `/lifecycle`, `/lifecycle/launcher`, `/lifecycle/launcher/unit`, `/exec`, `/user`, `/dir`, `/restart_timeout`, `/lifecycle/ready`, `/lifecycle/data`, `/lifecycle/hooks/NAME`, `/lifecycle/hooks/NAME/script`, `/timeout`, `/from` | the declaration (a catalog entry's file, a box's metadata or `--lifecycle` file): both or neither of `unit`/`exec`, a name that breaks its pattern, a path with `..`, too large or too many, an unknown hook, a hook with no script, `from` on a hook other than `upgrade`/`restore`, `grants` or any Incus setting in a packaged box, `unit` under `/service` |
| `/parameters/N/apply` | an unknown word; `configure` or `restart` without `hooks.configure` (for `restart`, a launcher is required instead); `apply` on a build-time parameter |
| `/machines/N/parameters/NAME` | a changed answer whose `apply` is `refuse` (the old and the new are named, a secret's never); `configure`/`restart` on an agent too old or a Windows machine |
| `/machines/N/parameters/password` | a different `password` for a machine that exists |
| `/machine/lifecycle/launcher` | `:restart-app` on a machine with no launcher, or that is not running; no `systemd` for an exec launcher |
| `/machine/lifecycle` | an action while another hook or operation runs (409 busy); the agent is too old (409 with the update text) |
| `/machines/N/restore/id`, `/restore/version`, `/restore/confirm` | a backup that does not exist or failed; a version the box can't load; no `confirm: true` |
| `/machine/box`, `/machine/upgrade/to`, `/machine/state` | the upgrade refusals listed above |
| `/hooks/NAME` (exit `3`) | a hook that refused: its first line of standard error is the reason, shown as the box's word; nothing was changed |

## Test plan

- **Unit.** `ParseLifecycle` table tests for every pointer; `apply` rules with `ParseParameters`; migration tests (a `service:` that still has `unit` or `first_boot` is refused naming the new place; the seven entries load; the recipe hash differs only through the new key); the agent: pending detection (a `systemctl restart` clears it,
  a reboot, a clock that moves back, a value file replaced atomically), exit codes (0, 3, other, timeout, `SIGTERM` then `SIGKILL`), hook name containment (a link out of the directory, a directory, a file that changes between check and run), output cleaning with every secret (and a test that documents the encodings it does not catch),
  limits, one hook at a time, the backup retention and manifest, `exec` launcher unit writing (marker, an existing foreign file).
- **Fakes.** `incustest.World` and `enginetest` learn `lifecycle/1`: hooks as recorded calls with scripted exit codes and output, `launcher` state, a restart that takes time and can fail, `OldLifecycle` (an agent without the capability), Windows. The fake `Rebuild` (phase 5) must keep devices and volumes and drop the root's files, as Incus does.
  Secrets sweep as for parameters: no secret in any argument, environment, operation, change-log line or event.
- **Real Incus (podman scenarios).** `catalog_service_k3s` gains: `up` with a changed `kubeconfig_mode` and `kubeconfig_group` on the running machine, no prompt (`apply: configure`), the file's mode and group changed at once with k3s still running and `Ready`, the credentials volume's kubeconfig unchanged, a second change to a group that does not exist is refused with
  nothing changed (exit 3), a restart (`:restart-app`) is `ready` again and the mode is as configured. A scenario `box_lifecycle` with a small team entry: a `restart` parameter, the pending flag, a manual `systemctl restart` clearing it, `up --restart-app`, `up` with no terminal leaves it pending and exits 0; backup, a change, restore, and the data is back;
  an exec launcher. Phase 5: PostgreSQL 17 to 18 with data, and a failure injected in `restore` with the snapshot restored by the test.
- **Web.** `machine.test.tsx` and `e2e/lifecycle.spec.ts`: the banner appears from the machine's state, disappears when the state clears, the confirm dialog, Restart calls only `:restart-app`, a failed restart shows the operation, no secret value anywhere.
- **The AGENTS rule:** a bug found on a real Incus gets the fix, the fake and a failing test; the first suspects are `rebuild` keeping devices and the agent's state living in the rebuilt root.
- **Docs.** `docs/catalog.md` (the declaration for entry authors, the hooks and their variables, the exit codes), a new `docs/boxes.md` section for packaged boxes (`wei package --lifecycle`), `docs/cli.md`, `docs/concepts.md`, `docs/api-compat.md`; user pages never link here.

## Open questions for the owner

1. **Does `configure` run at the first start?** *Recommend:* yes, before `first_start`, so one script puts parameters into files for the first start and for every change (as written above). The alternative is to have `first_start` call it.
2. **Hooks live in the box**, not in the daemon's request (so a packaged box and a catalog box are alike, and the host never carries script text). The cost: a changed script is a new box build, which it already is through the recipe hash. *Recommend:* yes.
3. **`apply` defaults to `refuse`.** *Recommend:* yes (today's behaviour; a box author opts in per parameter).
4. **No terminal: never restart unasked**, `--restart-app` for automation, exit `0` with a "restart pending" line. *Recommend:* yes.
5. **A halted machine** applies `configure` and restarts the freshly started application without asking at the next `up`. *Recommend:* yes.
6. **Upgrade by `rebuild`** (keep the instance, replace its root; needs backup, restore and `upgrade` hooks; waits to phase 5) rather than "make a new machine and restore". *Recommend:* yes, and nothing moves a machine before phase 5.
7. **Backups stay in the guest** (3 kept, optional shared volume later), the host never reads a dump, and machine snapshots may run `backup` first only when asked (`--app-consistent`). *Recommend:* yes.
8. **Packaging a machine** removes the agent's lifecycle state (marks, backups) and warns about the data left in the image. *Recommend:* yes.
9. **`service/1` and `service-publish/1` are replaced by `lifecycle/1`** with no alias. *Recommend:* yes (nothing is released).
10. **MCP.** A `lifecycle` grant for restart and backup only; restore and upgrade never. *Recommend:* yes, and not before phase 4.
11. **The `exec` launcher** writes a persistent `wei-launcher.service` and needs systemd (other init systems: `unsupported`). *Recommend:* yes; the catalog is Debian and a packaged box with no systemd can still have hooks and no launcher.
12. **Rotating the service password** on an existing machine. *Recommend:* refuse now (named), and make it a `rotate` flow later (the `configure` hook plus a way to change the volume's file); it is not a parameter's `apply`.
13. **Exit `3` means "refused, nothing changed".** *Recommend:* yes; a different number is a free choice.
14. **A failed restart is not rolled back.** *Recommend:* yes (wei does not keep the old configuration); the confirmation offers a snapshot.

### The owner's answers (2026-12-25)

All 14 open questions: the recommendations, as written above.

## As built: phase 1 (2026-12-25)

What is in the tree, and what differs from the plan above. Everything not listed here is as planned.

**Built**

- `catalog.ParseLifecycle(data, ports)` (`internal/catalog/lifecycle.go`): the strict loader of a `lifecycle:` block (pointers begin `/lifecycle`, 8 KiB). It reads the launcher's `unit` (+ `restart_timeout`, 1 to 1800, default 300, validated and unused until phase 2),
  `ready`, `data` and the five hooks. `exec`, `user` and `dir` of a launcher are refused as *not supported yet* (phase 4). The catalog entry loader uses the same code (`parseLifecycle`).
- The seven service entries moved `service.unit`, `service.ready`, `service.data` and `first_boot` into `lifecycle:`, and `first-boot.sh` became `first-start.sh` (a hook is a file of the entry's folder). The loader refuses the old spelling and names the new place
  (`misplacedKeys`, keyed by the full pointer: `/first_boot`, `/service/unit`, `/service/ready`, `/service/data`). A service entry must have a `lifecycle` with `ready`; a `lifecycle` on an entry that is not a service is refused.
- The catalog build copies the hooks into the image (`/usr/lib/wei/hooks`, root's 0700 files, one `PutFiles` of a tar, after the steps and before the proxy is taken out); the step says "Putting the hooks into the box (...)". The daemon sends no script text (`LifecycleHook{Name, Script, ...}`).
- `lifecycle/1` (`internal/agent/api/lifecycle.go`) replaces `service/1` and `service-publish/1`, with no alias. Modes `hook` and `watch`. The agent runs `first_start` and `configure` (the latter has no caller yet); `backup`, `restore` and `upgrade` answer *this agent does not run the hook yet*.
  Exit 0 done, **3 refused** (a `Refused` flag with the reason from the first line of standard error; no failed mark; the daemon's change-log outcome is `refused`), other or timeout failed (`Exit` carries the status). Timeouts: `api.HookTimeout` clamps (first_start 3600/900, configure 600/120, others 7200/1800).
  SIGTERM to the process group, SIGKILL after 10 s. Output cleaned by the agent (the files named in `SecretKeys`: the entry's credential files that use `{{password}}`; the request can also name parameter files, `ParameterSecretKeys`, which nothing sends until `secret: true` parameters exist) and again by the daemon.
- **An older agent.** No `lifecycle/1` means `up` of a machine whose box declares a first start fails **before** the service is set up (`serviceTooOld`, "update it with `agent update`"). This also closes the phase-1 parameters gap: an agent from before `lifecycle/1` ignored `ParametersDir`, and now such an agent is refused.
- `Box.lifecycle` and `CatalogEntry.lifecycle` (`LifecycleDecl`, in `openapi.yaml`). `Parameter.apply` is accepted and `refuse` is enforced as before.
- Fakes: `incustest.World` has `RefuseFirstStart`, `FailFirstStartWithExit`, `OldLifecycle`, `FilesTo`; `enginetest` runs the hook as a line of output ("Hook first_start (first-start.sh)").

**Not built, on purpose**

- **`provision.lifecycle` and `wei package --lifecycle`** (listed in this phase above). They are "all as for `provision.parameters`", which does not exist yet (parameters phase 4: the image property, `PackageRequest`, reading a box file's metadata, dropping foreign `provision.*` properties), and nothing in phase 1 runs a packaged box's lifecycle.
  Building the property alone would add a second reader of untrusted metadata with no consumer. They go with phase 4 (which says "if not done in 1"). `ParseLifecycle` is exported and does not need an entry so that they can use it.
- `Machine.lifecycle` (`supported`, `phase`, ...) is phase 2.

**Recipe hash and `outdated`.** Moving the scripts into the image changes every service recipe (the hash now covers the launcher, `ready`, `data` and each hook's name, script, SHA-256 of its text, timeout and `from`; it no longer covers `first_boot`), so **every service box that was built before is out of date**
and must be built again (`wei box update`); `wei/base`, which is not a service, keeps its hash. `TestEveryBuiltBoxOfAServiceIsOutdatedAfterTheLifecycleAndBaseIsNot` pins the hashes from before the change; `TestAChangedHookScriptMakesTheBuiltBoxOutdated` (engine) checks that `ListCatalog` reports a changed script as `outdated`.

**Decided here, as proposed** (the plan did not say; the cautious choice was taken)

1. A hook `timeout` over its limit is **refused when the entry is loaded** (naming `/lifecycle/hooks/NAME/timeout`), instead of silently clamped; the daemon and the agent clamp anyway.
2. `lifecycle.ready` is required for a service entry (a launcher without `ready` is valid only to `ParseLifecycle` standing alone), and a `lifecycle` belongs to a service entry in this version.
3. All five hooks can be declared and are validated; only `first_start` is run by the daemon; `configure` does **not** run before `first_start` at the first start (phase 2).
4. `WEI_VERSION` (the box's version) is given to every hook. It is not in the plan's table; postgres's first start needs it to find its cluster version (it was `WEI_CATALOG_VERSION` before).
5. A script is a plain file name of the entry folder (`[A-Za-z0-9][A-Za-z0-9._-]{0,63}`); two hooks may not share a file.
6. A `#!` line is honoured, except one that turns on a shell trace (`-x`, `-o xtrace`), which would print the secrets a hook reads: the agent warns and runs the script with `sh`.
7. Output cleaning is an **exact-value mask** (8 characters or more). A secret that a hook prints in another encoding (base64, upper case) or that a 4096-character line cut splits is not caught; the guest agent test says so. The guide to hook authors says never to print a secret.
8. The change log's action stays `first_boot` (`api.ChangeServiceFirstBoot`) and the operation's output stream is `first-start`; renaming the action would only churn the web UI and the stored log.

## As built: phase 2, the web (2026-12-25)

Built in `web/` against the contract of phase 2 (`MachineLifecycle`, `PendingParameter`, `MachineParameter`, `:restart-app`, `restart_app` on `:up`, kind `lifecycle`, action `app_restart`). Files: `src/lib/lifecycle.ts` (the words, the banner's view), `src/components/Lifecycle.tsx` (`RestartPendingBadge`, `RestartBanner`, `RestartDialog`), `src/pages/machine/Parameters.tsx` (the card), `mock/lifecycle.mjs`, tests `tests/machine-lifecycle.test.tsx` and `e2e/lifecycle.spec.ts`.

Where it differs from the text above, or where the design was silent:

1. **The banner has three views**, picked by `bannerView(m, ops)`: *pending* (the names, **Restart application**, **Not now**), *restarting* (phase `restarting`: "Restarting the application...", **View log**) and *failed* (the latest `app_restart` operation failed and pending is still there: "The application did not come back: <error>", the log link, "Nothing was rolled back...", **Restart again**). The failed view needs the machine's recent operations, so the banner loads them only while something is pending or restarting. The real error text of the daemon already starts "the application did not come back:"; the page does not say it twice. If `lifecycle.last.at` is later than the failed operation's end, the plain pending view returns (proposed: a later hook ran, so the failure is not the latest word).
2. **The confirmation follows the operation by polling `GET /operations/{id}`**, not by a second operation event stream: `watchOperation` allows one stream per tab. With **Take a snapshot first** the page saves `wei-pre-restart-YYYYMMDDTHHMMSSZ` (not forced: a taken name is a refusal), waits for it, and restarts only if it succeeded. Closing the dialog aborts the wait, so nothing restarts after it was closed.
3. **"Not now"** is kept in the view only (not stored): the banner is back after a reload, and for any other set of pending names. Proposed; storing it per browser would hide a state that the CLI and every other window still show.
4. **The button is off, with a reason**, when there is no launcher, the agent has no `lifecycle/1` (`supported` false), the machine is not running, the phase is `restarting` or another operation holds the machine. These mirror the daemon's refusal at `/machine/lifecycle/launcher`; a refusal that still comes (a race) is shown in the dialog under its title.
5. **The web never sends `restart_app`.** `ActionBody` has no such field, `UpOptionsDialog` cannot make one, and a test scans the sources for the word outside `schema.d.ts`.
6. **The Parameters card is a read view on the Overview** (after the Service pane), not in the Settings tab as sketched in the "web" paragraph above: the Settings tab is for what the machine's Settings change at once, and the answers of a box are changed in the Vagrantfile. A pending parameter shows "applied after restart" with the warn tone; the value is folded to its first line (two lines of CSS clamp) with **Show all**; the box's `truncated` shows "(cut)"; a parameter named `password` is never listed even if the daemon sent it (belt and braces: the daemon omits secrets).
7. **Untrusted text**: names, titles, values and the operation's error are the box's. They go through `plain()` (control, zero-width and bidi characters become U+FFFD) and are only ever text nodes; `\n` and `\t` of a value are kept (`plainLines`).
8. **Activity** has the filter "Application" (kind `lifecycle`) and its lines in words; the detail hint of a `lifecycle` line is hidden unless it failed or was refused, because it only repeated the names.
9. **Mock**: `POST /__mock/lifecycle`, `POST /__mock/new-machine {preset: "cache"}` and `GET /__mock/lifecycle/calls` are the controls; `fail_restart` ends the restart as the Go engine does (the same error wording, pending kept, nothing rolled back). The mock's `reload` refuses `restart_app` at `/restart_app`, and `up` takes it (and clears pending).


## As built: phase 2, the daemon, the agent and the CLI (2026-12-25)

`apply: none|configure|restart` take effect. The web half is in the section above; this is the rest. Everything not listed here is as planned.

**Built**

- **Contract.** `Machine.lifecycle` (`MachineLifecycle`: `supported`, `phase` idle/first_start/configuring/restarting, `launcher{kind,state,restart_timeout}`, `pending[{name,apply}]`, `last{hook,ok,refused,exit,at}`), `Machine.parameters` (`MachineParameter`: name, title, value cut at 1024 runes with `truncated`, apply; the service's password is never one),
  `POST .../:restart-app` (operation `app_restart`), `restart_app` on `:up` (its own request body; `:reload` refuses it at `/restart_app`), change-log kind `lifecycle` with actions `configure`, `restart`, `pending`, `settled` (detail is names only, never a value).
- **Agent (`lifecycle-apply/1`).** New modes `restart` (restart the unit, wait for the entry's ready check up to `restart_timeout`) and `state` (the host says the files are in place, for a box with `restart` parameters and no configure hook). A hook request carries the unit, the names of the `restart` parameters and the parameters directory; `configure` gets `WEI_CHANGED` and `WEI_RUNNING` (`1` or `0`).
  The watch carries `pending` names. The pending state is decided in the guest (`internal/agent/guest/lifecycle_pending.go`): `/var/lib/wei-agent/lifecycle/configured.json` (SHA-256 of each restart parameter's file when the last first_start or configure ended well, or when `state` was asked) and `launch.json` (boot ID + the unit's `ActiveEnterTimestampMonotonic`, and the hashes the application was launched with).
  A start key that was not seen is a launch by anyone (restart, crash, reboot): the launch hashes become the configured ones, which is how a manual restart clears the pending state. Pending is the restart parameters whose file now differs from the launch hashes. A machine with no record is adopted as up to date. The agent says names only (at most 16); the daemon keeps the ones the box declared `restart`. The watch also sends when what it sees differs from what the daemon was last told by any path (a report, a hook's `done`, a restart, a state recording; `toldPending`), because a hook's `done` can say "pending" before the watch has ever seen it and a restart by hand then makes the watch's next report equal its last one (found on podman, `box_lifecycle_restart`).
- **`up`** (`internal/engine/incusengine/lifecycle_apply.go`, `service.go`, `up.go`). Order: `refuse` changes refuse the whole `up` before anything is written (every one named with `parameters/NAME: ...`, both values); a `configure` or `restart` change on a machine whose agent lacks `lifecycle-apply/1` (or on Windows) is refused naming the parameter and saying to update the agent. Then the files and the record follow the answers
  (`ServiceRecord.Parameters`, and `PendingConfigure`: the names that still need the hook, kept until it ran, so a hook that failed or a machine that was halted is not forgotten). After the first-start step, `serviceConfigure` waits until the parameters volume is in the machine, runs the configure hook once for all the names (or asks `state` when the box has no hook), and takes the agent's pending names.
  Exit `3` puts the old answers back (record and files) and fails the `up` naming the first parameter; another failure keeps the new answers and the names, and says to run `up` again. At the first start the configure hook runs **before** `first_start` with every answered parameter in `WEI_CHANGED`.
- **Restart.** Never unasked. `restart_app` on `:up`, `POST :restart-app` and `wei app restart` ask. The one unasked restart is a machine that this `up` started from halted or saved (and `reload`, which halts and starts): it is configured and restarted at once if something is pending. A failed restart is not rolled back: the operation fails with "the application did not come back: ... (nothing was rolled back ...)", the pending names stay.
  `:restart-app` is a 409 naming `/machine/lifecycle/launcher` when the machine is not running, has no launcher, has not finished its first start, or its agent has no `lifecycle-apply/1`.
- **CLI.** `wei up` asks `Restart the application on NAME now? [y/N]` on a terminal when something is pending after the `up`; `--restart-app` passes `restart_app` (no question), `--no-restart-app` neither asks nor restarts; with no terminal it prints `Restart pending: ...` and exits 0. `wei app status|restart`; `wei status` has a "restart pending" line (record `restart-pending` with `--machine-readable`); `wei changes --kind lifecycle`.
- **MCP.** No new tool. `observe_status` adds "restart pending for NAMES" to a machine's line (names only).
- **Entries.** `wei/valkey` has `databases` (`apply: restart`, default 16, pattern `^[1-9][0-9]{0,3}$`) and a `configure.sh` that writes `/etc/valkey/wei-settings.conf` (included by `valkey.conf`; the build adds the empty file and the `include` line). `wei/k3s`: `kubeconfig_mode` and `kubeconfig_group` are `apply: configure`;
  `configure.sh` validates again (status 3 for a group the machine lacks), rewrites the two keys of `config.yaml` atomically (0600) and `chgrp`/`chmod`s `/etc/rancher/k3s/k3s.yaml`, with no restart. Both k3s scripts read `$WEI_PARAMETERS_DIR`; the two keys are no longer files of the credentials volume. (This closes the phase-1 gap that no built-in script read the parameters directory.)
- **Fakes.** `incustest.World` models the agent's pending state (`SimulateRestart`, `FailNextRestart`, `HoldNextRestart`, `Restarts`, `RestartRequests`, `StateRequests`, `OldLifecycleApply`); `enginetest.Fake` has the same semantics (a configure step is a line of output; `SetLifecycleApply`, `RefuseNextConfigure`, `SimulateAppRestart`, `FailNextRestart`).

**Decided here, as proposed** (the plan did not say; the cautious choice was taken)

1. `Operation` has no `result`, so the CLI reads `Machine.lifecycle.pending` after the `up` instead of a field of the operation.
2. Snapshot-first is the web's two calls (save, then restart); the API has no `snapshot_first`.
3. `Machine.lifecycle.supported` is `true` for a machine that does not run (it is learnt when the agent runs); for a running machine it is `false` when the agent has no `lifecycle-apply/1` or the machine is Windows.
4. A machine with no launch record is adopted as up to date; a launch that happens while a hook runs counts as launched with the new values (a restart that a person asks for is the cost, never a hidden one).
5. `last` (the last hook the daemon ran) is kept in memory: a daemon restart clears it. It has the hook's name and how it ended, never its text.
6. An `apply: none` change writes the file and nothing else (no hook, no record in the agent); `:reload` refuses `restart_app` (its halt and start already restart a pending application).
7. A box with a `restart` parameter must have a launcher unit; one with a `configure` parameter must have the hook (`/parameters/N/apply`, at load). `apply` itself is not in the recipe hash (a changed `apply` does not make a built box outdated; the hooks and the lifecycle, which the hash covers, do).
8. The configure hook runs for the whole set of changed names at once; a refusal reports the first name of them (`names[0]`), and all names are put back.
9. A halted machine's restart without a question only applies when something is pending after the configure step; a machine that is started by `up` and has nothing pending is not restarted.

**Not built / unproven**

- Real systemd, real Incus and the podman scenario `box_lifecycle_restart` are the proof for the agent's pending detection and the restart; the unit tests use fakes for systemd. The k3s scenario change cannot run where there is no cpuset controller.
- No `GET /operations/{id}` result field and no MCP tool, on purpose. `exec` launchers (phase 4) and backup/restore/upgrade (phase 3) are as before.
