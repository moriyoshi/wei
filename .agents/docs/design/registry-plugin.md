# Registry: an environment's own OCI registry, as a plugin (plan, 2026-12-23)

Status: **a plan, nothing built; the owner's decisions are in.** It builds on the plugin mechanism of [gossip.md](gossip.md)
("Gossip is a plugin"), which comes first, on egress ([egress.md](egress.md)) and on the guest agent's MCP endpoint
([introspection.md](introspection.md)).

> **Plugins are defined in [plugins.md](plugins.md) (2026-12-25).** Decision 6 (order) now means "after Gossip" only: the mechanism is built first, with `certs`. The loopback listener on `127.0.0.1:5000` is a `stream` endpoint of the plugin mechanism. Decisions 4 and 5 stand and are the model of the key rule there (a person's authority stays in the daemon).

Asked for: another plugin that hosts a container registry compliant with the OCI Distribution Specification.

## Decisions (the owner's, 2026-12-23)

| # | Decision | What follows |
|---|---|---|
| 1 | The registry is **zot**. | Apache-2.0, OCI-native, on-demand sync from several upstreams, referrers API, GC and retention, one static binary. |
| 2 | **Plain HTTP** on the guest's loopback, no TLS. | No CA in the guest for the registry; the agent configures the tools that need a setting for a plain-HTTP registry. |
| 3 | The registry is **shared by the machines of the environment**. | Every machine pulls and pushes every repository of the environment; only the cache's namespaces are the plugin's own. |
| 4 | **The daemon signs on behalf of the guest**, framed like the ssh-agent proxy (or gpg-agent): the keys stay in the daemon, a guest asks for a signature through its agent, the daemon's policy decides. The wire is **our own protocol between host and guest** for Cosign and Notation signatures, not the SSH agent protocol. | A signing service in the daemon, the `sign/1` protocol over the mux, and small plugins for Cosign and Notation in the guest that speak it. |
| 5 | **Upstream credentials are held by the daemon.** | Never in the plugin or a guest; added on the way out (egress host-added headers). |
| 6 | **Gossip first**: the plugin mechanism is built with Gossip, then the registry on it. | The registry's phase 1 starts after Gossip's phase 1. |
| 7 | **One cache per environment**; registries are isolated per environment. | No state shared between environments; each environment downloads its own upstream layers. |
| 8 | **Ownership of a repository is a contract, not enforced.** | A repository may name an owner machine; tools and people are told, nothing is refused. |
| 9 | **The port** (`5000` by default) is documented, with how to change it; no other default for now. | `docs/registry.md` says so, and what to do when something in the machine already uses `5000`. |

## Why

- **Isolated machines** can't pull from Docker Hub or GHCR without egress rules for every registry and its CDN, and each machine
  pulls the same layers again.
- **Machines of one environment** build images that the others run (a service and its tests, a builder and a deployer), and need
  a place to push them that isn't the internet.
- **Pushing upstream and signing** need credentials and keys that an untrusted guest (or an AI agent in it) shouldn't hold, and a
  person who sees what goes out.
- **Speed**: a local pull-through cache makes `docker pull` and image builds in the loop fast and repeatable (pinned by digest).

## What it looks like

```
machine web: docker push localhost:5000/api:dev              machine test: podman pull localhost:5000/api:dev
     │ (the guest agent listens on 127.0.0.1:5000 in each machine and carries each connection over its mux; plain HTTP)
     ▼
daemon: relays the stream to the plugin, tagged with the machine it came from
     ▼
the registry plugin container (isolation: alone; a volume with the blobs)
  front: our small proxy (who-may-do-what by the daemon's caller identity, sizes, rates, the audit)
  behind it, on a Unix socket: zot (pull, push, referrers, catalog, delete; GC and retention)
  pull-through cache for the environment's upstreams (docker.io, ghcr.io, ...), through its own egress rules
     │ a person: "push api@sha256:... to ghcr.io/org/api:1.4" (web UI, `wei registry push`)
     ▼ egress: allow the upstreams' names only; credentials added by the daemon on the way out
ghcr.io

machine web: cosign sign localhost:5000/api@sha256:...  ─► sigstore-kms-wei (the agent) ─► mux ─► daemon: signing policy
                                                            (keys, repositories, confirm each) ─► a signature, never the key
```

## The parts

1. **The plugin.** A container per environment that turns the registry on, made from an image we pin (zot and our front proxy),
   with a manifest (endpoints, callers, volume, egress defaults) like Gossip's. A custom volume holds the blobs, so an image update
   rebuilds the container and keeps the content. A disk quota on the volume; GC and retention on a schedule and on request.
2. **zot inside**, listening only on a Unix socket in the container. Our front proxy (Go, in the image) is the only way in: it checks
   the caller, repository names, sizes and rates before zot sees a request, and writes the audit.
3. **How machines reach it.** The guest agent listens on `127.0.0.1:5000` (the default, configurable per environment:
   `config.wei.registry.port`, or the web UI) in each machine and carries each connection over its mux to the daemon, which opens a stream to the plugin. No network between
   machines is needed, so it works for every isolation level.
   - **Plain HTTP, and each tool's setting for it.** Docker treats `127.0.0.0/8` as an insecure registry by default, so
     `localhost:5000` works with no setting. Podman, Buildah and Skopeo need `insecure = true` for `localhost:5000` in a
     `registries.conf.d` drop-in; containerd and BuildKit need a `hosts.toml` (or `buildkitd.toml`) entry with `http://`. The
     agent writes those drop-ins (its own files only, removed when the registry is turned off) and says which tools it set up.
   - **The name** is `localhost:5000`, not a made-up host name: a name that resolves to loopback isn't treated as insecure by every
     tool, while `localhost` is. (To check per tool in phase 1, with Docker's handling of names that resolve to loopback.)
   - **As a mirror**: the agent can also make `localhost:5000` a mirror of the cached upstreams (Docker's `registry-mirrors` for
     Docker Hub; Podman's `[[registry.mirror]]`; containerd's `hosts.toml`), so `docker pull nginx` goes through the cache without
     changing a name.
   - The listener is on the guest's loopback only, so other programs in the machine can use it, and nothing outside the machine can.
   - **When the port is taken** in a machine (development servers often use `5000`), the agent doesn't take it over: it reports
     the registry as unavailable in that machine, naming the port, and `docs/registry.md` says to choose another port for the
     environment. Documented, not worked around, for now.
4. **Who may do what** (the registry is shared). The daemon says who calls (`Wei-Machine`, `Wei-Caller`, set by the daemon,
   stripped from requests); the front proxy decides:
   - every machine of the environment may **pull** every repository, and the cache;
   - every machine may **push** to any repository except the cache's namespaces (`docker.io/*`, `ghcr.io/*`, ...), which only the
     plugin's sync writes, so a machine can't plant an image that others pull by an upstream's name;
   - every push is recorded with the machine that made it (a manifest's history: which machine pushed which digest to which tag
     when), shown in the UI and the CLI, since a shared registry means a machine can move another machine's tag;
   - deletes of manifests and tags: allowed to every machine, recorded the same way; GC frees the blobs;
   - **ownership as a contract**: a repository may name an owner machine (set by a person, proposed by a Vagrantfile, or taken by
     the first machine that pushed to it). It is never enforced: a push or a delete by another machine goes through, and is
     marked in the push history ("pushed by test, owner web"), shown in the UI and the CLI, and reported to the pushing tool
     as a warning header (`Warning: 199 wei "repository api is owned by web"`), which Docker and Podman print. The contract is for
     people and AI agents to follow; the record is what makes it checkable;
   - limits per machine: blob size, upload rate and count, and a share of the volume's quota.
5. **The pull-through cache**, one per environment. For the upstreams the environment names (Docker Hub, GHCR, Quay, a private
   registry), zot fetches on demand through the plugin's egress rules (the upstream's API name and its blob CDN, approved once by a
   person like any egress request, or from a preset). Content is by digest, so a cached blob can't be swapped; a tag's answer is the
   upstream's at the time of the pull, kept for a configurable time.
6. **Pushing upstream.** Only a person starts it (web session or Unix socket; never a guest, an MCP token or the guest's MCP
   endpoint). The person picks a manifest by digest (with its platforms) and the target (`ghcr.io/org/api:1.4`); the plugin copies
   it with its referrers (signatures, SBOMs, attestations). The preview shows the manifest, its layers and sizes, its labels
   (including `org.opencontainers.image.source` and the Gossip ref it was built from, when known), which machine pushed it, its
   signatures and who made them, and what already exists at the target.
7. **Upstream credentials in the daemon.** Kept in the daemon's secrets (0600, write-only in the API, as egress's host-added
   headers are), per environment and upstream. The plugin's egress rule for the upstream adds them on the way out (egress R7, with
   inspection); for Docker Hub's and GHCR's token flow, the `Basic` header goes only to the token endpoint and the plugin carries
   the short-lived `Bearer` token it gets back. Pulls of private upstreams for the cache use the same credentials, read-only ones
   where the upstream has them.
8. **Signing by the daemon on behalf of the guest.** A signing service in the daemon, framed like the ssh-agent proxy
   ([ssh-agent.md](ssh-agent.md)) or gpg-agent: the private keys stay in the daemon, the guest gets signatures only. The
   protocol is ours, not the SSH agent protocol (which carries only SSH signatures):
   - **`sign/1`**, a mux stream per request, JSON framed and size-capped: `keys` (the keys this machine may use, by name, with
     their public keys and algorithms), `sign` (`{key, format: cosign|notation-jws|notation-cose, payload}` → `{signature}` or a
     refusal naming the field), and `status` (a request waiting for a person). The daemon parses the payload by its format, finds
     the manifest digest it signs, and applies the policy to that digest, so a guest can't get a signature over anything that
     isn't an image of its environment's registry. Other formats (in-toto attestations for Cosign, SBOM referrers) are later
     formats of the same request, each with its own parser.
   - It could also be exposed in the guest as an agent-style socket (as gpg-agent offers) for tools other than the two plugins;
     not planned until a tool needs it.
   - **In the guest**, two small plugins that are the agent's binary under other names: `sigstore-kms-wei` (Cosign's KMS plugin
     interface, `cosign sign --key wei://<key>`) and `notation-wei` (Notation's plugin interface). Each forwards "sign this
     payload for this key" over the mux (a new capability, `sign/1`). The guest computes the payload (Cosign's simple-signing JSON,
     Notation's JWS or COSE payload) as the tools do; the daemon parses it and checks that it names a manifest digest in this
     environment's registry.
   - **The policy** (per environment, set by a person; a Vagrantfile may propose): which keys a machine may use; which
     repositories (globs) it may sign for; `confirm: each | never` (each shows a card: "web wants to sign localhost:5000/api@sha256:…
     with key release"); and that the digest must exist in the registry and have been pushed by a machine of the environment.
     A repository's owner (below) is shown on the card, not checked.
     Default: no key available until a person adds one; `confirm: each`.
   - **Keys**: made by the daemon per environment (ECDSA P-256, the default of both tools) or imported by a person; the public
     key is downloadable (`wei registry keys export`) for verification elsewhere. Keyless (Fulcio) signing is out of scope.
   - **Audit**: every signature (machine, key, digest, repository, the person who confirmed it).
9. **The host and Incus.** A person can reach the registry from the host (`wei registry port-forward` on the host's loopback, or the
   CLI's own commands); later, Incus can launch machines from images in it.

## API, CLI, Vagrantfile, MCP, web

- **API** (tag `registry`, OpenAPI first): `GET /environments/{env}/registry` (on/off, the plugin's state, usage, upstreams),
  `PUT .../registry` (turn on, upstreams, port, quota), `GET .../registry/repositories`, `.../repositories/{repo}/tags`,
  `.../manifests/{digest}` (with its push history and signatures), `POST .../registry/push` (person-only; an operation),
  `POST .../registry/gc`; credentials: `PUT|DELETE .../registry/upstreams/{name}/credentials` (write-only); signing: keys
  (`GET|POST .../registry/keys`, import, export the public key, delete), the signing policy, pending signature requests and their
  decisions (person-only), as the ssh-agent proxy's; a `registry` state event.
- **CLI**: `wei registry status|ls|tags|inspect|push|gc|upstream|credentials|keys|sign-policy|pending|allow|deny|port-forward`;
  secrets only from a file or standard input, never as an argument.
- **Vagrantfile**: `config.wei.registry.enabled`, `.port`, `.mirrors` (upstreams to cache: proposals that a person confirms once,
  since they set the plugin's egress), `.signing` (requested policy: a proposal). No credentials, no keys: refused naming the field.
- **MCP** (the guest agent's endpoint, as plugin tools): `registry_repositories`, `registry_tags`, `registry_inspect`; never push
  upstream, never change policy, keys or credentials.
- **Web UI**: a **Registry** section on the environment page (repositories, tags, who pushed what, sizes, usage against the quota,
  the cache and its upstreams, keys and the signing policy, credentials as write-only fields), a push dialog, GC; signature
  requests as cards in the tray.

## Security

- **What guests push is untrusted** and parsed by zot inside the plugin container, not on the host. The front proxy checks names,
  sizes and rates first.
- **Shared, but attributed**: any machine can move a tag; every push and delete names the machine, and pushing upstream is by digest
  after a preview that says which machine pushed it.
- **No cache poisoning by name**: the cache namespaces are written only by the plugin's sync; blobs are by digest.
- **Plain HTTP on loopback**: the connection never leaves the machine as HTTP (the mux carries it); within the machine any program
  can use the registry, as any program could reach a registry on the network. The tool drop-ins mark only `localhost:<port>` as
  insecure, nothing else.
- **No credential or key in a guest or the plugin**: credentials are added by the daemon on the plugin's egress; keys sign in the
  daemon, by policy, with a person's confirmation by default. A guest can ask for a signature only over a digest that is in its
  environment's registry, with a key the policy gives it, for a repository the policy names.
- **Pushing out is a person's act**, previewed by digest, audited (who, digest, target, the credential's name, never its value).

## Phasing (after Gossip's phase 1, which builds the plugin mechanism)

1. **The plugin and pull/push inside the environment**: the image (front proxy + zot), the volume and quota, the guest agent's
   loopback listener, the tool drop-ins for Docker, Podman and containerd (and the check of how each treats `localhost`), the
   shared access rules with push history, `wei registry status|ls|tags|inspect`, read API. e2e: two machines (one isolated) push
   and pull with Podman and Docker; a hostile guest pushes into the cache's namespaces and over its share; on fake and podman.
2. **The pull-through cache**: upstreams, mirrors in the guests' configuration, the plugin's egress rules (presets for Docker Hub,
   GHCR, Quay), on-demand sync, GC and retention.
3. **Signing by the daemon**: `sign/1`, `sigstore-kms-wei` and `notation-wei`, keys, the signing policy, confirm cards (with the
   ssh-agent proxy's web part), the audit; e2e with Cosign and Notation in a machine and verification with the exported key.
4. **Pushing upstream** with credentials held by the daemon, the preview, the audit; a local test registry with test credentials
   in e2e.
5. **The web UI, MCP tools**, docs screenshots.
6. **Later**: Incus launching machines from the registry, Windows guests (Docker Desktop's settings).

## Open questions for the owner

None open. Decided 2026-12-23: signing over our own protocol (`sign/1`) with keys in the daemon; repository ownership as an
unenforced contract; the port documented, `5000` by default.
