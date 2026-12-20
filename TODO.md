# To do

Open work, most useful first within each section. Check an item against the code
before you start: it may be out of date. When something is finished, remove it
here, and add an entry to [JOURNAL.md](JOURNAL.md) if it taught us anything.

Last checked against the code: 2026-12-21.

## Add a machine to an environment (built 2027-01-01, [design](.agents/docs/design/add-machine.md))

- [x] 2027-01-01: `POST /environments/{env}/:add-machine`, **Add a machine...** on the environment's page (a new dialog; off with its reason for a Vagrantfile's
  environment), `wei env add-machine`, `e2e/scenarios/box_add_machine.star`. Decisions taken by default (the owner gave the button and the new dialog).
- [x] 2027-01-01: `LaunchDialog.tsx` uses `web/src/components/LaunchOptions.tsx` (`createLaunchOptions`, `LaunchOptionSections`; the Plugins group is passed in as `afterNetwork`): the
  copy is gone (988 to about 440 lines), the vitest and Playwright launch tests pass unchanged.
- [ ] The Add a machine dialog does not offer to turn a plugin on that the environment does not have (only the lists of those that are on); the machine
  page has no add button; the screenshots in `docs/images/web-ui` do not show the new dialog.
- [ ] The mock server checks the shape of `plugin_machines` only and does not change a plugin's list.

## Plugins at machine creation (built 2026-12-31, [design](.agents/docs/design/launch-plugins.md))

- [x] 2026-12-31: `plugins` in the launch request, `GET /plugins/shipped`, the launch dialog's Plugins group, `wei up --enable-plugin`, for the
  plugins that ship with the daemon; all or nothing, before the machine starts. Decisions taken by default (the owner was not asked).
- [x] 2026-12-31: a launched environment with a plugin on, or a plugin's data, is no longer forgotten when its last machine is destroyed
  (`Options.KeepsLaunched`, set by the daemon from `plugin.Service.HasPlugins` and `volumes.Service.HasPluginData`; the fake engine has the same
  `SetKeepsLaunched`): it stays with no machine created until Remove environment / `wei env remove`, which stops the plugins and deletes their data.
  The Destroy dialog and `wei destroy` say so; `box_plugin` no longer needs `pdisable(delete_data)`. A launched environment with no plugin is
  forgotten as before. Open: Remove environment's dialog names a plugin's data only when its volume exists (a plugin on with no volume is stopped but not named).
- [ ] Third-party plugins in the launch dialog and in `wei up` (the API takes them already): needs the review, the elevated confirmation, the typed
  name and the machine scope of the Plugins tab in one shared component, not a second copy.
- [x] 2027-01-01: boxes suggest plugins ([design](.agents/docs/design/box-plugin-suggestions.md)): `suggested_plugins` on a box, `POST /boxes` and
  `PUT /boxes/{id}/suggested-plugins`, `suggested_plugins:` in a catalog entry (no shipped entry sets it), Add a box, the box's row and page,
  the launch dialog opens with them ticked, `wei box add --suggest-plugin`, `wei box plugins`. Decisions taken by default (2027-01-01); the
  owner chose "a box suggests, nothing is turned on by it". Open: back to the entry's list for a catalog box; third-party names (with the item above).

## Registry plugin: an environment's own OCI registry (planned 2026-12-23)

- [ ] Phase 1 after Gossip's phase 1 (the plugin mechanism). Decided 2026-12-23: zot, plain HTTP on the guest's loopback,
  shared by the environment's machines, the daemon signs for guests (Cosign and Notation plugins in the guest), upstream
  credentials in the daemon, one cache per environment, signing over our own `sign/1` protocol, repository ownership as an
  unenforced contract, the port documented (`5000`). No questions left.

## Volumes shared by chosen machines, and config and secret stores (started 2026-12-23)

- Decided 2026-12-23: a volume lives with the environment; two mechanisms under one name (`shared`: an Incus custom volume
  attached to members, ro or rw each; `config`/`secret`: files the daemon holds and the agent projects, atomic updates, secrets
  on tmpfs and write-only from the host); writers: a person, the Vagrantfile (no secret values), plugins, rw members.
- Added 2026-12-23: dynamic mounts initiated by guest agents (`wei-agent volume mount`), decided by the daemon.
- [x] Design (`.agents/docs/design/volumes.md`) and phase 1: model, API, CLI (`wei volume`), Vagrantfile (`i.volume`), the
  `shared` kind on Incus custom volumes (no `security.shifted`: idmapped mounts are missing in the podman harness), the daemon
  side of dynamic mounts (membership is the permission, remembered per machine, audited, limits); podman `volumes_shared`.
- [x] Phase 2 (2026-12-23): `config` and `secret` projection (`volumes/1`, tmpfs, atomic `..data` swap, `volumes-secrets.json`
  0600, write-only values), `wei-agent volume list|mount|unmount` (root-only socket), the web view (environment page; the
  machine's Settings tab); podman `volumes_projection`, `volumes_files`.
- [x] File names of `config`/`secret` volumes are any ordinary name (2026-12-25, the owner): `api/volumekey.go` (NFC, 255 bytes,
  no `/ \`, control or format characters, Windows-reserved characters and device names, no leading dot, case-fold collisions
  refused); podman `volumes_files` passes with Japanese names. Unproven: a real Windows machine.
- [ ] Volumes follow-ups: the non-member request card (`volumes.ask_nonmembers`, open question 1); Windows members of `shared`;
  a real Windows run of projection (ACL'd folder, no tmpfs); maybe allow `/etc`, `/run` for projected kinds; `max_total_bytes`;
  snapshots; an incusengine test with the incustest world; a docs screenshot of the Volumes section.
- [ ] Unproven: VM members, the quota fallback on a pool that refuses `size` (its trigger is a guessed error text), the real "volume
  in use" message. `wei volume` has no resize though the API takes `size_bytes`.
- [x] The owner's answers to open questions 1-6 (2026-12-24, in the design's "Decided" section): request cards off by default;
  Windows members of `shared`; keep undeclared volumes; snapshots later with plugins; `volumes.max_total_bytes`; an
  environment-level `config.volume` in the Vagrantfile.
- [x] 2026-12-25, phase 3: request cards (`volumes.ask_nonmembers`, `wei volume request`, the tray), Windows members of `shared`
  (virtiofs at `C:\ProgramData\wei\volumes\NAME`; fakes only), `volumes.max_total_bytes` (a meter on the Volumes tab), root-level
  `config.volume`, and removing an environment (`DELETE ?volumes=keep|delete`, `wei env remove`, "Remove environment..." with
  kept volumes listed on the Overview). Fixed on podman: a once-allowed member outlived `halt` and `up`.
- [ ] Windows shared volumes and `config.volume` members on a real Windows VM; request cards on a real VM (virtiofs).
- [x] 2026-12-25, phase 4: snapshots (`wei volume snapshot save|list|restore|delete`; shared on Incus volume snapshots, config as
  daemon copies), a start identity that ends once-grants after a restart the daemon missed, `wei volume resize`, incustest tests,
  six screenshots. Podman `volumes_snapshots` passes.
- Decided 2026-12-26 (the owner, phase 4's 8 decisions; volumes.md, "The owner's answers on phase 4").
- [x] 2026-12-26, phase 5: snapshots count in `volumes.max_total_bytes` at their volume's size (Incus reports no per-snapshot
  use on any pool); `wei volume export|import` (shared: Incus backup tarball; config: `wei-volume/1`; secret refused; kept
  volumes export), archives scanned as untrusted; an agent without a start identity is too old. Real-Incus bug fixed: a direct
  backup must not carry a name. Podman `volumes_export` passes.
- [x] 2026-12-26 (the owner's answers on phase 5): `wei volume import` takes xz and zstd tarballs as well as gzip and plain tar
  (pure-Go decoders with explicit memory bounds; Incus is handed gzip); bzip2, zip and 7z refused by name; the spool (the whole
  archive under `<state>/volume-import`, up to the 8 GiB upload limit) and the formats are in docs/volumes.md.
- [x] 2026-12-26 (the owner's decision 10): the web UI's Export is a download link with a daemon-made token (`POST
  .../volumes/V/:export-token`, 60 s, single use, one volume; `GET .../export?token=`), in every browser; the page holds nothing
  and `showSaveFilePicker` is gone (so is the "empty file left when the daemon refuses" leftover below). The import request names
  xz and zstd types in the OpenAPI document and the handler takes them. Not yet run in a real browser against a real `weid`
  (Playwright runs on the mock): see the Playwright note in volumes.md, "As built: the export token".
- [ ] Phase 5 leftovers: rerun the full vitest and the three volume Playwright specs, and the six volume podman scenarios, after
  the last fixes; check `TestAnAgentThatSaysNoStartIsTooOld` fails without the change; export/import on btrfs/zfs/lvm and over a
  few GiB; resize in the web UI; measured snapshot use
  if Incus ever exposes it; review phase 5's proposed decisions (volumes.md): accepted 2026-12-27, with the export token's.
- [ ] Unproven: restore on btrfs/zfs/lvm and on VMs; the shrink refusal on a pool that reports use (a `dir` pool reports none);
  the Windows start identity on a real machine. Plugin "once" grants can reuse `memberRec.Boot`/`endOnceGrants`.

## Certificates: an environment's own certificate manager, with egress inspection (planned 2026-12-23)

- Decided 2026-12-23: inspection requires the `certs` plugin; the plugin mechanism is built first (before Gossip) with `certs`
  as its first user; the plugin holds the keys, one CA per environment.
- Decided 2026-12-25 (the owner): a plugin's data is a volume of the environment; first-party plugins only for now; a generic
  relay first.
- [x] 2026-12-25, phase 0: `.agents/docs/design/plugins.md`; the generic relay (`relay/1`, `internal/relay`, agent
  `/v1/relays/{name}`); the service contract (`internal/service`, a hub that contains panics); introspection's MCP endpoint is the
  relay `mcp` (`mcp/1` and `DialMCPControl` removed; an older agent is "too old"). Podman `introspect_basic` passes.
- Decided 2026-12-25 (the owner): plugins.md's 5 open questions, as recommended (fail closed; the key rule; `<env>.wei.internal`;
  Gossip before the registry; the API on a loopback port).
- [x] 2026-12-26, phase 1: the plugin mechanism (`internal/plugin`: manifest, supervision, dispatcher, callback relay;
  `cmd/wei-plugin` embedded; a NIC-less container never counted as a machine), `certs` as a stub, `plugin:*` volumes kept with
  the environment, `wei plugin list|status|enable|disable|call`, `wei-agent plugin call|connect`, the Plugins tab, docs; five
  `plugin_*` scenarios pass on fake and podman.
- Decided 2026-12-26 (the owner): the stub's test endpoints stay in the shipped `certs` for now.
- [x] 2026-12-26: the Volumes tab deletes a disabled plugin's data too (the owner: both tabs).
- [x] 2026-12-26: the crash back-off and circuit breaker are configurable (`plugins.restart.initial_seconds`, `max_seconds`,
  `max_fast_failures`, `fast_seconds`; daemon-wide; 0 is the default; no "never trip").
- [x] Owner (accepted 2026-12-27): phase 1's proposed decisions (plugins.md, "As built: phase 1").
- [x] 2026-12-26, plugins phase 1b (the owner's answers): a health probe (the manifest names a health endpoint; probed at start, every 10 s and on
  demand; last answer and 50 changes in memory; `wei plugin status --probe`; web card), permissions (listed in the manifest, accepted on enable,
  stored with the record, enforced at run time), `config.wei.plugins` as a proposal (confirm = enable, `wei plugin decline`, tray card, replay at
  start), volumes named `wei-plugin-<name>` (no migration). `plugin_health`, `plugin_proposal`, `certs_health` scenarios.
- [ ] Owner: phase 1b's proposed decisions (plugins.md, "As built: phase 1b"). Accepted 2026-12-27: health never affects the inspection gate; the
  history ring is in memory only; an old `plugin-<name>` volume is not adopted. Accepted 2026-12-27: turning a listed plugin off counts as declining. No diagnostics bundle
  exists in the daemon to add health to. `docs/images/web-ui/environment-plugins.png` is from before the permissions and health sections.
- [x] 2026-12-26, `certs` phase 2: the plugin's root and inspection issuer (`internal/certauth`, `internal/plugin/certs`), leaves
  through the plugin with a daemon cache, inspect rules refused without the plugin (`plugin_off`), fail closed
  (`inspection_down`), `egress-ca.json` migrated and removed, the issuance log, anchors, pins and the upstream card, trust
  coverage, `wei certs`, the Certificates section. The stub's test endpoints moved to a test-only `probe` plugin. Podman
  `certs_inspect`, `certs_failclosed`, `certs_trust` and the egress-inspection and `plugin_*` scenarios pass.
- [x] Owner (2026-12-27: the wait a setting, 30 s default; cached leaves used while the plugin is down, per-environment opt-out; offer to turn on certs where an inspect rule is refused, never propose inspect rules; built 2026-12-28: `egress.inspect_wait_seconds`, `wei certs outage`, `PUT .../egress/inspection`, the Turn on certs button): certs phase 2's 3 questions (wait up to 20 s while the plugin starts, or refuse at once; no cached leaf while the
  plugin is down; whether enabling certs offers to turn on inspect rules) and its proposed numbers (cert-manager-plugin.md,
  "As built: phase 2").
- [ ] certs phase 2 leftovers: Windows trust coverage and the store install; a JDK `keytool` run; regenerate
  `environment-network.png`; the full Playwright suite after the last web edit.
- [x] 2026-12-26, `certs` phase 3: client certificates upstream (import only): `client_cert` on an inspect rule, the daemon-held
  write-only store, `wei certs client`, `--client-cert`, the Client certificates card and the rule form's picker, the Vagrantfile's
  `client_cert` (key material refused), `client_cert_missing`, the scenario `certs_client` (fake, podman).
- [x] Owner (accepted 2026-12-27): certs phase 3's proposed decisions (cert-manager-plugin.md, "As built: phase 3": import only; PEM chain and
  unencrypted key only, PKCS#12 and encrypted keys refused; caps 24 KiB, 8 KiB and 32 per environment; environment scope; a spec rule
  that names a missing certificate is kept and refused at connection time; removal of one in use needs force; one `client_cert` audit
  line per certificate, host and day; a 14-day expiry warning).
- [ ] certs phase 3 leftovers: enrolment and renewal (EST, or ACME if it is ever built); a line in the plugin's issuance log for client use;
  `environment-network.png` shows the new card (regenerate with `make docs-screenshots` style flow); a Windows machine and a real
  upstream (not an httptest or harness server) with a client certificate; PKCS#11 or an agent-held key.
- [x] 2026-12-27, `certs` phase 4: the machines' own certificates (second, name-constrained issuer; grants; `wei-agent cert`; DNS for
  the zone; `wei certs grant|issue|list|revoke|policy`; the web section and the machine's card; the Vagrantfile's `certificates` as a
  proposal). Scenarios `certs_internal` (fake, podman) and `certs_internal_zone` (podman).
- [x] Owner (2026-12-27: lifetimes, polling and files accepted; zone DNS only in transparent mode not yet answered): certs phase 4's proposed decisions (cert-manager-plugin.md, "As built: phase 4": grants in the plugin's volume and always
  needed by the agent; the Vagrantfile only proposes; lifetime policy 1-90 days, 7 by default; no CRL, the agent polls every 30 s and
  removes revoked files without reloading; renewal at 2/3; files in `/run/wei-agent/certs/NAME`; zone DNS only in the transparent mode,
  hosts file and `no_proxy` otherwise; the root also goes in when the environment has grants; `MaxEndpoints` 24).
- [ ] certs phase 4 leftovers: a tray card for proposals (they are in the Certificates section); Windows `cert`; the root for a `via none`
  machine; names that are aliases or subdomains with the proxy; the docs screenshots of the new parts.
- [x] Gossip G0, a plugin image from a catalogue box (2026-12-27; gossip.md "As built: G0"): manifest `image`, catalogue `plugin_image`, the checker
  and the self-test, program push at every start, pinning with `needs_review`, `image_unavailable`, the `image` health check, `wei/gossip-image`, the
  test plugin `probebox`, scenarios `plugin_box_image` and `plugin_box_container`.
- [x] Owner (accepted 2026-12-27): G0's proposed decisions (gossip.md "As built: G0": entry names with a hyphen; the fingerprint pinned beside the manifest hash, not in it; a changed box
  blocks the next start, not a running plugin; disabling forgets the pin; the program's drop to `wei-plugin` is G1's; the self-test after the push).
- [x] 2026-12-27, Gossip G1: the plugin, the HTTPS repository (`/me.git`, `/all.git`, `gossip.<zone>:8418`), `certs.issue-service`, the drop to
  `wei-plugin`, `wei gossip status|log|diff`, `wei-agent gossip setup|push|fetch|status`, reserved names; relay half-close and adopt-path callback
  fixes. Owner: G1's proposed decisions accepted 2026-12-28; to build with G2: a rate limit on a machine's `sync`, and "Turn on certs too" when Gossip is turned on with `certs` off (built 2026-12-28: the web dialog's notice and button, `wei plugin enable gossip` with the question and `--with-certs`). Open: a Vagrantfile key for the port; `sync` has no CLI; Windows machines
  have no relays, so no Gossip.
- [x] 2026-12-28, Gossip G2, the shared mount (gossip.md "As built: G2"): volume templates and the daemon's member rule (`export` ro, `inbox` rw), `gossip: {transport: mount}` in the spec and the Vagrantfile,
  the refusal for VMs and long names, bundle intake and the export repository, `wei-agent gossip push|fetch|setup|status` in mount mode, the rate limit on `sync`; `gossip_mount` (podman) passes. Owner: G2's 12 proposed decisions
  accepted 2026-12-28, with 12 changed: a file refused once is remembered and skipped, so junk no longer holds later bundles back (built 2026-12-28: up to 256 refusals a machine, kept over a restart, listed by `wei gossip status`). Open: a Windows machine and a VM can't have the mount.
- [x] 2026-12-29, Gossip G3, gathering and notes (gossip.md "As built: G3"): the spec's `gather`, `paths` and `notes` (and the Vagrantfile's), the agent's snapshots in its own repositories (the tree's index, stash and
  branches untouched), `wei-agent gossip gather` (the end-of-turn hook) and the `interval` loop, notes found by name and left out of the code, `wei/notes` composed by the plugin, `private` hidden from `/all.git`, the export
  and other machines' views, the callback `gossip.machine-config`; scenarios `gossip_snapshot` and `gossip_notes`. PROPOSED decisions (12) are in the design doc, for the owner. Open: `gather: provision` (refused), a real box's
  `interval` loop as root, a huge first push, the web section and MCP tools (G6).
- [x] 2026-12-29, Gossip G4, remotes, fetch and the policy (gossip.md "As built: G4"): the remote list and API, the policy engine, Vagrantfile proposals with the loosening rule, fetch into `upstream` through the plugin's egress with the header added by the daemon, `wei gossip remote|fetch`. Not built: pushing (G5); the policy's `check` is a dry run only. Open: a machine's own fetch does not prune. (The receive-pack discovery point was closed by G5.)
- [x] 2026-12-30, Gossip G5, pushing out, signing and the audit (gossip.md "As built: G5"): `wei gossip push|pushes|approve|decline`, the policy decides (a rule lets it go, a card waits, a denial is refused and logged), `resign` and `squash` made in the plugin and signed by the daemon's own SSH agent through the callback `sign.sshsig` (no key, no token in the container), `Rule.Queries` so the remote's rule carries `git-receive-pack` only while a push goes, the audit lines, the rate, a committer on the remote. Open (G6): the web section and the card in the tray, MCP tools that show the cards, a push asked for by a machine, machines' labels in the policy, a real Git host.
- [x] 2026-12-30, Gossip G6, the web section, MCP tools and docs (gossip.md "As built: G6"): the Gossip tab of the environment page (branches, history, remotes with the rule editor and the policy dry run, proposals, the pushes' history), the push card in the requests tray (flags by file and kind), the push dialog; plugin MCP tools (`mcp` in a first-party manifest, a second introspection provider and table; `gossip_status|branches|log|diff` in the group `gossip`, `gossip_sync` in `gossip-sync`); the agent's view of other machines' private notes closed; `docs/gossip.md`, two pictures. Open: an overview event `gossip` for the tray instead of polling; `gossip_mcp` on podman and host; a real client listing the tools.
- [x] 2027-01-01, Gossip's endpoints in the guide and the product (owner's report: the guide did not say what a person connects to): `docs/gossip.md` "Endpoints" (a person has no Git URL, by design; who reaches it from where, with the `shop` example, the port setting), `GossipStatus.me_url|all_url|port` from the daemon's `Wei-Relay-Port` header, the URLs in the first lines of `wei gossip`, on the web card (copyable) and in `wei-agent gossip setup`. Open: no `wei`/web way to set the plugin's `port` (API only).
- [ ] Next: Gossip G7 (the third-party design is decided, 2026-12-28); then the registry.
- [x] 2026-12-29, plugin egress (G4's first step, and T4's `egress:` row; plugin-egress.md "As built"): the subject `plugin:<name>`, the declared set, daemon rules and write-only credentials, the listen-only agent (`egress-listen/1`), API, CLI, web, health check `egress`; `plugin_egress_basic`. Third-party plugins stay "not yet" (T4). Open: a muted plugin has no Unmute route.
- [x] 2026-12-27, third-party plugin design written: `.agents/docs/design/third-party-plugins.md` (package, sandbox, names, permissions, integrity, phases T0 to T5, 14 questions). Nothing built.
  - [x] Owner: its 14 open questions: all as recommended (2026-12-28).
  - [x] T0 spikes done 2026-12-28 (podman, `dir` pool): the sandbox, the shim, the image rewrite and the limits are measured (design: "Measured in T0"; journal). Changed, PROPOSED: `security.idmap.size=8192` and uid 1000; `limits.cpu.allowance`; the rewrite must make the agent's folders root's (found: a plugin could take the container's root); disk limits are not enforced on `dir`. Question 15 answered 2026-12-28: on a pool that can't enforce, the limit is soft, kept by the daemon (an exact count now and then, the `statvfs()` difference as the guess in between; details PROPOSED in the design). The soft limit's details and T0's changes accepted 2026-12-28. Open: `btrfs`/`zfs` not possible on podman, so a quota-capable pool still needs `--target host`.
  - [ ] Next: T1 (local file, narrow permissions, the image rewrite as a streaming sibling of `box.SanitizeImage`, `wei plugin pack|lint|inspect`, authors' guide); building since 2026-12-28.
  - [x] T1 built 2026-12-28 (design: "As built: T1"): the package reader and limits (fuzzed), the manifest as data and the third-party table, the store and `POST /plugin-packages`, the streaming rewrite and import, the shim's `run` mode, the dynamic registry, `PluginView.source`, the review and `machines` scope, `plugins.third_party.mode`, `wei plugin install|inspect|packages|uninstall|pack`, the web card with the badge, `docs/plugin-authors.md`, audit lines; the 7 `plugin3p_*` scenarios pass on podman. The owner accepted its 12 proposed decisions (2026-12-28).
  - [x] T1b built 2026-12-28 (design: "As built: T1b"): a hostile mode of the test program and `plugin3p_hostile_program` and `plugin3p_hostile_program_volume` on podman: fork and thread bombs, memory, one big file, root and volume fill (a `dir` pool did not stop it: closed by the T2 watchdog), setuid, the agent's socket and folders, PID 1, raw sockets and the network, other environments' data, callback flood, links in the volume with the daemon's export, off/on, delete and environment removal; one bug fixed (the rewrite kept setuid bits). Open for T2: the soft-limit walk must be tested with the links of the volume scenario (it must not follow them).
  - [x] The CLI now links `internal/engine` and Incus's shared code through `internal/plugin` (notices: `cli,daemon` for `lxc/incus/v7`, `logrus`, `go.yaml.in/yaml/v4`): split a leaf manifest package. Done (2026-12-28): `internal/plugin/manifest` (manifest, third-party table, pack/inspect, permission words) and `internal/narrow/devicelabel` are leaves; `cmd/wei/deps_test.go` fails if the CLI links the engine or Incus.
  - [x] T2 updates built 2026-12-28 (design: "As built: T2"; its 11 decisions accepted by the owner 2026-12-29): versions of a name side by side, `:update` (stage, diff with what widens marked, accept by hash, data kept), `previous` and `:rollback`, `:discard-update`, `version_lower` and `publisher_changed` with their overrides, `config.wei.plugins` objects `{name, sha256, url}` (`proposal_package`: missing, ready, other_build; a wrong digest is `digest_mismatch`), typed settings (`PUT .../settings`, `WEI_SETTING_*`), `wei plugin update|rollback|discard-update|settings`, the web UI; scenarios `plugin3p_update` and `plugin3p_vagrantfile`.
  - [ ] T2 open: a second level of rollback; (a signature or a key, and "install from the pin's address": closed by T3, 2026-12-29); the elevated confirmation of an update is the surface's, not the API's (closed 2026-12-28: the tray card of a proposal says each `package.state`, an update lists the names of the settings it drops, `PluginUpdates` folded into `Plugins`); the web screenshots of the update card and the settings form are not in `docs/images`.
  - [x] T3 built 2026-12-29 (design: "As built: T3"; its 10 decisions accepted by the owner 2026-12-29): `wei plugin install URL` (CLI download, `--sha256`, `--follow`), the daemon's fetch with `url_allow` and the egress address check, `plugin.sig` (SSHSIG, Ed25519, namespace `wei-plugin`) and `wei plugin payload|sign`, the trust list (`wei plugin trust`, `/plugin-trust`), `require_signature`, `mode: allowlist` with `allow`, update continuity by key, the signer in the review (CLI and web UI), scenario `plugin3p_signing`.
  - [ ] T3 open: a screenshot of the trust list and the address mode in `docs/images`; keys other than Ed25519 (`sk-` types); revocation or expiry of a key; DNS rebinding and slow servers are unit-tested only; SSHSIG checked against OpenSSH 9.6p1 only; `sources` is the daemon's, not per person.
  - [ ] T1 gaps: a package the policy later narrows is neither offered nor listed (`DELETE /plugin-packages/{digest}` still removes it); no upload progress in the web UI; change-log and proposal entries carry no `source`; a "not installed" marker for volumes whose plugin is gone.
  - [x] T2 soft-limit watchdog built 2026-12-28 (design: "As built: the soft-limit watchdog"): `internal/plugin/diskwatch` (openat/O_NOFOLLOW walk, inotify dirty signal, the `statvfs()` guess, the dynamic interval), `internal/plugin/disk.go`, `Plugger.PluginFolders`, `Plugin.disk` in the API, `wei plugin status`, the web card, `plugins.third_party.max_watches` and `disk_walk_seconds`; scenarios `plugin3p_disk_soft` (fake, podman) and `plugin3p_hostile_program`. The owner accepted its proposed decisions 2026-12-29.
  - [ ] T2 soft limit, open: nothing is kept across a daemon restart (it counts again and stops again); deleted-but-open files, unflushed memory-mapped writes and inode counts are not seen; a remote Incus is `unavailable` (no limit kept); only `dir` pools are walked (a `btrfs`/`zfs` pool enforces its own); the web card has no screenshot in `docs/images`.
  - [x] Finding: `internal/plugin/dispatch.go` passed a plugin's response headers except hop-by-hop ones; fixed 2026-12-28 with an allow-list (plugins.md, "Security"). G0 leftovers: the box page does not say which plugin
  uses a box beyond the catalogue's badge; no screenshot of the image row in docs.
- [ ] `scripts/check-release.sh` should verify the embedded plugin binary. Unproven: a plugin volume with a non-default id map,
  image import on a non-`dir` pool, two plugins at once, VMs. A `volumes.put` callback only when something needs it.
- [ ] Move egress, ssh-agent and volumes onto `service.Hub`, one at a time, each with a "destroyed machine's state" test; the
  `SyncSpec` replay at start.
- Decided 2026-12-27 (the owner): ACME (phase 5) is dropped; build it only on a real need (no publicly trusted certificates are
  needed here; the Tailscale Funnel terminates TLS). Instead: a user doc on pointing common servers at `wei-agent cert get`'s files.
- [x] 2026-12-27, a user doc: nginx, Caddy, Traefik, Node and Go servers using the files of `wei-agent cert get`, with a reload hook, and why there is no ACME (`docs/certificates.md`). Unproven: the snippets were checked against the tools' public docs, not run; Traefik re-reading a rewritten certificate file is not documented (the doc restarts it).
- [x] 2026-12-31, certs phase 6: the read-only MCP tools `certs_status`, `certs_list` (group `certs`) and `certs_trust_coverage` (group `certs-coverage`, self only), never-grantable names for everything that changes, the callback `egress.trust-coverage`, the tray card for a Vagrantfile's request for certificates; scenario `certs_mcp` (fake passes; podman and host not run). Decisions PROPOSED in cert-manager-plugin.md, "As built: phase 6". Open questions 6 and 7 decided 2026-12-27: client certificates are import only; the zone is for machines only (no host-browser download).
- [ ] certs phase 6 leftovers: `certs_mcp` on podman and host; a real MCP client listing the tools; the tray card against a real daemon; an overview event `certs` instead of polling for the card.

## The review's 13 questions, answered (2026-12-27; plugins.md, "The owner's answers to the review's 13 questions")

- [x] 1: a safe list for a Vagrantfile's `incus_config`; anything else held, warned and allowed by a person (2026-12-27,
  `.agents/docs/design/incus-config-allowlist.md`; `wei incus-config`; podman `incus_config_instance`).
- [x] Owner: the allowlist's proposed decisions (incus-config-allowlist.md): all accepted (2026-12-27).
- [ ] 2: peers isolation: study what a compromised machine sees of its peers' traffic; safer defaults.
  - [x] Study and plan written (2026-12-27): `.agents/docs/design/peers-isolation.md` (exposure today, options A to E, default = filtered ports + static switch, opt-in routed peers, opt-out `open`, phases P0 to P4, tests, 7 questions). Nothing built; next is P0, the podman spikes S-A to S-D.
  - [x] Owner (2026-12-27): all 7 recommendations accepted; `isolation: none` stays the overall default. Next: P0 spikes, then P1 (filtered peers default), after Gossip G1 (shared podman harness).
  - [x] P0, the spikes (2026-12-28): done on the podman target (16 results, R1 to R16, in the design's "Phase 0: what was measured"). Changed: the port-pin chain (option A) must use the `netdev` nftables family, not `inet` (`inet` never filters a VM's tap on this kernel, silently); the ICMP-redirect wording for routed peers' `/32` (the host still sends one, the guest just can't use it); `fdb_max_learned` dropped as a mitigation (a no-op on this kernel). Confirmed as designed: port isolation, the forwarding sysctl split (per-bridge alone, global stays 0), RA/NDP and DHCP spoofing (DHCP worse than hedged: the route is hijacked too), ARP poisoning (works via a forged request, not a bare gratuitous reply), switched-vs-routed performance (closer than hedged). One new open question for the owner (question 8, `open`'s warning text). Not measured (remaining): the `cards`-pair impersonation row (needs the real daemon running), Ubuntu 24.04's DHCP client, a dedicated storm/conntrack run, natural FDB ageing timing, a real VM's first-frame timing. Next: the owner's answer on question 8, then P1 (filtered peers default).
  - [x] P1, filtered peers as the default (2026-12-28): built and run on the podman target. `peer_network: filtered|open` (`routed` refused naming the field), the `wei_ports` netdev table of per-port chains by `wei-isolate`, the card's `host_name`, ports sent before a start and verified after (the machine is stopped if not held), one level per environment, `egress.allow_open_peers`, the web launch dialog, the Vagrantfile setting, `wei egress status`. See the design's "As built: P1" (8 PROPOSED decisions for the owner). Open question 8 (the warning of `open` names traffic redirection) is written as recommended and waits for the owner.
  - [x] Owner (2026-12-28): question 8 yes, P1's proposed decisions and P0's five corrections accepted as built.
  - [ ] P1 unproven: a virtual machine's tap (no KVM here; the `netdev` family is a unit-tested choice), Ubuntu 24.04's DHCP client against the DISCOVER allowance, Windows machines, arm64.
  - [x] P2, the static switch (2026-12-29): `wei-isolate` makes a static sticky FDB entry per card, turns the port's unicast flooding off and sets a long ageing time on the bridge, in the port watcher (`internal/isolate/switch*.go`); `checkport` waits for it; no API change. The S-A unknown-unicast flood is gone (Go test in a private namespace and podman `isolate_peers_switch`, each with a control that hears the flood). Corrections to the design: ageing 0 floods everything (use the maximum), a static entry needs `sticky` to stay, `flood off` is needed for a stopped peer's frames, an FDB delete is EPERM in a user namespace. See the design's "As built: P2" (7 decisions, accepted by the owner 2026-12-29).
  - [ ] P2 unproven: a VM's tap (no KVM), kernels older than 6.6.
  - [x] P3, routed peers (2026-12-29): `peer_network: routed` is opt-in and built: the card has `security.port_isolation`, `wei-isolate` writes the pair rules in `wei_isolate` (a set of the machines' addresses, every peer to every port by default; the helper's data model already has pairs and ports for P4) and the one per-bridge kernel setting `net.ipv4.conf.<bridge>.forwarding` (never the global one), the agent has a `/32`, an on-link route and the peers' network via the host (`net-peers-routed/1`), the web launch form, docs. The podman scenario `isolate_peers_routed` passes, `isolate_*` 8 of 8 in 6m22s (no broadcast or multicast crosses, ARP unanswered, the machines still reach each other by address and by name; control on filtered). See the design's "As built: P3" (11 decisions, accepted by the owner 2026-12-29, routed stays opt-in until first users have tried it; 3 findings: the unit needs `ProcSubset` changed too, a 4 KiB request limit, nft listing order).
  - [ ] P3 unproven: a VM's tap, Windows (agent routes and firewall scope, never run), Ubuntu's network manager, kernels older than 6.6. The unit's sandbox is wider now (the one folder `/proc/sys/net/ipv4/conf` is writable): the owner to accept.
  - [ ] P4 (rules between peers): the design note is written (2026-12-29), `.agents/docs/design/peer-rules.md` (only on routed peers, an `open`/`restricted` mode, rules by machine name, a Vagrantfile list under `egress.spec_rules`, dropped not held, a denied list and questions, conntrack flush on change, fail closed; 12 questions with recommendations, spikes S-P1 to S-P4 first); the owner accepted all 12 recommendations 2026-12-29: spikes, then P4a to P4c now, P4d and P4e after the first users of routed. Spikes S-P1 to S-P4 done (2026-12-29, "Measured" in the note: Ubuntu 24.04 has nft 1.0.9; a bulk conntrack flush stalls a server-push stream, so the change cuts only the flows the new policy does not allow; the library's conntrack dump costs 165 MiB at 262k flows, so the helper streams its own; a deleted table routes everything, forwarding off first and an nft event subscription close it).
  - [x] P4a built (2026-12-29, "As built: P4a"): the helper's rules, cut, `stats`, heal and `open`/`restricted` mark; the daemon's store, sync, API and `wei peers`; refusals; `egress.peers.max_rules`. Podman: `isolate_*` 10 of 10 in 9m02s (new `isolate_peers_rules`, `isolate_peers_rules_hostile`, `isolate_peers_rules_api` on the fake target, refusals in `isolate_validation`).
  - [x] P4b and P4c built (2026-12-30, "As built: P4b and P4c"): `peer_rules` and `peer_default` in the Vagrantfile under `egress.spec_rules` (deny and `peer_default :deny` always hold, `wei egress adopt` covers both kinds), the denied list per bridge (two dynamic sets, one chain), `GET .../peers/denied`, `wei peers denied`, `peer_deny` audit lines, per-rule `bytes` and `last_hit`; a denied TCP connection is reset, the rest dropped (an ICMP error from the host is starved by the redirect, measured). Host Ruby not run here (no Ruby). Its 12 proposed decisions taken as proposed (2026-12-30).
  - [ ] P4d (cards, questions, limits per sender), P4e (the web UI); not started, after the first users of routed.
- [ ] 3: ssh-agent policies and introspection grants end with `destroy` (started 2026-12-27).
- [x] 2026-12-27, 4: a plugin's data is deleted when the environment is removed (no keep question); destroying machines keeps it. Built: the plugins' volumes go with the environment whatever the person says about theirs; the dialog, `wei env remove` and the API docs name the plugin; `keep` with only plugin data to keep is refused naming `/volumes` (proposed reading); change-log line per volume. See `.agents/docs/design/plugins.md`, "As built: plugin data goes with the environment".
  - [x] Owner (2026-12-28, yes): `volumes=keep` is refused when only plugin data is there; `global-status --prune` sends no word then.
  - [ ] `docs/images/web-ui/environment-remove.png` is from before the plugin note.
- [ ] 6: third-party plugins "very soon": a design (stable manifest, signing or pinning, install, stricter review); the owner: right
  after Gossip G1, before G2.
- [x] 2026-12-27, 7, 8: docs: the Vagrantfile is the front door (concepts.md, vagrant-compat.md, getting-started.md); containers and VMs are both a supported place for an AI agent, with what each gives (introspection.md "A container or a virtual machine", linked from mcp.md and concepts.md).
- [ ] 9: a design for splitting guest-facing services into separate processes.
- [ ] 10: remove the old-name migration (`weid migrate`, `legacy`) (started 2026-12-27).
- [ ] 11: introspection tokens with an attended refresh (design note in introspection.md).
- [ ] 12: the first team release has everything (screens and desktops, Windows guests, tailnet, MCP): list what is missing.
- [ ] 13: a dedicated Incus project; Incus in Colima (macOS) supported: a design and a test path.

## Introspection: a machine's AI agent reaches the host's MCP tools (started 2026-12-23)

- [x] Design (`.agents/docs/design/introspection.md`) and the build: the guest agent's MCP endpoint (`wei-agent mcp`), a
  permission list per machine (tools or groups, scoped to the machine itself, its environment or named machines; never across
  environments; a never-grantable set), set by a person; Vagrantfile requests are proposals by default; audit. API, CLI
  (`wei introspect`), provider-block Vagrantfile settings (`i.mcp`, `i.introspection`); fake and podman `introspect_basic`.
- [x] The web part: grants with scope and proposals (adopt, decline) on the machine page, the tray card, the log, an
  `introspection` state event (and `SetEndpoint` now notifies), screenshots; the environment-scope wording (2026-12-23).
- [ ] Run the web part against a real daemon. The overview carries only a count of proposals, so the tray reads each
  machine's endpoint.
- [ ] Unproven: a real Claude Code client; `--http` serving against a real host; the full podman suite since; Windows guests
  (reported unsupported).
- [x] 2026-12-31: the Destroy dialog and `wei destroy` name the volumes that go with the last machine of the environment (plugin data and a machine's own parameters volume left out).
- [ ] Grants are keyed by machine name, so a new machine with a destroyed one's name inherits them (accepted; revisit).

## Machine page, SSH watch and change log (2026-12-23)

- [x] The machine page: the state pull-down is in the Overview's Status pane, a new Other actions pane, and the Operations tab
  (`web/src/pages/machine/Operations.tsx`) (see "Web fixes").
- [x] SSH-server watch (`.agents/docs/design/ssh-watch.md`): agent capability `ssh-watch/1`, a follower per machine
  (`internal/engine/incusengine/sshwatch.go`), `Machine.ssh` in the API, a fake in `enginetest`. A server that starts after `up`
  gets its SSH record and forward without a `provision`.
- [x] The consolidated change log (`.agents/docs/design/change-log.md`): `internal/changelog`, `GET /changes`, `wei changes`, the
  Activity page's filters, the environment page's tabs at `/environments/:env/:tab`; the machine page's links go to the tabs.
- [x] The SSH pane shows its details at once and keeps the private key apart (2026-12-24): `GET .../ssh-config` has no key, the new
  `GET .../ssh-key` (`no-store`) is the only thing that carries it, and "Download private key" asks for it on click and keeps nothing
  (`web/e2e/ssh-server.spec.ts`). `CopyButton named`: "Copy command" and "Copy ssh config" (and the log's "Copy the line" and
  "Copy as JSON") read differently on screen. The desktop client's SSH read (`desktop/internal/app/machine.go`) still sets
  `d.SSH.PrivateKey`, which no longer exists: two lines to delete there.
- [x] The environment page's tabs are Network, Volumes, Snapshots, Activity (2026-12-24): the Tailnet tab is a section of the Network
  tab (`#tailnet`, `#egress`; the old `/tailnet` and `#tailnet` lead there); each tab has its main action at the top right
  (`.tab-toolbar`: Add a volume, Add a rule, Add a member); a volume's members are a table; a config or secret volume takes files and
  folders by buttons or by a drop, after a review of every file (`web/src/lib/volumeUpload.ts`, `web/e2e/volumes.spec.ts`).
- [ ] Unproven: the change log and the SSH watch on a real Incus VM (and a container); the old-agent fallback (no `ssh-watch/1`:
  `provision` finds the server, `ssh.watching` is false) on a real Incus.
- [ ] Change-log sources still missing: the ssh-agent policy (`sshagent.Service.SetPerson`); introspection grants
  (`Grant`, `Revoke`, `SetEndpoint`); the tailnet's `SetAuthKey`, `SetEnvKey` and on/off.
- [ ] Record whether a change came from the web UI or the CLI in an operation's `by`.

## Web fixes

- [x] Headings (2026-12-24): one look, `.section-title`, for a card's own heading and for a group's heading; one heading-with-actions
  row, `.section-head`, which `.card-head` shares (adding the card's padding and rule). Removed `.section-label`, `.env-section-title`,
  `.env-heading`, `.tab-toolbar`, `.vol-sub`. Design system: "Headings and their action rows".
- [x] A larger main-heading level, `.group-title` (2026-12-25; the owner), beside `.section-title`.
- [x] The UI duplication audit's cleanup (F1-F27; owner's answers to Q1-Q14 given 2026-12-24). Done: Q1 sub-headings, A (dead CSS
  and hooks), C (`lib/` helpers; clocks in the browser's locale), D+E (`Badge`, `StatusBadge`, `CancelOp`, `DialogFoot`,
  `ModalButton`, `ReasonButton`), F (`.table-wrap`, captions, `EmptyLine`, `.note`). G (`.check`, `.seg`, `.kv.dense`,
  `.disclosure`, `.meter`, `.tag`; `.host-fact` and `.nav-count` kept), G2 (`FeatureSwitch`, `.switch`, `.well`). H (`--gap-1..4`, rows, lists, `.hint`), I (icon
  buttons 2.1/1.75rem, Tailwind trimmed, `PageTabs`, `SettingsRow`; the top bar wraps at 200% text, so `connect.spec.ts` passes),
  and the owner's `Accordion`, one Upload... menu, no "read it from a file". J (`--fs-*` 7 steps, `--radius-*`, gaps on
  `--gap-*`), K (design-system guide with a component index, the web-ui-design skill, the Windows client's web-parity map).
  B (2026-12-25): `m-0` gone (161 class lists; `.logbox:not(.term) + .hint`), all 41 docs pictures remade and their text checked.
- [ ] Docs pictures, seen in batch B: a stray toast on `environment-network.png` (fix in `e2e-docs/docs-screenshots.spec.ts`);
  `docs/screens.md` doesn't mention the Balanced/Performance control; a stray bullet list after "Open an environment to see:" in
  `docs/web-ui.md`; the pictures aren't reproducible (the mock's clock and figures aren't pinned).

- [x] The machine page's Overview (2026-12-23): the Spec is the lowermost pane; the state pull-down moved from the header into the Status
  pane's State row; the More menu is gone (**Run all...** is in the Provisioners pane when there are provisioners; **Package as a box...**
  and **Destroy...** are in a new Other actions pane below SSH); the Settings links of the Status pane are small; the Operations pane
  left the Overview for its own Operations tab (a table like the environment's Recent operations, the log on `/activity/:id`).
- [ ] The egress shield overflows the top bar at 360 and 390 px with 200% text (`connect.spec.ts`, sideways scroll).
- [ ] Remake `docs/images/windows/windows-overview.png` (needs a Windows guest): it predates the Overview's Tailnet, SSH agent and
  Introspection rows (the sections moved to the Configuration tab, 2026-12-23).

## USB redirection (studied 2026-12-25)

- [x] WebUSB phase 0, (a) to (d), 2026-12-25 on a real Debian 13 VM in the `wei` distro ("Phase 0 spike results" in
  `.agents/docs/design/usb-redirect.md`): channels 9/0-2, QEMU's hello (caps 0xff), a fake vendor device enumerated and echoed,
  what ends a channel, three devices. A usb-host packet of the wrong length kills the VM (QEMU asserts).
- [ ] Phase 0 leftovers: (e) real devices in Chromium on Linux, Windows and macOS; a Windows guest; an Incus daemon restart in a
  run where nobody else uses that Incus (skipped: others' exec sessions were live).
- [ ] The owner's answers (2026-12-25): Chrome only, containers and VMs both (containers through `vhci_hcd` on the host), a USB
  session not tied to the screen and not surviving a reload, isolated machines not refused; persistence (4) being explained.
- [x] Phase 1 (2026-12-31, scripted ends only; "Phase 1 as built" in the design doc): `internal/usbredir` (one cap shape, exact lengths checked by
  `Guard` before QEMU sees a packet, 1008; golden vectors; fuzz; `Host` usb-host over a `Device`, `FakeDevice`, `FakeGuest` that aborts on a bad
  length like QEMU), `internal/usbsession` (the daemon as SPICE client of channel type 9, ends on channel EOF, 3 slots, 8000 packets/s), the routes
  `.../usb-redirects` (+ OpenAPI, `usb_slots_full`), a shared console with the viewer, change-log actions `redirect`/`unredirect`, the scripted
  QEMU end in `scriptspice`. Type 9 stays out of `allowedChannel` on purpose (the daemon links it itself).
- [x] Phase 1 proof on a real VM (2026-12-31, "Phase 1 on a real VM" in the design doc): QEMU accepts what `Host` writes, a fake device enumerates and echoes, the Guard
  refuses a bad length with `1008` and the VM stays up, stop/reboot/take-over ends, the golden hello matches. Not yet proved: an AI client's screen or a viewer beside a redirection, usbredir's own library for the other vectors.
- [x] **Bug: a second redirection ends the first** (fixed 2026-12-31, "Phase 1 fixes" in the design doc): one SPICE client (one main channel) per machine console shared by all of its
  redirections (`usbsession.consoleClient`), `scriptspice` ends the old client's channels on a new main link and refuses usbredir ids over 2; three at once, a fourth `409 usb_slots_full`,
  ending one keeps the others. (Superseded the same day by the next item: the viewer and the redirections share the client.) They could not share it at first: one holder at a time (a plain viewer was `screen_in_use`, `take_over` ends the redirections, a redirection ends
  a viewer; all with reasons and change-log entries). **The rate cap throttles** instead of closing (backpressure, `throttled_ms_*` in the stats; 1008 only far over the budget, naming the limit).
  Still open: the real-VM recheck of both (see the list at the end of the design doc's fixes section).
- [x] Phase 2 design question, closed 2026-12-31 (the owner chose option (a); "Viewer and USB on one session" in the design doc): the viewer, an AI client's screen
  and the redirections are one SPICE session to QEMU. `internal/sharedconsole`: the daemon is the machine's one SPICE client, the viewer's display/inputs/cursor/playback
  channels ride on its connection id (the relay and the web client unchanged), the viewer's main channel is virtual (init, channel list, mouse mode, the guest agent with
  the daemon's own flow control). A viewer never ends a redirection and the other way round; a second viewer is `screen_in_use`, `take_over` replaces it; all end with the
  machine's reason. The `screen_in_use`-because-of-USB and "a USB redirection took over" paths are gone. Fix 1's tests were run without the fix (13 fail). Still open: the real-VM
  recheck of the fixes and of this (list at the end of the design doc's new section: both together on a real Incus VM, the guest agent through the virtual main with a real
  `spice-vdagent`, an AI client's screen beside a redirection, the cost of the hop).
- [ ] Phase 2: the browser (WebUSB, a TypeScript usb-host that mirrors `Host`, the USB button in the viewer, the confirmation, `docs/usb.md`); phase 3: containers
  through the vhci loopback; opt-in reconnection ("remember this device").
- [x] A host's own USB devices into machines (2026-12-25, option C; the owner chose it first): `wei usb list|status|attach|detach`,
  `GET /usb`, `.../machines/{m}/usb`, `Machine.usb`, the Vagrantfile `i.usb` (refused unless `usb.spec: honor`), change-log kind
  `usb`, config `usb:`; serials read from sysfs (Incus 7.7 reports them empty); `docs/usb.md`. Proven on the fakes only.
- [x] 2026-12-25: the USB web UI (machine Settings tab after Volumes; an Overview row when a device is attached; mock only).
- [ ] USB follow-ups: a `propose` mode for
  Vagrantfile wishes; an event for the host's device list; snapshot restore can leave two holders; a class check for a wished
  device not plugged in yet; the owner's answers to the proposed decisions; a proof with a VM, a real device, a class a host
  driver binds and WSL with usbipd-win; a `host`-target scenario with the vhci loopback device as the fixture; the web UI against
  the real daemon; Incus caches its USB list for 10 s (read sysfs, or retry a 404 attach?).
- [x] 2026-12-25: USB container passthrough proven on a real Incus in the `wei` distro with the vhci loopback device (attach,
  usbfs I/O in the guest, re-plug pinning, stop/start, daemon restart, destroy, every refusal).
- [x] Userland loopback spike (2026-12-25, the owner's yes; results in the same doc): a Go userspace USB/IP device side through
  the host's `vhci_hcd` is a real host USB device; Incus lists it and hot-plugs it into a running container (usbfs echo works);
  vendor class stays unbound; closing the socket detaches. Found: Incus 7.7 reports an empty USB `serial` (reads `iSerial`).
- [ ] USB loopback follow-ups: a guest VM on a vhci device (QEMU realized `usb-host` paused only); a class host drivers bind;
  CMD_UNLINK, isochronous, super-speed ports, several devices; hotplug under e2e-podman. Then a Go device side in the repo (the
  fixture first, a WebUSB backend for containers later), and the choice of container route.
- [ ] Maybe, separately: a
  Web Serial bridge to a pty made by the agent (option D).

## Gossip: an environment's own Git repository (planned 2026-12-23)

- [ ] The owner's answers to the open questions in `.agents/docs/design/gossip.md`, then phase 1 (the Gossip container with its
  volume, the `git-remote-wei` transport relayed by the daemon, ref ownership). Phase 3 (signed push) needs the ssh-agent proxy.

## ssh-agent proxy in the guest agent (started 2026-12-23)

- [x] Design (`.agents/docs/design/ssh-agent.md`) and phase 1: daemon, Linux guest agent, API, CLI, docs; fake and podman
  scenarios. Off unless `forward_agent`; then confirm each signature, all keys listed.
- [x] The web part: the confirm card in the "Requests from machines" tray, the machine page's switch and policy form, the
  launch form's "Forward my SSH agent", the mock, specs, screenshots (2026-12-23).
- [ ] Run the web part against a real daemon (only the mock so far).
- [ ] API gaps the web part works around: no grants list and no revoke route (the page derives grants from the log); the 409
  `already_decided` has no `pending` (egress has); no list of the agent's keys ("only these keys" is a fingerprint box); the
  event carries no policy (re-read on events and every 15 s).
- [ ] Windows guests (named pipe), the Windows CLI relay. The WSL relay to the Windows agent's pipe: built 2026-12-23
  (`cmd/wei-pipe-relay`, `packaging/wsl/rootfs/usr/lib/wei/windows-ssh-agent` run as its own transient unit with `AF_VSOCK`, the
  image's config sets `ssh_agent.command`); unproven against the real Windows agent with keys and under the system manager as root
  in a distribution made from our image. The relay is probed every 10 s while the overview polls (starts a Windows process).
- [x] Say why a session has no SSH_AUTH_SOCK (`last_session` in the machine's ssh-agent view; the Settings section, the Overview
  row, a dismissible note in the web terminal, `wei ssh-agent status`; fake `ssh_agent_noagent`), 2026-12-23. Unproven on a real
  Incus; `machine_failed` only unit-tested.
- [ ] A question asked inline in the CLI's terminal; a lease for provisioners of `wei up`.
- [ ] Unproven: a real `sshd` with `ssh -A` through the relay; VMs; the session-bind host restriction end to end (unit tests only).
- [ ] Grants and waiting questions are in memory and end with the daemon; session sockets close when the control session drops.

## Isolated machines with egress through the agent (started 2026-12-22)

- [ ] Machines on a host-only network (per environment, or alone) whose only way out is the guest agent: transparent
  (a link interface, the host's own network stack) or an HTTP/HTTPS proxy on the guest's loopback. Public internet only;
  the first reach to a new destination waits for a person's approval (a popup in the web UI), remembered per environment;
  a project may pre-list destinations; the daemon's configuration can force isolation and cap what is allowed. Set in the
  Vagrantfile and the launch form. Design: .agents/docs/design/egress.md (decided 2026-12-22; six phases).
  - [x] Phase 1, isolation with no way out (2026-12-22): `isolation: peers|alone`, `wei-isolate` (Incus ACLs were not enough;
    see the design's S1), the first-boot wait released, scenarios `isolate_*` pass on podman.
  - [ ] Phase 1 on real VMs (no KVM here): forwarded ports, addresses and boot time of isolated VMs.
  - [x] Phase 2 (2026-12-22): the proxy for Linux and Windows guests, the policy engine, approvals by API and CLI,
    restrictions R1, R2, R4, R5, R8; egress and isolate scenarios pass on podman.
  - [ ] Windows proxy on a real Windows VM: WinHTTP set from SYSTEM, signed-out users' hives, running browsers picking up
    the WinINet values, CIDR entries in the bypass list, the program lookup (see docs/windows.md's not-run list).
  - [x] Phase 4 (2026-12-22): transparent mode on the host, the default for `peers` (`alone` keeps the proxy); `wei-isolate`
    redirects and binds sources; DNS answered by the daemon (R3); `egress_transparent_*` pass on podman.
  - [ ] Transparent mode untested: Windows guests (route, DNS and hosts code never run; `MIB_IPFORWARD_ROW2` layout from
    memory), VMs, systemd-resolved with per-link DNS from another network manager (no watcher on `resolv.conf`).
  - [x] Phase 3, the web UI: tray and shield, the environment's Network section, the launch form (mock only; see "Phase 3 as built").
  - [x] Phase 3 follow-ups and the web part of phases 5 and 6: isolation on Machine, the forget route, the named machine, the
    standing decision in 409, rule editing, inspect and write-only credentials, the CA block, rates, `claimed_name`.
  - [x] Wildcards `*.` (one label) and `**.` (any depth), `:*` in the web's destination boxes; launch-form destinations are the
    person's rules (an older launched machine: `wei egress adopt`); the rules table refreshes (`rules_revision`). Podman runs of
    `egress_refused` and `egress_cap` with the wildcard steps still to do.
  - [ ] Machine state, mute and CA trust aren't in the egress overview either, so their changes send no event (the mock forces one).
    A revision for machine views, like `rules_revision`, if it's worth it.
  - [ ] Web egress left: a real daemon behind the page; the isolation chip on the machine's own page; remake the older
    `docs/images/web-ui` pictures (`make docs-screenshots`) now that the shield and chips exist; plain-HTTP credentials are CLI-only.
  - [x] Phase 6, HTTPS inspection and host-added credentials, R6 and R7 (see "Phase 6 as built"; podman: Debian guests).
  - [ ] Phase 6 follow-ups: the Windows machine store on a real
    Windows; Fedora, Arch and SUSE trust stores on real guests; an e2e scenario for inspection in transparent mode; h2 (ALPN is
    http/1.1 only).
  - [x] Phase 5, limits and extras: byte rate, the name peek (transparent only), `dns.gate`, `log -f` and audit rotation, SOCKS5 and
    `wei-agent connect` for ProxyCommand, no update dial on isolated machines, `egress_inspect_transparent` (see "Phase 5 as built").
  - [ ] Phase 5 follow-ups: SOCKS5 and `connect` with a real `ssh` and `curl --socks5h`; rate-limiting lookups under
    `dns.gate: connect`; ICMP echo (the owner hasn't decided, open question 4).
  - [x] A permanent log of rule changes (2026-12-23): the consolidated change log (`internal/changelog`, see "Machine page, SSH watch and change log")
    keeps them across restarts; the rotated `egress-audit.jsonl` still has the traffic.

## Native Windows frontend

- [x] Implement the [WinUI page requirements](desktop/design/README.md) preview across the shell, inventory, operations, machines, Boxes, AI clients and Tailnet. Track live acceptance separately.

- [ ] Include the untracked `desktop/` module in version control with the desktop targets already in the Makefile. Verify both Windows builds from a fresh checkout using the published go-winui module.

- [ ] Test the WinUI guest viewer during sustained motion and when moving the window between monitors with different DPI settings.

- [ ] Validate Narrator and focus on x64 and ARM64. Exercise a real Windows ISO install, guest app switching, unsaved dialogs, keyboard layout changes, picture modes, audio, clipboard, PNG capture, resize, AI takeover and Tailnet changes. Finish held-key input, terminal tabs, distribution integration and release packaging.

## To decide

- [ ] Remove or keep the VM path of the guest desktop. The daemon offers a desktop to containers only (2026-12-19), so
  the guest agent's desktop code for a VM (Linux: the compositor in a VM; the `desktop_windows.go` refusal) is not reached.
  Keep it until the Windows console helper no longer shares its routes, then delete what is dead.
- [ ] The final product name. `wei` is a working name, set in
  `internal/product`, the Makefile, the Go module path and `packaging/`.
- [ ] The package maintainer. `packaging/deb/build.sh` defaults to an address at
  `localhost.invalid`.
- [ ] Where to host the downloads. The WSL manifest has a placeholder URL
  (`packaging/wsl/manifest.sh`); the log store's native files tarball is a local file too
  (`make native NATIVE_URL=...`, `packaging/imbh/fetch-native.sh`).
- [ ] Whether `web/e2e-daemon` is still needed now that the `chain_*` scenarios run in CI.
- [ ] `public_network` on ordinary Linux hosts: join an existing bridge, or share a
  wired card (macvlan; the host can't reach the machine at its LAN address then).
  Looked into on 2026-12-16 and not planned. It can't work on WSL's default
  network, over most Wi-Fi, or on most cloud servers.

## Before the team uses it

- [ ] Tag a version before handing out packages. Without a tag, the version is a
  commit hash (`0~a1b2c3d`), and hashes don't sort by age, so apt can take a
  newer build for a downgrade.
- [ ] Import the current image into a real WSL, and check: the account with UID
  10000; that the "Failed to start the systemd user session" warning is gone;
  who owns `/mnt/c`; and that the first normal start asks nothing.
- [ ] Launch from a box: run `vm_box_launch` and `box_launch_ports` on a host target (`--allow-host`). (The CLI's
  handling of an empty `project_path` and the web UI's launch form and "forgotten" handling are done.)
- [ ] Try real Vagrantfiles from the team with `wei`.

## Being tried

- [ ] Tailscale, Funnel: built 2026-12-27 (per port, by a person only with the typed address, off after recreate, a Vagrantfile may ask). The public path
  needs a real tailnet to prove and has not been run. The rest of
  the membership is built and merged (2026-12-19; docs in `docs/tailscale*.md`, design and evidence in
  [.agents/docs/design/tailscale-membership.md](.agents/docs/design/tailscale-membership.md), first trial's notes in
  [.agents/docs/design/tailscale.md](.agents/docs/design/tailscale.md)).
- [ ] Tailscale: a run against a real tailnet (host program, per-machine SSH and SFTP, per-environment keys). Nothing was run
  against one so far.

Observability, design in [.agents/docs/design/observability.md](.agents/docs/design/observability.md). Steps 1 to 3 are
built (usage charts: the **Usage** tab; logs: `wei-logd`, the Logs tab, `docs/logs.md`; OTLP: the Telemetry tab,
`docs/telemetry.md`). What is open follows.

- [ ] Observability as plugins (owner's direction 2026-12-31): a per-machine collector and per-environment OTLP sink plugins (the IMBH store, pitot), and machine logs (journal, console) plumbed to them. Owner's decisions so far: the parser in the guest, the console log by the daemon, IMBH as the sole bundled plugin, **`wei-logs` retired (no host-wide log collector; lands with O2)**; the rest taken by default (2026-12-31). **O1 is built (2026-12-31)**: the `otlp-sink` manifest capability and permission, the router (`internal/otlprouter`: unread, per-sink queues, retries, counters in `observe telemetry` and on the plugin's card, `no_destination`), the test sink `testsink`, the scenario `otlp_sink`. Next: O2 (the IMBH plugin and the removal of the host store), O3 (the journal to sinks), O4 (the console), O5 (gRPC). Also open from O1: the web card does not show the `sink` counters yet. [.agents/docs/design/observability-plugins.md](.agents/docs/design/observability-plugins.md) ("O1 as built").
- [ ] OBI for containers and virtual machines (owner decided 2027-01-01; [design](.agents/docs/design/obi.md), [spike](.agents/docs/design/obi-host-spike.md)): **built 2027-01-01, never run for real** (this machine has no root and the podman harness has no BPF). Per machine, opt-in, needs telemetry: containers get one OBI on the host in the instance's PID namespace from the new helper `wei-obi` (own unit; the daemon names the instance, its init PID from Incus and a token; the export comes to a loopback listener and is stamped by token), virtual machines get OBI run by the guest agent from the program the daemon sends (checksum checked by the agent). API `PUT .../telemetry/ebpf`, `telemetry.ebpf` in the status, Vagrantfile `telemetry_ebpf`, `wei observe telemetry --ebpf`, the Telemetry tab, scenarios `obi` (fake) and `obi_real` (podman/host: skips where eBPF can't run). OBI ships in the separate optional package `wei-obi` (the switch is refused with 409 `obi_not_installed` without it); the release must publish the OBI source tarball beside the debs. Left: the **real-run checklist** at the end of the design note (needs root, a kernel with BTF, and the owner's word before touching the WSL distribution `wei`); arm64 files; a cgroup for each OBI (exact memory limit); TLS, gRPC, SQL and Go services were never measured.
- [x] Observability O2 (2026-12-31): the IMBH store is the plugin `imbh` in the package `wei`; `wei-logs`, the host store and `logs.store: auto|remote` are retired; the real engine decodes no guest OTLP. Left over: delete `packaging/logd/` (dead) and the superseded `e2e/scenarios/logs_remote*.star` and `lib/logs_remote.star`; run `logs_plugin`, `logs_plugin_short_pages` and `otlp_basic` on podman; a disk-full scenario for the plugin (the test pool has no volume quotas); arm64 has no store program (native files are amd64 only); O3 (the guest parses the journal) is not done.
- [x] Usage: `idle_metrics_sampler` passes on a real Incus (podman, 2026-12-30: the sampler adds 0.68% of a processor with 20 machines; it had failed at 1.34% because the resolver's status questions, one `incus exec` per machine every
- [x] Two scenarios of the full podman run of 2026-12-31 (244 passed, 2 failed) fixed and rerun green (2026-12-31, podman): `egress_resolver_displaced` (the agent did not watch `resolved.conf.d` when the configuration made it after the agent's first check: `resolverManager.rewatch`, called by every pointing; `TestADropInDirectoryThatTheConfigurationMakesIsWatchedAtOnce`) and `idle_metrics_sampler` (9m49s of work under a 10 m limit: windows of 90 s, 8m52s now). `idle_logs` takes 8m10s under the same limit: shorten it or give scenarios their own limit before it becomes the next one.
  15 s, had raised the idle baseline; they are now every 60 s while the resolver is `ok`). Still open: the two matrix rows with publish-once on a real Incus (podman; `metrics_basic` passed there).
- [ ] Rename Gossip to Tabletalk (owner, 2027-01-01; start right after the Gossip trust-step helper lands; nothing released, so no migration or aliases): display name **Tabletalk**, identifier `tabletalk` everywhere: plugin name, `tabletalk.<zone>` host, `refs/tabletalk/m-<machine>/...`, `wei tabletalk`, `wei-agent tabletalk`, MCP tools `tabletalk_*`, its skills, API names/paths and schema types, the web tab, scenarios (`tabletalk_*.star`), Go packages, docs/gossip.md → docs/tabletalk.md, design notes (keep a line saying it was called Gossip), the queued liaisons item; one sweep, then a grep for `gossip` that finds only that history line and JOURNAL entries.
- [ ] Tabletalk messages between coding agents (owner, 2027-01-01; after the Tabletalk rename): a session of Claude Code or Codex in a machine registers under a name it picks (a label; the machine is the daemon's word) and sends to / reads from other sessions of the environment's machines through the plugin, store-and-forward on the plugin's volume (not Git), with a size cap, a rate limit and an expiry. **Through the introspection MCP, not beside it (owner, 2027-01-01):** the tools tabletalk_peers / tabletalk_send / tabletalk_inbox are plugin tools of the introspection gateway (a manifest `mcp:` declaration, the plugin `Provider` of .agents/docs/design/introspection.md "Plugin tools"), served by the one `wei-agent mcp` the coding agent already has: the same per-machine grants a person keeps (none until granted; a Vagrantfile may only request), scopes (`environment`, or named `machines` of the environment: never another environment), `tools/list` showing only what is granted, the never-grantable list, and the introspection log as the record of every call. No second MCP server in the machine. Push into Claude Code is a `claude/channel` capability of `wei-agent mcp` itself (the gateway sends the notification down the relay; check the relay can carry a line the daemon starts, and record), and the hooks call `wei-agent mcp` (or a `wei-agent tabletalk inbox --hook` that goes through the same gateway and grants). Push where the client allows it: Claude Code by a channel (`notifications/claude/channel`, a reply tool; research preview, needs `--channels`/the development flag and claude.ai or API-key login: opt-in) and by hooks (UserPromptSubmit/PostToolUse/Stop `additionalContext`, an `asyncRewake` hook to wake an idle session: the default); Codex by hooks at turn boundaries (SessionStart/Stop) and the inbox tool (it has no push into a running turn). Never Claude Code's own cross-session socket (its wire format is undocumented). Every message arrives framed as another machine's words, data and not instructions, never as the person's approval; the person sees every message in the web UI and `wei tabletalk messages`, and can mute a session or turn messages off. `wei-agent tabletalk setup --claude/--codex` writes the `wei-agent mcp` entry (if missing) and hooks into the repo's `.mcp.json`/`.claude/settings.json` or `.codex/config.toml` only when asked; a skill says how to use it.
- [ ] Plugin liaisons (owner's idea, 2027-01-01; start when a helper slot frees): a plugin declares in its manifest the machine-side connectors that go with it, and the guest agent provisions them automatically while the plugin is on (or is ticked at launch, so from the first boot): e.g. a telemetry store (an `otlp_sink` plugin such as imbh) brings a PostgreSQL receiver in the agent for each machine where PostgreSQL is found. Connectors come from a fixed catalog the agent implements (pure Go, libc-free; first entry `postgresql`, metric names as OpenTelemetry's postgresqlreceiver), never code from the plugin; the plugin only selects and sets parameters; triggers from the agent's own detection in the machine (a listening service, the program behind it); credentials without creating anything in the guest's database (PostgreSQL: the local socket as the OS user `postgres`, read-only fixed queries; else a secret volume the person fills, else not provisioned with the reason shown); shown in the review ("when it finds PostgreSQL in a machine, it reads its statistics"); per machine the person sees each liaison and can turn it off; third-party plugins may use the catalog too. **Between plugins too (owner, 2027-01-01):** a plugin's manifest also declares what it offers other plugins (calls such as `certs.issue-service`, and events such as `certs.environment-ca-rotated`) and what it uses or listens to; the daemon wires them when both are on, every call through the daemon as today (plugins never reach each other), with the caller named by the daemon. This replaces the hard-coded pairs: the fixed callback table in internal/plugin/calls.go (`CallbackCertsIssueService`), certs' `Client.Rotate` calling Gossip's `/v1/renew` by name (internal/plugin/certs/client.go), and Gossip's "needs certs" offer; both reviews say it in words ("Gossip asks the certificate manager for its HTTPS certificate" / "gives Gossip a certificate for its own name"); a third-party plugin may use what a built-in offers only if the offer allows third parties.
- [x] A job queue plugin (owner's idea, 2027-01-01; built the same day, see `.agents/docs/design/jobs-plugin.md`; what is left is the last sentence: host-wide arbitration, and a run of `jobs_queue` on a real VM): `jobs`, a built-in plugin per environment that hands out slots for heavy work (builds, test suites, e2e) the way the gate runs use `flock build/heavy.lock systemd-run -p MemoryMax=...`; in a machine `wei-agent job run [--slot heavy] [--memory 8G] [--cpus N] [--wait 50m] -- CMD` waits for a lease, then runs CMD under that cap in the machine's own cgroup, with MCP tools for AI agents; leases carry a heartbeat, so a stopped machine or a killed job frees its slot (unlike a stale flock); FIFO with per-machine fairness; the person sees the queue (`wei jobs`, a Jobs card) and can cancel or move a job; slots and the memory budget are plugin settings, defaulting from the host memory the daemon states; cooperative, not a security boundary (Incus limits stay the enforcement); ships a skill telling coding agents to wrap heavy commands. Open: host-wide arbitration across environments needs the daemon.
- [x] Agent skills from plugins (owner, 2027-01-01: a generic feature of the plugin facility; Gossip's workflow skills are the first user; built 2027-01-01, design and the decisions taken by default in `.agents/docs/design/plugin-skills.md`): a package carries `skills/<name>/` (SKILL.md and flat text files), listed in the manifest's `skills:`; the manifest hash covers every file; the review (web dialog and card, `wei plugin enable`, API `skills`, `GET /plugins/{plugin}/skills/{skill}`, `wei plugin skill`) lists and shows them; the daemon writes one read-only config volume per skill (`wei-skills-<plugin>-<skill>`, at `/usr/share/wei/skills/<plugin>/<skill>`) to every machine while the plugin is on, new machines included, and removes it when the plugin goes off; `wei-agent skills list|link|unlink [-repo DIR] [-home]`, and `gossip setup -repo` calls link; Gossip ships share-your-work, pick-up-others-work and hand-off. Open: a Windows machine has the folders but no `wei-agent skills link` (links need a privilege there); skill folders are flat (no sub-folders); `plugin_skills` has run on the fake target only: the podman harness was in use by other runs for over an hour (2027-01-01), so `make e2e-podman E2E_ARGS='plugin_skills'` is still to run (it builds Gossip's box from Debian's packages, so it needs the network; it skips without).
- [x] 2027-01-01: A box from a live environment (owner, 2027-01-01): **Make a box...** in the environment's More menu, the machine page's Package action for a running machine, `wei package --live/--stop/--suggest-plugin/--no-suggest-plugins`, `:package` with `live`, `stop_first`, `suggested_plugins`; the copy is made from a snapshot with no network and sealed in the image by `wei-agent seal` (identity, keys, agent state, both CA kinds out), and halted machines go the same way. Design: [box-from-environment](.agents/docs/design/box-from-environment.md). **Open:** the virtual-machine path is not checked on a real Incus (`--target host`); a Windows machine is still packaged halted and not sealed.
- [ ] Scenario time limits (2026-12-31): `idle_logs` took 8m10s and `idle_metrics_sampler` 8m52s against the 10-minute `--scenario-timeout`; a slower `up` would time them out. Give a scenario its own limit (a `timeout` in its meta) or shorten them.
- [ ] Idle cost with 20 machines: 2.4% (incusd) and 1.1% (daemon) of a processor with every optional feature off after the changes of 2026-12-31 (before: 5.0% and 2.9%; 2026-12-17: 1.6% and 0.36%; JOURNAL.md 2026-12-31 has what each part cost).
  Done: `Manager.Ensure` no longer reads and hashes the embedded agent each call, and over a held session it asks no exec and no Incus; the session's pings are one end's (PROPOSED). Open: the full read every 30 s (`instances?recursion=2`, 137 ms of
  incusd for 20 `dir` instances: the largest single item, but it is the safety net for lost events and, I believe, how addresses are learned), `resolverTick` recomputing every machine's configuration each second, and about 1% of incusd that was not found (the twenty held exec sessions cost 0.8%).
- [x] 2026-12-30, done (243 passed, 0 failed): the full podman suite again after the fixes of 2026-12-30 (JOURNAL.md): only the failing scenarios and their neighbours (`egress_resolver_*`, `isolate_peers_hostile*`, `tailnet_*`) were rerun.
  Not tried: VMs (no KVM here, their figures are from Incus's source), a restricted client certificate, the `io` controller on WSL.
- [ ] Logs: a search over all machines of an environment (the contract has none: only the log status of every machine).
- [ ] Logs: the Windows event log (state `unsupported`); a restore with memory (CRIU or a VM) was not tried; a restricted
  client certificate was not tried against the logs endpoints.
- [ ] ~~Logs: the package `wei-logs` was not run on Ubuntu 22.04 or Debian 12, nor on a real host (not a container) for the sandbox lines.~~ Moot once `wei-logs` is retired (owner, 2026-12-31; observability-plugins.md); the same checks apply to the IMBH plugin's box image.
- [ ] Telemetry: a marker in the API for values the daemon cut (the page infers it from their length); histogram buckets in the API
  (the page draws the mean).
- [ ] Telemetry: a daemon-backed browser spec with data (the harness has no OTLP feed). (`otlp_basic` passed on podman 2026-12-25.)
- [x] Telemetry: `OTEL_EXPORTER_OTLP_*` in a machine's shells while telemetry is on (2026-12-25): terminals get them in their
  environment, ssh logins from `/etc/profile.d/wei-telemetry.sh` (only when unset). Unproven: a real `wei ssh` login; fish.
- [ ] Telemetry: the gRPC form of OTLP (4317); `OTEL_*` for services (systemd units, catalog boxes); the `events` column of
  `spans` is decoded best effort (its format was not seen on a real trace with events); Windows machines (`unsupported`).
- [ ] Rebuild the native files for arm64 with IMBH v0.10.0 / bao v0.0.10: rustc for the shim (fat LTO, aarch64) was OOM-killed at
  8 GB and at 10 GB; needs a bigger machine or a smaller profile (thin LTO changes the output: decide). Until then
  `native.sha256` names an amd64-only tarball.

## Bugs

- [ ] The daemon floods Incus with requests after it loses the event stream: fixed in
  the code on 2026-12-16 (see the journal). Still to do: run `idle_daemon` and
  `idle_after_incus_restart` on WSL, and update the installed distributions.

## Windows evaluation licence

- [ ] Check the end date (`SLGetLicensingStatusInformation`: `qwValidityExpiration`, `dwGraceTime`) on a real evaluation Windows
  Server; until then the daemon shows it only when plausible.
- [ ] Possible follow-up: enter the product key in the web UI and run `DISM /Set-Edition` through the agent. A key is a secret:
  never in a log, the chat or the operation output; this pass only documents the commands.

## Command-line client

- [ ] Run the `cli_*` scenarios with `--target host` in a WSL distribution made from our image
  (VMs, btrfs), and on a host whose Incus storage is on ZFS or btrfs.
- [ ] `ansible` with `become: true` (needs sudo in the guest; the podman environment now allows
  it, the scenario doesn't use it yet) and `ssh` window resizing in a real terminal.
- [ ] Trigger order: Vagrant's documentation (developer.hashicorp.com/vagrant/docs/triggers) says outer and machine triggers
  run in the order they are defined in the Vagrantfile; we run all outer ones first, then the machine's own, because
  `config.vm.define` blocks are read later. Needs the reader to keep the definition order (docs/cli.md lists the difference).
- [ ] `box outdated` checks catalog boxes (recipe hash, and the base image with `check_base`) since 2026-12-24; other boxes still
  say "wasn't checked". Image servers could say whether a newer image exists.

## Ruby inside the CLI

The CLI reads Vagrantfiles with an mruby 4.1.1 that is built into it (`internal/mruby`, run as
WebAssembly that was translated to Go; `internal/vagrantfile` has the prelude and the libraries
in Ruby). The computer's Ruby is the fallback for what mruby lacks. Docs: `docs/cli.md`, "Which
Ruby"; findings: `JOURNAL.md`, 2026-12-16.

- [ ] At the next mruby release: drop the patches that it makes unnecessary. Pattern matching (7) is
  fixed on mruby's `master` (#7507, #7539, #7562, #7563) but not in 4.1.1; check 8 to 17 as well.
- [ ] Known differences from Ruby that are not detected (documented in `docs/cli.md`): `Time#<`
  against a non-Time and `[3, nil].max` word their errors differently (words only); `Hash` change
  during `each` doesn't raise; `coerce`/`to_str` of an object aren't used by `3 + obj`/`'a' + obj`
  (a TypeError, loud); `private` before `attr_reader`; `Array#pack` is UTF-8; Range and Set aren't frozen.
- [ ] Flip-flop, `BEGIN`, `alias $a $b`, `A::B ||= 1` and `defined?` of a call with a receiver
  are errors of mruby's compiler, so they use the computer's Ruby; writing them in the compiler would
  remove that need.
- [ ] `Psych::SyntaxError` messages lack "while parsing ..." and the column.
- [ ] `pp` of a value longer than one line uses the computer's Ruby (CRuby breaks it into lines).
- [ ] Ruby 4.0's `json` differs from 3.4's in a few places; the built-in follows 3.4.
- [ ] Ctrl-C in the CLI during a Vagrantfile is only tested with a cancelled context
  (`TestBuiltinCancel`), not with a real signal.
- [ ] The step budget (`mruby.Config.StepLimit`) is built in but not used for Vagrantfiles (Ctrl-C
  and the 512 MiB limit stop a runaway one).

## Tests that fail now and then

- [ ] `TestPtyTerminalCloseLeavesNoChildBehind` (`internal/agent/guest`) failed once in a full race run under load
  (2026-12-22), passed 3 of 3 alone.
- [x] 2026-12-25: `GOOS=windows go vet ./cmd/wei-agent/... ./internal/agent/...` passes (`internal/agent/{desktop,clipboard}`
  are `!windows`); `make vet` and CI run it.
- [ ] Optional: `GOOS=darwin` doesn't build the agent (`agent/console` is Linux-only); `./...` doesn't vet on Windows beyond the
  agent (the compositor stack is Linux-only).
- [x] 2026-12-25: a server-side `machine` filter on `GET /operations` and `GET /changes` (`wei changes --machine`,
  `ListMachineOperations`); the machine's Operations tab uses it, so older operations are no longer missed.
- [ ] An operation recorded with empty `machines` doesn't match a machine filter: decide whether it means every machine of the
  environment.
- [ ] `TestTransparentNeverReachableAndNotRedirected` (`internal/egress`) fails intermittently in race batches (2026-12-23).
- [x] 2026-12-30: TempDir cleanup failures in `internal/rest/provision` (certs) and `internal/mcpscreen`: the fake guest's `Close` and the rigs' operation managers left writers running; fixed in the fakes (JOURNAL 2026-12-30). `freePort` in `internal/egress` checks TCP and UDP.
- [x] 2026-12-30: `internal/vagrantcli` under `-race` took 316 s alone and hit the 10-minute limit in whole-tree runs; now about 35 s (kong vars, `t.Parallel`). Found on the way: the daemon's umask around the socket bind (now a private folder and a link; a path the folder would push past 107 bytes binds in place when the umask closes it, else is refused), and an early Ctrl-C that left the operation running (now cancelled once named). JOURNAL 2026-12-30.
- [x] 2026-12-31: `internal/gossipremote` TempDir cleanup (the push goroutines outlived `Stop`), `termsession` `TestWaitOnScreenNeedsNewOutput` (position taken after the send) and `isolate_alone.star:27,37` (`systemctl` while
  the agent re-executes systemd for the proxy's settings): fixed, see JOURNAL.md 2026-12-31.
- [ ] Does a provisioner of a machine with `alone` isolation start before the daemon attaches its proxy? (`up` does not wait for the attach; `isolate_alone` shows the agent re-executes systemd after `up` returned.)
- [ ] `TestRestoreKilledTwiceAfterCommitOnlyStarts/environment` (`internal/engine/incusengine`) failed once in a full race run (machines still Running at commit_test.go:276), passed 10 of 10 alone (2026-12-30).
- [ ] `TestTheCheckpointCarriesTheIdOfTheInstance` failed once under load, passed 3 of 3 alone (2026-12-25).
- [ ] `TestProxyTurnsRequestsIntoOpenings` (`internal/agent/guest`) failed once in a full race run, passed 5 of 5 alone (2026-12-25).
- [x] `usage-charts.test.tsx` "draw the disk's space as a level..." times out at 5 s under load (several times 2026-12-25), passes alone. Done 2026-12-28: see the next line.
- [ ] `catalog_service_api.star:137` (e2e-fake): "`db-credentials` outlived the machines" once in a full run (2026-12-25), then
  passed; probably the post-destroy reconcile's timing. `TestEgressCAIsShownWithoutItsKeyAndRotatedOnlyByAPerson` (TempDir cleanup)
  and `TestAPositionOfAnotherMachineWithTheSameNameIsNotFollowed` (10 s timeout) once each under load, the same day.
- [ ] `TestTheGuestsErrorReachesEveryViewerAndTheNextOneStartsAgain` (`internal/rest/provision`) failed once in a full race run
  (2026-12-22), passed 8 of 8 on rerun.

- [ ] `web/tests/claude.integration.test.ts` (the real Claude Code, 2.1.351): in some runs an entry added by `claude mcp add` isn't there
  for the next command, or is "already there" in an empty configuration, for all retries of that run. By hand 12 of 12 pass, and the
  person's own configuration isn't touched. Cause not found.

## Console sign-in of Windows machines

Built (JOURNAL.md 2026-12-19, docs/windows.md#console-sign-in).

- [ ] Linux VMs: the same for a VM's console (a display manager's autologin: GDM, SDDM, LightDM, or a getty for a text console), with the same rules
  for the password (host only, 0600, `password` command, `--reset`, change detection). Not now: the user decided Windows first.
- [ ] Windows pictures that changed (`docs/images/windows/`, taken 2026-12-19; the owner retakes them on a real Windows machine).

## Windows boxes from an ISO

- [ ] Plan: [.agents/docs/design/windows-boxes.md](.agents/docs/design/windows-boxes.md). Built: `internal/udf`, `internal/winiso`, upload
  in pieces, `GET /uploads/{id}/windows` (child process, 2 GiB limit), `POST /boxes/:create` (operation `box_create`, stages, key never
  stored), `box create --iso`, the dialog on the Boxes page, a fake builder, the scenario `api_windows_box_from_iso`, and the real
  builder (`internal/winbox/winbuild`, `internal/isowrite`; scenario `vm_windows_box_from_iso`, capability `windows-iso`, off by
  default). Open: the confinement of the inspector as root (nobody and namespaces) is untested; Windows Server 2022 and a licensed
  (non-evaluation) edition are not built for real yet; Windows 11 is not supported.
- [ ] `up` of a halted Windows machine hung twice at "Waiting for the network" (once for 10 minutes, once cancelled by us at 393 s),
  although the machine had its address and `incus exec` worked. First start and `reload` were fine. Not understood and not fixed.
  Evidence: `build/windows-iso-trial/trial.md` section 4. First suspect: the viosock fault of virtio-win 0.1.285 (the agent answers
  a few connections, then `incus exec` fails with "connection timed out" and only `incus restart -f` recovers; see `docs/windows.md`).
  The box itself is not at fault.

## Packages and licences
- [ ] `packaging/deb/test-install.sh`: the check "ruby and ssh stay installed" fails; it expects `ruby`, which the test never installs
  (ruby is only Suggested). Fix the check or install ruby in the test.
- [ ] The release must publish the OBI source beside the debs (built 2027-01-01): `make deb` puts `build/wei-obi_<ver>_source/obi-v<ver>-source-generated.tar.gz` (with `SHA256SUMS`)
  next to `wei_*.deb` and `wei-obi_*.deb`, and the copyright file of `wei-obi` says it is "published next to this package in the release of wei".
  `packages.yml` now uploads it and lists it in `SHA256SUMS` and in the draft release, but that workflow has never run: on its first run check that the draft
  release has the file under that name, that `sha256sum -c SHA256SUMS` works in `dist/` with the folder `wei-obi_*_source/`, and that a person reads the release
  notes. (The WSL image carries GPL programs of its own: the item below.)
- [ ] Test the installed first-run prompt and interactive .wsl setup on a clean Windows host.
- [x] Build the first-launch distribution setup window with go-winui.
- [x] Provision the Linux account from native WinUI password fields without a terminal.
- [x] Place the wei badge beside the first-launch setup heading.
- [x] Enlarge the mark inside the MSIX Store logo.
- [x] Build a single-file Windows development installer that launches wei after deployment.
- [x] Continue from first-launch WSL setup into the tray without relaunching wei.
- [ ] Run the certificate-free MSIX upgrade and cleanup test on an elevated, isolated Windows 11 host (see packaging/wsl/msix/README.md).
- [ ] Sign both x64 MSIX variants and test installed Start menu launch, upgrade, Open wei Desktop, tray Quit and removal (see [build notes](packaging/wsl/msix/README.md)).

`make packages` (OUT_DIR, IMAGE_TAG) builds and checks the `.deb` and the WSL image; see
[.agents/docs/packaging.md](.agents/docs/packaging.md#build-the-package-yourself).

- [ ] Run `packaging/deb/test-install.sh OLD.deb NEW.deb` again with a build that has the new
  `config.yaml` (it now lists `storage.path`): the conffile changed, so an upgrade over an edited file asks. Not run
  since the documents were reorganised (`make deb` and its `verify.sh` pass).
- [ ] Try `wei-firmware` (WSL image: firmware without SMM for VMs without secure boot on AMD under
  Hyper-V) on the affected machine: a 4 GiB VM with `security.secureboot=false` must boot. Not tested on a VM yet.
  Secure boot VMs of 2816 MiB or more still fail there (documented in `docs/install-wsl.md`).
- [ ] The WSL image contains GPL programs (Debian's, and QEMU with Incus). Whoever passes the image on has to
  offer their source: not prepared. Have somebody check what is needed before the image leaves the company.
- [ ] `github.com/rootless-containers/proto/go-proto` has no licence file; the notices print the
  Apache-2.0 header its source files carry.
## Opening the web UI

- [ ] `weid ui` opens the browser, and the WSL image has `$BROWSER`, `xdg-open` and `explorer.exe` commands that use the
  Windows one (`packaging/wsl/rootfs/usr/lib/wei/open`; built 2026-12-16). Try it on a real WSL.

## Build and CI

`ci.yml` (Go vet, lint, race tests, log store, notices, web UI tests, packages and `test-oobe.sh`), `e2e.yml` (scenario suites)
and `docs.yml` ran on GitHub for the first time on 2026-12-21.

- [ ] Make every job of `ci.yml` and `e2e.yml` pass on GitHub (some fail). Run `packages.yml` once by hand (it builds the
  `.deb`s and the WSL image and attests them), then take the "NOT YET RUN" lines out of the headers of `e2e.yml`, `packages.yml`
  and `docs.yml`.
- [ ] `e2e.yml`: a layer cache for the browser and environment images.

## Whole-chain tests

Approved on 2026-12-16. Plan: [.agents/docs/design/e2e-browser.md](.agents/docs/design/e2e-browser.md).

- [ ] `vm_chain_console`: run it on a host with VMs (`--target host`) and correct its words. It has never run (written and checked with `--check`).
- [ ] `rpm_*` scenarios (RPM-based guests): the only failing row of the first run (2026-12-17), `ansible_local with install`, was a product
  fault (a one-file upload to a new `provisioning_path`), fixed with `TestAnsibleWithOneFileUploadMakesTheProvisioningDirectory`. Run all eight again.

## Not tested yet

- [ ] The bridge name fallback on a real WSL. It passes in podman
  (`bootstrap_foreign_bridge`).
- [ ] `bootstrap_on_btrfs`. It needs a disposable machine with loop devices.
- [ ] A password hash piped through `wsl.exe` into `oobe.sh --password-hash-stdin`.
  A byte order mark, if PowerShell adds one, would be refused.
- [ ] Two distributions made from our image, running at once. They share UID 10000
  and with it systemd's cgroups.
- [ ] Synced folders from `/mnt/c`.
- [ ] `systemctl poweroff` inside the distribution.
- [ ] Several clients at once. Scenarios run one after another.
- [ ] Package upgrades are tested by `packaging/deb/test-upgrade-env.sh` (containers, a running
  machine), which nothing runs by itself yet. Still untested: an upgrade with a running VM, with a
  desktop in use, and while an operation runs.
- [ ] Other Incus versions than the pinned 7.7.

## Screen tab (2026-12-17)

- [ ] The race between the list's answer and a stop: the open request can still start a desktop that was just stopped
  (no "only if running" in `ScreenRequest`); needs the API (DAEMON) if it matters.
- [ ] Layouts: the AltGr sequences in the tests are from documentation, not recorded in a Windows browser. Record one when a
  Windows machine is at hand (and see whether 20 ms between the two events holds); the guest still delivers both if one
  arrives (a layout with AltGr as level three then sees Ctrl+AltGr+key). Drop the synthetic Ctrl in the compositor too if a
  real Windows browser shows the fault.
- [ ] Layouts: a layout switch key (Alt+Shift, a Caps Lock group) is not in the keymap: the person switches in the picker.
  Add `grp:` options if somebody wants it; the group is already sent with the modifiers.

## Screen viewer: painter (2026-12-19)

- [ ] Display streams: try VP8 and H.264 against a server that sends them (QEMU's, with the codec list set, ended its process at the
  preferred-codec message: journal 2026-12-19; the tests cover MJPEG only, there is no encoder for VP8 or H.264 here); the stream
  report (`DisplayCapStreamReport`) is not sent.
- [ ] Video for our own Desktop (design `.agents/docs/design/screen-video.md`): detect a region that repaints at video rate in the compositor and send
  it as a stream. First measure in a real browser whether WebGL2 and decoding keep up at 25 MB/s (the number that decides it).
- [ ] Measure a real VM console (QEMU virtio-vga over SPICE) with the new numbers in a real browser and act on the verdict; not possible in
  the podman harness (containers only).
- [ ] Measure both painters on a real GPU (a Windows browser, the Performance panel; how is in the journal entry) and decide whether `auto`
  should stay WebGL2 on hardware. Not measurable here: no GPU in the container.
- [ ] Only if a real browser shows decoding, not painting, at the top: move the draw operations (`internal/screen/client/draw.go`) to the GPU, and send
  the damage's parts instead of its bounding box (a scrolling terminal is uploaded about eight times what came over the wire).
- [ ] Mipmaps or a two-step reduction in the WebGL2 painter for a picture shown under half its size (text aliases with plain LINEAR).

## Graphical screens

Built (2026-12-16 onwards): see [.agents/docs/screens-internals.md](.agents/docs/screens-internals.md) and `docs/screens.md`.

- [ ] A typed commit is lost about 1 run in 23 in `chain_japanese_burst` (journal 2026-12-16). Not the `done` serial and
  not the compositor-to-GTK path: 380 bursts against real GTK 4 passed, even unpaced and under load (journal 2026-12-21).
  Suspects left: a commit reaching the compositor while the field is disabled (`imeEnqueue` drops it and logs "a step of
  the input method dropped"), or viewer-to-agent ordering. Next: run the scenario on real Incus and keep the daemon log
  of a failing run.
- [ ] A viewer is told "The session ended." when a container stops (the channel ends before the daemon's
  watcher says why; `endGrace` in `internal/screensession/session.go` is 500 ms); the page says "The machine
  stopped." when the machine is not running and the daemon gave no reason. The daemon's own reason would be better.
- [ ] The client refuses by name, with a notice, the draw operations nothing sends yet
  (stroke, text, composite, opaque with a brush, masks that are not 1-bit); no GLZ or QUIC
  (real QEMU does not send them with our preferences).
- [ ] Still to show on a real VM: typing in the browser, delay, resizing with
  `spice-vdagent` (Linux), a visible pointer and a graphical desktop; and `vm_screen` and a browser through the web UI
  listener's ticket (the scenarios are written and pass `make e2e-check`). Windows resizing and the clipboard were shown on a real VM on 2026-12-20 (our own agent).
- [ ] A crashed desktop does not end its sessions at once: its viewers' channels end,
  and the session goes 10 seconds later. The daemon does not poll the guest.
- [ ] Sessions do not survive a daemon restart (they are in memory); a viewer reconnects
  by opening a new one.

## MCP endpoint

Terminals and screens for AI clients, with mruby scripts. Approved on 2026-12-16; the plan
is in [.agents/docs/design/mcp.md](.agents/docs/design/mcp.md).

- [x] Step 1: terminal sessions and tools, over stdio and HTTP with tokens (2026-12-16). Docs:
  [docs/mcp.md](docs/mcp.md).
- [x] How to connect an AI client (2026-12-17): the "AI clients (MCP)" page (`/ai`), `web/src/lib/connect.ts`, [docs/mcp.md](docs/mcp.md#connecting).
  Claude Code was run for real against fakes; left for it:
  - [ ] Try the Windows way (`wsl.exe -d NAME -- wei mcp`) from a real Windows Claude Code, and Claude
    Desktop, Cursor and VS Code with the files the page shows (written from their documentation, not run).
  - [ ] Codex and Muse Code (commands, files, `muse mcp add ... --user`, Muse Code's path on Windows, `headers`) were written
    from their documentation and not run.
  - [ ] Try the SSH tunnel (same port at both ends, and another port with `ui.public_urls`) against a real daemon and a real
    AI client; and a TLS reverse proxy. The Host/Origin/WebSocket rules are tested with a forwarder and fakes.
- [x] Step 2: terminal scripts (2026-12-16): `terminal_script` runs an mruby script in a worker process
  (`internal/mcpscript`; `weid script-worker`). Docs:
  [docs/mcp-scripts.md](docs/mcp-scripts.md#scripts-terminal_script). Left for it:
  - [ ] `script_result` and `script_cancel` (scripts that run in the background) were not built: a
    script runs to the end inside the call, and cancelling the request or revoking the token stops it.
  - [ ] Not tried with a real Claude Code, and the namespaces of the worker's sandbox only in the podman
    environment (root daemon); an unprivileged daemon runs the worker as itself (`sandbox="none"` in the log).
- [x] The daemon brings old guest agents up to date (2026-12-17, `internal/engine/incusengine/agentupgrade.go`). Left:
  - [ ] Windows: whether an upgrade ends a terminal there is not known; the daemon waits while one is open.
- [x] Guest agent updates, visible and safe (2026-12-20, [.agents/docs/agent-updates.md](.agents/docs/agent-updates.md)). Left:
  - [ ] A new agent that passes the health check and then fails at the next boot is not rolled back (only the unit's restart policy).
  - [ ] The daemon learns of a guest's own update only at the next probe (Windows: at the next `Ensure`).
  - [ ] The network update is not run on a real Incus (no podman scenario: the container's bridge is Incus's own, inside
    a container, with the daemon outside); the fakes and the loopback tests cover the listener and the agent.
  - [ ] A host firewall that drops input from our bridges silences the network update (nothing created, nothing to clean).
- [x] Kept web terminals (2026-12-16 daemon, 2026-12-17 page; [docs/web-terminal.md](docs/web-terminal.md)). Left:
  - [ ] Shells do not survive a daemon restart (the shell is a process of the Incus exec session, which
    ends with the daemon's connection); a person who restarts the daemon loses them.
- [ ] Windows guests: [.agents/docs/design/windows-guests.md](.agents/docs/design/windows-guests.md) (requested 2026-12-16). Rounds 1 to 3 are written;
  the Windows-only code was proven in part on a real Windows Server 2025 (2026-12-17 and later), see the design page's "What is proven".
  - [~] Real Windows (2026-12-17, Windows Server 2025): first-run steps 1 to 8 pass after three fixes (group member by
    SID, S4U request in one buffer, network-logon fallback; JOURNAL.md 2026-12-17). Not yet run: steps 9 to 14, the
    daemon's own path (`up`), round 2 and round 3.
  - [~] One long session per Windows machine (`internal/agent/mux`, `wei-agent mux`, `host/session.go`,
    guard in `guest/watchdog.go`): the Incus agent of a Windows guest goes deaf after some new connections (virtio-win
    viosock bug, issue 1684), so the daemon starts one exec per boot and multiplexes. Written and unit-tested
    (race detector, fuzzers, a model of the stall: `TestWindowsMachineDoesNotStallTheIncusAgent`,
    `incustest.StallWindowsAgentAfter`); `WEI_AGENT_MUX=on make e2e-podman` runs the whole suite over it on
    a real Incus. Done on the real VM (17 Dec): 40 forced losses, 4 induced stalls, bulk bytes, the ConPTY terminal (build/windows-tmp/real-run.md). Still open: the full suite over the mux on podman (`WEI_AGENT_MUX=on make e2e-podman` was stopped half way: 38 pass; agent_replacement fixed and 3 of 3 with and without the mux; chain_session's 409 after a halt allowed in the scenario, 3 of 3 over the mux); `up`, endurance with a daemon restart, folders and apps on the VM wait for the daemon in the dev distribution to be upgraded; the engine's reads of running Windows VMs now skip the state and take addresses from the session (DAEMON,
    `incus.WithoutGuestContact`; the filtered full read `ListInstancesFullExcept` is not yet tried on a real incusd); terminals: host/guest/fake built (`Client.OpenShell`, target `shell`, ConPTY in `guest/terminal_windows.go` UNPROVEN, pty on Linux), the engine's Windows terminal must use `incus.ShellAgent` (DAEMON); a virtio-win with the fix (tag mm327 or later)
    in images needs the user's decision before anything is downloaded.
    Terminal review (17 Dec, adversary on Linux, Windows read only): four faults fixed with tests (blocked write ignoring a host close, `Fd()` on the pty master, SIGHUP only, descriptors inherited); a Windows terminal now needs its job object; at most 8 terminals per session. Still unproven on the VM: that review's Windows changes, a non-admin or signed-in user's terminal, and that no process is left after Close (JOURNAL 2026-12-17).
  - [ ] **Run it on a real Windows (the rest).** Everything in `*_windows.go` was only compiled and vetted: service, AF_UNIX
    endpoint and ACL, job objects, tokens, `NetUserAdd`, boot state, the upgrade, sftp paths, `shell` and ConPTY. See
    "What is proven" in the design page. `vm_windows_*` scenarios need the capability `windows-image` (HARNESS).
  - [ ] Run round 2 on a real Windows (fixed addresses, firewall rules for forwarded ports, synced folders by virtiofs): see `docs/windows.md` (synced folders, networks) and the first-run list. Open
    questions there: the options of `virtiofs.exe`, a folder as mount point, `netsh` exit status 1 for "no rule",
    whether the IP Helper rows take the prefix as given.
  - [ ] Windows: install the virtio-win folder driver and WinFsp from the agent when a person asks (an image
    without them now works, with the default folder noted as not mounted).
  - [ ] Round 3 (applications and windows through a session helper, item 7 of the design page), left: Store (UWP) apps, `arrange` and `capture`, `launch`/`token` match levels, a way to tell the
    helper's list to refresh on a window event instead of every look, and running it on a real Windows
    (`build/windows-tmp/first-real-run.md`, step 14).
  - [ ] `ssh -c COMMAND` on a Windows machine is refused by name. The command path (`terminalExec`) types a script
    into an interactive terminal and reads marks back; for PowerShell under ConPTY that means PSReadLine's echo and
    cursor sequences between the marks, which could not be tried without a Windows VM, so it was not guessed. The
    fix is a daemon-side way to run a command (a job through the agent) instead of typing into a terminal; the same
    would remove the typed-script trick for Linux machines without SSH.
  - [ ] Not built in round 1: `privileged` as an elevated administrator, the image guide (`docs/windows.md` has
    the settings, not a build recipe).
- [ ] The window switcher of the Screen tab: a dialog drawn inside a window is not listed (only windows are); the switcher is above
  the screen, not beside it. (A Windows VM console needs the daemon to say where the windows are: see "Windows console in the web UI" below.)
- [x] Step 3b: `screen_apps`, `screen_app_launch`, `screen_window_switch`, `screen_windows` (2026-12-16; docs: [docs/mcp-screens.md](docs/mcp-screens.md)),
  and one way to launch on a desktop and on a VM's console (2026-12-17; passes on a real VM: `e2e/scenarios/vm_console_launch.star`). Left:
  - [ ] Windows guests: the tools work on a console when the engine says it has windows
    (`consoleScreen.HasWindows` is false until the Windows agent exists; the fake has
    `SetConsoleWindows`). [.agents/docs/design/windows-guests.md](.agents/docs/design/windows-guests.md) item 7.
  - [ ] X11 consoles could answer window/existing/nothing by reading `_NET_CLIENT_LIST` (Xauthority, the unix
    socket, about 300 lines and a fake X server); Wayland ones cannot without the compositor's own protocol.
  - [ ] A lock that never reaches logind (some window managers never set LockedHint) cannot be seen: menu
    applications then start behind the lock. Said in docs/mcp-screens.md.
  - [ ] The fallback start (a process in the session's scope) runs in the agent's SELinux context; not tried
    with SELinux enforcing (Fedora, Rocky).
  - [ ] "Picture changed" as a launch outcome was left out: the clock and the cursor change pictures.
  - [ ] Windows console: the free-command rule (the machine's own user only) is checked by the Windows agent by SID
    (capability `command-user/1`), proven with fakes only; the daemon refuses a command for an older agent.
  - [ ] A person dragging a window makes `switch` and `close` fail as busy; there is no way to
    reach that through the daemon (one viewer at a time), so only the compositor's tests cover it. Not done: a dialog drawn inside a window is only seen on a picture (an accessibility tree would name it).
- [x] Step 3: screen tools (2026-12-16): `screen_open/_list/_close`, `screen_screenshot`, `screen_input`,
  `screen_windows`, `screen_window_arrange`, `screen_scrollbars`; the web page that lists MCP clients' screens and asks before
  taking a desktop over is the AI clients page. Docs: [docs/mcp-screens.md](docs/mcp-screens.md). Left:
  - [ ] `screen_scrollbars`: pictures of Chromium inner panes, horizontal bars of real programs, Qt overlay
    mode and more themes in `internal/scrollbars/testdata/real` (`go test -tags capture` takes them);
    overlay scrollbars are found only while they are shown, and thumb-only ones at 0.4 to 0.55.
  - [ ] A real Claude Code driving a real desktop (untested), with `screen_script` as well (a console has pictures and input only: no windows).
- [ ] Step 4b: sharing a screen between a person and the AI. A person can WATCH a screen an AI client holds
  (`watch: true`, read-only; see [.agents/docs/screens-internals.md](.agents/docs/screens-internals.md)), and the Screen tab watches by
  itself (2026-12-17). Left:
  - [ ] Several real viewers with input on one desktop (not just watching) is large and belongs to the guest
    server (it takes one viewer today); not built.
- [x] `screen_clipboard` and `screen.clipboard` (2026-12-17). Docs: [docs/mcp-screens.md](docs/mcp-screens.md#the-clipboard-and-a-persons-passwords). Left:
  - [ ] Windows: the guard and the tool are reached only in fakes while the real console screen has `HasWindows()` false;
    nothing has run on a real Windows.
  - [ ] The podman scenarios `mcp_screen_clipboard` and `mcp_screen_clipboard_person` (real GTK, Qt, foot, wl-copy and a
    browser viewer) have not passed yet: the one run that got that far failed on two mistakes in the scenarios, both fixed
    (see JOURNAL.md, 2026-12-17, the clipboard). Run them; then say in docs/mcp-screens.md which
    programs were tried.

## Known limits that could be improved

- [ ] A command typed right after resizing a VM's terminal can see the old size.
- [ ] In VMs, files that root writes to a synced folder belong to root on the host.
- [ ] A guest crash that Incus doesn't report is noticed only after 30 s
  (`Options.RebootGrace`). Shortening it risks mistaking a slow reboot for a stop.

## Queued 2026-12-19 (after the work in progress)

- Sound, in this order (decided 2026-12-20); our own sound server for the Desktop has landed (`internal/agent/pulse`):
  1. Recording (microphone): the browser's microphone, only after the person switches it on for that session and the
     browser's permission; never stored or logged. Desktop: our sound server's record streams (CREATE_RECORD_STREAM, today PA_ERR_NOTSUPPORTED, would map to it; the source `desktop.monitor` is the only one now, a "Microphone" source would be added). Console: SPICE's record
     channel (QEMU's virtio-sound input). Design only, in `.agents/docs/design/screen-audio.md`.
  2. Stream compression: Opus (or another lossy codec the guest agent can encode without libc) for the Desktop's sound
     and for the microphone, instead of plain PCM (190 KB/s while a program plays).
- Windows console in the web UI: the Apps dialog and the window strip for a Windows VM console (the agent's session helper already lists and starts apps and switches windows; the screen reports `windows: false` for consoles). Leave out arranging and capturing windows; say so on the lock screen or a UAC prompt.
- FreeBSD guests, first step: build the agent for GOOS=freebsd (terminal, pw users, syslog reader, stubbed link setup), detect FreeBSD images, set security.secureboot=false, require a managed network, refuse synced folders by name (no virtiofs in FreeBSD yet; 9p untested); verify exec, terminal and file push on images:freebsd/15. Open: our mux over FreeBSD's incus-agent, PTYs without cgo, 9p, the AMD memory hang.
- The console's pointer over a UAC consent prompt was not tried on a real machine (the lock screen's, on the same Winlogon desktop path, was; JOURNAL "The console's pointer over elevated windows").
- Linux X11 sessions for our SPICE agent (resize via XRandR, clipboard via selections): the Windows agent is done (2026-12-20, `.agents/docs/design/vdagent.md`); on Linux the channel is not opened, so `spice-vdagent` can have it. The resize hint (cap 50) is the same message there.

## Lossy pictures on the Desktop (2026-12-20)

Design and measurements: `.agents/docs/design/screen-lossy.md`. Phases 0 and 1 are built (JOURNAL 2026-12-20).

- [ ] Phase 2: a controller driven by acks and arrival-to-paint, per-session caps, quality over time under `tc` throttling; stats in the daemon's relay numbers.
- [ ] Phase 3: MJPEG streams (STREAM_CREATE/DATA/CLIP) for sustained regions (the viewer decodes them; our server does not send them).
- [ ] Phase 4: optional VP8/H.264 helper, only if slow-link bytes stay a complaint.
- [ ] Unmeasured: the encode's CPU in a real guest; JPEG_ALPHA against a real producer; the first lossy picture takes 0.7 s (plan: 0.3 s); a real video of flat graphics saves only 2.7 times (consider a lower colour threshold for hinted surfaces, checked against terminals).

## Sound in the screen viewer (2026-12-20)

Built: playback in the viewer, a **Sound** switch, our own sound server for the Desktop (`internal/agent/pulse`), the daemon's relay, MCP `screen_audio_capture`. Record (microphone) stays refused; microphone and Opus are in "Queued" above.

- [ ] The desktop's sound server: more of the protocol if a program needs it (sample cache for event sounds, `module-*` queries, source-output info once recording exists); a better resampler (linear/box today); per-channel stream volume (the mean of the channels is used); absolute and backward seeks of a stream (ignored).
- [ ] A Chromium and an mpv run against the desktop's sound server (Firefox ESR, GStreamer, `paplay`, `pactl`, ALSA's pulse plugin were tried on a real container).
- [ ] Playwright real-browser check of Opus decoding (the real VM sent PCM: QEMU used raw mode because the test had no Opus capable page; the Opus path is tested with the fake server only for negotiation, not decoding).
- [ ] A real MCP `screen_audio_capture` call against the real VM (tested with the fake only).

## Guest 3D rendering (queued 2026-12-19, after the work in progress)

- [x] Exploration (2026-12-22): `.agents/docs/design/guest-3d.md`, spikes in the JOURNAL. Containers: vtest (virgl over a
  socket) works on llvmpipe and on the GPU through d3d12 on WSL; Venus over vtest fails here (no udmabuf, dozen can't export
  memory); VM paths need a render node or KVM, so none ran. Guest-side GPU composition gains nothing here (no dmabuf on these
  carriers); keep our compositor on shm.
- [ ] **Open items, the plumbing itself:** a first prototype for container desktops, off by default: a per-machine hardened
  vtest helper (never in `weid`), its socket mounted into the machine, `gpu: none|software|host` refused by name on VMs and
  hosts with no renderer, software fallback when the socket doesn't answer, a fake helper that dies, a podman scenario on
  llvmpipe. Needs the owner's answers to the note's open questions first (opt-in, helper per machine or environment,
  Debian's `virgl-server` or our own, `/dev/dxg` in machines, Vulkan on WSL, render-node passthrough on Linux hosts, VMs).
- [ ] Measure on a Linux host with a render node (AMD, Intel, NVIDIA): passthrough, vtest, Venus, Incus `native-context`.
- [ ] GL for Linux VMs over vsock (relay spike 2026-12-22, guest-3d.md): virgl over vtest works inline with no fd passing and
  no Mesa patch (server under a seccomp profile denying `memfd_create` falls back to protocol 0); 1.9x to 4.3x slower than
  shared memory on read-back frames, about 1 GB/s caps a read-back 4K desktop near 25 fps. Needs: a host helper on AF_VSOCK
  (CID to machine, closes any fd, refuses protocol-3 commands), a static guest forwarder, real vsock numbers on a KVM host.
  Venus can't go this way. `virgl_test_server` leaves a zombie per client (a long-lived host server must reap them).
- [ ] Frame codec policy (guest-3d.md, "Relaxed range coding"): keep lz4+xor at 250 MB/s and up; at 25 MB/s and under,
  or frames over about 1 MB, the rANS front end (4 or 8 interleaved states, static per-block tables), `auto` with spare host workers.
  Pick per frame by min(cpu fps, link / recent bytes). Unmeasured: the crossover between 25 and 250 MB/s, real vsock, real
  content; parametric tables and a cheaper encoder search are untried.
- [ ] **Study 1, render on the host:** in the test distribution, plain QEMU with `virtio-gpu-gl` and Venus; does virglrenderer
  run on Mesa's dozen (Vulkan over D3D12, `/dev/dxg`), on lavapipe, or not at all? `vkcube` in a Debian guest, measured.
  Frames go to the browser as today; screenshots and AI clients keep working without a viewer.
- [ ] **Study 2, render in the browser:** a vtest server in a container receives virgl commands from Mesa and replays a simple
  GL program in WebGL2 in the browser, using donpositor's VirGL player (`internal/virgl`); measure the round trips (fences,
  readbacks, mapped memory). Venus would map onto WebGPU (SPIR-V to WGSL). Needs path 1 as the fallback when nobody watches.
- Venus vs virgl (reasoned, not measured): on the host Venus should win (thin Vulkan serialisation, SPIR-V passed through,
  explicit sync so few round trips, blob memory mapped into the guest so no transfer copies; GL apps through Zink). In the
  browser it is mixed: the guest writes mapped memory without commands, so a remote renderer needs dirty-page tracking and
  sends it over the network, while virgl's explicit transfers say what moved. Start study 1 with Venus, study 2 with virgl;
  try Venus over WebGPU after, measuring the mapped-memory traffic.
- [ ] Incus's own `gputype: native-context` (QEMU 11, egl-headless, a host DRM render node): offer it on Linux hosts with an
  AMD or Intel GPU; refuse it by name where there is no render node (WSL has only `/dev/dxg`).

## Ideas

- [ ] VM snapshots that include memory.
- [ ] Scheduled snapshots.
- [ ] Catalogue boxes (PostgreSQL, MariaDB, Valkey, NATS, RustFS, SeaweedFS, k3s): plan in
  [.agents/docs/design/catalogue-boxes.md](.agents/docs/design/catalogue-boxes.md), decided 2026-12-24 (recipes, MariaDB, a fixed password allowed, `wei/<name>`, team recipes in `/etc/wei/catalogs/`, upstream-supported versions).
  - [x] Phase 1 (2026-12-24): `internal/catalog` (loader, hashes, embedded `base`), `internal/catalog/build` (a NIC-less build
    machine reaching only the recipe's egress list), the `catalog` source of `/boxes/:create`, `GET /box-catalog`, `wei/...`
    resolved on `up`, `wei box catalog list|show|build`, `box outdated|update` for catalog boxes, a badge on the Boxes page;
    `docs/catalog.md`. Podman `catalog_base_build` passes. This is the ready-made box with an SSH server (`wei/base`).
  - [ ] Unproven: a VM build and an arm64 build on a real Incus; a daemon killed mid-build on podman (fake reclaim test only);
    an e2e check that a build script can't reach an unlisted host (unit level: no NIC, rules from the list); a Playwright test
    of the badge and Source row (no catalog box in the mock).
  - [x] Phase 2 (2026-12-24): `service/1` (first boot, quiet readiness: the socket table, then `exec` only until it answers),
    `<machine>-credentials` secret volumes (others join with `i.volume ..., kind: :secret`), `i.service_option` (a fixed
    password kept like `sensitive_env`), `Machine.service`, the Service pane, change-log kind `service`; `wei/postgres` (16, 17),
    `wei/valkey`, `wei/nats` (2.15.4, pinned). Podman scenarios for all three pass (a second machine connects with the secret).
    Fixed on the way: phase 1's download step ignored the build proxy.
  - [ ] Phase 2 unproven or open: `isolation = :peers` host names on a real Incus; VM and arm64 builds; `wei package` of a service
    machine carries the first-boot mark; re-creating a service machine with its old volume's password (reasoned only); NATS warns
    about a plaintext password in its config (0640 root:nats); each
    podman scenario ran once; the full Playwright suite was not run.
  - [x] 2026-12-25: the `catalog-build` name collision fixed by a namespace for daemon-owned instances (`api.DaemonOwned`,
    `daemon:catalog-build`; plugins use it too; proven on the fakes); PostgreSQL 18 (default stays 17; podman passes for 17 and 18).
  - [x] 2026-12-25, phase 3: `wei/mariadb`, `wei/rustfs`, `wei/seaweedfs`, PostgreSQL 15 and 19, team entries from
    `/etc/wei/catalogs/` named `catalog/NAME` (`team/` is a namespace people already use), `GET /box-catalog/problems`, grants
    (`nesting`), published credentials (`service-publish/1`). Podman passes once each for mariadb, rustfs, seaweedfs, postgres.
  - [x] 2026-12-25: `wei/k3s` proven by hand in an unprivileged nesting container in the `wei` distro (node Ready, a pod Running,
    the kubeconfig reached from another machine; survives halt/up). Fixed: `PublishCredentials` refused a credentials volume the
    Vagrantfile made first (`madeCredentialsOf`, with a test).
  - [ ] Run `catalog_service_k3s` itself with `--target host` in the `wei` distro (its token-in-no-log checks are unrun on a real
    Incus); a fake scenario for publishing into a Vagrantfile-declared credentials volume.
  - [ ] Box parameters (the owner's decisions, 2026-12-25): any box (catalog, team, packaged) declares parameters, each build time or
    machine time; asked in the launch and build dialogs and by `wei up` on a terminal, given by the Vagrantfile, refused naming each
    missing one otherwise; `secret: true` allowed (hidden, never logged, in the secret volume). Design written
    (`.agents/docs/design/box-parameters.md`); 13 open questions for the owner. Phases: 1 machine-time non-secret (`options:`
    becomes `parameters:`, `i.parameter` with `i.service_option` kept as an alias, a `<machine>-parameters` volume, prompts, launch
    dialog); 2 secrets; 3 build-time answers as box variants; 4 packaged boxes (`provision.parameters`; test first whether Incus
    merges an imported archive's properties); 5 replaced by the box lifecycle design. All 13 questions answered 2026-12-25 (the recommendations; recorded at the doc's end).
    - [x] Phase 1, 2026-12-25: `parameters:` in service entries, `MachineSpec.parameters`, `i.parameter` (`from_env`, `ENV[...]`,
      `from_file`, base64; `i.service_option` gone), the `<machine>-parameters` volume and `WEI_PARAMETERS_DIR`, `wei up -P` and
      `--ask-all` and prompts, the launch dialog's Parameters group, Launch on an unbuilt catalog entry; `apply: refuse` for all (a
      changed fixed password is now refused too). Podman passes for postgres, mariadb, nats, rustfs, seaweedfs.
    - [ ] Phase 1 left: `Machine.parameters` as a read view on the machine page; no built-in script reads `WEI_PARAMETERS_DIR` yet;
      an older agent ignores it; k3s on a cpuset host. Proposed (the owner to see): parameters only on service entries for now (the
      owner chose every box: non-service entries and packaged boxes come later); machine names over 52 characters refused when the
      box has parameters.
      - [ ] Box lifecycle (the owner's idea, 2026-12-25): every box declares its launcher (how the app runs) and hooks (first start /
    configure, upgrade, backup / restore); a setting changed after launch prompts to restart the app instead of being refused. Design
    written (`.agents/docs/design/box-lifecycle.md`); the owner followed all 14 recommendations (2026-12-25). Phases: 1 the `lifecycle:` declaration (service's
    unit/ready/data and first_boot move in; hooks shipped in the image; `lifecycle/1` replaces `service/1`), 2 configure and restart
    (`apply: refuse|none|configure|restart`, pending restart, `wei app restart`, a web banner; k3s's two options become `configure`),
    3 backup and restore, 4 exec launchers, packaged boxes, an MCP grant, 5 `wei upgrade` by Incus `rebuild`.
    - [x] Phase 1, 2026-12-25: `catalog.ParseLifecycle`, the 7 service entries moved into `lifecycle:` (`first-start.sh`), hooks copied
      into the image at `/usr/lib/wei/hooks`, `lifecycle/1` replaces `service/1` and `service-publish/1` (an older agent fails `up`).
      Every built service box is now outdated (`wei box update`). Podman passes for every service but k3s. `provision.lifecycle` and
      `wei package --lifecycle` moved to phase 4 (they need parameters phase 4).
    - [x] Phase 2, 2026-12-25: `apply: none|configure|restart` (refuse stays the default), the configure hook (once per `up`, before
      first start; exit 3 reverts), pending restart decided in the guest (`lifecycle-apply/1`), `Machine.lifecycle`/`parameters`,
      `:restart-app`, `wei up --[no-]restart-app`, `wei app status|restart`, the web banner and restart dialog, the Parameters card;
      k3s's two options are `configure`; valkey `databases` (`restart`) proven on podman. Real bug fixed: pending stayed 90 s after a
      manual restart (`toldPending`). Proposed decisions in "As built: phase 2" of `box-lifecycle.md`.
    - [ ] Phase 2 leftovers: rerun the full `-race` suite; a test for the MCP `observe_status` restart-pending line; run the web UI
      against a real daemon; decide whether `lifecycle.last` needs an explicit "failed at" field (the web view guesses); run
      `catalog_service_api` on a real Incus (fake-only today); the 27 screenshots `docs-screenshots` rewrote in passing.
    - [ ] The secret mask is exact-value only (base64, upper case or a split line slip through); rename the change-log action
      `first_boot` to `first_start` (owner: either is fine; taken); `catalog_service_postgres` takes about 9.5 of its 10 minutes (owner 2026-12-27: it shouldn't take that long; 2026-12-28: 9m40s -> 4m39s: the catalog build publishes without compression (gzip took 27 s per box) and the scenario overlaps builds. Owner: the disk cost, about 3x per catalog image; 2026-12-28 measured: zstd is 8.1 s against 4.2 s uncompressed and 28 s gzip, 263 MiB against 891, so the build asks for zstd (4m47s; JOURNAL.md); the `.deb` recommends `zstd`, and a host without it stores the box uncompressed; 2026-12-28 owner: `package` asks for zstd too, same fallback: done, on a Debian machine with PostgreSQL none 5.1 s and 1060 MiB, gzip 33.8 s and 395 MiB, zstd 8.9 s and 374 MiB). Open: the Windows image builder (`winbuild`) still takes the server's default (gzip), and a packaged Windows machine takes zstd without a measurement: Windows images are not measured, since the podman target has no VMs (needs `--target host` with KVM). `box add` of a file (and of an `https` address) now reads zstd as well as gzip and plain tar, told from the magic bytes, with the volume import's decoder and 128 MiB window bound (`internal/box/unpack.go`): done 2026-12-29, so an image from `incus image export` is taken; unit tests in `internal/box` and `incusengine`, no e2e scenario adds a box from a file.
  - [x] 2026-12-25: k3s options `kubeconfig_mode` (default 0600; owner rw or r, group and others r or nothing) and `kubeconfig_group`
    (default root; must exist in the machine, never created), applied at first boot. A changed service option is now refused after the
    machine is made, for every service entry (it was silently ignored); proposed, as there is no re-apply path.
  - [x] 2026-12-25: `catalog_service_k3s` done by hand on a real Incus with cpuset (the `wei` distribution): mode, group, a changed
    option applied without a restart (same k3s PID), a missing group refused on `up` and at first start, the token in no log,
    halt/up. The `vagrant` user's group exists at a service's first start (`kubeconfig_group = "vagrant"` gave `root:vagrant 600`).
  - [ ] Document `kubeconfig_group = "vagrant"` in `docs/catalog.md`.
  - [ ] Let the host target run egress scenarios (today it needs python3 and an `egress_test` weid), or give `catalog_service_k3s`
    a variant without `origin_start`: the build's egress-origin checks are unrun on a real Incus with cpuset.
  - [ ] Decide: options first-boot only and refused when changed, or a generic re-apply (`reconfigure:` steps; see box-parameters
    question 12). A changed fixed `password` is still silently ignored.
  - [ ] k3s first start: CoreDNS and metrics-server sit in `CreateContainerError` for 1-3 minutes (native snapshotter); consider a
    readiness wait for `kube-system`; the first `halt` hit the 30 s stop timeout.
  - [ ] What SeaweedFS's unpassworded master, volume, filer and gRPC ports accept from a stranger (they bind to 127.0.0.1) is untried.
  - [ ] Optionally reload `/etc/wei/catalogs` without a daemon restart.
  - [x] 2026-12-25: the Boxes page Catalog section (table, build dialog, refused entries; mock only).
  - [ ] Offer `check_base` in the Catalog section; a catalog event (the page refetches on `boxes`).
  - [ ] API: a field on `Operation` telling a Windows `box_create` from a catalog one (the page uses `environment` being set).
- [ ] USB and the catalog in the native (WinUI) client (USB in Settings next to Volumes; the Catalog a Boxes-page section).
  - [ ] The base recipe's egress list relies on Debian 13's cloud image naming only `deb.debian.org` (port 80); recheck when the base changes.
- [ ] OpenRC: `connect` before the init system is ready still starts a detached agent (`install` ends it now, but the
  early copy is not prevented as it is for systemd).
- [ ] Web UI behind a dev tunnel and identity-aware proxies (2026-12-18, see JOURNAL): not tried against a real dev tunnel, IAP or
  Cloudflare Access; `mcp_url` of a new token is still the loopback address; a WebSocket that a proxy refuses says nothing of why (the
  event stream says it).
- [ ] Log in with the identity an identity-aware proxy asserts (verify its signed JWT: Google IAP `X-Goog-Iap-Jwt-Assertion`, Cloudflare Access `Cf-Access-Jwt-Assertion`) instead of, or beside, the login link. Not built: today the identity headers are ignored and the link is the only way in.

## Funnel (owner, 2026-12-27)

- [x] Build Tailscale Funnel (2026-12-27; "Funnel: as built" in `.agents/docs/design/tailscale-membership.md`, with the PROPOSED choices for the owner to confirm).
- [x] Funnel in the change log (2026-12-28: kind `funnel`; open, close, decline by a person, the daemon's endings and `error`; tests, scenarios, docs).
- [ ] Funnel: a first run on a real tailnet, by a person and watched (the public path, the certificate and the `funnel` attribute are not provable here); and the web UI host device's "never Funnel" test, when that device is built.

## Zone DNS through the guest agent (owner, 2026-12-28)

- [x] Design written 2026-12-28 (`.agents/docs/design/agent-resolver.md`: phases 0 to 5, 15 questions). Owner: all 15 as recommended (2026-12-28). Open finding: Docker/Podman/k3s inside an isolated machine lose DNS (a loopback nameserver is ignored).
- [x] Phase 0 done 2026-12-28 (measured on real images on the podman target: Debian 13 with and without resolved, Ubuntu 24.04, Fedora 43, Alpine musl 1.2.5 and 1.2.3, Rocky 9, NetworkManager, Docker; results R1 to R22 in the design). Changed, PROPOSED (the owner confirms): non-isolated machines on resolved get a delegate file (258+) or a dummy link `wei0` (255 to 257), because a global `DNS=` sends every name to us (R4); no `SO_REUSEPORT` or descriptor handoff (the gap is 40 to 46 ms, R17); the resolver answers only loopback and own-address sources (R15); containers are `partly` covered (R19); a restart, never a reload, of resolved (R7).
- [ ] Owner: questions 16 (a dummy interface `wei0` for non-isolated machines on resolved 255 to 257, or the hosts fallback only) and 17 (names with a dot, such as `api.web`, under resolved: document, do not emulate the search) in `.agents/docs/design/agent-resolver.md`.
- [ ] Phase 0 left unmeasured: Windows (everything), VMs (no KVM on the podman target), the `dummy` module and the martian rule on other kernels, Docker's default bridge under the real isolation firewall, Podman and k3s pods, kube-proxy's `route_localnet`, Arch and Debian 12, desktop images with NetworkManager and resolved together, Node and browsers.
- [x] Phase 1 built 2026-12-28 (design: "As built: phase 1"): `resolver/1`; the agent's DNS server on `127.0.0.57:53` (UDP and TCP), zone records pushed by the daemon (`internal/egress/resolver.go`), isolated machines `via none` and `via proxy` (resolved drop-in, or a plain `resolv.conf`, or a file of ours when resolved has no link), non-isolated machines (delegate file on resolved 258 or later, else the hosts fallback), `EgressMachine.resolver`, `wei egress status`, the web page, scenarios `egress_resolver_zone` (fake, podman) and `egress_resolver_system` (podman). Transparent machines are untouched (gateway DNS and `Hosts`). Found: resolved ignores its global servers on a machine with no link (`alone`).
- [ ] Phase 1 unproven: resolved 258 or later (delegate file, only a fake `systemctl`), Fedora, Rocky, Alpine, Ubuntu and NetworkManager machines for the whole of phase 1, a real flood against the 1000 a second limit, the removal of the delegate file (reload or restart), a non-isolated machine under the hosts fallback outside Debian 13, Windows (no resolver; keeps the hosts block), VMs.
- [ ] Phase 1 leftovers: the environment's `machines` list shows isolated machines only, so a non-isolated machine's resolver is visible in `GET .../machines/{machine}/egress` and not on the environment's page (decide whether the list should include them); audit is the agent's counter only (`refuse`, once a minute, no names); the 30 s re-check is in the agent already (phase 4 had it).
- [x] Phase 1b built 2026-12-28 (design: "As built: phase 1b"): a dummy link `wei0` (`198.18.57.1/32`, marked by its alias `wei-agent resolver link`) for machines that are not isolated on resolved 255 to 257, set in resolved over D-Bus for `~wei.internal` only; hosts fallback with the reason when it can't be made or a foreign `wei0` exists; scenario `egress_resolver_link` (podman: Debian 13 and Ubuntu 24.04). Names with a dot (question 17): documented, not emulated; the owner decided "don't expand" (2026-12-28).
- [ ] Phase 1b unproven: a kernel without the `dummy` module, NetworkManager or networkd taking `wei0`, VMs, resolved older than 255 (Debian 12, Ubuntu 22.04: the hosts fallback). The owner accepted the proposed choices of phases 1 and 1b (2026-12-28).
- [x] Phase 2 built 2026-12-28 (design: "As built: phase 2"): outward names to the daemon over the agent channel (`/v1/resolver/control`, one stream per question, coalescing, no answer cache), judged by the same `lookupWhy` as the gateway (parity table test), a name-by-name audit, the held lookup; transparent and proxy machines point at the agent (Windows and agents without `resolver/1` keep the gateway). The owner accepted its 10 proposed decisions (2026-12-28).
- [ ] Phase 2 unproven: real floods against the limits; the 24-stream and 256-waiter caps with questions held for minutes; an agent restart with a held question; the first-question race has only scenario coverage.
- [x] Phase 5a built 2026-12-29 (design: "As built: phase 5a"): the Windows agent runs the resolver on `127.0.0.57:53`, says `resolver/1`, and for an isolated machine sets the DNS server of its managed interfaces to it with `netsh` (through the network manager, which keeps the record and puts DHCP back); hosts fallback in `drivers\etc\hosts` with CRLF while not covered; coverage lines `Windows DNS Client` and `hosts file (fallback)`; the DNS Client's cache is flushed when pointed and when the records change. A Windows machine that is not isolated is refused (409 `unsupported`, field `mode`) and keeps today's behaviour. **Nothing ran on Windows**: fakes of netsh, ipconfig, the lookup and the hosts file; `GOOS=windows` vet, build and test compile.
- [ ] Phase 5a unproven (a person on a real Windows guest): `127.0.0.57:53` free for SYSTEM to bind (ICS, hotspot, Hyper-V and WSL network services, a DNS role); `netsh` taking a loopback address as an interface's DNS server and the DNS Client using it; the probe through `GetAddrInfoW`; the DNS Client's caching of positive and negative answers from a loopback server (SOA minimum 5 s may be ignored; the agent flushes on every change); `ipconfig /flushdns` from SYSTEM; LLMNR, mDNS and NetBIOS racing the resolver; Defender and the hosts file; a restart and an upgrade of the agent; DHCP reset of a static interface.
- [ ] Phase 5a, owner: (1) PROPOSED decisions in the design (mode `zone` refused and a former resolver taken away; the resolver wins over the host's `DNS` list; no LLMNR/NetBIOS changes; no re-assertion of the interface DNS); (2) **short names**: `web` alone does not resolve through the DNS Client while covered (the hosts block gave it): choose the global `SearchList` registry write with put-back, or the agent answering one-label names from the records' short names (needs Windows to send them).
- [ ] Phase 5b (not started): NRPT rule for `~wei.internal` for a Windows machine that is not isolated (`Add-DnsClientNrptRule` or the `DnsPolicyConfig` registry key written without PowerShell); until then such a machine shows resolver state `unsupported`.
- [ ] Phase 3 (the owner, 2026-12-29: waits for Windows phase 5a): remove the gateway's DNS, `wei-isolate`'s verify of it and the config key; note the gateway answers FORMERR for a 64-byte label where the new path answers NXDOMAIN. Phases 4 and 5 after.
- [x] Phase 4 built 2026-12-29 (design: "As built: phase 4"): inotify of the pointing's files and the displacement counter, warning and `attach` line; `egress.dns.limits` (120 distinct unmatched names and 20 long-label names a minute, `-1` off); PTR answered locally for the records' addresses; NetworkManager (`dns=none` drop-in) and `dhcpcd` (`nohook resolv.conf` block) takeover for isolated machines; scenarios `egress_resolver_displaced`, `egress_resolver_netmgr`; three fuzz targets.
- [ ] Phase 4 open: the `udp/53` counter (goes with phase 3: it needs the gateway's redirect gone, a `wei-isolate` operation and verify entries); **the budgets' defaults were not measured on real traffic** (look at a development machine on `dns.gate: connect`: the 20 long-label names a minute may be too few); unproven: `systemctl reload NetworkManager` and `dhcpcd -n` on a network that changes, inotify on other kernels, Fedora/Ubuntu desktops; `dns.limits` is not shown in `EgressSettings` (config key only).
- [ ] Phases 3 (the gateway's DNS goes: may follow now, with 5a unrun on Windows) and 5b are not started.

## Flaky tests seen 2026-12-28 (fix after the current work settles)

- [x] `internal/tailnet` `TestAnEnvironmentKeyIsHandedToTheProgram...`: fails often at `-count=30`, sometimes alone (polling in `envkey_test.go`). Done 2026-12-28: a real bug: after the program answered, the key stayed pending until `SetEnvKey` woke up, and a program that polled again in that gap was given it twice; `KeyStored` now clears it (`TestAnAnsweredEnvironmentKeyIsNotHandedOutAgain`).
- [ ] `internal/engine/incusengine` `TestShutdownDuringEnvironmentSnapshot/finishes_within_the_bound`: failed once under load. Looked at 2026-12-28, not reproduced (more than 1000 runs under 32 busy loops, `-cpu 1,2`), and the code reads right; the same load found and fixed three other incusengine flakes (below). Reopen with the failure text if it comes again.
- [x] `internal/rest/provision` `TestRestartAppRefuses...`: TempDir cleanup error once under load. Done 2026-12-28: the test left an `up` running and the harness never stopped its operation manager, so the operation wrote into the folder being removed; the test waits for it and the harness shuts the manager down in a cleanup (not a daemon bug: the daemon shuts its operations down).
- [x] `web/tests/usage-charts.test.tsx`: 5 s timeouts under load (about 17 s alone for 13 tests). Done 2026-12-28: the tests passed `model={answer(...)}` inline, and Solid re-ran `fromAPI` on every read of `p.model` (about 1 s a render); the model is now built once before `render`: 13 tests in 1.9 s, not 17.5 s.
- [x] `internal/agent/guest` `TestProxyTurnsRequestsIntoOpenings`: seen again, once in a non-race run during G2; passed 3 of 3 alone (also listed under 2026-12-25). Done 2026-12-28: the fake host closed the stream right after its answer in the absolute-form case, and a Close before the agent's own fin sends a reset that drops the unread answer ("unexpected EOF"); the real host finishes its side and waits (`relay.go` `finish`), the fake now does too.
- [x] `internal/rest/provision` `TestEgressSpecValidationAndEvents`: once in the full race run, the stream's second event was `egress`, not `snapshot` (egress_test.go:246); 30 of 30 alone. Probably an earlier change's event reaching a new subscriber before its snapshot. Done 2026-12-28: a real bug against the API's promise that `snapshot` is the first event: `withOverviewEvents` let a change signalled between its subscription and the snapshot go first; it now says nothing before the first event (`TestAnOverviewEventNeverComesBeforeTheSnapshot`).
- [x] Found by the same load, 2026-12-28: `TestMachineFilterOfOperationsAndChanges` (the helper spun without sleeping for an operation to end: "machine is busy"), and in incusengine `TestKilledDaemonFinishesReplacingSnapshots` (a real bug: `resumeOp` failed an operation when housekeeping held its machine at that moment; it now waits up to 30 s, `TestRecoverWaitsForHousekeepingThatHoldsTheMachines`), `TestRefusedLaunchNeverDeletesASpecPutMeanwhile` (the first `up` had to still be running) and `TestTheServiceStateIsFollowedAndOnlyRealChangesAreLogged` (the first "ready" line exists only when the watcher saw "starting" first).
- [x] `web/e2e/volumes.spec.ts:217` "a volume is deleted only when its name is typed": once in an 11-spec run, a console 404 for `GET .../volumes/scratch/snapshots` after the delete (the page asks for a deleted volume's snapshots); 5 of 5 alone. Likely a real race in the page: stop asking once the volume is gone, or treat its 404 as gone. Done 2026-12-28: the `volumes` event invalidated every volume's snapshots (and files) while the deleted volume's card was still mounted, so it refetched at once; `applyStateEvent` now drops the queries of a volume the event no longer lists (`web/tests/state.test.ts`).
- [x] `internal/egress` `TestAnUnknownNameIsAQuestionForAPersonAndTheLookupWaits`: the whole-tree run panicked "test timed out after 10m0s" (the test itself had finished; its cleanup, `Service.Close`, waited for a WaitGroup for ever). Done 2026-12-31: a real race, `Close` closed and forgot the gateways, then a reconcile that had already read the machines opened them again and nobody closed their listeners; `syncGateways` now opens none once `Close` has run (`TestAReconcileThatStraddlesCloseOpensNoGateway`, failing without the fix).
- [x] `internal/engine/incusengine` `TestAStoreThatIsNotRunningIsToldApartAndNothingIsLostWhenItReturns` (observability O2): "timed out waiting for one" under load. Done 2026-12-31: the test, not the product: the status says `following` at the guest's hello, before journalctl has read where the end is, so an entry added then falls before `--lines=0` and is never read (reproduced by delaying the fake's start by 300 ms); the fake journal now fixes its place in the call that counts the follow and the twelve log tests wait for `Follows() > 0` too (`waitFollowing`).
- [x] After Gossip G2: list every `plugin_*` error code (`plugin_down`, `plugin_off`, ...) in the OpenAPI error-code enum (2026-12-28): the plugin codes and 25 other codes (volumes, tailnet, funnel, sign-in) were missing and are listed with their statuses; `plugin_off` and `funnel_confirm_url` join the field-error enum; `TestEveryErrorCodeIsInTheOpenAPIEnum` (`api/codes_contract_test.go`) fails when a `Code*` constant is in no enum; `npm run gen` done. The gossip `sync` 429 carries no code (the plugin's own refusal).
- [x] 2026-12-30: full `make e2e-podman` after the second round of fixes: 243 passed, 0 failed, 26 skipped (vm, btrfs, cpuset, logd, real tailnet) in 4h02m. Was: rerun the full `make e2e-podman` after the second round of fixes (resolver restart retried, `resolver_dns` direct, Incus connection kept on a ended context, snapshot restore in the tailnet list, shared-volume start retried). The bounds PROPOSED in JOURNAL 2026-12-30 (up.go 1 minute, idmap retry 2 minutes) are guesses.
- [x] 2027-01-01, `certs` phase 7, the environment CA and the inspection CA (cert-manager-plugin.md, "Phase 7"): two roots in `ca.json` (version 2; an earlier file is made again), the environment CA
  name-constrained to the zone and the peers range on the root itself and in what the plugin issues (a name outside it is refused, naming `names/N` or `csr/dns_names/N`), signing the internal issuer; the
  inspection CA excluding both, signing the inspection issuer. Machines trust the environment CA system-wide while `certs` is on (agent `egress-env-ca/1`, `/v1/egress/env-ca`, files `wei-env-<tag>`), the
  inspection CA only while a rule inspects. `GET /certs/ca/{kind}`, `POST /certs/ca/{kind}/rotate`, `wei certs ca`, two cards in the Certificates section, `EgressMachine.environment_trust`.
  Rotating the environment CA revokes what it signed as `rotated` and the agent reissues and reloads; the environment CA goes to **every machine with an agent**, isolated or not (the engine's list of all
  machines), and a rotation has Gossip renew its service certificate (`certs.Client.Rotate`). Open for Gossip (not touched: its files are another helper's): `wei-agent gossip setup` still sets
  `http.<url>.sslCAInfo` to the environment root file (redundant on a machine that trusts the environment CA, and it keeps naming the *old* root after a rotation until setup is run again: drop it when the
  system trust has the root); `docs/gossip.md` should say a machine needs no trust step; a Gossip that is not running during a rotation renews at its usual time. Open: the web UI has no row for an ordinary
  machine's trust (the Network table is the isolated machines'; the API has `environment_trust`). Open: NSS/Java/Windows/Apple/BoringSSL
  were not checked for root name constraints (issuance-side refusal is the guarantee there); a Windows agent's two-CA trust is unrun; the screenshots in docs/images/web-ui were not retaken.
