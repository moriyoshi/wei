# Catalogue boxes: ready-made service boxes (plan)

Asked for on 2026-12-24: bundle a set of default boxes, such as PostgreSQL, MySQL, k3s, RustFS, SeaweedFS, NATS and Valkey.
Status: **plan, decided (2026-12-24); nothing is built.**

**Since 2026-12-25 the spelling in this file's *As built* sections is the old one.** `first_boot`, `service.unit`, `service.ready` and `service.data` moved into `lifecycle:` (the first boot is the hook `first_start`, a script of the entry's folder that the build puts in the box), and the agent's `service/1` and `service-publish/1` are `lifecycle/1`: see *As built: phase 1* in [box-lifecycle.md](box-lifecycle.md). The text below is the history of how it was built.

## Decisions (the owner, 2026-12-24)

| # | Question | Decision |
|---|---|---|
| 1 | Recipes or prebuilt images | **Recipes**, built locally. No prebuilt images, so nothing to host or redistribute. |
| 2 | MySQL or MariaDB | **MariaDB**, from Debian's own packages. No Oracle repository. The entry is `mariadb`. |
| 3 | A fixed development password | **Allowed**: `i.service_option "password", "..."`. Generated stays the default. A given password goes into the same secret volume, so machines read it the same way. |
| 4 | Naming | **`wei/<name>`** for now, e.g. `wei/postgres`. |
| 5 | Team recipes | **Yes**, from the directory `/etc/wei/catalogs/`: one entry per file or folder, in the same format as the built-in ones. There is **no top-level catalog file** (no `/etc/wei/catalog.box` or similar). The command and API names follow the owner's spelling: `wei box catalog`, `catalog:`. |
| 6 | Versions | Carry only the versions upstream supports, and drop one when upstream does. |
| 7 | k3s as a container (2026-12-25) | **Try a container first**, the owner: k3s runs in an unprivileged container with `security.nesting` and `KubeletInUserNamespace` (its rootless mode's setting). The recipe asks for nesting by name, as a setting the catalog grants (not through the raw `incus_config` passthrough); never a privileged container. A VM only if a container can't be made to work, with the reason recorded. MariaDB, RustFS and SeaweedFS are containers, as planned. |


Today [concepts.md](../../../docs/concepts.md#box) says "Vagrant has a catalogue of boxes; this program has none". This plan
adds one. It also closes two TODO ideas: "a ready-made box with an SSH server" and "`box outdated` can't check anything
(no catalogue)".

## What the user gets

```ruby
config.vm.define "db" do |db|
  db.vm.box = "wei/postgres"          # or "wei/postgres-17"; a catalogue name, not an Incus image
end
```

- **On the Boxes page**, there's a **Catalogue** section. Each entry is a card with a name, a one-line description, its
  versions, its licence and a link upstream, plus **Launch** and **Add to the box list**.
- **The first use** of an entry builds the box as an operation, shown with its stages and Cancel. The box is then cached like
  any added box (`provision-box/wei/postgres/17/<recipe-hash>`). Later `up`s take seconds.
- **A machine from a catalogue box gets a `Service` pane** on its Overview. The pane shows:
  - whether the service is ready (its health check, run by the guest agent);
  - its ports;
  - a connection string with **Copy**, e.g. `postgres://app@db.<env>.wei.internal:5432/app`;
  - where the password is.
- **Credentials** are made at first boot. They go into a **secret volume** of the environment, e.g. `db-credentials`. That
  volume is projected into the service machine, and into any machine the Vagrantfile names (`members:`). So an app machine
  reads `/run/wei/volumes/db-credentials/password`, and no password is written into the Vagrantfile. This is what the
  volumes work was for (configMap/secret).
- **`wei box catalog`** (`list`, `show NAME`, `build NAME[@VERSION]`) and `wei box outdated` both compare the cache with the
  catalogue.

## What a catalogue entry is

It's a **recipe, not an image**. The package ships text only: one YAML file per entry, embedded in the daemon. The box is
built on the user's own host from a base image and upstream packages. Here's why:

| | A recipe, built locally (proposed) | Prebuilt images shipped or hosted by us | OCI images (`docker:postgres`) through Incus's OCI support |
|---|---|---|---|
| Package size | a few KiB | hundreds of MiB per box, or a server to run | none |
| Redistribution and notices | none: we ship no third-party binaries (`notices-check` is unaffected) | we would redistribute GPL software (MariaDB) and the rest, with notices and source offers | none |
| Updates | rebuild when the recipe, the base image or a pinned version changes | we'd publish every security fix | upstream's |
| Guest agent, SSH, volumes, egress, logs | all work: it's a system container or VM like any other | all work | **mostly not**: an application container has no init and no shell; the agent would have to be injected and run without systemd |
| First `up` | slower (minutes: packages download) | fast | fast |
| Offline | after the first build | yes | no |

So recipes are the default. OCI could be a later, separate kind for people who want an upstream image as it is, with a smaller
feature set.

An entry, for example `catalogue/postgres.yaml`:

```yaml
name: postgres
title: PostgreSQL
description: The PostgreSQL database server, one node.
licence: PostgreSQL License
upstream: https://www.postgresql.org/
versions:
  - version: "17"
    default: true
  - version: "16"
type: container            # or vm; or both, with a default
base: images:debian/13/cloud
arch: [amd64, arm64]
egress:                     # what the build may reach; nothing else
  - deb.debian.org:443
  - apt.postgresql.org:443
build:                      # runs once, in the build machine, as root, under the egress list above
  - script: postgres/install.sh
    env: { PG_VERSION: "{{version}}" }
first_boot:                 # runs in each machine made from the box, before the service starts
  - script: postgres/first-boot.sh   # makes the password, writes it to the credentials volume, creates the role and database
service:
  unit: postgresql.service
  ports: [{ guest: 5432, name: postgres }]
  ready: { tcp: 5432, exec: ["pg_isready", "-q"] }
  data: /var/lib/postgresql          # where its data is: snapshots, and a future "keep the data" volume
  credentials: { volume: "{{machine}}-credentials", keys: [user, password, database, url] }
  connection: "postgres://{{user}}@{{host}}:{{port}}/{{database}}"
options:                    # what the Vagrantfile may set: i.service_option "database", "shop"
  database: { default: app, pattern: "^[a-z][a-z0-9_]{0,62}$" }
```

Rules:
- **Pinned and verified.** A binary that isn't from a signed distribution repository (NATS, RustFS, SeaweedFS, k3s) has a
  pinned version and a SHA-256 for each architecture in the recipe. If the checksum doesn't match, the build fails and
  names the file.
- **The build runs under egress rules** made from the `egress:` list, through the existing egress proxy. A recipe can't reach
  anything else, so a compromised upstream script can't wander off.
- **Refuse what isn't supported, naming the field:** an unknown option, a version the entry doesn't list, `type: container`
  for an entry that is VM-only.
- **Recipe hash in the box version.** Changing the recipe, the base image's fingerprint or a pinned version makes a new box.
  `box outdated` reports it, and `box update` rebuilds it. Machines made from the old one keep running.

## The first entries

| Entry | Type | Source of the software | Licence | Notes |
|---|---|---|---|---|
| `postgres` | container | PGDG apt repository (`apt.postgresql.org`), versions 16 and 17 (18 on 2026-12-25; 15 and 19 on 2026-12-25 too) | PostgreSQL License | |
| `mariadb` | container | Debian 13's `mariadb-server` package | GPL-2.0 | Decision 2: MariaDB, not MySQL |
| `valkey` | container | Debian 13's `valkey` package | BSD-3-Clause | Password through `requirepass` from the credentials volume |
| `nats` | container | Release binary from GitHub, pinned with checksum | Apache-2.0 | JetStream on, its store under `data:` |
| `rustfs` | container | Release binary, pinned with checksum | Apache-2.0 | S3-compatible; young project, so marked *preview* in the catalogue |
| `seaweedfs` | container | Release binary, pinned with checksum | Apache-2.0 | One-node `weed server` with master, volume, filer and S3 |
| `k3s` | container (decision 7; was **vm** in the first plan) | The k3s release binary and the add-ons' airgap images, pinned with checksum (not `curl \| sh`) | Apache-2.0 | An **unprivileged** container with `security.nesting` granted by name (`grants: [nesting]`), the kubelet's `KubeletInUserNamespace`, the `native` snapshotter. The kubeconfig goes into the credentials volume (published by the first boot), with the server address rewritten to the machine's name. See *As built: phase 3*. |
| `base` | container, vm | Debian 13 with `openssh-server` and the agent | n/a | The TODO idea "a box with an SSH server" |

Clusters (a three-node NATS, k3s agents joining a server, SeaweedFS with separate roles) are **phase 4**. They need a way for
the entries of one environment to find each other: names come from the environment's DNS, and a join token goes through a
shared secret volume.

## How it fits what exists

- **Building** reuses the `box_create` operation (`POST /boxes/:create`), which already builds Windows boxes in stages. A
  new source kind, `catalog: {name, version, type}`, sits next to `windows`. The builder:
  1. launches a temporary machine from `base`;
  2. applies the egress list;
  3. runs `build:` through the agent;
  4. stops the machine and publishes it as an image under the box alias;
  5. deletes the temporary machine.
- **Vagrantfile:** `config.vm.box = "wei/<name>[-<version>]"` resolves to the catalogue. A missing box is built on `up`, as a
  stage of that operation. `i.service_option KEY, VALUE` sets options. Unknown keys are refused.
- **The guest agent** runs `first_boot:` and the `ready:` check, and reports readiness. It uses the same event path as
  `ssh-watch/1`, as a new capability `service/1`. The daemon shows the state on the machine and in the change log (kind
  `service`: ready, not ready, failed).
- **Volumes** carry the credentials: a secret volume made with the machine and removed with the environment. Data stays on
  the instance disk. A "keep the data when the machine is destroyed" option (a shared volume at `data:`) waits on volumes
  open question 3.
- **Introspection and MCP:** an AI client can list services and read their connection strings (never the passwords), through
  the existing introspection endpoint.
- **Where the files live:** `internal/catalogue` holds the embedded YAML and scripts, with the loader and validation. It's
  not WSL-specific, and the CLI also reads it for `wei box catalog` and Vagrantfile checks.

## Phases

1. **The format and the builder.** The loader and its validation, the `catalogue` source of `box_create` with the egress list,
   the recipe hash, and `wei box catalog list|show|build`. The first entry is `base`, the SSH-server box. Done when: an
   e2e podman scenario builds `base`, `up` uses it, and a second `up` doesn't rebuild.
2. **Services.** The agent's `service/1` (`first_boot`, readiness), credentials into a secret volume, the `Service` pane, and
   the entries `postgres`, `valkey` and `nats`. Done when: a podman scenario starts `postgres` and an app machine connects
   with the password from the projected volume.
3. **The rest, and the web catalogue.** `mariadb`, team catalogs from `/etc/wei/catalogs/`, `rustfs`, `seaweedfs`, `k3s` (with a VM scenario on a host target), the
   Boxes page **Catalogue** section, and `box outdated` and `box update` against recipe hashes.
4. **Clusters,** and possibly the OCI kind.

## Open questions

All six were settled; see Decisions. New questions go here.

## As built: phase 1 (2026-12-24)

What exists, and where it differs from the plan above. The spelling is "catalog" in code, CLI, API and docs
(`internal/catalog`, `wei box catalog`, `catalog:`); this file keeps its name.

- **Loader:** `internal/catalog` (`Load(fs.FS, origin)`, `Parse`, `Set`, `Resolve`) with the embedded `entries/base/`. Unknown keys
  are refused with a JSON pointer; the keys of later phases (`first_boot`, `service`, `options`, `credentials`) are refused by
  name, not ignored. A directory source (`/etc/wei/catalogs/`) is one more `Load` and `NewSet`; **it is not read yet**.
- **Alias scheme.** The built box keeps the existing alias `provision-box/<c|v>/wei/base@13` (`box.LocalAlias`), where the version
  is the entry's. The recipe is not in the alias; it is in image properties: `provision.catalog` (entry), `provision.catalog_recipe`
  (recipe hash), `provision.catalog_base` (fingerprint of the base image it was built on), `provision.catalog_build` (hash of both).
  So `box list`, `box remove` and a machine's reference to the box need no new code.
- **Two hashes.** The *recipe hash* is offline and static (SHA-256 of the entry's name, version, type, arch, base, egress,
  downloads and steps, with each script's SHA-256 and sorted env; title, description and licence are left out). The *build hash*
  adds the base image's fingerprint. `GET /box-catalog` and `box outdated` compare recipe hashes with no network; `check_base=true`
  (what `box outdated` sends) also asks the image server. A build is a no-op when the recipe hash is equal and the base fingerprint
  is equal or could not be looked up. The fingerprint recorded is the instance's `volatile.base_image` when it has one (Incus' image
  list can be stale after a refresh), else the remote one.
- **Isolation.** The build machine is a raw Incus instance (`provision-catalog-<10 hex>`, marker `user.wei.catalogbuild`) with
  `Profiles: []` and only a root disk: **no NIC at all**, which the engine checks. The egress service sees it through a registry
  (`engine.CatalogBuildEnvironment = "daemon:catalog-build"`, a daemon-owned environment, see [As built: daemon-owned instances](#as-built-daemon-owned-instances-and-postgresql-18-2026-12-25); machine = the entry's name, `alone`, `via proxy`) and its rules are
  `daemon`-source rules made by `Service.SyncDaemon` (no question is ever asked, `egress.spec_rules` doesn't apply, a cap
  violation fails the build before any script runs). The build is refused (`Unsupported`) when the daemon has no egress or a VM
  build can't run on the host. Before the image is published the proxy is taken out (registry set to none, rules emptied, wait
  for the detach, `EgressDetach`) and the build fails if any `wei-egress` marker is left in `/etc`.
- **Stages** (`internal/catalog/build`): resolve, launch, isolate, build, stop, publish, then cleanup (always, with a fresh context).
  Each has a time limit (5 min, 15, 3, 60, 5, 15, 5) and is cancellable; the operation's steps say `Stage: <name>`. A cached build
  ends after `resolve` and says "nothing to do". One build runs at a time (`Gate`): the API answers 409, `up` waits.
- **Restart.** When Incus first answers after the daemon starts (as for Windows builds), `reclaimCatalogBuilds` deletes instances
  with the marker that no running build owns, `provision-catalog-new/*` aliases (and their images when the build made them), and
  forgets the egress rules of the daemon-owned `daemon:catalog-build` environment. It only touches what carries our marker.
- **Resolution.** `config.vm.box = "wei/base"` or `"wei/base-13"`. `checkSpec` refuses an unknown name (`/machines/N/box`, listing
  the known ones), a version or type the entry doesn't have, and an architecture it doesn't build for. `up` builds a missing box
  inline as stages of its own operation. `wei/` is reserved: `box add`, `package` and `box create` refuse names that start with it.
- **API:** `POST /boxes/:create` takes a `catalog` source (one of `WindowsBoxCreate` or `CatalogBoxCreate`); `GET /box-catalog`;
  `Box.catalog`. **CLI:** `box catalog list|show|build`, `box outdated` and `box update` for catalog boxes, `box prune` skips them.
- **Tests.** Unit tests in each package, `internal/engine/incusengine/catalog_test.go` (fake Incus, ~19 cases including cancel,
  limits, reclaim, no NIC), the fake engine in `enginetest/catalog.go`, e2e `catalog_boxes_api`, `catalog_boxes_cli` (fake) and
  `catalog_base_build` (podman: builds `base` against the real Debian mirror through a new `forward` origin of the egress test seam,
  runs a machine from it, sshd is active, the second `up` and `box catalog build` don't download again).
- **Not done:** `/etc/wei/catalogs/`; the web **Catalog** section (only a "catalog" mark on the Boxes page and a Source row on the
  box page); a VM build and arm64 are written but untried on a real Incus; killing the daemon in the middle of a build on a real
  Incus is covered by a fake-Incus test only; a scenario that a script in the build machine can't reach an unlisted host (the
  machine has no NIC, a unit test checks that and that only the proxy lists the recipe's hosts).

## As built: phase 2 (2026-12-24)

Services: `postgres`, `valkey`, `nats`, with `first_boot`, `service`, `options`, credentials in a secret volume, the agent's `service/1`
and the machine's `service`.

- **Format** (`internal/catalog/service.go`, `load.go`). `first_boot` is a list of steps like `build` (scripts or `run:`); `service`
  has `unit` (optional: PostgreSQL's is a template unit that depends on the version), `ports` (name, guest port), `ready` (`tcp` of one
  of the ports and/or `exec`, a command line the agent runs with `WEI_CREDENTIALS_DIR` set), `data`, `credentials` (`volume`, default
  `{{machine}}-credentials`, and `files`, each a template; `password: "{{password}}"` is required and exactly that) and `connection`
  (a template that may not use `{{password}}`). Template words: `machine environment host port version` and the entry's options; an
  unknown word is refused naming the field. An option has `description`, `default` and an anchored `pattern` that the default must
  match; `password` is an option of every service and entries may not declare it. The keys of phase 1's "later" list are no longer refused by name. The recipe hash
  covers `first_boot`, `service` and `options` with `omitempty`, so `base`'s hash did not change. Wrong keys at the top level that
  belong under `service:` get a message that says so.
- **Options.** `MachineSpec.service_options` (map, at most 16 keys of 256 characters, key pattern `^[a-z][a-z0-9_]{0,31}$`); the Vagrantfile's
  `i.service_option KEY, VALUE` (strings, symbols, numbers, true/false become text; a key twice is refused). `Set.ServiceOptionErrors`
  (shared by the real engine's `checkSpec` and the fake) refuses options on a non-catalog box or on an entry that is not a service
  (`/machines/N/service_options`), an unknown name or a value that does not match (`/machines/N/service_options/KEY`, listing the names
  the entry has). A refusal never repeats the password. `SpecHash` has an explicit field list, so options do not make `spec_pending`.
- **The password.** `catalog.GeneratePassword` (crypto/rand, 32 characters of `A-Za-z0-9`). A fixed one (`password` option) must match
  `^[A-Za-z0-9._~-]{8,128}$`: no character that needs quoting in a URL, a shell, SQL or YAML, so no recipe has to quote it, and the redacted
  form `***` is refused as a value. It is stored in the stored spec as `sensitive_env` is (the state directory is 0600), read back as `***`
  (`EnvironmentSpec.Redacted`), added to the CLI's masked strings (`mapped.Secrets`), and put into the volume and nowhere else: the instance's
  configuration has `user.wei.service` (`machine.ServiceRecord`: entry, version, volume, path, keys, host, ports, connection, probes, options
  other than the password, `given_password` as a flag, `first_boot` done) and no value of the credentials.
- **Credentials volume** (`internal/volumes/credentials.go`, `engine.ServiceCredentials`). `EnsureCredentials` makes the secret volume
  (`Source = plugin:catalog`, which `ChangeByClass` counts as the Vagrantfile's), adds the machine as a member (source `plugin:catalog`), and sets the
  files only if the volume has no `password` yet or the request says `Replace` (a given password before the machine's first boot); a key that
  a newer recipe has and the volume lacks is added. It notes `create`, `member_add` and `files` (key names only) in the change log with `by daemon`.
  A volume of that name that is not a secret volume is refused naming it. The volume then follows the volumes service's lifetime rules (gone with
  the environment's last machine). `CredentialsProjected` says whether the machine holds the files at the volume's current generation;
  `CredentialValues` gives the password so that the first boot's output can be cleaned of it (`***`) before it reaches the operation.
- **Members join through the Vagrantfile**, `i.volume "db-credentials", kind: :secret, path: "/srv/secrets/db"` (existing syntax; `SyncSpec` makes the
  volume if the app machine is made first, `EnsureCredentials` finds it if the db machine is). No new syntax was added. A person can also add a member.
- **`up`.** `mc.create` writes `user.wei.service` into the instance; `mc.up` calls `ensureServiceCredentials` before the machine starts, and after
  `settle` `serviceFirstBoot`: wait (up to 90 s, 300 ms polls) for `CredentialsProjected`, send the entry's `first_boot` steps (with `Plan.Env`, so
  `WEI_CATALOG_VERSION` is there) to the agent's `service/1` stream, show its output as the operation's (`first-boot` provisioner), then set `first_boot` in the record.
  Provisioners of the Vagrantfile run after it. A failure is the `up`'s failure and is written to the change log (`service`, `first_boot`, `failed`, no text of the guest's).
- **Agent `service/1`** (`internal/agent/api/service.go`, `guest/service.go`, `host/service.go`). One stream target `service` with two modes. `first_boot`: the
  agent waits for the credential files (up to `WaitSeconds`), runs each script via `sh` from a 0700 file in `/var/lib/wei-agent/service` with `WEI_CREDENTIALS_DIR`,
  streams lines (cut at 4096 characters, 4 MiB in all), keeps `first-boot.done` (or `first-boot.failed`, which a retry clears) and kills the process group on cancel. `watch`:
  `starting` until the first boot is done, `failed` when the unit is failed (`systemctl is-failed`, at most every 15 s) or the first boot failed, `ready` when
  the port listens (`/proc/net/tcp`, no connection) and, if the entry has an `exec`, the exec has answered once (run only while the port listens and has not answered,
  with a pause of 1, 2, 4, 8 up to 30 s; an entry with `exec` and no `tcp` runs it every 30 s). A report is sent on change and every 300 s.
  The host side checks every report (`ValidServiceReport`: state in the three, detail cleaned and cut at 300) and the follower
  (`incusengine/service.go`, a copy of the SSH follower: reconcile every 3 s, backoff, 30 lines a minute then a 2-minute pause) publishes `Machine.service` and
  writes a `service` line to the change log **only on a change of the state** (`ready`, `not_ready`, `failed`; the first observation is a baseline and writes
  nothing), `by machine:NAME`, with the state as its detail and none of the guest's text. A Windows agent has no capability and answers `unsupported`.
- **Old agents.** An agent without `service/1` makes `up` of a service machine fail with a message that names `agent update` (and `agent_auto_update`). The
  alternative, starting the machine without a first boot, would leave a service with no password and an unstarted server that looks created; refusing is the only
  honest answer. The check happens after the machine starts (the capability is only known from the agent) and before provisioners. Machines of other boxes are not affected.
- **Probes and what they cost** (measured on a real Incus, `e2e/scenarios/catalog_service_*.star`): the steady state is the listening-sockets table (no connection,
  nothing logged). The exec runs once the port listens: `pg_isready -h 127.0.0.1` (the server's journal after it has been up: the two systemd lines and nothing else; no
  `FATAL`, no `connection`), `valkey-cli ping` with `REDISCLI_AUTH` read from the volume (valkey-cli 8.1 reads `REDISCLI_AUTH` and ignores `VALKEYCLI_AUTH`; nothing in the log about
  a client), NATS `/healthz` on the loopback-only monitoring port with bash's `/dev/tcp` (no client log line).
- **Entries.** `postgres` (PGDG `trixie-pgdg`, key from `https://www.postgresql.org/media/keys/ACCC4CF8.asc` pinned by its fingerprint
  `B97B0AFCAA1A47F044F244A07FCC7D46ACCC4CF8` and exactly one key; no cluster at install (`create_main_cluster = false`); first boot makes the cluster
  with `C.UTF-8`, `listen_addresses = '*'`, `include_dir = 'conf.d'` (the cluster's `postgresql.conf` does not have it), `host all all samenet scram-sha-256`, the role and database; the SQL goes in on stdin with
  `log_statement = none` and `log_min_error_statement = panic` for that session). `valkey` (Debian's `valkey-server` and `valkey-tools` 8.1; the package's service disabled in the box, `include /etc/valkey/wei.conf`
  with `bind * -::*` and `requirepass` written at first boot, 0640 root:valkey; url `redis://default:PASSWORD@...`, because valkey-cli 8.1 refuses `redis://:PASSWORD@`). `nats`
  (the release binary 2.15.4 through the entry's `downloads`, pinned with the SHA-256 of `SHA256SUMS`, which equals what GitHub shows and what was computed; a `nats` system user; a unit
  that is installed and not enabled; config written at first boot with `jetstream { store_dir }`, `authorization { user, password }`, monitoring on 127.0.0.1:8222).
- **A bug of phase 1 found on the real Incus:** the download script did not use the build machine's proxy (`curl: (6) Could not resolve host: github.com`), because the agent
  writes the settings for login shells, not the step's environment. `DownloadScript` now reads `/etc/profile.d/wei-egress.sh` (`WEI_EGRESS_ENV` for a test).
- **Fakes.** `incustest.World` has `OldService`, `SetServiceReport`, `FailFirstBoot`, `EchoInFirstBoot`, `FirstBootRuns`, `FirstBootRequests`, `ServiceWatchOpen`,
  `ServiceInject`; the fake engine (`enginetest/service.go`) uses the real volume service (the daemon gives it with `SetServiceCredentials`) and has `SetServiceState`.
- **Not done / not proven:** `wei/mariadb`; VMs (the entries are containers); arm64 builds
  (the sums and the repository have both, nothing was run on arm64); the host name `<instance>.incus` works on the bridge of the test environment (the app machine connected by it); with
  `isolation = :peers` the machine's own name is used and was **not** tried against a real Incus; a service machine packaged with `wei package` after its first boot carries the agent's
  mark and would not run its first boot again (not handled); the credentials volume stays when the service machine is destroyed alone while other machines of the environment remain (it goes with the last machine), and a service machine made again finds the old
  volume and keeps its password (its first boot sets the new cluster's role from it; reasoned, not run).

## As built: daemon-owned instances and PostgreSQL 18 (2026-12-25)

**A bug of phase 1: the name `catalog-build`.** The egress service keys everything by environment name (machines, rules, questions,
lookups, the audit, the forgetting of an environment whose last machine is gone), and the build machines were shown to it in an
environment named `catalog-build`. Nothing reserved the name, so a person's real environment of that name had its machine's egress
agent looked up among the build machines (`NotFound`, and so no proxy at all), had its rules dropped at the end of every build
(`Forget`), and shared the service's per-machine state with a build machine of the same name as the machine. Found in a review of the code, not on a
real Incus; reproduced on the fake (the three tests below fail with the old name).

- **The namespace** (`api/daemonowned.go`): `api.DaemonOwned(kind)` is `"daemon:" + kind`, `api.IsDaemonOwned(env)` tests it. A `:` is not in the
  name rule (`^[A-Za-z0-9][A-Za-z0-9_.-]{0,62}$`), so no environment a person can name (REST, Vagrantfile, launch form, CLI, MCP) can
  equal such a name. `engine.CatalogBuildEnvironment` is `daemon:catalog-build`. It is for **instances the daemon makes for itself and no
  person owns**; the cert-manager plugin ([cert-manager-plugin.md](cert-manager-plugin.md)) and any later plugin that runs instances take
  `api.DaemonOwned("<plugin>")`, not a name of their own.
- **Where it can be seen.** The egress service is the only consumer that keys by it. The routes of REST check `env` with `ValidName` before
  anything else, so `GET /environments/daemon:catalog-build/egress` is a 400, and the routes need an existing environment of the engine, which a
  build machine is not (`ListEnvironments` has none, tested). No view lists the environments of the service (`Overview` has only the questions,
  and a daemon rule never makes one), so the web tray, MCP and the CLI never show a build machine. The change log has no line for it: the
  rules are `Source = daemon`, written to no log, and the forgetting of a daemon-owned environment that is gone
  (`Service.ForgetEnvironment`) is silent, as `ForgetQuietly` is. The audit's slog line says `environment=daemon:catalog-build`, which is
  readable and is only in the daemon's own log.
- **`incusengine.egressAgent`** answers `NotFound` for any other daemon-owned name (there are no others yet) instead of looking a person's
  machine up under it.
- **Tests that fail without the fix:** `incusengine.TestAnEnvironmentCalledCatalogBuildKeepsItsEgressAcrossABuild` (a person's `catalog-build` with a
  machine `demo` and a build of the entry `demo` at the same time: two machines offered to the service with two different environments, each
  attach reaches its own instance, the end of the build forgets the build's environment only), `daemon.TestAnEnvironmentCalledCatalogBuildKeepsItsEgressRulesAcrossABuild`
  (the real engine over the fake Incus with the real egress service: with the old name the person's machine never gets its proxy, `NotFound`),
  `egress.TestAPersonsEnvironmentCalledCatalogBuildIsNotTheBuildMachines` (the service's own state of both environments, the end of a build and the
  forgetting of a gone one, and no change-log line), and `api.TestDaemonOwnedNamesAreNotNamesAPersonCanGive`.

**PostgreSQL 18** is a third version of the entry `postgres` (`18`, `17` the default, `16`).
- Checked on 2026-12-25: postgresql.org's versioning page lists 15, 16, 17, 18 and 19 as supported (18.7 current, final release 2030-11-14); the
  PGDG repository `https://apt.postgresql.org/pub/repos/apt/dists/trixie-pgdg/` has `postgresql-18` and `postgresql-client-18` 18.7 for `amd64` and `arm64`
  (`.../dists/trixie-pgdg/main/binary-{amd64,arm64}/Packages.gz` and the `18` component). The key and the egress list are the same; nothing in the recipe
  is per version except `WEI_CATALOG_VERSION`.
- **The default stays 17.** Debian 13's own `postgresql` metapackage is 17 (`17+278+deb13u1`), a person who tries the entry expects what the distribution gives, and
  nothing in the project asks for the newest one by default. A person who wants 18 writes `wei/postgres-18`.
- **What 18 could have changed in the recipe, and what was found** (`catalog_service_postgres` on podman, 2026-12-25, amd64, passes in 4 min 53 s with 17 and then 18): nothing the
  recipe relies on. The layout is the same (`/etc/postgresql/18/main`, `/var/lib/postgresql/18/main`, unit `postgresql@18-main`, `pg_createcluster` with the
  same `--auth-local`/`--auth-host`), the cluster's `postgresql.conf` is handled by the same `include_dir` check, `pg_hba.conf` takes the same line, `scram-sha-256`
  is still the default of `password_encryption`, `pg_isready` and the `\gexec` SQL work, and the server's journal after the probes is the same two systemd lines.
  The one difference seen is the project's own: `initdb` of 18 turns **data checksums on** by default (`show data_checksums` is `on` in 18, `off` in 17). It is
  not a setting of the recipe and needs nothing; it is written in `docs/catalog.md`. The scenario is now one function run for 17 (the default box) and for 18
  (`wei/postgres-18`), with the unit and folders named by the version, a check of `server_version`, and the same checks of the password, the restart and the
  service states. arm64 was not run (the repository has the same packages).
- **Not done:** 15 and 19 are also supported now (decision 6 says to carry what upstream supports); the brief named 18 only. 19.0 has just been released (2026-11-19).

## As built: phase 3 (2026-12-25)

What was built: the entries `mariadb`, `rustfs`, `seaweedfs` and `k3s`, PostgreSQL 15 and 19, and the administrator's entries in `/etc/wei/catalogs/`. The web UI's Catalog section was built afterwards: see *As built: the web UI* below.

### The entries

| Entry | Source and version (checked 2026-12-25) | Notes |
|---|---|---|
| `mariadb` | Debian 13's `mariadb-server` and `mariadb-client`, `1:11.8.9+ds-0+deb13u1`. 11.8 is a long-term series, community support until 2028-06-04 ([mariadb.org/about/#maintenance-policy](https://mariadb.org/about/#maintenance-policy)). Licence GPL-2.0 (the client library LGPL-2.1). Egress: `deb.debian.org:80,443` only. | The package's own data directory and service are removed at build time; the first boot runs `mariadb-install-db` (root is `unix_socket`, no test database), writes `99-wei.cnf` (`bind-address = 0.0.0.0`, `skip-name-resolve`), then makes the database and the user over the socket with the statements on standard input and `sql_log_bin = 0`, `sql_log_off = 1`, so the password is in no binary log or general log. The user's account is for `localhost` and for the machine's own network written as `ADDR/NETMASK` (worked out from the default route's address, in `sh`), so a machine of another network gets "not allowed". The client of 11.8 verifies the server's certificate unless the password proves it, so the scenario's negative checks pass `--skip-ssl-verify-server-cert`. |
| `rustfs` | The project's release `1.1.0` (2026-12-18; `https://github.com/rustfs/rustfs/releases`), the static musl zip, SHA-256 from its `SHA256SUMS` (amd64 `13774255...a108018`, arm64 `5677ac0f...de1c5`). Apache-2.0 (`https://github.com/rustfs/rustfs/blob/main/LICENSE`). Egress: `deb.debian.org`, `github.com`, `release-assets.githubusercontent.com` (Debian only for `unzip` and `strip`, purged after). Marked *preview*. | S3 credentials: `RUSTFS_ACCESS_KEY` and `RUSTFS_SECRET_KEY` in `/etc/rustfs/rustfs.env` (root:rustfs 0640; the options of `rustfs server --help` of 1.1.0 also have `RUSTFS_ACCESS_KEY_FILE`, which was not used because the unit's `EnvironmentFile` is simpler and the same mode). Readiness is `GET /health` on 9000, which answers 200 with no credentials (checked on the binary). The binary is 754 MB as released and 579 MB after `strip`: a box of about 600 MB; the project's size is its own. Checked locally: a bucket, a PUT and a GET with `curl --aws-sigv4`, and a wrong secret gives `SignatureDoesNotMatch`. |
| `seaweedfs` | The project's release `4.59` (2026-12-21; `https://github.com/seaweedfs/seaweedfs/releases`), `linux_amd64.tar.gz` (SHA-256 verified on the download) and `linux_arm64.tar.gz` (from GitHub's digest of the asset). Apache-2.0. Egress: `github.com`, `release-assets.githubusercontent.com` only. | `weed server -s3 -s3.config=/etc/seaweedfs/s3.json` with an identity of actions `Admin Read List Tagging Write`. **Only S3 is on the network.** `weed server` opens the master, the volume server, the filer and a gRPC port for each (no password unless `security.toml` is set up; what they accept from a stranger was not tried), so everything binds `127.0.0.1` and a systemd socket unit (`seaweedfs-s3.socket` with `systemd-socket-proxyd`) is the network's port 8333, passing on to the gateway's HTTP on 8334. `-s3.port.iceberg=0 -s3.port.lance=0` and `-s3.iam=false` turn the other listeners off. Readiness is `/healthz` on 8334. |
| `k3s` | `v1.37.4+k3s1` (2026-12-16; `https://github.com/k3s-io/k3s/releases`), the binary and `k3s-airgap-images-ARCH.tar.gz`, SHA-256 from the release's `sha256sum-ARCH.txt` (binary: amd64 `ad6b0a99...5107`, arm64 `01b36617...18f0`). Apache-2.0. Kubernetes 1.37 is maintained until 2027-10-28 ([kubernetes.io/releases](https://kubernetes.io/releases/)). | See below. |
| `postgres` 15 and 19 | PGDG `trixie-pgdg/main` has `postgresql-15` 15.20 and `postgresql-19` 19.0-2 for amd64 and arm64; postgresql.org's versioning page (2026-12-25): supported 15 to 19, 14 ended 2026-11-12, 19.0 released 2026-11-19. | The versions are now `19, 18, 17 (default), 16, 15`. The scenario runs 17 in full and the others with a shorter set of checks. |

Version numbers in `entry.yaml` for the release entries are the project's own (`1.1.0`, `4.59`, `1.37.4`); a newer release is a new version with new sums, written by a person.

### The loader grew three things

1. **`downloads[].urls`** (an address for each architecture) next to `url`, because RustFS names its files `x86_64` and `aarch64`, and a URL may not hold `{{arch}}` for that. Checked against the egress list per architecture.
2. **`grants: [nesting]`**, a list of names from a short fixed list (`catalog.Grants()`), not a map of Incus keys. A name that is not in the list is refused at `/grants/N`; nesting is refused for an entry that may be a VM (`/grants/N`, since the setting is a container's). `Entry.Settings()` is the Incus keys a grant makes (`security.nesting=true`) and the engine applies them to the instance it makes (`incusengine/plan.go`) after the machine's own settings. A machine of the entry that sets `security.nesting` to anything but `true`, or `security.privileged` to a true value, is refused naming `/machines/N/incus_config/...` (`Set.GrantErrors`, run by the real engine and by the fake). The raw `incus_config` is unchanged for everything else. The grant is part of the entry and so of its recipe hash? **No**: the hash covers the build, and a grant is a property of the machine; changing it changes the machines made, not the box.
3. **`service.credentials.published: [names]`** and the capability `service-publish/1`. k3s's kubeconfig exists only after k3s runs (its client certificate and the address are its own), so the files of a credentials volume cannot all be known when the daemon makes it. The first boot's scripts get `WEI_PUBLISH_DIR` (`/var/lib/wei-agent/service/publish`, root only, emptied before each try) and leave the listed files there; the guest agent returns them in `ServiceDone.Files` (also when the first boot was done before, so a daemon that stopped before it took them is not stuck). The daemon **does not trust them**: `host.ValidPublished` accepts only the listed names, UTF-8 with no control character but `\n` and `\t`, 8 KiB a file, 4 files and 24 KiB in all. `engine.ServiceCredentials.PublishCredentials` puts them into the secret volume (`volumes.Service.PublishCredentials`: only a volume that the catalog made, skipping unchanged content). A first boot that lists a file and does not leave it fails. An older agent without the capability is refused with the same "update the agent" error as for `service/1`, and only for an entry that publishes.

### Administrator's entries

- Directory `/etc/wei/catalogs` (`product.CatalogDir`; `weid serve --catalog-dir`; the fake e2e target passes its own so a test never reads the machine's folder). `catalog.LoadTeam` uses the same `Load` as the built-ins (one `NAME.yaml`, or a folder `NAME/` with `entry.yaml`; unknown keys refused with a JSON pointer), then marks the entries as team entries. A missing directory is no problem; a file that is not a directory is one problem. Dot files are ignored; anything else that is not `.yaml` or a folder is a problem (`not an entry`).
- **Naming: `catalog/NAME`** (`api.CatalogTeamPrefix`), box `catalog/NAME`, `Entry.Key()` is `catalog/NAME` and a built-in's is `NAME`, so the two scopes are separate maps and an administrator's `postgres` is `catalog/postgres` next to `wei/postgres`. The first idea, `team/NAME`, was dropped on the first test run: `team/` is a name that people give their own boxes (21 files of this repository's tests and docs do), and a reserved prefix that people type is a bug. `catalog/` had no use in the repository, and `box add`, `package` and `box create` refuse it like `wei/` (`box.CheckReserved`). The `name:` field is `NAME` alone and must be the file's or folder's name (so `name: wei/x` or `catalog/x` is refused at `/name`). The `catalogname` pattern of the API is `^(catalog/)?[a-z][a-z0-9]{0,30}$`.
- **Problems.** `catalog.Problem` has `Origin` (the directory) and `Path` (the file in it), and `Error()` prints `DIR/FILE /pointer: reason`. A refused entry is left out; the others load. The daemon logs one `WARN` for each; `GET /box-catalog/problems` (`api.CatalogProblem`) lists them (the built-in entries' own problems are bugs of the program, tested for, and not listed); `wei box catalog list` has a SOURCE column (`built-in` or the directory) and a section "Entries of the administrator's catalog directory that were left out". An older daemon with no such route is tolerated by the CLI.
- **Reload: none.** The directory is read when the daemon starts. A reload that races a build in progress or a machine that is using a team box has no good answer yet, and `systemctl restart weid` is cheap (the daemon recovers). Said in `docs/catalog.md`.
- Tests: `catalog.TestTeamEntries*` and `TestABrokenTeamEntry...` (a temp dir; a file and a folder entry; the path and field of a refusal; the built-ins unaffected; the prefix), the fake e2e scenario `catalog_team_entries` (the fake daemon reads a directory that the new builtin `catalog_team_put` fills; restart, list with sources, the refused with path and field, build and `box list`, the reserved name), and `api` contract tests.

### k3s in an unprivileged container: what was tried

**Recipe.** `grants: [nesting]`; `/etc/rancher/k3s/config.yaml` written at the first boot with `token` (the machine's password), `tls-san` (the machine's name from the credentials), `write-kubeconfig-mode` and `write-kubeconfig-group` (the options `kubeconfig_mode`, default `0600`, and `kubeconfig_group`, default `root`; see *As built: k3s's kubeconfig options*), `snapshotter: native`, `kubelet-arg: feature-gates=KubeletInUserNamespace=true`, `kube-proxy-arg: conntrack-max-per-core=0`; `/dev/kmsg` is a link to `/dev/console` (`tmpfiles.d`, the way kind does it); the unit is the project's own (`Type=notify`, `Delegate=yes`, `KillMode=process`). The first boot waits for `/readyz`, then writes the kubeconfig with `127.0.0.1:6443` replaced by the machine's name into `$WEI_PUBLISH_DIR/kubeconfig` (about 3 KiB).

**What was verified (2026-12-25, amd64, Incus 7.7 in the podman test environment; an unprivileged Debian 13 container with `security.nesting=true`).**
- The control plane runs: `k3s server --disable-agent` with `snapshotter: native`, `tls-san` and a token gives `kubectl get --raw /readyz` = `ok`; the kubeconfig's server is `https://127.0.0.1:6443` and the certificate has the `tls-san` names.
- **The kubelet and the pods could not be proven in the podman environment, and not because of the container.** k3s's agent refuses to start unless the cgroup it runs in has the `cpuset` controller (`pkg/cgroups.validateCgroupsV2`, called unconditionally by `pkg/agent/run.go`): `failed to find cpuset cgroup (v2)`. The developer machine's systemd gives a *user* session only `cpu memory pids` (`/sys/fs/cgroup/user.slice/user-1000.slice/user@1000.service/cgroup.controllers`), and a rootless Podman, and so every Incus container inside it, has no `cpuset`. There is no sudo here to change that. Root Podman, and the WSL distribution `wei`, which would have it, were not used (no approval to import, stop or touch a distribution).
- What was tried to get past it, to see whether anything *else* would stop the kubelet: (1) a bind mount of a file with `cpuset` listed over the container's `cgroup.controllers` passed k3s's check, and the kubelet then failed with `openat2 /sys/fs/cgroup/cgroup.controllers: invalid cross-device link` (it opens it with `RESOLVE_NO_XDEV`), so a fake is no workaround; (2) an unprivileged container is not what stops it: no other error was reached before the cpuset one.
- Other messages seen and **not** fatal: `modprobe` of the iptables modules fails, `Failed to set sysctl nf_conntrack_max: permission denied` (hence `conntrack-max-per-core=0`), `/dev/kmsg` missing (hence the link).

**So the status was: not disproven, not proven (see *k3s proven in an unprivileged container*, below, for the result).** A container is not ruled out, and **the VM was not switched to**. The scenario `catalog_service_k3s` declares `requires("cpuset")`, a new capability (`internal/e2e`: the host target reads `/sys/fs/cgroup/cgroup.subtree_control`; the podman environment's `capabilities` script reads its own `cgroup.controllers`), so it skips with that reason here and runs where the controller is delegated: the host target as root, or in a distribution whose systemd delegates `cpuset` to the user manager. Until someone runs it there, the claim "pods run in an unprivileged container" is an expectation (the control plane works; the kubelet's settings are k3s's documented ones) and not a result. If it fails there for a reason of the container, the next step is the recorded decision 7: say why, and only then a VM entry.

### k3s proven in an unprivileged container (2026-12-25, later the same day)

Run by hand with the installed `wei` CLI in the `wei` WSL distribution (Incus 7.7 as root; `/sys/fs/cgroup/cgroup.controllers` and `cgroup.subtree_control` both `cpuset cpu io memory hugetlb pids rdma`), not
by the harness: the scenario's steps, in order, on a Vagrantfile of the same shape (`kube` from `wei/k3s`, `app` with `i.volume "kube-credentials", kind: :secret`). **A container is enough; decision 7's VM entry is not needed.**

- `wei box catalog build k3s` (egress limited to `github.com:443` and `release-assets.githubusercontent.com:443`; about 3 minutes): `k3s: done`, image published.
- `wei up`: the container is unprivileged with `security.nesting: "true"` and no `security.privileged` (`incus config get` is empty), `uid_map` is `0 1000000 1001`, the config file is `root:root 600` with the
  gate, `native` and `tls-san`; the kubeconfig is in the volume (`tmpfs`, `server: https://<machine>.incus:6443`, no `127.0.0.1`) and the same file is in the `app` machine; the API answers the `app`
  machine with `401 Unauthorized` over TLS verified with the kubeconfig's CA (so the certificate names the machine).
- The node is `Ready` (`containerd://2.3.8-k3s1`), CoreDNS is `Ready`, a pod of the add-ons' busybox is `Running`, `kubectl exec hello -- echo from-inside` and `kubectl logs hello` work. After `wei halt` and `wei up` the
  cluster and the pod come back (`hello` is `Unknown` for a moment, then `Running`) and the kubeconfig is unchanged.
- **Bug found and fixed: the first boot's kubeconfig was refused** (`volume kube-credentials is not the credentials volume that the catalog made`) in exactly the scenario's Vagrantfile. The `app` machine
  names the volume, so `wei up` makes it from the Vagrantfile (source `vagrantfile`) before the service's machine uses it; `EnsureCredentials` correctly adopts it, but `PublishCredentials` demanded the
  *volume's* source to be the catalog's. It now accepts a secret volume that has a catalog member (what `EnsureCredentials` adds), still not a person's or a Vagrantfile's secret volume that no service uses.
  The fake e2e could not show it (no fake scenario names the volume for an entry that publishes); `volumes.TestPublishedFilesGoIntoACredentialsVolumeThatTheVagrantfileMade` fails without the fix. The first
  `up` of the day, with the installed package from before the fix, failed there; after the fix (`make deb` and `dpkg -i`) it passed.
- Observations, not bugs: CoreDNS and the metrics server sat in `CreateContainerError` (`failed to reserve container name ...`, `RST_STREAM`) for 1 to 3 minutes after the first start, then became Ready on their own
  (the `native` snapshotter copies the layers while the kubelet's request times out and retries); the first `wei halt`, done right after the pod tests, hit the 30 s stop timeout and was forced off ("The machine did
  not shut down cleanly"), while later stops took 15 to 19 s; `wei status` says `starting` for a minute after each start.
- Not run: the harness itself (`--target host` in that distribution), so the scenario's checks on the token not being in any log, the operations or the change log are unproven on a real Incus; a VM entry stays unneeded.

### Other decisions

- The default of `postgres` stays 17; the new versions are `wei/postgres-15` and `-19`.
- A catalog entry's `ready.exec` may be any program; RustFS and SeaweedFS use `bash -c` over `/dev/tcp` (no client library in the box, and nothing in the server's log from a probe other than its own health route).
- `status: preview` is RustFS only.

## As built: the web UI (2026-12-25)

`web/src/components/CatalogSection.tsx` (the section of the Boxes page and its build dialog), `web/src/lib/catalog.ts`, `web/src/api/catalog.ts`, the mock in
`web/mock/catalog.mjs`, tests `web/tests/catalog.test.tsx` and `web/e2e/catalog.spec.ts`. It is `wei box catalog list/show/build` and `GET /box-catalog/problems` on the page; nothing
was added to the API.

- One table of the entries (source, versions with the default, what the build may reach and the grants, which boxes are built here), a **Build...** dialog that holds the
  entry's facts (a `<details>`: license, project, grants, service) and the stages of the build, and a **Left out of the catalog** table (file, field, reason) that
  is there only when the list is not empty. A daemon without `/box-catalog/problems` (404) has no such table and no error.
- The catalog is asked for again on a `boxes` event and when a box operation ends (`api/state.ts`); there is no catalog event.
- **A `box_create` operation has two sources and the operation says which only by its `environment`.** A Windows build runs in a daemon-owned environment (`winbuild`;
  the mock's `win-install`); a catalog build has none. The Boxes page's notice and its "Show progress" button use `!!op.environment` for that; if the daemon ever gives
  a catalog build an environment, the notice will call it a Windows build. Nothing in `openapi.yaml` says this: a field on the operation (`source: windows | catalog`) would.
- Not built: the base-image check (`check_base=true`; the section's "out of date" is the recipe's alone), a launch straight from a row (the dialog's
  **Launch a machine** does it once the box is there), and any editing of a team entry (the directory is the administrator's, read at start).

### As built: k3s's kubeconfig options, and options after the first boot (2026-12-25)

`wei/k3s` has two options, `kubeconfig_mode` and `kubeconfig_group`, k3s's own `write-kubeconfig-mode` and `write-kubeconfig-group`
(https://docs.k3s.io/cli/server; the flags are in the pinned tag `v1.37.4+k3s1`, `pkg/cli/cmds/server.go`; `--write-kubeconfig-group` came with k3s PR 9233, merged 2024-05-31, which the docs page does not date).
They reach the first boot as two files of the credentials volume (`kubeconfig_mode`, `kubeconfig_group`, like `database` for PostgreSQL), and the first boot writes them as keys
of `config.yaml`. k3s applies them itself, in `writeKubeConfig`: at **every start**, after it writes `/etc/rancher/k3s/k3s.yaml`, it `chmod`s the file to the mode (default 0600; an unparsable mode is only logged
and the chmod skipped) and, when a group is given, changes the file's group; a failure to set the group is **logged, not returned**, so k3s runs on with a kubeconfig of the wrong group. That is why the first boot
checks the group itself.

**Proposed decisions** (the owner may overrule):
- **The mode** is `^0?[46][04][04]$`: the owner (root) reads, or reads and writes; the group and others read or nothing. Never write or execute for anybody else. The kubeconfig is the
  cluster-administrator credential. **Other-read is allowed** (0644, as k3s's docs show) because the machine is a development machine and its other accounts are the person's own; the default stays the closed `0600`
  and the docs say what 0644 means. A mode that makes the file group-readable with the group left at root is harmless and not refused (an option cannot see another option).
- **The group** is a plain name, `^[a-z_][a-z0-9_-]{0,31}$`, default `root` (that is what k3s's group of the file is when none is given; an empty default is not possible: an option must have a default that matches its pattern). It is
  **not created**: creating a group on the guest's behalf from a name of the Vagrantfile is a side effect nobody asked for, and a wrong name would silently make a group. The first boot runs `getent group` first, before anything is written or started, and fails with
  `service_options/kubeconfig_group: the machine has no group "x"; ...`. (Whether the SSH user `vagrant` and its own group exist yet when the first boot runs was not looked into, so `kubeconfig_group = "vagrant"` is unproven; the docs' example and the scenario use `adm`, which the Debian image has.)
- **Options are first-boot only; a change afterwards is refused.** Found: `service_options` are resolved when the machine is made and kept in the machine's record (`user.wei.service`, `Options`); the engine's `ensureServiceCredentials` used the **record's** options
  and ignored the spec's, so a later change was silently dropped; the credentials volume only gains keys it lacks (`EnsureCredentials` does not rewrite existing files without `Replace`), the entry's first boot runs once (the agent keeps `first-boot.done`), and `wei provision` / `up --provision` re-run the Vagrantfile's provisioners only, never the entry's
  `first_boot`. There is no path for re-applying an option at provision time. A generic one (a `reconfigure:` script run when the options changed, a new mark in the agent, the volume rewritten, and a restart of the server for k3s, since k3s applies the mode at start) is
  a feature of its own; the smallest honest thing was to **refuse**: `catalog.Entry.ChangedOption` compares the spec's resolved options with the record's (an option the record lacks counts as its default; the password is not compared, it keeps its documented behaviour),
  and `up` fails before the machine starts with `service_options/NAME: ... set up with "A" and the Vagrantfile now says "B" ... destroy the machine and make it again`. The fake does the same (also for a machine that is already running, as the real engine's check comes before its state switch). It applies to **every** service entry, which was a silent no-op before.
  Changing an option of a machine that exists is therefore: destroy and `up`. A real re-apply for k3s would be: rewrite the two keys of `config.yaml`, `chown`/`chmod` `k3s.yaml` directly (k3s only rewrites it at start, so no restart is needed for the file itself), and keep the keys in the volume; not built.
- Not built, on purpose: a way to correct a wrong group on a machine whose first boot failed without destroying it (the failed machine is destroyed and made again; its box is built, so that takes seconds).
