# Volumes: files shared between the machines of an environment, and config and secrets for them (plan and phase 1, 2026-12-23)

Asked for by the owner on 2026-12-23: "a temporary volume feature that can be shareable between the specified set of machines,
which can ultimately be used as config/secret store just like k8s' ConfigMap and Secrets". It comes **before the plugin mechanism**
([gossip.md](gossip.md), "Gossip is a plugin"; [cert-manager-plugin.md](cert-manager-plugin.md)), which uses it: a plugin writes
outputs into a volume (the certificate plugin delivers certificates and its CA to the machines it chooses) and keeps its own volume.

Status: **phase 1 is built** (the model, the API, the command line, the Vagrantfile, the `shared` kind, membership, dynamic mounts
requested by a person; see "As built (phase 1)" at the end). Phase 2 (`config` and `secret` projected by the guest agent), the
guest-initiated mount request, the web UI and the plugin writer are designed here and not built.

## Decisions (the owner's)

| # | Decision | What follows |
|---|---|---|
| 1 | **Lifetime: with the environment.** A volume lives until the environment's last machine is destroyed, or someone deletes it. It survives a machine's restart, halt/up and a restart of the daemon. | The record is in the daemon's state, the data in Incus; `destroy` of the last machine removes both. |
| 2 | **Two mechanisms under the name "volume".** `shared`: an Incus custom storage volume attached to each member (a real shared file system). `config` and `secret`: files the daemon holds and the guest agent **projects** into each member, with atomic updates like Kubernetes, also on isolated machines and on Windows. | Same API, same membership; the kind says how the files get there. |
| 3 | **Secrets** live on tmpfs in the guest, are write-only from the host, are never shown back, never logged and never in a Vagrantfile (the precedent: egress credentials, [egress.md](egress.md) "Phase 6 as built", `internal/egress/secrets.go`). `config` and `secret` are read-only inside the machines. | Phase 2. |
| 4 | **Writers: all four.** A person (API, command line, web); the Vagrantfile (volumes, members, access, and config contents from project files; never secret values); plugins (into a volume they are granted); member machines (read-write members of a `shared` volume). | Every record says who made it (`source`). |
| 5 | **Dynamic mounts**: a program in a machine can ask its guest agent at run time to mount a volume (`wei-agent volume mount NAME [PATH]`), and the daemon decides. | See "Dynamic mounts". |

## What it looks like

```sh
wei volume create data --size 2GiB                      # a shared volume of the environment, no members yet
wei volume member add data web --path /srv/data         # web gets it read-write at /srv/data (a pattern: "app-*")
wei volume member add data worker --ro
wei volume list
wei volume show data                                    # members, who has it mounted, how much it holds
wei volume mount data --machine web2 --path /mnt/x      # a mount that was not set up in advance (dynamic)
wei volume delete data
```

```ruby
config.vm.define "web" do |web|
  web.vm.provider "incus" do |i|
    i.volume "data", size: "2GiB", path: "/srv/data"                 # shared (the default kind), read-write
  end
end
config.vm.define "worker" do |w|
  w.vm.provider "incus" do |i|
    i.volume "data", access: :ro                                     # the same volume: this machine is a member, read-only
    i.volume "scratch", path: "/scratch", mount: :on_demand          # a member that mounts it when its programs ask
  end
end
```

## Model

A **volume** belongs to one environment (`env/name`; the name is a machine-style name, `api.ValidName`). Two environments can have a volume
of the same name and share nothing: the Incus object is named from both (below), and every REST path carries the environment. A
volume has:

- `kind`: `shared` (default), `config`, `secret`.
- `size` (shared): the quota in bytes, 1 MiB to 1 TiB, default 1 GiB. Whether the pool enforces it is part of the answer
  (`size_enforced`; a `dir` pool on a file system without project quotas can't: the volume is made without a limit, and says so).
- `source`: `person`, `vagrantfile`, or `plugin:<name>` (phase: plugins). Who made it. A person can change and delete what a
  Vagrantfile made, and the next `up` puts the Vagrantfile's version back.
- `members`: who has it, and how (below).
- `created_at`, and per attachment the state.

A **member** is `{machine, path, access, mount}`:

- `machine`: a machine name or a **pattern** (`*` and `?` only, matched against the machine name; no pattern for `web-*` can reach another
  environment, since the volume itself is in one). Plugins are members through their own kind of owner: `{plugin: "certs"}` (their
  container) in the phase that builds plugins.
- `path`: where it appears in the machine; default `/mnt/volumes/<name>` (Linux). It must be absolute, without `..`, and not under a
  system directory (`/`, `/bin`, `/boot`, `/dev`, `/etc`, `/lib*`, `/proc`, `/root`, `/run`, `/sbin`, `/sys`, `/usr`, `/var/lib`, `/var/run`);
  a Vagrantfile and a person are held to the same list (the guest could not be trusted with a worse one; see "Dynamic mounts").
  Two volumes can't share a path in one machine.
- `access`: `rw` (the default for `shared`) or `ro`. `config` and `secret` members are always `ro`; `rw` is refused naming the field.
- `mount`: `auto` (the default: attached when the machine starts, and at once when it runs) or `on_demand` (a member that the
  guest agent, or a person, may mount later; until then nothing is attached).

The member list is the permission list: **a machine that is not a member can reach nothing**: there is no device on its instance, no
path in its agent's capability, and the daemon answers a request for it with a refusal.

### How a `shared` volume reaches a machine

An Incus **custom filesystem volume**, in the storage pool of the daemon's configuration (`storage.pool`, else the default profile's
root pool), named `wei-<env>-<name>-<hash>` (the same scheme as instance names, `machine.InstanceName`), carrying
`user.wei.managed=true`, `user.wei.environment`, `user.wei.volume`. **Only a volume with that mark is ever changed or deleted**; one
with the same name but without it is a refusal (`409`), never overwritten. Each member machine gets a **disk device** named
`provision-vol-<name>` (the `provision-` prefix is the daemon's: `machine.Merge` removes and rebuilds such devices at every build,
so they follow the member list) with `pool`, `source` (the volume), `path` and `readonly`.

When the change reaches a running machine:

- A **container** takes the disk device while it runs: the daemon updates the instance and Incus mounts it. Detaching removes it
  (a process that still has the directory open keeps working on a mount that is gone from the namespace; the daemon does not kill it).
- A **VM**: Incus attaches a custom filesystem volume to a VM with virtiofs through its own agent, and a VM that has such a disk can't
  save its memory (a stateful stop is refused for host file systems), so it is suspended by freezing, as VMs with synced folders are.
  Adding or removing the disk of a **running VM** is not attempted: the member is `pending_restart`, and the next `up`/`reload`
  (or a start) applies it. The state says so; the API never reports "attached" for what the guest does not have.
- A **Windows** machine is refused in phase 1 (`pending` is no answer: nothing would ever apply it): the member shows `unsupported`
  with the reason, and a request that names such a machine exactly is `400` naming `members/N/machine`. The path for it later is
  the one synced folders already use (virtiofs, `io.bus`, our agent mounts at a Windows path).
- IDs: containers of one environment share Incus's default id map, so a shared volume reads and writes with the same owner in
  each. The volume is made **without** `security.shifted` (see As built): a machine that has another map (one that has `raw.idmap`
  from a synced folder) sees ids that are not its own.
  VMs see the ids as the files have them.
- Snapshots of a machine do not contain the volume (as synced folders aren't in them). Restoring a machine's snapshot restores its
  device list as it was; the daemon puts the volume devices back to the member list at the next reconcile, and says so.
- **Quota and use**: `size` is Incus's `size` on the volume. `used_bytes` is read from the pool (volume state), when it can say.

### How `config` and `secret` reach a machine (phase 2)

The daemon keeps the files (`config`: in `volumes.json` with the record; `secret`: in `volumes-secrets.json`, 0600, 0700 directory,
in the daemon's state, never in an API answer, an event, the audit log, a log line or a Vagrantfile; written with a temporary file
and rename; pruned with the volume). They go to the guest over the agent's authenticated control session, a capability
`volumes/1` (an agent without it makes the member `unsupported`: "update the agent"), which never touches Incus's file API (no
file on the guest's disk that the guest did not ask for, no value in an `exec` argument).

The agent **projects** like Kubernetes: it writes a fresh directory `..<timestamp>/` next to the mount point's data directory with
the files, makes the symlink `..data_tmp -> ..<timestamp>`, renames it over `..data` (one atomic `rename`), and has each file
(`key`) be a symlink `key -> ..data/key`; the previous directory is removed after. A reader sees the old set or the new set,
never a mix. Windows has no atomic symlink rename: there the agent writes the new directory and swaps with a directory rename
pair guarded by a lock, and a reader that opens a file during the (microsecond) swap retries; the file names are plain files.
`secret`: the directory is on a **tmpfs the agent mounts** (`mode=0700`), so nothing reaches the disk and a power cycle forgets
it; on Windows a RAM-backed volume doesn't exist, so a secret volume on Windows is refused in phase 2 unless the person allows it
on disk (`on_disk: true` on the member: the reason is in the answer), with ACLs for SYSTEM and the owner only.
Ownership and mode in the guest: files are `root:root` `0444` (`config`) or `0400` (`secret`) unless the member says `owner`
(a user or group name or a number, looked up **in the guest**; the host never uses a guest name) and `mode` (octal string).
After a change the agent is told to project again; a machine that is stopped is brought up to date at its start (the agent asks
for what it should hold when it connects). An update is pushed within a second to running members; the answer says how many
members have it (`attachments[].generation`).

Size limits: 1 MiB a file, 4 MiB a volume, 128 files (Kubernetes' ConfigMap has 1 MiB in all; ours is for a development loop).

## Who writes

| Writer | How | Notes |
|---|---|---|
| A person | REST (`/environments/{env}/volumes...`), `wei volume`, the web UI. | Only a person: the web session, the Unix socket (same rule as egress rules: never an MCP token, never a guest). Over plain http at a non-loopback address it is `403 insecure_origin`. |
| The Vagrantfile | `i.volume ...` in the provider block of the machines that are members; the CLI merges them into the spec's `volumes` list. Config contents come from project files (`files: { "app.yml" => "config/app.yml" }`, read by the CLI when it loads; phase 2). | Never a secret value: the loader refuses `secret`-kind contents and any `value:`, `password`, `token`... naming the key (as for egress headers); a secret volume is declared (name, members) and **filled by a person** (`wei volume secret set NAME KEY --from-file`/stdin). A volume that a Vagrantfile no longer declares is **kept** (its Vagrantfile members go; its source becomes `person`) and deleted by a person or with the environment: data is not removed by an edit. |
| A plugin | The hook: a plugin that is granted a volume (the plugin's manifest names it and the person accepted it) writes **through the daemon's API as the plugin**, by a callback socket, `PUT /environments/{env}/volumes/{v}/files/{key}` with a plugin credential; the volume's `source` is `plugin:<name>` for its own volumes and the grant is a member-like record `{plugin, access: rw}` on others. A plugin can't add members to a volume it does not own. | Designed now, built with the plugin mechanism. The grant is the one thing the plugin mechanism adds to this record. |
| Member machines | Read-write members of a `shared` volume write files. | The only writer that needs no API. A member that is `ro` can't (Incus mounts it read-only; the guest can't remount it, since the container has no `CAP_SYS_ADMIN` by default and the VM's mount is the host's share). |

## Dynamic mounts: a machine asks its agent

A program in a machine runs `wei-agent volume mount NAME [PATH]` (or calls the agent's local API, `POST /v1/volumes/mount`), and later
`wei-agent volume unmount NAME`. The agent forwards the request to the daemon over its control session; **the daemon decides**.

1. **Membership is the permission.** A machine may mount on demand **only a volume it is a member of**, with the access it was given.
   A member with `mount: auto` is mounted already (the request is a no-op that answers where). A member with `mount: on_demand`
   is attached by the request. A request for a volume the machine is not in is **refused** (`403`, code `volume_not_member`),
   and where a person approves it: a **request card** like an egress question (the person sees "machine web asks for volume data,
   at /mnt/x, read-write"; allow once, allow for this environment as a member, deny); a Vagrantfile may pre-allow by listing the machine as a member
   (which is what a member entry is). **Built in phase 1: the refusal and the member rule. Designed, not built: the card** (it
   reuses the pending list of the egress prompts and needs the web page; open question 1).
2. **The path is the guest's choice only within a safe set.** The daemon takes the path from the request as untrusted text and checks
   it with the same list as for a member's path (above); in addition the agent refuses a path whose parent it can't create as a
   plain directory, and the daemon refuses one that is already in use by a mount in the machine. A path outside the allowed set is
   `400` naming `path`. **The host never uses a guest path on the host side**: it goes into the disk device's `path` (Incus
   makes it inside the instance) and into the record, nowhere else; a path with a NUL, `..`, or longer than 255 is refused.
3. **`shared`: hot attach.** A container takes the disk device while it runs. A VM is the "pending restart" case above: the
   request is answered `200` with state `pending_restart` and the reason (as built; a `409` was the first idea), the record is kept, and the mount
   happens at the next start; the agent says so to the program in one sentence. For `config` and `secret` the agent projects on demand, and no
   Incus object changes (works on VMs and isolated machines).
4. **Unmount and revocation.** `unmount` removes the device (or the projection). When a member is removed (a person, the Vagrantfile
   at the next `up`, the volume's deletion), the daemon detaches the device or removes the projection and **tells the machine**:
   the agent gets `volumes/revoked` and writes a line to the machine's journal and to the program's reply to a later call.
   A mount that a program holds open is not forcibly torn down in a container (the device is removed; the mount goes away from
   the namespace); on a VM the share is removed at the next start and the state says `pending_restart`.
5. **On restart.** A dynamic mount is **remembered until it is unmounted**: a record per machine in the daemon (`mounts` in
   `volumes.json`: volume, path, access, when, who). `halt` and `up`, a daemon restart and `reload` keep it: the build puts the
   device back. `destroy` of the machine forgets its mounts. The Vagrantfile's `mount: :on_demand` members are the ones that
   start unmounted; a dynamic mount is not written back to the Vagrantfile.
6. **Audit.** Every request and every decision is a line in the change log (`GET /changes?kind=volume`, see [change-log.md](change-log.md); it was a volume log of its own at first, and an event
   `volume` on the state stream): time, machine, volume, path, the requester (`guest`, `person`, `vagrantfile`, `plugin:x`), the
   outcome and the reason. Secrets' values never appear. The log is the permanent change log (`changes.jsonl`, rotated by size; first it was kept in memory, 500 lines per environment) and the same lines go to the daemon's log; the requester `guest` is written `machine:NAME`.
7. **Limits.** At most 16 mounts (members included) per machine, and 32 requests a minute per machine (a `429`
   `volume_rate_limited` with `Retry-After`); a request body is at most 4 KiB. A refusal counts like any request.

The guest side of the request (the agent capability `volumes/1`, the local socket, `wei-agent volume ...`) needs the agent's
control session to the daemon, which the SSH agent and egress features already open. **Phase 1 built the daemon side**: the record,
the rules, the limits, the audit, and the API and command line a person uses (`wei volume mount`); the agent side that a program
calls is phase 2, together with `config` and `secret`, since both need the same capability.

## The API

OpenAPI first (`api/openapi.yaml`, tag `volumes`). All under `/environments/{env}/`; every change is a person's.

| Call | |
|---|---|
| `GET volumes` | the volumes, with members and attachments |
| `POST volumes` | `VolumeRequest`: `name`, `kind`, `size`, `members` (and in phase 2 `files`); `409` when it exists, `400` naming the field |
| `GET volumes/{volume}` · `PATCH` · `DELETE` | read; change `size` and `members` (a full list replaces, absent keeps); delete (detaches, then removes the Incus volume: `409` `volume_in_use` when an instance that is not ours uses it) |
| `POST volumes/{volume}/members` · `DELETE volumes/{volume}/members/{machine}` | add or replace one member (by pattern); remove it |
| `GET machines/{machine}/volumes` | what the machine has: members, mounts, states |
| `PUT machines/{machine}/volumes/{volume}/mount` · `DELETE` | mount or unmount for a machine (a person; the guest's request takes the same decision path) |
| `GET /changes?kind=volume` | the audit lines (the change log) |

`EnvironmentSpec` gets `volumes: [VolumeSpec]` (name, kind, size, members). `PUT /environments/{env}` keeps the **vagrantfile**-sourced
volumes in step: creates the ones that are new, changes members and size of the ones it knows, releases the ones that are gone
(kept, source `person`). Errors name the field (`/volumes/0/members/1/path`). Machine states are `attached`, `pending_restart`
(applies at the next start), `detached` (on demand, not mounted), `unsupported` (with reason), `error` (with Incus's reason).

Events: the state stream gets `volume` events (`Kind: volume`, name `env/volume`) when a volume or its attachments change, so the
web page and `wei volume list --watch` follow.

## Security

- **Guests are untrusted.** A guest names a volume only through its agent's request, which the daemon checks against the member list;
  a name from a guest is never used as a host path or an Incus object name (the Incus name is made from the environment and volume
  names the daemon validated and a hash; an unknown name is a refusal). A member can't reach another volume: the device list of its
  instance is built only from its memberships; there is no guest-visible index of the others.
- **No host paths.** A shared volume is a pool volume, not a path of the host. (A synced folder is the feature for a host path.)
- **Marked, and only ours.** Create and delete check `user.wei.managed`; a foreign volume of the same name is `409` and untouched.
- **Secrets at rest on the host**: `volumes-secrets.json`, mode 0600 in a 0700 directory, atomic writes, never in `volumes.json`, the
  API, events, the log, the spec (`Redacted()`), error text or a `ps` listing (values travel in the request body and over the
  agent session, never in a command line). Wiped from the guest by the agent when the member goes (tmpfs: when the machine stops).
- **Write-only**: the API says `set: true` for a key and its size, never the value; a person who needs it again reads it in the machine.
- Only a person changes volumes; MCP tokens and guests don't reach the REST API for it.
- Isolation interplay: a volume is not a network path. An isolated machine (`isolation: alone`, no card) uses volumes like any other,
  which is exactly why a volume is the way to give it files without opening the network. The egress, SSH-agent and MCP features do not
  see volumes. A plugin container that is `alone` gets its volume the same way.

## Plugins

> **Plugins are defined in [plugins.md](plugins.md) (2026-12-25).** The owner's decision there: a plugin's data is a volume of the environment
> (`source: plugin:<name>`) that `destroy` of machines, the last one included, never removes; deleting the environment deletes it, with no question (amended 2026-12-27). So the
> rule below ("`destroy` of the last machine removes the environment's volumes") skips `plugin:*` volumes, and the plugin's writer is the callback
> `volumes.put` of plugins.md. The code of that rule is built with the plugin mechanism (its phase 1), not before.

The certificate plugin is the first user: it is granted a volume per environment (`source: plugin:certs`, members: the machines it
delivers to, `ro`) and writes `ca.pem`, `<name>/cert.pem` and `<name>/key.pem` into it as a `secret` for the keys and `config` for the public
parts; the agent projects them (the machine's own trust store is the egress inspection CA's business, unchanged). The plugin's own state
(the ACME database) is a `shared` volume that only its container is a member of. Gossip's repository is the same: a volume
`source: plugin:gossip` with its container as the one `rw` member (the volume's lifetime "with the environment" matches Gossip's
"destroying the environment asks before it removes the volume": the destroy asks first, since a volume of a plugin may hold work
nobody pushed; the plugin phase builds that question).

## Interaction with other features

- `destroy` of the last machine removes the environment's volumes (and their records and mounts); `destroy` of any other machine
  detaches nothing else. Deleting the environment (`DELETE /environments/{env}`, which already needs every machine gone) removes them too.
- `halt`/`up`, `reload`, suspend/resume: devices are in the build; a suspended container keeps its mounts.
- Machine snapshots: no volume data (like synced folders); `wei volume snapshot` is not built (Incus volume snapshots would do it; open question 4).
- Import and export, `package`: a box made from a machine has none of the machine's volumes.
- `up` with a Vagrantfile that declares volumes: the volumes exist before the first member starts.

## Open questions for the owner

1. **Request cards for non-members** (decision 5, point 1): build them with the web UI (the same pending list as egress), or keep
   "membership is the permission" with no way around? The design recommends building them, off by default (`volumes.ask_nonmembers`).
2. **Windows members of `shared`**: support them with our agent mounting a virtiofs share at a Windows path (as synced folders do), or
   leave Windows to `config`/`secret` only? Recommended: leave, until someone needs it.
3. **Deleting a volume that a Vagrantfile stopped declaring**: this design keeps it (data is not lost by an edit) and shows it as a
   person's. Alternative: delete it at the next `up` as egress rules are replaced. Recommended: keep.
4. **Volume snapshots**: expose Incus volume snapshots (`wei volume snapshot save|restore`)? Recommended: later, with the plugin phase,
   since the certificate plugin does not need it.
5. **Size default and the cap**: 1 GiB default, 1 TiB maximum; a daemon-wide cap (`volumes.max_total_bytes`)? Recommended: add it in
   the configuration with the plugin phase.
6. **Pattern members in a Vagrantfile**: `i.volume` is declared on the machine side, so patterns are only for a person. Should the Vagrantfile also
   have an environment-level `config.volume`? (It would need a loader change that other providers ignore.) Recommended: no.

### Decided (2026-12-24)

1. Build the request cards for non-members, off by default (`volumes.ask_nonmembers`), as recommended.
2. **Windows machines can be members of `shared`** (not the recommendation): our agent mounts the share at a Windows path, as
   synced folders do.
3. Keep a volume a Vagrantfile stopped declaring, shown as a person's.
4. Volume snapshots (`wei volume snapshot save|restore`) come later, with the plugin phase.
5. Add the daemon-wide cap `volumes.max_total_bytes` to the configuration.
6. **The Vagrantfile gets an environment-level `config.volume`** (not the recommendation), with pattern members; the loader
   change is ours, and other providers ignore it.

## As built (phase 1)

Built: the `shared` kind end to end, and the daemon's side of dynamic mounts. Not built: `config` and `secret` (phase 2: the
projection, `volumes/1`, tmpfs, `volumes-secrets.json`), the agent's `wei-agent volume mount|unmount` and the request card for
non-members (decision 5, open question 1), a web UI, Windows members.

Where it is: `api/volume.go` (types, path and member checks), `internal/volumes` (the service: records in `volumes.json`, the Incus
side in `incusstore.go`, memory for the fake daemon in `memstore.go`), `internal/machine/volumes.go` (device names, the
`VolumeProvider` interface), `internal/engine/volumes.go` and `incusengine/volumes.go` (`VolumeApply`, `VolumeSupport`), the
Incus storage-volume methods of `incus.API` with `incustest/volumes.go`, `internal/rest/provision/volumes.go`, `client/volumes.go`,
`vagrantcli/cmd_volume.go`, and `i.volume` in `vagrantfile/loader.rb`.

Where it differs from the text above:

- **No `security.shifted`.** The first build set it on the volume. On a real Incus in a container (the e2e podman environment) the
  device then failed to start: `Required idmapping abilities not available` (idmapped mounts are missing there). Without it the
  containers of one environment, which share Incus's default id map, see the same owners; a container with its own map
  (`raw.idmap` of a synced folder) sees ids that are not its own. The fake now behaves like that host (`SetIdmappedMounts`), and
  `TestShiftedVolumeFailsToStartWithoutIdmappedMounts` and the check in `TestSharedVolumeIsAttached...` fail if the flag comes back.
- **A VM that is running answers a mount with `200` and `pending_restart`**, not `409 restart_required`. The record is kept and the
  device is applied at the next build. (A running VM is never hot-modified, as in the text.)
- **Windows** is `unsupported`: a member by exact name is `400` on `/members/N/machine`; a pattern leaves it out and says so.
- **Quota.** `size` is Incus's `size`. When the pool refuses it with an error that mentions a quota, the volume is made without a size
  and `size_enforced` is `false`; the API and `wei volume` say so. Whether the real message matches is checked by
  `volumes_shared.star` (it compares `size_enforced` with the volume's config on whatever pool the harness has).
- **Lifetime.** `HadMachines` is set when the first machine of the environment is seen. The engine's `MachineGone` (after
  `destroy`) removes the volumes when none is left; the reconcile (15 s; 300 ms in the fake daemon) does the same after two empty
  observations in a row, so a failed read of the machine list never deletes anything. `DELETE /environments/E` forgets them at once.
- **Who may change a volume.** Only a person (REST, with `insecure_origin` over plain http away from loopback). A machine has no
  route of its own to mount: the dynamic mount is `PUT .../machines/M/volumes/V/mount`, which a person (or later the agent, through
  the daemon's own caller) makes. That is the half of point 1 to 7 that is built: membership as permission (`403 volume_not_member`),
  the safe path set (`api.CheckVolumePath`), the record that survives restarts (`volumes.json`), the audit (a ring of 500 lines per
  environment, and slog), and the limits (16 mounts per machine, 32 requests a minute, 32 volumes per environment, 64 members).
- **Audit has no values**: nothing secret exists in phase 1.
- **Late binding.** The engine takes the service through `machine.VolumeProvider`, set after the daemon builds both (the same shim as
  egress). The interface lives in `internal/machine` so that the command line, which links `internal/engine`, does not link Incus.

What was found on the real thing (`make e2e-one TARGET=podman SCENARIO=volumes_shared`, Incus 7.7, a `dir` pool): the shifted-volume
failure above. Also confirmed there: a custom volume is attached to a running container as a disk device, and a read-only device is
a read-only mount for root; `used_by` lists the instances; deleting a volume that a member still has works because the service removes the devices first (that
Incus refuses to delete a volume in use is the fake's behaviour, from Incus's documentation; the real message was not seen). The `dir`
pool of that environment accepted a quota (`size_enforced: true`), so the fallback for a pool that can't is tried only against the fake
(`TestVolumeWithoutQuotasIsMadeWithoutASizeAndSaysSo`); whether the real message contains "quota" is unproven.

## As built (phase 2)

Built: the `config` and `secret` kinds (the daemon holds the files, the guest agent projects them), the agent's `wei-agent volume list|mount|unmount`
(a program's request, decided by the daemon's own dynamic-mount code), the web view (the environment's Volumes section, the machine's Settings tab, the
`volumes` state event) and the command-line and Vagrantfile side (`wei volume file ...`, `files:`/`owner:`/`mode:` of `i.volume`). Not built: the request card for a machine
that is not a member (decision 5, open question 1: such a machine is refused, naming the volume, `volume_not_member`), a Windows machine as a member of `shared`, and a real Windows
run of the projection.

Where it is:

- **Agent** (`internal/agent/guest`): `volumes_project.go` (the projector: the swap, the tmpfs, the removal; a state file `volumes.json` in the agent's state directory holds names, paths and
  digests, never contents), `volumes.go` (the HTTP routes `PUT|DELETE /v1/volumes/projections/{name}`, `GET /v1/volumes`, the control stream `GET /v1/volumes/control` with `Upgrade: wei-volumes/1`,
  and the local socket), `volumes_cmd.go` (`wei-agent volume`), `volumes_unix.go` / `volumes_windows.go` / `volumes_peer_*.go`. Capability `volumes/1`. The wire types are in
  `internal/agent/api/volumes.go`; the host's client is `internal/agent/host/volumes.go`.
- **Daemon** (`internal/volumes`): `files.go` (the files of a volume: PATCH semantics, limits, `volumes-secrets.json` as in `internal/egress/secrets.go`), `project.go` (the projection: per-machine control session, push by
  fingerprint, unproject, states, the handler of the agent's requests, `Subscribe`/`Overview`), plus the changes in `service.go` / `ops.go`. The engine side is `engine.VolumeProjector`
  (`incusengine/volumes.go`, the fake in `fakeengine/volumes.go`), reached through `volumes.EngineHost` (the optional `Projecting` interface of a `Host`).
- **Fakes**: `incustest/volagent.go` (a world agent), `egress/fakeguest` runs the **real** guest agent code in the daemon's process on a folder (`WEI_FAKE_VOLUMES_DIR`), so `make e2e-fake` sees real projection (not tmpfs).
- **Web**: `web/src/components/EnvVolumes.tsx`, `web/src/pages/machine/VolumesSection.tsx`, `web/src/api/volumes.ts`, `web/src/lib/volumes.ts`, `web/mock/volumes.mjs`.
- **E2E**: `volumes_files` (fake, podman, host), `volumes_projection` (podman, host: the reader loop, the tmpfs, a restart), with the builtins `guest_file` and `guest_volume`.

Where it differs from the text above:

- **The agent's socket is root-only** (`/run/wei-agent-volumes/volumes.sock`, mode `0600` in a `0700` directory). The design said "any program in the machine"; but a request is decided by membership of the *machine*, so any local
  user could have made root write files. A program that is not root asks with `sudo wei-agent volume ...`. The agent also refuses a path with a link in it, and a directory that is not its own.
- **Windows secrets are on disk**, in a folder with an ACL (SYSTEM and Administrators), not in memory. The design had a flag `on_disk`; there is none: the reply of the agent says how the folder is protected (`protection`) and the audit
  repeats it. The swap there is a rename pair (`.new` / `.old`), which a reader may see as missing for a moment. **Unproven**: built, cross-compiled and vetted; no Windows machine was available.
- **The revocation line of the guest's journal** (design, decision 6) is a line of the agent's own log (`volumes: removed NAME at PATH`), not a journal entry; the daemon's audit has `unproject`.
- **No `on_disk` for Linux either**: a secret that cannot be put on a tmpfs is `unsupported` and nothing is written (the agent re-checks that the mount is a tmpfs before every write, so a mount that went is mounted again, or the write is refused).
- **Paths.** The same system-directory list applies to every kind, so `/etc/app` and `/run/secrets` are refused for a config or secret volume. A secret is on a tmpfs wherever it is, so `/run` would have been natural; it was kept off the list's exception because
  one list for people, Vagrantfiles and machines was the point of `api.CheckVolumePath`.
- **A secret's hash is not returned** (a short secret's SHA-256 would let whoever reads the answer test guesses); a config file's is.
- **The `volumes` event** carries every environment's volumes (keys and sizes, the states of the members); the page feeds the environments it has asked for from it.
- **`daemon state` for projection**: `envRec.Projected` (machine to volume and path) is persisted so that a member's files are removed again even if the machine was stopped, or the daemon restarted, when the member went. A volume's record is not
  forgotten while a machine still holds its files. The state of each member (`attached`, `pending_restart`, `unsupported`, `error`) is in memory and is built again after a restart (the first pass pushes again; the agent writes nothing when the digest is the same).
- **The mock and the real thing**: the first run against a real Incus (podman target, Incus 7.7, containers) passed `volumes_projection` without a fix: the reader loop read a 100 KB file 4985 times during 15 updates with no wrong read, the secret was on a tmpfs, and the agent
  brought it back onto a new tmpfs after `halt` and `up`.

### File names (decided 2026-12-25)

The first rule for the name of a file (a "key") of a `config` or `secret` volume was ASCII letters, digits, `.`, `_` and `-`, no leading dot, 128 characters. It refused
`レコーディング (2).m4a` when a person uploaded it. The owner's decision: **any ordinary name**. The rule is in `api/volumekey.go` (`CleanVolumeKey`, `FoldVolumeKey`) once, and the other copies call it
or mirror it: `web/src/lib/volumes.ts` (`cleanFileKey`, for the forms), `internal/agent/api` (`ValidVolumeKey`, which calls `api.CleanVolumeKey` and also insists on NFC, since the agent never normalises) and the
mock `web/mock/volumes.mjs` (it stands in for the daemon; `web/tests/volumes.test.ts` runs one table through the library and through the mock).

- Allowed: letters, marks, digits, spaces (Zs), punctuation and symbols of any script, stored in **NFC** (a name that differs from its NFC form is accepted and stored as NFC; the daemon normalises, in
  `changeFilesLocked`, the one place keys reach the files, and the REST handler, the CLI and the Vagrantfile mapper call `CleanVolumeKey` first to name what is wrong), at most **255 bytes** of UTF-8 (a Linux
  file name's limit; fewer UTF-16 units than that on Windows).
- Refused: `/` and `\`; NUL and every control character (Cc); format characters (Cf: bidi overrides, zero-width characters, the emoji joiner); private-use, unassigned and surrogate code points, U+FFFD,
  line and paragraph separators; the Windows-reserved `< > : " | ? *`; a leading dot (the projection's `..data` and `..<timestamp>` are dot names); a leading or trailing space and a trailing dot; the
  Windows device names `CON PRN AUX NUL COM1-9 LPT1-9` (and `COM¹²³ LPT¹²³`, `CONIN$`, `CONOUT$`) before the first dot, any case. An input of more than 1020 bytes is refused without normalising it.
- **Collision**: two names of one volume that are equal after Unicode simple case folding (`FoldVolumeKey`: each code point replaced by the least of its `unicode.SimpleFold` orbit; the rule of
  `strings.EqualFold`) are refused naming both, because a Windows machine's folder is case-insensitive. A PATCH is applied removals first, so `remove Old.txt` with `set old.txt` is a rename in one change.
- The volume name rule (63 ASCII characters) is unchanged.
- The agent's `VolumeProjection.Validate` refuses anything outside the rule (it is told only what the host already checked), including two names that fold alike. The projection code itself needs no change: a name is
  never more than one path element, and the `..data/<name>` link target holds the name as it is.
- `SecretLikeVolumeKey` looks at the NFKC form (full-width `ｐａｓｓｗｏｒｄ`), and has the same words in Japanese, Chinese and Korean (`パスワード`, `秘密`, `トークン`, ...). It is a nudge for a config volume, not a guard.
- **Unicode versions.** The daemon uses the tables of its Go toolchain and of `x/text/unicode/norm`; the browser's tables may be a version apart for the newest characters, so the form is advisory and the daemon decides.
  `x/text` is already a direct dependency (the agent's console decoders); `unicode/norm` adds no module.
- Not decided here: sequences such as family emoji (they hold U+200D, a format character) are refused; a name that starts with `-` is allowed (a command line needs `--`).

## As built (phase 3)

Built: the request cards for non-members, Windows machines as members of `shared`, `volumes.max_total_bytes`, the environment-level `config.volume`, and (added on
the way, because a bug showed that an environment whose machines were all not created could not be removed from the UI) removing an environment with its volumes kept or deleted.

Where it is:

- **Requests** (`internal/volumes/asks.go`, `project.go`): the agent's `volume mount` for a volume its machine is not a member of, with `volumes.ask_nonmembers`, makes an in-memory card (`vr_<hex>`) and holds the program for
  120 s (`api.VolumeAskHoldSeconds`, fixed). The control session of a machine that is a member of nothing is kept while the setting is on and the environment has a volume (`asking` in `project.go`), because the ask arrives on it. Routes
  `GET /environments/{env}/volume-requests` and `POST .../volume-requests/{id}` (`api/openapi.yaml`, `internal/rest/provision/volumes.go`); a person only (`insecure_origin`, MCP and machines have no route). The answer is
  `allow` with scope `once` (a temporary member, source `request`, `mount: on_demand`, access `ro` unless a shared volume's person chose `rw`, ended when the machine is seen not running or destroyed) or `member` (a person's member, mount auto),
  or `deny` (no scope or access; a second ask for the same volume within 30 s is refused with no card). Answers to an answered card are `409 already_decided`; `once` on an expired ask is `409 volume_request_expired`.
  Caps: 4 waiting per machine and 32 per environment (`429 volume_rate_limited`). The text of the program is cleaned (`cleanProgram`). The cards are in the `volumes` state event (`VolumesOverview{volumes,requests,settings}`; `GET /volumes`).
- **Windows shared** (`incusengine/volumes.go`, `internal/agent/guest/winshares*.go`, `api.CheckVolumePathFor`): Incus gets a virtiofs device with a neutral path and the Windows agent mounts the share at the member's Windows path (default
  `C:\ProgramData\wei\volumes\NAME`), as it does for synced folders (`optional`, so a missing driver is `pending_restart`, not a failed start). A member is `attached` only when the agent's `Shares()` says that it is mounted.
- **The cap** (`internal/volumes/service.go`): the sum of `size_bytes` of all shared volumes of all environments; refused `400` at `/size_bytes` (create, patch) and `/volumes/N/size_bytes` (a spec, via `CheckSpec`), naming
  `volumes.max_total_bytes`. Lowering the cap keeps what exists. `VolumeSettings{ask_nonmembers,max_total_bytes,total_bytes}` is in the overview.
- **`config.volume`** (`internal/vagrantfile/loader.rb`, `internal/vagrantcli/mapping.go`): a root-level `Scope#volume`, with `members:`; outer lines are declared first, then each machine's own `volume` line (which keeps its path, access
  and mount); one size and kind per name, as before.
- **Removing an environment** (`DELETE /environments/{env}?volumes=keep|delete`, `internal/vagrantcli/cmd_env.go`, `web/src/components/RemoveEnvironment.tsx`, `KeptVolumes.tsx`): see the proposed decisions.
- **Web**: `VolumeRequests.tsx` (the card; `MachineRequests.tsx` has the tray), `EnvVolumes.tsx` (the cap meter, the *Allowed on request* badge), `RemoveEnvironment.tsx`, `KeptVolumes.tsx`; the mock is `web/mock/volumes.mjs`.
- **E2E**: `volumes_requests` (fake, podman, host) and `env_remove_volumes` (fake, podman, host), with the builtins `guest_volume_start` and `guest_volume_wait` (a request waits for a person, so the program is started, answered through the API,
  then waited for).
- **Not proved**: everything Windows (the mount of a virtiofs share by WinFsp, and whether the read-only device holds there) was built against a fake agent only. The cards were tried against the fake daemon and, in podman, containers.

### Proposed decisions (the owner has not seen these)

1. **The routes** for requests are `/environments/{env}/volume-requests[/{id}]`, not under `/volumes/...`, so that a volume's own name can never be mistaken for the word `requests`; `GET /volumes` is the overview.
2. **Once** is until the machine stops (not a time), mounted on request, read-only unless chosen; **member** is a person's member from then on. Read-write can be chosen for a shared volume only; a config or secret volume is read-only.
3. **A refusal is remembered for 30 s**, the wait is 120 s and not a setting, and at most 4 requests wait per machine and 32 per environment.
4. **The cap counts the sizes of shared volumes** (not what they hold: Incus quotas), over all environments; 0 is none; 1 MiB to 1 PiB.
5. **Windows**: default path `C:\ProgramData\wei\volumes\NAME`; strict path characters (control and format characters refused for every path, `CheckVolumePath`); a read-only member relies on the Incus device being read-only.
6. **`config.volume` with no `members:` has no members** (nothing defaults to `*`), because a volume that every machine silently gets is the wrong default for files that are only meant to be asked for.
7. **Removing an environment asks what becomes of its volumes and chooses nothing for the person**: the daemon refuses a delete without `?volumes=` (`400`, `/volumes`, naming the volumes) and nothing is removed before it is given. **Kept** volumes stay under the
   environment's name (`Volume.kept`), can be listed and deleted, answer `404` to every other change, are not removed for lack of machines, drop their dynamic mounts and projections, and are the environment's again if one of that name is made again. Config and secret volumes follow the same choice.
   Because a volume goes with the last destroyed machine (decision of the owner), the volumes that remain at removal are those of an environment that was never brought up, or whose volumes were made after its machines were destroyed.
8. `wei global-status --prune` keeps volumes (it said nothing about them before), and `wei env remove` without a terminal wants `--keep-volumes` or `--delete-volumes`.


### Phase 3's proposed decisions: accepted (2026-12-25)

The owner followed the recommendations: kept volumes as built, the 30 s deny memory and the 120 s wait, no default members for a
`config.volume`, and the cap counting shared volumes only.

## As built (phase 4)

Snapshots, `wei volume resize`, and a boot identity for the once-grant. Everything marked **PROPOSED** below is a decision I took because the owner had not said; it can be turned round.

- **API** (`api/openapi.yaml`, `api/volume.go`): `GET|POST /environments/{env}/volumes/{volume}/snapshots`, `DELETE .../snapshots/{snapshot}`, `POST .../snapshots/{snapshot}/restore` (answers the volume). Codes: `volume_machines_running` (409),
  `volume_no_snapshots` (409), plus the usual 404/409/400 (`/name`). Only a person saves, restores and deletes (the same origin rule as every change of a volume). `PATCH` with `size_bytes` is the resize and is unchanged apart from the shrink check.
- **Shared volumes** (`internal/volumes/snapshots.go`, `internal/volumes/incusstore.go`, `internal/incus/conn.go`): Incus custom-volume snapshots. The `Storage` interface gained `Snapshots`, `Snapshot`, `DeleteSnapshot` and `Restore`; `incus.API` gained the four calls and `IsVolumeRunning`.
- **Config volumes**: the snapshot is a copy of the files in the daemon's own record (`record.Snaps`, `volumes.json`), so it costs nothing outside the state directory and survives a pool change. A restore bumps the generation and pushes the files to the members like any edit.
- **Boot identity** (`internal/volumes/project.go`, `asks.go`, `internal/agent/guest/volumes.go`, `util_unix.go`, `winsys_windows.go`): the agent's volumes control session says which start of the machine it is (`Hello.Boot`); a once-grant stores it (`memberRec.Boot`); a new
  session whose identity differs ends the grant through the same `endOnceGrants` path as a seen stop. See PROPOSED 5.
- **Resize** (`internal/volumes/ops.go`, `internal/vagrantcli/cmd_volume.go`): `wei volume resize VOLUME SIZE`; the cap and the pool's own refusals were already in `PATCH`.
- **Fake Incus** (`internal/incus/incustest/volumes.go`): snapshots behave as measured on a real Incus (below): duplicate name 409, `/` in a name 400, a restore refused while any instance that has the volume runs (the running check comes before the existence check), a volume's snapshots go with it.
- **Web**: `EnvVolumes.tsx` has a Snapshots part for shared and config volumes; the restore dialog names the running machines. The mock is `web/mock/volumes.mjs` (`/__mock/volumes/snapshot` seeds one made in the past).
- **E2E**: `volumes_snapshots` (podman, host): snapshot while running, restore refused naming both machines with nothing touched (devices still on, still running), one machine stopped is not enough, all stopped restores and the files are the snapshot's after `up`, config restore into a running machine,
  secret refused, delete, delete with the volume, and a kept environment's snapshots. Incusengine tests with the incustest world: `TestSharedVolumeSnapshotsAreRestoredOnlyWhenItsMachinesAreStopped` and `TestResizeOfASharedVolume`; the shared-volume path itself already had them.

### What a real Incus (podman target, `dir` pool) does

- Taking a snapshot of a custom volume while instances run: fine.
- Restoring (`incus storage volume snapshot restore`) while **any** instance that has the volume runs, even one of two: `Cannot restore custom volume used by running instances`. The check comes first, so it is the answer even for a snapshot that does not exist.
- Restoring when every such instance is stopped works with the devices still attached; the files are the snapshot's after `up`.
- A duplicate snapshot name: `Snapshot "x" already in use`; a name with `/`: `Invalid storage volume snapshot name: Name contains invalid character "/"`; deleting a volume deletes its snapshots.
- A `dir` pool reports no usage for a volume (only the total), so `Usage` is 0, and shrinking `size` below what is written is **not** refused by Incus there.
- Containers share the host's `/proc/sys/kernel/random/boot_id`, so the kernel's boot id says nothing about a container's start. The agent's start identity is the boot id plus the start time of PID 1 (`/proc/1/stat`, in ticks since boot).

### Proposed decisions (the owner has not seen these)

1. **A restore of a shared volume is refused while a machine that has it runs, naming the machines** (`409 volume_machines_running`, "stop them first: `wei halt a b`"), and the daemon stops and detaches nothing. Incus refuses anyway; the alternatives were to stop the machines or to detach the device and put it back.
   Detaching from a running container pulls the directory from under open files, and stopping a machine is the person's act. A member that is stopped, or an on-demand member that is not mounted, does not count.
2. **A secret volume has no snapshots** (`409 volume_no_snapshots`, also for listing): its values are write-only, so a person could not tell what a snapshot holds, and a restore would bring back values that were rotated or retired. Setting the files again is the way back.
3. **A config volume's snapshots are the daemon's own copies**, at most 16 per volume (`api.MaxVolumeSnapshots`, shared too) and 8 MiB of files together per volume (`api.MaxConfigSnapshotBytes`). Restoring replaces the files, not just the ones that differ, and the next `up` puts back what the Vagrantfile declares.
4. **Snapshots are not counted in `volumes.max_total_bytes`**: the cap adds up quotas, as decided for phase 3, and a `dir` pool cannot measure what a snapshot costs; `btrfs` and `zfs` snapshots cost what changed. Say so if you would rather count each snapshot at the volume's size.
5. **The once-grant's boot identity**: an empty identity (an agent that does not send one) is never stale, so an old agent behaves as before; numeric identities (Windows boot instant) differ only past a 15 s margin, so a clock correction does not end a grant; any other string differs when it is not equal. The cost of being wrong is small in both
   directions: a grant ended early asks again, and an old agent keeps the old (weaker) behaviour.
6. **A kept volume's snapshots can be listed and deleted but not made or restored** (`404`, the same as every other change of a kept volume); deleting the volume deletes them. Saving is a person's act on a volume, and a kept volume is nothing's.
7. **The command line is `wei volume snapshot save|list|restore|delete VOLUME [NAME] [--env ENV]`**, with `--env` as every other `volume` command, not `ENV/VOL`.
8. **A shrink below what the pool says is held is refused by the daemon (`400 /size_bytes`)**; where the pool cannot say (`dir`), nothing is refused and the figure is the quota only.

### Not proved

- A restore on a pool other than `dir` (btrfs, zfs, lvm) was not run; Incus's own rule (running instances) is the same for all pools as far as its code says, but only `dir` was measured. The shrink refusal on a pool that reports usage is covered by the fake only.
- The Windows start identity (the boot instant) was built and cross-vetted, not run on Windows.
- A restore with the volume mounted in a virtual machine (virtiofs) was not run.

### The owner's answers on phase 4 (2026-12-26)

1. Restoring a shared volume while a member runs: refused, explicitly (`409 volume_machines_running`, naming the machines).
2. No snapshots of secret volumes: accepted.
3. Config snapshots as daemon-held copies (16 per volume, 8 MiB): accepted.
4. Snapshots and `volumes.max_total_bytes` (the owner, after asking for a mitigation): each snapshot of a shared volume counts at its volume's size limit (a `dir` snapshot is a full copy), or at its measured use where the pool reports it (copy-on-write pools); at most 16 snapshots per shared volume; a snapshot that would pass the cap is refused naming it. To build.
5. Kept volumes: no restore, but an **escape hatch**: `wei volume export` (shared: an Incus backup tarball with snapshots; config: the files; secret: refused) and `wei volume import` into an environment. To build.
6. `--env ENV` plus a volume argument: good for now.
7. Leniency for an agent without a start identity: the owner noted it is temporary (nothing is released; agents are updated at
   the next `up`). To drop: an agent without the identity is too old and is replaced.
8. The shrink refusal only where the pool reports use, documented: accepted.

## As built (phase 5)

Answers 4, 5 and 7 of the owner's list above. Everything marked **PROPOSED** is a decision I took because the owner had not said; it can be turned round.

- **Cap** (`internal/volumes/asks.go`, `snapshots.go`): a shared volume counts `size * (1 + snapshots)`. The count is cached in the record (`record.SnapCount`) and made right when the snapshots are listed, saved or deleted, and on the reconcile pass (only when a cap is set, so a daemon without one pays no Incus
  call). `checkSnapshotLocked` refuses a snapshot, `checkTotalLocked` takes the multiplier for a resize and a spec, and an import checks `size * (1 + snapshots)` of the archive. The API's `VolumeSettings` has `snapshot_bytes` and `snapshot_count` (required), and a `Volume` has `snapshot_count` and `snapshot_bytes`.
  The Volumes tab's meter has the part that snapshots take, marked (`Meter`'s `part`).
- **Export and import** (`internal/volumes/export.go`, `archive.go`): `GET /environments/{env}/volumes/{volume}/export` (the archive, not an envelope: `application/gzip`, `Content-Disposition: attachment; filename="wei-volume-ENV-NAME.tar.gz"`) and `POST /environments/{env}/volume-import[?name=NAME]` (the body is the archive; answers the new
  `Volume`). The import path is not under `/volumes/` so that a volume called `import` can't collide (the same reason as `volume-requests`). Only a person calls either. An export that fails after its first byte ends the connection (`http.ErrAbortHandler`) and the CLI and the client see an error, not a short file.
  The CLI is `wei volume export VOLUME [FILE|-]` and `wei volume import FILE|- [--name NAME]`; the client has `ExportVolume` and `ImportVolume`, both streaming.
- **Shared**: `Storage.Export` streams the Incus backup (`CreateStorageVolumeBackupStream`, gzip, with snapshots) from the pool to the response; nothing is buffered. `Storage.Import` gives the tarball to `CreateStoragePoolVolumeFromBackup` (name override), then rewrites the volume's config: the daemon's labels
  and `size` (a pool that refuses the quota is told so, and the volume is `size_enforced: false`, as with Ensure), everything else gone but Incus's `volatile.*`; a volume that could not be finished is deleted.
- **Config**: a gzip tar of ours, format `wei-volume/1`: `wei-volume.json` first (name, kind, each file's size and SHA-256, the snapshots with theirs), then `files/KEY` and `snapshots/NAME/KEY`. **The snapshots are in it** (they are in the record already, so it cost nothing). `readConfigArchive` checks every size and hash, the key rules, and the limits of a config volume.
- **Secret**: `409 volume_no_export` naming the reason; an archive that says it is a secret volume is refused at import. The refusal is a line of the change log (`export`, `refused`).
- **Untrusted archive** (`scanBackup`): read once into a private file (`<state>/volume-import/`, mode 0600, removed at the end and swept at start), never extracted by the daemon; checked entry by entry: names, entry types, link targets (a link must stay inside the volume it is in, counting its own depth), nothing below a link,
  the layout, the index (custom volume, not optimized, `user.wei.managed`, a valid volume name, a whitelist of configuration keys, at most 16 snapshots, the snapshot directories match the index), the number of entries (2 M), of links (200 k), name length, the index (1 MiB) and the bytes (a volume's largest size times the snapshots). Incus then unpacks it, so a hostile
  archive has to get past the scan to get to Incus at all; the scan is the daemon's, not Incus's.
- **Fake Incus** (`internal/incus/incustest/volumes.go`): `ExportStorageVolume`/`ImportStorageVolume` produce and read the real layout seen on Incus 7.7 (below), with a note in place of files; an import onto a name that exists is `409`; `MemStorage` makes a backup of the same layout.
- **Dropped the leniency** (`internal/volumes/project.go`): an agent whose volumes session does not say its start identity is `too old` (`AttachUnsupported`, "update it: the next up does it"), and a grant with no recorded start is stale. `TestAnAgentThatSaysNoStartIsTooOld` pins it; no test had pinned the old behaviour.
- **Web**: **Import a volume...** on the tab, an **Export** button on each shared and config volume and on a kept volume's row (a hint for a secret one). `exportVolume` uses `showSaveFilePicker` and streams when the browser has it, else it collects a Blob and saves it; `importVolume` sends the `File` itself as the body.
- **E2E**: `volumes_export` (podman, host): described in its first line. Go: `archive_internal_test.go` (the hostile archives), `export_test.go`, `TestVolumeExportAndImportThroughTheAPI`, `TestVolumeExportAndImportCommands`, and the cap tests in `snapshots_test.go`.

### What a real Incus (podman target, `dir` pool, Incus 7.7) does

- The API extensions `direct_backup`, `custom_volume_backup`, `backup_override_name` and `storage_volume_backup_import` are present; a backup can be streamed to the client (`CreateStorageVolumeBackupStream`) without a stored backup object in Incus.
- **There is no per-snapshot usage.** `GET .../volumes/custom/V/snapshots/S/state` is `404 not found`; the volume's own `/state` gives `usage.total` and, on a `dir` pool, no `used`. By Incus's source, `dir` and `lvm` can't measure a snapshot and `zfs` knows it but doesn't expose it. So "at its measured use where the pool reports it" has nothing to read: **every snapshot counts at the volume's size**.
- A backup is a gzip tar: `backup/index.yaml` (`name`, `backend`, `pool`, `snapshots`, `optimized`, `optimized_header`, `type: custom`, `config.volume` and `config.volume_snapshots`, each with `config`, `content_type`, `created_at`...), `backup/volume/...` and `backup/volume-snapshots/NAME/...`, with the directories, files and symbolic links.
- An import keeps the configuration, `created_at` and the snapshots, and takes a name override.

### Proposed decisions (the owner has not seen these)

1. **Every snapshot counts at its volume's size, on every pool** (the owner's "or measured use where the pool reports it" has no source: Incus reports none). When a pool reports snapshot use some day, only `snapshotsLocked` and the cache change.
2. **The refusal of a snapshot or an import over the cap is `409 volume_cap_reached`**; a resize or a new volume keeps its `400` naming `/size_bytes` (it is a field of the request). Both name `volumes.max_total_bytes`, the total and what is left.
3. **An import is an environment's volume with no members**, named by `--name` or by the archive, and its settings are the daemon's: the labels, the size (the archive's, within 1 MiB to 1 TiB, else 1 GiB; raised to what the files need). Nothing else the archive's configuration carried is kept (security options, `snapshots.*` schedules, other `user.*`).
4. **Only archives that wei made are taken**: a backup whose volume lacks `user.wei.managed: "true"` and a valid `user.wei.volume` is refused, so a backup of somebody else's Incus volume is not imported through here. (`incus storage volume import` does that.)
5. **gzip or plain tar only**; xz, zstd, bzip2 and zip are named and refused. Incus's own export may be xz or zstd with another `--compression`; the daemon asks for gzip.
6. **The spool**: the body is stored in the state directory before it is used, because the scan has to finish before Incus sees a byte, and the archive can be as large as an upload (8 GiB, `MaxUploadBytes`). The cost is that much disk, briefly. An alternative that would stream without a spool would hand Incus an archive that has not been checked.
7. **Operations**: an export and an import are not `api.Operation`s, as no volume action is; the change log has `export` and `import` with `ok`, `refused` and `failed`. A download that fails part-way is a connection that ends (and `failed` in the log).
8. **The export is of a running volume** (a snapshot-like view while writers run), as `incus storage volume export` is, and a kept volume's too.
9. **The config archive's format** is ours (`wei-volume/1`), not Incus's: there is no Incus object to back up. It holds the snapshots (decision 3 of phase 4 allowed 16 and 8 MiB), and its limits are a config volume's: at most `api.MaxVolumeBytes` of files in the volume and `api.MaxConfigSnapshotBytes` in its snapshots.
10. **The web UI's export** streams to a file where the browser has `showSaveFilePicker` (Chrome, Edge) and otherwise holds the whole archive in the page's memory before saving: a big shared volume on Firefox or Safari is a bad idea; the CLI is the way. It authenticates with the same bearer token as every request, so it is a `fetch`, not a link.

### Not proved

- Export and import on a pool other than `dir` (btrfs, zfs, lvm), and a volume mounted in a virtual machine (virtiofs, block volumes are not custom filesystem volumes: refused by the index check).
- Incus's own handling of a hostile backup is not relied on and not tested; the daemon's scan is. A tarball that passes the scan and that Incus then refuses is `500` with Incus's message.
- A very large export (more than a few GiB) was not run.

### The owner's answers on phase 5 (2026-12-26)

Proposed decisions 1-4 and 7 accepted as built. 6 (the spool): fair, but it must be **documented** for users (the disk an import
briefly needs, up to the upload limit, and where). 5 (gzip or plain tar only): the owner asked about `.xz` and `.7z`; open until
answered. 10 (the web export holding the archive in memory on Firefox and Safari): the owner asked whether that really holds; open until answered.
- 2026-12-26, later: **5: take `.xz` and `.zstd` tarballs too, drop `.7z`** (refused by name). 10: a short-lived, single-use download
  link was suggested; the owner asked what difference it makes (answered: it matters for Firefox and Safari, see the reply); not decided.
- 2026-12-26, later: **10: build a daemon-made export token** (about 60 s, single use, one volume; asked for with the usual bearer
  token; the browser then downloads `GET .../export?token=` as an ordinary download). The CLI is unchanged.

### As built: xz and zstd archives (2026-12-26)

Decision 5 of phase 5 is replaced: an import takes a plain tar, **gzip**, **xz** or **zstd**, for a shared volume's backup and a config volume's `wei-volume/1` archive alike; **bzip2** and **zip** stay refused by name, and **7z** is refused by its magic bytes ("7z is not taken: it does not keep owners, permissions or symbolic links; make a tar"). Exports stay gzip. The kind is told from the first bytes, never from the name or the `Content-Type` (the CLI sends `application/gzip`, the web UI `application/octet-stream`; the handler's list of types was left as it is). Code: `internal/volumes/compress.go` (`sniffPacking`, `tarSource`, `handoff`), tests `compress_internal_test.go` (each packing, files made by the real `xz` tool in `testdata/` with all four checks and several blocks, the named refusals, bombs, memory bounds, damage), `TestAnXZOrZstdArchiveImportsAsGzipDoes` and, against the fake Incus, `TestAnXZOrZstdArchiveReachesIncusAsGzip`.

- **Decoders**: zstd is `github.com/klauspost/compress/zstd` (v1.21.0, now a direct dependency), made with one goroutine, `WithDecoderMaxWindow` and `WithDecoderMaxMemory` of 128 MiB (what the `zstd` tool takes without `--memory`) and low-memory mode. xz is `github.com/ulikunitz/xz` v0.5.16 (BSD-3-Clause, pure Go, no cgo; also now direct), but **not through `xz.NewReader`**: the library takes each block's dictionary size from the file and allocates it before reading the block, and its `DictCap` is a floor for LZMA2, not a limit, so a 100-byte file could make the daemon allocate 4 GiB (an allocation that fails is a fatal Go error, not a refusal). `xzReader` reads the container itself (stream header, block headers with their CRC32, the index, the footer; one stream; one LZMA2 filter, so no delta or BCJ; the checks none, CRC32, CRC64 and SHA-256, each verified) and gives each block's data to the library's `lzma.Reader2` with the dictionary capacity it has itself checked against 128 MiB (`xz -9` uses 64 MiB). At most 1 Mi blocks. Zero padding after the stream is allowed; a second stream or other data is refused.
- **Bombs**: the decompressed stream, for every packing (gzip had no bound before, apart from the sum of the entries' declared sizes), goes through `limitReader`: a config archive at `maxConfigArchive` (16 MiB), a backup at `maxBackupStream` (the most its files can be, 17 TiB, plus 2 KiB for each of the at most 2 M entries), the kind sniff at 1 MiB. The refusal says "unpacks to more than N bytes". A backup bound of 17 TiB stops a bomb by bytes, not by time: a stream of zeros that long takes hours to read. The spool's upload limit (8 GiB) and the request's context are what bound that; the scan does not watch the context yet.
- **The whole stream is scanned**: after the tar's end (and before the index checks) the rest of the decompressed stream is read, to a zero tail: nothing may follow the tar but zeros (tar's padding). Entries a tar reader stops before would be unseen by the scan and unpacked by `tar -x`-like readers; and reading to the end is what makes the decoder check the stream's own CRC or checksum, so a damaged xz or zstd file is refused, not half taken.
- **What Incus is given** (decided; the brief left it open): `handoff` gives gzip and plain tars through **as they are** (the spool file, what was scanned), and for xz and zstd **decodes them with the daemon's decoder and gzips the result on the way** (`gzip.BestSpeed`, an `io.Pipe`, no second file; the request to Incus has no length either way, as with an `*os.File`). The alternative, to hand Incus the xz or zstd file itself, is accepted by Incus (it reads gzip, xz, zstd and bzip2 backups) but then Incus unpacks it with its own tools (by my reading, tar with `-J` or `--zstd`, so the host's `xz` and `zstd` programs: not run to see), a decoder the daemon has not checked and one that can disagree with the daemon's about what the file holds. With the recompression, what Incus reads is by construction the stream the scan saw, in the one format everyone has; it costs CPU for the archives that need it (gzip level 1 is a few hundred MB/s). The fake Incus reads gzip and plain only, like such a host, so the test in `incusengine` passes only if the daemon hands gzip (checked: it fails with the file passed through).
- **Not done**: the Content-Type list in the OpenAPI document (`application/gzip`, `application/x-tar`, `application/octet-stream`) was left, since the document was not to be touched in this round; add `application/x-xz` and `application/zstd` to the handler and the document together if a client should say them (the daemon does not look at what the type says apart from the list). The web UI's file picker takes `.xz`, `.txz`, `.zst`, `.tzst` now.
- **Documented** for users in `docs/volumes.md`: the accepted formats, and that an import is first stored whole under `<state>/volume-import` (up to the 8 GiB upload limit) and removed afterwards.

### As built: the export token (2026-12-26)

The owner's decision on 10 (a daemon-made token, an ordinary download in every browser). Everything marked **PROPOSED** is mine, not the owner's.

- **Route**: `POST /environments/{env}/volumes/{volume}/:export-token` (the house style for a verb on a resource, as `:terminal-ticket`) answers `api.Secret` (`token`, `expires_at`, `Cache-Control: no-store`). It is a person's call (`volumesPerson`: refused over plain http away from loopback, `insecure_origin`, as export is) and **exists on the web listener only** (`403` on the socket and the proxy, whose clients send their own credentials with the export; the CLI is unchanged). The volume is looked at first (`Service.ExportCheck`, the checks `Export` makes before its first byte): `404` gone, `409 volume_no_export` secret, `409 volumes_unavailable` not made yet. So the page says why in the page, and a download is not the way to find out. `GET .../export?token=` is the same handler as before; `Referrer-Policy: no-referrer` is added to its headers (`Cache-Control: no-store` and `Content-Disposition: attachment` were there).
- **Token** (`webui.Auth.IssueExportToken`/`ConsumeExportToken`): 256 random bits in base64url (the same `newToken` as sessions and tickets), kept as a SHA-256 hash in memory only (a restart forgets them), compared in constant time against every held hash (`find`), **60 s** (`ExportTokenTTL`, the fake clock of the tests), **single use**, bound to the environment and the volume. Options: the export has none, so nothing else is bound.
- **Accepting it** (`Server.checkExportToken`, one more case of `serveAPI`'s switch): `GET .../volumes/V/export` with a `token` parameter takes the place of the bearer check, for that route and no other; a token opens nothing else (tested for the neighbours: the volume, its files, the list, `POST export`, import, the token route itself). It is spent **before** the handler runs, **also when it is for another volume** (as a ticket is: it was stolen or misused either way); a bad one is `401` with the code `export_token_invalid` (`api.CodeExportTokenInvalid`, in the OpenAPI `code` enum). Rules 1 and 2 of `web-ui-security.md` (Host, Origin) ran already. The `token` is taken out of the query (`q.Del`) before the handler, and the daemon never logs a query (the refusal log has the path only): `TestAnExportTokenIsNotLoggedOrPassedOn` runs the good, spent, foreign, cross-site and bad-Host ways and finds the token in no log line; `TestTheSpentTokenIsTakenOutOfTheQueryBeforeTheHandler` pins the strip.
- **PROPOSED 1: not bound to the origin it was asked at** (a ticket is). A link that the browser follows carries no `Origin` and no `X-Wei-Origin`, so behind a tunnel that rewrites `Host` to loopback (see `web-ui-security.md`) it looks like a loopback request, and a binding would refuse every export there. What is bound is the asking (a person, at an accepted origin, with the session); the token ends when its origin does (`EndOrigin`, tested).
- **PROPOSED 2: a request with `Sec-Fetch-Site: cross-site` is refused (`403 origin_not_allowed`) without spending the token.** A browser sets it and a page can't change it; the token is unguessable, so it is defence in depth only. A missing header (old browsers, `curl`) is not refused.
- **PROPOSED 3: at most 64 tokens; the 65th drops the oldest** (as the tickets and sessions do), rather than refusing: a click must work, and what is dropped is a click made long ago within one minute.
- **PROPOSED 4: `showSaveFilePicker` is dropped.** With the token every browser streams to disk by itself (the browser's download list shows progress and failures, and a "where to save" setting is the browser's), so the picker only added a second code path that ran in the page, tied to the tab, with no progress and a file left empty when the daemon refused. The web code is now `exportVolume` (ask for the token, hand the link to `followDownload`: a hidden `<a download>` clicked once). `apiStream` (its only user) is removed. The toast says the download **has started**: the page can no longer tell when it ends or whether it failed; the browser's list does. A hidden iframe was the alternative (it would keep an error page out of the page and could read it), but the response carries `frame-ancestors 'none'` and an attachment in a frame is a browser-specific corner; `download` on a same-origin link keeps a refusal from replacing the SPA in the browsers I know, and the token request catches the likely refusals first.
- **PROPOSED 5: the import request names `application/x-xz` and `application/zstd`** in the OpenAPI document and the handler takes them (`archiveTypes`), since a document that names a type the handler answers `415` to would be wrong; the bytes still decide (`TestVolumeImportTakesTheTypesTheDocumentNames`). The Go client still says `application/gzip`; the web UI `application/octet-stream`.
- **Tests**: `internal/webui/exporttoken_test.go` (single use, wrong volume and environment, 59 s and 60 s on the fake clock, the neighbours of the route, the origin rules, the bound, the hash, the log, the query), `TestVolumeExportTokenIsAskedForOnTheWebListenerOnly` (the route: web only, person only, secret and missing volumes, headers), `web/tests/volume-archive.test.ts` (the helper), `web/e2e/volumes.spec.ts` (the button against the mock: a real download event, the link's token, a second use, a foreign volume, a refusal in the page, a file picker that must not be used), and `web/e2e-daemon/daemon.spec.ts` (the same through the real Go daemon with its CSP).
- **Not proved**: a download behind a real tunnel that rewrites `Host` (reasoned from `effectiveOrigin`, not run); Safari and Firefox (Playwright's Chromium only; `download` on a link is old and common, but a refusal's behaviour differs by browser); a very large export through a browser; the CLI and the Go client were not changed. No scenario of the fake end-to-end harness drives a browser download (it has no builtin that catches one), so the token has no `e2e-fake` step.
