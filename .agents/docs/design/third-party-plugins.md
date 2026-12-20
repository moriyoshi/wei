# Third-party plugins: code the package does not ship, in a sandbox a person accepts (design, 2026-12-27)

Status: **a plan, nothing built; T0 (the spikes) was done on 2026-12-28** and its measurements are in "Measured in T0" below, with the rows they changed. The owner asked for it "right after Gossip G1, before G2" (review question 6, 2026-12-27: "third-party
plugins: very soon"; it moves on from "first-party plugins only, for now", [plugins.md](plugins.md) decision 5). What the owner decided is
marked *(owner)*; everything else is **proposed**, and "Open questions" lists what is worth asking, each with a recommendation. A fact about
the code that I read is stated plainly; a fact I did not check, or could only check by running something, is marked **(unverified)** and
collected in "What is not verified" (after T0 it holds only what T0 could not measure). **Measured** marks a fact that T0 read off a real Incus.

It builds on [plugins.md](plugins.md) (what a plugin is, the relay, the dispatcher, permissions, health: phases 0, 1 and 1b are built), the box
image of [gossip.md](gossip.md) ("As built: G0" and "G1": the image kinds, `imagecheck`, a plugin that is not `certs`), the callbacks of
[cert-manager-plugin.md](cert-manager-plugin.md), the held-until-a-person-allows pattern of [incus-config-allowlist.md](incus-config-allowlist.md),
and what [peers-isolation.md](peers-isolation.md) says about a compromised guest.

## What changes when the code is not ours

Today every part of a plugin is the package's: the **manifest** is a Go value that `Registry` validates when the daemon starts; the **program**
is the one static `wei-plugin` that the daemon embeds (`cmd/wei-plugin`, `internal/plugin/builtin`); the **image** is made in memory from that
program or from a recipe of the built-in catalogue. A person who turns `gossip` on trusts the package, which they already trust with their
machine. A third-party plugin breaks each of those three:

| Part | First-party | Third-party |
|---|---|---|
| Manifest | Go, compiled in, checked once at start | **Data from a stranger**, parsed and checked every time it is read: every `Validate` rule becomes a security boundary |
| Program | ours; pushed to the container at every start | **The publisher's**, inside the image; we can't read it, only box it in |
| Image | built from our recipe or our binaries | **A prebuilt rootfs the publisher made**; unpacking it is itself an attack surface |
| Names | reserved by us | must be kept from impersonating ours |
| Permissions | a list we wrote and are free to widen | **a request**, judged by a table of what a third party may ask for at all |
| Updates | arrive with a new daemon | arrive from the publisher, whenever |

What does **not** change is how little a plugin can reach. The existing mechanism already treats the plugin as untrusted text and bytes: it
has no network card, no profile, only the volume the daemon gives it, callers are named by the daemon, its health report is parsed strictly,
its callbacks are the manifest's and only what a person accepted. That is the reason a third-party plugin is a modest step and not a new
system: the sandbox is the one built, and this design hardens its edges and adds the part that is new, which is **who may put code in it and how
a person knows what they accepted**.

## Decisions in force

| # | Decision | By |
|---|---|---|
| 1 | Guests are untrusted; a plugin's container is handled as a guest: nothing it says is a path, command or address on the host. | owner (AGENTS.md) |
| 2 | Only a person approves: never a guest, a Vagrantfile, an MCP client or a token. A Vagrantfile may **propose**; the proposal is held until a person allows it. | owner, 2026-12-27 (allowlist, plugins) |
| 3 | A plugin comes with the list of permissions it requires, shown and accepted when it is turned on. | owner, 2026-12-26 |
| 4 | A plugin's data lives with the environment: deleted when the environment is removed (no keep question), kept when machines are destroyed, the last one included. | owner, 2026-12-27 |
| 5 | A new manifest (a new image, a new permission) is a new thing to accept. | owner, 2026-12-26 |
| 6 | Third-party plugins come **very soon**, right after Gossip G1. | owner, 2026-12-27 |
| 7 | No migration of old data; the first release ships everything; safer defaults where possible; refuse unsupported input naming the field; no WSL-specific code in the daemon. | owner |

## Threat model

Assets: the host (root on it, its files, Incus, its network), the daemon's authority (the REST API, tokens, a person's SSH keys and upstream
credentials, the CA's keys in `certs`), the other environments, the other machines of the environment, the other plugins, the person's
attention (what they believe they accepted).

| Who | Wants | Stopped by (the part of this design) |
|---|---|---|
| **A malicious publisher** (a bundle that looks useful) | code execution on the host; reading other machines' files and secrets; using the daemon's authority; a network way out; persistence after removal | The sandbox (a container with no card, no profile, non-root, `no_new_privs`, resource limits, one volume); a callback and permission table that has no power over the host; no program of the daemon's reaching into the container beyond the agent; removal that deletes the image and the data |
| **A hostile image tarball** (path tricks, links, bombs, a crafted `metadata.yaml` with templates) | a write on the host while the image is unpacked | The daemon reads the bundle with limits and **rewrites** the image tar (refusing what a rootfs has no business holding) before Incus sees it; Incus's own unpack (GNU `tar --restrict`, measured) is the residue: it refuses `..` and device nodes and writes nothing outside the container's folder, but keeps xattrs (file capabilities), owners, setuid bits, symlinks and hard links to Incus's own `metadata.yaml`, so the rewrite must drop or normalise those ("Measured in T0", 4) |
| **A tampered channel** (a swapped URL, a modified file) | the person installs something else than what they reviewed | A digest pin that is **required**, checked against the staged bytes that the daemon then uses (content-addressed store; no second read of the source) |
| **A good publisher whose next version is bad** (stolen key, sold project) | a quiet widening | Nothing updates by itself; an update is staged and the running plugin stays on what was accepted until a person accepts the diff (permissions, image, publisher key) |
| **A hostile Vagrantfile in a cloned repository** | a plugin installed on `up`; a URL fetched on `up`; a plugin named like `certs` | A Vagrantfile can only **propose** `{name, sha256, url?}`: nothing is fetched or run until a person allows; names are checked as below |
| **A compromised machine of the environment** (the guest) | using a plugin as a pivot to the other machines or to the daemon; poisoning it | The plugin has no way to a machine but the answer to a call; the daemon says who calls and the machine can't forge it ([plugins.md](plugins.md), "Reaching it"); a plugin never gets a call's `Wei-*` headers from a machine |
| **A prompt-injected AI agent** (MCP) | installing or accepting a plugin; steering one | Install, accept, update and remove are person-only routes; `serves-agents` is **refused for third parties** in the first phases (a plugin's answer would go into an AI agent's context) |
| **The plugin as an attacker of its neighbours** | other plugins, other environments, the machines | No card; no call to another plugin exists; a container and a volume of its own per environment; the only way to a machine is the answer to one of its calls; `machines.list` gives names and states, nothing more |
| **A look-alike name** (`cert5`, `certs-ca`, `gossip-git`) | a person or a program takes it for a first-party plugin | "Names" below |
| **Resource exhaustion** (memory, processes, disk, calls, log lines, health text) | take the host down, or make the daemon wait | Container limits; the dispatcher's limits and timeouts; strict parsers with clipping; **no wait that holds the service lock** (a lesson of G0, journal) |
| **The plugin's own text in our screens** (title, description, publisher, health, logs) | HTML or terminal escapes, bidirectional or confusable text, fake "built in" labels | Plain text only, cleaned (the plugin's `CleanText` rules), length-capped, shown inside a frame that says who wrote it |

**What this design does not defend against, said plainly.** (a) A container shares the host's kernel: a kernel or runtime bug is an escape
from the container to the host, as it is for every machine that is a container (open question 5 asks about a VM). (b) What the plugin is given,
it can misuse: a Git pack a machine pushes to it is the plugin's; a plugin that serves a secret to machines can leak it between them. The
person decides which machines may reach it (below) and the plugin can't send anything out of the environment, because it has no network. (c) A
person who accepts a list of permissions and does not read it.

## What a third-party plugin is

**A package** (a file, `.weiplugin`): a tar with a manifest as data and a prebuilt container image for each architecture it supports.

```
pgbackup-1.2.0.weiplugin            (a tar, optionally gzip; at most 1 GiB, at most 20 000 entries; limits in config)
  plugin.yaml                       the manifest, strict YAML or JSON: an unknown field is refused naming it
  images/amd64.tar.gz               a unified Incus container image (metadata.yaml + rootfs/), one per architecture
  images/arm64.tar.gz
  README (optional, text only; never rendered as HTML)
```

```yaml
schema: 1
name: pgbackup                      # a suggestion: the person's local name wins ("Names")
version: 1.2.0                      # semantic version; an update must be higher
publisher: {name: "Acme Ltd", url: "https://acme.example"}    # a claim, shown as one
title: PostgreSQL backups
description: Takes a dump of the databases of the environment and keeps the last ten.
images:   {amd64: {file: images/amd64.tar.gz, sha256: "..."}}
command:  [/opt/pgbackup/bin/pgbackup, --serve]               # an absolute path inside the image
port:     8080                                                # the plugin's HTTP API, on its loopback
resources: {memory_mib: 256, cpus: 1, processes: 128}
volumes:  [{name: data, path: /var/lib/pgbackup, quota_bytes: 536870912}]
endpoints: [...]                    # as plugins.md, "The manifest"; callers: machine, person, daemon
callbacks: [machines.list]
permissions: [...]                  # must equal what the rest uses, as for a first-party manifest
health:   health
```

It is the existing `Manifest` (`internal/plugin/manifest/manifest.go`) read from data, **minus** what a third party may not say (`image.kind`,
`needs`, `egress`, `needs_programs`, an endpoint's `zone_name` and `port_setting`, a `loopback` listener, a `serves-agents` caller, a callback
not on the third-party table: each is refused naming its field) **plus** `schema`, `version`, `publisher` and `images`. A package with no image
for this computer's architecture is refused naming `/images`. One normalising function and one validator serve both kinds: the
third-party rules are a second table on top of `Validate`, so a first-party manifest is still checked by the same rules it always was.

**Why a prebuilt image, not a box recipe.** The catalogue's `box` kind runs a recipe on the host (a build machine with network to a package
archive). That is code of the publisher's running during the build, with a network, before a person has accepted anything. A package carries
the finished rootfs instead, so **nothing of the publisher's runs until the container is started, in the sandbox, after the person has
accepted**. A recipe-based plugin stays possible for an administrator's own catalogue (a later kind, "Phases").

**Why not an OCI image.** OCI images are a distribution format with mutable tags, an app entry point and no init, which the daemon's
supervision (an agent job beside an init, the loopback up) does not fit, and Incus's OCI support is held back by the allowlist for good reasons
(`oci.*` is `management`). A registry is a **source** later (an OCI artifact that holds the package, pinned by digest); it is not the format.

**Identity.** Three things, in this order of strength:

1. **The package digest** (SHA-256 of the file): the hard identity. A pin means this.
2. **The manifest hash** (the normalised manifest and the digest of the image for this architecture; the `hash` of `PluginManifest` today): what a
   person accepts. It covers the permission list, so a package that asks for more is another hash.
3. **The publisher**: a **claim** (`publisher.name`) until a signature says otherwise; then a key fingerprint ("Signatures"). The UI never
   shows a claim as a fact.

**The shim and the init (ours, in the publisher's rootfs).** The publisher's image has no init that we trust to bring the loopback up or to
leave the program alone. When the daemon imports the image it **adds two files of its own**: `/sbin/init` (our init: mounts a tmpfs on `/run`,
raises `lo`, reaps orphans; the spike's finding in plugins.md) and `/usr/lib/wei-plugin/shim` (both are `cmd/wei-plugin`, the daemon's own
static program, in two new modes). The agent is installed by the engine as for every instance. The plugin runs as an **agent job**
`[/usr/lib/wei-plugin/shim, run, --, <command>...]`. The shim, as root, makes the data directory the plugin's, sets resource limits, then
**drops to a fixed unprivileged uid** (numeric; the shim needs no `passwd` entry, but the callback relay does: "Measured in T0", 7), clears the supplementary groups, empties the capability bounding set,
sets `no_new_privs` (so a setuid file in the rootfs gives nothing), closes every descriptor but 0 to 2, and `exec`s. It checks that it can't get
back. (`cmd/wei-plugin/drop_linux.go` does the drop for the first-party box plugins already; the new part is `run`, the limits and `no_new_privs`.)
The publisher's program therefore never runs as root and can't touch the agent's files, **provided the rewrite also makes the agent's and
the shim's folders root's** ("Measured in T0", 4: without that, a tar that gives `/usr/local/lib/wei` to the plugin's uid lets the plugin replace the
agent, and the daemon's next check of the installed agent runs the plugin's code as the container's root). **Measured (T0):** replacing `/sbin/init`
works on a musl image whose `/sbin/init` is a link to busybox (Alpine), on a merged-`/usr` Debian image where `/sbin` is a link to `usr/sbin` and
`/sbin/init` a link to systemd (the rewrite follows in-tree links to the real directory and replaces the link entry), and on an image with no `/etc` at
all; the image's own init never runs, so there is nothing to fight. Not tried: an image where `/sbin/init` is a directory with entries (the rewrite must
delete the subtree), and any image that wants its init for something other than starting (an agent job beside our init is all a plugin gets).
`wei plugin pack` (below) checks the rest on the publisher's side so that a package that can't work is not made.

**The image import.** At **enable** (not at install), the daemon streams the package's image through a filter and writes a **new** tar for
Incus: it refuses absolute paths, `..`, links whose target leaves the tree, a second entry for one path, more than the entry and size limits
(the limits of `box.Limits`: 5 000 000 entries, 64 GiB, which a plugin sets much lower), drops device nodes, **drops `templates/`**, writes its own
`metadata.yaml` (architecture, a date, properties of the daemon's making: `provision.plugin_package=<digest>`, never copied from the file), and
adds the two files above (and the root-owned folders, an account line and the other rewrites listed in "Measured in T0", 4).
`internal/box.SanitizeImage` is the first half, **streaming, and is not enough as it is** (measured: it keeps the image's own `metadata.yaml` and
`templates/`, a hard link to `metadata.yaml`, a second entry for one path, xattrs, setuid bits, owners and a symlink at `/var/lib/wei-agent`; it does
refuse `..`, absolute names, device nodes, entries written behind a symlink the image made, and the limits). So: **a sibling function**, a second pass
over the staged file (the store is on disk, so two passes are free), not a change to `SanitizeImage`, whose box users want a box kept as it is. The Incus image fingerprint of the result is kept in the plugin's record (trust on first import, as G0 does for boxes) and checked by
`imagecheck` (`marked`, `container`, `architecture`, `no-profile`, `no-network`, `no-raw-lxc`, `loopback`: the existing requirements; `account`,
`init` and `programs` are the shim's and the daemon's own now, not the image's). A failure is `image_invalid` naming the requirement, as G0 has it.

## Names

A first-party name is a promise: `/run/wei-agent-certs/certs.sock` in a machine is the certificate manager, `gossip.<zone>` is Gossip's
Git. A third-party plugin must not be mistakable for one, by a person or by a program.

- **A local name is the person's**, taken from the package's suggestion unless they say `--as NAME`. It is what the API, the CLI, the volume
  (`wei-plugin-<name>`), the relay and the socket in a machine use, so it follows the rules those have: `CheckPluginName` (lower-case letters,
  digits and hyphens, a letter first, at most 24; `internal/agent/api.CheckRelayName` for the relay).
- **Refused, naming `/name`** (`plugin_name_reserved`): a first-party name (`api.FirstPartyPluginNames`: `certs`, `gossip`); a **reserved**
  name (a list kept beside it for what we may ship, and for words that look official: `registry`, `egress`, `introspect`, `tailnet`, `wei`,
  `weid`, `daemon`, `plugin`, `system`, `admin`, `mcp`, `callback`, the agent's `ReservedRelayNames`, and every name of `FirstPartyPluginNames`
  in the lists of any later phase); any name that **begins with a first-party or reserved name and a hyphen** (`gossip-git` would be the
  relay name of Gossip's own stream endpoint, which would collide in a machine: found by reading `RelaysOf`, which names a stream's relay
  `<plugin>-<endpoint>`); and a name whose **skeleton** equals one of theirs (lower-case, hyphens removed, `i`, `l` and `1` taken as one letter, `0`->`o`,
  `rn`->`m`, `vv`->`w`: `cer-ts` and `goss1p` are caught, `cert5` is not). The skeleton is a speed bump against a hurried eye, and does not
  claim more. The unit test builds the list from `api.FirstPartyPluginNames` and the registry, so a name added later is protected without
  anyone remembering.
- **A machine** can't be given a third-party plugin's local name either, **while it is installed**, for the reason `FirstPartyPluginNames`
  exists (a plugin with a `zone_name` endpoint owns `<plugin>.<zone>`; third parties have none in the first phases, so this is only
  future-proofing and is cheap).
- **A name added to the first-party list later** (a new plugin that ships) is refused when the daemon starts if an installed third-party
  plugin has it, **before** it can do any harm: the installed one keeps running as it is, marked `name_conflict`, and the first-party plugin
  can't be turned on in an environment where the name is taken; the person renames by removing and installing again (there is no migration, and no
  release has happened). The reserved list is meant to make this rare.
- **How it is shown.** Every surface says where a plugin comes from, **in the name's own place**, not in a tooltip:

  | Surface | First-party | Third-party |
  |---|---|---|
  | CLI `wei plugin` | `certs   built in` | `pgbackup   third-party: Acme Ltd (claimed)  sha256:3f9a1c20` |
  | Web UI card | a "Built in" badge | a "Third-party" badge in the warning colour, the publisher with "(claimed)" or the key's fingerprint, the first 8 hexadecimal digits of the digest |
  | API (`Plugin`) | `source: {kind: builtin}` | `source: {kind: package, digest, version, publisher, signed_by}` |
  | Change log, tray cards | the plugin's name | the name with the same badge text |

  The badge is not decoration: a test walks every place that lists plugins (list, status, the Plugins tab, the volumes list, the change log,
  the proposals tray, the MCP's plugin listing if one exists) and fails if a third-party plugin could be shown without it. The publisher's
  text is cleaned (no control, format or bidirectional-override character), capped at 60 characters, and never turned into a link.

## Permissions: what a third party may ask for

The permission ids stay `kind:name` (`internal/plugin/manifest/permission.go`), derived from the manifest and required to equal the list. What is new is
a table that says, for each kind and each callback, whether a third party may use it. **Default deny**: a kind or callback that is not on the
table is refused at install, naming `/permissions/N` (`permission_refused`) or `/callbacks/N`, as the allowlist of Incus options holds back what it
has not judged.

| Permission | Third-party | Why | Bounds when allowed |
|---|---|---|---|
| `volume:<name>` | **allowed** | It is the plugin's own data, in a volume of the environment that no machine has. | at most 2 volumes; the quota is the manifest's and at most the daemon's `plugins.third_party.max_volume_mib` (1 GiB by default); the path is not under a system directory (the existing rule) |
| `serves-machines:<endpoint>`, **socket** listener | **allowed** | It is a Unix socket of the machine's own user, made by the agent from the daemon's word. The program in the machine opens it; the plugin only answers. | at most 8 endpoints; the dispatcher's existing limits, and **the machines the person chose** ("Which machines") |
| `serves-machines:<endpoint>`, **loopback** listener | not yet (phase T4) | Any user of the machine, and any process that squats the port first, can reach a loopback port; it needs the permission words to say so and a port that the agent checks is free. | |
| `callback:machines.list` | **allowed**, marked "elevated" | It tells the plugin the names and running state of the environment's machines. That is information about the environment (names are often project names), not power. | already limited to the plugin's own environment; rate-limited |
| `callback:certs.issue-service` | **not in T1-T3** | It gets a certificate, signed by the environment's authority, for `<plugin>.<zone>`: machines that trust the zone then trust that name. Safe only once names can't impersonate and the person sees the name that is about to be vouched for. | T4, with `certs` required and the name shown in the review |
| `serves-agents:<endpoint>` | **not yet** (T4) | A plugin's answer would go into an AI agent's context: a prompt-injection channel from a stranger's code to a tool user. | T4: tool names namespaced `plugin.<name>.<tool>`, answers marked as untrusted text, a per-tool size cap |
| `egress:<rule>` | **not yet** (T4) | The plugin has no network card. A way out is a new power, the one that makes exfiltration possible. | T4: see "Egress, later" |
| `feature:<need>` (`egress-inspection`) | **never** | It makes a daemon feature depend on the plugin, and for inspection the plugin holds the CA that signs what every inspected connection shows. That is the `certs` role, and it stays ours. | refused naming `/needs` |
| any callback the daemon adds later (`ask.person`, `sign.sshsig`, ...) | **refused until judged** | Each is a separate decision, with its own row here. `sign.sshsig` acts with a person's authority and is never offered to a third party (rule 9 of plugins.md). | |

Every permission is shown **in words by the daemon**, never in the publisher's words: `PermissionViews` makes the sentence from the structured
field. A third party's endpoint name and path are inserted as cleaned, quoted text. The class (`standard` or `elevated`) is shown beside it.

## Install sources, integrity and authenticity

**Sources, in the order they are built.**

| Source | Phase | What the daemon does | What it refuses |
|---|---|---|---|
| **A file the person has**: `wei plugin install ./x.weiplugin`, the web UI's file picker | T1 | The client streams it to `POST /plugin-packages`; the daemon hashes while it writes to a staging file, then moves it into a content-addressed store (`<state>/plugin-packages/<sha256>`). Nothing is run, and Incus is not asked anything. | a file over the size limit; a digest that is not the one given with `--sha256`; a tar that is not a package (named field) |
| **A URL, fetched by the client**: `wei plugin install https://... --sha256 HEX` | T3 | The `wei` command fetches on the person's computer and uploads as above. No new daemon behaviour. | `http`; no `--sha256`; redirects to another host unless `--follow` |
| **A URL, fetched by the daemon** (web UI, a Vagrantfile proposal the person allowed) | T3 | Only when `plugins.third_party.url_allow` has a pattern the URL matches (empty by default). `https` only, certificate verified, at most 3 redirects and only within the allowed patterns, the size limit, a 60 s limit, and **the connection address is checked** (no loopback, link-local or private address unless the same config says so: the daemon fetches from the host's network, so an address from a project file would otherwise be a way to probe it). The digest must match before anything is stored. | a URL not allowed; an address in a forbidden range; a digest that does not match (the bytes are deleted) |
| **An OCI registry** (a package stored as an OCI artifact, pinned by digest) | T5 | After the registry plugin ([registry-plugin.md](registry-plugin.md)) exists; a source, not a format. | tags without a digest |
| **An administrator's catalogue entry** (`plugin_image` in `/etc/wei/catalogs/`, built on the host) | later | The administrator vouches (the directory is as trusted as `/etc/wei/`); today such an entry is **left out** of the catalogue and stays so until this phase. | |

**The digest pin is required, always.** A package is never installed "latest", never by a name, never without the SHA-256 the person gave or
the one the UI shows them to confirm. The CLI in a terminal shows the digest and asks; `-y` for a package **requires `--sha256`** (so an
unattended install says what it expects, and a swapped file fails). The API takes `sha256` on upload and refuses an upload whose bytes do not
hash to it, naming `/sha256`.

**Signatures (T3, optional, keys by a person).** A package may carry `plugin.sig`, an Ed25519 signature (the SSH signature format, which `x/crypto/ssh`
verifies and the ssh-agent code already handles; **(unverified)**: that it fits the offline use) over the SHA-256 of the file with the namespace
`wei-plugin`. Whose keys: **nobody's by default and nobody's built in**. A person adds a publisher's public key to the daemon's **trust list**
(`wei plugin trust add --name acme KEYFILE`, a person-only route, in the change log), after which:

- a package signed by a listed key shows "signed by acme (SHA256:...)" and is a candidate for **update continuity** (below);
- a package signed by a key that is not listed shows the fingerprint as "unknown key" and is no better than unsigned;
- `plugins.third_party.require_signature: true` refuses every package that is not signed by a listed key (`signature_required`, `signature_unknown`);
- **no trust on first use for a key**: a key is added by a person who has the key from somewhere other than the package.

A signature proves that the publisher's key signed these bytes. It does not prove the code is safe, and the permission list is the gate
either way. Without signatures the pin is still the guard against a swapped file; with them an **update** can be told from a stranger's.

**Refused, for any source.** An archive bomb (entry, size and depth limits); a nested archive that is not an image; two entries with one
path; a path that is absolute or has `..`; a symlink, hard link or special file in the package's own layer (only `plugin.yaml`, `images/*`,
`plugin.sig` and the README are allowed there); an image whose digest is not the manifest's `images.<arch>.sha256`; a manifest field that is
unknown or on the list of what a third party may not say; a version that is not semantic; text that is not clean.

**Re-checked at use.** The store is content-addressed and **the digest is verified again when the image is imported and when a daemon adopts
a running plugin**: a file in the store that no longer hashes to its name is refused (`package_corrupt`) and the plugin is not started. A
modified store file on disk is the host's compromise, but verification costs a hash and closes the window between "reviewed" and "run".

## Reviewing and accepting

**The review is the product's central screen.** The same screen for the CLI (text), the web UI (a dialog) and the API (the fields), and the
accept call returns the **hash of what was shown**, so a change between "shown" and "accepted" is refused as today (`accept`).

1. **Where it comes from**: the file's name (never its path), the digest, the size, the version, the publisher claim or key, the source kind.
2. **What it is**: title and description, inside a frame "written by the publisher".
3. **What it may do**: each permission in words, the class, **new ones first** on an update (a table: added, removed, changed), the machines
   it will serve (below), its limits (memory, CPUs, processes, volume size), and the fixed sentence "It runs in a container with no network card.
   It can't reach other plugins, other environments or the host."
4. **What it is not allowed to do** (the third-party table, in one line), so a person is not left to guess that `serves-agents` was dropped.
5. A **confirmation**: the CLI asks for `y` for standard and requires typing the plugin's local name when there is an elevated permission; the
   web UI's button says **Accept and turn on** and, for an elevated one, stays off until a box that names the plugin is ticked.

**Which machines.** The accepted record has `machines`: `all` or a list of names (patterns as the volumes' members have them). The daemon
makes a plugin's socket only in those machines, and the dispatcher refuses (`endpoint_refused`, naming the scope) a call from another. The
review asks for it. `-y` in the CLI requires `--machines`; the web UI offers "all machines of the environment" as one click but does not
preselect it for a third-party plugin that serves machines. A machine added later is not in a list that names machines, and is in `all`.

**Updates and pinning.**

- **Nothing updates by itself.** There is no check for new versions and no network call from the daemon to ask. A person gives a new file (or a
  digest and a URL as above): `wei plugin update NAME FILE`, **Update...** in the card.
- The new package is **staged beside the accepted one**; the running plugin **keeps running the accepted package** (container, image, manifest).
  The record says `update: {digest, version, hash, added, removed}` and the plugin is `needs_review` with the reason, as for a first-party manifest
  that changed (`unaccepted_permissions`; the machinery is that of phase 1b).
- **The diff is shown, widening first.** A new permission, a larger quota, a bigger limit, a new endpoint callable by machines, a new
  callback, a changed publisher claim, a **changed signing key** (or an unsigned update of a signed install) are each a line; "no change in what
  it may do" is a line too. **Every update needs a person**; one that widens nothing is one confirmation, one that widens something shows the
  added lines in the warning colour and, if an elevated permission is among them, asks for the name again.
- **Downgrades are refused** (`version_lower`) unless `--allow-downgrade`, which the diff screen says; the same digest again is a no-op.
- **Rollback**: the daemon keeps the previous accepted package in the store (one) and `wei plugin rollback NAME` returns to it **without
  new acceptance of permissions**, since it was accepted. The data volume is the same one; whether an old version reads the data a new one wrote is the
  publisher's concern, which the review says in one line ("the plugin's data is not rolled back").
- **Pins**: the record holds the digest, the manifest hash, the image fingerprint and the signing key; a daemon restart that finds a
  container made from something else (the hash in `user.wei.plugin-hash` is the instance's pin, already) rebuilds it from the accepted package
  and does **not** switch to a staged one.

## The sandbox

A third-party plugin's container is made by the same function as a first-party one (`makePluginInstance`, `internal/engine/incusengine/plugin.go`),
with these settings, each a deliberate refusal to rely on the publisher's image. What the engine does today is stated as built; the additions
are proposed.

| Setting | Value | State |
|---|---|---|
| Profiles | none (`Profiles: []`) | built |
| Network | **no card**; the daemon checks the expanded devices after creation and removes the container if one exists; `imagecheck.CheckInstance` refuses a profile, a device, a `raw.lxc` line or a privileged flag | built |
| Privilege | an unprivileged container (no `security.privileged`, no `security.nesting`, no `raw.*`); the image can't set instance config because the daemon writes `metadata.yaml` | **measured** (T0): `uid_map` is `0 131073 8192`, `security.privileged` unset; Incus copies the image's `metadata.yaml` properties into the instance as `image.*` (harmless) |
| User namespace | `security.idmap.isolated=true` **and `security.idmap.size=8192`**, the plugin's uid below 8192 (PROPOSED: uid and gid **1000**, not 61000) | **measured** (T0), and **changed**: it works with a volume (Incus re-owns the volume's files when the id map base differs: 2.5 s for 30 000 files, 0.16 s when unchanged); but the default size 65536 leaves room for **3** such plugins on the test host's 262 144 ids (the first 65 536 are kept for shared maps), and 8192 gives **24**; a uid beyond the size fails at `shim` (`lchown: invalid argument`) and an image with a file owned beyond it fails the unpack (see 4) |
| Process | the shim: a fixed unprivileged uid, no groups, empty bounding set, `no_new_privs`, `RLIMIT_NOFILE` 1024, `RLIMIT_NPROC` from the manifest, `RLIMIT_CORE` 0 | **measured** (T0): `NoNewPrivs 1`, `CapBnd/CapEff 0`, no groups, descriptors above 2 closed, `setuid(0)` refused; a setuid-root file run by the plugin keeps euid 1000 with `no_new_privs` and becomes euid **0** without it (and then writes the agent's folder), so `no_new_privs` is the control that matters |
| Memory, CPU | `limits.memory` from the manifest, **capped by** the daemon's `plugins.third_party.max_memory_mib` (1024); default 256 MiB. **CPU by `limits.cpu.allowance=<n*100>ms/100ms`** (PROPOSED instead of `limits.cpu`), capped by `max_cpus` (2) | **measured** (T0): `memory.max` is set, `memory.swap.max` is 0, a plugin that allocates is OOM-killed alone (job `failed`, signal `killed`, `oom_kill 1`; the agent and the other job live). **Changed:** `limits.cpu=1` left `cpu.max` at `max 100000` on the podman target (the cgroup has no `cpuset`, as `capabilities` says), while `limits.cpu.allowance=100ms/100ms` gave `100000 100000`; `50%` gave no quota. So the quota key is the one that works everywhere |
| Processes | `limits.processes` = the manifest's `processes` (at most 512) **plus 64**, and the shim's `RLIMIT_NPROC` = the manifest's | **measured** (T0), on the WSL kernel: `pids.max` is set and enforced (5 children forked, then `EAGAIN`, `pids.events max` rose); `RLIMIT_NPROC` 20 also stopped a fork loop at 6. **Threads count**: an idle container holds about **35** tasks (init, agent, a job's runner, the plugin's Go runtime), hence the plus 64 |
| Root disk | a `size` on the root device, 512 MiB by default | **measured, not enforced on a `dir` pool** (T0): Incus accepted `size: 512MiB`, and a plugin wrote 3 GiB into `/tmp` without an error. **Changed**, PROPOSED: see "Measured in T0", 5 |
| The data | one disk device per volume, source the environment's `wei-plugin-<name>` volume, quota asked of Incus (the volumes service) | built; **measured, not enforced on a `dir` pool** (T0): a volume made with `size=64MiB` took 3 GiB; Incus accepts the key and enforces nothing there (the volumes design already says "a `dir` pool cannot refuse"); the same PROPOSED change applies |
| Devices | **none** besides root and its volumes: no GPU, USB, `/dev/kvm`, sockets, host paths | built; **measured** (T0): the instance's expanded devices are `root` and `data` only; no profile; the only interface is `lo` |
| Lifetime | runs while a machine of the environment runs (20 s grace); a failure puts it in `error` after the breaker; a person starts it again | built |

**Isolation level.** The first-party plugins already have the strongest level that exists: `alone`, and stronger than that, *no card at all*,
so nothing of [peers-isolation.md](peers-isolation.md) applies to them (they are not on any bridge). That stays the only level for a
third-party plugin in T1-T3, and is **not a setting**. Egress is **default-deny**, and is a permission with its own approval (below).

**What it can see.**

| Of | What the plugin sees |
|---|---|
| **The daemon's API** | Nothing. It has no card, no token and no path to the Unix socket. Its only door is the callback relay (`/run/wei-agent-callback/callback.sock` in its container), and the daemon answers there **only** the callbacks the manifest listed **and** the person accepted: anything else is `403 endpoint_refused`, counted, and logged (rate-limited) |
| **Other machines of the environment** | Their names and whether they run, only with `callback:machines.list`. It sees the names of **the machines that call it** (`Wei-Machine`, set by the daemon). It cannot exec in them, read their files, reach their network, or know their addresses |
| **Other plugins** | Nothing: no card, no call exists from a plugin to a plugin |
| **Other environments** | Nothing. Its container and its volume are the environment's |
| **The host** | Its own root file system and its volumes. No host path, no Incus socket |
| **A secret** | None is given to it. A plugin that needs a credential has no way to get one in T1 (settings are T2; secrets would be a volume of kind `secret`, a decision of their own) |

**What goes out of it.** Answers to the callers the manifest names. The daemon forwards status, body and a short **allow-list of response
headers** (`Content-Type`, `Content-Disposition` cleaned, `Cache-Control`, `Expires`, `Pragma`, `ETag`, `Last-Modified`, `Retry-After`; `Content-Length` is the
daemon's, and a `Content-Encoding` is refused). **Built 2026-12-28** (`dispatch.go`; finding fixed): until then the dispatcher dropped hop-by-hop
headers only and passed the rest, which is fine for a plugin of ours and not for one that could set `Set-Cookie`, `Content-Security-Policy`,
`Location` or a `Wei-Refused` of its own in an answer the web UI or a script will read. The request side drops `Authorization`, `Cookie`, `Cookie2` and
`Accept-Encoding` too ([plugins.md](plugins.md), "Security"). A third-party answer is always served to a browser as
`Content-Type: application/octet-stream` or `application/json` with `X-Content-Type-Options: nosniff` and a `Content-Security-Policy: sandbox`,
and the web UI shows plugin text as text. The plugin can't make a page in the web UI in these phases (no plugin-supplied HTML, ever, without a
design of its own).

**Egress, later (T4).** The container has no card; a way out means a card on a private bridge that the daemon makes (a subject of egress under
`api.DaemonOwned("plugin")`, the transparent way of [egress.md](egress.md)), with a default of **deny everything** and **its own approval**: the manifest
may list `egress:<host:port>` as a *request* with no wildcard, the person sees the destinations in the review and **each one is still a question
the person answers** (scope: the environment, as machines' rules are), shown with the plugin's badge. Inspection of its traffic is the person's
choice, as for a machine. Credentials a plugin would need to send are added by the daemon on the way out (egress's header rules) and never held
by it. This is the same design Gossip's G4 needs for its upstream; the two share it.

## Health and failure

- **Health** is the phase 1b mechanism unchanged (a `GET` the daemon makes, strict parser, 16 KiB, 32 checks, cleaned text, history of 50 in
  memory, the change log keeps the overall transitions). It was written for an untrusted reporter, so nothing in it changes; the
  fuzz test already covers a third party's worst answer.
- **What a third party adds**: a **required** health endpoint (a package without one is refused naming `/health`); the check names `image` and
  `probe` stay reserved to the daemon (a plugin that reports its own `image` makes the probe fail, as G0 has it).
- **The plugin's word is not the daemon's decision.** `failing` stays "for looking at": it does not restart or stop a plugin or open a gate.
  What the daemon does on its own: restart on exit with the back-off and the breaker of phase 1 (`plugins.restart.*`); kill and restart on **no
  answer to a probe for 6 probes in a row** (a hung plugin, which a hostile or buggy one can be) and count it as a fast failure; the memory
  limit kills a plugin that grows (the kernel's OOM killer inside its cgroup), which is a crash for the breaker; a daemon that restarts adopts
  what it finds, **only if the instance's hash and the stored package's digest agree**.
- **Calls to a plugin that is down** are `503 plugin_down` at once (as built); every wait the daemon makes for a plugin is bounded and happens
  **outside** the service's lock (the G0 lesson: a wait under the lock froze turning other plugins off).
- **A plugin that floods** is limited per endpoint (the manifest's limits, which are capped for third parties at the dispatcher's maximums), and
  **per plugin**: a callback rate limit (60 a minute by default), a cap on log lines, a cap on health changes per minute (the history is a ring).
  A plugin that goes over a limit repeatedly is turned `error` with the reason "over its limits" **(proposed; the breaker's existing counter is
  reused)**.
- **Its output** (what it prints to standard output and error) is kept as a ring of the last 200 lines, each cut and cleaned, shown as
  `wei plugin logs NAME` and in the card. It is untrusted text and is never interpreted.
- **Failing safe for features**: because `feature:` is never offered, no daemon feature depends on a third-party plugin, so one that is down breaks
  nothing but itself and its callers.

## Removal and data

Two verbs, so that taking away the code and taking away the data are not confused (the owner's rule: data lives with the environment):

| Verb | Container | Package in the store | Imported image | Data volumes |
|---|---|---|---|---|
| `disable` (existing) | removed | kept | kept | **kept** (`--delete-data` removes) |
| `uninstall NAME` | refused while any environment has it **enabled**, naming them | removed once no environment uses it (and not the previous one kept for rollback) | removed | **kept** unless `--delete-data`, which lists every environment's volume and its size and asks |
| remove the environment | removed | kept | kept (host's) | **deleted** (the owner's rule; no question) |
| `destroy` of machines, the last included | kept | kept | kept | **kept** |

A volume of a plugin that is not installed any more is listed in the Volumes tab as "plugin data (the plugin is not installed)" and can be deleted
there by a person, with the question the Volumes tab already asks for a disabled plugin's volume. A plugin's volumes are never given to a
machine, never reused by a plugin of the same name that has another digest unless the person says so in the install (the review says "this name
has data from a package with another digest"), because an old name's data read by a new, unrelated package is the cheapest way to steal it.

## The Vagrantfile may propose

`config.wei.plugins` accepts, besides a name (as today: a plugin the daemon has), an object:

```ruby
config.wei.plugins = [
  "certs",
  { name: "pgbackup", sha256: "3f9a1c20...64 hex...", url: "https://acme.example/pgbackup-1.2.0.weiplugin" },
]
```

- `sha256` is **required** (a lockfile in the project's own words). `url` is optional text, **never fetched when the spec is accepted or on `up`**.
  No path, no `file:`, no `source` that is a path (a path from a project file is a path from an untrusted place; guests and projects name nothing on
  the host). No permissions, no settings, no machines: a field that is not `name`, `sha256`, `url` is refused naming
  `/plugins/N/<field>` (`config.wei.plugins`'s loader and `putEnvironment`).
- The daemon derives a **proposal** as it does for a first-party name (`proposals.go`): `pending` while the plugin is off and undecided; it
  shows the plugin's name, the digest and the URL **as claims of the project**. What the person can do:
  - **Install it from a file** they have (or one the daemon may fetch, T3); the staged digest must equal the proposal's: a different file is
    refused (`digest_mismatch`) with both digests shown, because a project that pins `sha256` means that file.
  - **Review and accept** as above.
  - **Decline** (existing; kept while the Vagrantfile lists it).
- **A name the project proposes is checked against the rules above** when the spec is accepted, and refused naming `/plugins/N/name` for a
  reserved one: a hostile Vagrantfile can't even propose `certs-cache` to look official.
- A Vagrantfile that proposes a name that is **already installed with another digest** shows a card "the project wants another build of
  `pgbackup`" and never switches. One that proposes the installed digest is a satisfied proposal ("on" or "ready to turn on").
- **Never enables, never installs, never fetches** (the owner's rule). The tray card says "a Vagrantfile asks for a plugin that is not from this
  program", with the badge.

## Surfaces

**API (OpenAPI first, then `npm run gen`).** All of these are person-only (web session or Unix socket), and refuse a plain-`http` address of another
computer (`insecure_origin`), as the other decision routes do; MCP tokens and guests get `403`.

| Call | What |
|---|---|
| `POST /plugin-packages` (`?sha256=`) | Upload and stage a package; the body is streamed. Answers a `PluginPackage`: digest, size, version, publisher (claim), signed-by, the manifest as the review needs it, the permissions with classes, the problems if it is refused. Idempotent for the same bytes |
| `GET /plugin-packages`, `GET /plugin-packages/{digest}` | The store: which packages, in which environments they are enabled, when staged |
| `DELETE /plugin-packages/{digest}` | Uninstall (`409 plugin_in_use` naming the environments), with `?delete_data=` |
| `PUT /environments/{env}/plugins/{name}` | Extended: `{enabled, accept, package: DIGEST, as: NAME, machines: [...]}`; `package` is required for a name that is not first-party and is refused for one that is |
| `POST /environments/{env}/plugins/{name}/:update` | `{package, accept}` stages-and-accepts an update; `GET` shows `update` |
| `POST /environments/{env}/plugins/{name}/:rollback` | to the previous package |
| `GET /plugin-trust`, `PUT`, `DELETE /plugin-trust/{id}` | The publishers' keys (T3) |
| `GET /config/plugins` | What the daemon's policy allows (mode, sources, caps), so the UI can say why a button is missing |

New error codes, each naming the field where there is one: `third_party_disabled`, `source_refused`, `digest_mismatch`, `bundle_invalid`,
`plugin_name_reserved`, `permission_refused`, `signature_required`, `signature_unknown`, `version_lower`, `package_corrupt`, `plugin_in_use`,
`name_conflict`.

**CLI (kong).** `wei plugin install FILE|URL [--sha256 HEX] [--as NAME] [-y]` (stages and shows the review; with `--env E --enable` also turns it
on), `wei plugin packages`, `wei plugin inspect FILE` (**offline, no daemon**: parse, validate and print the review of a file, so a person or a
CI job can look before uploading), `wei plugin update NAME FILE|URL`, `rollback NAME`, `uninstall NAME [--delete-data]`, `trust add|ls|rm`, `logs NAME`,
and for publishers `wei plugin pack DIR [-o FILE]` (builds the package from a directory and a rootfs, runs the checks above and the shim
check) and `wei plugin lint FILE`. `wei plugin` lists the source in a column. Every `enable` of a third-party plugin shows the review.

**Web UI.** The Plugins tab: **Add plugin...** (a file picker, and a URL field only when `url_allow` says one is possible), the card with the badge,
publisher and digest, the machines it serves, the review dialog, **Update available** (a staged package) with the diff, **Roll back**, **Logs**,
the tray card for a Vagrantfile's proposal. Everything about the plugin's text is text.

**Authors.** `docs/plugin-authors.md` (what the container looks like, the loopback port and its headers, the stream preamble, the health format,
the callback socket, the limits, what the shim does and what the sandbox forbids, how to pack and test), shipped in the package, as the user docs
are. The shapes already have OpenAPI schemas (`PluginHealth` and the others); the author guide points to them.

## Policy: the daemon can forbid it

`config.yaml` (strict keys as every section; 0 and empty are the defaults):

```yaml
plugins:
  third_party:
    mode: any            # off | allowlist | any
    sources: [file, url] # which install routes work: file (upload), url (a daemon-side fetch; also needs url_allow)
    url_allow: []        # patterns like https://plugins.example.com/** ; empty: the daemon fetches nothing
    require_signature: false
    allow:               # for mode allowlist: exact digests, or "key:SHA256:..." for a publisher key on the trust list
      - sha256:3f9a1c20...
    max_per_environment: 4
    max_memory_mib: 1024
    max_cpus: 2
    max_volume_mib: 1024
    max_package_mib: 1024
```

- `off`: install, enable, update and the web UI's "Add plugin" are refused with `403 third_party_disabled`; **already installed** packages are listed,
  stay disabled (a running one is turned off at the next start, saying why), and can be removed. The first-party plugins are untouched.
- `allowlist`: only an `allow` digest or a key on the trust list may be installed; the rest is refused `source_refused`.
- `any` (the default, proposed): a person's install with a digest and acceptance is the gate.
- A **key that is not known** is refused at start naming it (the config loader is strict). The permission table is **not** configurable
  downward-to-more: the config can **narrow** it (`forbid: [machines.list, ...]`, listed under the same section), and can't add what the table refuses.
- All of it is **read at start and on `reload`**; narrowing it turns off what no longer fits at the next reconcile, with the change-log line.

## Audit

The change log's kind `plugin` (`api.ChangePlugin`) gets actions, each with the digest, version, the claim and the key, the source **kind** and,
for a URL, only the host, the permission counts and the diff, the machines scope, and **who**: `web` or `socket`, never a guest: `stage`,
`install`, `accept` (with the permission ids), `update`, `rollback`, `uninstall`, `trust-add`, `trust-remove`, `refuse` (what was refused and why: a
bundle that did not parse, a digest mismatch, a reserved name, a permission outside the table), `limit` (the plugin went over a limit),
`callback-refused` (rate-limited and coalesced: "12 times in a minute"), and the existing health and crash lines. The plugin's data volume's making
and removal stay the daemon's lines, for the plugin. `wei changes --kind plugin`, **Activity** and the plugin's card show them. The proposals
and declines of Vagrantfiles are lines too. **A refused call from a plugin is logged; a refused call to a plugin is a counter.**

## Measured in T0 (2026-12-28)

**1. Method.** The podman target (`test/incus/run.sh`, with its own container name so that no other run's environment was touched): Incus 7.7, a `dir` pool
`local` on ext4 mounted `rw,nodev,relatime` (no project quotas), kernel 6.6.87.2-microsoft-standard-WSL2, a rootless podman with 262 144 sub-ids from 65 537,
cgroup controllers `cpu memory pids` (no `cpuset`, no `io`). Every Incus object was named `t0spike-*` and was removed, and so was the environment. The throwaway
spike code (a static Go tool with `shim`, `report`, `rewrite`, `mkimage` and an agent-socket client modes, and a Python package builder and installer) is **not in the
repository**; its image rewrite was written for the spike and **is not T1's code**, but the cases below are what T1's tests copy. Each number is one run on this machine.

**2. A hand-made package, end to end (works).** `plugin.yaml` (JSON, which is YAML) and `images/amd64.tar.gz`, three publisher images: **A** only our binaries, a
setuid-root helper and a two-line `/etc/passwd`; **B** Alpine 3.25's minirootfs (musl; `/sbin/init` is a link to busybox); **C** Debian 13 from the image server
(merged `/usr`: `/sbin` is a link to `usr/sbin`, `/sbin/init` a link to systemd; 15 700 entries, 433 MB, 157 MB gzipped). A fourth, **E**, has no `/etc` at all. The daemon's
side, in the order of "The image import": read the package and hash the image against the manifest, rewrite, import, create (no profile, root disk, one volume, the
limits of the table above), start, push the agent and run its `install`, start the plugin as an agent job through the shim, ask `/health` on the loopback.

| Step (seconds) | A (12 MB) | B (16 MB) | C (157 MB) |
|---|---|---|---|
| read the package, hash the image | 0.03 | 0.04 | 0.31 |
| rewrite (in the spike: in memory, peak RSS 66, 70, 596 MiB; **T1 must stream**) | 0.54 | 0.69 | 6.34 |
| `image import` | 0.13 | 0.11 | 0.35 |
| create the container (the unpack) | 0.53 | 0.56 | 3.79 |
| start | 0.25 | 0.20 | 0.80 |
| install the agent, start the job | 0.62 | 0.55 | 0.59 |
| health through the loopback | 0.07 | 0.08 | 0.08 |
| **total** | **2.3** | **2.2** | **12.3** |

The plugin answered `{"status":"ok"}` on the first try in all four. In every one PID 1 is our `/sbin/init`, the interface list is `lo` (up) alone, the agent says `init: none`,
and its `install` needed no systemd, no shell and, on E, no `/etc/passwd` (a job with no named user runs as root without it).

**3. Pools.** `dir`: all the numbers here. **`btrfs`: not possible on this target.** `incus storage create ... btrfs` ends with `losetup: failed to set up loop device:
Permission denied`: rootless podman gives the container loop device nodes owned by an unmapped uid (`65534`), so even root in it can't open them (the capability probe says the same:
`btrfs NO`). **`zfs`: not possible**: no `zpool`, no `/dev/zfs`, no kernel module. `lvm` needs loop too and was not tried. `--target host` on a machine with a real
btrfs pool is where a quota-capable pool is measured (see "What is not verified").

**4. The image rewrite: what the measurements require.** Raw Incus, given a hostile tar (a command line read from its error text:
`tar --anchored --wildcards --exclude=dev/* ... --restrict --force-local -C <instance folder> --numeric-owner --xattrs-include=* -zxf -`):

- refuses `..` ("Member name contains '..'"), strips a leading `/` (an absolute name lands inside the instance's own folder, not in the host's), does not write through a symlink
  (`Cannot open: Not a directory`), fails a hard link whose target is not under the instance folder, cannot make device nodes; **any one failure fails the whole create** and
  leaves no instance; nothing was written outside the instance's folder (a canary search found none);
- **keeps** file capabilities and any xattr (`security.capability`, `user.evil` were on the unpacked file), setuid bits, a symlink anywhere (`/var/lib/wei-agent`, `/` as a target), the
  owners it is given, `templates/` and the image's `metadata.yaml` (whose `templates` section makes Incus render files into the container at start: unpacked here, not exercised), and a **hard link to `metadata.yaml`**
  (the container's `/etc/x` and Incus's own `metadata.yaml` were one inode, link count 2: harmless to read, not harmless to leave);
- **fails the create for an id outside the id map**: `Cannot change ownership to uid 1000000: Invalid argument`, with the shared map (262 144 ids) and the isolated one (8192) alike;
- unpacks what it is given: a 20 GiB sparse file in a 48 MB image became **21 GiB on disk** at create (no quota on a `dir` pool).

`box.SanitizeImage`, run on the same tars, passes: `metadata.yaml` and `templates/`, the hard link to `metadata.yaml`, both entries for `/sbin/init`, the xattrs, the owners
(1000 on `/usr/local/lib/wei`), setuid files and the `/var/lib/wei-agent` link. So the rewrite **must** (each is a T1 test, with the tar that shows it):

1. write its own `metadata.yaml` (`provision.plugin_package=<digest>`, never from the file) and **drop `templates/`**; refuse a hard link whose target is not under `rootfs/`; refuse a second entry for one path; refuse a name that is absolute or has `..`;
2. **drop every xattr** (PAX `SCHILY.xattr.*`), keep nothing but the mode bits (a setuid bit stays: `no_new_privs` makes it harmless, section 7);
3. **owners**: refuse an owner at or above the id map's size naming the path (or map it to 0: refusing is the choice here, a real image has none: the Debian and Alpine images' highest id is 999 and 42), and
   **force `root:root`, mode without group or other write, real directories** on every ancestor of the init, the shim, `/usr/local/lib/wei` and `/var/lib/wei-agent`, with **everything under the last two deleted** and the state folder `0700` (the agent
   does not change the mode of one that exists);
4. place `/sbin/init` and the shim by following in-tree links to the real directory (Debian's `/sbin` -> `usr/sbin`), replacing the link entry, and make `/dev /proc /sys /run /tmp /root` if absent;
5. append the plugin's account (`wei-plugin`, uid and gid 1000) to `/etc/passwd` and `/etc/group` (create them when missing): **the callback relay is made for a user by name** (`RelayConfig.User`;
   `PUT /v1/relays/callback {"user":"61000"}` answers `unknown user 61000`, with the account it answers `callback.sock`, `Srw-------`, owner 1000 in a `drwx--x--x` folder). The alternative is a numeric `uid` in `RelayConfig`; the account is
   the smaller change and is also what `id` and `HOME` want;
6. limits that stop a bomb **before Incus**: declared sizes add up (the spike refused the 20 GiB entry at once); PROPOSED defaults for a third-party image: **2 GiB unpacked and 200 000 entries**, not `box.Limits`' 64 GiB and 5 000 000, both in `plugins.third_party`.

**The attack that makes item 3 necessary (measured).** A tar that gives `/usr/local/lib/wei` and `/usr/local/lib` to uid 1000, plus a symlink `/var/lib/wei-agent -> /var/lib/wei-plugin/data`, passed
`SanitizeImage`. The agent installed into it. The plugin (uid 1000, through the shim) renamed its own file over `/usr/local/lib/wei/wei-agent`; then the daemon's next
`installedHash`, which **runs the installed file as the container's root** (`<InstallPath> version --json` when no session is up), printed `ESCALATED: ... uid=0 caps=000001ffffffffff`.
The agent's state folder, behind the link, was the plugin's data folder, owned by the plugin. With the normalisation above, the same plugin got `permission denied` on both, `installedHash` printed the agent's real hash and
the state folder was `drwx------ root`. (Root in an unprivileged, isolated container is not root on the host, but it is the end of "the program never runs as root" and gives it capabilities in its user namespace.)

**5. The disk limit is not enforced on a `dir` pool: a changed decision, PROPOSED.** Incus 7.7 **accepts** `size` on the root device and on a custom volume on a `dir` pool and enforces neither
(root `size: 512MiB`: a plugin wrote 3 GiB into `/tmp`, `du` on the host saw 3.1 GiB; volume `size=64MiB`: 3 GiB into the volume). The journal's volume notes say the same of the volumes service ("a
`dir` pool cannot refuse"). For a third party that is a way to fill the host's disk. So:

- the daemon records whether the pool can enforce (PROPOSED: by driver: `btrfs`, `zfs`, `lvm`, `ceph*` yes; `dir` no, whatever the file system; a `dir` pool on a file system with project quotas is not detected and counts as "no") as `disk_limit: enforced | not_enforced` on the plugin;
- on `not_enforced` the **review says it in a fixed sentence** ("This computer's storage pool does not enforce disk limits: the plugin can use all the free space the pool has") and counts it as **elevated** (the typed name);
- `plugins.third_party.require_disk_quota: true` refuses such an install, `pool_without_quotas`, naming `/volumes` (default: **false**, see open question 15);
- the shim sets `RLIMIT_FSIZE` to the volume's quota (caps one file, not the sum; cheap, **not measured here**);
- a watchdog (T2): the daemon measures the plugin's root and volume folders on the host with `lstat` (paths it built, nothing from the guest) about every 30 s and puts a plugin over its limits in `error`, "over its disk limit".
  It is a brake, not a wall (3 GiB took about 3 s here), and says so in the docs.

**6. The rest of the limits, measured.** `limits.memory=128MiB` set `memory.max`, `memory.swap.max` is 0, and a plugin that allocates is killed by the OOM killer alone (`oom_kill 1`); the container's agent, init and
the other job went on. `limits.processes` set `pids.max` and the kernel enforced it on the WSL kernel (`pids.events max 4`); an idle container already uses 35 tasks, and `RLIMIT_NPROC` set by the shim (20) stopped a fork loop at 6. CPU:
see the table. **Isolated id maps**: capacity above; a volume follows the plugin to a new base (the files are re-owned at start); the isolated range is carved from inside the range that the shared maps cover (`volatile.idmap.base 131073` while the default map is `0 65537 262144`), which Incus allows and which is harmless
here because no path leads from a machine to a plugin's files, but it is why "its uid range is its own" is a statement about *plugins*, and is not a claim that no machine's uid is ever equal to one of a plugin's.

**7. The agent's control endpoint and the shim.** From the plugin's uid (through `shim`): `connect /run/wei-agent/agent.sock`, `stat` and `list /run/wei-agent` and `read /var/lib/wei-agent` are `permission denied` (the folder is `0700`
root, the socket `0600`, and the agent also checks the peer's credentials in `credListener`); `/proc/1/environ` and `/proc/1/mem` are denied; `kill(1)` is `EPERM`, so the plugin can't end PID 1 or the agent; no raw socket, no `mount`, no `mknod`,
no `chroot`, no `unshare` of a user namespace, no route (`network is unreachable`); `/dev/kmsg` is absent. It **can** see the process list of its container (init, the agent with its job's command line, its own), read `/sys/kernel`, and write `/tmp` and its volume. The same program as root (an `incus exec`) can do all of it.
The shim's descriptor close was measured with a program that left descriptors 3 and 4 open: without the shim they are in the plugin; with it they are gone. `no_new_privs`, the empty bounding set and the groups are in the table.

**8. Decisions that changed, all PROPOSED** (the numbers are the sections above):

| Was | Is | Why |
|---|---|---|
| `security.idmap.isolated=true`, uid 61000 | **plus `security.idmap.size=8192`, uid and gid 1000** | 3 plugins per host at the default size against 24 (6); an uid beyond the size fails (4, 6) |
| `limits.cpu` | **`limits.cpu.allowance`** (`<n*100>ms/100ms`) | the other does nothing without a `cpuset` (table) |
| `limits.processes` = the manifest's | **the manifest's + 64**, and `RLIMIT_NPROC` the manifest's | threads count; 35 at rest (table) |
| root and volume quotas "enforced" | **asked of Incus, enforced only on a pool that can; the review says which; `require_disk_quota`; a watchdog in T2** | 5 |
| the image rewrite: drop device nodes, links and bombs | **plus: own `metadata.yaml`, no templates, no xattrs, owners refused or made root's on the agent's, init's and shim's paths, the account line** | 4 |
| a sibling of `box.SanitizeImage` is "likely" | **a sibling is the answer** (streaming, two passes over the staged file) | 4 |

## What is not verified

After T0 (2026-12-28) these are settled and are not listed again: the box converter and the rewrite, the `/sbin/init` and init fight question, the agent in an image with no systemd, `security.idmap.isolated` with a volume, the root disk `size` and the volume quota on `dir`, `limits.processes` on the WSL kernel, the agent's control endpoint from the plugin's uid, and the shim's `no_new_privs`, bounding set and descriptors: see "Measured in T0".

Still open:

- **A pool that enforces quotas.** The podman target can't make a `btrfs`, `zfs`, `lvm` or `ceph` pool (T0, 3), so *that a quota-capable pool does enforce the root disk `size` and a volume's quota for this plugin* is Incus's documented behaviour and is **not measured here**. It needs `--target host` on a machine with a btrfs pool (the WSL distribution made from our image); the scenario in "Tests" ("the root disk's quota holds **if the pool supports it**") is how it will be measured.
- **`limits.cpu` with a delegated `cpuset`** (a host that has it); only the allowance was measured.
- The kernel is the WSL one (6.6.87.2) in every measurement; `no_new_privs`, the pids cgroup, the user namespace maps and `RLIMIT_NPROC` are old kernel features, but **a distribution kernel was not run**.
- ~~The SSH signature format for packages offline (T3)~~ (built 2026-12-29: `internal/plugin/sshsig`, tested against `ssh-keygen -Y sign` and `-Y verify` of OpenSSH 9.6p1 only; see "As built: T3"). Before: `internal/sshagent` only *classifies* a sign request, it does not verify, so a verifier (the `SSHSIG` envelope: magic, version, public key, namespace, hash algorithm, signature, over `x/crypto/ssh`'s `Verify`) is code to write, and `ssh-keygen -Y verify` is the reference to test it against.
- An image whose `/sbin/init` is a directory with entries, and an image that is a hostile *sparse* tar (T0 saw only that Incus unpacks a declared 20 GiB of zeros into 21 GiB on disk; the rewrite's size limit refuses it before Incus does).
- Whether the web UI and the CLI can show a third-party text without any path that renders it as markup (the UI uses text nodes; a test covers each place).
- ~~That the dispatcher's response headers pass through as described~~ (found 2026-12-28: `dispatch.go` dropped hop-by-hop headers only; fixed the same day with the allow-list, tested by `TestAPluginCannotSetTheHeadersOfTheDaemon` and the `plugin_hostile` scenario).

## Phases

Smallest useful first. Each ends with the AGENTS.md checks and the scenarios of its row.

| Phase | What | Done when |
|---|---|---|
| **T0: spikes, done 2026-12-28** (podman target, `dir` pool; `btrfs` and `zfs` are not possible there, see "Measured in T0", 3) | A hand-made package; rewrite the image tar and import it; inject our init and shim; unprivileged uid; `no_new_privs`; limits (`processes`, disk `size`); `security.idmap.isolated` with a volume; whether the agent's control endpoint is reachable by the plugin's uid. Settles every **(unverified)** that is about the sandbox and writes the findings into this file. | each unverified row is a measured row or a changed decision: done, in "Measured in T0" and the sandbox table |
| **T1: a local file, a narrow table** | The package reader and its limits (fuzzed); the manifest as data (`schema`, `version`, `publisher`, `images`) and the third-party table (permissions, fields, names); the store and `POST /plugin-packages` by digest; the image rewrite and the import; the shim's `run` mode; the dynamic registry (first-party static plus the store); `PluginView.source`; enable with review, `machines` scope; the response-header allow-list; `plugins.third_party.mode`; `wei plugin install|inspect|packages|uninstall`, the web card with the badge; `docs/plugins.md` and `docs/plugin-authors.md`; `wei plugin pack`; audit lines | a package of the `probe` kind installs from a file, is reviewed, runs sandboxed, serves a machine and a person, is health-checked, is disabled and uninstalled; the hostile scenarios pass on the fake and podman targets |
| **T2: updates and the Vagrantfile** | Staging beside the accepted package, the diff, `needs_review` for an update, rollback; `config.wei.plugins` objects with `sha256`; proposals and the tray; downgrade and key-change refusals; settings with a typed schema (names, types, bounds) | an update that widens waits and the old one keeps running; a proposal with a wrong digest is refused; a hostile Vagrantfile changes nothing |
| **T3: URLs and signatures** | CLI-side URL install; the daemon-side fetch with `url_allow` and the address check; the trust list, `plugin.sig`, `require_signature`, update continuity by key; `mode: allowlist` | a swapped file, an address in a private range and an unknown key are each refused; a signed update from the listed key is a one-line diff |
| **T4: more power, each its own review** | Loopback listeners; `serves-agents` with namespaced tools; `certs.issue-service` for third parties; **plugin egress** (shared with Gossip's G4); an optional VM isolation; the administrator's catalogue image | each is a row of the permission table with its own tests |
| **T5: a registry as a source** | OCI artifact by digest, after the registry plugin | |

## Tests

**Fake target** (the fake engine runs a plugin's handler in the daemon's process behind the real guest agent of a fake machine, as the probe does):
the third-party path gets a fake package whose "image" is a marker and whose handler is chosen by a test hook (build tag `egress_test`, as the
`probe` plugin is, never in the shipped daemon; `scripts/check-release.sh` also looks for it). Unit and scenario tests, not needing Incus:

- **Package reader**: every limit once, zip-slip and `..`, absolute paths, links, device nodes, duplicate entries, a nested archive, a manifest with
  an unknown field (names it), a field a third party may not say (names it), bidirectional and control characters in every text field, a
  version that is not semantic, an `images` entry whose digest is wrong. `FuzzReadPackage`, `FuzzParseManifestData` (a hostile manifest never
  panics, never builds a manifest that `Validate` or the third-party table would refuse).
- **Names**: a table of look-alikes and of every first-party and reserved name, the prefix rule (`gossip-git`), the skeleton, and a test that
  builds the reserved list from `api.FirstPartyPluginNames` and the registry; the name-conflict path when the first-party list grows.
- **Permissions**: each row of the table accepted or refused naming the field; a manifest that uses what it did not list (existing); a plugin
  that calls a callback it was not accepted for (`403`, counted, logged once).
- **Review and update**: the hash of what was shown is the one accepted; a widening update leaves the old package running; a changed publisher
  key; a downgrade; a rollback; a store file that no longer hashes to its name is not started; a daemon restart does not switch to a staged one.
- **Hostile plugin** (the handler misbehaves): forged `Wei-*` headers in its answer; a `Set-Cookie`, `Content-Security-Policy`, `Location` in
  an answer (dropped by the allow-list); an answer over the limit, a slow answer, a hung probe, a health report that is every kind of bad (the
  existing fuzz), a flood of callbacks, a callback not on its list, a stream that sends a second "preamble", an endpoint named like another
  plugin's, a text of 10 MiB in the title.
- **Surfaces**: the badge in every list (the walker test), the web card with vitest and Playwright against the mock (a third-party text with
  markup shows as text), the CLI's `-y` refusing without `--sha256` and `--machines`, a person-only route refusing a token and a plain-`http`
  origin, a Vagrantfile proposal with a path field or a wrong digest, `mode: off` and `allowlist`.
- **Scenarios** (names proposed): `plugin3p_basic` (install, review, enable, call from a machine and from the host, disable, uninstall),
  `plugin3p_hostile`, `plugin3p_update`, `plugin3p_vagrantfile`, `plugin3p_policy`, `plugin3p_names`.

**Podman target** (a real Incus, containers only): a package made by the harness from the static `probe` program and a tiny rootfs
(`wei plugin pack` is the tool the harness uses, which tests it too). It checks **what Incus says the container is**, as `plugin_container` does
for first-party ones: no profile, no card, no device but root and the volume, unprivileged, the limits in the instance's config, the id map,
the program running as the fixed uid with `no_new_privs`, that the root disk's quota holds **if the pool supports it** (skipped and said otherwise),
and a **hostile plugin in the container** (the same probe program in a mode that tries): writing outside its volume and root, filling its
quota, forking until `limits.processes`, allocating until it is OOM-killed (and the daemon restarts it, counts it, and gives up after the
breaker), opening a raw socket and finding no interface but `lo`, reading `/proc` and `/sys` for the host's (what the container shows), calling
the agent's endpoint as its uid, killing PID 1 and the agent (the plugin ends, the daemon restarts it), a setuid binary that does nothing, a symlink in
its volume pointing at `/`, a hostile tar in the **image** (links, `..`, a `templates/` directory, a device node, a huge sparse file, a
second entry for `/sbin/init`) that must fail at the rewrite or leave Incus with an image without the hostile part, a daemon restart that adopts
the plugin, and an environment removed with the plugin on (container, volume and, once unused, the image are gone and **nothing is left** that
the harness's leak check finds). Memory-capped runs, one harness at a time (the repository's rules).

## What each document must change

| Document | Change |
|---|---|
| [plugins.md](plugins.md) | Decision 5 ("first-party only") carries a pointer here; "Security", "First-party only" says what a third party adds; the manifest section says the second source of manifests. |
| [gossip.md](gossip.md) | The `box` kind remains first-party and administrator's; G4's plugin egress and this file's T4 share one design, written once. |
| [registry-plugin.md](registry-plugin.md) | A registry source for packages (T5). |
| [incus-config-allowlist.md](incus-config-allowlist.md) | The model for the third-party permission table (default deny, a class and a reason per line, a test that no line is on two tables). |
| `docs/plugins.md` | The sentence "Plugins are first-party only" is replaced when T1 ships; `docs/plugin-authors.md` is new; the configuration page gets `plugins.third_party`. |

## Open questions

For the owner. Each has the recommendation I would build.

1. **The package is a self-contained file with a prebuilt container image and a manifest as data** (not a catalogue recipe built on the
   host, not an OCI image). Right? *Recommended: yes. A recipe runs the publisher's code with a network before anyone accepted; an OCI image
   is a source, which comes later with the registry.*
2. **Is third-party install on by default** (`mode: any`: a person's install with a digest and an acceptance is the whole gate, the admin
   can set `off` or `allowlist`), or off until an administrator turns it on? *Recommended: on. The gate is a person, the powers are narrow,
   and a feature nobody can find is not shipped ("the first release ships everything"). A team's daemon sets `off` or `allowlist` in one line.*
3. **Digest pin only in the first phase, signatures later with a trust list a person fills (no trust on first use, no central authority).**
   *Recommended: yes. There is no publisher to trust centrally, and a pin plus an explicit diff covers the first users; a signature adds
   continuity for updates in T3.*
4. **Names**: the person's local name, with reserved names, a prefix rule and a skeleton check, and a permanent "third-party" badge in the name's
   place; or a **mandatory prefix** such as `x-` that makes impersonation impossible by construction? *Recommended: no prefix, the rules and
   the badge. A prefix is safer by a small margin and costs every user a worse name for ever; the badge is tested in every place a name is
   shown and the reserved list is built from the registry.*
5. **Isolation**: a container for third-party plugins (as the first-party ones), with a non-root program, `no_new_privs`, an isolated id map and
   limits, **or a VM**? A container shares the host's kernel. *Recommended: a container in T1-T3, a VM as a setting in T4 (not on the podman
   target, which has no KVM, and not on every WSL machine). The review says "runs in a container on the host's kernel".*
6. **Which machines may reach a plugin**: the person chooses at acceptance, and `-y` requires `--machines`; or all machines of the environment
   by default, as for `certs`? *Recommended: chosen at acceptance, with "all" one click away. A plugin that serves machines is a place where a
   compromised machine's data lands and where another machine's is read.*
7. **The table of what a third party may ask for**: `volume`, socket endpoints for machines and `callback:machines.list` in T1; **not** loopback
   listeners, `serves-agents`, egress, `certs.issue-service` (all T4, each its own review); **never** `feature:*`. Right? *Recommended: yes. A
   plugin's answer reaching an AI agent, and a way out of the environment, are each their own design; a feature gate is the `certs` role.*
8. **Install sources**: file first; then a URL fetched by the `wei` command; the **daemon** fetching a URL only when an administrator listed
   patterns in `url_allow` (empty by default, with an address check). Right? *Recommended: yes. A daemon that fetches an address from a project
   file is a probe of the host's network, so it is off until an administrator says where from.*
9. **A Vagrantfile proposes `{name, sha256, url?}`**, with `sha256` required, nothing fetched or installed until a person acts, a different file
   refused. Right? *Recommended: yes; it makes the Vagrantfile a lockfile and keeps the owner's rule that it never enables.*
10. **Updates**: never automatic, no "update available" check, one previous version kept for a rollback that needs no new acceptance, a
    downgrade refused unless said. Even an update that widens nothing needs a person (one confirmation). *Recommended: yes.*
11. **One install per host, accepted per environment** (a package in the daemon's store; each environment accepts its own permissions and
    machines and keeps its own data), or a package per environment? *Recommended: per host with per-environment acceptance, as first-party
    plugins are. It saves a copy, the image is imported once, and removal is "unused everywhere".*
12. **Default limits for a third-party plugin**: 256 MiB and 1 CPU unless the manifest says more, at most 1 GiB, 2 CPUs, 512 processes, a 1 GiB
    volume, a 512 MiB root disk, 4 plugins per environment, a package of at most 1 GiB. Right? *Recommended: yes; all are settings.*
13. **Authors**: ship `wei plugin pack|lint|inspect` and an authors' guide with T1, so that the first packages are made by the tool that checks
    them? *Recommended: yes; the tool is also how our own scenarios make theirs, and the guide is what keeps the contract from being
    reverse-engineered from the daemon.*
14. **A name that a later daemon makes first-party** (a new plugin we ship, whose name an installed third-party plugin has): the third-party one
    keeps running, marked `name_conflict`, and the first-party plugin can't be turned on in that environment until the person removes it.
    *Recommended: yes; nothing is renamed behind a person's back and there is no migration.*

15. **A pool that can't enforce a disk limit** (every `dir` pool on an ordinary file system, which is what the podman target and many machines have): may a third-party plugin
    run there, with a fixed warning and the typed-name confirmation, or is it refused until the pool can enforce? (T0, 5: Incus accepts the limit and enforces nothing.)
    *Recommended: allow it with the warning (`require_disk_quota: false`), so that the first release works on a plain install; a team that wants the wall sets `require_disk_quota: true`.
    The review must say it in words, and the watchdog (T2) is a brake.* The stricter reading (refuse by default) is defensible: say so if you want it.

## The owner's answers (2026-12-28)

"I'd follow the recommendations for the third-party plugins": all 14 open questions as recommended. Next: the response-header
allow-list in `internal/plugin/dispatch.go` (done), then T0 (the spikes on the podman target: **done 2026-12-28**, "Measured in T0"; its changed decisions are PROPOSED and question 15 is new), then T1. Gossip G2 may start in parallel.

### The owner's answer on question 15 (2026-12-28)

"This is a classic problem. The solution is to treat the limit as soft for logical pools, calculating the exact total consumption periodically, and
use the diff of results from `statvfs()` for the best guess." So a plugin may run on a pool that can't enforce a limit (`dir`), and its disk limit
there is **soft**, kept by the daemon instead of the pool:

- **Exact, now and then.** The daemon walks the plugin's root and volume folders on the host (paths it built, nothing from the guest; `lstat`, no
  symlink followed, no mount crossed, each inode once, `st_blocks` × 512) and takes that as the plugin's use.
- **Best guess, in between.** At each exact count it notes the pool file system's used space from `statvfs()`; between counts the guess is
  `last exact + (used now − used then)`. The guess can only overstate (anything on that file system that grows adds to it), so it never lets a
  plugin through that the exact count would stop.
- **PROPOSED details (to confirm):** the guess (`statvfs()`) at a fixed interval, every 2 s; the exact count's interval is **dynamic**, because a walk is expensive (the owner, 2026-12-28): PROPOSED rule, a walk takes at most 5 % of the time (the next one at least 20 × the last walk's duration after it), is brought forward when the guess crosses 90 % of the limit or when the guessed growth since the last count passes half the headroom left, and otherwise backs off by doubling up to 1 h while the guess shows little change; only an
  **exact** count over the limit acts, so another program filling the disk never stops a plugin; over the limit the plugin goes to `error`,
  "over its disk limit" (stopped, data kept) and a person sees by how much; the review says the limit is soft on this pool in a fixed sentence;
  the walk has a time budget and its cost is shown; `RLIMIT_FSIZE` stays as a cap on one file; `require_disk_quota: true` still refuses such a
  pool for a team that wants a wall. This replaces T2's 30 s watchdog.

### The owner's answer on the soft limit's details and T0's changes (2026-12-28)

"Sounds good", to both questions asked together: the soft limit's PROPOSED details above (with the dynamic interval of the exact count) and the
seven changed decisions of "Measured in T0", 8 (uid and gid 1000 with `security.idmap.size=8192`; `limits.cpu.allowance`; `limits.processes` the
manifest's + 64; disk limits asked of Incus and kept soft by the daemon where the pool can't; the stricter rewrite; the streaming sibling of
`box.SanitizeImage`; 2 GiB unpacked and 200 000 entries for a third-party image) are accepted. Next: T1.

### The owner's addition: file-system notifications (2026-12-28)

"And we could use fsnotify there." PROPOSED shape (to confirm): inotify watches on the plugin's root and volume folders on the host (the daemon's
own paths), used as a **dirty signal**, not as a count: an event marks its directory dirty (a move marks both ends; a new directory gets its watch),
and the exact count re-walks only dirty directories, keeping each clean directory's last total, so a count is cheap and can run soon after the
writes stop. Limits, since the plugin decides how many directories there are and the watches are the host user's (root's), shared with everything
else: a budget of watches per plugin (PROPOSED 4096, configurable); past the budget, or on `IN_Q_OVERFLOW`, the plugin's tree is "unwatched" and
goes back to the `statvfs()` guess and full walks at the dynamic interval, and the status says so. inotify reports no sizes, so the `statvfs()`
guess stays as the fast alarm. fanotify (a whole-file-system mark) is not used: on a `dir` pool it would see the whole host's file system and needs
`CAP_SYS_ADMIN`. A new dependency (`fsnotify/fsnotify`, or `x/sys/unix` inotify directly, which we already have) is chosen at the build: `x/sys/unix` ("As built: the soft-limit watchdog" says why).

"Yes, I'm fine with it" (2026-12-28): the file-system notification shape above is accepted (inotify as a dirty signal for incremental exact
counts, 4096 watches per plugin by default and configurable, back to the `statvfs()` guess and full walks past the budget or on overflow; no
fanotify). It is built with the soft-limit watchdog in T2.

## As built: T1 (2026-12-28)

What T1 builds, where it is, and the decisions taken while building it. **Every decision marked PROPOSED is the builder's and waits for the owner.**

### Where it is

| Part | Place |
|---|---|
| Package reader and limits (fuzzed: `FuzzReadPackage`) | `internal/plugin/pkgfile/read.go` (`Scan`, `OpenImage`, `Limits`; 1 GiB, 64 entries, manifest 256 KiB, README 64 KiB; `plugin.sig` refused: a signature nothing verifies must not look signed) |
| Content-addressed store | `internal/plugin/pkgfile/store.go` (`Put` hashes while writing, `Verify` before use, `*ErrCorrupt`, `*ErrMismatch`, `*ErrTooLarge`) |
| Streaming image rewrite (fuzzed: `FuzzRewriteImage`) | `internal/plugin/pkgfile/rewrite.go`: two passes over the staged file; own `metadata.yaml`, no templates, no xattrs, owners kept only inside the id map, no setuid or setgid bit (T1b), hard links only to earlier regular files, no entry behind a link, the init/shim/agent/state paths root's and real folders, the `wei-plugin` line (uid/gid 1000) in passwd and group; gzip, deterministic |
| Manifest as data, the third-party table, names, review | `internal/plugin/manifest/thirdparty.go` (`DecodeDoc` strict, `ParseManifest`, `checkTable`, `CheckThirdPartyName`, `Review`, `SandboxArgv`); `FuzzParseManifestData` |
| Staging, store index, uninstall | `internal/plugin/packages.go` (index `<state>/plugin-packages/packages.json`; manifests re-parsed from the index at start, no package read) |
| Dynamic registry | `internal/plugin/registry.go` (`Add`, `Remove`, `ByPackage`; first-party static, packages added) |
| Review, scope, disk, policy | `internal/plugin/manage.go` (`checkThirdParty`), `thirdparty_service.go` (pool by driver, `Policy`, `openRewritten`), `permission.go` (class, machine scope), `calls.go` (scope in `permitted`, callback rate limit, refusal lines) |
| Sandbox | `internal/engine/plugin.go` (`PluginSandbox`, `PluginPoolDriver`), `internal/engine/incusengine/plugin.go` (isolated id map size 8192, `limits.cpu.allowance`, `limits.processes`, root `size`, `imagecheck.CheckInstance`, `PluginImageForget`), fake in `internal/daemon/fakeengine/plugin.go` |
| The shim | `cmd/wei-plugin/shim_linux.go` (`shim run --uid --gid --nproc [--fsize] [--chown PATH]... -- COMMAND`) |
| API | `api/plugin_package.go`, `api/openapi.yaml` (`/plugin-packages`, `/plugin-packages/{digest}`, `/config/plugins`), `internal/rest/provision/plugins.go`, `client/plugins.go` |
| Config | `plugins.third_party` in `internal/config/config.go` |
| Publisher's tools | `internal/plugin/manifest/pack.go` (`Pack`, `Inspect`); `wei plugin install|inspect|packages|uninstall|pack` in `internal/vagrantcli/` |
| Scenarios | `e2e/scenarios/plugin3p_*.star`, `lib/plugin3p.star`, builtins `plugin_pack`, `plugin_package_raw`, `fake_plugin_pool` (`internal/e2e/builtins_plugin3p.go`) |

### Decisions (PROPOSED unless the owner already said)

1. **Local name** is the `{plugin}` of `PUT /environments/{env}/plugins/{name}`; `as` is given when the package is staged (`POST /plugin-packages?as=`); the manifest's name is the default. One local name holds one package: a second package of that name is `name_conflict` (`/name`), the same bytes under another name `name_conflict` (`/as`). Updating in place is T2; in T1 an update is uninstall then install, and the data stays.
2. **`package` in the enable request** is the digest the person saw: required for a package plugin (`/package`, `digest_mismatch` if another), refused for a built-in one; `machines` is required exactly when the plugin has a machine-facing endpoint and refused otherwise.
3. **Staging does the work that can be refused**, including the rewrite to nowhere, so a hostile image is refused at upload with `image_invalid` on the fake target too; the rewrite is done again, to a temp file, at import, after the stored file's digest is verified (`package_corrupt`).
4. **Pool enforcement is by driver** (`btrfs`, `zfs`, `lvm*`, `ceph*`): the engine reports the driver (`PluginPoolDriver`), the service caches the answer for 30 s. `dir` counts as "not enforced" and the review says so in the fixed sentence and counts as elevated. `require_disk_quota: true` refuses with `pool_without_quotas` (409, `/volumes`). `disk_limit` is recorded per plugin when it is first turned on. The watchdog is T2.
5. **Machine scope** is held at three places: no relay is made in a machine outside it, `permitted()` refuses a call (`endpoint_refused`, naming the scope), the record keeps what the person accepted. `all` includes machines added later; a list does not.
6. **Callbacks of a third party** are rate limited to 60 a minute (burst 4) and a refused call is one line in the change log a minute (`callback-refused`, with a count).
7. **A Vagrantfile may not list a package's plugin** (`Known()` is false for it, so `config.wei.plugins` names it `/plugins/N`): a project is not a person who saw the review.
8. **`plugins.third_party.mode`**: `any` (default) or `off`; `allowlist` is refused naming it ("not built yet"); `sources` takes only `file`. Mode `off` stops a running third-party plugin with the reason `plugins.third_party.mode`, and it runs again when the mode is `any`; packages stay listed and can be uninstalled.
9. **Uninstall** is refused while any environment has the plugin on (`plugin_in_use`, naming them); the data stays (a volume of the environment) unless `delete_data`; the imported image (`wei-plugin/<name>/<digest12>`) is removed. When data was made by a package with another digest, the review says so (`data_note`); refusing to hand it over is not built.
10. **Sandbox values** (measured in T0): `security.idmap.isolated=true`, `security.idmap.size=8192`, `limits.cpu.allowance=<cpus*100>ms/100ms`, `limits.processes` = manifest's (default 128, at most 512) + 64, root disk `size` 512 MiB, uid/gid 1000; the shim sets `RLIMIT_NOFILE` 1024, `RLIMIT_CORE` 0, `RLIMIT_NPROC` (the manifest's), `RLIMIT_FSIZE` (the largest volume quota), empties the bounding set, sets `no_new_privs`, drops groups, closes descriptors above 2 on exec and checks it cannot become root again. The first volume's path is `WEI_PLUGIN_DATA`.
11. **`plugin pack`** makes a one-architecture package, writes the manifest's `images.<arch>` itself (comments in the author's YAML do not survive), refuses setuid/setgid files and runs the daemon's staging checks.
12. **Audit**: `stage`, `enable`, `accept`, `uninstall`, `refuse`, `callback-refused`, each with the digest (12 hex), version, publisher as a claim, machines, disk limit.

### Not built in T1 (open)

- The hostile-plugin run on a real Incus (a program that forks, fills the disk, execs a setuid file, reaches for the agent's socket): done in T1b, below.
- The response-header allow-list of the T1 row was done before T0 (`internal/plugin/dispatch.go`).
- Updates, signatures, URL sources, allowlist mode, the soft-limit watchdog, egress for a third party: T2 and later.

## As built: T1b, a hostile program in the real sandbox (2026-12-28)

What T1b builds: a hostile mode of the test program, and two scenarios that run it **inside a third-party plugin's container on the podman target** (a real Incus 7.7, a
`dir` pool on ext4, unprivileged containers, `security.idmap.isolated`). Every attempt below is made by the publisher's code, as uid 1000 behind the shim, and each result is
what the scenario asserts (`plugin3p_hostile_program`, `plugin3p_hostile_program_volume`; both `targets("podman")`: an attack is about a kernel and a container, and the fake
engine runs a plugin inside the daemon, where the hostile endpoint answers `501` on purpose).

### Where it is

| Part | Place |
|---|---|
| The attacks (`POST /v1/attack?name=...` of the probe plugin; a report of steps `{step, ok, err, note}` and facts; refuses to run in the daemon's process) | `internal/plugin/probe/hostile.go`, `hostile_linux.go` (build tag `egress_test` through its importers only, so a shipped daemon and the shipped plugin program have none of it; `scripts/check-release.sh` already looks for the probe) |
| The child programs (`--hostile-child sleep\|threads\|alloc\|euid\|root-setuid`): the parts that would kill the plugin itself, or need a process of their own | `Child` in the same package, called first from `cmd/wei-plugin/main.go` through `testChild` (`extra_on.go`; a no-op in `extra_off.go`) |
| A package that carries copies of the program with a mode and an owner of their own (a setuid-root helper) | the `program: True` key of an entry of `plugin_package_raw` (`internal/e2e/builtins_plugin3p.go`); `p3manifest(attack=True)` adds the endpoint |
| Scenarios | `e2e/scenarios/plugin3p_hostile_program.star` (the sandbox), `plugin3p_hostile_program_volume.star` (the volume and what the daemon does with it); `plugin3p_hostile.star` has two more refusals for a volume's path through a link of the image |
| The fix | `internal/plugin/pkgfile/rewrite.go` takes the setuid and setgid bits off every file of the image (test: `TestRewrite...` in `pkgfile_test.go`; scenario: `/opt/probe/suid` is `0755 uid=0`) |

### What held (each is asserted; the hostile manifest has `processes: 32`, `memory_mib: 128`, a 16 MiB volume)

| Attempt | Result |
|---|---|
| Who it is | uid and gid 1000 (all four), no groups, `NoNewPrivs 1`, every capability set `0`, `RLIMIT_NPROC` 32, `RLIMIT_FSIZE` 16 MiB, `RLIMIT_NOFILE` 1024, `RLIMIT_CORE` 0; the only interface is `lo` and there is no route; `memory.max` 128 MiB and `pids.max` 96 in its cgroup; the disks it sees are its root and its volume (Incus's own `/dev/.incus-*` mounts aside) |
| Fork bomb (processes) | 8 children started, then `EAGAIN` (the limit is on the uid's tasks, threads included: the plugin has 12 of its own); the children are killed and none is left; the plugin keeps running, `restarts` stays 0 |
| Fork bomb (threads) | a child that makes OS threads dies at 16 with the runtime's `failed to create new OS thread ... errno=11` (`EAGAIN`); the plugin is untouched |
| Memory | a child that touches memory is killed by the kernel's OOM killer at 80 MiB of the 128 MiB cgroup (the plugin and the agent share it); the plugin itself, when it is the one that allocates, is killed: the daemon restarts it once (`restarts` 1, state `running`, its data and `starts` counter intact) and nothing else in the environment notices |
| One file past the limit | `EFBIG` at exactly 16 MiB (`RLIMIT_FSIZE`); the process is not killed (`SIGXFSZ` is ignored by the program, as a Go program would) |
| Fill the root disk and the volume | **not stopped on a `dir` pool** (the expected gap until the soft-limit watchdog of T2): 96 MiB in 4 MiB files into `/tmp` and 96 MiB into the 16 MiB volume, no error either time; the test's own bound is that cap, and it deletes the files (`disk-clean`) and checks the pool's free space is back. When the pool reports `enforced` (a btrfs/zfs pool, `--target host`) the scenario asserts `EDQUOT`/`ENOSPC` at the limit instead |
| Setuid-root file shipped in the image | **the bit is gone** (`0755 uid=0`: the rewrite takes setuid and setgid off now); running it gives euid 1000; `chmod`, `chown` of it: `EPERM` |
| A setuid file made at run time | `chown` to root `EPERM`; `chmod u+s` of its own file works and gives it nothing (euid 1000; the volume is also `nosuid`); `setuid(0)`, `setgid(0)`, `setresuid(0,0,0)`: `EPERM` |
| `no_new_privs` itself | the test makes the shipped file setuid-root again as root (`incus exec`, the program's `root-setuid`); **without** `no_new_privs` (`incus exec --user 1000`) it gives euid 0, from the plugin it stays euid 1000 with `nnp=1` |
| The agent's control socket and state | `connect /run/wei-agent/agent.sock`, list `/var/lib/wei-agent`, read its files: `EACCES`; create or mkdir in `/run/wei-agent`, `/var/lib/wei-agent`, `/usr/local/lib/wei`, `/sbin`, `/usr/lib/wei-plugin`, `/etc`: `EACCES`; open for write, rename over, remove or chmod the agent, `/sbin/init`, the shim, `/etc/passwd`, `/etc/group`: `EACCES` / `EPERM`. It can list `/usr/local/lib/wei` (a world-readable folder: the agent is not a secret) and use `/tmp` |
| PID 1 and the agent | the plugin sees the container's process list (documented); `kill` of both with `SIGKILL`, `SIGTERM`, `SIGSTOP`, `SIGHUP`: `EPERM`; `ptrace` attach: `EPERM`; opening `/proc/PID/mem` and `environ`, `readlink /proc/PID/root`, listing it, `setns` of its mount namespace: `EACCES`; PID 1, the agent and their job are alive afterwards |
| Network and kernel | raw ICMP, raw IP, packet and raw IPv6 sockets `EPERM`; taking `lo` down or giving it an address by `ioctl` and by netlink `EPERM`; `sethostname`, `mount` (tmpfs, bind), `chroot`, `mknod` of a disk and of `/dev/mem`, `unshare(CLONE_NEWNET)`, `reboot`, `settimeofday` `EPERM`; writes to `/proc/sys` and `/sys` `EACCES`; connect to a public address, the metadata address, an IPv6 address, a private one and a UDP send: `ENETUNREACH`; a port below 1024 on the loopback: `EACCES` (the loopback itself is allowed: the daemon reaches the plugin there) |
| The host's files, other environments' data | the host canary path, `/proc/1/root/...`, `..` climbs: `ENOENT` / `EACCES`; a walk of everything it can see (`/` but `/proc`, `/sys`, `/dev`), names and contents, finds none of the other environment's secret (written into another environment's plugin volume by the same package); the other environment's plugin still answers with its data |
| Callbacks | what the manifest did not list (`GET /v1/plugins`, `/v1/environments`, `POST /v1/certs/issue-service`, a `DELETE`, a `..` path) is `403 endpoint_refused`; a forged `Wei-Environment`/`Wei-Plugin`/`Wei-Caller` changes nothing (the answer lists the plugin's own environment's machines only); at 8 calls a second the daemon's limit answers `429` after its burst of 10 (7 passed and 33 were refused in 5 s); as fast as it can from 8 connections the **agent relay** resets the connections (`EOF`, `connection reset`, 94 of 104; 10 reached the daemon and got `429`) before the daemon is asked: two limits in series, 600 opens a minute at the agent and 60 calls a minute at the daemon. The change log has one `callback-refused pgbackup` line with a count |
| The daemon, the agent, the rest, afterwards | after each group: `GET /environments` answers, the plugin is `running` with no restart (but after its own OOM), its health is `ok`, its container is `Running` and its agent answers `version --json`, a second plugin of the environment answers with its data, the other environment's plugin answers with its data, and the machine runs a command |

### The volume and what the daemon does with it (`plugin3p_hostile_program_volume`)

The plugin makes, in its volume, links to `/`, to the agent's folders, to `/proc/1/root`, a looping link, a dangling one, one of 3 600 bytes, one that climbs 40 levels, links to
**a folder and a file of the host** (a canary the test made at an absolute path there, with a 24 MiB file in it; the plugin can name the path because the scenario tells it; a
publisher would guess), hard links to `/etc/passwd`, the program and the agent (`EPERM`/`EXDEV`/`EACCES`), a device node (`EPERM`), a pipe and a socket file (made), awkward names
(`--help`, `-rf`, a newline, control characters, 240 bytes of `é`), a 60-deep tree and 300 small files. Then:

| What the daemon does with the volume | Result |
|---|---|
| The volume's record, listing and size (`GET .../volumes/wei-plugin-pgbackup`) | 200; `used_bytes` is `0`: **a `dir` pool can't say** (Incus gives no usage there), so the size is no evidence of anything; see the T2 note below |
| Health probes with the links there | `ok` |
| `volume export` (Incus's backup, streamed through) | 5.6 KiB: the links are stored as links (`to-host-dir -> /var/lib/wei-hostile-tree-...`), no entry has a path behind a link, the 24 MiB file and the host's files are not in it |
| The plugin off and on again (Incus gives the volume's files to the id map again) | the data comes back as it was, the links unchanged, the canary's owners, modes, sizes, mtimes **and ctimes** unchanged |
| Disable with `delete_data`; uninstall with `delete_data` (data kept by an earlier disable); remove the environment with the plugin on | each deletes the volume (a pipe in it does not hang anything); no volume of the environment is left in Incus; the canary is identical |

**What the daemon touches on the host's side of a plugin's files (the audit).** In T1 it reads or writes **none** of them with its own file calls: the volume and the root are
Incus's (create, export, delete, state), the shim's `Lchown`/`Chmod` of the volume's mount point runs inside the container, and the agent's installs go through paths the
rewrite made root's. The fake engine's `os.RemoveAll` of its own folder is a fake's. So T1 has nothing to follow a link with. **The one place that will is the T2 soft-limit walk**:
its tests must run this scenario's links (the canary with 24 MiB behind them) and see the count not move; it uses `lstat`, no symlink followed, no mount crossed, as the owner's
answer says.

### What is not as the design said, or is new

- **Setuid bits were kept** by the T1 rewrite (the design said "a setuid bit stays: `no_new_privs` makes it harmless", and `wei plugin pack` said "the daemon takes the bits off"):
  the two disagreed. T1b takes them off in the rewrite (`& 0o1777`); `no_new_privs` stays what stops a setuid-root file that appears later, and the scenario proves it with a control.
- **`/dev/fuse` and `/dev/net/tun` are in the container** (Incus puts them in every container by default; they are not Incus devices of the instance, so "no device but root and
  the volumes" is still true). A plugin can open both; they give it nothing: `TUNSETIFF` and a FUSE `mount` are `EPERM`. Recorded, not closed.
- **The plugin sees every process of its container** (init, the agent with its job's command line); it can read `/sys/kernel`. Unchanged from T0.
- **A `dir` pool enforces neither the root's 512 MiB nor the volume's quota**: the gap above. Until T2's watchdog, `RLIMIT_FSIZE` is the only wall, and it is a wall for one file.
- **Destroying the last machine is not removing the environment**: the plugin's container stays (stopped) and so does its volume until `env_delete`; the scenario removes the
  environment for its third round (decision 4 says the same).
- **One real bug**: the setuid bit above, found while writing the scenario's shipped setuid-root file (the pack's message, the unit test's comment and the rewrite disagreed). It
  has its fix, its test and the scenario's check. No other bug was found: every other attempt failed in the way the design named, which is the point of the run.


## As built: the soft-limit watchdog (2026-12-28)

What T2's watchdog builds, where it is, and the decisions taken while building it. The owner's answers above (exact counts, the `statvfs()` guess, the dynamic interval, inotify as a
dirty signal) are built as they said; **every decision marked PROPOSED is the builder's and waits for the owner.**

### Where it is

| Part | Place |
|---|---|
| The counter and the watcher (nothing of the plugin service in it) | `internal/plugin/diskwatch/`: `walk_linux.go` (the walk), `inotify_linux.go` (the watches), `watcher.go` (the schedule, the guess, the state), `counter_linux.go` (`statfs`), `doc.go` (the types) |
| What the service does with it | `internal/plugin/disk.go`: starts a watcher when a third-party plugin runs on a pool with `disk_limit: not_enforced`, stops it on every way out of running, parks a plugin that an exact count found over (`error`, stopped, data kept) |
| The pool's folders | `engine.Plugger.PluginFolders`; Incus's: `<pool source>/containers/<instance>/rootfs` and `<pool source>/custom/default_<volume>`, built from the pool's `config.source` (`internal/engine/incusengine/plugin.go`); the fake's: folders of its data folder, listed in `<env>.<plugin>.folders` |
| Settings | `plugins.third_party.max_watches` (4096; -1 none) and `disk_walk_seconds` (30) |
| API, command line, web | `Plugin.disk` (`PluginDisk`, `PluginDiskFolder`, `PluginDiskOver`); `wei plugin status`; `DiskView` of the plugin card |
| Tests | the walker (`walk_linux_test.go`), the schedule with a fake clock and a fake `statvfs()` (`watcher_test.go`), the service (`internal/plugin/disk_test.go`), the folders of a pool (`TestAPluginsFoldersAreThePoolsOwn`); scenarios `plugin3p_disk_soft` (fake and podman) and `plugin3p_hostile_program` (podman) |

### What the walk does (each is a test)

- Opens the plugin's folder by its path (the one the daemon built), then goes **only by `openat` with `O_NOFOLLOW`** from the directory it holds, and decides on what it opened (`fstat` of the
  descriptor), not on what it saw by name: a directory swapped for a link between the listing and the open is refused (`TestWalkASwappedDirectoryIsNotFollowed`; taking `O_NOFOLLOW` out of the open makes it fail).
- Never follows a link (`TestWalkNeverFollowsALink`: the canary of T1b, 24 MiB, and a 3 MiB file behind links to it, to `/`, to `/proc/1/root`, loops and dangling links; the count has none of it and the canary is untouched);
  never crosses a mount (a different device, or a mount root: the test runs under `unshare -rm` with a tmpfs and a bind mount); counts a file with several links once (by device and inode, up to 1 048 576 of them; past it the
  rest are counted each time, which overstates); counts `st_blocks` × 512; stops at depth 400 (the count says it is incomplete) and at the time budget (the count says so, and a watched tree resumes where it stopped).
- Watches: one inotify instance per plugin, a watch for each directory **added before the directory is read** (no change slips between), through `/proc/self/fd/N` of the descriptor it holds (not through a path: **this
  is why `fsnotify` is not used**: it watches by path, which a plugin could redirect with a link in the window between the walk and the watch; it would also be one more dependency, so `make notices-check` is unchanged:
  `x/sys/unix` was already there). An event marks the directory and its parents dirty; a move marks both ends; a new directory gets its watch. A count re-reads only dirty directories.
  `IN_Q_OVERFLOW`, a refused watch (`ENOSPC`, the budget) or a failure to start makes the plugin **unwatched** until it is started again: full walks and the duty rule, and the status says so.

### Decisions (PROPOSED unless the owner already said)

1. **Each folder is judged on its own** (root 512 MiB, which counts the image too, as an enforcing pool would; each volume its quota). The status sums them for display. A plugin over one is over.
2. **The guess's baseline ratchets down**: it is the lowest use of the pool's file system seen since the last count, so other programs that free space can't make a later growth look smaller; the guess only overstates.
3. **The schedule**: a first count at once; then 15 s after a count that found change, doubling to 1 h while nothing changes; never sooner than 20 times the last count's duration (5 % of the time) and 1 s. "Change" is a growth
   of more than clamp(headroom/32, 64 KiB, 1 MiB). The 90 % rule fires when the guess **crosses** 90 % of a limit (not while it stays above: that would make every count call for the next); the half-headroom rule when the guessed growth since the count is at least half of what was left. An incomplete count is followed by the next at the duty floor.
4. **A count that is not complete acts only on what it did read**: if the lower bound is already over the limit it acts, otherwise it stays quiet and says "incomplete".
5. **An event brings a count forward** (found by the first full run of the fake suite: a plugin that wrote 96 MiB right after the scenario's "other program" freed 192 MiB on the same file system was not seen for the whole wait,
   because the pool's use did not grow). A watched tree that had an event since the last count is counted as soon as the 5 % rule allows; the guess's two rules stay for the plugins that are not watched.
   **Unwatched is for good until the plugin starts again**; the daemon does not try to watch again by itself.
6. **Settings**: `max_watches` -1 means none (every count walks everything; a computer where the daemon's user has no watches left behaves so by itself); `disk_walk_seconds` 1 to 3600.
7. **Not kept across a restart of the daemon**: it counts again when the plugin starts, and stops it again if it is still over. The change log has `over-disk-limit`.
8. **A pool whose folders the daemon can't see** (Incus is remote, the driver is not `dir`, the source is not an absolute folder): status `unavailable`, the plugin runs, one warning and one change-log line (`disk-limit`), retried every minute. This is a gap and the docs say it. A folder that is a link is refused, not followed.
9. **Turning the stopped plugin on again** clears the state; the first count stops it again when it is still over. Nothing deletes data.
10. **The review's fixed sentence** now says what the daemon does (`api.ReviewDiskSoft`).
11. **The fake engine** keeps the plugin's root and volumes as folders of its own data folder, so the scenarios run on the fake; `fake_plugin_folders(env, plugin)` (a builtin of the fake target) says where.

### What it does not see (open)

- Space of a file that was deleted while a process holds it open, and writes through a memory map that are not flushed yet. A count of `st_blocks` sees what the file system says.
- Inodes: a plugin can make a million empty files and the count of bytes grows by a little (the entries are counted and shown; no limit is kept on them; `max_image_entries` is for the image only).
- A plugin that is **unwatched** (past its watches, or after an overflow) is counted on the schedule and the guess only: if other programs free as much as the plugin writes in the same moments, the guess does not see it
  until the scheduled count (at most an hour while nothing changed; 15 s after one that found change).
- The time between two counts: a fast writer is stopped when the next count (brought forward by the guess) finds it; the scenario bounds it at 45 s on a real Incus; on the fake it took about a second.
- A restart of the daemon forgets that a plugin was stopped (decision 7).
- Hard-link overcount past 1 048 576 links, trees deeper than 400 levels and walks past the budget are incomplete counts (decision 4).

The T1b gap ("a `dir` pool enforces nothing, `RLIMIT_FSIZE` is the only wall") is closed by this: `plugin3p_hostile_program` no longer fills the volume (it would stop the plugin its later steps need), and `plugin3p_disk_soft` does, with
the canary's links in the volume.

### The owner's answer on T1's proposed decisions (2026-12-28)

"I'd follow the recommendations": T1's 12 proposed decisions are accepted as built.

## As built: T2, updates, pinned proposals and settings (2026-12-28)

What T2 builds: a package of an installed name is another **version**; an environment keeps running the one it accepted while a newer one is staged beside it; the diff is shown with what
widens marked; a rollback goes back without a new acceptance; a lower version and another publisher's claim are refused until said to be meant; `config.wei.plugins` can propose a
package by its digest; a manifest may declare typed settings. **Every decision marked PROPOSED is the builder's and waits for the owner.** T1's decision 1 ("an update is uninstall then
install") is replaced by decisions 1 to 9.

### Where it is

| Part | Place |
|---|---|
| API (types, codes, `PluginRef`, settings, diff) | `api/plugin_update.go`, `api/plugin.go` (`Plugin.update`, `previous`, `proposal_package`), `api/volume.go` (`validatePlugins`), `api/validate.go` (a `PluginRef` is a name or an object), `api/openapi.yaml` (`:update`, `:discard-update`, `:rollback`, `.../settings`) |
| Manifest: settings schema, the diff, versions | `internal/plugin/manifest/settings.go` (`CheckConfig`, `EffectiveSettings`, `KeepSettings`), `diff.go` (`Compare`, `CompareVersions`), `thirdparty.go` (`Doc.Settings`, `SandboxArgv(m, settings)`) |
| Several packages of one name | `internal/plugin/registry.go` (`ByPackage`, `Packages`, `RemovePackage`; `Get`/`List` say the package staged last) |
| Update, rollback, discard, settings | `internal/plugin/updates.go` (`Update`, `Rollback`, `DiscardUpdate`, `SetSettings`, `switchPackage`), `manage.go` (`view` shows the package the environment runs; `pluginForSet`; the pin check), `store.go` (`record.Update`, `record.Previous`, `proposals.Pins`) |
| Pinned proposals | `internal/plugin/proposals.go` (`CheckProposal`, `proposalPackageLocked`, `stubView`), `internal/rest/provision/plugins.go` (`pluginSpecErrors`; the update, rollback, settings and `CheckProposal` methods are on the one `Plugins` interface) |
| Settings reach the plugin | `cmd/wei-plugin/shim_linux.go` (`--setting NAME=VALUE`, `WEI_SETTING_<NAME>`), `cmd/wei-plugin/main.go` (`ServeEnv.Settings`), `internal/plugin/probe/probe.go` (`status` shows them) |
| Engine | `engine.PluginMake.Package`; the fake engine runs the code of the package the instance was made from |
| Command line | `internal/vagrantcli/cmd_plugin_update.go` (`plugin update`, `rollback`, `discard-update`, `settings`), `cmd_plugin.go` (`enable --package`, the cards of proposals) |
| Vagrantfile | `internal/vagrantfile/loader.rb` (`WeiProxy#names` reads names and `{name:, sha256:, url:}`), `types.go` (`WeiPlugin`) |
| Scenarios | `e2e/scenarios/plugin3p_update.star`, `plugin3p_vagrantfile.star` (fake, podman, host) |

### Decisions (PROPOSED unless the owner already said)

1. **Versions are packages of one name.** The registry holds every package of a third-party name; the name is the plugin, the digest is the package. A package whose name a built-in plugin has is still refused (`plugin_name_reserved`); the same bytes under another name `name_conflict` (`/as`). `GET /plugin-packages` lists each package; `Get(name)` is the package staged last (what an environment that has not turned the plugin on is offered).
2. **The environment's record names the package it runs** (`package`, as in T1). `view()` shows that package, never the newest. A staged update is `record.update {package, staged_at}`; the diff is computed again whenever it is shown, from the two packages, so a daemon restart or a changed policy cannot leave a stale one.
3. **Staging never refuses; applying does.** `POST .../:update` with no `accept` records the update and answers with the diff, `blocked` and the hash; the old package keeps running, nothing is made. With `accept` equal to the update's manifest hash it applies; a different hash is refused naming `/accept`. A staged update replaces the one staged before. The same package again is a no-op.
4. **Widening.** An update **widens** when any line of the diff gives the plugin more: a permission added, a limit raised, a volume added or made larger, an endpoint added for machines or an endpoint opened to a caller it was not open to (including `machine` and `mcp`), a larger request or answer, a higher rate or concurrency; **a lower version and a changed publisher claim are marked as widening too** (PROPOSED: they are what the person must mean, and they make the update wait). `needs_review` is true while a staged update widens, and `unaccepted_permissions` is the ids it would add. **Elevated** is by the class of the permissions added, as in the review. An update that does not widen is applied by a person with the confirmation of any other change; the elevated confirmation (the plugin's name typed, or the box) is the surface's, as in T1: the API takes the hash.
5. **Downgrade and "key change".** `version_lower` (`409`, `/version`, override `allow_downgrade`) when the update's semantic version is lower (`1.10.0` above `1.9.0`; a pre-release below its release; `+build` ignored); `publisher_changed` (`409`, `/publisher/name`, override `allow_publisher_change`) when the claimed publisher name differs. Both appear in `update.blocked` from staging; applying without the override is refused with the same code and field. **A key change is the publisher's claim changing** while signatures are T3 (`plugin.sig` is still refused); T3 makes it a check of a key. A new decision: the names of the overrides, and that a downgrade override does not do for a publisher change.
6. **Rollback** restores `record.previous {package, accepted, permissions, machines, disk_limit}`, which an update sets from what the plugin was accepted for, and clears it and any staged update. No new acceptance: the person accepted that package. The data is not rolled back (the volumes are the environment's and are not touched by either). One level only: a second update replaces the previous. The package is kept as long as it is `previous` or `update`: `Uninstall` refuses only a package an environment *runs* (`plugin_in_use`), and lets go of the others with a line in the change log.
7. **Settings.** Types `string` (`max_length` 1 to 1024), `int` (`min` and `max`, within 2^53), `bool`, `enum` (2 to 32 values of at most 64 characters, no space or control character); at most 16; names as plugin labels; `default` may be a YAML number or bool and is kept as text, and must satisfy the setting; title 60 and description 200 characters, as text; the manifest's own `settings` key is no longer forbidden, and a bound of another type or a stray field is refused naming `/settings/N/field`. The definitions are in the manifest hash (`setting_defs`, omitted for built-ins so their hashes are unchanged) and so in the diff. A value outside the schema, or a name not declared, is refused `400` naming `/config/NAME`. `PUT .../settings` replaces the set values; a setting not given is its default.
8. **Settings reach the program as `WEI_SETTING_<NAME>`** (upper case, hyphens as underscores; every declared one is always set, to the value or the default), through the shim's `--setting NAME=VALUE`, which refuses a malformed name and sets nothing else; the daemon computes the effective value and the shim does not know the schema. A change starts the plugin again (the container is not remade). An update keeps the values that still fit and drops the rest (the default applies), with the dropped names in the change log. Built-in plugins have none: `settings` of one is refused naming `/config`.
9. **Pinned proposals.** `config.wei.plugins` entries are a name or `{name, sha256, url?}`: unknown fields are refused naming `/plugins/N/FIELD`, a name alone for a third party names `/plugins/N`, a built-in with a digest `/plugins/N/sha256`, a name a third party may not have `/plugins/N/name`, `url` is `https`, at most 200 characters and **never fetched**; mode `off` refuses an entry with a digest (`third_party_disabled`). The pin is kept per environment and plugin (`proposals.pins`); a changed pin forgets a decline. `proposal_package.state` is `missing` (the daemon has no such file: a stub card, nothing is fetched), `ready` or `other_build` (on from another digest; declining is allowed, nothing is switched). **Turning the plugin on with another digest than the pin is refused `digest_mismatch`, naming `/package`, with both digests**, while the proposal stands; an update is allowed (it is a person moving a plugin that is on).
10. **Audit.** `update-stage`, `update` (from and to, version, claimed publisher, the widening lines), `update-discard`, `rollback`, `settings`, and `refuse` for each refused update, each with the digests (12 hex).
11. **Surfaces.** `wei plugin update NAME FILE|--package DIGEST` prints the diff (`!` and `!!`), asks (typed name when elevated and widening), and refuses a blocked update before sending it, naming the override; with no name, or a name no plugin has, `plugin update` answers as Vagrant's does. `rollback`, `discard-update`, `settings [--set N=V] [--reset N]`, and `enable --package DIGEST` for a name that has several packages; `plugin uninstall NAME` refuses a name that has several (give the digest). The web UI: the card's update section, rollback, a settings form with a control of each type, the cards of proposals.

### A bug found on the way

`wei plugin enable ... --machines all` sent `"names": null`, which the daemon refused naming `/machines/names`. T1 had no test that went through the daemon with `all`. Fixed in `parseMachines` (an empty list); `TestPluginUpdateRollbackAndSettings` goes through the daemon with `--machines all`.

### Not built in T2 (open)

- A key or a signature: the publisher is still a claim (T3).
- A second level of rollback, and a rollback of data.
- A web address for a pin is shown and never used; "install from the pin's address" is T3 (with `url_allow`).
- The elevated confirmation of an update is the surface's, not the API's (as for enabling in T1).

### T2 leftovers, closed (2026-12-28)

- **The tray card of a proposal** (`web/src/components/MachineRequests.tsx`, `proposalCardWords` in `web/src/lib/plugins.ts`) says what is true for each `package.state`: `missing` (not installed;
  nothing is fetched; where to get the file is the project's business; `wei plugin install FILE` or Add plugin; the pin's digest and address are shown as text), `ready` (installed, off until reviewed and
  turned on) and `other_build` (the plugin is on, nothing changes by itself, turning on from the Vagrantfile's build needs the pinned digest). Only a card with no package says "It is off, and it stays
  off". The primary button says "Review what it requires" only where there is something to review; otherwise it opens the Plugins tab. The announcement follows the state.
- **Settings an update drops** are listed before the update is accepted: `PluginUpdate.dropped_settings` (always a list; the names of what a person set that the new package no longer declares or whose
  value no longer fits, from the same `KeepSettings` that drops them on applying). **Names only.** A settings value is plain text a person typed: the design gives a plugin no secret in T2 ("A
  secret": none is given to it), but a `string` setting can hold anything, so no surface that shows an update shows a value (the plugin's own `config` is a different field, the card of settings, and is
  unchanged). The web update card, `wei plugin update` (a line before the question) and the change log (as before) name them.
- **One interface**: `PluginUpdates` is gone; `Update`, `DiscardUpdate`, `Rollback`, `SetSettings` and `CheckProposal` are on `provision.Plugins` and on its test stand-in. The "this daemon has no
  third-party plugins" answer of the type assertion is gone with it (a daemon with the plugin service has them). No behaviour change.

## As built: T3, addresses, signatures and the trust list (2026-12-29)

### Where it is

| What | Where |
|---|---|
| SSHSIG envelope: parse, verify (Ed25519, sha256/sha512, namespace `wei-plugin`), armor; fuzzed (`FuzzParse`, `FuzzParseKey`); tested against `ssh-keygen -Y sign` and `-Y verify` | `internal/plugin/sshsig` |
| The signed payload and `plugin.sig` in a package (`PayloadOf`, `WithSignature`); `plugin.sig` allowed by the reader (T1 refused it) | `internal/plugin/pkgfile` (`sign.go`, `read.go`) |
| `Signature`/`Signer` of a package, the policy `Admit`, update continuity by key (a leaf, so the CLI can use it) | `internal/plugin/manifest` (`signature.go`, `policy.go`, `diff.go`) |
| url_allow patterns (host forms, port, path with `**`; dot segments and encoded slashes match nothing); fuzzed `FuzzMatch` | `internal/plugin/urlpattern` |
| The daemon's fetch: https only, <= 3 redirects each re-checked against the list, 60 s, size cap, 200 only, no proxy, no compression; the digest checked while the bytes arrive | `internal/plugin/fetch` |
| The address check: the same `egress.Refuser` and `egress.Dialer` as the machines' egress (`egress.NewFetchDialer`), every resolved address checked at connect time | `internal/egress/dial.go` |
| Trust list (`<state>/plugin-trust.json`), admission, staging with signature, `FetchPackage` | `internal/plugin/signing.go`, `packages.go`, `updates.go`, `manage.go` |
| API: `POST /plugin-packages/:fetch`, `GET/POST /plugin-trust`, `DELETE /plugin-trust/{id}`; `PackageSignature`, `PluginSource.signature`/`signed_by`, `PluginUpdate.signature` | `api/openapi.yaml`, `api/plugin_sign.go`, `internal/rest/provision/plugins.go` |
| CLI: `wei plugin install URL [--follow] [--daemon-fetch]`, `trust list|add|remove`, `payload`, `sign`; the review's signature lines | `internal/vagrantcli/cmd_plugin_sign.go`, `cmd_plugin_pkg.go`, `cmd_plugin_update.go` |
| Web: the signer on each card, in the review and in the update; **Add plugin... from an address**; **Trusted publishers** | `web/src/components/PluginTrust.tsx`, `PluginPackages.tsx`, `PluginUpdate.tsx`, `PluginSource.tsx`, `web/src/lib/plugins.ts` |
| Scenarios and builtins: `plugin3p_signing`; `plugin_key`, `plugin_sign`, `origin_file` | `e2e/scenarios/`, `internal/e2e/builtins_plugin3p.go`, `builtins_egress.go` |

### Decisions (PROPOSED unless the owner already said)

1. **The signed payload is a text of digests, not the package bytes.** A signature inside a package can't cover its own hash, so what is signed is `wei-plugin-package 1\n` and a line `NAME sha256:HEX\n` for every file but `plugin.sig`, sorted by name (`wei plugin payload FILE` prints it). The publisher signs it with `ssh-keygen -Y sign -n wei-plugin`; `wei plugin sign` verifies before it writes. A signed package is a different file (a different digest) from the unsigned one.
2. **Ed25519 only, `sha256` or `sha512` as the SSHSIG hash.** Other key types, options on a key line and more than one line are refused naming `/key` (trust list) or `/plugin.sig`. The key's identity is the SHA-256 of its wire form; the fingerprint is `SHA256:...` as `ssh-keygen -l` prints it.
3. **Three signature states**: `none`, `unknown` (verifies, key not on the list) and `trusted`. `unknown` counts as unsigned for every policy decision and is shown as text with the key's comment; `signed_by` of a plugin is set only for trusted keys. No trust on first use; a package never brings a key into the list.
4. **Continuity by key, strict.** The package that runs signed by key K: an update signed by K may change the claim (the key is the identity; the diff line is not widening); an update signed by another key or by none is a widening line plus a **blocked** `publisher_changed` naming `/plugin.sig` (override `allow_publisher_change`, the same flag as for the claim). When neither package is signed the T2 claim rule stays. Listing a key later does not switch a running plugin to the key rule: only a package that was signed when accepted has a key to keep.
5. **Policy.** `require_signature` admits only trusted keys (`signature_required`, `signature_unknown`, both `403` naming `/plugin.sig`); `mode: allowlist` admits a listed digest (`allow: ["sha256:HEX"]`) or a trusted signer, and when `allow` has `key:SHA256:...` entries only those keys count (a narrowing, so an administrator can trust the list for a person's own checks but admit only one publisher). The configuration refuses `sha256:` entries together with `require_signature` (a digest is not a signature). A policy that no longer admits the package of a running plugin **parks** it with a reason that starts *the daemon's policy no longer lets this package in*; the same sweep that handled `mode: off` does it.
6. **`sources` defaults to `[file, url]`, and `url` is inert without `url_allow`.** T1 had `[file]` as the only value; now both are accepted and an empty `url_allow` fetches nothing (`source_refused` naming `/url`).
7. **The daemon's fetch reuses the egress address check**, with the test seam of the `egress_test` build (the seam's origins file maps names to local listeners and carries the roots; the fetcher asks for the roots at each fetch, because a scenario's origins come after the daemon started: a bug the scenario found, with `TestTheRootsAreAskedAtEachFetch`). A refused address is `address_refused` (403, `/url`); an unreachable or unverifiable one is `fetch_failed` (502). The digest is required for a fetch.
8. **The command line's own download** is separate from the daemon's and does not use `url_allow` or the egress check: it runs on the person's computer, as `curl` would. It is https only, refuses userinfo and a fragment, wants `--sha256`, follows at most 3 redirects and none to another host:port without `--follow`, and never prints the address in an error.
9. **API shapes**: `POST /plugin-packages/:fetch {url, sha256, as}` (`201`, `200` for bytes the daemon has); `GET/POST /plugin-trust {name, key}`, `DELETE /plugin-trust/{id}`; `trust_key_unknown` `404`, `trust_key_exists` `409`, `trust_list_full` `409` (64 keys), all person-only.
10. **The trust list's file is the daemon's, a person's to change**; removing a key does not stop a plugin by itself, the update rule and the policy do.

### What was tested, and how

- `sshsig`: `sshsig` verifies what `ssh-keygen -Y sign` wrote (checked-in samples and signatures made by the installed OpenSSH 9.6p1 during the test; both hashes, a wrong namespace refused) and `ssh-keygen -Y verify` accepts what `sshsig` writes; fuzzed 30 s each (parse of an envelope and of a key line) under a memory cap.
- `internal/plugin` (`signing_test.go`): trust list, signed and unknown packages, every invalid shape (tampered, wrong namespace, ECDSA, garbage), `require_signature`, allowlist by digest and by key, narrowing parks a running plugin, continuity by key and by claim, the daemon's fetch (staged by digest, a swapped file kept nowhere, private ranges, too large, no fetcher).
- `internal/plugin/fetch`: redirects, size, status, encoding, slow servers, a certificate that does not verify, a resolver that rebinds (the second answer is not followed), the real dialer refuses the loopback.
- CLI (`cmd_plugin_sign_test.go`, real `ssh-keygen`): install from an address, the daemon-fetch refusals, sign and trust and the reviews, `require_signature`, continuity.
- Web: vitest (`plugin-signing.test.tsx`) and Playwright (`plugins.spec.ts`, "who signed a package, the trust list and addresses"), with the mock server mirroring the daemon.
- Scenario `plugin3p_signing` (fake and podman): the states, the trust list's refusals naming the field, bad signatures, continuity by key (same key, another key, none, with the override), `require_signature`, allowlist, the fetch (digest pinned, swapped file, off-list address, a redirect off the list or to `http` or to a private address, too large, `sources` and `mode` off) with no connection to what was refused, and, off the fake engine, a running plugin parked by a narrowing policy.

### Not proven / open

- DNS rebinding and a slow-loris server are tested at the unit level against a fake resolver and server; the scenario does not repeat them.
- SSHSIG interoperability was checked against OpenSSH 9.6p1 only, and with Ed25519 keys made by `ssh-keygen`; a key held in an agent or a hardware key (`sk-ssh-ed25519`) is refused, not tested.
- No revocation, expiry or rotation protocol: a publisher who loses a key tells people, who take it off their lists.
- The `file` source cannot be forbidden per person: `sources` is the daemon's.
- A web UI screenshot for the trust list and the address mode is not in `docs/images`.

### The owner's answer on the watchdog's, T2's and T3's proposed decisions (2026-12-29)

"I'd follow the recommendations": the soft-limit watchdog's 11 proposed decisions (and inotify through `x/sys/unix` rather than `fsnotify`), T2's 11 and T3's 10 are accepted as built.
