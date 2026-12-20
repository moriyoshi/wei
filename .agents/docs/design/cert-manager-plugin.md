# Certificates: an environment's own certificate manager, as a plugin, working with egress inspection (plan, 2026-12-23)

Status: **a plan, being built; the owner's first decisions are in** (below; the rest are open questions at the end). It builds on the plugin
mechanism of [gossip.md](gossip.md) ("Gossip is a plugin"), on egress HTTPS inspection ([egress.md](egress.md), "Phase 6 as
built"), on the daemon-held keys of [registry-plugin.md](registry-plugin.md) (decisions 4 and 5) and on the guest agent's MCP
endpoint ([introspection.md](introspection.md)).

> **Plugins are defined in [plugins.md](plugins.md) (2026-12-25).** Key custody: the owner's decision 3 stands and **supersedes "The trust: one root in the daemon"** (the hierarchy lives in the plugin's volume, the `x509-sign` callback goes); the zone name and the build order are settled there; inspection fails closed when the plugin is down. Phase 1 below is plugins.md's phase 1.

Asked for: a cert-manager plugin that works in liaison with the egress proxy's man in the middle.

## Decisions (the owner's, 2026-12-23)

| # | Decision | What follows |
|---|---|---|
| 1 | **Inspection requires the certificate plugin.** An inspect rule works only in an environment whose `certs` plugin is on. | The daemon no longer has a CA of its own: `egress-ca.json` goes; an inspect rule in an environment without the plugin is refused, naming the field, and the web UI and CLI say how to turn the plugin on. |
| 2 | **The plugin is built first**, before Gossip: the plugin mechanism of [gossip.md](gossip.md) is built with `certs` as its first user, and Gossip reuses it. | Gossip's phase 1 no longer builds the mechanism; it builds on it. |
| 3 | **The plugin holds the keys.** We ship the plugin (it is ours, not the project's), and each environment has its own CA, so what a compromised plugin can reach is one environment's machines. | The plugin mints inspection leaves; the proxy asks it for one per new name and caches it. Supersedes "the keys stay in the daemon" below: read the hierarchy as living in the plugin's volume. |

## Why

Today an environment has exactly one certificate authority: the egress inspection CA (`egress-ca.json`, ECDSA P-256, path
length 0, a year, leaves of 24 hours minted by the daemon for any name an inspect rule covers). That leaves gaps:

- **Machines can't get certificates for themselves.** A machine that serves HTTPS to its peers or to the host (an API under
  test, a webhook receiver, a Kubernetes cluster inside a VM, a dev server that needs a secure context) makes a self-signed
  certificate, and every client turns verification off. That is the habit we least want in a development loop.
- **Tools inside machines expect ACME.** Caddy, Traefik, certbot, `lego`, and Kubernetes cert-manager in a cluster running in a
  machine all know how to get a certificate from an ACME server. An isolated machine can't reach Let's Encrypt, and Let's Encrypt
  can't validate names that only exist inside the environment anyway.
- **Inspection breaks things the proxy could fix.** A program with its own list of trusted authorities (Node, Python's
  `certifi`, Java's `cacerts`, Firefox's NSS) refuses the inspection CA even though the system store has it. An upstream that
  asks for a client certificate can't be inspected at all, because the machine's TLS session ends at the host. An upstream with a
  private CA (a company's internal registry) fails verification on the host, which only trusts the host's roots.
- **Nobody can see what the man in the middle minted.** Leaves are cached in memory per name; there is no record of which names
  the daemon has impersonated for which machine, and when.

A certificate manager per environment closes these gaps, and it has to work hand in hand with inspection: both issue under the
same trust that the machines carry, and each must be unable to issue what belongs to the other.

## What it looks like

```sh
wei plugin enable certs                 # the environment gets the certificate manager
wei certs issue web --name api.web      # a certificate for the machine web, as a person
wei certs list                          # every certificate issued, internal and inspection, with who asked
wei certs trust add corp-root.pem       # the host trusts this CA for this environment's inspected upstreams
```

Inside a machine:

```sh
# ACME, the standard way: any ACME client, pointed at the environment's directory
certbot certonly --server https://localhost:8555/acme/directory -d api.web.wei.internal
# or the agent, for programs that just want files
wei-agent cert get api.web.wei.internal   # writes /run/wei-agent/certs/api.web.wei.internal/{cert,key,chain}.pem, renews them
```

In a Vagrantfile:

```ruby
config.vm.provider :wei do |w|
  w.certificates = ["api"]                       # names this machine may hold, under <machine>.<env>.<zone>
  w.client_certificate "registry.corp.example", from: :person   # a client certificate the host presents upstream (set by a person)
end
```

## The trust: one root in the daemon, two constrained issuers

The present single CA becomes a small hierarchy. Machines trust **one root per environment**, installed exactly as the
inspection CA is today (`egress-ca/1`, the same files, the same removal).

```
environment root (daemon only; ECDSA P-256; 5 years; path length 1; signs only the two below and their renewals)
├── inspection issuer (daemon only; path length 0; no name constraints; 90 days) ─► leaves for upstream names, 24 h, minted by the proxy
└── internal issuer   (daemon only; path length 0; name constraints: permitted DNS = the environment's zone, permitted IP =
                       the environment's peers range; excluded everything else; 90 days) ─► leaves for machines, 7 days by default
```

- **The keys stay in the daemon** (as registry decision 4 does for signatures, and as egress secrets do for headers). The plugin
  holds the ACME state, the policy and the issuance log; when it has validated a request it asks the daemon to sign over its
  callback socket (`x509-sign`, declared in its manifest and accepted by the person who enabled it). A compromised plugin can ask
  for internal certificates for the zone, and nothing else; the daemon re-checks the names against the internal issuer's
  constraints and the requesting machine's grant before it signs.
- **The two issuers can't stand in for each other.** The internal issuer's name constraints mean that even a forged request
  can't produce a certificate for a public name, and clients that check constraints (all current TLS stacks do) would refuse
  one anyway. The proxy refuses to mint an inspection leaf for a name in the zone or an address in the peers range (an inspect
  rule for one is refused when it is made, naming the field), so internal names are never impersonated.
- **Why a root, not two separate CAs:** a machine installs one anchor, and rotating an issuer doesn't touch the machines' trust
  stores. The cost: the root must allow path length 1, and the anchor changes once, for the migration below.
- **Migration from today's CA.** On the first start with this version, each environment that has an inspection CA gets the new
  root; the reconcile loop installs the new root beside the old CA, waits until every running machine reports it, then issues
  inspection leaves under the new issuer and removes the old CA (as rotation already does). A machine that was stopped gets the
  new root when it starts, before any inspected connection is allowed (the existing "waits for the machine to have the CA" rule).
  Environments without inspection or the plugin get nothing new: the root is created only when one of them is turned on.

## The parts

1. **The plugin container** (`certs`), one per environment, no network (as Gossip). It serves:
   - **An ACME server** (RFC 8555) to the machines, on `https://localhost:8555/acme/directory` through a guest-agent loopback
     listener, as the registry's `localhost:5000`. ACME requires HTTPS; the listener's own certificate comes from the internal
     issuer, so it is valid for any client that trusts the environment root.
   - **Authorization by identity, not by challenge.** The daemon tells the plugin which machine is calling (`Wei-Machine`, as
     for every plugin call). The plugin answers a new order with authorizations already `valid` for the names that the
     machine's grant covers (RFC 8555 allows that), and `invalid` for the rest, naming the name. Standard clients accept
     pre-validated authorizations; `http-01` and `dns-01` are offered for clients that insist on solving one, and the plugin
     validates them against the same grant (it doesn't reach into the machine to check anything).
   - **A small REST API** for the agent's `wei-agent cert get` and for the host: list, issue, revoke, the log, the policy.
   - **External account binding** for Kubernetes cert-manager and others that use it to pick an account: an EAB key per machine,
     handed out by the agent (`wei-agent cert eab`), so a cluster in a VM gets a `ClusterIssuer` that works without extra trust.
2. **The daemon**: the root and the two issuers (`<state>/certs-ca.json`, 0600, alongside the egress files), the `x509-sign`
   callback, the inspection issuer in the egress proxy (replacing `egress-ca.json`), the zone in egress DNS.
3. **Names: the zone.** Each environment gets a zone, `<env>.wei.internal` by default (`.internal` is reserved for private use,
   so it never collides with a public name). A machine owns `<machine>.<env>.wei.internal` and its subdomains, plus the names its
   grant adds. Egress DNS in transparent mode answers the zone with the peers' addresses, so a machine reaching
   `api.web.dev.wei.internal` reaches the machine `web`; nothing in the zone is ever sent upstream or inspected.
4. **The guest agent**:
   - The trust it installs today, now the root, plus **the program bundles** that ignore the system store: environment
     variables in `/etc/profile.d/wei-certs.sh` and `/etc/environment` (`NODE_EXTRA_CA_CERTS`, `REQUESTS_CA_BUNDLE`,
     `SSL_CERT_FILE`, `CURL_CA_BUNDLE`, `GIT_SSL_CAINFO` where unset), Java's `cacerts` when a JDK is found (`keytool`, its own
     alias, removed by alias), and a report per machine of what it covered and what it couldn't (Firefox profiles, programs with
     pinned keys). This report is what the web UI shows as the machine's "trust coverage"; it also helps inspection on its own.
   - `wei-agent cert get NAME`: asks the plugin, writes the files (key generated in the guest, 0600, never sent), renews at two
     thirds of the lifetime, and runs a reload hook if one is given (`--reload "systemctl reload nginx"`).
5. **The liaison with inspection** (the egress side):
   - **Upstream trust for this environment.** The proxy verifies upstreams against the host's roots; the plugin keeps a list of
     extra anchors and pins per environment (a company's CA, a pinned key for one host), set by a person only, and the daemon
     uses it in the proxy's verifier. A failed verification shows a card ("registry.corp.example presented a certificate from
     Corp Root; trust it for this environment?"), person only, with the fingerprint.
   - **Client certificates upstream.** An allow rule that inspects may name a client certificate: `client_cert: NAME`. The
     certificate and key are imported by a person (or, later, enrolled from an issuer the person names) and held by the daemon
     with the egress secrets; the proxy presents it when the upstream asks. A machine never sees the key. A Vagrantfile may name
     the certificate a rule uses but never carry one (the loader refuses `key`, `pem`, `pkcs12`, as it refuses credentials).
   - **The issuance log** records every leaf: internal ones (machine, names, serial, lifetime, how: ACME, agent, person) and
     inspection ones (machine, the upstream name, when the cache minted it). It is append-only on the plugin's volume, survives
     restarts, and is what `wei certs list` and the web UI read. Inspection leaves are logged once per name and day, not per
     connection.
   - **Names the proxy refuses**: the zone and the peers range, as above.
6. **MCP**: read-only plugin tools (`certs_status`, `certs_list`, `certs_trust_coverage`), grantable like Gossip's; issuing,
   revoking and trusting are person-only and never grantable.

## Lifetimes and revocation

Short lifetimes instead of revocation lists: internal leaves 7 days by default (1 to 90, the environment's policy), inspection
leaves 24 hours as now. A person can revoke; the plugin lists revoked serials and the agent and the proxy stop using them, and an
OCSP responder or CRL is left out unless a tool insists (most development tools don't check). Revoking a machine's grant
revokes what it holds. Destroying the environment destroys the root, so nothing it issued is trusted by anything that survives.

## Security

- Guests are untrusted: a guest names a name it wants, and the daemon decides from the grant, never from what the guest
  says it is. Keys of machine certificates are made in the guest (so a guest's key is only as safe as the guest); the root's
  and issuers' keys never leave the daemon.
- The plugin is ours but holds data from guests (CSRs, ACME accounts): it parses them in its container; the daemon re-parses
  the to-be-signed certificate it is asked for, checks every field it permits (names, key usage `serverAuth` or `clientAuth`
  only, no `CA: true`, lifetime within the policy) and refuses the rest naming the field.
- An environment root is only trusted inside that environment's machines (and, if a person chooses, a browser on the host for
  the zone: the web UI offers the root to download, as it does the inspection CA now).
- Trusting an upstream anchor widens what inspection accepts for every machine of the environment; the card and the docs say so.

## API, CLI, Vagrantfile, web

- **API** (OpenAPI first): `/environments/{env}/certs` (overview: root and issuers with fingerprints and expiry, the zone),
  `/certs/issued` (the log, with filters), `/certs/issued/{serial}/revoke`, `/certs/grants` (names per machine), `/certs/trust`
  (upstream anchors and pins), `/certs/client` (client certificates, write-only keys as egress headers are). A `certs` state event.
- **CLI**: `wei certs issue|list|revoke|grant|trust add|trust rm|client import|client rm|root` (`root` downloads the root).
- **Vagrantfile**: `w.certificates` (names the machine may hold; a proposal under the environment's spec policy, as introspection
  grants are), `client_cert:` on egress rules (a name only).
- **Web**: the environment's Network page gets a Certificates section (root, issuers, the log, grants, trusted upstreams,
  client certificates); the machine page shows its certificates and trust coverage; the tray gets the "trust this upstream?" card.

## Phasing (the owner's order, 2026-12-23: the plugin first, before Gossip)

1. **The plugin mechanism** ([gossip.md](gossip.md), "Gossip is a plugin"), built for `certs`: a shipped plugin, a container per
   environment with a volume, its manifest, the API socket reached only through the daemon with `Wei-Caller`/`Wei-Machine`, the
   callback socket, enable and disable from the API, CLI and web; the fakes and scenarios.
2. **Inspection on the plugin** (built 2026-12-26, see "As built: phase 2"): the plugin's per-environment CA and leaf minting; the proxy asks it for leaves (cached); inspect
   rules refused without the plugin; today's `egress-ca.json` dropped (machines that trust it get the plugin's CA instead, through
   `egress-ca/1` as now); the issuance log of inspection leaves; trust coverage in the agent (program bundles and its report);
   upstream anchors and pins with the card.
3. **Client certificates upstream** on inspect rules (built 2026-12-26, import only: see "As built: phase 3").
4. **Internal certificates**: the zone in egress DNS, internal issuance, `wei-agent cert get`, the REST API.
5. **ACME** (pre-validated authorizations, `http-01`/`dns-01` against the grant, EAB), tested with certbot, Caddy, `lego`, and
   Kubernetes cert-manager in a VM.
6. **MCP tools and the remaining web pages.**

## Open questions for the owner

1. *(Decided: the plugin's CA replaces today's inspection CA, decisions 1 and 3.)* **Does the root replace today's inspection CA** (one anchor per machine, a migration once), or should inspection keep its
   own CA and the plugin get a second, independent one (two anchors, no migration)? The plan assumes the root.
2. **The zone name**: `<env>.wei.internal`, or something the person sets per environment?
3. *(Decided: in the plugin, decision 3.)* **Daemon-held issuer keys** (the plan), or keys in the plugin, which is simpler but makes the plugin worth attacking?
4. **The ACME server**: write our own small one in Go (the plan leans this way: only what pre-validated orders need, a few hundred
   lines and well-specified), or ship step-ca in the plugin (Apache-2.0, mature, does ACME, EAB and name constraints, but it wants
   its keys and we'd keep them in the daemon behind a KMS shim)?
5. *(Decided: the plugin and its mechanism come first, decision 2.)* **Phase 1 before Gossip?** It needs no plugin and fixes real inspection pain (program trust stores, private upstream CAs).
6. *(Phase 3 is import only, PROPOSED; enrolment is left open.)* **Client certificate enrolment**: import only, or also enrol from an external issuer (ACME with EAB, EST) and renew?
7. **Should a person's browser on the host trust the zone** (a download, as the inspection CA has), or is the zone for machines only?

### The owner's answers on the plugin mechanism (2026-12-25)

Three of the architecture review's questions, all as recommended:

- **A plugin's data lives with the environment.** It is a volume of the environment (`source: plugin:<name>`): destroying
  machines, the last one included, never touches it; removing the environment deletes it, with no question (amended 2026-12-27: the owner, answer 4; [plugins.md](plugins.md)).
- **First-party plugins only, for now.** Plugins ship with the package (`certs` first, then the registry and Gossip). The
  manifest is internal, shaped so that third parties could come later; no manifest signing, marketplace or install from a URL.
- **A generic relay first.** Phase 0: one service contract and one generic guest relay, with an existing feature moved onto it
  (the review counted four copies of `Dial*Control`); the plugin mechanism is then built on it.

## As built: phase 2, inspection on the plugin (2026-12-26)

The owner's decisions bind (keys of what the plugin issues stay in the plugin's volume and `x509-sign` is gone; the daemon holds only
keys that act with a person's authority; inspection fails closed; the zone is `<folded env>.wei.internal`; first-party only; the data is
the environment's volume). Everything else below is **PROPOSED**: say so if you want it different.

**Where the code is.** `internal/certauth` is the crypto and the log, with no daemon or plugin dependency (shared by the plugin, the
daemon's client and the test fakes). `internal/plugin/certs` is the plugin (`serve.go`) and the daemon's `Client` (`client.go`, over
`plugin.Service.Call`/`State`). `internal/egress/authority.go` is the interface the egress service uses; `egresstest.Authority` is the
fake that runs `certauth` in process, so the egress tests and the fake daemon behave like the real plugin (they share the code, not a
copy). `leafcache.go`, `upstream.go`, `installed.go`, `inspection.go` are the daemon side.

**CA (PROPOSED).** ECDSA P-256 for every key. Root: 5 years, path length 1, CN `wei CA <tag>`, renewed by `Ensure` when under 30
days are left (new root, same tag, so agents replace in place). Issuer under it: 90 days, path length 0, `serverAuth` only, **name
constrained**: excluded DNS subtree = the environment's zone, so the inspection issuer can never sign for the machines' own names (the
later internal issuer, phase 4, is the one that may). `Tag(env)` equals the old egress tag, so a machine's trust-store entry is the same
file name and is replaced, not added to. Keys and `ca.json` (0600) are in the plugin's volume; `GET /v1/ca` answers without a key.
Rotation is a person's call and makes a new root; the daemon forgets its leaves when the root's fingerprint changes.

**Leaves and the proxy's cache (PROPOSED).** Leaf: 24 hours, NotBefore now minus 6 hours (clock skew in guests), one DNS name or one
address, `serverAuth`, never a CA, the key **supplied by the daemon** (the plugin signs a public key; the private key is made in the
daemon, in memory, one P-256 key per environment, never written). The daemon's cache keeps at most 512 names per environment, renews
at half life, merges concurrent asks for one name (singleflight) and remembers a refused name for 30 s (so a name the plugin refuses
is not asked again at every connection). The cache survives a plugin restart (the leaves are still valid), is flushed when the root
changes, and is not used at all while the plugin is not ready (strict fail closed, below). The plugin refuses names in the zone, names
that are not a host name or an address, and more than the limits; the daemon verifies what it got (key matches, name matches, not a CA)
before using it. The plugin logs a leaf once per name and UTC day. Limits on the endpoint (the manifest): leaf 1200 a minute and 16 at
once, request 2 KiB, response 16 KiB; ensure 120 a minute; rotate 10; anchors, pins, untrust 30; trust listing 600; the log answer 1 MiB.

**Fail closed (PROPOSED words).** `inspectGate` asks `authorityGate` first. State `running`: go on. `starting` or `stopped`: wait up to
20 s for it (a plugin that is about to run is a normal moment, for example the first connection after `up`), then refuse. `off` or
`error`: refuse at once. The refusal is `503`, `X-Wei-Egress: inspection_down` (new word, `api.EgressCodeInspection`), a body naming the
plugin and its state, and an audit line when the state changes (`noteAuthorities`), so a machine's program sees an HTTP answer it
can read and a person sees: the machine's `inspection.state` is `down` with the plugin named, the overview lists the environment in
`authorities` (the web UI turns it into a banner in the tray), and `wei plugin status certs` says why. A cached leaf is **not** used
while the plugin is down: an outage is visible and uniform rather than depending on which names happened to be cached. A machine
that already trusts the root keeps trusting it. The 20 s wait is a choice (a plugin that crashed once is back in a second or two);
`error` (five fast failures) is the only state that stays down until a person acts.

**Inspect rules without the plugin.** Refused where a rule is made or changed (`AddRule`, `UpdateRule`, spec sync, answers to pending
questions) with `RefusedError{Code: plugin_off, Field: inspect}`, and in spec validation (`EgressOptions.InspectUnavailable`, 400 with
pointer `/inspect`). A rule that was already stored and a plugin that is later turned off: the rule stays and the connections are
refused with `inspection_down` (the rule is not deleted; turning the plugin on again restores service).

**Migration (clean switch; what I did).** Nothing was released, so there is no compatibility mode. On first start `openInstalled`
reads the old `egress-ca.json` only for its list of machines that had the old CA, writes it as `egress-ca-machines.json`, and removes
the old file, which holds the old private key. Environments with inspect rules and the plugin off are refused as above until the
plugin is turned on; machines that had the old CA get the plugin's root under the same label (replaced in place) when the plugin
makes it, and have the old one taken out when no rule inspects. The daemon no longer holds or writes any inspection key.

**Issuance log (PROPOSED).** `issued.jsonl` in the plugin's volume, one JSON line each: time, kind (`inspection`, `ca`, `trust`), name,
machine that asked (from the daemon), serial, not-after, by (`egress`, `person`, `plugin`) and a detail (the CA's fingerprint, or what a
trust change was). **Never** keys, certificates, requests, header values. One line per name and UTC day
for inspection leaves (the cache would otherwise make every renewal a line); when the file passes 4 MiB only the last 5000 lines are kept. Read through
`GET /environments/{env}/certs/issued` with `kind`, `name`, `since`, `limit` (at most 1000 entries, and the answer is cut at 1 MiB).

**Upstream anchors, pins and the card.** The trust (anchors up to 32, hosts up to 16 each, PEM up to 8 KiB; pins up to 64) is in the
plugin's volume; the daemon reads a 5 s view of it for the upstream handshake. Flow: an inspected upstream handshake fails with
`x509.UnknownAuthorityError` -> the daemon keeps a **card** (`CertUpstreamRequest`: host, port, the chain the **host** saw, self-signed,
machines, attempts, first and last time), in memory, at most 16 per environment, 24 h, one per host and fingerprint -> the person sees
it in the tray, `wei certs requests` or the Certificates section -> **trust** makes an anchor for that host only (a person, through the
plugin; a name given at trust time is checked like any anchor's, never `*`), **dismiss** forgets it. The machine is answered 502 with
the reason meanwhile. A pin is checked in `VerifyPeerCertificate` over the verified chain; any of a name's pins suffices; a mismatch
refuses before a byte is sent and makes no card (trusting an authority is not the fix for a pin). A card needs a verified-failed chain
from the real upstream, never data from a machine.

**Trust coverage in the agent.** `egress-ca/1` stays; the agent's status gains `coverage` (`target`, `state` covered | not_covered |
unknown, `detail`). The Unix agent writes `/usr/local/share/wei-egress/ca.pem` and `ca-bundle.pem` (the system bundle plus the root),
`/etc/profile.d/wei-egress-ca.sh` and marked lines in `/etc/environment` (`NODE_EXTRA_CA_CERTS`, `REQUESTS_CA_BUNDLE`, never over a
value already set), and imports the root into Java's `cacerts` with `keytool` under alias `wei-egress-<label>` when found; Firefox and
programs that pin are reported not covered. It undoes all of it when the CA goes. The host takes the report as data: at most 16
lines, text clipped and stripped of controls, unknown states become `unknown`, and nothing in it is used as a path or a command.
The Windows agent reports only (the store installation is as before); **not run on a real Windows**.

**Test endpoints.** The stub's endpoints (echo, data, big, machines, stream, crash) are gone from shipped `certs`. They live in a
second plugin, `probe` (`internal/plugin/probe`), which exists **only** in builds with the tag `egress_test` (the fake daemon for e2e
and the plugin scenarios), with `plugin_*` scenarios switched to it. The shipped `certs` has no endpoint that exists for tests; a
tagged build adds only `POST /v1/crash` (a person's call) so that the fail-closed scenarios can crash the real plugin.
`scripts/check-release.sh` fails when the shipped daemon or `bin/wei-plugin` contains `wei-plugin/probe`. The embedded plugin program
for tagged daemons is `internal/plugin/builtin/bin-test/` (`make plugins-test`).

**Not done, said plainly.** Windows coverage and keytool import on a real JDK are untested; the plugin is not run on a real
Windows. Zone DNS and internal issuance (phase 4), ACME (phase 5) are not started. Inspection
needs a running machine in the environment (the plugin runs only then), which is true of any connection that is inspected.

## As built: phase 3, client certificates upstream (2026-12-26)

An allow rule that inspects may name a client certificate (`client_cert: NAME`); the proxy presents it on its own TLS connection to the
server when the server asks. A person imports the certificate and its key; the daemon keeps them; a machine never has the key.

**Settled by the owner (binding).** Inspection requires the `certs` plugin (so does `client_cert`: it is refused without `inspect`). The
client key is held by the daemon, stored like the egress secrets and not in the plugin's volume. A Vagrantfile or spec may name
`client_cert: NAME` and never carries key material (the loader refuses `key`, `pem`, `pkcs12` and the rest, naming the setting). Guests are
untrusted. Unsupported input is refused naming the field.

**What was built.**

- `api/openapi.yaml` first: `client_cert` on `EgressRuleSpec`, `EgressRuleRequest` and `EgressRule` (`client_cert_missing` too); the
  schemas `ClientCert`, `ClientCertRule`, `ClientCertRequest` (`private_key` is `writeOnly`); `CertsOverview.client_certs`; the paths
  `/environments/{env}/certs/client` (list, import) and `.../client/{name}` (get, delete with `force`); the codes `no_such_client_cert`,
  `client_cert_in_use`, `too_many_client_certs`; the egress code `client_cert_missing` (503).
- `internal/egress/clientcerts.go`: the store (`egress-clientcerts.json`, 0600, written atomically; DER chain and a PKCS#8 key), the
  parsing and every refusal, the service methods, usage logging. `Lookup` is the one place the key is read, for a connection that needs it.
- `internal/egress/inspect.go`: `tls.Config.GetClientCertificate` on the upstream handshake, answering with the rule's certificate when the
  server asks, and with an empty certificate (so the handshake goes on) when the rule names none. `clientAuth.problem` turns the server's
  alert (a handshake error in TLS 1.2; an error on the first read in TLS 1.3) into a readable 502 and a `restrict` audit line.
- REST in `internal/rest/provision/certs.go` (person-only through `egressPerson`; they need the egress feature, not the plugin: a
  Vagrantfile may name a certificate before the plugin runs). `client/certs.go`, the CLI (`wei certs client ...`, `--client-cert`), the
  Vagrantfile loader (`client_cert`, refusing key material), the web card and the rule form's picker, the mocks, user docs.
- Tests: unit tests in `internal/egress/clientcert_test.go` (an httptest mTLS server, the sentinel scan for the key, refusals per field,
  key kinds, chains, expiry), `internal/rest/provision/certs_test.go`, `internal/vagrantfile/builtin_test.go`, vitest, Playwright
  (`web/e2e/client-certs.spec.ts`), and the scenario `e2e/scenarios/certs_client.star` (fake, podman, host) with new harness builtins
  (`origin_start(client_auth=...)`, `origin_client_cert`).

**PROPOSED decisions (the owner decides; each stands until said otherwise).**

1. Import only. No enrolment, no renewal; the person imports a new certificate under another name and moves the rules. (Open question 6.)
2. Formats: a PEM chain (leaf first, at most 8, 24 KiB) and an unencrypted PEM key (PKCS#8, PKCS#1, SEC1) of ECDSA (P-256, P-384, P-521),
   RSA of 2048 bits or more, or Ed25519. The key must match the leaf.
3. PKCS#12 and encrypted keys are refused (naming the field); the docs say how to convert them with `openssl`.
4. Refused: a CA as the leaf, an expired certificate or intermediate, extended key usage that lacks `clientAuth`, key usage without
   digital signature, a chain whose links do not verify.
5. Caps: 32 KiB in all for a request (24 KiB certificate, 8 KiB key), 32 certificates per environment.
6. Scope is the environment: a certificate belongs to one environment and goes with it when the environment is removed.
7. A rule from the API or CLI that names a missing certificate is refused at `/client_cert` (`no_such_client_cert`). A rule from a
   Vagrantfile (a spec) or the daemon is kept, marked `client_cert_missing`, and the connections it lets through are refused with
   `X-Wei-Egress: client_cert_missing` (503) and a notice in the web UI.
8. Removing a certificate that rules name is refused (`client_cert_in_use`, naming the rules) unless forced.
9. The certificate is presented only through `GetClientCertificate` on the upstream handshake of a matching rule, only when the server
   asks, and also when the server's acceptable-authorities list does not name our issuer (many servers send none or a list we do not match).
   When the server asks and the rule names none, the handshake goes on with no certificate and the answer says to set `client_cert`.
10. A server that rejects the certificate gives the machine a readable 502 (`unreachable`) and a `restrict` line in the audit log.
11. One upstream session is made for the first request of a connection and keeps the certificate it was made with: a later request on the
    same connection that needs another certificate is answered `421` (`denied`), as a request for another host is.
12. The list shows name, subject, issuer, serial, validity, SHA-256, key type, the rules and the last use; never the key or any PEM. The
    certificate chain (public) is returned only by `GET` of one. `last_used` is kept in memory.
13. Usage is logged as one `client_cert` line per certificate, host and UTC day in the egress audit log (not in the plugin's issuance
    log: the plugin does not see the connection). Importing and removing are in the change log.
14. A certificate that ends within 14 days is a warning in the list, the CLI and the web UI.
15. Person-only: the endpoints refuse an MCP token and a plain-`http` address of another computer, as the other secrets do.
16. The CLI reads the certificate and key from a file or standard input (`-`), never an argument, and masks the key in its output; the web
    form clears the key as soon as the request is sent.

**What we learned building it** (also in the journal): `net/http.Server` hides the `tls.Conn` of a connection it is handed through a
one-connection listener, so `r.TLS` is empty unless the test server does the handshake itself (`egresstest.HTTPSClientAuth`). TLS 1.3
reports a server's rejection of the client certificate on the first read after the handshake, not in the handshake.

**Not done, said plainly.** Enrolment and renewal (ACME with EAB, EST); the plugin's issuance log has no line for client use; a Windows
machine behind an inspecting rule with a client certificate was not run on a real Windows; a hardware token or a key in an agent
(PKCS#11) is not offered; one certificate for several rules works, but a rule names exactly one.

## As built: phase 4, the machines' own certificates (2026-12-27)

Machines get certificates for their own names from the environment's `certs` plugin, under a second, name-constrained issuer.

**Settled by the owner (binding).** The keys of what the plugin issues stay in the plugin's volume (no `x509-sign` callback). The zone is
`<folded env>.wei.internal`, no override. A machine owns `<machine>.<zone>` and its subdomains, plus the names its grant adds; a grant name
outside the zone (or the environment's peers range) is refused, naming the field. The internal issuer sits under the same root as the
inspection issuer: path length 0, name constraints (permitted DNS = the zone, permitted IP = the peers range `10.99.H.0/24`), `serverAuth` and
`clientAuth` if asked, 90 days. The inspection issuer already excludes the zone: both directions are tested. The proxy refuses to inspect
zone names and peer addresses (a rule for one is refused at creation, `/host`). Machine keys are made in the guest (0600) and never sent: the
guest sends a CSR, the plugin takes the machine from the daemon's `Wei-Machine` and the names from the grant, re-parses the CSR and checks
every field. New capabilities went through the phase-1b permission list (`serves-machines:internal-issue`, `serves-machines:internal-mine`).
The wei-agent stays libc-free.

**What was built.**

- `internal/certauth/internal.go`: the internal issuer (made with the authority, or on demand for an authority from before), the stores in the
  plugin's volume (`grants.json`, `internal.json`, `policy.json`), `ParseCSR`, `IssueInternal`, `Mine`, `RevokeSerial`, the name rules
  (`CleanGrantName`, `OwnName`). `Refusal{Field, Why, Code}` is the plugin's refusal: a 400 naming the field, a 409 when it has a code.
- `internal/plugin/certs`: 11 more endpoints (19 in all; `MaxEndpoints` went from 16 to 24), the two machine ones gated on `Wei-Caller` and
  `Wei-Machine`; health checks `internal-issuer` and `internal-certificates`; `Client` methods for the daemon.
- `internal/egress/zone.go` and `dns.go`: zone names answered in the transparent DNS (never forwarded, never judged).
- `internal/engine/incusengine`: `/etc/hosts` and `NO_PROXY` for the proxy and the no-way-out cases.
- `internal/agent/guest/certs*.go` and `cmd/wei-agent`: `wei-agent cert get|list|rm`, the manager (renewal, revocation, reload hook).
- REST `/environments/{env}/certs/{grants,internal,issue,policy}`, `client/certs.go`, the CLI (`wei certs grants|grant|list|issue|revoke|policy`),
  the Vagrantfile's `certificates`, the web UI (`EnvCertsInternal.tsx`: the section of the Network tab and the machine's Certificates card).
- Tests: `internal/certauth/internal_test.go` (the constraints in both directions with `x509` verification, forged CSRs, grants, revocation,
  policy, limits), `internal/plugin/certs/internal_test.go`, `internal/agent/guest/certs_test.go`, `internal/egress/zone_test.go`,
  `internal/rest/provision/certs_internal_test.go`, `internal/vagrantcli/cmd_certs_test.go`, vitest (`web/tests/certs.test.ts`), Playwright
  (`web/e2e/certs-internal.spec.ts`), and the scenarios `certs_internal` (fake, podman, host) and `certs_internal_zone` (podman, host; two machines
  doing HTTPS to each other by name, verified against the system trust).

**PROPOSED decisions (the owner decides; each stands until said otherwise).**

1. Grants live in the plugin's volume (`grants.json`). The agent's path requires a grant even for the machine's own name. A person's issue
   needs no grant, but its names must be the machine's own or its grant's. Added names are exact (no wildcards), unique across the machines of
   the environment (409 `cert_name_taken`). A machine owns a name only if its name is a lower-case DNS label (at most 63 characters).
2. The Vagrantfile's `certificates` (true, `"api"` or a list, in the provider block) is **always a proposal**; there is no "honor" setting.
   Proposals are computed when read: the stored spec against the plugin's grants and the hash of the request a person declined. A person
   adopts (`POST .../grants/{machine}/adopt`) or declines; with nothing pending both are 404 `no_such_proposal`. The spec put refuses an
   out-of-zone name at `/machines/N/certificates/names/M`. `certificates` does not change `SpecHash` (it needs no restart).
3. The lifetime is a policy of the plugin's volume (`policy.json`), set by a person (`PUT .../certs/policy`), 1 to 90 days, 7 by default. A request
   may ask for fewer days, never more. A leaf's `NotBefore` is 6 hours before issue (clock skew).
4. Revocation: no CRL or OCSP (the certificates are short-lived instead). Revoked records stay 24 hours. The agent polls `GET /v1/internal/mine`
   every 30 seconds. On revoked, no grant, or an unknown serial that has not ended, it deletes its files and record and does **not** reload and
   does **not** reissue (a person grants again and the machine runs `cert get`). Narrowing a grant, revoking a grant, rotating the root and
   revoking a serial all mark records revoked.
5. Renewal at `NotBefore + 2/3 of (NotAfter - NotBefore)`, or when the files are missing, each with a new key. The reload hook runs on renewal
   and on remaking missing files, not on the first `get`. A failure is kept and retried after 5 minutes; the plugin being down changes nothing.
6. Agent files in `/run/wei-agent/certs/NAME/` by default (memory, parent 0700); `--dir` and `--owner` for another place; extra files
   `fullchain.pem` and `root.pem`; the record is `<state>/certs/NAME.json` (0600). The reload command runs as root through `sh -c` (60 s, with
   `WEI_CERT_NAME` and `WEI_CERT_DIR`). The Windows agent refuses `cert` (its relay is a Unix socket there).
7. DNS: with the transparent way out the zone's names resolve to the peers' addresses (own label and subdomains, plus grant aliases from the
   cached grants view, TTL 5 s, kept stale when the plugin is down); other zones, the apex and unknown names are NXDOMAIN, AAAA is an empty
   NOERROR; zone names are never forwarded or judged. With the proxy and for `via none`: `/etc/hosts` gets `<machine>.<zone>` (a name over 64
   characters is left out) and `NO_PROXY` gets the zone. Aliases and subdomains resolve only with the transparent way out.
8. The root goes into the machines' trust stores when some rule inspects **or** the environment has grants (`wantsCA`). This covers isolated
   machines with the proxy or the transparent way out; a `via none` machine does not get it (documented).
9. `MaxEndpoints` of a manifest is 24 (was 16; the manifest has 19).
10. `CertMine.Zone` is how the guest learns its zone (so the guest never computes one from its own idea of the environment's name).
11. The key of a person's issue without a CSR is in the one answer (`Cache-Control: no-store`) and nowhere else: the plugin's files, the log, the
    list and the query cache of the web UI hold none; the CLI writes it 0600 with `O_EXCL` into `--out` and never prints it.
12. A person's issue takes labels as subdomains of the machine (`api` is `api.<machine>.<zone>`); a grant takes them as names of the zone
    (`api` is `api.<zone>`). (The two meet the owner's rule that a machine owns its subdomains and what its grant adds.)

**What we learned building it** (also in the journal): the machine's relay opens at most a burst of `max(10, maxConns+4)` connections a minute
and closes the rest, which the agent sees as "connection reset by peer", so a scenario that probes a lot looks flaky and the agent's calls retry
with a backoff; a manifest with the new endpoints hit the old limit of 16 endpoints.

**Not done, said plainly.** The root download for the host's browser (the brief said not to build it). A web tray card for proposals (Adopt and
Decline sit in the grants area of the Certificates section). ACME and EST. Windows `cert`. A `via none` machine does not get the root. An alias or
a subdomain does not resolve with the proxy.

### As built: the outage rules the owner chose (2026-12-28)

The owner's follow-up (the wait a setting; cached leaves used while the plugin is down, with an opt-out; the offer to turn on certs) is built, and
it **replaces** the "Fail closed" paragraph above where they differ: the 20 s wait, "a cached leaf is not used while the plugin is down", and the
refusal's wording. What stays: never carried uninspected, never with another authority's certificate; `off`/`error` are never waited for; the cache
is dropped when the root changes.

- **The wait is `egress.inspect_wait_seconds`** (`config.Egress.InspectWaitSeconds *int`, so that 0 is a value: refuse at once; not set is 30; 0 to 300,
  refused naming the key and the bounds). Bounds are PROPOSED: 300 s is longer than a plugin that is about to run needs (a container start is seconds) and
  short of a hung connection that a program would give up on anyway. It reaches `egress.Config.InspectWaitSeconds` and `EgressSettings.inspect_wait_seconds`.
- **The cache serves during the outage.** `awaitAuthority` is the one place (the gate and the leaf use it): plugin running, or (plugin turned on and the
  environment not strict) the daemon holds a valid leaf for the name, or wait for a `starting`/`stopped` plugin. A leaf is *usable* with at least 2 minutes
  left (`leafMinLeft`, PROPOSED) and not before its `NotBefore`; while the plugin is down nothing is asked of it and nothing is renewed, so a name is carried for
  what is left of its 24 h (the leaf is renewed at half of that while the plugin runs). A name with no usable leaf is refused as before, `inspection_down`, at
  the gate. An **address** target is the exception: the name is the hello's, which the gate has not seen, so the gate lets it go on when the environment
  has any usable leaf and `leafFor` refuses the name that has none (a restriction in the log, the connection closed or reset). A leaf renewal that fails because
  the plugin went down between the check and the ask falls back to the cached leaf. The upstream trust (`verifierOf`) is the last view read (any age) while the plugin
  is down, which is what makes a cached name work at all (the view lives 5 s); a person's anchors and pins change only through the plugin.
- **A plugin that is `off` serves nothing from the cache** (PROPOSED: the person turned it off, and its root may be another one when it is turned on again, so
  the cache is dropped then, by the gate and by `noteAuthorities`). `error` and `stopped` serve.
- **The opt-out is per environment**, kept by the daemon in `egress.json` (`strict_inspection`, with the rules: the plugin is what is down, so it cannot hold it),
  removed with the environment. API first: `GET/PUT /environments/{env}/egress/inspection` (`serve_cached_leaves`, required on PUT; person-only like the CA
  rotation), `EgressEnvironment.inspection`, `EgressAuthority.serving_cached`. CLI `wei certs outage [--strict|--serve-cached]`; the web UI's *HTTPS inspection*
  card has the checkbox. Changes are in the change log (`inspection_cache`). **No Vagrantfile key**: the Vagrantfile has no environment-level egress setting
  (`egress` is per machine, in the provider block), and a project should not choose how the host treats an outage.
- **The notice says the cache is serving** (`outageNote`): the audit line on the change of state, the machine's `inspection.reason`, the tray banner
  (`authorityBanner`) and the card all say whether the cache serves or every inspected connection is refused.
- **The offer to turn certs on.** The refusal (`authorityWhy`, `ErrAuthorityOff`, the plugin's own `plugin_off` for a service certificate) names
  `wei plugin enable certs` and the web UI's "Turn on certs". The rule form shows a **Turn on certs** button at the `/inspect` `plugin_off` refusal that opens
  `EnableDialog` (exported from `EnvPlugins.tsx`: the manifest, and the person accepts its hash); on success the refusal clears and the form keeps what was
  typed. Nothing in the daemon makes or proposes an inspect rule when certs turns on (searched: the only writers of `Inspect: true` are the API, the
  Vagrantfile's spec sync and the answers to questions; `TestTurningCertsOnNeverMakesOrProposesARuleThatInspects` holds it).
- Tests: `internal/egress/outage_test.go` (cache served and other names refused, opt-out and its persistence, expiry and no renewal with a moved clock, `off`
  serving nothing, the wait as a setting, a cached name not waited for), `internal/config` (bounds), `internal/rest/provision` (the endpoint, person-only),
  `internal/vagrantcli` (`certs outage`), vitest and Playwright (`web/e2e/certs.spec.ts`), and the scenarios `certs_failclosed` (fake, podman, host) and `certs_health`.

**Not done, said plainly.** The tray banner for an `off` plugin has no "Turn on certs" button (only the rule form's refusal does). The cache lives in the
daemon's memory: a restarted daemon has none, so an outage that starts right after a restart refuses everything. A machine's own renewal is unrelated.

### The owner's answer on ACME (2026-12-27)

**Phase 5 (ACME) is dropped from the plan; build it only when a real need appears.** The owner: a person would never need a publicly
trusted certificate here, and the Tailscale Funnel already terminates TLS. Internal certificates come from `wei-agent cert get`
(phase 4). Open question 4 (own ACME server or step-ca) is moot until then. A user doc on pointing common servers at the agent's files
is the replacement.

### The owner's answers on open questions 6 and 7 (2026-12-27)

6. **Import only.** No enrolment from an external issuer (ACME with EAB, EST) and no renewal; the "expires soon" mark and a new import
   under another name are the way to replace one. Phase 3's proposed decision 1 stands.
7. **The zone is for machines only** ("machine only is my intention"). No download of the root for the host's browser: the root also
   signs the unconstrained inspection issuer, and the host cannot resolve or reach the zone's names. If a need appears, the route is a
   separate, name-constrained anchor for the host, as its own design.

### The owner's answers on phases 2 to 4's proposed decisions (2026-12-27)

Phase 3: accepted (environment scope; a Vagrantfile rule naming a missing certificate is kept and refused at connection time; removal
in use needs force), except the formats and caps, which the owner asked to have explained. Phase 4: lifetimes (1 to 90 days, 7 by
default, renewal at two thirds), polling instead of a CRL, and the files under `/run/wei-agent/certs/NAME` accepted. Phase 2: the
owner asked why 20 s and what the inspect-rule offer is; on the cache, the owner's reading is to keep using cached leaves while the
plugin is down, with a way to opt out (to confirm before it is built).

Follow-up the same day: (5a) the wait for a plugin that is starting becomes a daemon setting, **30 s by default**; (5b) **yes**: cached
inspection leaves are used while the plugin is down, and an environment can opt out to get strict refusal; (5c) as recommended: where
an inspect rule is refused for `plugin_off`, the error and the web UI offer to turn on `certs` (a person's click), and turning `certs`
on never proposes inspect rules; (6b) phase 3's formats and caps accepted. (7) asked why `/etc/hosts` and not the proxy's resolution.

### The owner's answer on zone names in every machine (2026-12-28)

"Even an isolated machine should be able to reach the DNS through the guest agent, like Envoy does." Decided, as recommended: the agent
runs a resolver on the machine's loopback for **every machine of an environment that has a zone** (isolated or not); zone names are
answered from records the daemon pushes; other names go to the daemon over the agent's channel and are judged by egress rules as the
transparent way out's DNS is (never resolved for a machine without a way out; non-isolated machines keep their own DNS for other names);
the transparent way out moves to the same resolver; where the agent cannot take over DNS in an image it falls back to `/etc/hosts` and
reports it. Design: `agent-resolver.md` (to be written), replacing decision 7's `/etc/hosts` and `NO_PROXY` path and G1's `RelayConfig.Host` lines.

The owner accepted the phase 2 follow-ups' proposed decisions on 2026-12-28 (bounds 0 to 300 s; at least 2 minutes left to serve a
cached leaf; `off` serves nothing from the cache, `error` and `stopped` do; for address targets the gate goes on if any leaf is usable
and the leaf stage closes an uncached SNI; the strict opt-out is a person's, in `egress.json`, with no Vagrantfile key).

## As built: phase 6, the MCP tools and the remaining web page (2026-12-31)

Phase 6 follows Gossip's G6 ([gossip.md](gossip.md), "As built: G6"): a plugin's MCP tools are a second provider, listed only when the default-deny table has a
row for them, checked by the gateway (grant, scope) and then called as the machine's agent (`Wei-Caller: mcp`, `Wei-Machine`). The manifest's permission
`serves-agents:<endpoint>` is shown on enable, and the manifest's hash covers it, so a person who accepted `certs` earlier accepts again.

**What is there.**

- **Three read-only tools**, each with its own plugin endpoint for the caller `mcp` alone (a person and the daemon keep the endpoints that answer more; 2 calls at a
  time, 60 a minute): `certs_status`, `certs_list` (group `certs`, up to the whole environment) and `certs_trust_coverage` (group `certs-coverage`, **the machine
  itself only**). The code is `internal/plugin/certs/agent.go`; the introspection rows are in `internal/introspect/catalog/catalog.go`.
- **The callback `egress.trust-coverage`** (`manifest.CallbackEgressTrustCoverage`; `internal/plugin/calls.go`, `internal/daemon/plugin_egress.go`): the plugin asks the
  daemon what the agents of its own environment reported of which programs trust the root (the egress service holds the reports); read only, the plugin's own environment
  only, `certs` only.
- **Never grantable** (`neverRules`): `certs_issue`, `certs_import`, `certs_client`, `certs_key`, `certs_revoke`, `certs_grant`, `certs_adopt`, `certs_decline`,
  `certs_decide`, `certs_policy`, `certs_rotate`, `certs_outage`, `certs_trust_add|rm|remove|pin|anchor|decide`, `certs_sign`. `certs_trust_coverage` is a read and a row of
  the table, so the `certs_trust_*` rules name the changing verbs one by one and not the prefix. `TestEveryPluginToolHasARowAndEveryRowATool` covers both plugins.
- **What an agent sees**: the zone, the root's and issuers' fingerprints, subject and validity, the lifetime, counts (live, revoked, machines with a grant, upstream
  authorities and pinned keys), and the machines' own certificates: serial, machine, names, validity, live, revoked or ended, and who asked (`agent`, `person`,
  `service`). **Never**: a private key (not the one a person's issue showed once), a certificate or request in PEM, the issuance log (its inspection lines name the sites
  that machines visited), what a person trusts upstream (hosts and keys; counts only), client certificates, who revoked a certificate and why.
- **The trust report** is the machine's own agent's account of its own machine, so it is text from a guest: the group is `self` only (a wider scope is refused naming
  `/scope`), the plugin answers a machine's own report and no other's whatever `machine` is given, the daemon has already cut it to plain text, and the tool's description
  says it is untrusted data.
- **Web**: the one page the design lists that was missing was the tray card for a Vagrantfile's request for names (phase 4's "Not done"). A card of the tray of requests
  from machines (`GrantProposalCard`, `web/src/components/CertRequests.tsx`): the machine, the names, the daemon's problem (then only *Decline*), *Grant* and *Decline*,
  with a link to the Certificates section; it opens the tray when it arrives (not for what was there when the window opened), says one line to a screen reader and counts in
  the shield. The tray reads each environment where `certs` is on (`useWaitingGrantProposals`, every 30 s and at each `egress` event). The root, the issuers, the log, grants,
  trusted upstreams, client certificates, the machine's certificates and trust coverage and the upstream card were built in phases 2 to 4; the root download is not built (the
  owner's answer 7).

**Tests.** Go: `internal/plugin/certs/agent_test.go` (fingerprints and counts and never a key, a pinned host or an inspection line; agents only; the manifest's tools; an
agent's own trust report and no other's), `internal/plugin/trust_coverage_callback_test.go`, `internal/introspect/provider_plugin_test.go` (groups, scopes, the never list,
a plugin that is off, a revoked grant), `internal/rest/provision` (8 groups). The scenario `certs_mcp` (fake, podman, host; the fake run passes): nothing granted lists nothing; the
two groups and their scopes; every answer is checked for keys and PEM; a call to a changing name does not exist; the log has every call. Web: vitest `certs.test.ts`,
Playwright `certs-internal.spec.ts` (the tray card: grant, a problem that only allows declining, the plugin off).

**PROPOSED (not settled by the design).**

1. The two groups `certs` (environment) and `certs-coverage` (self), as above; `certs_list` shows other machines' serials and names (the machines' own names in the zone),
   which the design counts as environment facts, not secrets.
2. Only the machines' own certificates are listed (live or ended within a day), no inspection leaves and no log, as inspection leaves record where machines went.
3. The trust report is for the machine itself only, although it reads; revoked-by and reasons are left out.
4. The tool names that change things are never grantable by the prefixes above, and the `certs_trust_*` prefixes are exact verbs so `certs_trust_coverage` can exist.
5. A tray card for grant proposals, polled like Gossip's, instead of an overview event of its own (better, a follow-up).

**Not proven.** A real MCP client listing the tools; the scenario on podman and a host (the fake runs the plugin in process); the tray card against a real daemon rather than the
mock; a screen reader's reading of the card; a real machine's agent report (coverage is read from fakes and the guest tests).


### Phase 6's proposed decisions, taken (2026-12-31)

The six proposed decisions in "As built: phase 6" are taken as proposed, by default. Open: `certs_mcp` on podman and host, a real MCP client, the tray card against a real daemon.

### Phase 7: the environment CA and the inspection CA (2027-01-01)

The owner's decision: **the environment's one root is split in two.** The root that signed both issuers made every machine trust the one authority that can also
speak for any site of the internet (inspection), so it was installed only while a person had inspection on, and the machines' own names (Gossip's
`https://gossip.<zone>:8418/`, a machine's own certificates) worked only after a setup step (`http.<url>.sslCAInfo`, the agent's `root.pem`). Two roots, two
jobs, two rules of trust.

| | Environment CA | Inspection CA |
|---|---|---|
| For | the environment's own names | HTTPS inspection of names outside the zone |
| Subject | `wei environment CA <tag>`, O `wei` | `wei inspection CA <tag>`, O `wei` |
| Key, lifetime | ECDSA P-256, 5 years, made again when under 30 days are left | the same |
| Path length | 1 | 1 |
| Name constraints on **the root itself** (critical) | **permitted** DNS `<env>.wei.internal` (the zone: the apex and everything under it), **permitted** IP the environment's peers range `10.99.H.0/24` | **excluded** DNS the zone, **excluded** IP the peers range |
| Signs | the **internal issuer** (`wei internal issuer <tag>`, 90 days, path length 0, the same constraints, `serverAuth` and `clientAuth`), which signs Gossip's certificate and the machines' own | the **inspection issuer** (`wei inspection issuer <tag>`, 90 days, path length 0, excludes the zone and the peers range), which signs the 24-hour leaves of the proxy |
| Trusted in a machine | **while the environment's `certs` plugin is turned on** (see below), always, system-wide, in **every machine of the environment that has the guest agent** (isolated or not) | only while a rule inspects for that machine, as the one root was before |

**Why the IPs.** Machine certificates can carry the peers' addresses (a grant may add an address of the peers range: `CleanGrantName`), so the environment CA
permits the range and nothing else; with `permittedSubtrees` of DNS and IP present, a name of another kind (an email, a URI) is refused by the constraints'
own rule for a certificate that carries one, and we never issue one.

**Where the guarantee is.** Two layers, and the second is the one that does not depend on the client:

1. *Issuance.* The plugin signs under the environment CA only what `IssueInternal` accepts: names of the zone and addresses of the peers range, from a grant
   or the machine's own name. A name outside the zone is refused naming the field (`names/N`, `csr/dns_names/N`); `Leaf` (inspection) refuses the zone and
   the range as before. Both issuers check their own roots' rules before they sign (`checkConstraints`: a template that the root's constraints would not
   allow is refused with the field, so a bug in a caller can't produce a certificate that the constraints would reject anyway).
2. *The constraints in the certificates.* A client that applies a trust anchor's name constraints refuses `example.org` under the environment CA even if the
   key were used to sign it. **Some clients ignore constraints that sit on a trust anchor** (RFC 5280 leaves the anchor's own constraints to the
   implementation; many stores keep only the key and name of an anchor and drop the rest). What was checked here: Go's verifier applies them to a root
   (`crypto/x509/verify.go`, `certType == rootCertificate`; tested in `internal/certauth`), and so does OpenSSL 3.0 (tested with `openssl verify` where it is
   installed). **Not verified**: NSS (Firefox), Java's PKIX, Windows CryptoAPI, Apple's Security framework, BoringSSL. For them the environment CA is a root
   that can speak for any name **if its key is stolen**; the key is in the plugin's volume, which no machine has, and the plugin never signs outside the zone.
   The docs say this plainly.

**When the machine trusts each one (decided: "the plugin is turned on").**

- *Environment CA*: while the environment's `certs` plugin is **turned on** and the machine is one the egress service looks after (isolated, running, an agent
  that has `egress-env-ca/1`). Not "while it runs": the plugin runs only while a machine does, a stopped plugin means no machine to trust anything, and a plugin
  in `error` is no reason to take the trust away from machines that hold certificates that chain to it. It is put when the plugin first answers and kept while it
  is down (as the inspection root is). It is removed when the plugin is turned off or removed, when the machine leaves isolation and when the environment goes.
  The agent puts it in the **system store** (the same trust files as the inspection CA, under its own name `wei-env-<tag>`), and in the bundles that programs with
  their own stores read (Node's `NODE_EXTRA_CA_CERTS`, Python's `REQUESTS_CA_BUNDLE`, Java's `cacerts`), which now hold every CA the agent has installed.
- *Inspection CA*: as the one root was: while a rule inspects for the machine; removed when none does. Nothing in the environment CA depends on it.
- A machine **without isolation** (`via none`, or none) is not looked after by the egress service and gets neither; it takes the root from `wei certs ca
  environment --pem` (documented as before). `wei-agent gossip setup` still needs its per-URL trust there (see the notes for Gossip).

**Rotation, each on its own.**

- *Rotate the inspection CA* (`wei egress ca rotate`, `wei certs ca rotate inspection`, the card's button): new root and issuer; the daemon forgets its leaves; machines
  that have the old one get the new one (same file name, replaced) and the old one goes. Nothing of the environment's own names is touched.
- *Rotate the environment CA* (`wei certs ca rotate environment`): new root and internal issuer; every internal certificate on record is revoked **with
  `rotated: true`** (a new field of the record: it chains to a root that machines are about to stop trusting); the machines get the new root (replaced in place);
  **the agents reissue**: a record that is revoked for a rotation, of a machine that still has a grant, is made again with a new key at the next look (30 seconds), and
  the reload hook runs, where a revocation by a person removes the files and does not. Gossip's certificate is a service's, not a machine's: **its plugin must
  renew when the environment CA changes** (a note for the Gossip work: compare the root of its chain with the root `GET /v1/ca` serves, or have the daemon say so).
  Rotation also happens by itself when a root has under 30 days left.
- The old root is gone when the new one is made: there is no overlap period (decided: nothing was released, and an overlap would make two trust anchors per
  CA in the machines' stores; the reissue is quick, and a connection made with the old certificate fails until the machine reissues).

**What an existing dev install does.** Nothing was released, so there is no migration. A plugin volume that holds a `ca.json` of version 1 (one root for both
jobs) is **made again, on the next ask for the authority**: both new CAs are made, the file is replaced, every certificate on record is revoked with `rotated`
(so the agents reissue them), the grants and the policy stay. A machine that had the old root has it **replaced in place** if a rule inspects (the inspection CA
takes its label) and **taken out** if none does; the environment CA is put beside it.

**API (OpenAPI first).** `CertAuthority` becomes `{present, zone, peer_range, environment: CertRoot, inspection: CertRoot}`; the old flat `fingerprint`,
`subject`, `not_before`, `not_after`, `certificate`, `issuer` and `internal` are gone from it (one object per CA, with `issuer` inside). `CertRoot` is `{purpose,
fingerprint, subject, not_before, not_after, certificate, constraints, issuer}`; `constraints` is `{permitted_dns, permitted_ip, excluded_dns, excluded_ip}`.
`GET /environments/{env}/certs/ca/{kind}` (`kind`: `environment` or `inspection`) answers one `CertRoot` (the download: the PEM is in it), `POST
.../certs/ca/{kind}/rotate` rotates one (a person only); `GET /egress/ca` and `POST /egress/ca/rotate` stay and mean the inspection CA. `EgressMachine`
gets `environment_trust` (an `EgressInspection`, the same states) beside `inspection`. `CertInternal.rotated`. The overview's `inspecting` stays, and
`trusting_environment_ca` is not added: the machines' states say it.

**The agent.** A second capability, `egress-env-ca/1`, with its own path (`/v1/egress/env-ca`: PUT, GET, DELETE; the same body, `EgressCAConfig`); the
inspection CA keeps `egress-ca/1`. The agent keeps two records and two trust-store files. The coverage report is made over the set of both and says which
CAs it covers (a line names the kind). Windows: both go to the Root store by thumbprint (unproven there, as before).

**Decisions taken by default (2027-01-01), the owner can change any:**

1. Two roots with the fields above; the constraints on the environment CA's root are critical, and the inspection root excludes the zone and the range as well as
   its issuer.
2. The IP range is in the environment CA's permitted subtrees because grants may add peers' addresses.
3. "Trusted while the plugin is turned on" (not "running"), kept while it is down.
4. No overlap on rotation; the agents reissue on a `rotated` revocation; Gossip's certificate is for the Gossip work to renew.
5. A v1 `ca.json` is made again, every certificate on record is revoked with `rotated`.
6. `GET /egress/ca` and its rotation keep meaning the inspection CA; the new routes are under `/certs/ca/{kind}`.
7. A separate capability and path for the environment CA in the agent, so an old agent that lacks it says `egress-env-ca/1` and the inspection CA keeps working.
8. Both issuers re-check their roots' constraints before signing.

### As built: phase 7 (2027-01-01)

Built as planned, with these differences and additions:

- `Authority.Ensure` returns `Changed{Environment, Inspection}`; the plugin's `/v1/ca/rotate` takes `{kind}` and the daemon's `egress.Authority.Rotate(ctx, env, kind, by)` too. The daemon's
  `Service.RotateAuthority(env, kind, by)` serves `POST /certs/ca/{kind}/rotate`; `RotateCA` stays as the inspection one for `POST /egress/ca/rotate`.
- The service keeps two trust records per machine (`machine.ca` for inspection, `machine.envCA` for the environment CA) and two lists of installed machines (`egress-ca-machines.json`,
  `egress-env-ca-machines.json`). `wantsCA(kind, machine)`: inspection needs `NeedsCA`, the plugin on and a way out through the host (proxy or transparent); the environment CA needs the plugin on
  and a machine that is running and is not a plugin subject. Grants no longer drive either.
- **The environment CA reaches every machine with an agent, isolated or not** (a follow-up of the same day). The first build limited it to the machines the egress service looks after
  (`Host.Machines`, which lists the isolated ones: the service keeps a proxy or a gateway attached to those), and the channel it uses (`Host.InstallCA` over the engine's `Egresser`, which asks
  `Agents.Ensure` for the machine's agent) never looked at isolation: nothing stood in the way. `syncCAs` now takes the isolated machines and, from the engine's list of every machine (the
  same one the resolver loop uses, `ResolverMachines`; an optional method of the host), the others as `plain` records that keep only the state of the environment CA (`machine.envCA`), and
  syncs the environment CA to both with the same rules (put while the plugin is on and the machine runs, replaced when rotated, kept while the plugin is down, taken out when it is off or the machine is gone).
  The list not being available (the engine is not ready) says nothing of the machines that are not isolated: nothing is removed. A plain machine's trust is in `environment_trust` of its egress view
  and in the plugin's trust report.
- **Gossip's service certificate follows a rotation of the environment CA.** `certs.Client.Rotate` (the one path of a person's rotation, whichever way it came) asks the environment's Gossip plugin
  (`POST /v1/renew`, as the daemon) to get a new certificate once the environment CA was replaced; a forced renewal that fails leaves the certificate `stale` (due whatever its age) so the plugin keeps
  asking. Not covered: a Gossip that is not running at the time renews at two thirds of its certificate's life, and a machine whose Git was set up with `http.<url>.sslCAInfo` keeps naming the old root
  file until `wei-agent gossip setup` is run again (setup is the Gossip skills' business).
  **Done (2027-01-01):** `wei-agent gossip setup` sets no per-URL trust when the system store has the environment CA (and takes away its own earlier setting, never a person's);
  where the store lacks it, it points Git at `/etc/wei/gossip/root.pem`, which the agent's Gossip loop keeps equal to the plugin's root (`gossip_trust.go`).
- `MachineTrust` (plugin callback) carries the environment CA's state as the main `State/Fingerprint` and the inspection CA's as `InspectionState/InspectionFingerprint`; the trust report a machine's
  agent reads (`certs_trust_coverage`) is about the environment CA.
- The agent reissues a certificate whose record the plugin says was revoked and `rotated` while the machine is still granted (`certManager.tick`); other revocations still remove the files.
- Unproved: the roots' constraints in clients other than Go and OpenSSL, and a real Windows trust store with two CAs.
