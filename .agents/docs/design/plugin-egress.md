# Plugin egress: a plugin's container as a subject of egress (design, 2026-12-29)

Status: **a design; nothing of it is built.** It is the first step of Gossip's G4 ([gossip.md](gossip.md), "G4. Remotes, fetch and the
policy", and the open question 9 there: "write that note before G4 and ask the owner then") and the row `egress:<rule>` of T4 in
[third-party-plugins.md](third-party-plugins.md). One design serves both, as those two documents say. It adds to [egress.md](egress.md),
which knows machines only, and does not change what that document built.

How to read the marks. A claim about this repository was read in the code on 2026-12-29 and names the file. **(not verified)** marks a claim
about something nobody ran (a real Git, a real server, a real Incus with this change), a number that is a proposal, or a file that does not
exist yet. **PROPOSED** marks a decision that is mine where the documents leave room; the owner confirms or changes it ("Open questions for
the owner", at the end, has a recommendation for each). The last section lists what I did not verify.

## The design in one page

| # | What | Proposed |
|---|---|---|
| 1 | **Subject.** The pair (environment, plugin) is one subject: one container, one proxy, one set of rules. It is keyed in the **person's environment**, under the name `plugin:<name>`, which no person can give a machine (`ValidName` refuses `:`). It is **not** under `api.DaemonOwned`. | "Who the subject is" |
| 2 | **Way out: the proxy only.** The container has no card and never gets one; the agent in it runs the same loopback proxy as in a machine. `transparent` and UDP do not exist for a plugin. | "Modes" |
| 3 | **What a plugin may ask for is a list in its manifest** (`egress:<host>:<port>`, named hosts, TCP), accepted by a person with the plugin. A destination outside the list is **refused with no question**; one inside it is a question a person answers, as for a machine. A first-party plugin may also have **daemon rules**: destinations a person confirmed in the plugin's own feature (a Gossip remote). | "Rules" |
| 4 | **Who writes rules: a person, and the daemon on a person's confirmed word. Never the plugin, a Vagrantfile, an MCP token, or a setting.** An environment-wide allow rule of a person **does not reach a plugin**; an environment-wide deny rule does. | "Rules" |
| 5 | **Credentials stay in the daemon**: a daemon rule inspects the connection (needs `certs`) and the host adds the header; the plugin's request carries none. | "Credentials" |
| 6 | **DNS: nothing in the container.** The host resolves the name the proxy was given and drops private answers; no resolver runs in a plugin container. | "DNS" |
| 7 | **The private-address policy is egress's, unchanged**: loopback, private, link-local, the host's own addresses, Incus and the daemon are refused whatever a rule says. | "Private addresses" |
| 8 | **Limits** are egress's (connections, questions, bytes a second) with smaller defaults for a plugin; the manifest may lower them, never raise. | "Limits" |
| 9 | **Audit**: every rule change is a line of the change log in the person's environment; traffic is in the egress log with the plugin named. | "Audit" |

## What there is today (read in the code)

| Fact | Where |
|---|---|
| A plugin's container is made with `Profiles: []`, a root disk and its volumes, and **no card**: the engine removes the container if Incus gives it a `nic` ("the plugin's container has a network card ... it was removed"). The only interface is `lo`. | `internal/engine/incusengine/plugin.go`, `makePluginInstance` |
| The agent in it is installed through Incus (no network needed) and upgraded as a machine's is, so it has `egress/1` and `egress-ca/1` when the daemon's has. | `plugin.go`, `waitPluginAgent`; `internal/agent/api/egress.go` (`CapEgress`, `CapEgressCA`) |
| The plugin's program is a **job** the agent starts. Its environment is the agent's minimal one (`PATH`, `HOME`, `USER`, `LOGNAME`, `SHELL`, `TERM`) plus the spec's `Env`; `PluginRun` passes only `WEI_PLUGIN_ENV` and `WEI_PLUGIN_CALLBACK`. A third party's goes through the shim, which hands on `os.Environ()` and adds `HOME`, `WEI_PLUGIN_DATA` and `WEI_SETTING_*`. **So the files the egress agent writes in a machine (`/etc/environment`, `profile.d`, apt's config) never reach the program: the daemon must name the proxy in the job's environment.** | `plugin.go`, `PluginRun`; `internal/agent/guest/runner_unix.go` (the `env` map, near line 300); `cmd/wei-plugin/shim_linux.go`, `runShim` |
| A manifest with `egress` is refused ("a plugin's rules for the network are not built: it has no network card"); a third party's package with an `egress` field is refused ("a way out is a power of its own, not offered yet"). The permission id `egress:<rule>` and its sentence ("May reach NAME on the network.") exist and are unused. | `internal/plugin/manifest/manifest.go` (near line 474), `thirdparty.go` (`forbiddenFields`), `permission.go` |
| The egress service keys everything by (environment, machine): rules, questions, lookups, counters, the audit, the CA's trust. A rule with an empty `Machine` is **the whole environment**: `appliesTo` is `r.Env == q.Env && (r.Machine == "" \|\| r.Machine == q.Machine)`. | `internal/egress/policy.go`, `appliesTo` (near line 528); `rule.go` |
| The machines it serves come from `engine.Egresser.EgressMachines`: the engine's cache of machines plus the catalogue's build machines. **A plugin's instance is not in that cache** (it has no `user.wei.machine` key), so no list of machines holds it. | `internal/engine/incusengine/egress.go`; `plugin.go` (the comment at the top); [plugins.md](plugins.md), "Identity" |
| **The precedent**: the catalogue's build machine is `alone`, has no card (checked), `via proxy`, rules of `Source = daemon` made by `Service.SyncDaemon`, nobody asked. It lives under `api.DaemonOwned("catalog-build")` because **no person owns it**. | [catalogue-boxes.md](catalogue-boxes.md) ("Isolation", "As built: daemon-owned instances"); `internal/egress/service.go` (`SyncDaemon`); `internal/daemon/egress.go` (`buildEgress`) |
| What `SyncDaemon` does not do (and plugins need): it makes a **new rule id at every call** (`newID()`), takes **no credentials** (`RuleFromSpec` has none; values are set only by `AddRule`/`UpdateRule`, keyed by rule id), writes nothing to the audit, and sets `CreatedBy` to `"catalog"`. | `internal/egress/policy.go` (`SyncDaemon`); `internal/egress/api.go`; `secrets.go` |
| A daemon-owned environment is exempt from the change log: `ForgetEnvironment` writes no line for one. | `internal/egress/service.go`, `ForgetEnvironment` (near line 785) |
| The agent's resolver is for **machines**: `ResolverMachines` skips daemon-owned environments and reads the engine's cache; `resolverAgent` answers `NotFound` for a daemon-owned name. A plugin's container has none. | `internal/engine/incusengine/resolver.go` |
| The proxy sends the **name as text** to the host (`CONNECT host:port`, or an absolute URI), and the host resolves it (`Dialer.resolve`, `net.DefaultResolver`), drops every private answer and checks the address again at connect time. The agent resolves nothing. | `internal/agent/guest/egress_proxy.go`; `internal/egress/dial.go` |
| T3's `url_allow` fetch is **the daemon's own download** of a package, before any plugin exists. It shares the address check (`egress.NewFetchDialer`: the same `Refuser`) and nothing else: no rule, no question. It is not plugin egress. | `internal/egress/dial.go`, `NewFetchDialer`; [third-party-plugins.md](third-party-plugins.md), "As built: T3" |
| Gossip's box has `ca-certificates` ("once the egress inspection root is added by the daemon"), and its Git runs with `protocol.allow=never` and an environment built from nothing. | [gossip.md](gossip.md) ("The Gossip image"); `internal/plugin/gossip/repo.go`, `Environ` |

## Who the subject is

**One container is one subject**: the plugin `gossip` of the environment `shop`. Its identity in the service is the instance's `volatile.uuid`
(`PluginInstance.ID`, read in `PluginInstances`), as a machine's is, so a container made again (a new manifest or image hash) starts with
fresh counters and no held questions, and **the rules stay**, as a machine's rules stay when it is made again under its name.

**The key** (PROPOSED): `MachineInfo{Env: "shop", Machine: "plugin:gossip", Plugin: "gossip", Isolation: alone, Via: proxy, ...}`. Helpers
`api.PluginSubject(name)` and `api.IsPluginSubject(s)`. The name cannot be a machine's, for the same reason a daemon-owned environment cannot
be a person's: `ValidName` (`^[A-Za-z0-9][A-Za-z0-9_.-]{0,62}$`) has no `:` (the comment of `api/daemonowned.go` says it). A plugin's name is a
relay name, so `plugin:` plus it is under every limit that holds for a machine's key (`mkey` is `env + "/" + machine`).

**Why not `api.DaemonOwned("plugin")`**, which gossip.md (near line 569) and catalogue-boxes.md ("any later plugin that runs instances take
`api.DaemonOwned(...)`") say. That is right for the **instance's name** (`machine.PluginInstanceName`, built) and wrong for egress:

1. **The egress service keys more than rules by environment: the CA and `certs` (`s.CA(env)`, `verifierOf`, `leafFor`), the questions a person
   answers, the change log, the cap's `max_rules_per_env`, and the forgetting of an environment.** A plugin belongs to the person's environment
   (its data, its CA, its zone); under `daemon:plugin` each of those would need a second mapping back to the person's environment.
2. **`ForgetEnvironment` writes no change-log line for a daemon-owned environment** (the build machines, which no person owns). A person's rule
   for a plugin must be logged.
3. **The catalogue's build machine has no person; a plugin has.** `DaemonOwned` was made (JOURNAL, 2026-12-25) so that the daemon's own
   instances can't be mixed with a person's state; a plugin's subject has a name no person's machine can have, which does the same.

**The cost of keying it in the person's environment**: one rule of the service has to change, and it is the one that matters
(`appliesTo`, above). With the plugin in the person's environment, **an environment-wide allow rule would also be the plugin's**: a Vagrantfile's
`egress_allow` for the whole environment, or a person's "allow always for the environment", would open the plugin's way out (and
`MachineStopped`, near `policy.go:990`, would end the environment-wide `until_stop` rules when the plugin's container stops).
PROPOSED: `appliesTo` has a second argument's worth of care: **an allow rule with an empty `Machine` does not apply to a plugin subject; a deny
rule with an empty `Machine` does** (a person's "deny `*.tracker.example`" for the environment should hold for a plugin too: it only narrows).
`NeedsCA` and `MachineStopped` use the same function or the same condition. A test per use of `appliesTo` (a table, below) says so. This is the
one place where the choice is not free; open question 1 asks the owner to confirm it.

**What lists the subjects.** The plugin service knows which plugins have a subject (a manifest with `egress`, accepted by a person) and which
containers run; the engine only maps (environment, plugin) to the container's agent. So the plugin service pushes the set to the egress service
(as the spec's rules are pushed by `SyncSpec`), and `Host.Machines` merges it with the machines. In the engine, `egressAgent` looks up
`plugin:<name>` through `pluginAgent` (the same lookup `PluginDial` uses); a name that is not a plugin subject goes on as it does today. The
envSeen rule ("an environment whose last machine has been gone for a minute is forgotten", `Reconcile`) must **not** run for a plugin subject:
a disabled plugin's container is gone, and the person's decisions about it are not.

**First-party and third-party are the same subject**; they differ in what the table in "Rules" lets them declare:

| | First-party (`gossip`, later `registry`) | Third-party |
|---|---|---|
| Manifest `egress:<host>:<port>` entries | at most 32 (PROPOSED); names, `*.name`, `**.name` | at most 8 (PROPOSED); **named hosts only**: no wildcard, no address, no CIDR |
| `egress:daemon` (daemon rules from a person's confirmed word) | allowed: Gossip's remotes | **never**: a third party has no feature of the daemon that mints rules, and a setting never becomes a rule |
| Shown in the review as | elevated, in words by the daemon | elevated, in words by the daemon, **every destination listed**, with the publisher's key or digest beside |
| Built | G4 | T4 (the row in third-party-plugins.md stays "not yet" until its own review) |

**What is not a subject**: the daemon's own fetches (T3's `url_allow`, the catalogue's build machines, the Windows box builder), and `certs`,
which asks for no way out. The daemon itself dials from the host's network with the same `Refuser`; none of it is a plugin's.

## Modes: the proxy, and only the proxy

- **`transparent` is impossible and stays refused.** It needs a card on an isolated bridge (egress.md, decision 13: "`via: transparent` with
  `alone` is refused"), and a plugin's container has **no card by a checked invariant** (`makePluginInstance`, above; `imagecheck` refuses a
  device, a profile, a `raw.lxc`). Giving a plugin a card would also put it on a bridge with a gateway address and make the isolation of
  [peers-isolation.md](peers-isolation.md) a plugin's concern. It stays an invariant: **a plugin never has a card.**
- **The proxy is the way out**, as for the catalogue's build machine: `Service.run` attaches it (`Host.Attach` -> `EgressAttach` ->
  `PUT /v1/egress` and the control session), the listener is `127.0.0.1:<port>` and `[::1]:<port>` inside the container (`lo` is up: the
  program raises it, and systemd does in a box). A program that ignores the proxy gets "network is unreachable", as in a machine.
  The proxy is reached by the plugin's own account (it is the loopback of its network namespace), and by nothing else: no other container, no
  machine, no host process shares that namespace.
- **No proxy exists until there is a reason for it.** A plugin whose manifest has no `egress` has no subject: no listener, no agent setting, no
  change from today. That is the fail-closed default and it keeps `certs` as it is.
- **Which environment the program sees** (PROPOSED): the daemon names the proxy in the job's `Env` in `PluginRun`, only for a plugin with a
  subject: `HTTPS_PROXY`, `HTTP_PROXY`, `https_proxy`, `http_proxy` = `http://127.0.0.1:<port>`, `NO_PROXY`/`no_proxy` = `localhost,127.0.0.0/8,::1`,
  and `WEI_PLUGIN_PROXY` = the same URL (for a program that wants it by name). The shim passes them on (`runShim`). Gossip's Git is started
  with an environment of nothing (`Repo.Environ`: "nothing of the plugin's own"), so the fetch process of G4 adds the proxy variables itself, and
  only that process, and `protocol.https.allow=always` with the rest staying at `protocol.allow=never` (`ext::`, `file:`, `ssh:`, `git:` stay
  refused).
- **Proxy-only on the agent's side** (PROPOSED): `PUT /v1/egress` writes `/etc/environment`, `profile.d`, apt's and dnf's files and systemd's
  manager config (`egress_settings_unix.go`). In a plugin container none of it is read by the program (see the table), and for a third party's
  image they would be writes into the publisher's root file system. `EgressProxy` gets a field (`settings: false`) so the agent only listens. A plugin's agent is installed or upgraded by the daemon
  before the proxy is attached (`waitPluginAgent`), so it is current; the host still names a capability for the field (a new one, as `net-hosts/1`
  was for `Hosts`) and checks it before sending, because an agent that does not know a field refuses it by name (egress.md, "The network side").
- **UDP and ICMP do not exist.** The proxy takes `CONNECT` and absolute-URI HTTP, and SOCKS5 `CONNECT` (BIND and UDP ASSOCIATE answer "not
  supported", `egress_socks.go`). A manifest entry is TCP; the grammar has no protocol field.
- **Attach before run.** A program that starts before the proxy is attached gets `503 away` for its first connections. The plugin service
  starts the job after the subject reports `ok` (a short wait with the same 60 s limit `Service.run` uses for the attach), and a plugin with a
  subject has a health check `egress` (degraded while the proxy is not attached, with the reason the service already keeps: `away`, `down`,
  `unsupported`). It also **kicks** the egress service's reconcile (every 5 s by default) when the container starts, so it is not a 5 s wait.
- **Inspection and headers** (egress R6 and R7) work as for a machine and are the only way the host adds a credential: the agent puts the
  environment's CA in the container's trust store (`egress-ca/1`), which needs `update-ca-certificates` or `update-ca-trust` in the image. The
  gossip box has `ca-certificates` (gossip.md). A rule that inspects is refused in an environment with no `certs` plugin (`CodePluginOff`,
  `policy.go`), and a connection is **refused, never uninspected**, when the container does not trust the CA (`inspectGate`; the state
  `unsupported`). For a **third party's** image the person is told at the review that inspection needs the image to have a CA store, and the
  rule is refused naming `/inspect` when the agent reported `unsupported` (not verified for any real third-party image).
  `imagecheck` gets a requirement for a first-party box that has a credentialed rule: `needs_programs` gets `update-ca-certificates`
  (PROPOSED; the mechanism takes any program name).

## Rules: who writes them, how they are granted and shown

### The sources

| Source | May write rules for a plugin? | How |
|---|---|---|
| **A person** (a web session or the Unix socket) | **Yes**, and only for a destination the manifest declares (below) | The questions a plugin raises; `POST /environments/{env}/plugins/{name}/egress/rules`; `wei egress allow --plugin`. Written `Source = person`, with the same `once`, expiry and credentials as a machine's rule. |
| **The daemon**, on a person's confirmed word | **Yes**, first-party only, with the permission `egress:daemon` | Gossip: when a person confirms a remote (person-only API, gossip.md "G4"), the daemon makes the rule for the remote's host (`Source = daemon`, `CreatedBy = "gossip remote <name>"`), and removes it when the remote is removed or its host changes. |
| **The manifest** | **No rule**; it lists what the plugin may *ask about* | The declared set, below. Accepting a plugin accepts the list, not any destination. |
| **A Vagrantfile** | **No.** There is no `egress_allow` for a plugin and the spec's rules (`SourceSpec`) never apply to a plugin subject. | A Vagrantfile may **propose** a Gossip remote (gossip.md, "G4"); that is a pending change a person confirms (and a loosening a new confirmation), and the rule exists only once a person did. This is stricter than for machines on purpose (egress.md decision 8, `spec_rules: honor`): a plugin is where the daemon holds credentials, and a project file must not widen where a credentialed plugin may go. |
| **The plugin itself** | **No.** | It has no call that touches rules; it sees only the proxy's refusal (`403`, `X-Wei-Egress`, a plain-text reason). |
| **An MCP token, a guest, a setting** | **No.** | MCP has no egress tool (egress.md, "Who may call"); a plugin's settings (T2) are plain text the plugin reads and **never become a rule**. |

### The declared set

The manifest's `egress` list (it exists: `manifest.Egress`, `permission.go`) becomes a grammar, `host:port`, TCP implied, and is shown in the
review as one permission per entry (in words by the daemon, class elevated): "May ask to reach api.example.com on port 443. A person is asked the
first time." For a first-party plugin, `egress:daemon` has its own sentence: "The daemon may open a way out for it to the destinations a person
confirms in its own settings (its remotes)."

The rule of the service is **declared set AND rule**:

1. **Never reachable** (egress's list) and the **cap**, as for a machine (they run first in `Evaluate`; `egress.cap.*` applies to plugins
   unchanged).
2. **Deny rules** that apply (a person's for the plugin, and the environment-wide deny rules).
3. **Allow rules** that apply and **are in force**: a person's rule for a plugin is in force only where the declared set covers its destination
   (`activeLocked` gets one more condition, beside `ruleCapped`; a rule outside it is shown "not asked for by the plugin any more", never deleted,
   so an update that drops a destination and a later one that brings it back keep the person's answer). A **daemon rule is in force by itself**:
   it is the declaration.
4. **Otherwise**: if the destination is in the declared set, **a question** for a person (the same pending machinery, hold, mute and caps).
   If it is not, **refused with no question** (code `egress_not_declared`, the proxy's `403 refused` and the text "the plugin does not ask
   for it in its manifest"). A plugin that is only fed by daemon rules (Gossip) declares nothing, so **nobody is ever asked about it**
   (`Ask = false`, as `SyncDaemon` does for the catalogue); a refusal is all it can get.

Why the list matters: without it a hostile plugin raises a question for any destination it likes, to hide a harmful one among many or to
make a person get used to "allow" (egress.md, "Security": at most 8 waiting, the mute). With it the question channel is bounded by what the
review showed and the person accepted, and a manifest that asks for more is a new manifest to accept (third-party-plugins.md, decision 5).

### The questions

The pending machinery is the machines': one question per (environment, subject, destination, port); a repeat raises the count; `hold_seconds`
(120); the mute after five unanswered; 8 waiting per subject (see "Limits"). Differences (PROPOSED):

- **Scopes.** A machine's question has `once`, `machine`, `environment`. A plugin's has **`once` and `plugin`** (the rule has `Machine =
  plugin:<name>`). **`environment` is refused** naming `/scope` for a plugin's question: an environment-wide allow would not reach the plugin
  (above) and would be a rule the person did not mean. The API's `EgressDecision.scope` gets the value `plugin`; `machine` is refused for a
  plugin's question and `plugin` for a machine's.
- **Suggestions** for a plugin's question are the exact name and port only (no `**.domain`, no "any port"): a third party's list has no
  wildcard.
- **What the person sees** is the plugin, its environment, its publisher for a third party (key fingerprint or digest, as the review showed it),
  the destination in ASCII with the Unicode form beside it, and **no "program" line** (the agent's `EgressProgram`, R8, would name the plugin's
  own process and is the guest's word).

### Changes to `SyncDaemon` (the only code that mints a daemon rule)

Needed by Gossip, and by the registry later:

1. **Stable identity.** `SyncDaemon` keeps the id of a rule whose key is unchanged, as `SyncSpec` does (`old[r.Key()]`), so that a header's
   secret, which `egress-secrets.json` keys by rule id, stays valid across syncs. Today every call makes new ids.
2. **An owner label** instead of `"catalog"`: `CreatedBy` says `gossip remote origin`.
3. **Credentials**: the rule carries the header's **name**; the value comes from a write-only call (below), never from the spec.
4. **A line in the change log**, `by: daemon`, for a daemon rule made for a plugin (the catalogue's build rules stay silent: they are made
   and dropped within one build, for a machine no person has).
5. **`rule_from_daemon`** (`409`) for a person's `PATCH` or `DELETE` of a daemon rule, as `rule_from_vagrantfile` is for a spec rule: the rule
   is edited by editing what made it (the remote). A person can still add a *deny* rule beside it, and deny beats allow.

### The shape of a daemon rule for a Gossip remote (G4)

`allow`, host = the remote's host (a name; an address or a `userinfo@` in the URL is refused naming `/url` at the remote), port = the URL's
(443 by default), TCP, `protocol: tls`, and, **for a remote with a credential**, `inspect: true` with one header (`Authorization`, built by the
daemon from the credential kind `basic` or `bearer`: not verified against GitHub's, GitLab's or Gitea's expectations for Git over HTTPS).
**A fetch-only remote narrows the rule with what the host can read once it inspects** (`Methods`, `PathPrefixes`, both built, rule.go): `GET`
and `POST` to the repository's `info/refs` and `git-upload-pack` paths and no `git-receive-pack` path, so that **until G5's push policy lets a
push go, a compromised plugin cannot push even with the token in the rule**. G5 then makes a *short-lived* rule for the push path (the
daemon's own `Duration`, egress R4) when a policy or a person lets that push through. A remote without a credential is a rule without
`inspect`: a tunnel whose first bytes are checked (R1: a TLS hello on 443, R2: the name in it is the rule's), as for a machine. (Whether Git's
discovery request and its redirects are covered by these paths, and whether a host's smart HTTP answers redirect to another name: not verified.)

### Lifetime of the rules

Kept when the plugin is disabled (the container is gone, the decisions are not) and when it is updated; removed with `--delete-data`, when the
plugin is removed from the environment and when the environment is deleted (`EnvironmentGone` already calls `ForgetEnvironment`; the plugin
subject's rules are the environment's by key, so nothing new is needed there). A *person's* rule for a third party's destination is also
removed when a **different publisher's** package takes the name (T2's continuity by key says when: not designed here).

## Credentials: the plugin never holds the token (G4's exit)

**The path of a Gossip remote's token**, end to end:

1. A person sets it: `PUT /environments/{env}/gossip/remotes/{name}/credential`, **write-only** (the API never answers with it, as for an egress
   rule's header: `EgressCredential.set` says only that it is set), from a file or standard input in the CLI (never an argument), and a
   password field in the web UI. A Vagrantfile carries none: a field that looks like one is refused naming it (gossip.md; the loader does for
   egress already).
2. The daemon keeps it **once**, in `egress-secrets.json` (0600, `internal/egress/secrets.go`), under the id of the daemon rule of that
   remote (stable by "Changes to `SyncDaemon`", 1). There is no second copy for the plugin's code, a log or the remote's record in the
   plugin's store: the record holds the credential's **name** and kind.
3. The plugin's `git fetch` goes out through the proxy as a plain request with **no** `Authorization`. The host terminates TLS with the
   environment's CA (the container trusts it), judges each request against the rule (host equals the connection's name, method, path), **removes
   any header of that name the plugin sent**, sets its own, and verifies the real server's certificate. Nothing is sent to a server whose
   certificate does not verify (all of this is built for machines: `inspect.go`, "Phase 6 as built").
4. A rule with a header **must name a host** (never `*`, an address or a CIDR) and the `Host` must equal the connection's name, so the token
   goes to one name. A redirect to another host is a new connection: refused unless a rule covers it, and a rule for it has no token.

**What is therefore absent from the container, its volume and its logs**: the value is never in a rule (`Rule.Credentials` has names), an API
answer, an event, the audit, a log line, the job's environment or arguments, the agent's messages, the plugin's repository config (`remote.<n>.url`
has no userinfo; Git has no `credential.helper`, no `http.extraHeader`, no `GIT_ASKPASS` in its environment) or its Git trace. The G4 exit
("`grep` for the token in the plugin container, its volume and its logs finds nothing") is a scenario with a **sentinel token** that also scans
the daemon's own API answers, event stream, audit and log file (egress's `egress_inspect_credentials` does the same for a machine).

**What it does not do** (say it in the docs): a destination a person allowed gets everything the plugin sends it. For a fetch-only Gossip remote
that is what Git's request carries (commit ids in `want` and `have` lines, the repository path), which is a covert channel of a few bytes a
request for a compromised plugin; the byte counters, the limits below and the audit are what bound and show it. A plugin that holds the notes
branch and a remote that accepts pushes (G5) is the real exfiltration path, and G5's policy, not this note, is what stands in front of it.

## DNS

- **In a plugin's container nothing resolves.** The proxy gives the host a name; the host resolves it (the host's own resolver), drops every
  answer that is never reachable, and dials only the checked address (`Dialer.Dial`: `CheckName`, `resolve`, `Refuser.Check`, the control at
  connect time). A name that resolves to a private address, or to a mix, is dropped or refused: the rebinding table of egress.md's "Security"
  applies unchanged, and the daemon's fetch tests already have a resolver that rebinds.
- **No agent resolver runs there** (`ResolverMachines` and `resolverAgent`, above). The plugin does not need the zone's names: it reaches the
  daemon through the callback relay (a Unix socket) and is reached through `DialLoopback`. If that ever changes, it is agent-resolver.md's
  business, with its own threat model.
- A program that resolves names itself (a Go program with its own resolver, a `getaddrinfo`) finds no resolver and no route and fails: it is
  told to use the proxy. `curl` and Git with `https_proxy` send the name to the proxy and do not resolve it themselves (not verified for the
  Git of Debian 13 in the gossip box; the scenario proves it).
- **No DNS rate or `dns.gate` applies**: those belong to the transparent way out's resolver, which a plugin never has. The cost of a lookup the
  host makes for a connection is bounded by the connection limits below.

## Private addresses and the cap

The rule is egress.md's decision 1, **unchanged and without a plugin exception**: loopback, private (RFC 1918, ULA, CGNAT), link-local,
multicast, reserved, the host's own addresses and networks, Incus's and the daemon's endpoints are refused at three places (`Evaluate`, the
rule's validation, and the dial's own check) whatever a rule says. The daemon's cap (`egress.cap.allow|deny|ports`, `max_rules_per_env`)
applies to a plugin's rules and to a daemon rule alike.

Consequences stated plainly: a Gossip remote on a **private network** (a Git server at `10.x` or `*.lan`, `*.local`, `*.internal`) cannot be
fetched from; the remote is refused at the person's confirmation, naming `/url` with the reason (`CheckName`, `Refuser.CheckPrefix`: **before**
a rule is made, not only at the connection), so no one waits for a timeout. That is the same limit a machine has, on purpose (the plugin is
a way for a guest's reach to grow; it is not allowed more than a guest). Opening it is a daemon-wide decision of an administrator for machines
and plugins together, not a plugin's setting (open question 8).

The refusal for a bad remote URL is G4's own list (gossip.md): scheme not `https`, `ext::`, `file:`, a userinfo, a literal address that is
never reachable, a name for this computer, a port outside 1-65535: each named by field.

## Limits: rate and size

Egress's mechanisms apply to a plugin subject as they stand, with defaults of their own:

| Limit | Mechanism (built) | For a plugin (PROPOSED) |
|---|---|---|
| Connections at once | `limits.connections_per_machine` (64), the daemon's `connections_total` | **16** (`egress.plugins.connections`); the agent's own cap is 512 |
| Questions waiting | `pending_per_machine` (8), `pending_total`, the mute | **4** (`egress.plugins.pending`); a plugin fed by daemon rules has none |
| Bytes a second | `limits.bytes_per_second` (daemon), the spec's `bytes_per_second` (lower only), token buckets in `ratelimit.go` | the daemon's value, or `egress.plugins.bytes_per_second`; **the manifest may ask lower, never higher**; not in the instance hash (a rate is not a reason to make the container again) |
| Bytes in a day | none | **not built; proposed as a later item** (a per-subject budget with `429 limit` at the end, counters already exist in `m.bytes`); G4 does not need it |
| Size of one Git fetch | none at the egress layer | the plugin's own: a timeout longer than the hold plus a transfer, and Git's own limits for what it stores (the existing `transfer.fsckObjects` and the plugin's `receive.maxInputSize` are for pushes; a **fetch's** size cap is a Git setting not verified) |
| Rules | `max_rules_per_env` (200), per environment | the same count; a third party's package asks for at most 8 destinations |

The 30-second default of the plugin's own Git timeout (`Env.Timeout` in `repo.go`) is shorter than the hold; a question is not expected for
Gossip (it has no declared set), but a first fetch to a host a person has not looked at could take the connect time of the dial (15 s) and
more: the fetch process gets its own timeout (PROPOSED: ten minutes) and the daemon's byte rate, not a short deadline.

## Audit

- **Rule changes** go to the permanent change log ([change-log.md](change-log.md)), kind `egress-rule`, **in the person's environment**
  (the subject key is in it), subject `plugin:gossip github.com:443`, `by` the person, or `daemon` with the reason in the detail for a daemon
  rule. For a daemon rule that a Gossip remote made, the remote's own line (kind `gossip`, action `remote`) is first and the rule's line
  follows, so a reader of either log finds the other. A rule's value of a header is never in either (egress's existing rule: a test scans).
- **Traffic**: the egress audit's lines (`allow` counts on the rule, refusals aggregated per minute, questions asked, decided, expired,
  muted) carry the subject as `machine: plugin:gossip`; `EgressLogEntry` gets a `plugin` field so a client does not parse a prefix. The
  person's `GET /environments/{env}/egress/log` already lists the environment's entries; the plugin's are in it.
- **The reasons a plugin is shown** (`state`, `reason`: `ok`, `away`, `down`, `unsupported`, `stopped`) come from the service as for a machine,
  and the plugin's health check `egress` carries them to the Plugins tab.

## The API, the command line and the web UI

OpenAPI first, then the code, then `npm run gen` (AGENTS.md). Nothing is released, so the shapes below are the ones to build; they are additive
to what egress.md built.

**API** (tag `egress`, plus the plugin routes):

| Request | What |
|---|---|
| `GET /environments/{env}/egress` | gains `plugins: [EgressPlugin]` (a **separate list**, so nothing that walks `machines` meets a plugin): `plugin`, `kind` (`first_party`, `third_party`), `state`, `reason`, `port`, `declared: [host:port]`, `daemon_rules: bool`, `counters`, `connections`, `bytes_per_second`, `inspection` (as a machine's). |
| `GET /environments/{env}/plugins/{name}/egress` | one `EgressPlugin`, with its rules and its questions. `404` for a plugin with no subject (not enabled, or one that asked for nothing). |
| `GET, POST /environments/{env}/plugins/{name}/egress/rules`; `PATCH, DELETE .../rules/{id}` | a person's rules for the plugin. The body is `EgressRuleRequest` without `machine`; `host` outside the declared set is **refused naming `/host`** (`egress_not_declared`, `400`), so a person can't make a rule that would never be in force; `inspect` refused with no `certs` plugin (`plugin_off`). `409 rule_from_daemon`. |
| `POST /environments/{env}/egress/pending/{id}` | the existing decision route, scopes as above. |
| `GET /events` | the `egress` event already carries every pending question of every environment; a plugin's has `plugins: ["gossip"]` (additive on `EgressPending`, beside `machines`). |

New error codes: `egress_not_declared`, `rule_from_daemon`. Everything is **person-only** (a web session or the Unix socket; plain `http://`
from another computer is `403 insecure_origin`, as egress's routes are), and the plugin's own endpoints never reach it.

**CLI** (kong, `internal/vagrantcli/cmd_egress.go` and `cmd_plugin*.go`):

```
wei egress status                               # machines, then a "plugin" row for each subject: state, via proxy, counters
wei egress allow <dest> --plugin gossip [--once] [--env E]
wei egress deny  <dest> --plugin gossip [--once]
wei egress rules [--env E]                      # a FOR column: a machine, "plugin gossip", or the environment
wei egress pending                              # "gossip (plugin)" asks for ...
wei plugin egress gossip                        # what it may ask for, its rules, the state of its proxy
wei plugin enable NAME                          # the review lists each destination in words
```

`--plugin` and `--machine` exclude each other; `--plugin` with a destination outside the declared set is the API's refusal, printed. For a
Gossip remote the commands are `wei gossip remote add|credential|rm` (G4); they show the rule they made.

**Web UI.** The tray (`EgressPrompts.tsx`) shows a card as for a machine, with the line "**gossip** (plugin of shop) wants to reach
github.com:443", a "plugin" badge (and "third party" with the short digest for one), the buttons **Allow once**, **Allow always** (this
destination and port, for this plugin; no menu of wider choices) and **Deny** / **Deny always**; the guest-text rules of egress.md hold (text,
never HTML; the full name in the title). The environment's Network section (`EnvEgress.tsx`) gets a **Plugins** block above the rules table
(one row per subject: state chip, "via proxy", what it may ask for, counters) and the rules table a "For" column with the plugin's badge; a
daemon rule has the **Daemon** source badge and no delete button (its tooltip says "made by the remote origin; remove the remote"). The Plugins
tab's card gets a "Network" line, and the enable review the permissions in words. `docs/egress.md` and `docs/plugins.md` gain what a user
needs (nothing of this note's internals; `make docs-check`), the pictures come from `make docs-screenshots`.

## Tests

Fakes first (AGENTS.md: a real-Incus bug gets the fix, a fake that behaves like it, and a test that fails without it): `egresstest` and
`fakeguest` already model the agent's proxy and control session; the fake engine gets a plugin container whose agent answers `egress/1` and
`egress-ca/1`, and the probe plugin (`internal/plugin/probe`, build tag `egress_test`) gets a manifest with a declared destination and attacks
that go through its proxy.

| Layer | What |
|---|---|
| **Unit, `internal/egress`** | A table of `appliesTo` (an environment-wide allow does not reach `plugin:x`; an environment-wide deny does; a rule for `plugin:x` does not reach `plugin:y` or a machine; `NeedsCA`, `MachineStopped` and the pending scopes obey it), **failing without the change**. Declared set x rule: in force only inside; undeclared is refused with no question; declared and unruled is a question; a daemon rule needs no declaration. `SyncDaemon`: ids kept across calls, a credential survives a sync, a removed rule's secret is pruned, `CreatedBy`, a log line. `rule_from_daemon`. Scope `environment` refused for a plugin. The change-log environment is the person's. Fuzz: the manifest grammar `host:port` (a table of hostile entries, as `FuzzMatch` of `urlpattern`). |
| **Unit, `internal/plugin`** | The manifest refuses what the table says per kind (a wildcard for a third party, an address, a ninth entry, `egress:daemon` for a third party, a setting that names a destination); `PermissionViews` words; a manifest with `egress` and no `certs` and a credentialed rule; the job's environment has the proxy variables **only** when a subject exists (and a plugin without it has none, so `certs` is unchanged); the subject set is pushed and withdrawn on enable, disable, update and delete; rules survive disable and a new container and go with `--delete-data` and with the environment. |
| **Unit, engine** | `egressAgent("plugin:x")` finds the container of that plugin; any other `plugin:` name is `NotFound`; **a person's environment called `plugin`** or a machine called `plugin-gossip` shares nothing (a test like `TestAnEnvironmentCalledCatalogBuildKeepsItsEgress...`, which failed with the old name). No plugin subject is in `ResolverMachines`. |
| **API contract** | `api/egress_contract_test.go` compares the new types with the contract; `validate_test` for the refusals naming `/host`, `/scope`. |
| **Scenario `plugin_egress_basic`** (fake, podman) | The probe plugin with one declared destination: the proxy attaches only when a subject exists; an undeclared destination is refused at once with the manifest's reason and **no question appears**; the declared one raises a question, **Allow once** carries a connection, a second is asked again after the time; **Allow always** makes a rule that survives a disable and a new container; a private address, the host's address, an Incus endpoint, and a name that rebinds to a private address are each refused though a rule says allow; `connections` over the limit is `429`; the counters and the audit have the plugin named; an environment-wide allow rule of a person does **not** open the plugin. |
| **Scenario `plugin_egress_hostile`** (podman; the third-party probe with the shim, in the style of `plugin3p_hostile_program`) | A third party's program tries: a direct connect to an address (no route), a connect to the proxy for the host's address and for `localhost`, a `CONNECT` to an undeclared name 200 times (the mute and the cap, the daemon unaffected), a request with its own `Authorization` and a `Host` that differs from the connection (421), a socket to another container's loopback (nothing), reading the agent's folder, and a write into `/etc/environment` to change the proxy for the next job (the job's environment is the daemon's, not the file's). Nothing leaves that a rule did not allow. |
| **Scenario `gossip_remote_fetch`** (podman; G4's exit) | A test HTTPS Git server in a machine with a token (the origins seam of the `egress_test` build): the remote is confirmed, the daemon rule appears, the fetch goes through the proxy with the header added by the host, a machine that is `alone` rebases on `refs/gossip/upstream/...`; **a sentinel token is not found** in the plugin container's files, its volume, its logs, the job environment, and the daemon's API answers, events, audit and log; a push path is refused by the rule until G5; a redirect to another host is refused; a remote on a private address, `ext::`, `file:`, a userinfo are each refused at the remote naming `/url`; a hostile Vagrantfile that proposes a remote to another host is only a pending change. |
| **Browser** | vitest for the card and the Plugins block; Playwright for the tray with a plugin question (decide, a second window, "already decided"), the rules table's "For" column and the missing delete button on a daemon rule; the introspection-style check that no plugin question offers `environment`. |

## Phasing (what G4 builds, in order)

1. **Subject plumbing** (no Gossip yet): the names, `MachineInfo.Plugin`, `appliesTo`, the declared set, the plugin service's subject set, the
   engine's lookup, the job's environment, the agent's `settings: false`, the health check; the probe plugin's scenario. Exit: `plugin_egress_basic`.
2. **Daemon rules and credentials**: `SyncDaemon`'s changes, the write-only credential, the change-log lines, `rule_from_daemon`. Exit: the
   unit tests above and a scenario with a credentialed rule made by a test hook.
3. **The API, the CLI, the web**: OpenAPI, `npm run gen`, the tray and the Network section, the docs.
4. **Gossip G4** consumes it: remotes, the daemon rule per remote, fetch. Exit: `gossip_remote_fetch`.
5. **T4 for third parties** reuses all of it: the grammar for a third party, the review, `plugin_egress_hostile`; its own review (the table in
   third-party-plugins.md stays "not yet" until then).

## What I did not verify

- **Nothing here was run.** No test, no scenario, no real Incus. Every "built" claim is from reading the code named; every behaviour of the
  new design is a proposal.
- That the **proxy works in a plugin container as it does in the catalogue's build machine** (same arrangement: no card, an agent installed through
  Incus, `lo` only). The catalogue document describes the build as built and e2e'd; I did not run it for a plugin, and I did not check that the
  agent of a third party's *rewritten* root file system (`pkgfile`) keeps the paths the proxy and the CA install write to.
- That **Git of Debian 13 sends `CONNECT name:443` to a proxy and resolves nothing itself**, that its `http.proxy` environment names are the ones
  above, and how it treats a redirect to another host.
- The **header a Git host wants** (`Authorization: Basic base64(user:token)`, or `Bearer`) for GitHub, GitLab and Gitea over smart HTTP, and
  whether the host's `info/refs` and `git-upload-pack` paths are all a fetch needs (and the `Methods`/`PathPrefixes` of a rule are enough to keep
  a `git-receive-pack` request out, including its discovery request on the same path with another query).
- A **fetch's size cap** in Git (what stands in for `receive.maxInputSize` on the fetching side).
- That **`update-ca-certificates`** exists in the gossip box (the package `ca-certificates` ships it, which I know and did not check in the
  image), and what a third party's image would have.
- **Windows and WSL**: nothing here is about them (a plugin container is a Linux container; the daemon has no WSL-specific code).
- The **web UI** details (the exact components and their tests) are the plan of the existing ones, not read line by line.

## Open questions for the owner

Each has the recommendation I would build.

1. **Where the subject lives.** In the person's environment under `plugin:<name>` (with `appliesTo` changed so that an environment-wide *allow*
   never reaches a plugin and a *deny* does), or under `api.DaemonOwned("plugin")` as gossip.md says? *Recommended: the person's
   environment.* The egress service keys the CA, the questions, the change log and the forgetting by environment; a daemon-owned key would need
   each mapped back and is silent in the change log. The price is one rule (`appliesTo`) and its tests.
2. **A plugin never has a card; the proxy is its only way out.** `transparent` and UDP stay impossible. *Recommended: yes.* (A card would make
   a plugin a member of an isolated network and the subject of peers-isolation.md.)
3. **The manifest's declared list bounds what may be asked.** A destination outside it is refused with no question; inside it, a question; a
   daemon rule needs no declaration. *Recommended: yes*, because it bounds the prompt channel to what the review showed.
4. **Build for first-party now (G4) and keep the third-party row "not yet" until T4's own review**, with the same machinery. *Recommended: yes.*
   Third parties then get: named hosts only, TCP, at most 8, elevated, every destination in the review, and no `egress:daemon`.
5. **Scopes of a person's answer for a plugin: `once` and `plugin`, never `environment`.** And an environment-wide allow rule (a person's or
   a Vagrantfile's) never covers a plugin. *Recommended: yes.*
6. **A Vagrantfile cannot give a plugin any egress.** It may *propose* a Gossip remote, which a person confirms; the daemon then makes the rule.
   `egress.spec_rules: honor` does not apply to plugins. *Recommended: yes*, stricter than machines on purpose: the plugin is where credentials are.
7. **Credentials: the header is added by the host on an inspected connection, so a credentialed remote needs `certs` and an image with a CA store;
   a remote with a credential and no inspection is refused, and plain `http://` remotes are refused.** `egress-secrets.json` stays the only
   place a secret lives (keyed by a stable id of the daemon rule), not a second store. *Recommended: yes.* A fetch-only remote's rule is also narrowed
   to Git's read paths until G5 lets a push go.
8. **Private addresses: the same as machines, no exception.** A Git server on a LAN can't be a Gossip remote. *Recommended: keep it (decision 1 is
   yours and a plugin should have no more reach than a guest).* If that proves too strict, make it **one daemon setting for machines and
   plugins together** (an administrator's list of ranges), not a plugin's own.
9. **Limits for a plugin**: 16 connections, 4 questions, the daemon's byte rate with a manifest that can lower it; a daily byte budget as a
   later item. *Recommended: yes*, with the budget deferred (nothing in G4 needs it).
10. **The agent in a plugin container only listens** (`settings: false`: no `/etc/environment`, apt or systemd files) and the daemon names the
    proxy in the job's environment. *Recommended: yes*: the files would not reach the program, and for a third party they are writes into the
    publisher's file system.
11. **Rules are kept when a plugin is disabled or updated, and removed with `--delete-data`, with the plugin's removal, and with the
    environment.** A rule outside a new manifest's declared set is shown "not asked for any more" and kept. *Recommended: yes.*
12. **Every rule change is a line of the change log in the person's environment, a daemon rule's too (`by: daemon`, with its reason)**, unlike the
    catalogue's silent build rules. *Recommended: yes*: a person's environment is where they look, and a daemon rule is the one that holds a token.

## Decisions taken (2026-12-29)

The owner asked for the work to go on without waiting: the 12 open questions are taken as recommended. Gossip G4 starts on this design.

## As built (2026-12-29)

The 12 decisions above were built as recommended. Where the design left a detail open, the recommendation or the most conservative choice was taken and is marked PROPOSED.

**What is there.**

- **Subject** `plugin:<name>` in the person's environment (`api.PluginSubject`, `IsPluginSubject`, `PluginOfSubject`; `api/plugin_egress.go`). `Policy.appliesTo`: an environment-wide allow never reaches a plugin, a deny does. A plugin's rule has `Machine = plugin:<name>`; the API shows `plugin` and `owner`/`source: daemon`.
- **The way out.** `internal/egress/plugin.go`: the service lists a plugin as a subject when the plugin service says it has a declared set (`Egress` interface in `internal/plugin/egress.go`, adapter `internal/daemon/plugin_egress.go`); the attach is the machines' own (`engine.EgressAttach`), with `ListenOnly` for a plugin: the guest agent listens on `127.0.0.1:3128`, writes no settings, and an agent without capability `egress-listen/1` is not given the proxy (`host.ErrAgentTooOld`). The job's environment (`HTTPS_PROXY`, `HTTP_PROXY`, `NO_PROXY`, `SSL_CERT_FILE`-style CA path) is set in `engine.PluginRun(..., extra)` only for a plugin with a subject. Limits: 16 connections and 4 questions (`maxitems` on the API's lists took a new `api/validate.go` constraint).
- **Declared set** from the manifest (`egress: ["daemon", "HOST:PORT"]`, permissions `egress:daemon`, `egress:HOST:PORT`; `internal/plugin/manifest/permission.go`); a destination outside it is `egress_not_declared` naming `/host`; a third party's manifest may not list `egress` (T4 stays "not yet"). Question scopes are `once` and `plugin`.
- **Daemon rules and credentials**: `Policy.SyncDaemonOwned(env, machine, owner, rules, label)`; values only in `egress-secrets.json`; `Rule.Owner`; a person can't change or remove one (`rule_from_daemon`, 409). Change-log lines for every rule change, a daemon's too.
- **API / CLI / web**: `api/openapi.yaml` (`/environments/{env}/plugins/{plugin}/egress`, `.../rules`, the `plugin` field on rules, pending questions and log lines), `wei plugin egress NAME`, `wei egress ... --plugin NAME --once --scope plugin`, the web's plugin tray and Network section. Health check `egress` on the plugin.
- **Tests**: `internal/egress/plugin_test.go`, `plugin_service_test.go`, `api/plugin_egress_contract_test.go`, `internal/rest/provision/plugin_egress_test.go`, `internal/engine/incusengine/egress_test.go` (`TestAPluginsContainerIsGivenAListenOnlyProxy`), scenario `plugin_egress_basic` (fake).

**PROPOSED (taken as recommended or most conservative).**

1. A plugin that is turned off keeps its rules, and a rule outside a new manifest's declared set is shown `not_declared:...` and kept (decision 11).
2. Removing a rule twice is not an error (as for a machine's rule).
3. Changing a plugin rule's `machine` is refused naming `/machine`.
4. "Forget my rules" leaves daemon rules (they are the daemon's, they go with the remote); the web counts and says the same.
5. Private addresses: no exception (decision 8).

**Proven on the podman target 2026-12-29:** `plugin_egress_basic` (the listen-only agent in a real plugin container) and the Gossip scenarios. The incus fake gained `World.OldEgressListen`.

**Not proven.** VMs; that Git of Debian 13 sends `CONNECT` and resolves nothing itself (the fetch test uses the real Git and a CONNECT proxy on this machine, not the box's Git); `update-ca-certificates` in the gossip box; a third party's rewritten root file system.
