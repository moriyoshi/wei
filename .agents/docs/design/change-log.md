# The change log: one permanent record of what changed (built, 2026-12-23)

Asked for by the owner on 2026-12-23: the daemon's records of what changed were three separate things, and the owner's wish was
to have **one**: operations (a list in memory plus each operation's step log), the volumes' audit (in memory, 500 lines per
environment, lost at a restart), and the egress rule changes (in `egress-audit.jsonl`, shared with the traffic, plus a list in
memory). Several changes were not written anywhere (a Vagrantfile's rules, `ask`, a forgotten environment).

## What it is

`internal/changelog`: lines of JSON appended to `changes.jsonl` in the state directory (mode 0600). When the file would pass
`changes.file_mib` it becomes `changes.jsonl.1` (and the older ones one number up); the file after `changes.files` is deleted.
The default is 4 files of 16 MiB. Nothing is kept in memory but the newest 1000 entries (the answer to the usual question, the last
few of one environment, needs no read of the files); an older page reads the files backwards in 64 KiB chunks, with the numbers of the
entries as the cursor. A write error is said once in the daemon's log and never fails the change that is logged.

An entry (`api.ChangeEntry`): `id` (a number that grows, also across restarts; the cursor), `time`, `environment`, `kind`
(`operation`, `volume`, `egress-rule`, `ssh-server`; a client shows an unknown kind as it is), `action` (what happened within the kind), `subject`
(volume, rule destination, machines), `machines`, `by` and `by_class`, `outcome` (`started`, `ok`, `failed`, `refused`,
`cancelled`), `detail`, `operation` (the id, when there is one).

- **`by`** is what the source knows: `person` (also `web` and `socket` for egress, where the listener is known), `vagrantfile`
  (also `plugin:NAME`), `machine:NAME` (what a program in a machine asked: the volumes' `guest`), `daemon`. **`by_class`** is
  derived (`api.ByClassOf`) and is what the filter uses: person, vagrantfile, machine, daemon.
- **A secret's value never goes in.** The callers pass names (the keys of a volume, the names of a rule's headers). Every text is
  cleaned in `Add` (control characters and bytes that are not UTF-8 are replaced; cut to 600 bytes), because some of it comes from a
  guest. `TestTheSecretValueIsNowhere...` (volumes) and the egress changes test grep the files.
- **Entries of a forgotten environment stay** until they rotate out: the log is not keyed by the environments that exist.
- The log is read with `GET /changes` (filters: environment, kind (repeatable), by, since, until, cursor, limit), and a
  state-stream event `changes` (`{latest}`) tells open pages that it grew (they ask again).

## The sources

- **Operations**: `daemon.logOperation`, an `Observe` of the operation manager: one entry at the start (`started`) and one at the end
  (`ok`, `failed`, `cancelled`), with the id; the steps are not copied (the entry links to `/activity/ID`). An operation picked up after a restart says
  so in its detail. `by` is `person`: every operation is asked for by one (the listener's kind is not known to the engine).
- **Volumes**: the old `note()` of `internal/volumes`, now writing here; `api.VolumeLog` and `GET .../volumes/log` are gone.
  `wei volume log` is `wei changes --kind volume --env E`.
- **Egress rules**: `Audit.Rule` and `Audit.Change` (by the audit, because every path that makes a rule has it): `AddRule`,
  `UpdateRule`, `DeleteRule`, the rules a decision makes, `Adopt`, `ForgetPersonal`, `RotateCA`, the Vagrantfile's `SyncSpec`
  (only the difference of the spec's rules before and after: `sync_add`, `sync_remove`; and `ask` when it changed), and
  `ForgetEnvironment`. The traffic's decisions (`prompt`, `decide`, `deny`, ...) stay in `egress-audit.jsonl`; `rule_add` and
  `rule_delete` are no longer kinds of that audit.

- **SSH server of a machine**: `sshWatchMgr.note` (`internal/engine/incusengine/sshwatch.go`), called where the watch writes the machine's SSH record (`Options.Changes`). One line when the state of the record changes between `running`, `stopped` (installed, not running) and `absent`: action `found` (it was absent), `found_again` (it was stopped), `stopped`, `absent`; `by` is `machine:NAME` (what the guest reports), outcome `ok`, detail only the state word. A new port or new host keys of a server that runs is no change of state, and the record is written only when it differs (and after the 45 s hold-down for a server that is gone), so the guest's repeats, the agent's slow refresh and a restart of sshd write nothing. None of the guest's text is in the line.

## The pages

Activity (`/activity?env=&kind=&by=`) lists it with filters in the address; an environment's page has an Activity tab (the last 20)
with a link to the filtered Activity; the Volumes and Network tabs have a link to Activity filtered to their changes in place of the
old "Recent changes" disclosure.

As built (2026-12-24): the tabs are Network, Volumes, Snapshots, Activity. The Tailnet tab became the Tailnet section of the Network tab
(ids `#tailnet` and `#egress`; `/environments/:env/tailnet` and `#tailnet` lead to `network#tailnet`), the first tab that is there has no
segment, and each tab's main action is at the top right of its panel (`.section-head`, see design-system.md).

## Not done

- Other settings that people change are not in it yet: ssh-agent policies and grants, introspection grants, the tailnet switch and
  keys. (The SSH server's state is, see above.) Each is a call of `changes.Add` at the place that changes it (see TODO.md).
- The operations' `by` could say web or socket if the operation carried the listener.
- The `by` of a volume made through the API says `person` only (`volumesBy`).
