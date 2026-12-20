# Gossip: an environment's own Git repository (plan, 2026-12-23)

Status: **a plan, nothing built.** **The owner answered the open questions on 2026-12-27: read "Plan after the owner's answers (2026-12-27)"
at the end first; it wins where it disagrees with the body, and the parts it replaces carry a "Superseded" note.** Round 2 (2026-12-23): sources, consolidation with `git subtree`, and the signing and
consolidation policies. Round 3 (2026-12-23): Gossip as a plugin with an API for guests and the host, reconciliation on every call, and an optional
MCP endpoint served by the guest agent. The open questions at the end are the owner's to answer before phase 1.

> **Plugins are defined in [plugins.md](plugins.md) (2026-12-25).** Where this document says what a plugin is, how a machine reaches it, or how long its data lives, plugins.md wins: one delivery mechanism (the generic relay), the plugin API on a loopback port of its container, the data a volume of the environment that machine `destroy` never touches. Phase 1 below is no longer "the plugin mechanism"; that is plugins.md's phase 1. "What each document must change" there lists the rest.

**Order changed (the owner, 2026-12-23):** the plugin mechanism below is built first, with the certificate plugin as its first user
([cert-manager-plugin.md](cert-manager-plugin.md), decision 2); Gossip's phase 1 builds on it instead of building it.

Asked for: an environment-local Git repository that gathers the changes made in the environment's machines, and pushes them
on, signed with an SSH key that the ssh-agent proxy provides ([ssh-agent.md](ssh-agent.md)). The owner's direction
(2026-12-23): **a special container in the environment, not something built into the daemon.**

## Why

Work happens inside machines, often by people or AI agents that should not hold the project's push rights:

- **Isolated machines** ([egress.md](egress.md)) have no network to the Git host. A plain `git push` cannot work, and a rule
  allowing `github.com:22` defeats much of the isolation.
- **Several machines** of one environment (a web app and a worker, or three agents trying three approaches) need to see each
  other's work without a server of their own.
- **Pushing** needs a key. Giving the machine the key, or even an agent forward, lets an untrusted guest push anything, anywhere
  that key reaches. The person should see what goes out, and the signature should come from their key, with their say.

## Why a container, not the daemon

The repository parses what guests send (packs, refs, objects). In a container that parsing is out of the host: a bug in `git`
or a hostile pack costs at most the Gossip container, not the daemon. And most of what Gossip needs already exists for
machines, so the container is mostly configuration of features that are built:

| Gossip needs | Comes from |
|---|---|
| A place to run `git` with its own files | a container machine, made and supervised by the daemon like any other |
| A repository that outlives the container | an Incus custom volume attached to it, kept when the container is rebuilt |
| Reaching the Git host and nothing else | `isolation: alone` with egress rules for the upstream only ([egress.md](egress.md)) |
| Signing and SSH authentication with the person's key | the ssh-agent proxy, with `keys`, `hosts` (the upstream's) and `confirm` ([ssh-agent.md](ssh-agent.md)) |
| Commands run by the host (fetch, push, log, diff) | the guest agent's exec, as for provisioners |
| Backups | the machine's snapshots |

The daemon keeps only what must be trusted: who may write which refs, who may push, the API, and relaying streams. It runs no
`git` itself, and the package needs no `git` dependency.

## Gossip is a plugin: an environment container with an API for guests and the host

The owner's direction (2026-12-23): the special container is a **plugin** of the environment, and it serves an **API** that
both the environment's machines and the host can call. Gossip is the first plugin; the mechanism is general, so later ones
(a package cache, a shared AI memory index, a test-result store) reuse it.

**A plugin** is a container the daemon makes for an environment from an image with a **manifest** (`/etc/wei/plugin.yaml` in
the image, read by the daemon at creation and pinned by its hash): its name, its endpoints and who may call each, the volumes it
needs, its egress rules and ssh-agent policy defaults, and what it may ask of the daemon. The daemon supervises it like a
machine (start with the environment, restart, update, snapshots) but it is not one of the project's machines.

**Its API** is HTTP served by the plugin on a Unix socket inside its container (`/run/wei-plugin/api.sock`); nothing listens on a
network. Calls reach it only through the daemon, over the plugin's agent mux:

```
machine: program ─► the guest agent's socket for plugins (/run/wei-agent/plugins/gossip.sock; `wei-agent plugin call`;
                    an MCP tool) ─► mux ─► daemon ─► mux ─► the plugin's agent ─► /run/wei-plugin/api.sock
host:    web UI / `wei plugin call gossip ...` / /environments/{env}/plugins/gossip/... ─► daemon ─► (the same)
```

- **Who calls** is said by the daemon, never by the caller: it strips any `Wei-*` header from the request and adds
  `Wei-Caller: machine|person|daemon`, `Wei-Machine: <name>` (for a machine) and `Wei-Person: web|socket` (for a person). The
  plugin trusts these because only the daemon can reach its socket.
- **Who may call what** is the manifest's, enforced by the daemon before the call goes through: each endpoint lists caller kinds
  (`machine`, `person`, `daemon`, `mcp`); a push endpoint is `person` only, a reconcile endpoint is `machine, person, daemon`.
  A call that the manifest doesn't allow is refused by the daemon with the endpoint named.
- **Limits** per caller: request and response size, calls per second, concurrent calls; streams (the Git transport) are a kind of
  endpoint the manifest declares, carried as raw mux streams rather than HTTP bodies.
- **What the plugin may ask of the daemon** (a callback API on a second socket in its container): only what the manifest declares
  and the person accepted when turning the plugin on: for Gossip, "gather these sources from machine X" (the daemon runs the
  gather through that machine's agent and streams the result to the plugin), "list the environment's machines", and "ask a person"
  (a card in the tray). Never exec in a machine, never the host's files.

**The guest agent's MCP endpoint** (the owner's direction, 2026-12-23). **The endpoint is built** as the *introspection* feature
([introspection.md](introspection.md)): `wei-agent mcp` speaks MCP on standard input and output (`claude mcp add wei --
/usr/local/lib/wei/wei-agent mcp`) and optionally Streamable HTTP on a Unix socket of the machine; it is off unless the machine's
spec or a person turns it on, the agent says `mcp/1` only then, and the daemon answers every call with what a per-machine
permission list grants (empty by default). What is left for Gossip is the plugin tools:

- **Which tools**: the endpoint gets a second `Provider` (`internal/introspect/provider.go`) whose tools come from the plugins'
  manifests: an endpoint with `mcp: {tool: gossip_sync, description, input schema}` becomes that tool, and a call to it is the
  endpoint call, routed through the daemon as above. For Gossip: `gossip_sync` (reconcile this machine's sources), `gossip_status`,
  `gossip_log`, `gossip_diff`, `gossip_branches` (the others' refs, if visibility allows). Never `push`: `gossip_push*` and
  `gossip_upstream*` are on the never-grantable list already, a manifest can't mark a person-only endpoint as a tool, and the
  daemon refuses it anyway. Plugin tools get their **own table** of grantable tools (group, acting, scope), checked at
  registration like the host's table is checked against the host's server: a tool without a row is not grantable. A person grants
  them like any other (`wei introspect grant gossip web`); a Vagrantfile may request them (`i.introspection = ["gossip"]`).
  Resources too, where a plugin offers them (a branch's diff as a resource): the gateway answers empty lists for resources and
  prompts today.
- **Who is calling**: the endpoint's calls already carry the caller kind `mcp` and the machine's name (owner
  `introspect:ENV/MACHINE`). It is no more trusted than `machine` (it is the same guest); it is separate so that a manifest can
  allow an endpoint to a machine's scripts and not to its AI agent, or the other way round, and so that the audit and the cards
  say "web's AI agent". For plugin calls the daemon passes that caller kind in the call it routes; the host provider passes it as an owner.
- **Not the host's MCP tools by default.** The host's MCP server (`internal/mcpserver`, for AI clients that drive machines from
  outside) is reached only through the permission list; a machine whose list is empty reaches nothing of the host's, and its
  Gossip tools (once they exist) are listed only if granted too.
- **A hook and a tool together**: the end-of-turn hook calls `wei-agent plugin call gossip sync` whether or not the agent uses the
  tools; the tools let the agent look at the others' work and its own state when it decides to.

## Reconciliation on every call

Gossip reconciles whenever one of its endpoints is called, rather than on its own clock. **Reconciling** is: bring in what changed
in the sources of the machines concerned (gather), merge `notes` into the code branches by the consolidation policy (subtree),
fetch upstream if the last fetch is older than a bound, and recompute what each branch is ahead or behind. So the state is fresh
exactly when someone looks at it or acts on it, and nothing runs while nobody does.

- **What triggers it**: any endpoint call, by a machine (`git push gossip`, `wei-agent plugin call gossip sync`, an AI agent's
  hook at the end of a turn, an MCP tool), by a person (opening the Gossip section, `wei gossip status`, a push preview), or by the
  daemon (a provisioner ending, `up`). Read endpoints reconcile first and then answer; the push endpoint reconciles and then shows
  the preview from the reconciled state.
- **Scope**: a call from a machine reconciles that machine's sources first (and, if visibility allows, reads the others' as they
  are); a person's call reconciles every machine of the environment that is running.
- **Debounced and serialised**: one reconcile at a time per environment; calls that arrive while one runs wait for it and share
  its result; a call within N seconds (default 5) of the last finished reconcile uses that one unless it asks `fresh=true`.
  Bounded: a gather that takes longer than a limit is cut, and the answer says which source is stale.
- **Idempotent**: a reconcile with nothing new changes no ref (the snapshot of an unchanged tree is the same tree; the subtree
  merge of a source already merged is skipped).
- **Never pushes**: reconciling only moves refs inside Gossip. Pushing upstream stays a person's call.

AI agents are the main reason for this shape: a hook at the end of each turn (Claude Code's `Stop` hook, or any tool's
equivalent) runs `wei-agent plugin call gossip sync`, so the code and the memory the agent just wrote are gathered and
consolidated together, at the moment they make sense together.

## What it looks like

> **Superseded (2026-12-27): the transport.** `git-remote-wei` and the daemon's relay of Git streams are replaced by Git's smart HTTP over
> HTTPS served by the plugin, or a shared mount: see "Transport" in the plan at the end. The rest of the picture (the container, the volume,
> the upstream through the daemon) holds, with the credentials and signing in the daemon.

```
machine web ── git push gossip ──┐                              ┌── git fetch gossip ── machine worker
  (git-remote-wei: a mux stream   ▼                              │
   through its agent, no network) daemon: relays the stream, tags it with the machine it came from (never the guest's word)
                                  ▼
                 the Gossip container (isolation: alone; wei-agent; git; a volume with /srv/gossip/repo.git)
                 receive-pack / upload-pack run by the agent; a pre-receive hook enforces ref ownership
                                  │ a person: "push web/feature to origin main" (web UI, `wei gossip push`)
                                  │ git commit -S (gpg.format=ssh) and git push, both through the ssh-agent proxy:
                                  │ the container's SSH_AUTH_SOCK; confirm cards in the tray; hosts: github.com
                                  ▼ egress: allow github.com:22 (and :443 for HTTPS remotes), nothing else
                          github.com:org/repo
```

## The parts

1. **The container.** One per environment that turns Gossip on, named `gossip` (a reserved name that a Vagrantfile machine
   can't take), made from an image we pin (a small Debian with `git` and `openssh-client`; the agent installed as on any
   machine). It isn't one of the project's machines: the Vagrantfile doesn't list it, `wei status` and the web UI show it apart
   with a badge, and `up`/`halt` of the project start and stop it with the environment. A resource cap (memory, CPU, disk on
   the volume) keeps it small.
2. **The repository** is a bare repository on a custom volume (`/srv/gossip/repo.git`). The container's own files are
   disposable: an image update rebuilds it and reattaches the volume. Destroying the environment asks before it removes the
   volume, since it may hold work nobody pushed (`wei destroy` keeps it unless told).
3. **The transport from a machine.** *(Superseded 2026-12-27: see "Transport" in the plan at the end.)* A Git remote helper in each machine, `git-remote-wei`: the guest agent's binary under a
   second name (a symlink the agent installs), so it stays libc-free and needs no package. `git push gossip` opens a mux stream
   (capability `gossip/1`); the daemon opens a stream to the Gossip container's agent, which runs `git-receive-pack` (or
   `git-upload-pack` for a fetch) on the repository with `WEI_GOSSIP_MACHINE=<name>` set by the daemon, and relays bytes both
   ways. The daemon doesn't parse Git. It works for every isolation level, since nothing goes over a network. The agent adds
   the remote to configured working trees (`git remote add gossip wei://`), never changing other remotes.
4. **Who may write what.** *(Superseded 2026-12-27: Git namespaces per machine, set by the plugin's front from the daemon's first line; no hook, no after-push check.)* The machine's name comes from the daemon (which agent the stream arrived on), never from the guest.
   A `pre-receive` hook in the container, installed by the image and not writable through Git, lets a machine update only
   `refs/gossip/<its name>/*`, refuses `refs/upstream/*`, tags, and deleting anything not its own. Reading: every ref of the
   environment (that is the "gossip"), or only its own and the upstream ones (open question 3). `receive.fsckObjects`, limits
   on pack size, object count and ref names, and no repository-supplied filters or submodules.
5. **Gathering.** What is gathered is a list of **sources** per machine, each a working tree in the machine with a kind:
   `code` (the project) or `notes` (anything else to keep with it, chiefly an AI agent's memory: a `memory/` directory, `CLAUDE.md`,
   `AGENTS.md`, a notes folder). A `notes` source need not be a Git repository: the agent snapshots the files as they are. Two
   ways, both off unless the spec says so:
   - **explicit**: the person or agent in the machine commits and runs `git push gossip <branch>`;
   - **automatic**: for working trees named in the spec, the machine's agent makes a snapshot commit on
     `refs/gossip/<machine>/wip/<branch>` with a temporary index (`GIT_INDEX_FILE`), so the guest's own index, stash and branches
     are untouched, and pushes it. On request (`wei gossip gather`, the web UI), after a provisioner or an MCP command, or every
     N minutes. Untracked files follow `.gitignore`; files over a size cap are skipped and listed.
   **Consolidation (`git subtree`).** *(Superseded 2026-12-27: notes go to one orphan branch `wei/notes`, composed by the plugin; see "The notes branch".)* The container keeps each source's history on its own ref
   (`refs/gossip/<machine>/<source>/...`) and, by the environment's consolidation policy, merges `notes` sources into the code
   branch under a prefix with `git subtree merge --prefix=<dir> [--squash]`: e.g. every machine's AI memory lands in
   `.ai/memory/<machine>/` of the branch that carries that machine's code changes, so a push brings the code and the notes that
   explain it together, and the notes keep their own history (`git subtree split` gets it back out). A prefix per machine (and
   per source) means two machines never conflict there; a conflict elsewhere stops consolidation for that branch and is shown,
   not guessed. It runs after each gather and before a push preview; the result is a ref of its own
   (`refs/gossip/<machine>/consolidated/<branch>`), so the machine's own branch is never rewritten.
6. **Upstream, inbound.** The daemon asks the container to fetch `origin` into `refs/upstream/*` (on request, on `up`, or on a
   timer), through its egress rule and the ssh-agent proxy, so isolated machines can `git fetch gossip` and rebase on the real
   base with no egress of their own.
7. **Upstream, outbound: push.** *(Superseded 2026-12-27: each remote has a policy and the daemon signs and holds the credentials; see "Upstream remotes and their policies".)* Only a person starts it (web session or Unix socket, never an MCP token or a guest, as for egress
   decisions). The person picks a machine's ref, the remote's branch, and how it is signed. The daemon has the container:
   - show what goes out (commits, diff, likely secrets flagged), and refuse what isn't a fast-forward unless the person asks for
     force-with-lease;
   - make the commits that are pushed **signed** with `gpg.format=ssh` and the person's chosen key, through the container's
     agent socket, re-signed or squashed as the **signing policy** decides (below). A guest's own signature is never what goes
     out;
   - push over SSH with the same agent, host keys checked against known hosts that the container keeps on its volume (first use
     asks the person);
   - write the audit: who, which ref, which commits, the key's fingerprint, the remote.
   With `confirm: each`, the tray shows "gossip (shop) wants to sign 3 commits" and "gossip wants to authenticate to
   github.com", so the person sees it is their push.
8. **The upstream remote** is a person's setting of the environment, and it sets the container's egress rule and the ssh-agent
   proxy's `hosts` restriction together. A Vagrantfile may **propose** one (`config.wei.gossip.upstream`), shown for a person to
   confirm once and unused before that: a project must not be able to make the host push signed work somewhere it chose.

## The policies (the environment's, set by a person; a Vagrantfile may propose them)

> **Superseded (2026-12-27).** One list of rules **per remote** replaces both tables, and the signing override is allowed only where a rule says
> so (answers 1 and 4); notes no longer sit in a code branch, so `squash-by-source` and the `prefix` field are gone. The text is kept as the
> history of where the fields came from.

Two policies decide what a push and a consolidation do, so nobody has to choose each time and the same work always goes out the
same way. Each is an ordered list of rules; the first that matches decides, and the last is the default.

**Signing policy**: how the commits of a ref become the signed commits that are pushed.

| Field | Matches |
|---|---|
| `from` | the source ref, a glob: `web/*`, `*/wip/*`, `ci/*` |
| `machine` | the machine, or a label of it (`ai: true` for machines that run an AI agent, from the spec or the MCP sessions it had) |
| `to` | the remote's branch, a glob: `main`, `wei/*` |
| `commits` | a count bound: `> 20` |
| `kind` | what the ref holds: `snapshot` (made by automatic gathering), `commits` (pushed by the machine), `consolidated` |

| Action | What goes out |
|---|---|
| `resign` | every commit rewritten with the person as committer and signer; authors, messages and order kept |
| `squash` | one commit with the whole change, its message listing the machine's commits (subjects and authors) |
| `squash-by-source` | one commit per source (the code, then each subtree prefix), so the notes are a commit of their own |
| `refuse` | nothing; the person is told which rule refused (e.g. snapshots never go to `main`) |

Example: `[{kind: snapshot, to: main, action: refuse}, {machine: {ai: true}, action: squash-by-source}, {from: "*/wip/*",
action: squash}, {action: resign}]`. The preview shows which rule matched, and the person may pick another action only if the
policy says `override: allowed` (the default) for that rule.

**Consolidation policy**: which sources are merged into which branch, where, and how.

| Field | Meaning |
|---|---|
| `source` | a source of a machine (`notes`, or a named one: `claude-memory`) |
| `into` | the code branch it follows: `same-machine` (the machine's own branches, the default) or a glob |
| `prefix` | where in the tree: `.ai/memory/{machine}/` (placeholders `{machine}`, `{source}`) |
| `squash` | `git subtree merge --squash` (one commit per merge) or the source's full history |
| `push` | whether the subtree goes upstream at all (`yes`, `no`: kept in Gossip only, `ask`) |

Notes can hold what should not leave the environment (paths, names, what the person said to the agent). The consolidation
policy's `push` defaults to `ask`, the preview lists every file under a subtree prefix separately, and the secret flags apply to
them too.

## Security (the guests are untrusted; the Gossip container is ours but holds their data)

- **The trust boundary moves into the container.** What a hostile pack can do is what a bug in `git` running there can do: reach
  the repository (other machines' refs on the volume) and the container's agent socket. It can't reach the host's files, and
  its network is only the upstream's addresses (egress). It can ask the ssh-agent proxy to sign, but every signature is
  subject to the proxy's policy (`confirm`, `keys`, `hosts`); with `confirm: each` nothing is signed without the person.
  Recommendation: keep `confirm: each` for the Gossip container whatever the project's machines use (open question 5).
- **The ref rules are enforced inside the container** by a hook that the image owns, fed a machine name that only the daemon
  sets. A compromised container could ignore them, so the daemon also checks the result: after a push it reads the refs (exec
  `git for-each-ref`) and reports any change outside the pusher's namespace as a fault.
- **Nothing from a guest runs**: no `.gitattributes` filters, no submodules, no LFS, no hooks from the repository; the container's
  git config is the image's, read-only.
- **Output shown to people** (log, diff, file names) is guest-derived text: rendered as text, control and bidi characters
  marked, big diffs cut.
- **Secrets**: the push preview flags likely secrets (private key headers, common token prefixes); a flag needs a second click,
  it doesn't block.

## API, CLI, Vagrantfile, web

> **Update (2026-12-27).** Calls to the plugin itself (`status`, `log`, `diff`, `sync`) go through the generic plugin routes
> (`/environments/{env}/plugins/gossip/...`); only what the daemon owns (remotes, their policies, credentials, push decisions) gets routes of its
> own under `/environments/{env}/gossip/`. The list below is the first idea.

- **API** (OpenAPI first, tag `gossip`): `GET /environments/{env}/gossip` (on/off, the container's state, upstream, refs per
  machine with ahead/behind), `PUT .../gossip` (turn on/off, upstream, gathering), `GET .../gossip/refs/{ref}/log` and `.../diff`,
  `POST .../gossip/gather`, `POST .../gossip/fetch`, `POST .../gossip/push` (person-only; answers with an operation),
  `POST .../gossip/upstream/confirm`; a `gossip` state event.
- **CLI**: `wei gossip status|log|diff|gather|fetch|push|upstream`, kong, like `wei egress`.
  `wei gossip push web/feature --to origin:main [--squash] [--key FINGERPRINT]`.
- **Vagrantfile**: `config.wei.gossip.enabled`, `.paths` per machine (working trees to wire up and gather), `.gather`
  (`manual|provision|interval`), `.upstream` (a proposal). Refused keys name the field.
- **MCP**: tools for an AI agent in a machine to `gather` and to list other machines' refs; never `push`.
- **Web UI**: a **Gossip** section on the environment page (the container's state, refs per machine, ahead/behind upstream, log,
  diff), a push dialog (preview, squash or re-sign, key, remote, the secret flags); the ssh-agent proxy's confirm cards in the tray.

## Phasing

> **Superseded (2026-12-27): see "Phasing for the build" in the plan at the end** (phases G0 to G7).

1. **The plugin mechanism and the transport**: plugin manifests, the plugin container with its volume and caps, the endpoint
   routing through the daemon with caller identity and the manifest's allow lists, the guest's plugin socket and `wei-agent
   plugin call`, the second tool provider of the guest agent's MCP endpoint (built: [introspection.md](introspection.md); `wei-agent mcp`, tools from manifests), `wei plugin call`, the reconcile endpoint (gather of explicit pushes, debounce, serialisation), `gossip/1` and
   `git-remote-wei`, the relay through the daemon, the pre-receive hook and the daemon's after-push check, `wei gossip
   status|log|diff`, API read routes. e2e on fake (a fake Gossip agent) and podman (two machines push and fetch each other's work,
   one of them isolated; a hostile guest: bad packs, other machines' refs, oversized pushes, filters and hooks that must not run).
2. **Upstream inbound**: the container's egress rule for the upstream, fetch into `refs/upstream/*`.
3. **Upstream outbound**: the push with re-signing or squash through the ssh-agent proxy (its phase 1 is built; the web cards come
   with its web part), known hosts, the audit, the upstream proposal from the Vagrantfile. e2e against a local SSH Git server with
   test keys and a test agent (never the person's).
4. **Automatic gathering, sources and consolidation**: snapshots with a temporary index, on request, after provisioners and MCP
   commands, on an interval; `notes` sources; the consolidation policy with `git subtree`. (The signing policy comes with phase 3,
   with `resign` and `squash` first.)
5. **The web UI** (section, push dialog), MCP tools, docs screenshots.
6. **Windows guests** (`git-remote-wei.exe`, the same mux stream).

## Open questions for the owner

1. **Signing** (decided 2026-12-23: re-sign and/or squash, decided by a policy; see "The policies"). Still open: may the person
   override the policy's action at push time by default (`override: allowed`, as planned), or only where a rule allows it?
2. **Gathering**: explicit pushes, automatic snapshots, or both (as planned)?
3. **Visibility**: may every machine fetch every other machine's refs (the "gossip"), or only its own and upstream, with sharing
   turned on per machine?
4. **Who may push upstream**: a person only (as planned), or also rules ("push `refs/gossip/ci/*` to `origin` branches `wei/*`
   without asking")?
5. **The Gossip container's ssh-agent policy**: always `confirm: each` (recommended, since it holds every machine's data), or
   what the person sets, like any machine?
6. **The image**: ours, pinned and built with the package (like the WSL image), or a stock distribution image with `git`
   installed at first start?
7. **Relation to synced folders**: a machine whose project folder is synced from the host already writes to the host's working
   tree. Should Gossip skip such paths, or treat the host's own repository as another upstream?
8. **The name** in the product: "Gossip" in the CLI, API and docs, or a plainer label in the UI ("Shared repository")?
9. **AI memories**: which tools' memory locations should `notes` know by name (Claude Code's project `memory/` and `CLAUDE.md`,
   `AGENTS.md`, others), and should their default `push` be `ask` (as planned) or `no`?
10. **Consolidation target**: notes into the code branch under a prefix (as planned), or into a separate branch
    (`wei/notes`) that only references the code commits?
11. **Plugins beyond Gossip**: only images we ship (pinned, built with the package), or also third-party plugin images that a person
    adds (with the manifest shown for consent, like a browser extension's permissions)?
12. **How a guest reaches a plugin** (partly decided 2026-12-23: the guest agent can optionally serve MCP; see "The guest agent's
    MCP endpoint"). Still open: besides MCP and `wei-agent plugin call`, a Unix socket per plugin (as planned), a loopback HTTP
    port, or both? And should the MCP endpoint be on for every machine of an environment that has plugins, or only where the spec
    says (as planned)?

### The owner's answers (2026-12-27)

1. **Overriding the signing policy at push time: only where a rule allows it.** "It's the foundation."
2. **Gathering: both** explicit pushes and automatic snapshots.
3. **Visibility: yes**, every machine may fetch every other machine's refs in the environment.
4. **Upstream pushes: each remote gets a policy** (the owner: "the remote registry should have got a policy, so we don't have to
   persist on in-person scenarios"): rules per remote decide what goes without asking, instead of a person for every push.
5. **Transport:** machines reach Gossip over **HTTPS by default, with certificates from the `certs` plugin** (the internal issuer,
   phase 4), **or share the repository directly through shared mounts** (a shared volume). This replaces the ssh-agent question.
6. **The image:** define **requirements for box images** (what a box must provide to serve as a plugin's image) and **ship an
   out-of-the-box image through the catalog**.
7. **Folders synced from the host: skip** (no use case yet).
8. **The name:** "Gossip" is fine with the owner; alternatives may be proposed if a better one fits.
9. **AI memories:** as recommended: Claude Code's `memory/` and `CLAUDE.md`, and `AGENTS.md`, by name; default `push: no`.
10. **Notes: a single branch independent of the code** (an orphan branch, e.g. `wei/notes`), not a prefix in the code branch.
11. (Settled 2026-12-25: first-party plugins only.) 12. (Settled in plugins.md: the API on a loopback port.)

## Plan after the owner's answers (2026-12-27)

Status: **a plan, nothing built.** This section turns the answers above into something that can be built on what exists: the plugin
mechanism and the generic relay ([plugins.md](plugins.md), phases 0, 1 and 1b are built), the internal issuer and the zone
([cert-manager-plugin.md](cert-manager-plugin.md), phase 4), shared volumes ([volumes.md](volumes.md)), the catalogue
([catalogue-boxes.md](catalogue-boxes.md)) and the egress service ([egress.md](egress.md)). Where it disagrees with the body above, **this
section wins**; the body keeps the history, and the parts it replaces carry a "Superseded" note. What the owner decided is marked
*(owner)*; everything else is **proposed**, and "What is still open" lists the ones that are worth a question.

What changes, in one table:

| Body above | Now |
|---|---|
| `git-remote-wei` over a `gossip/1` stream relayed by the daemon | Gone. Git's own smart HTTP over HTTPS, served by the plugin, carried by the generic relay (a `stream` endpoint with a `loopback` listener). *(owner, answer 5)* |
| The plugin's own image: a small Debian pinned by the package | A catalogue box with requirements (below). *(owner, answer 6)* |
| `pre-receive` hook plus the daemon's after-push check | Git namespaces, one per machine, chosen by the plugin's front from what the daemon says. |
| Notes merged into the code branch with `git subtree` | One orphan branch `wei/notes`, independent of the code. *(owner, answer 10)* |
| A person pushes upstream, each time | Each remote has a policy; a rule may allow a push without asking. *(owner, answer 4)* |
| `ssh-agent` proxy signs and authenticates from the Gossip container | The daemon signs and holds the credentials; the container holds none (plugins.md, rule 9). |
| Two policies (signing, consolidation) | One list of rules per remote, and a small consolidation setting for the notes branch. |

### Transport (owner, answer 5)

**The recommendation: HTTPS to `gossip.<zone>` by default; a read-only shared mount for fetch where it fits.**

#### HTTPS, served by the plugin, carried by the relay

```
git in the machine ── https://gossip.<zone>:8418/me.git ─► 127.0.0.1:8418 in the machine (the agent's relay listener)
        │ TLS ends in the plugin, not in the agent or the daemon
        ▼ one mux stream per connection
daemon: relay.Server -> the plugin dispatcher: the stream is "git"; caller = the machine whose session carried it
        ▼ first line, from the daemon: {"caller":"machine","environment":"shop","machine":"web","endpoint":"git"}
the Gossip plugin's front (Go): reads that line, then does the TLS handshake with its leaf for gossip.<zone>,
        then net/http/cgi -> `git http-backend` on /var/lib/wei-plugin/data/repo.git, with GIT_NAMESPACE set from the line
```

- **The name** is `gossip.<zone>` (`<folded env>.wei.internal`, plugins.md decision 10), the port `8418` (default, `config.wei.gossip.port`
  to change; a port already used in the machine makes the agent report the relay unavailable, naming the port, as the registry's plan says).
  The agent writes the remote into the working trees it was told about (`git remote add gossip https://gossip.<zone>:8418/all.git`, with
  `pushurl` `.../me.git`) and never changes another remote.
- **How the name reaches the listener.** A plugin has no network card, so the name is not an address of the peers' network. It resolves
  to the machine's own loopback: the agent keeps a marked block in `/etc/hosts` (`127.0.0.1 gossip.<zone>`, its lines only, removed with the
  relay), which works with every isolation level and with the proxy and `via none` ways out; the zone is already in `NO_PROXY` (cert phase 4),
  so git doesn't send it to the egress proxy. The transparent DNS needs nothing new. The reserved name has one cost: **a machine named like
  a first-party plugin would own `gossip.<zone>`**, so the daemon refuses such a machine name at the spec, naming `/machines/N/name`
  (open question 1).
- **The certificate.** The plugin makes its own key (on its volume, 0600) and a CSR, and asks the daemon for a leaf through a new callback,
  `certs.issue-service`. The daemon, not the plugin, decides the name (`<plugin name>.<zone>`) and forwards the CSR to a new `daemon`-only
  endpoint of `certs`, which re-parses the CSR and checks every field as it does for machines (names, key type, lifetime from the policy:
  7 days by default). So the CA stays in `certs` (rule 9), the leaf is under the internal issuer's name constraints (it already permits the
  zone), and no new CA exists. The plugin renews at two thirds of the lifetime; with `certs` down it keeps serving the leaf it has, and its
  health says `degraded` as the leaf's end nears. Gossip **requires `certs`** for this transport (open question 8).
- **What TLS is for here, said plainly.** The bytes never leave the machine, the mux and the daemon, so TLS adds no secrecy against the
  host. It gives what the owner asked for: git and every other HTTP tool verify the name and speak the way they do with any server, and a
  later change of the path (a name on the peers' network, a tailnet) needs no change in the tools. It does not identify the machine; the
  daemon does.
- **Trust in the machine.** The agent sets `http.https://gossip.<zone>:8418/.sslCAInfo` to the environment's root (the file `cert get`
  already keeps as `root.pem`), for that URL only, so the transport works for a `via none` machine that doesn't get the root in its system
  store, and no other server's trust changes. Git needs to be in the machine; the agent says so (naming the missing program) when it isn't.
- **Who is calling: the daemon's word, never the guest's.** The machine is the session that carried the stream (`relay.Who`), put in the
  first line before any guest byte. The front reads that line before the handshake and ignores any `Authorization` header or client
  certificate the guest sends (git sends none: the front never answers 401). A client certificate would prove only what the guest holds, and
  every process of a guest is "the guest", so it adds nothing.
- **Refs ownership, per machine, by Git itself.** The front sets `GIT_NAMESPACE=machine/<name>` for `/me.git` and enables `receive-pack`
  only there. A machine's pushes land under `refs/namespaces/machine/<name>/...` and it sees them as plain `refs/heads/...`; it can't name
  another machine's namespace (a ref called `refs/namespaces/machine/db/...` is pushed *inside* its own). `/all.git` has no namespace, no
  `receive-pack`, and a fetch refspec `+refs/namespaces/*:refs/gossip/*` shows every machine's refs and the upstream's (namespace
  `upstream`), which is the visibility the owner chose (answer 3). `hideRefs` keeps a source that a person marked private out of `/all.git`.
  The daemon's after-push check of the body is dropped: it needed an exec in the plugin, and the namespace is enforced in Git's own code.
  The plugin's health reports a check `refs` (no ref outside `refs/namespaces/{machine,upstream}/`, `refs/wei/`), failing if one appears.
- **Limits and hostile input.** The repository is on the plugin's own volume, **never mounted in a machine**, so a guest can't write its
  config or hooks. The front passes the settings that matter as `GIT_CONFIG_COUNT`/`KEY`/`VALUE` (they beat the repository's own config):
  `core.hooksPath` to an empty directory, `receive.fsckObjects`, `transfer.fsckObjects`, `receive.maxInputSize`, `http.receivepack`,
  `uploadpack.allowAnySHA1InWant=false`, no `protocol.*` but `https`/`file`, and `GIT_CONFIG_NOSYSTEM`. The plugin **never checks a tree
  out and never runs git in a tree a guest wrote**, so a filter, a hook or a submodule in a pushed tree is only data. Rate and concurrency
  are the endpoint's (a git operation is a few short connections; the manifest raises the relay's default burst for this endpoint, and a
  scenario proves a burst of snapshot pushes isn't refused).
- **What of the old design remains.** The generic relay replaces `git-remote-wei`, `gossip/1` and the "gossip socket per plugin"; nothing of
  them is built, so nothing is removed. `wei-agent plugin call gossip ...` stays for the control calls (`sync`, `status`), as plugins.md has it.

#### A shared mount, for fetch

A person (or the Vagrantfile, as a proposal) may choose `transport: mount` for a machine. What is safe, given that guests are untrusted and
that a bare repository holds files Git *executes* (`hooks/`, and config keys such as `core.fsmonitor`, `core.sshCommand`,
`uploadpack.*`):

- **The authoritative repository is never shared.** It stays on the plugin's own volume (`wei-plugin-gossip`).
- **Fetch: a second volume, `wei-plugin-gossip-export`,** a `shared` volume of source `plugin:gossip` that the plugin writes and every
  machine in `mount` mode has as a **read-only member**, at `/mnt/gossip` by default. The plugin keeps a bare repository there (made with
  `git fetch` from the authoritative one into a fresh `objects/`, with only the refs of `/all.git`), whose `config` and `hooks/` the plugin
  alone writes. A machine runs `git fetch /mnt/gossip/repo.git '+refs/gossip/*:refs/gossip/*'`. The guest's own git reads the
  plugin's files, which is no more than it reads from any remote it fetches from, and can't write them (read-only device). The plugin
  writes into it with a rename of whole pack and ref files, so a reader never sees a half-written ref.
- **Push: never by writing into a shared repository.** Each machine in `mount` mode gets its own **inbox volume**,
  `wei-plugin-gossip-in-<machine>`, read-write for that machine and **read-only for the plugin**, at `/mnt/gossip-inbox`. The machine drops
  `git bundle` files there (`wei-agent gossip push` makes the bundle and then calls `sync`). The plugin reads a bundle with `git bundle
  verify` and `git fetch <bundle>` **into its own repository**: a bundle is a list of refs and a pack, with no config and no hooks, so there
  is no hostile repository to run anything. The refs land in the machine's namespace; which machine owns an inbox is the volume's
  membership, which the daemon made, not a name the guest wrote. Bundle size, ref count and object count are capped, and `fsck` runs on
  the fetched objects.
- **Who makes the members.** The manifest declares the volume templates (`export`: every machine in `mount` mode, `ro`; `inbox`: one per
  such machine, that machine `rw`), and the **daemon** applies them. This is a new kind of volume rule in `internal/volumes` (today a plugin's
  volume has no members for machines, `volume_plugin_owned`); the plugin gets no `volumes.members` callback. It needs permissions
  `volume:export` and `volume:inbox` in the list a person accepts.
- **Limits of the mount.** A VM takes the disk only at its next start (`pending_restart`, volumes.md), a Windows machine is refused, ids
  differ for a machine with another id map, and snapshots of a machine don't hold the volume. So `mount` is for containers; a machine that
  can't use it is told naming the reason (`transport/mount`).

**Which is the default and when the other is used.** HTTPS is the default for every machine: it is the same for containers, VMs and (later)
Windows, it supports push and fetch with Git's own tools and the same protocol checks, and it needs nothing from the volumes work. The mount
is used (a) for **big repositories** where a fetch through the relay would copy a lot and a local path is faster, (b) for a machine that
**has no HTTPS-capable git** or whose trust can't be set (a person's call), and (c) where the environment has **no `certs` plugin**, since
mount mode needs no certificate. Push by bundle is clumsier than `git push`, which is a reason to keep HTTPS the default and not a goal to
remove it.

### The image (owner, answer 6)

The owner asked for **requirements for box images** (what a box must provide to serve as a plugin's image) and **an image shipped through
the catalogue**. Today a plugin's image is a tarball made in memory from one embedded Go binary (an init and the program; plugins.md "The
image"); that suits `certs`, which needs nothing else, and stays as the `embedded` kind. A plugin that needs programs (Gossip needs `git`)
uses the new `box` kind: **its image is a catalogue box, plus our program injected by the daemon.**

**Requirements** (checked by the daemon; each refusal names the requirement and, for the manifest, the field):

1. **Marked.** The catalogue entry has `plugin_image: <plugin name>` (a field of the strict loader), the built image carries
   `user.wei.plugin-image=<name>` and `user.wei.recipe=<hash>`, and the manifest pins `image: {kind: box, entry, recipe}`. Only an entry
   of the built-in catalogue can be a plugin image (plugins.md decision 5: first-party only); an administrator's entry in
   `/etc/wei/catalogs/` with the field is refused. Such an entry is **not offered to Launch**: it appears in the Catalogue as "used by the
   Gossip plugin", with its build state.
2. **A container, Linux, the host's architecture.** A plugin never needs a VM.
3. **An init that works with no network.** PID 1 reaps and starts the agent's unit (systemd, as every catalogue box). Units that wait for or
   use a network are masked in the recipe (`systemd-networkd-wait-online`, `networking`, `ssh`, `cloud-init`, apt timers), so the container
   is ready in a few seconds with no card. The program itself raises `lo` (an `SIOCSIFFLAGS` ioctl) at start, as our init does now, so
   `DialLoopback` works whatever the init does (the spike's one finding).
4. **No network at all in the image's config.** The daemon makes the instance with `Profiles: []` and no `nic` device (as now) and refuses
   a box whose image config asks for a device, a profile or a `raw.lxc` line. The manifest's `egress` stays the only way out and is the
   daemon's to apply (phase G4).
5. **Users.** The image has an unprivileged account, `wei-plugin` (uid 10001), and a directory `/var/lib/wei-plugin` where the volume is
   mounted. The program starts as root (to raise `lo` and `chown` its own volume directory), then **drops to `wei-plugin`** before it reads
   anything a guest sent; `git` runs as that user. The image has no other login, no `sshd`, no shell for `wei-plugin`.
6. **The program is not in the image.** The daemon pushes the embedded `wei-plugin` binary to `/usr/local/libexec/wei-plugin/<name>` at every start
   (root, 0755, replacing what is there) and starts it as an agent job, as it does today. So a package update changes the program with no
   rebuild of the box, and the manifest's hash covers the program's SHA-256. The box can't smuggle in a different program under that path.
7. **What it must contain**, named by the manifest (`needs_programs: [git>=2.39]`): checked by a self-test the program answers at first start
   (`--selftest`, a JSON of versions and paths, as an agent job); a missing or old one puts the plugin in `error` naming it, with no retry
   until a person acts. The self-test is also a health check named `image`.
8. **Pinned, not signed.** The recipe is embedded in the daemon (so it is as trusted as the package), the packages come from the
   distribution's signed archive (as `mariadb` and `valkey` do), and the manifest pins the recipe hash and the **fingerprint of the box
   the daemon built** (recorded in `plugins.json` at build, trust on first build, on this host). A box whose fingerprint or recipe hash
   isn't the pinned one is `needs_review` with the plugin running only on what was accepted. No signatures, no registry of images
   (decision 5). An update of the base image shows in `wei box outdated`, and **the plugin changes only when a person updates it** (a new
   fingerprint is a new manifest hash, shown and accepted like any change of permissions).

**The Gossip image: the catalogue entry `wei/gossip-image`** (a container; base Debian 13; the same build as `valkey` and `mariadb`):
`git` (with `git-http-backend`'s CGI, which is in the `git` package), `ca-certificates` (the upstream's name, once the egress inspection root
is added by the daemon), `openssh-client` only if SSH remotes are built (open question 7), the `wei-plugin` account, the masked units, and
nothing else: no editor, no compiler, no package manager left in use. Not in it: the program, the agent (installed by the engine as for any
instance), keys, credentials, a repository, a config of ours. Build: the existing `box_create` catalogue source under the build machine's
egress list (`deb.debian.org:443` only), as every entry does; **offline**, the first enable of Gossip with no network and no built box ends in
the plugin's state `error` with `image_unavailable` and the reason, never a half-working container, and once built nothing needs the network
again (the box is cached). Whether the package should also carry a pre-built rootfs for hosts that are never online is open (question 5).

Fitting the mechanism that exists: the **manifest** gets `image: {kind: embedded|box, ...}` and `needs_programs`; the **hash** covers the
recipe, the fingerprint and the program's digest; the **permissions** list is unchanged for the image (it asks for no new power), and gains
`volume:repo`, `callback:certs.issue-service`, `serves-machines:git` and `serves-agents:sync`; **health** gets the checks `image` and `refs`
beside the plugin's own (`leaf`, `repo`); the **lifetime table** is unchanged (the box is the container's image: disable removes the container and
keeps the box; deleting the environment doesn't delete the box, a box is the host's).

### Upstream remotes and their policies (owner, answer 4)

"The remote registry should have got a policy, so we don't have to persist on in-person scenarios." Gossip keeps a **list of the
environment's remotes** (not the OCI registry plugin), and **each remote has a policy** that decides what a push does without a person.

**A remote** (kept by the daemon, in the environment's record of the plugin, not in the plugin and not in the Vagrantfile):

```
name        origin                         a label, a ref-safe name
url         https://github.com/org/repo.git   https (first), or ssh later (question 7); no other scheme, no file:, no ext::
credential  a name of a secret the daemon holds (write-only), or none (public fetch)
fetch       {enabled, every}               fetch into refs/namespaces/upstream/<remote>/... for the machines to see
push        the policy below
```

**The push policy**: an ordered list of rules, the first match decides, the last is the default (and the default of a new remote is `ask`).
It replaces the old signing and consolidation policies for what goes out.

| Field | Meaning |
|---|---|
| `from` | the Gossip ref, a glob over `<machine>/<ref>`: `web/feature/*`, `*/wip/*`, `ci/*` |
| `machine` | a machine, a pattern, or a label (`ai: true`) |
| `kind` | `commits` (pushed by the machine), `snapshot` (made by the automatic gathering), `notes` (the `wei/notes` branch) |
| `to` | the remote's branch, a glob: `wei/*`. A push to a **protected** branch (the remote's default branch, `release/*`, any tag) is `ask` whatever the rules say, unless the rule sets `protected: allow` itself |
| `where` | limits: commits at most N, files at most N, bytes at most N, fast-forward only (always, for `allow`) |
| `action` | `allow` (push without asking), `ask` (a card for a person), `deny` (refuse, saying which rule) |
| `sign` | how the commits go out: `resign` (rewritten with the person as committer and signer; authors, messages and order kept), `squash` (one commit, its message listing the machine's commits), `none` (only for a remote whose rule says commits are signed by the machine's own keys, never the default) |
| `key` | the key's fingerprint (the daemon's, below) |
| `override` | `allowed` or `never` (default `never`): whether the person may choose another `sign` at the card. **Only where a rule allows it** *(owner, answer 1)*. |
| `rate` | pushes per hour, so a loop of an AI agent can't flood a remote with allowed pushes |

An example: `[{kind: notes, action: deny}, {from: "*/wip/*", action: deny}, {machine: {ai: true}, to: "wei/*", action: allow, sign: squash,
where: {commits: 50, ff: true}, rate: 6}, {to: "wei/*", action: allow, sign: resign}, {action: ask, sign: resign, override: allowed}]`.
The preview and the card name the rule that matched; the secret flags (key headers, token prefixes) apply to every push and **turn an `allow`
into an `ask`** (so nothing flagged ever goes out unseen); a push to a remote with no rule that matches is `ask`.

- **Who sets it: a person** (web session or Unix socket; never a machine, an MCP token or a plugin). A Vagrantfile may **propose** remotes and
  rules (`config.wei.gossip.remotes`): the daemon shows them as a pending change, a person confirms the whole thing once (the shown diff is
  what is applied), and a proposal **that would loosen** an accepted policy (an `allow` where there was `ask`, a wider `to`) is a new
  confirmation, never applied in silence. A Vagrantfile carries no credential: a field that looks like one is refused naming it, as for egress.
- **Credentials: held by the daemon** (plugins.md decision 9, and the registry's decision 5): a name in the daemon's secrets (0600, write-only
  in the API, never in a log, event, spec or the plugin's container). For an **HTTPS remote** the plugin's container runs `git push` and `git
  fetch` through an egress rule for the remote's host that the daemon makes when the remote is confirmed, **with the header added on the
  way out** (egress R7, with inspection by `certs`): the container sees a request that works and never the token. For **signing** the plugin
  has a small program as `gpg.ssh.program` that sends the buffer to a new callback, `sign.sshsig`; the daemon checks the namespace is `git`,
  applies the rule's `key`, `confirm` and the person's presence as the ssh-agent proxy's policy does (the key is in the person's own agent, the
  daemon's global one or the CLI's lease of the confirming person), and returns a signature. The plugin never sees a private key, and a
  compromised plugin can ask for signatures only through that callback, which is audited and rate limited. SSH *authentication* to a remote
  (a person's key for `git push` over SSH) needs the ssh-agent proxy to serve a plugin container as a session of its own owner, which isn't
  built; it waits (question 7).
- **Plugin egress is a prerequisite that doesn't exist yet.** *(The design note is written, 2026-12-29: [plugin-egress.md](plugin-egress.md); it recommends keying the subject in the person's environment as `plugin:<name>`, not under `api.DaemonOwned`, and waits for the owner.)* A manifest that lists an egress rule is refused today (plugins.md, phase 1) and
  egress.md knows machines only. G4 starts with the design note in egress.md of how a plugin container is a subject of egress (its name
  under `api.DaemonOwned`), the rule the daemon makes from a confirmed remote (a `daemon` rule, `Source = daemon`), and the permission
  `egress:<host>` a person accepts.
- **Audit**: every decision is a line of the change log (kind `gossip`, action `push`, `ask`, `deny`, `fetch`): the remote, the rule's index
  and its label, the refs and the number of commits, the machine, the key's fingerprint, the credential's **name**, how it was decided
  (`rule` or the person's surface), and the result. A denied push is logged too. The per-remote history is shown in the UI. A rule edit is a line.

### The notes branch (owner, answers 9 and 10)

- **One orphan branch, `wei/notes`**, independent of every code branch, kept in Gossip at `refs/wei/notes` (and pushed only if a remote's
  rule with `kind: notes` allows it; the default of the policy above, and of the notes themselves, is **no**, as answer 9 says).
- **How it is built.** Each machine's `notes` sources are snapshotted by its agent (below) onto the machine's own namespaced refs, one per
  source, with their own history. The plugin composes `wei/notes` from them with plumbing, not `git subtree`: a tree with `<machine>/<source>/`
  prefixes (`git read-tree --prefix`, `write-tree`, `commit-tree`), whose parent is the previous `wei/notes` and whose message lists each
  machine's source commit. Two machines never share a prefix, so there is no merge and no conflict; each source's history stays on its own
  ref (the thing `git subtree split` was meant to give). It is composed on every reconcile that brought a new notes commit, and is idempotent.
- **Which sources, by name** *(owner, answer 9)*: Claude Code's project `memory/` directory and `CLAUDE.md`, and `AGENTS.md`, found in a working
  tree the spec lists (the agent matches by name; nothing outside the listed trees is read). The spec may name others
  (`config.wei.gossip.notes`).
- **The code branches never carry notes**, so the signing action `squash-by-source` and the `prefix` field of the old consolidation policy are
  gone. What is left of "consolidation" is the list of sources included in `wei/notes` and which of them a person marked `private`
  (kept in the machine's namespace but out of `/all.git` and out of the composed branch).
- Notes can hold what shouldn't leave the environment; the preview lists their files one by one and the secret flags apply.

### Gathering, visibility and the rest of the answers

- **Gathering: both** *(owner, answer 2)*. **Explicit**: a person or an agent in the machine runs `git push gossip <branch>` (to `/me.git`), or `wei-agent
  gossip push` (HTTPS or mount's bundle). **Automatic**: for the trees the spec names, the agent makes a snapshot commit with a temporary
  index (`GIT_INDEX_FILE`) on `refs/wip/<branch>` of the machine's namespace, and pushes it; on `wei-agent plugin call gossip sync` (an AI agent's
  end-of-turn hook), after a provisioner, on request and every N minutes. A notes source that isn't a Git repository is snapshotted into a
  private repository in the agent's state directory (never inside the person's folder). Untracked files follow `.gitignore`; over-size files
  are skipped and listed. The guest needs `git`; the agent says so when not.
- **Visibility** *(owner, answer 3)*: every machine may fetch every other machine's refs (`/all.git`); a source a person marks `private`
  is the one exception. Writing is only one's own namespace.
- **Synced folders are skipped** *(owner, answer 7)*: the daemon gives the agent the machine's synced-folder mount paths, and a tree under one is
  refused as a source, naming `/machines/N/gossip/paths/M`. The host's own repository is not treated as an upstream.
- **Signing override only by rule** *(owner, answer 1)*: the rule's `override` field, default `never`; the card shows the choice only when it is
  `allowed`. A person who wants another action edits the rule (an audited act), instead of picking one in a dialog.
- **Reconcile on every call** (round 3) stays as written, except that "gather" is the agent's snapshot or a bundle's fetch, and "subtree" is the
  composition of `wei/notes`; it never pushes upstream by itself except where a rule says `allow` (it then pushes after the reconcile, within
  the rule's `rate`).

### Naming (owner, answer 8)

The owner is happy with "Gossip" and asked for a better name if one fits. Candidates, one line each:

- **Gossip** (keep): a machine tells the others what it knows; fits the behaviour, including notes that spread; short; the owner likes it.
  A mild cost: it reads as "rumour" to someone new, so the UI's subtitle says "the environment's shared Git repository".
- **Commons**: names what it is for (a shared place), no joke; but it clashes in speech with "common" and has no verb.
- **Hub**: the plain word for a shared repository server; but it reads as "GitHub" and says nothing about machines learning from each other.
- **Cairn**: a pile each traveller adds a stone to for the next; fits notes and work left for others; unfamiliar to most.
- **Moot**: a meeting where everyone brings what they have; short and distinctive, but obscure and easily misread ("moot point").

**Recommendation: keep Gossip**, with the plain subtitle. Whatever it's called must be decided **before phase G1**: the name is the plugin's
relay name, the volume `wei-plugin-gossip`, the hostname `gossip.<zone>`, the CLI group `wei gossip`, the API tag and the first-party
reserved machine name. Renaming later is a rename of all of them.

### Phasing for the build

Each phase ends with the checks of AGENTS.md, and its scenarios on **fake** and **podman** (the fake runs the real `git` of the test host in a
temporary directory behind the fake guest, as the fake `certs` runs in the daemon's process; a test skips with the reason if `git` is absent).
A phase that changes the manifest or an API changes `api/openapi.yaml` first, then runs `npm run gen`.

**G0. A plugin image from a box.** *(Prerequisite; no Gossip code.)* The manifest's `image: {kind: box}` and `needs_programs`; the catalogue
entry field `plugin_image` and the entry `wei/gossip-image`; the requirements checker (`internal/plugin/imagecheck`); the program's injection and
its digest in the hash; the `--selftest`; the `image` health check; the `image_unavailable` state; the entry not offered to Launch.
- *Spike first (half a day, podman target)*: build the box, make the instance with no card, push the program, run it as a job, `DialLoopback` to
  it; confirm that the units masked in the recipe are enough for no wait, that the volume's ownership works for `wei-plugin`, and the startup time.
- *Exit*: the `probe` test plugin (a second manifest, test builds only) runs from the box on podman and does what it does from the embedded image.
- *Tests*: a unit table where each requirement fails once (marked, wrong type, a `nic` device, a profile, `raw.lxc`, a missing `git`, an old one, a
  fingerprint or recipe that differs, an administrator's entry with `plugin_image`); a fuzz of the catalogue entry's `plugin_image` block and of the
  selftest JSON; scenario `plugin_box_image` (podman: build, enable, call, kill and come back, a changed base fingerprint is `needs_review`, no network at
  build is `image_unavailable`; fake: the checker against a described image, the program in-process).

**G1. The repository over HTTPS (the smallest useful slice).** The `gossip` plugin (manifest, front, `git http-backend` through `net/http/cgi`, namespaces,
`/me.git` and `/all.git`); the `git` stream endpoint with a `loopback` listener on `8418` (the agent's relay `Port`); the preamble and TLS in the front;
`certs.issue-service` (the daemon's callback and the `certs` endpoint) and the leaf's renewal; the agent's `/etc/hosts` block, the remote's URL and
`sslCAInfo`; `wei-agent gossip setup|push|fetch|status`; `sync`, `status`, `log`, `diff` as plugin endpoints; `wei gossip status|log|diff`; the machine-name
reservation; health checks `leaf`, `repo`, `refs`, `image`. Not in G1: snapshots, notes, remotes, the mount, the web section beyond the Plugins tab, MCP tools.
- *Exit*: on podman, two machines of one environment (one `isolation: alone`) set up, push and fetch each other's work over `https://gossip.<zone>:8418`
  with plain `git`, a third machine with `via none` does too, and `wei gossip status` shows each machine's refs; a restart of the daemon, of the
  plugin and of `certs` leaves the repository and the service intact; a renewal happens.
- *Tests*: unit: the preamble parser (fuzz), the namespace mapping, the config the front passes (a table), the CSR name check in `certs`; scenarios
  `gossip_basic` (above), `gossip_tls` (a wrong name, an expired leaf, a `certs` outage, trust only for the Gossip URL), `gossip_hostile` (a guest forging a
  first line and `Wei-*` headers, writing into another machine's namespace and into `upstream`, deleting what isn't its own, a pack over the limit, a
  pack with a bad object, `.gitattributes` filters and a `core.fsmonitor` in a pushed tree that never run, a hundred connections, a machine of another
  environment), `gossip_lifetime` (destroy every machine: the repository stays; disable and enable; the volume's delete question). Fake and podman.

**G2. The shared mount.** The volume templates and the daemon's member rule (`export` ro, `inbox` rw); `wei-agent gossip push` by bundle; the plugin's
bundle intake and the export repository's update; `transport: mount` in the spec and the CLI; the refusal for VMs and Windows.
- *Exit*: a container in `mount` mode fetches from `/mnt/gossip/repo.git` and pushes by bundle; a VM is told it can't; HTTPS and mount machines see
  the same refs.
- *Tests*: `gossip_mount` (podman): the read-only property (the guest can't write the export), a hostile bundle (bad pack, huge, a ref outside its
  namespace, a repository dropped in place of a bundle) leaves the plugin intact, atomic reads under a concurrent update, two machines don't see each
  other's inbox; a fuzz of the bundle intake; fake: the volume rule's unit tests.

**G3. Gathering and notes.** The agent's snapshots (temporary index, private repository for non-Git sources, size caps, synced folders skipped), `gather` modes,
the notes sources by name, the composition of `wei/notes`, `private`, the end-of-turn hook text in the docs.
- *Exit*: an AI-agent-shaped scenario (a working tree and a `memory/` folder in two machines) ends with the code on each machine's refs and one `wei/notes` with
  both memories under their prefixes, none in a code branch.
- *Tests*: `gossip_snapshot` (the guest's index, stash and branches untouched; ignored files; a big file; a path under a synced folder is refused),
  `gossip_notes` (two machines, a conflict-free composition, idempotence, a private source absent from `/all.git`), unit tests of the composition.

**G4. Remotes, fetch and the policy.** Plugin egress (the egress.md note first), the remote list and its API (`/environments/{env}/gossip/remotes`,
person-only, credentials write-only), the policy engine (a pure function with a table test and a fuzz), the Vagrantfile's proposals and their loosening
rule, fetch into the `upstream` namespace, `wei gossip remote|fetch`.
- *Exit*: a remote (a test HTTPS Git server in a podman machine, with a token) is fetched through the egress rule with the header added by the daemon; a
  machine that is `alone` rebases on `refs/gossip/upstream/...`; `grep` for the token in the plugin container, its volume and its logs finds nothing.
- *Tests*: `gossip_remote_fetch` (podman), unit tests of the policy's matching (first match, default `ask`, protected branches, the secret flag turning `allow`
  into `ask`, `override: never`), a refusal for each bad remote URL (scheme, `ext::`, a private-address policy as egress has), a hostile Vagrantfile that
  proposes a loosening.

**G5. Pushing out, signing and the audit.** The push path with `resign` and `squash`, `sign.sshsig`, the confirm cards, the audit lines, the rate.
- *Exit*: against the test server, a push by a rule goes without asking, a push that needs a card waits for a person, a denied push is refused and logged,
  the commits are signed with a test key from a test agent (never the person's), and the container held neither key nor token.
- *Tests*: `gossip_push` (podman): the four outcomes, a force push asked for and refused, a flagged secret, the rate, the audit lines; unit tests of the rewrite
  (authors and order kept, the squash message); the callback's namespace check.

**G6. The web section, MCP tools, docs.** The Gossip section of the environment page, the remote and rule editor, the card, the MCP tools
(`gossip_sync`, `gossip_status`, `gossip_log`, `gossip_diff`, `gossip_branches`; never push), `docs/gossip.md`, screenshots. Tests: vitest and Playwright as
for the other sections; the introspection table's check that no plugin tool is grantable without a row.

**G7. Windows guests** (Git for Windows, the relay's loopback port): waits for the Windows agent's relay (plugins.md: none yet).

### The G0 spike (2026-12-27, podman target, `dir` pool, Incus 7.7)

The question the plan asked: can a box made by a catalogue recipe serve as a plugin container with no card and no profile, the program pushed in
at start? Done by hand in the podman environment with the recipe's script (`git`, `ca-certificates`, the account, the masked units) run in a
build machine of `images:debian/13/cloud` and published, then an instance made through the REST API exactly as the daemon makes plugin
instances (`profiles: []`, a `root` disk, the volume as a `disk`), then the program pushed and started. Results:

- **It works.** The container has `profiles: []`, no `nic` in its expanded devices, and no `raw.lxc`; the image says `profiles: [default]` and
  Incus ignores that when the request names an empty list. (Every published box says `[default]`, being published from a machine that had it, so the plan's
  "refuse a box that asks for a profile" can't be applied to the image: the checker looks at the container's profiles instead. `plugin_box_container` first ran
  with the image-level check and refused every box.)
- **Startup:** `incus start` until the first `exec` succeeded, 1.5 s; `systemctl is-system-running` says `running` with no failed unit and no job;
  `systemd-analyze`: 1.17 s in userspace, the slowest unit 0.8 s (`systemd-machine-id-commit`, because the box's `/etc/machine-id` says
  `uninitialized`, which is wanted). The masked units are enough: no wait for a network (`systemd-networkd-wait-online`, `networking`, `ssh`,
  `cloud-init*` through `/etc/cloud/cloud-init.disabled` and masks, the apt timers); `systemd-networkd` and `systemd-resolved` still run and cost 56 and 35 ms.
- **`lo` is up** (`/sys/class/net/lo/flags` is `0x9`): systemd raises it as PID 1, so a systemd box needs nothing from the program. The program
  still raises it at its own start (as `init` did), so the answer does not depend on the init (the spike of 2026-12-25 found it down with no init).
- **The volume** arrives root-owned, mode `0711`, at the path of the disk device; `/var/lib/wei-plugin` (the account's home) is the image's. A root
  program that `chown`s the volume's directory to `10001:10001` lets a process of the `wei-plugin` account write there and run `git`
  (checked with `incus exec --user 10001`). So the plan's order is right: root at start, drop after the chown.
- The pushed program (`/usr/local/libexec/wei-plugin/<name>`, root, 0755) serves on `127.0.0.1:9001`, and a connection to it answered with no card.
  What the spike did not do by hand is the agent's `DialLoopback` and `StartJob`; those are the engine's own path and were proven for an
  image of ours on 2026-12-25 (they need neither systemd nor a card); the scenario `plugin_box_image` checks them on this box.

Consequence for the build: nothing in the plan changes. One decision: the account is made with `groupadd`/`useradd` at fixed id 10001, with
`/usr/sbin/nologin` as its shell (the plan's "no shell for `wei-plugin`").

### What is still open

Short; each has the recommendation I'd build.

1. **Reserve first-party plugin names as machine names** (a machine called `gossip` would own `gossip.<zone>`)? *Recommended: yes, refused at the spec naming
   the field; nothing is released, so nothing breaks.*
2. **Port `8418`**, configurable per environment. *Recommended: yes.*
3. **Is `mount` for containers only** (a VM needs a restart to take the disk)? *Recommended: yes; VMs use HTTPS.*
4. **Notes visible to every machine** by answer 3, or hidden unless shared? *Recommended: visible, with a `private` flag a person can set per source.*
5. **Offline hosts**: build the image from the recipe at first enable (needs the network once), or also carry a pre-built rootfs in the package? *Recommended:
   the recipe only, as catalogue decision 1 says; revisit if a first use with no network turns up.*
6. **Protected branches always ask**, even where a rule says `allow`, unless the rule says `protected: allow`? *Recommended: yes.*
7. **Remotes: HTTPS with a token first, SSH later** (SSH needs the ssh-agent proxy to serve a plugin container)? *Recommended: yes; SSH when someone needs it.*
8. **Gossip requires `certs`** for HTTPS (enabling one proposes the other), and works without it only in `mount` mode. *Recommended: yes.*
9. **Plugin egress** (G4's first step) is a design of its own in egress.md. *Recommended: write that note before G4 and ask the owner then.* **Written 2026-12-29: [plugin-egress.md](plugin-egress.md), 12 questions for the owner.**
10. **The name** (above): *Recommended: keep Gossip, decide before G1.*

### The owner's answers on the revised plan (2026-12-27)

All ten remaining questions as recommended: first-party plugin names are reserved as machine names; port 8418, configurable; the
shared mount for containers only (VMs use HTTPS); notes visible to every machine with a per-source `private` flag; the image built
from its recipe only; a push to a protected branch always asks; HTTPS-token remotes first, SSH later; HTTPS needs `certs`, mount mode
works without it; the plugin-egress note is written before G4 and brought to the owner; the name stays **Gossip**. G0 started.

## As built: G0, a plugin image from a catalogue box (2026-12-27)

What exists now (the `gossip` plugin itself does not: G1 builds it). The decisions marked PROPOSED are mine where the plan left room or where
what I built differs from the plan's words; the owner confirms or changes them, as for the earlier phases.

**The parts.**

- **Manifest** `image: {kind: embedded|box, entry, needs_programs}` (`internal/plugin/manifest/manifest.go`, OpenAPI `PluginImageDecl`); `certs` is `embedded`.
  A `box` manifest names the catalogue entry, the programs the box must hold (`git>=2.39`: a name and an optional minimum, at most 8), and its
  `Command` must be `/usr/local/libexec/wei-plugin/<name>`, the path the program is pushed to. The view also gives `recipe_hash`, the recipe of
  the entry for this computer's architecture, so a person reads what is built.
- **Catalogue**: the entry field `plugin_image: <plugin>` (a name, not a block: the plan said "block"; there is nothing else to put in it). The
  strict loader accepts it only with `type: container` and no `service`, `lifecycle`, `parameters` or `grants`, and it is in the recipe hash. A
  `LoadTeam` entry with it is left out with `Pointer: /plugin_image` and its file. A machine that names such a box is refused at
  `/machines/N/box` (`catalog.PluginImageRefusal`), as is a launch of its built box; `GET /box-catalog` carries `plugin_image` and the
  web UI shows "Plugin image: NAME" with no Launch (Boxes and Box pages also block a launch from a built box of one). The "no such box"
  message does not list them. Entry `wei/gossip-image` ships (Debian 13, `git`, `ca-certificates`, the `wei-plugin` account uid/gid 10001 with
  `/usr/sbin/nologin`, masked units, `/usr/local/libexec/wei-plugin`); the build marks the image `provision.plugin_image=<plugin>`. The test
  builds also have `probe-image` (`internal/catalog/entries-test/`, embedded only with `egress_test`; `scripts/check-release.sh` looks for it).
- **The checker** `internal/plugin/imagecheck`: requirements `marked, container, architecture, no-profile, no-network, no-raw-lxc, account, init,
  loopback, programs, selftest`. `Check` looks at the image (what `FindImage` says, the container's own state when there is one), `Verify` at the
  program's `--selftest` JSON (strict schema, 16 KiB, text cleaned of controls and direction marks, at most 64 programs). The program only
  reports facts; the daemon decides. Every refusal is `<requirement>: <what is wrong>`.
- **The program** (`cmd/wei-plugin`): `--selftest [--need git>=2.39]...` and, at every start, raising `lo` (an ioctl, Linux only).
- **The service** (`internal/plugin/boximage.go`, `ensure`): find the box (`PluginBoxFind`, no network) -> if missing or built from another
  recipe, build it in the background (`PluginBoxBuild` = an ordinary `box_create` operation; the plugin is `starting` with the reason "building the
  box...") -> `Check` -> pin or compare the fingerprint -> `PluginEnsure` with the box's fingerprint (an image reference, so a later rebuild can't change
  what the container is made from) -> **push the program every time the container is made or started** (`PluginPush`, a tar of one file; the agent writes
  beside it and renames over it) -> `--selftest` -> `Verify`. A failure that is about the image is the plugin's state `error` whose reason begins with the code
  (`image_unavailable: ...`, `image_invalid: ...`, `needs_review: ...`), and it is not retried by itself; the image state is its own field (`image.state`).
  A container that fails the checks is removed. A failed build is `image_unavailable` once and not tried again until the plugin is turned on again.
- **Pinning.** The manifest hash a person accepts is `H(manifest, program digest, recipe hash)`. The box's fingerprint is kept in `plugins.json`
  with the recipe it belongs to: trust on first build (the first box the daemon found for that recipe on this host), recorded in the change log. A box with
  another fingerprint is the image state `needs_review` (`needs_review: true` on the plugin, the health check `image` degraded); what runs goes on running; the
  plugin does not start again on it (so a crash after a rebuild lands in `error: needs_review`) until a person accepts it with `accept_image` (the fingerprint
  they saw; any other is refused naming `/accept_image`), which pins it and makes the container again (instance hash = H(manifest hash, pinned fingerprint)).
  A new recipe (a new daemon) forgets the pin: the first box of the new recipe is trusted as the first ever was.
- **Health**: the daemon adds a check named `image` to every box plugin's report (reserved: a plugin that reports its own `image` check makes the probe fail). `ok`
  with the programs it found, `degraded` while a new box waits, `failing` for the others.
- **Engine**: `PluginBoxFind|PluginBoxBuild|PluginPush|PluginSelftest` on `engine.Plugger` (incusengine; `enginetest`/`fakeengine` twin). After Incus makes
  the container the engine runs `CheckInstance` on what Incus says (profiles, expanded devices, `raw.lxc`, privileged) and removes the container on a problem.
- **Fake target**: the fake's box has a fingerprint that changes at each build (a build counter), the build check reads the marker `catalog-offline`, and
  `plugin-box-flaw` makes the next box have one of 14 flaws (builtin `fake_catalog(offline, flaw)`); the program runs in-process, so push and self-test are
  counted and synthesised.
- **Surfaces**: `wei plugin enable|status|list` (the box line in the manifest, the image state, both fingerprints, asking to accept a changed box; machine-readable
  `plugin-image`), the web Plugins tab (image row, a notice and the fingerprints in the dialog, `accept_image`), docs/plugins.md "The image", docs/catalog.md.

**Tests.** `imagecheck` unit tables (every requirement fails once; each selftest fact fails once; the version order; the strict parser; `FuzzParseSelftest`,
`FuzzParseNeed`); catalogue tests (the field, its refusals naming the pointer, the recipe hash, the administrator's entry, `FuzzParsePluginImage` on the
entry text); service tests with a stub engine (`boximage_test.go`: pinned and pushed, pushed at every start, no network is `image_unavailable` and not
retried, the build in the background, a changed box and its acceptance, each image failure once); the incusengine fake (a container from a pinned
fingerprint, no profile, no card, the catalogue listing, a machine refused); web unit and Playwright. Scenarios `plugin_box_image` (fake and podman; the
plan's exit: build, enable, call, kill and come back, a changed base is `needs_review`, no network is `image_unavailable`; on the fake the 14 flaws)
and `plugin_box_container` (podman: the container as Incus has it, the program's own `--selftest`, the volume, the box left alone).

**PROPOSED decisions** (plain words; each is open to the owner):

1. **The entry name has a hyphen** (`gossip-image`): catalogue entry names may now have a single hyphen between words (`a-b`, never `a--b`, leading or trailing);
   `wei/base-13` still reads as base at version 13. A name that is also another entry's name and one of its versions stays refused (the rule `NewSet` already had), and
   `Resolve` takes an exact entry name before it tries name-version.
2. **The fingerprint is pinned beside the manifest hash, not inside it** (the plan said a new fingerprint is a new manifest hash). The hash is of things the daemon
   ships (the program, the recipe); the fingerprint is of something this host built, so it can't be in a hash the person compares across machines. A changed
   fingerprint is `needs_review` with its own acceptance. *Alternative: put it in the hash, and make a rebuild ask for the whole manifest again.*
3. **A changed box blocks a restart, not a running plugin.** A plugin that is running goes on; the next start (a crash, a halt and up, a daemon restart that
   finds the container down) is `error: needs_review`. Safer than running on an unaccepted box, at the cost of one step of friction after a rebuild.
4. **Disabling a plugin forgets its pin**: the record goes with the plugin, so turning it on again trusts the box built then. (A person turning it on has
   just been shown the manifest, including the recipe; the alternative is a pin that outlives the plugin, which nothing needs yet.)
5. **A failed build is `error`, sticky, with the code in the reason**, not a state of its own: the plugin states stay the six there are, and the image states are a
   field. The build itself is not held by the service's lock (a build is minutes).
6. **The program does not drop to `wei-plugin` in G0.** Nothing in G0 reads a guest's bytes as git; G1 (where git first runs) owns the chown and the drop,
   and its test. The account exists, is checked, and the spike showed the order works.
7. **The program is pushed at every start**, not only when the container is made, and the replace is a rename beside the old file; a running process keeps the old
   inode. A box can't hold another program at that path across a start.
8. **No pre-built rootfs in the package** (question 5, as the owner answered): a first enable with no network is `image_unavailable`.
9. **A plugin's image is marked `provision.plugin_image`** (the image property of this codebase) and not `user.wei.plugin-image` as the plan wrote: image
   properties are `provision.*` here, `user.wei.*` are instance config keys.
10. **The self-test runs after the container is up and the program pushed, and is asked again while systemd says `starting`** (up to `StartTimeout`, 60 s; a real systemd
    needs several seconds after the agent first answers: found by `plugin_box_container`). It is an agent job that ends, not a step "at first start" inside the plugin's own run:
    the plugin never starts on a box that failed, and the `image` health check shows what that run found (it does not run the program again). `needs_programs` is a list of `name[>=version]` strings checked from the
    program's `--version` output by name (git: `git --version`), not by the packages' names.

**Leftovers.** The drop to `wei-plugin` and the volume chown (G1); the `gossip` plugin and its manifest (G1); `wei/gossip-image` builds on the real host only
when something enables a box plugin, and nothing ships that does (the probe is test-only); a Windows or macOS daemon can build the box on a Linux Incus only;
the box page's "built from" does not yet say which plugin uses it beyond the Catalogue's badge.

## As built: G1, the repository over HTTPS (2026-12-27)

What the plan's G1 asked for, and nothing of G2 on (no snapshots, notes, remotes, mount, web section or MCP tools).

**What is there.**

- The plugin `internal/plugin/gossip` (shipped; registered in both registries and in `cmd/wei-plugin`): the manifest (box image `wei/gossip-image`,
  `git>=2.39`, volume `data` 4 GiB, callback `certs.issue-service`, endpoints `status`, `log`, `diff`, `sync`, `setup`, `renew`, `health` and the stream `git`),
  the front (`front.go`), the push command parser (`push.go`), the repository and the forced Git environment (`repo.go`), the certificate manager (`leaf.go`).
- **The front** reads the daemon's first line from the raw connection a byte at a time, parses it strictly (at most 1 KiB, no unknown field, caller `machine`, endpoint
  `git`, the environment this plugin serves, a machine name a namespace can be made of) **before** the TLS handshake, then serves one connection with `net/http` over
  `tls.Server` and a handler that closes over the machine. Three path shapes under `/me.git` and `/all.git`; nothing else (no dumb protocol, no `..`). `git-receive-pack`
  only on `/me.git`. The request headers `git http-backend` sees are built, not copied (`Git-Protocol` only `version=0|1|2`, `Content-Type` the exact one, gzip only on a
  fetch). The push body's pkt-line command list is read up to the flush before Git sees a byte (`ReadCommands`): at most 100 commands, 40-hex ids, refs only under
  `refs/heads/`, `refs/tags/`, `refs/wip/`, no `namespaces`, `..`, control or non-ASCII character, at most 200 bytes, no shallow line, no push certificate; the bytes read
  are handed to Git again in front of the rest. `net/http/cgi` runs `git http-backend` with `GIT_NAMESPACE=m-<machine>` (`/me.git`) or none (`/all.git`, `http.receivepack` off).
- **Git's environment** is `GIT_CONFIG_COUNT/KEY/VALUE` (beats the repository's `config` and every file) plus `GIT_CONFIG_NOSYSTEM`, `GIT_CONFIG_GLOBAL=/dev/null`, a `HOME`
  of the plugin's, no other variable: `core.hooksPath` (an empty folder that nobody can write), `core.fsmonitor=false`, `receive.fsckObjects`, `transfer.fsckObjects`,
  `receive.maxInputSize`, `http.receivepack`, `uploadpack.allowAnySHA1InWant=false`, `protocol.allow=never`, no attributes file. At most 8 Git processes at once.
- **The certificate**: the plugin makes a key and a CSR for `gossip.<zone>` (the zone from `ServeEnv.Environment`, which the container's `WEI_PLUGIN_ENV` gives) and asks
  through the callback socket; the daemon forwards to `certs`' `POST /v1/internal/service-issue` (daemon-only) with the service name taken from **whose callback socket it is**;
  `certauth.IssueInternal` with `by=service` requires the CSR's names to be exactly `[<service>.<zone>]` and no client use. A new key each time, the leaf and the key in one 0600
  file, the root beside it. Renewed at 2/3 of the life (looked at every 30 s, retried after 5 s with none and after 5 min with one), `POST /v1/renew` forces it. Health `leaf`:
  `degraded` with none or renewal a sixth of the life late, `failing` when ended.
- **Dropping privileges**: `cmd/wei-plugin` (`drop_linux.go`) makes the data folder the account's (0700; a walk only when the folder was not already its), then `Setgroups(nil)`,
  `Setgid`, `Setuid`, and checks that it can't come back. Only when the image has the `wei-plugin` account and the process is root, so the embedded image of `certs` is unchanged.
  This is before any Git runs, as G0 left it.
- **The name in the machine**: `RelayConfig.Host` (agent API): the agent keeps one marked `/etc/hosts` line (`127.0.0.1 NAME # wei-relay-RELAY`) and `relay.json` in the relay's
  folder, both removed with the relay; lines of that exact shape from a former agent are swept at start; the network manager and the relay manager write the file under one lock.
  `Endpoint.ZoneName` makes the daemon set `Host` to `<plugin>.<zone>`; `Endpoint.PortSetting` names the setting that changes the port.
  Changing the setting restarts that relay on its new port.
- **`wei-agent gossip`** (`internal/agent/guest/gossip_cmd.go`): `setup`, `push`, `fetch`, `status`. It stays free of libc (Git is a program it runs).
- **`wei gossip status|log|diff`** over the plugin call route (no new REST route); the answers are documented as OpenAPI schemas (`GossipStatus`, `GossipLog`, `GossipDiff`,
  `GossipSetup`, ...) with a contract test, `web/src/api/schema.d.ts` regenerated.
- **Reserved names**: `api.FirstPartyPluginNames` (`certs`, `gossip`); a machine of that name (any case) is refused at `/machines/N/name`; a test in `builtin` keeps the list and the shipped
  plugins together (the test-only probes aren't in it).
- **The G0 leftover**: the self-test wait no longer holds the service lock (`s.op`); it is released across the 500 ms sleep and the step ends quietly (`errPluginGone`) when the
  plugin was turned off meanwhile. `TestTheSelftestWaitDoesNotHoldTheServiceLock` fails without it.

**Tests.** Unit: the preamble parser and its fuzz, `ReadCommands` and `CheckRefName` with fuzz, `parsePath`, the forced Git environment, `CleanText` with fuzz, the certificate's life
with a fake clock (due at 2/3, failure keeps the old one, expiry, a restart reads it, another name's file is not taken, a certificate for another name or without the root is refused),
and against the real Git (skipped when it is absent): push and fetch over TLS with two machines, headers that claim another machine, a forged first line gets no TLS, a hundred
connections, wrong name and untrusted root, a hostile list of ref names and pushes, a bad object (`.git` entry), an over-limit pack, hooks / filters / `fsmonitor` that never run.
`certauth`: a service's certificate (the name, extra names, another zone, client use, no CSR). `certs`: the endpoint is the daemon's. Agent: the hosts line (sweep, change, remove, a fuzz),
`wei-agent gossip` against a socket and real Git, Git missing. Scenarios `gossip_basic`, `gossip_tls`, `gossip_hostile`, `gossip_lifetime`.

**PROPOSED decisions** (plain words; each is open to the owner):

1. **The name reaches the machine through a general `RelayConfig.Host`**, not a Gossip path in the agent: any plugin with a loopback stream may have a name in the zone. The agent owns the
   `/etc/hosts` line, and the port and name are in `relay.json` for programs.
2. **The port is a plugin setting** (`port`, 1024-65535, validated where the person sets it, naming `/config/port`), not a Vagrantfile key yet. Git's trust is per URL, port included,
   so after a change the machines run `wei-agent gossip setup` again.
3. **A service's certificate is in `certs`' log as `by: service`, `machine: gossip`**; the reserved name keeps a machine from colliding with it. Its lifetime is the policy's
   (7 days by default), so the plugin renews about every 4.7 days.
4. **`certs.issue-service` is a callback permission, and the daemon fixes the name** from the plugin whose callback socket it is; `certs` checks the CSR again (belt and braces).
5. **No typed REST routes** for the plugin's answers; the CLI and the later web use the generic call, and the shapes are in OpenAPI.
6. **Machines may call `status`, `log`, `diff`, `sync` and `setup`** (the owner chose that machines see everything); `renew` is a person's or the daemon's. `sync` does `git gc` in G1.
7. **A push is parsed before Git sees it**; the push parser is the plugin's, not Git's `update` hook (hooks are off). Over-long input is refused with 403 and a sentence naming what, not an HTTP
   error Git would show as "protocol error".
8. **The agent's relay now half-closes the program's connection when the daemon ends its side** (`relay.go`, `CloseWrite` after the copy from the stream). Before, a program
   that was turned away after the opening (the endpoint's concurrency limit) waited for an answer on a connection nobody closed, until its own timeout; found by `gossip_hostile`
   (a hundred Git clients at once; 5 minutes), covered by `TestAProgramSeesTheEndOfAStreamTheDaemonEnded` (fails without it). The program's own side stays open.
9. **A daemon that finds a plugin running starts its callback relay** (`ensureCallback` on the adopt path of `reconcile`, not only in `ensure`): found on a real Incus by
   `gossip_basic` (after a daemon restart the plugin's renewal failed with no callback socket); `TestADaemonThatRestartsAdoptsARunningPlugin` now counts the stub's attaches.
10. **Fake target**: a machine's loopback relay port is a hash of who asks, the same every time (it was a new free port at every attach, which a Git remote can't follow). The
   fake daemon keeps nothing across `daemon_restart()` (environments are in memory), so the daemon-restart part of the exit criterion is checked on podman only.
11. **"Enabling one proposes the other"** (Gossip proposing `certs`) is not built: with `certs` off, `wei gossip` shows `certificate pending` and the health is degraded, and the agent's `setup` says why.

**Leftovers.** A podman run of the four scenarios (see the report of the build for what ran); the web section (G2+); a Vagrantfile key for the port; the over-limit pack is a unit
test (a 256 MiB push in a scenario would be slow); `sync` has no CLI. A Windows machine has no relays and so no Gossip.

### The owner's answers on G1's proposed decisions (2026-12-28)

"I'd follow the recommendations for Gossip G1": items 2 to 10 as built. Item 1 is replaced by the agent's resolver
(`agent-resolver.md`, decided the same day): `gossip.<zone>` becomes a zone record served by the agent, not an `/etc/hosts` line.
Item 6: add a rate limit on a machine's `sync` (`git gc`), so a compromised machine cannot keep the repository busy. Item 11: build
the offer: turning Gossip on with `certs` off offers "Turn on certs too", accepted by a person (the same shape as the certs answer 5c).

## As built: G2, the shared mount (2026-12-28)

What the plan's G2 asked for, plus the two owner decisions on G1 (a rate limit on a machine's `sync`; "Turn on certs too"). Nothing of G3 on.

**What is there.**

- **Volume templates** (`internal/plugin/manifest/manifest.go`, `shares.go`): a manifest may declare `volume_templates` (`api.PluginVolumeTemplate`): a name, `per` (`environment` or `machine`),
  `select` (`mount-transport`: the machines whose spec says `gossip: {transport: mount}` and that can have it), the plugin's path and access, the machine's path and access, a quota
  and an optional initial mode. A person accepts each as `volume:<name>` (the manifest hash covers them). Gossip declares `export` (per environment: the plugin `rw` at
  `/srv/gossip/export`, the machines `ro` at `/mnt/gossip`, 4 GiB, mode `0777` for the root folder: the plugin's account may start before the disk is attached) and `inbox`
  (per machine: the plugin `ro` at `/srv/gossip/inbox/<machine>`, that machine `rw` at `/mnt/gossip-inbox`, 1 GiB, mode `1777`: any user of the machine can drop a file).
- **The member rule** (`internal/volumes/plugin.go`): `EnsurePluginShare` (a volume of a plugin with `initial.mode`), `SetPluginMembers` (exactly these machines, source `plugin:<name>`;
  a machine the engine can't give a shared volume is returned with the reason and left out), `ListPluginVolumes`; `RemovePluginVolume` takes the members first. A person's `Patch`,
  `AddMember` and, found while testing, `RemoveMember` of such a volume are refused (`volume_plugin_owned`): `RemoveMember` had no guard.
- **The plugin service** keeps the machines that ask for the mount from the specs it is told (`SyncSpec`, replayed at start) and applies the templates when the plugin's container is made
  and again, live, when the selection changes (`syncShares`: the container's disks are added and removed in place; the data disk stays first; the device of a template volume is
  `data-<hash of the volume name>`, so one machine coming or going does not touch the others' disks). A machine that asked and can't have it is a link of state `unsupported` with the field
  and the reason. Disabling takes the machines from the volumes and keeps them; `--delete-data` removes them. `engine.PluginDisk.ReadOnly` is carried to the Incus device.
- **The refusal for VMs**: `gossip.transport: mount` on a virtual machine (a Windows machine is one) or on a machine whose name is over 39 characters is refused where the spec is read, naming
  `/machines/N/gossip/transport` (`api.GossipMountMachineErrors`, in `ValidateSpec`).
- **The Vagrantfile and the spec**: `i.gossip = :mount` (or `"mount"`, or `{ transport: :mount }`; `:https`) in the provider block, `MachineSpec.gossip` (`GossipSpec`), the loader's own refusal of anything else
  naming `config.vm.provider incus gossip`. The field does not make a machine out of date (`SpecHash` is a whitelist).
- **The plugin's side** (`internal/plugin/gossip`): `bundle.go` (`ParseBundle`: a strict reader of the header, with a fuzz), `intake.go` (`POST /v1/intake`, machine callers only: for the calling
  machine's inbox, at most 16 `*.bundle` files a call; each is opened with `O_NOFOLLOW`, must be a regular file of at most 256 MiB, is copied to a file of the plugin's own while hashed,
  skipped when its digest was taken already (256 remembered per machine, in `intake-state.json`) or it was refused before (decision 12), parsed, and fetched with `git fetch --atomic <copy> +<ref>:refs/namespaces/m-<machine>/<ref>`
  under the forced Git environment plus `protocol.file.allow` for that one process), `export.go` (the export repository at `<export>/repo.git`, made with `git init --bare --template=`,
  updated by `git fetch --prune --atomic` from the authoritative one into its own object store; a debounced exporter kicked by an intake, a push over HTTPS and `sync`, and run on a timer and
  when the mount appears; `git gc --prune=1.hour.ago` every 50 updates and at `sync`). `/v1/setup` answers `transport: mount` with the export and inbox paths when the caller's inbox is
  attached (no certificate needed); `/v1/status` has a `mount` section.
- **The agent** (`internal/agent/guest/gossip_mount.go`): `setup` for the mount (trusts the export's path with `safe.directory`, remote `gossip` = the path, no push URL), `fetch` (with `-c safe.directory`), `push`
  by bundle (a thin bundle on `refs/gossip/*`, or the refs alone when the plugin has everything, or `-full`; temporary refs `refs/wei-push/*`; written under a dot-name and renamed; `POST /v1/intake`; the answer
  printed; the files the plugin took are removed), `status`. The agent stays free of libc. Which road a repository uses is the URL of its remote.
- **`wei gossip status`** shows the export and each inbox; `wei gossip` for a mount machine and an HTTPS machine shows the same refs.
- **The rate limit on `sync`**: see decision 7. **"Turn on certs too"**: see decision 8.
- **Fake engine**: a plugin's volumes of templates are folders of the plugin's own (`ServeEnv.ExportDir`, `InboxRoot`, `NoMountCheck`); a fake machine can't see them (fake volumes are records), so the
  mount is tested on the fake by unit tests of the member rule, of the service, and of the plugin's intake with the real Git; `gossip_mount` runs on podman only.

**Tests.** Volumes: the rule (`export` ro for each selected machine, `inbox` rw for the one machine, the initial modes, a person's member change refused, an unsupported machine told why, removal takes members first, the
volume survives the last destroy). Plugin service: the templates follow the specs live, unsupported links, disable and `--delete-data`. Manifest permissions. Plugin: `ParseBundle` table and `FuzzParseBundle`; refused files remembered (junk that sorts first no longer holds a good bundle back, a restart keeps the memory, a changed file is read again, a removed one forgotten, the status lists them), the bound, and folders and links not using the sixteen; the intake against
the real Git (a bundle, a thin bundle, a missing prerequisite, a hostile inbox of fifteen kinds with no change to any ref, `fsck` clean and no copy left, no inbox, the inbox of another machine, reads while it is updated, a
push over HTTPS reaching the export with the same refs, no hooks and no template in the export, the endpoint is the calling machine's alone); the `sync` limit with a fake clock. Agent: setup, push, fetch, thin then full, refusals,
no inbox, status, against the plugin's real intake. Vagrantfile: `gossip`. Spec: the VM and the long name refused naming the field. Scenarios: `gossip_mount` (podman), `gossip_hostile` (extended; fake and podman).

**PROPOSED decisions** (each is open to the owner):

1. **The spec is the one source of who uses the mount**: `MachineSpec.gossip.transport` (`https` default, `mount`), set by the Vagrantfile or the API. There is no person-level store of transports: a person edits the spec, as for every other field.
2. **A VM or Windows machine is refused at the spec** (and by Incus's own limit not at run time): a Windows machine is a VM, so one check says both. No runtime check of the guest's OS.
3. **The manifest has volume templates**, with the one selector the daemon knows (`mount-transport`), and the plugin has no call to ask for members: the daemon decides from the specs. The inbox's volume name is
   `wei-plugin-gossip-inbox-<machine>`, which limits the machine's name to 39 characters (a check at the spec, not a rename).
4. **A push by bundle is one `POST /v1/intake` of the calling machine**, not `sync`: `sync` stays maintenance (decision 7). The plugin can't delete from the inbox (read-only), so it remembers digests and the agent
   removes what it pushed. A bundle can't delete a ref (HTTPS can); refs `refs/wei-push/<ref>` or plain `refs/heads|tags|wip/...` are taken, in the caller's namespace only.
5. **The export is a copy by `git fetch`, in place**, not a rebuild of a fresh object store: a rebuild is O(history) at every push, and the mount is for big repositories. Readers see each ref whole and its objects there, but not one
   instant for all refs. A machine's fetch `git fetch /mnt/gossip/repo.git '+refs/gossip/*:refs/gossip/*'` gives the same ref names as `/all.git`.
6. **The export's root folder is 0777 and the inbox's 1777** (Incus `initial.mode`, honoured where the pool's driver knows it; a pool that refuses the key gets the volume without it, and then only root in the machine can drop a bundle). The machines have the export read-only, so
   the mode lets none of them write; the plugin may start before the disk is attached.
7. **The limit on `sync`**: a machine may start one once in 10 minutes, and no machine within 1 minute of any run (any caller's); a person or the daemon is held to 10 seconds after any run only (an authenticated, deliberate call: "I just pushed a lot, pack it now", and a script
   in a loop is slowed, not locked out). A refusal, and a `sync` that is running now, is `429` with `Retry-After` (seconds) and a sentence, replacing G1's 409. The state is in the plugin's memory (a restart gives one more run, nothing worse). The numbers were chosen so that a
   compromised machine can use at most one `git gc` in ten minutes, and a repository of the size the quota allows (4 GiB) packs in seconds to a minute or two.
8. **"Turn on certs too"**: `PLUGIN_REQUIRES = {gossip: [certs]}` in the web code and `pluginRequires()` in the CLI (the manifest has no field for it; a mapping there would be a new field for one pair). In the web, the enable dialog of Gossip shows a notice and a button that opens certs' own
   `EnableDialog` (its own manifest, its own hash); Gossip can still be turned on without certs. In the CLI, `wei plugin enable gossip` at a terminal asks "Turn certs on too? [y/N]" and, on yes, prints certs' manifest and asks for its permissions first;
   `-y` alone never turns certs on, `--with-certs` (with `-y`) accepts both manifests; off a terminal and without the flag only the notice is printed.
9. **Mount machines keep the HTTPS relay** (the `/etc/hosts` line, until the agent's resolver replaces it): their `wei-agent gossip` still works over HTTPS if a repository's remote is changed back.
10. **A `-full` push and the empty bundle**: a push of what the plugin already has sends the refs alone (a pack of no objects), which the plugin accepts when it has the objects (a bundle with a corrupt pack is also "accepted" when
    every tip is already in the repository: no object is read from the pack, and a ref is set to an object the repository has, as an HTTPS push of an empty pack does).

11. **A push waits when the daemon limits the plugin's calls**: the plugin's endpoints have a token bucket (a burst of ten, then one every two seconds for `intake`'s 30 a minute); found by `gossip_mount` (eight pushes in a loop after a hostile
    inbox failed with a 429). The agent waits two seconds and asks again (twelve times at most); `TestGossipPushWaitsWhenTheDaemonSaysTooManyCalls` fails without it.
12. **An inbox is read in the order of its names, sixteen files read a call; a refused file is remembered and skipped** (the owner's change, built): the first read of a file that is refused for what it is (not a bundle by its header, a refused ref, a pack Git won't take, larger than 256 MiB,
    and, without a read, a folder, a link, a pipe, a file under 32 bytes) leaves an entry in `intake-state.json` for the machine: name, size, modification time, the SHA-256 of what was read (none for the files that were not read), the reason and the time.
    At the next call a file whose name, size and time are those of the entry is skipped after one `lstat`: it is not read, not in the answer and not counted in the sixteen (the limit counts the files that were *read*). A file that changed (size or time) is read again, and its entry
    is replaced or dropped; the same bytes under a new name are known by the digest (the answer is the stored reason, with no parse and no Git, but it is a read). An entry goes when its file is no longer in the inbox (checked at each call whose listing was not cut at 4096 names).
    **The bound** is 256 entries for a machine (`api.MaxGossipRefused`, about 140 KiB of state at worst, the same count as the 256 digests of what was taken). Past it a refusal is *not remembered* (the 257th file is refused as before: read at each call), and older entries are not pushed out by newer junk:
    pushing out would make a crowd of junk read again in turn and starve the later bundles again. So junk beyond 256 plus sixteen files, all unremoved, still holds that machine's later bundles back; it can't hurt another machine. **A restart keeps the memory**: it is in the state file, written at the end of each call, as are the digests of the bundles that were taken
    (a state that can't be read starts again, which only costs the reads). Not remembered, because the file may be taken later or the failure is of the moment: a bundle that needs commits the repository lacks (they may arrive by another bundle or a full push), a read that failed or was cut by the context, and an error when the file could not be opened for a reason other than a link.
    A file that the plugin skips is shown to the machine's user: `GET /v1/status` lists them in `mount.inboxes[].refused` (name, reason, time), and `wei gossip status` prints `skipped <name>: <reason>` under the inbox. The agent still removes the files it pushed itself; the plugin still can't remove any.
    What is not changed: a file of the taken bundles (the digest list) is read again at each call while it stays in the inbox (the agent removes what it pushed, so only a person's copy stays); the memory goes by name, size and time, so a machine that changes a refused file and sets its size and time back keeps it skipped, which hurts only that machine.

**Real Incus (podman, Incus 7.7, `dir` pool):** `gossip_mount` passes. `initial.mode` is honoured on a custom volume (a non-root user of a machine writes to its inbox), plugin disks are added and removed while the container runs, and the shared read-only disk is read-only for root in the machines.

**Leftovers.** A per-machine view of the transport in `wei gossip status` (the inboxes list the machines that have it); a Windows machine and a VM can't have the mount; a machine moved from one transport to the other keeps its inbox volume (with what it put there) until `--delete-data`.

### The owner's answers on G2's proposed decisions (2026-12-28)

"I'd follow the recommendation": all 12 accepted, with one change to 12. The plugin already remembers the digests of the bundles it took; it also
remembers the digests of files it refused, and skips them on later calls, so junk that sorts first no longer holds back the machine's later
bundles. Decision 9's note about the `/etc/hosts` line is outdated: the agent's resolver (phase 1) answers `gossip.<zone>`, and the line is written
only on machines the resolver does not cover.

## As built: G3, gathering and notes (2026-12-29)

What the plan's G3 asked for: the agent's snapshots, `gather` modes, notes sources by name, the composition of `wei/notes`, `private`, and the end-of-turn hook text. Nothing of G4 on (no remotes,
no plugin egress). The exit criterion is the scenario `gossip_notes` (two machines, each with a working tree and a `memory/`): the code is on each machine's refs, one `wei/notes` has both
memories under their prefixes, and no note is in a code branch. Decisions the design did not settle are marked PROPOSED, with the recommendation taken or the most conservative choice.

**What is there.**

- **The spec** (`api/gossip.go`, `api/openapi.yaml`, `api/validate.go`): `MachineSpec.gossip` gained `gather` (`manual`, the default, or `interval`), `interval_seconds` (60 to 86400, default 300), `paths[]`
  (`path`, `name`, `notes`, `private`) and `notes[]` (`path`, `name`, `private`). `GossipSpecErrors` refuses, naming the pointer, a path that is not absolute, not clean, a Windows path, the root,
  or under a folder the machine syncs from the host (`/machines/N/gossip/paths/M/path`), a duplicate name, an unknown note name, `private` that is not one of the tree's notes, `interval` with
  nothing to gather, and `provision`. The machine names `wei` and `upstream` are refused at `/machines/N/name` (`api.GossipPseudoMachines`). The Vagrantfile takes the same in the hash form of
  `i.gossip` (`internal/vagrantfile/loader.rb`, `types.go`, `internal/vagrantcli/mapping.go`).
- **How the agent learns its settings** (PROPOSED, decision 1): a pull, not a file the daemon writes. The agent asks the plugin `GET /v1/gather-config` (a machine's call), the plugin asks the daemon through
  the new callback `gossip.machine-config` (`GET /v1/gossip/machine-config?machine=NAME`, `internal/plugin/calls.go`; only the first-party plugin `gossip`, only machines of its own environment, from `Service.o.Specs`),
  and the daemon answers `api.GossipConfigFor(spec)`: the gather settings and the guest paths of the synced folders (`skip`), never a host path. The permission `callback:gossip.machine-config` is in the manifest
  (so the manifest hash changed; a person accepts it when they turn the plugin on or update it). The machine's name is the daemon's word (`Wei-Machine`), never the request's.
- **The snapshot** (`internal/agent/guest/gossip_gather.go`, `gossip_gather_unix.go`): per source, one private bare repository in the agent's state folder (`/var/lib/wei-agent/gossip` as root,
  `~/.local/state/wei/gossip` otherwise; `src-<hash>.git`), never in the person's folder. For a Git tree it borrows the tree's objects (`objects/info/alternates`). The commit is the tree's HEAD plus every change of the working
  tree, with the parent HEAD (an unborn HEAD gives a root commit): a temporary index (`read-tree HEAD`, `update-index -z --add --remove --stdin` of the changed paths, `write-tree`, `commit-tree`). What changed is read from the
  person's repository read-only (`diff-index`, `ls-files -o --exclude-standard`, with `GIT_OPTIONAL_LOCKS=0` and `core.fsmonitor=false`), so the person's index, stash, branches, status and every file of `.git` are as they were
  (`TestASnapshotOfATreeTouchesNothingOfTheTree` fingerprints the whole tree before and after). The snapshot's Git runs with no hooks, filters, attributes, system or global configuration. A notes source starts from an empty
  index and its parent is its own previous snapshot. The same tree on the same parent is reused (no new commit, nothing new pushed). Skipped, and listed: a file over 5 MiB (`api.GossipMaxFileBytes`), a nested repository,
  anything not a regular file or link, a `.git` entry, a synced folder; a source that changed more than 64 MiB or 20 000 files fails naming the cap. As root over a tree of another user the user-side Git commands run as the
  tree's owner (unix only; unproven, see below).
- **Sources and refs**: a tree gives `refs/wip/code/<tree>/<branch>` (the branch name made safe; `detached`); the notes found by name in a tree (`memory/`, `CLAUDE.md`, `AGENTS.md`) give `refs/wip/notes/<tree>/<note>` and are
  left out of the tree's code snapshot; a notes source of the spec gives `refs/wip/notes/<name>`; a private one is under `refs/wip/private-notes/`. They go to the machine's own place with the push the machine already has
  (HTTPS `git push <base>me.git +<sha>:<ref>` from the snapshot's repository, or, in mount mode, the agent fetches the export into it and drops a bundle).
- **`wei-agent gossip gather`** (`-C DIR`, `-notes PATH=NAME`, `-private NAME`, `-skip PATH`, `-max-file-bytes`, `-max-bytes`, `-dry-run`, `-v`): gathers what the spec says (or what the flags say), pushes, then calls `POST /v1/notes`
  so `wei/notes` is composed before it returns; one line a source; exit 1 when a source failed (the others are sent). `internal/agent/guest/gossip_run.go`: `Server.RunGossip` (started by `serveOn` on Unix guests) asks for the
  settings every minute and, with `gather: interval`, runs the same code every `interval_seconds` (not less than a minute), quietly when there is no plugin or the mode is `manual`, logging a failure once.
- **The composition** (`internal/plugin/gossip/notes.go`): `PlanNotes` (pure: sorted, skips invalid names, a folder inside another's, more than `MaxNoteSources`; a source that is both private and public is private and the
  public ref is stale) and `Composer` (a lock, a debounced loop kicked by a push or an intake, and `POST /v1/notes`). The tree is built in a temporary index with `read-tree --prefix=<machine>/<source>/`, so a source is a folder
  of its own and two machines never conflict; the commit's parent is the previous one, and nothing is committed when the tree is the same. `wei/notes` is `refs/namespaces/wei/refs/heads/notes` (the pseudo-namespace `wei`,
  which the plugin alone writes: a machine's push is confined to `m-<machine>`); machines fetch it as `refs/gossip/wei/refs/heads/notes`; `wei gossip log wei notes` reads it.
- **Private** (PROPOSED, decision 4): decided by the ref prefix, which the agent derives from the spec. Hidden from other machines three ways: `/all.git` gets `uploadpack.hideRefs` of each namespace's
  `refs/wip/private-notes/` (computed for each request, 503 when it can't be listed) and **protocol version 2 is not offered on `/all.git`** (its fetch takes any object id, which would let a machine that knows a private
  commit's id have it; found by the test `TestAPrivateSourceIsKeptAndShownToNoOtherMachine`); the export repository excludes them with negative refspecs per namespace (Git allows one `*` in a refspec, so the
  pattern `refs/namespaces/*/refs/wip/private-notes/*` is not possible) and the update deletes the stale ones (a negative refspec does not prune what was fetched before); `status`, `log` and `diff` for another machine's
  ref answer as if it were not there (the `viewer` argument). A person (viewer empty) and the owner see them.

**PROPOSED decisions.**

1. **Config by pull through a new callback**, not a file the daemon writes into the machine (that would touch the engines: Incus, the fake, the tests). The cost is one more permission in the manifest and
   that the settings are read at each gather and each minute, not pushed.
2. **Refs**: `refs/wip/code/<tree>/<branch>`, `refs/wip/notes/<tree>/<note>`, `refs/wip/private-notes/...`; always a directory for a source in `wei/notes` (so a file note is `<machine>/<tree>/CLAUDE.md/CLAUDE.md`), so
   the layout never depends on what the note is.
3. **`wei/notes` lives in the pseudo-namespace `wei`**; the machine names `wei` and `upstream` are reserved (the second is for G4's remotes).
4. **Private is enforced by the plugin by ref name, the name chosen by the agent** from the spec: it protects against another machine, not against the owner's own agent being told something else (a program in that machine
   can write a source under a public name). A flag set late removes the public ref at the next composition; the objects may stay in the repository up to Git's prune (an hour) and in the export until then.
5. **The hook is `wei-agent gossip gather`, not `sync`**: G2 limits a machine's `sync` to once in ten minutes because it runs `git gc`. `sync` stays maintenance.
6. **`gather: provision` is not built**: refused naming `/machines/N/gossip/gather`. `interval` is built; `manual` is the default (the owner's answers: the end-of-turn hook is the first mode).
7. **A snapshot is on top of HEAD** (the recommendation), so the first push of a tree carries the tree's history; the plugin's push limit (256 MiB) is the bound.
8. **Limits**: 5 MiB a file, 64 MiB and 20 000 files a snapshot, 16 paths and 16 notes sources a machine, 200 notes sources composed; the agent's flags may change the first two for one run.
9. **Windows**: `gather` refuses on a Windows machine, saying why (Gossip has no Windows guests until G7), and a Windows path in the spec is refused at the spec.
10. **The agent's own repositories** are never in the person's folder and are kept (they make the next snapshot cheap); they are not removed when a tree goes. A machine that changes a source's path starts a new repository.
11. **Interval mode runs as the agent's user (root in a box)** and so needs `wei-agent gossip setup` done as root (the trust is per user) or the mount; the scenarios cover `gather` by hand, not the loop on a real box.
12. **The relay's rate** (a burst of ten opens, then two a second) is what a gather meets: three asks a run (settings, setup once, composition) plus the pushes on the stream relay; a loop of gathers is refused by the daemon, not hidden.

**Tests.** Unit: `api/gossip_spec_test.go` (the spec's refusals, `GossipConfigFor`), `internal/plugin/gossip/notes_test.go` (`PlanNotes` table and a fuzz; two machines without conflict, idempotence and parent chaining; no
machine writes `wei/notes`; a private source is absent from `/all.git` by ls-remote and by fetching its id with protocol 0, 1 and 2, from the export and from another machine's status, log and diff; a flag set late; the
gather-config handler), `internal/plugin/gossip_callback_test.go` (the daemon's callback), `internal/agent/guest/gossip_gather_test.go` (snapshot touches nothing, unborn and detached HEAD, odd branch names, big file, nested
repository, link not followed, bounds, synced folder refused and left out, notes found by name and left out of the code, a notes source that is not Git, a file source, `refBranch` and a fuzz, `withCfg`, two machines through the
real plugin code in mount mode ending in one `wei/notes`, the interval loop), `internal/vagrantfile` (hash form and its refusals). Scenarios: `gossip_snapshot` and `gossip_notes` (fake, podman, host).

**Found while building.**

- `GIT_CONFIG_COUNT` replaced, not extended: setting forced `-c` settings from the environment overwrote the fake machine's own `http.curloptResolve` (the name of the plugin's URL); `withCfg` merges.
- `update-index --stdin` reads paths relative to the folder it runs in: running it in the agent's state folder (inside the work tree on the fake machine) found no file. The snapshot's Git runs in the tree.
- The relay's open rate (decision 12): the first version asked for `setup` once for each source's push and a gather of a few sources used up the burst; found by `gossip_snapshot`.
- `read-tree --prefix` wants a work tree to be named even when it writes none (`Env.Work`).

**Unproven.** Not run on a real box: the loop of `interval` mode as root and the trust it needs; the drop to the tree owner's uid (a test needs root: `TestRootRunsGitAsTheOwnerOfTheTree` skips otherwise); a very large
history (the first push of a big repository against the 256 MiB limit); a notes source on a synced folder in the mount transport. A late `private` flip leaving objects for an hour is by design, not tested. The hook
text for AI agents other than Claude Code is only the command. Left for later phases: the web's Gossip section, MCP tools and a `wei gossip gather` host command (G6), remotes and plugin egress (G4), Windows (G7).

## As built: G4, remotes, fetch and the policy (2026-12-29)

What G4 asked for: the remote list and API, the policy engine, the Vagrantfile's proposals with the loosening rule, fetch into the `upstream` namespace, `wei gossip remote|fetch`. Not G5: nothing is pushed. Plugin egress (above) is the way out. Exit: the scenario `gossip_remote_fetch` (fake) and `gossip_remote_secret` (podman/host).

**What is there.**

- **Remotes** (`internal/gossipremote`, `api/gossip_remotes.go`, `internal/rest/provision/gossipremotes.go`, `/environments/{env}/gossip/remotes[...]`): a person only; the list is in `gossip-remotes.json` (0600, no secret) in the state dir; the credential is write-only and lives only in the egress secrets file through the daemon rule `remote:<name>` (label `gossip remote <name>`; header `Authorization`, `Bearer` or `Basic base64(user:token)`, user `git` by default; inspected; methods GET and POST; path prefixes `<path>/info/refs` and `<path>/git-upload-pack`). Change-log lines: kind `plugin`, subject `gossip <remote>`, actions `remote_add|change|remove|credential_set|credential_clear|fetch|confirm|decline|tighten|credential_lost`.
- **Fetch** (`internal/plugin/gossip/fetch.go`): the daemon calls the plugin's `POST /v1/fetch` (callers: the daemon), which starts or joins a job and answers within 20 s; the daemon then polls `GET /v1/fetch?remote=` every 2 s (at most 11 min; the plugin stops a fetch at 10) because the dispatcher's call timeout is 30 s. Git runs with the proxy and CA of the plugin's environment only for that process, `protocol.https.allow=always`, `GIT_ALLOW_PROTOCOL=https`, `http.followRedirects=false`, no credential helper, no prompt. Refspecs `+refs/heads/*:refs/namespaces/upstream/refs/heads/<remote>/*` and tags likewise, `--prune --no-tags`. A cap of 5000 refs. Machines see `refs/gossip/upstream/refs/heads/<remote>/...`; a machine rebases on them.
- **The daemon waits up to 20 s for the plugin container to trust the environment's CA** before a credentialed fetch (`Egress.Inspecting`), else a failed result that says so (found by the scenario: the first fetch right after setting a credential failed with "server certificate verification failed").
- **Scheduled fetch**: the reconcile loop (5 s; 300 ms in the fake) fetches a remote with `fetch.enabled` when its interval is up, by `daemon`; the time is the daemon's clock.
- **Policy** (`internal/gossippolicy`, a pure function; table tests, `FuzzDecide`, `FuzzGlobTerminates`): first match wins, default ask; an unknown action is ask (the fuzzer found one passing through); limits that are over mean the rule does not match; `allow` matches only a fast-forward; a protected branch (default branch, `main`, `master`, `release/*`, tags) asks unless `protected: allow`; a flagged secret and a used-up rate ask; deny stays deny; `*` matches any run including `/`, `?` one non-`/` character. `POST .../remotes/{name}/policy` is a dry run.
- **Proposals** (`config.wei.gossip.remotes` in the Vagrantfile; `gossippolicy.Compare` says same/tighter/looser): a proposal is stored as `Proposed` and is never in force. A person confirms it by its digest (`409 gossip_proposal_changed` if it changed) or declines it (remembered by digest). A looser proposal for an existing remote waits for a person; a tighter one is applied by itself only when the remote came from the Vagrantfile (`remote_tighten`). A credential in a Vagrantfile is refused naming the key.
- **CLI/web/docs**: `wei gossip remote ls|show|add|set|rm|credential|check|proposals|confirm|decline`, `wei gossip fetch`; `docs/gossip.md` "Remotes".
- **E2E**: a test Git server (origin kind `git`: https plus `git http-backend` over a bare repo, wants the token as Bearer or Basic), builtins `origin_git_commit` and `origin_git_delete`, `env_put(... gossip=)`; `gossip_remote_fetch` passes on the fake target (remote add and its refusals, the header added by the host, `iso` rebases on `refs/gossip/upstream/...`, a deleted branch with `--prune`, the policy dry run, a redirect not followed, a credential not following a host change, proposals incl. a hostile loosening and a credential in a Vagrantfile, removal); `gossip_remote_secret` greps the plugin's container (files, volume, process environment, command lines, logs) for the token after a fetch (podman and host).

**PROPOSED (not settled by the design).**

1. Remotes in their own store file and service, not in `plugins.json`.
2. An async fetch call (start and poll) instead of one long call.
3. Glob semantics above; the protected-branch rule; secret and rate behaviour.
4. A tighter proposal is applied by itself only for a remote the Vagrantfile made; every other change asks.
5. The credential header built by the daemon (`git` as the default user; bearer has no user); it does not follow a change of host or port.
6. A secret is printable ASCII, no space, 4096 at most.
7. A rule for a credentialed remote lets only the read paths through; the discovery request of `git-receive-pack` shares `info/refs`, so it can't be told from a fetch's (G5 must add a method or query check in the inspecting proxy).
8. The agent is unchanged: a machine's own `wei-agent gossip fetch` does not prune, so a branch the remote lost stays on a machine until `fetch --prune`.
9. Remotes' change-log kind is `plugin`.

**Proven on the podman target (real Incus, containers) 2026-12-29:** `gossip_remote_fetch`, `gossip_remote_secret` and `gossip_basic`. The runner's image gained `git` (`test/incus/Containerfile`) for the test Git server.

**Not proven.** VMs and Windows; the Ruby host interpreter of the Vagrantfile (no Ruby on this machine; the built-in interpreter was checked); a real Git host's `Authorization` expectations (GitHub, GitLab, Gitea) and its size limits; the CA install race on a real Incus (the daemon waits 20 s, no more).

## As built: G5, pushing out, signing and the audit (2026-12-30)

What G5 asked for: the push path with `resign` and `squash`, the callback `sign.sshsig`, confirm cards, audit lines, the rate. Exit: against the test HTTPS Git server a push by a rule goes without asking, a push that needs a card waits for a person, a denied push is refused and logged, the commits are signed, and the container holds neither key nor token. Not G6: no web section and no MCP tool (a card is answerable by the API and the command line, which is what G6's web UI will call). Scenario `gossip_push` (fake and podman).

**What is there.**

- **A person asks, the daemon decides, the plugin does the work.** `internal/gossipremote/push.go` (the service of the remotes) is the one that decides: `POST /environments/{env}/gossip/pushes {remote, machine, ref, to, force, sign}` fetches the remote (always: a fetch of a moment ago may be behind a commit that landed since, and the plan is the remote's tip against the machine's), has the plugin read the preview (`POST /v1/preview`, daemon only), asks `gossippolicy.Decide` and answers the record: `running` (a rule allowed), `waiting` (a card; 24 h by default) or `denied` (nothing sent). `POST .../pushes/{id}/decision {approve|decline, sign}` answers a card and asks the policy again; `GET .../pushes[/{id}]`. Records are kept in the remotes' store (`pushes`, the last 200 of an environment, no secret); a card survives a daemon restart, a push that was going is `failed` ("the daemon was restarted"). The change log (kind `plugin`, subject `gossip <remote>`) has `push_allow`, `push_ask`, `push_deny`, `push_decide`, `push` (the result: the remote's branch and its commit), `push_refused` (a non-fast-forward without `force`), `push_expire` and `push_sign_refused` (one line a push). Detail names machine/ref, remote:branch, commits, `forced`, the signing way and the key's fingerprint, the flag count, the rule.
- **The plugin** (`internal/plugin/gossip/publish.go`, `rewrite.go`, `scan.go`, `signcall.go`, and `internal/gossipcommit`): `Preview` reads the plan (`rev-list --topo-order --reverse --boundary TIP --not <remote tip | every branch of the remote>`), the diff against what the remote has, and scans blobs of at most 1 MiB (32 MiB in all) and commit messages for a private key, a token and secret-like file names; it never returns the text. `Start`/`State` run the push: the commit objects are made **in Go** (no `gpg.ssh.program` helper, no key file): `Resign` keeps tree, author, message, other headers and order and sets the person as committer and the signature; `Squash` makes one commit (tree of the tip, parent the remote's tip) whose message is `Squash N commits from machine/ref` and one line `- subject (author)` for each of the first 100; each is stored with `git hash-object -t commit -w` and its id checked against the one computed. The new tip is held at `refs/wei/push/<id>`, pushed with `git push --atomic -- <url> <sha>:<ref>` (`--force-with-lease=<ref>:<lease>` for a forced one) through the proxy, then the tracking ref `refs/namespaces/upstream/refs/heads/<remote>/<branch>` is set.
- **A second push goes on from the first** (found while building the scenario, not in the design): a re-signed branch has other ids than the machine's, so the remote's tip was never an ancestor of the machine's and every push after the first would have been a forced one. The plugin keeps, for each remote branch it pushed to, `refs/wei/pushed/<remote>/<branch>` (the machine's tip that was sent) and `refs/wei/pushed-as/<remote>/<branch>` (what the remote got); while the remote's branch is still at the second, the plan is "the machine's tip against the first" and the first new commit's parent is the second. A remote that moved on is a non-fast-forward as it should be.
- **Signing** (`internal/plugin/calls.go` `POST /v1/sign/sshsig`, permission `callback:sign.sshsig`, first-party Gossip only; `internal/sshagent/signgit.go`): the callback takes `{push, namespace, data}`, refuses a namespace that is not `git` (403) before the daemon looks further, then `gossipremote.SignCommit` checks a **grant** that exists only while that push goes (in memory): the push's id, the trees the card showed (`gossipcommit.CheckForSigning`: a commit that is not already signed, a tree in the set, the committer exactly the person), at most as many signatures as the push has commits (1 for a squash). The agent signs (`agent.NewClient(...).Signers()` + `sshsig.Sign(..., "git", sha512)`); the private key is never in the daemon's memory, let alone the plugin's. Ed25519 only.
- **Egress for a push**: new `Rule.Queries` (exact query strings; a request with a query must carry one of them; shared with `internal/egress`, tests in `queries_test.go`). A credentialed remote's rule is `GET,POST`, paths `info/refs` and `git-upload-pack`, `queries: [service=git-upload-pack]`; while a push goes (a window of 11 minutes at most, closed when the push ends and by the 5 s loop if the goroutine died) it also has `<path>/git-receive-pack` and `service=git-receive-pack`. This closes G4's open point 7.
- **Committer**: a remote's `committer {name, email}` (set by a person: `wei gossip remote set --committer 'Name <email>'`; a Vagrantfile's proposal that has one is refused naming `/committer`; it is not part of the proposal's digest). A push that signs with no committer is `409 gossip_no_identity`.
- **API/CLI/docs**: `api/gossip_push.go`, OpenAPI `listGossipPushes|requestGossipPush|getGossipPush|decideGossipPush`, codes `gossip_not_fast_forward`, `gossip_nothing_to_push`, `gossip_push_not_waiting`, `gossip_no_key`, `gossip_no_credential`, `gossip_no_identity`, `gossip_push_denied`; `client/gossip_remotes.go`; `wei gossip push|pushes|approve|decline`; `docs/gossip.md` "Pushing out".
- **E2E**: the test Git server takes pushes (`http.receivepack`); builtins `origin_git_refs` and `origin_git_log` (per commit: author, committer, signed, and `signature` valid/invalid by OpenSSH's `ssh-keygen -Y check-novalidate -n git`, `signer` its fingerprint); scenarios `gossip_push` (fake and podman; the machine is `iso`, which has a relay on the fake target) and `gossip_push_secret` (podman and host: the container scan): the allowed push (authors, order and trees kept, committer the person, signed by the test agent's key), a second push that goes on, a card that waits (nothing at the origin) and is approved, a denied push (nothing at the origin, a `push_deny` line), a rule that names no key while the agent has two, a squash, a force push asked for and declined, a flagged private key, the rate, the audit lines, the token on every request of a push, and, in `gossip_push_secret`, the plugin's container scanned for the token and the agent's key (files, process environments and command lines, logs, Git configuration, no network card).

**PROPOSED (not settled by the design).**

1. The decision stays in the daemon's service, not in the plugin; the plugin's `preview` and `push` endpoints are the daemon's alone.
2. Commits are built in Go and signed through the callback, one signature for each commit; no `gpg.ssh.program`.
3. The egress rule is widened only while the push goes (`Rule.Queries`; the window is the daemon's, 11 minutes).
4. A person is the only one who asks for a push (no machine-initiated push, no push by itself after a fetch); `force` is never allowed by a rule; a squash is refused with `force`; a card's `sign` override only where the rule says `override: allowed`.
5. The committer is a remote's field set by a person, not part of a proposal. No committer, no push that signs.
6. The key: the rule's `key`, or the only Ed25519 key of the daemon's agent; two keys and none named is `gossip_no_key`.
7. A push needs a credential on the remote (the push goes on an inspected connection); a remote with none is `gossip_no_credential`.
8. The push is judged against a fetch made at the request (no shortcut for a fresh one; the scenario found that a 5 s shortcut judged against a stale tip), and the plugin recomputes the plan and refuses if the tip moved since the card; a forced push has a lease on the tip the card showed.
9. The rate counts the pushes the deciding rule let go without a card in the last hour, including those that failed; the count is by the rule's content, not its place in the list.
10. A card lasts 24 hours; the last 200 pushes of an environment are kept.
11. The secret scan: blobs up to 1 MiB, 32 MiB in all, commit messages; kinds `private-key`, `token`, `secret-file`.
12. Machines' labels are not given to the policy (the spec has none): a rule's `label` matches nothing.

**Not proven.** A real Git host (GitHub, GitLab, Gitea): its receive-pack size limits, its protected-branch answers and how it shows a commit signed with an SSH key it does not know; SSH-signature "Verified" badges; VMs and Windows; a Git older than the one on this machine (2.43) for `--force-with-lease=<ref>:<id>` and `--atomic` over HTTPS.

**Found on the way.** `Service.reconcileSoon` (the look at the machines that a change of a person asks for) ended its context when it returned, which ended every relay it had attached: all `gossip_*` scenarios of the fake target failed with "the Gossip plugin is not on for this machine's environment". Fixed in `internal/plugin/service.go` (the context ends with the service) with `TestARelayStartedByAChangeOutlivesTheLookThatStartedIt`. See JOURNAL.


### G5's proposed decisions, taken (2026-12-30)

The proposed decisions in "As built: G5" are taken as proposed, by default: the committer is a remote field a person sets; only Ed25519 keys sign; cards last 24 h, the push window is 11 min, the last 200 pushes are kept; only a person asks for a push, a rule never allows `force`; a push needs a credential on the remote and a rule's `label` matches nothing; the rate counts the pushes let go in the last hour; a push is judged against a fetch made at the request; `Queries` stays out of the API's view of a rule. Unproven: a real Git host, VMs, Windows, Git older than 2.43.


## As built: G6, the web section, the MCP tools and the docs (2026-12-30)

What G6 asked for: the Gossip section of the environment page, the remote and rule editor, the push card in the tray, the pushes' history, the MCP tools `gossip_sync`, `gossip_status`, `gossip_log`, `gossip_diff`, `gossip_branches` (never a push or an approval), `docs/gossip.md`, screenshots, and the check that no plugin tool is grantable without a row. No API change was needed: every route the section calls (remotes, credential, fetch, policy, proposals, pushes, decision, and the plugin's `status`, `log`, `diff` through the plugin call route) is in the OpenAPI from G4 and G5, so `schema.d.ts` did not change.

**What is there.**

- **A plugin's MCP tools are a second provider.** The manifest's endpoint has `mcp: {name, description, input}` (`internal/plugin/manifest/mcp.go`: the name `word_word`, a description, and a closed input schema (an object, `additionalProperties: false`, at most 12 properties, a bounded string, an integer with both bounds, a boolean, an enum); `Endpoint.BuildRequest` turns the arguments into the endpoint's request (a GET's query, a POST's body) and refuses an unknown key, a wrong type, a value out of its bounds, a control character). The endpoint must list the caller `mcp`, be `http`, and its tool name is unique in the manifest. **A third party's manifest with `mcp` is refused naming `/endpoints/N/mcp`**: what a tool returns goes into an AI agent's context, and a person has not read the plugin's author's words as the platform's. `plugin.Service.MCPTools()` lists the first-party ones, `CallTool` is `Call` as `Caller{Kind: mcp, Machine}`; the daemon sets `Wei-Caller: mcp` and `Wei-Machine` and the plugin's permission `serves-agents:<endpoint>` must be accepted (the manifest's hash covers it, so a person who accepted Gossip before G6 accepts again).
- **The introspection side.** `internal/introspect/provider_plugin.go` (`PluginProvider`): it lists a plugin tool only when the default-deny table has a row for it (`catalog.PluginTools()`, rows with `Plugin: "gossip"`), and a call is checked by the gateway (grant, scope) before it is made as the machine's agent. The answer is clipped at 128 KiB; a refusal of the plugin (`not enabled`, a rate limit) is the tool's error text. The groups: `gossip` (the four reads, up to the whole environment) and `gossip-sync` (`gossip_sync`, acting, the machine itself only). `TestEveryPluginToolHasARowAndEveryRowATool` fails for a declared tool with no row and for a row that no manifest declares. New never-grantable names: `gossip_remote*`, `gossip_fetch*`, `gossip_credential*`, `gossip_approve*`, `gossip_decline*`, `gossip_decide*`, `gossip_sign*` (besides `gossip_push*` and `gossip_upstream*`).
- **The plugin's side of the tools** (`internal/plugin/gossip/gossip.go`): a new endpoint `branches` (`GET /v1/branches`, a person and an agent: a flat list newest first, `machine` and `limit`, the tip's commit cut to 12 characters, `truncated`); `status` takes a `machine` and, for an agent, answers counts and the certificate's state and no ref names or certificate details; `log` is at most 50 commits for an agent; `diff` for an agent compares only two refs of one machine (it has no base machine, and with a `base_ref` the base is the machine's own); `sync` as a tool is `POST /v1/notes` (compose `wei/notes` now and bring the export up to date).
- **A hole found on the way: an agent saw other machines' private notes.** The plugin keeps a notes source a machine marked private out of every other machine's view by the `viewer` of the call (the `Wei-Machine` of a machine's call); `viewerOf` knew `machine` and not `mcp`, so an agent's call had no viewer and saw everything. `viewerOf` treats `mcp` as `machine` now, and `TestAnAgentsToolsSeeWhatItsMachineSeesAndNothingMore` and the scenario `gossip_mcp` fail without it. The scenario also found that a diff with no `base_ref` (the tool's plain case) was refused for an agent (the base machine was set with no ref); fixed, with a case in the unit test.
- **Web.** A **Gossip tab** of the environment page, shown while the plugin is on in that environment (the plugins overview says; the address of the tab without the plugin leads to the first tab): `web/src/components/EnvGossip.tsx` (the repository's certificate, size and mount; a table of every machine's branches with *History* (the commits, and the latest commit's change on demand) and *Push...*), `GossipRemotes.tsx` (the remotes with *Fetch*, *Edit...*, *Credential...*, *Remove*, the proposals of the Vagrantfile as cards that are applied only with the digest that was shown, the remote and **push-rule editor** (one disclosure for each rule, order matters, moved up and down; checks of numbers and of "an allow says how it signs" before the daemon is asked, then the daemon's field errors at `/push/N/...`), *Try a push against the saved rules* (the policy's dry run)), `GossipPushes.tsx` (the push dialog, the pushes' history and the **card of the tray**), `web/src/api/gossip.ts`, `web/src/lib/gossip.ts` (the words, the rule draft), the keys under `["gossip", env, ...]`. The card is in the requests tray beside the others: the machine, the ref and the remote and branch, the size (commits, files, bytes, fast-forward or not), badges for a force push and a protected branch, the first commits, **the flags with the file and the kind and never the text**, how the commits are signed and as whom (and the list that chooses another way, only where the rule's `override` is `allowed`), the countdown, *Approve* and *Decline*. It opens the tray when a card arrives that this window had not seen (what the first answer held does not count), says one line to a screen reader, and counts in the shield; an answer given elsewhere (`gossip_push_not_waiting`) leaves the card a moment with a sentence and goes. A credential is typed in a password field, sent once, and emptied; no response and no list carries it.
- **Mock, tests.** `web/mock/gossip.mjs` (the routes as the daemon answers them, with the controls `seed`, `push`, `scenario`, `calls`), the introspection mock's groups and never rows; vitest `tests/gossip.test.ts` and `tests/gossip-card.test.tsx`; Playwright `e2e/gossip.spec.ts` (the tab only while on; branches, history, diff; adding a remote with the field errors, the credential never on the page; fetching and a failure; editing rules in order and the dry run; a proposal; asking for a push from a branch, the card in the tray, approving, declining, a rule that refuses, a push that fails, a 360 px window); the scenario `gossip_mcp` (fake, podman, host); screenshots `environment-gossip.png` and `gossip-push-card.png`.

**PROPOSED (not settled by the design).**

1. Plugin MCP tools are a second provider and a second table, not rows in the host table; first-party plugins only (a third party's `mcp` is refused at the manifest).
2. `gossip_sync` is the plugin's `notes` (compose `wei/notes` and update the export now), not the maintenance `sync` (a `git gc`, rate limited, and nothing an agent should start); it does not gather the machine's folders (the end-of-turn hook does). It is the group `gossip-sync`, which acts, so only for the machine itself.
3. The reads are the group `gossip`, up to the whole environment; what comes back is other machines' words and the tools' descriptions say so. An agent's `gossip_status` has counts only; `gossip_diff` compares two refs of one machine; `gossip_log` is at most 50.
4. An agent is a viewer like the machine itself for private notes (its own, not the others'). The daemon sets `Wei-Machine` for an `mcp` caller.
5. More names are never grantable: `gossip_remote`, `gossip_fetch`, `gossip_credential`, `gossip_approve`, `gossip_decline`, `gossip_decide`, `gossip_sign`.
6. The Gossip tab is shown only while the plugin is on in the environment (the Plugins tab is where it is turned on).
7. The tray learns of a card by asking `GET .../gossip/pushes` of each environment that has Gossip on (every 30 seconds and at each `changes` event), not by an event of its own: an overview event `gossip` (as `egress` and `ssh_agent` have) is the better design and a follow-up; a card that arrives is seen within the poll or at the next change-log line (a push request always writes one).
8. The push dialog starts the branch on the remote as `wei/<machine>/<branch>`, and offers `force` and no way to sign: *how to sign* is chosen at the card, where the rule allows it. A push of a notes ref is not offered from the table (the notes are composed by Gossip).
9. The editor shows every field of a rule as the API has it. A rule's `label` matches nothing yet (G5's open point) and the field's hint says so.

**Not proven.** A real Gossip box with a real agent over MCP on podman or a VM (the scenario `gossip_mcp` passes on the fake target only: the plugin there is the host's Git; podman and host runs were not made for G6); Claude Code or another client listing the tools (the descriptions' length and schema in a real client); the web section against a real daemon rather than the mock; a screen reader's reading of the card and the rule editor; a push to a real Git host from the dialog (G5's open point).

### G6's proposed decisions, taken (2026-12-30)

The ten proposed decisions in "As built: G6" are taken as proposed, by default. Open: `gossip_mcp` on podman and host, the web UI against a real daemon, a real MCP client.

## As built: the endpoints in the product (2027-01-01)

An owner's report said that the guide does not say which endpoint a person reaches the service with. The answer is that a person has none: the `git` endpoint's only caller is
`machine`, the plugin has no network card, and the repository is never mounted on the host (decision above). `docs/gossip.md` "Endpoints" now says who reaches it, from where and by
which address, and the product shows the machines' URLs.

- **`GossipStatus` gains `me_url`, `all_url` and `port`** (`api.GossipRepoURL`). The plugin makes them from its zone name and the port. It does not hold the `port` setting (a
  built-in plugin with untyped settings gets no `WEI_SETTING_*`, and a change of the port does not restart it), so the daemon says the port in force in a header on every call,
  **`Wei-Relay-Port`**, from the person's setting or the manifest's (`Service.relayPortOf`, for the endpoint that has a `PortSetting`; `Caller.RelayPort`). A machine's own `Wei-*` headers
  are still stripped. Absent or not a port a machine can have: 8418.
- `wei gossip` prints the two URLs first (machine-readable: a `gossip-url` record), the web Gossip card shows them with copy buttons, and `wei-agent gossip setup` prints `fetch from` and
  `push to` lines and where the remote `gossip` has them.
- The brief status that an AI agent's tool gets is unchanged: a machine knows its own remote.
