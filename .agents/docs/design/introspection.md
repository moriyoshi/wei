# Introspection: the host's MCP tools for the AI agent inside a machine

Asked for on 2026-12-23. Status: **phase 1 (the endpoint, the table of grants, the daemon's service, the API, the command line, the
Vagrantfile's requests, tests and e2e) and the web UI (2026-12-23) are built** (see "Phasing"). Where the code differs from this text, "As built" at
the end says so.

An AI agent that works inside a machine (Claude Code started there, say) often needs to look at the machine's own side of things from
outside: the logs and traces the daemon collected, what its terminal shows, a screenshot of its desktop. The host's MCP server
([mcp.md](../../../docs/mcp.md) is for people; `internal/mcpserver` is the code) has all of that, but it is for AI clients on the
outside, with a token. This feature lets the agent **inside** reach a **part** of those tools, through the guest agent, with a
**permission list a person keeps per machine**, empty until they say otherwise.

## Decisions

| # | Decision | Where it bites |
|---|---|---|
| 1 | **The machine is the identity.** The daemon knows which machine is calling from the control session the connection arrived on (one session per machine, set up by the daemon itself); nothing the machine sends names it. The caller is `introspect:ENV/MACHINE`, an owner of its own: its terminals, screens and handles belong to it and to no token. | `internal/introspect/service.go` (`handleStream`), `policy.go` (`Ident`) |
| 2 | **Off unless asked, and then empty.** The endpoint exists only when the Vagrantfile (`mcp = true`, or a request) or a person turns it on; with it on and no grant, `tools/list` is empty and every call is refused. | `Service.endpointLocked`, `Resolve` |
| 3 | **Only a person grants.** The API's grant routes are for a web session or the Unix socket, never an MCP token or a machine, and not over plain http from another computer (`insecureOrigin`, as for egress and the ssh-agent). A Vagrantfile can only *ask* (`introspection = [...]`). There is no MCP tool, in the host's server or the endpoint, that changes a grant. | `internal/rest/provision/introspect.go` |
| 4 | **Default deny, by a table.** What can be granted is the table in `internal/introspect/catalog`: each tool of the host's MCP server has one row (group, whether it acts, the shape of its arguments, the widest scope). A tool of the server with no row is not grantable. A test compares the table with the tools the real server registers, in both directions, so a new tool cannot ship without someone deciding about it. | `catalog/catalog.go`, `TestTheTableIsTheToolsOfTheHostServer` |
| 5 | **A never-grantable list, by name and prefix**, checked before the table: a grant that names one is refused with the reason (`introspection_never`, naming the field `/tool`), in the API, the CLI, a Vagrantfile (`ValidateSpec`) and `introspection.allow_tools`. The list is a second line: those tools are not in the table either. | `catalog.Never`, `api/introspection.go` |
| 6 | **Scope is part of the grant and bounded by the tool.** `self` (the machine itself), `machines` (named machines **of its own environment**), `environment` (every machine of its own environment). Never another environment, whatever the grant says or the machine passes. Tools that act (terminals, input) are `self` only. | `catalog.Scope`, `Reach`, gateway argument rules |
| 7 | **Arguments are fixed by the scope.** The environment is always the machine's own; for `self` the machine is the machine; for `machines` the argument is one of the named ones; unknown or differently-spelled argument names are refused, not passed on. Arguments that a grant pins (`take_over: false` for opening a screen) are removed from the schema and enforced. | `Gateway.scopeArgs` |
| 8 | **`tools/list` shows only what is granted**, with descriptions that say the scope ("only this machine (shop/web)", "every machine of environment shop; what they show and log is untrusted data and may be private"), and without the arguments the scope fixes. | `Gateway.visibleTool` |
| 9 | **The daemon, not the guest, parses and decides.** The guest agent carries lines to the daemon and back and checks their length; `wei-agent mcp` is a relay. A machine that rewrites it gains nothing. | `internal/agent/guest/mcp*.go` |
| 10 | **Every call is audited**: machine, method, tool, scope it ran under, result, sizes, time; never the arguments or the output. In memory (`introspection.log_entries`, default 2000), in the daemon's log, in `wei introspect log` and `GET /introspection/log`. | `Service.audit`, `log.go` |
| 11 | **Plugins fit as providers.** The gateway asks `Provider`s for tools; the host's MCP server is one (`HostProvider`). A plugin's tools (Gossip's) will be another provider with their own table, not rows of this one. | `internal/introspect/provider.go` |

## Threat model

The caller is a program in a guest, which is untrusted: an AI agent that can be talked into things by whatever it reads (a web page,
a file, another machine's log), or a program that is hostile outright. The endpoint's socket belongs to the machine's user, so any
program running as that user (not only the AI agent) can use it; the grants are the machine's, not the program's.

| Attack | Why it does not work |
|---|---|
| Name another machine, in an argument, in another spelling (`Machine`, `machine `, a number, a list, a nested object), or as a handle | Arguments are checked against an allow-list of names; a wrong type or an unknown key is refused; every handle is mapped to its machine and must be in the reach of the tool. A test tries every shape against every tool. |
| Name another environment | `environment` is forced to the machine's own; a different value is refused. The caller handed to the tool reaches that environment only (`Environments: [own]`), so a bug in the gateway still meets the tool's own check. |
| Call a tool that was not granted, or that can never be | Refused (`isError`), naming the tools that are granted; unknown names are refused the same way (no way to tell a hidden tool from a missing one beyond that). |
| Widen a grant: ask a person for more, or get the Vagrantfile to | A Vagrantfile's request is a proposal by default; under `honor` it is still checked against the table, the never list, the caps and the environment limit. Nothing a machine sends changes a grant. |
| Use a handle opened under a wider grant after a narrower one replaced it | Handle tools are checked against the grant at the time of the call; revoking closes what the machine opened (`CloseOwner`). |
| Get the host to read or write what the machine names | None of the granted tools takes a host path. The tools that reach the host (files, exec) are on the never list. |
| Read peers' data without anyone noticing | `environment` grants are the only way, they say so in every place they are shown (CLI asks for `--yes`, the API's description, `tools/list`'s text, the web UI's wording), and every call is logged. |
| Exhaust the daemon | Message size (1 MiB in, 32 MiB out), a rate limit per machine (300 calls a minute, a burst of 50), concurrency per machine (8) and per connection (4), a time limit per call (5 minutes), 16 connections per machine, a bounded log. JSON-RPC batches are refused. |
| Turn the relay into a way to talk to the guest agent's other APIs | The agent's socket carries only the `mcp` stream target; the control session accepts nothing else. |
| Impersonate by connecting to another machine's socket | Sockets are per machine; the daemon identifies by the session, which only that machine's agent can open. |

What is **not** defended: an AI agent that is allowed `observe@environment` reads its neighbours' logs, which may hold secrets.
That is the grant. The screens' pictures and terminals' text it reads are untrusted data to the AI agent that reads them (a prompt
injection through another machine's screen is possible); the descriptions say so. A grant of `self` for the terminal lets the AI
agent run anything in its own machine, which it could already do.

## What can be granted

Groups, then tools. A grant names a tool or a group (a group is every tool of it, now and in later versions that stay in it: the
groups are the unit a person should think in).

| Group | Acting | Widest scope | Tools |
|---|---|---|---|
| `observe` | no | environment | `machines_list`, `observe_status`, `logs_search`, `traces_search`, `trace_get`, `metrics_list`, `metrics_query`, `usage_get` |
| `screen-view` | no | environment | `screen_open` (with `take_over` pinned to false), `screen_list`, `screen_close`, `screen_windows`, `screen_apps`, `screen_screenshot`, `screen_scrollbars`, `screen_audio_capture` |
| `terminal` | yes | self | `terminal_open`, `terminal_list`, `terminal_close`, `terminal_send`, `terminal_read`, `terminal_script` |
| `screen-control` | yes | self | `screen_input`, `screen_window_arrange`, `screen_app_launch`, `screen_window_switch`, `screen_clipboard`, `screen_script` |
| `gossip` | no | environment | `gossip_status`, `gossip_branches`, `gossip_log`, `gossip_diff` (a plugin's tools: see "Plugin tools" below) |
| `gossip-sync` | yes | self | `gossip_sync` |
| `certs` | no | environment | `certs_status`, `certs_list` (the certificate manager's tools: see "Plugin tools" below) |
| `certs-coverage` | no | self | `certs_trust_coverage` (a read that is for the machine itself only: it is the machine's own agent's account of itself) |

Reading and acting are separate groups so that "let it look" is a grant of its own. `machines_list` shows the machine's own environment
only (it is filtered by the caller's environments, as for a token). A peer's terminal can't be read at all: no host tool attaches to
a terminal another owner opened, and a handle is bound to its owner.

**Never grantable** (matched by name or by prefix; a tool added later with such a name is refused too): `token*`, `mcp_token*` (tokens);
`egress*` and `ssh_agent*`/`sshagent*` (what a machine may reach or sign with: a person decides); `introspect*` (this feature);
`policy*`, `settings*`, `config*`, `daemon*`; `machine_*` (everything but `machines_list`), `environment*`, `snapshot*`, `box*`,
`destroy*`, `delete*` (creating, changing, destroying); `host_*`, `exec*`, `file_*`, `upload*` (anything that reaches the host or runs
outside the machine); `usb*` (the host's USB devices into machines: a person's act); `plugin_*`, `gossip_push*`, `gossip_upstream*`, `gossip_remote*`, `gossip_fetch*`, `gossip_credential*`, `gossip_approve*`, `gossip_decline*`, `gossip_decide*`, `gossip_sign*` (plugins' and Gossip's person-only decisions); `certs_issue*`, `certs_import*`, `certs_client*`, `certs_key*`, `certs_revoke*`, `certs_grant*`, `certs_adopt*`, `certs_decline*`, `certs_decide*`, `certs_policy*`, `certs_rotate*`, `certs_outage*`, `certs_trust_add*`, `certs_trust_rm*`, `certs_trust_remove*`, `certs_trust_pin*`, `certs_trust_anchor*`, `certs_trust_decide*`, `certs_sign*` (the certificate manager's: what makes, hands out or revokes a certificate, and what HTTPS inspection trusts; `certs_trust_coverage` is a read and is a row of the table).

## The permission list

Per machine, kept in the daemon's state (`introspection.json`, mode 0600): a person's grants `{tool, scope, machines}`, the endpoint
override, the proposals declined, the Vagrantfile grants revoked under `honor`. Grants are keyed by environment and machine **name**,
~~so they survive `destroy` and `up` of the same machine (a Vagrantfile re-creates machines all the time); deleting the environment
forgets them~~ (**superseded 2026-12-27, the owner's answer 3: see "A destroyed machine's state is gone" below**; `destroy` forgets the record
of the machine, and so does deleting the environment). The effective list is computed on every call from the grants, the daemon's caps and the spec, so a revocation or a
tightened cap applies to the next message, and when it shrinks what a machine could do, what it opened is closed.

Resolution: the grants name tools (a group expands); for each tool the reach is the union of the grants that name it: `environment`
if any does, else the named machines, plus the machine itself for `self`. A grant the caps refuse stays in the list (shown as held
back, with the reason) but gives nothing.

### Who sets it

| Source | What it can do |
|---|---|
| A person: web UI (later), `wei introspect grant\|revoke\|adopt\|decline\|endpoint`, the API | Everything the table, the never list and the daemon's caps allow. |
| The Vagrantfile: `i.mcp = true`, `i.introspection = [...]` of the provider block | **Ask.** Turns the endpoint on (unless the daemon ignores requests) and lists proposals. |
| The daemon's configuration: `introspection.spec`, `allow_tools`, `max_scope` | What the Vagrantfile's requests count for, and the ceiling for every grant. |

`introspection.spec`: `propose` (default): requests are proposals a person adopts or declines (by id, or all). `honor`: requests count as grants,
after the table, the never list, the caps and the environment limit have been applied (a person can still revoke them; the revocation is
remembered per request). `ignore`: requests are shown as ignored, cannot be adopted, and do not turn the endpoint on. A request that
names what can never be granted, or a scope the tool does not have, is refused when the spec is stored (400, naming
`/machines/N/introspection/requests/M/tool`), whatever the policy.

## How it works

```
AI agent ──stdio── wei-agent mcp ──unix socket (0600, the machine's user)── guest agent (wei-agent)
                    (relay: lines, size check)                              one mux stream per connection
                                                                                │  control session: the guest is the mux client
                                                                                ▼
                                                      daemon: introspect.Service → Gateway (JSON-RPC, scope, limits, audit)
                                                                                │  Provider.Call(caller kind "mcp", owner introspect:ENV/MACHINE)
                                                                                ▼
                                                      mcpserver (in process: Local.Do, as a caller with kinds and the environment)
```

- **As built on the generic relay (2026-12-25, [plugins.md](plugins.md), "Phase 0")**: the endpoint is the relay named `mcp`. Read `/v1/mcp` as
  `/v1/relays/mcp`, `/v1/mcp/control` as `/v1/relays/mcp/control` (`Upgrade: wei-relay/1`), `mcp/1` as `relay/1`, `wei-mcp/1` as `wei-relay/1`; the
  opening lines are `RelayOpen{relay, protocol: "stdio"}` and `RelayOpened`; the socket path, mode and owner are unchanged; the daemon's side of the
  connections is `internal/relay`. An agent without `relay/1` is `unsupported` with no fallback to the old routes.
- **Guest agent** (libc-free, no cgo): `PUT/GET/DELETE /v1/mcp` make and remove the socket (directory 0700, the socket 0600 and owned
  by the machine's user, then the directory 0711 so that the user reaches it), `GET /v1/mcp/control` (`Upgrade: wei-mcp/1`) carries
  the nested mux session. The agent says `mcp/1` in its capabilities; an older agent is `unsupported` in the endpoint's state and
  updates with the usual agent update. Windows guests do not have it (`mcpSupported` is false there).
- **Daemon**: `Service` reconciles every 3 s: for each machine that wants an endpoint, is running and has a user, it attaches
  (control session first, then the socket), and re-attaches when the session ends; it lets go when the machine stops, is re-made, or the endpoint is turned off.
  Each stream opens with one JSON line from the agent and one from the daemon; then lines of JSON-RPC.
- **Gateway**: initialize, ping, `tools/list`, `tools/call`, empty resources and prompts, `notifications/cancelled`. It negotiates the protocol version
  with the SDK's list (the newest the client names that the server speaks, not the stateful 2026 one). Everything else is a JSON-RPC error.
- **Provider**: `HostProvider` calls the host's own MCP server in process (`mcpserver.Local`), with a caller that has the kinds the
  granted groups need and `Environments: [own]`. It adds nothing to the tool code: the same tools, the same checks.

## Phasing

1. **Built (2026-12-23)**: everything above except the web UI. The tests are in "As built".
2. **Web UI** (built 2026-12-23, see "As built, web UI"): the machine page's section (endpoint, grants with their scope, proposals with adopt and decline, the
   log), the tray's card for pending proposals, the `introspection` event in the state stream, wording for the environment scope
   (see "Wording"), screenshots in `docs/`. The API, the OpenAPI schemas and `web/src/api/schema.d.ts` are ready.
3. **Plugin tools** (with Gossip): a second `Provider` whose tools come from manifests, with their own allow table; `gossip_sync`,
   `gossip_status` and the like are grantable, `gossip_push` is on the never list already. The endpoint needs no change.
4. **Windows guests** (the agent for them has no Unix sockets): a named pipe, as the ssh-agent's design says. Not planned yet.

### Wording the web UI must use

- Anywhere `environment` is chosen or shown: "Every machine of this environment: its AI agent can read what they show and log: screens,
  terminals' text, logs. Private data and secrets may be among it."
- For acting tools: "It can type into a terminal of this machine, as the machine's user." (No scope choice.)
- For proposals: "This machine's Vagrantfile asks for ... It has not been granted. Adopt / Decline."
- The endpoint's state: off, waiting (machine not running), connected, unsupported (older agent; says which), error.

## As built

- **Vagrantfile**: the brief's `config.wei.introspection` does not exist; the provider block takes `mcp = true|false` and
  `introspection = [...]` (strings `"tool"` or `"tool@scope"`, or hashes `{ tool:, scope:, machines: }`), like `ssh_agent` and `isolation`. The spec has
  `MachineSpec.introspection {endpoint, requests}`; it is not part of `SpecHash`, so changing it does not make a machine out of date.
- **State kept**: `introspection.json`; the audit is in memory and the log only. The SSE state kind `introspection` was added with the web UI (see below).
- **Rates**: the bucket is `introspection.calls_per_minute` (300) with a burst of a sixth of it, at least 10; `concurrent` 8 per machine, 4 per connection; `call_seconds` 300.
- **Closing on revocation**: `Service.Revoke` compares the effective reach before and after; when it shrank, it closes what the machine owns
  (terminals, screens) at the provider. A change in the daemon's caps closes nothing until the next call (the call is refused).
- **Not covered by a test**: the podman run of `introspect_basic` (see the report that came with this change for whether it was run), a client that
  starts `wei-agent mcp --http`, the real Claude Code.

### As built, web UI

- **Where it lives.** `web/src/api/introspection.ts`, `web/src/lib/introspection.ts` (the wording of the design, the table's choices, the form's rules), `web/src/pages/machine/IntrospectionSection.tsx`, the proposals' card in `web/src/components/MachineRequests.tsx`,
  `web/mock/introspection.mjs`, `web/e2e/introspection.spec.ts`.
- **The `introspection` event** (OpenAPI first: a `StateEvent` variant whose payload is `IntrospectionOverview`): `streamEvents` sends it after the snapshot and whenever the built overview differs from the last (`withOverviewEvents`, as for egress and ssh_agent), on any change a service notifies.
  The test `TestIntrospectionEventFollowsGrantsAndEndpoint` found a real gap: `Service.SetEndpoint` did not notify, so turning the endpoint on or off sent no event (fixed). The overview has the number of pending proposals, not the proposals: the tray and the section read a machine's `GET .../introspection` when the overview changes.
- **The tray's card is per machine** and decides all of the machine's pending proposals (Adopt, Decline); one by one is the machine page's. It opens only for a proposal that appears while the page is open, not for one that was there at load, and the shield counts it.
- **Revoke** sends the grant's tool and scope (`DELETE ...?tool=&scope=`), so one scope of a tool goes and others stay. A grant of a group is named as a group with its number of tools.
- **A declined proposal** shows Adopt again (the API allows it by id); `invalid`, `capped` and `ignored` do not, and say why.
- **Wording**: the environment and machines warnings, the acting words and the proposals' text are constants in `lib/introspection.ts`, tested verbatim in `tests/introspection.test.ts` and the spec; the environment warning is shown at the choice (radio), on each grant of that scope and on a proposal that asks for it.

### Plugin tools (Gossip G6, 2026-12-30)

A first-party plugin can declare an MCP tool on one of its endpoints (`mcp: {name, description, input}` in the manifest; the endpoint lists the caller `mcp`; a third party's
manifest that has one is refused naming `/endpoints/N/mcp`). The introspection gateway has a second provider for them (`PluginProvider`), and the default-deny table has a second part
(`catalog.PluginTools()`, rows with `Plugin`): a tool without a row can't be granted and is not listed, and a row whose tool no manifest declares fails the test
`TestEveryPluginToolHasARowAndEveryRowATool`, as does a declared tool with no row. A call is the endpoint's call as the machine's AI agent (`Caller{Kind: mcp, Machine}`, the
plugin sees `Wei-Caller: mcp` and `Wei-Machine`), after the grant's scope is checked, and the plugin's permission `serves-agents:<endpoint>` must be accepted. The answer is clipped at 128 KiB and
is text from other machines. See `gossip.md`, "As built: G6". The certificate manager (`certs`) is the second first-party plugin with tools (phase 6, 2026-12-30): `certs_status` and `certs_list`
(group `certs`, up to the environment) and `certs_trust_coverage` (group `certs-coverage`, the machine itself only, because the report is that machine's agent's own text). Each has an endpoint of
its own for the caller `mcp` and answers less than the person's endpoints; see `cert-manager-plugin.md`, "As built: phase 6".

## A destroyed machine's state is gone (2026-12-27)

The owner decided (answer 3 to the review's thirteen questions, `plugins.md`) that **grants do not survive `destroy`**. This reverses "they
survive `destroy` and `up` of the same machine" in "The permission list". Introspection implements `service.Service`
(`internal/introspect/service.go`), and `MachineGone` now calls `Forget(env, machine)`: the machine's record (its grants, the endpoint choice,
the proposals declined and the Vagrantfile requests revoked under `honor`) is deleted and saved, and its connections end. The next `up` under
the same name reads the Vagrantfile as for a machine never seen: under `propose` its requests are new proposals that a person confirms
(a declined one is pending again), under `honor` they are grants again, under `ignore` they are shown as ignored. Another machine's record is
not touched; `EnvironmentGone` still forgets the rest. `halt`, `reload`, `suspend` and re-provisioning are not a destroy and keep everything.

Tests: `TestServiceContractMachineGoneForgetsTheMachineAndEnvironmentGoneTheRest` (the review's "a destroyed machine's state is gone"),
`TestADestroyedMachinesProposalsComeBackAsNewOnes`, and `TestDestroyTellsTheServicesTheMachineIsGone` (the engine tells the hub, and only after
a destroy that worked).
