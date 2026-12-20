# Isolated machines and their way out

A machine normally has the host's network: it can reach the internet, the host and the machines of other
environments. Isolation takes that away. A machine that is isolated can be given one way out, and the daemon, on the host,
decides for every connection whether the machine may reach that destination, and makes the connection itself. There are two
ways, and nothing else leaves the machine:

- the **transparent** way out, for machines with a network card: the host's firewall sends the machine's TCP connections and
  its DNS requests to the daemon. The machine's programs need no setting at all;
- the **proxy**, for machines with no card: a small HTTP proxy that the guest agent runs inside the machine, on its
  loopback, which hands each connection to the daemon.

| Isolation | What the machine has | Its way out, if the spec says nothing |
|---|---|---|
| `none` (the default) | The network it always had. | (not isolated) |
| `peers` | A network of its own, shared with the other `peers` machines of the same environment. The host has one address there, the gateway, which is the machine's default route and resolver and answers on two ports only. The host holds each machine to its own MAC and IP address on it (see "What the machines can do to each other"). | `transparent` |
| `alone` | No network card at all. | `proxy` |

An isolated machine is still managed in full: `up`, `halt`, `provision`, `ssh` and the web UI use the guest agent, which
talks to the daemon over the channel Incus gives every machine, not over a network. The proxy rides on the same channel.

| Way out (`egress`) | What the machine can do |
|---|---|
| `transparent` | `peers` only. Make any TCP connection and any DNS request, with no settings; the daemon decides on each. UDP other than DNS and everything else is dropped. |
| `proxy` | Make connections through the proxy (programs that honour `http_proxy` and the like), to the destinations the daemon allows. |
| `none` | Nothing beyond its peers (`peers`), or nothing at all (`alone`). |

`transparent` needs a network card, so it is refused with `alone` (those machines have the proxy), and it is refused, naming
the missing part, on a computer whose kernel can't carry it (see "What keeps the host out").

## Asking for it

In the Vagrantfile, in the `incus` provider block:

```ruby
config.vm.define "build" do |m|
  m.vm.provider :incus do |i|
    i.isolation = :alone                      # :none (the default), :peers or :alone
    i.peer_network = :filtered                # :peers only: :filtered (the default), :routed or :open; see "What the machines can do to each other"
    i.egress = :proxy                         # :transparent (the default of :peers), :proxy (the default of :alone) or :none
    i.egress_allow "pypi.org", ports: [443]   # see "Rules"
    i.egress_allow "*.debian.org", ports: [80, 443]
    i.egress_deny "ads.example.com"
    i.egress_ask = true                         # false: nobody is asked, what no rule allows is refused
    i.egress_proxy_port = 3128                # the proxy's port on the machine's loopback (the default); only for :proxy
    i.egress_bytes_per_second = 1_048_576     # hold the machine to 1 MiB/s through the host, each way (see "Limits and the audit")
  end
end
```

`egress_allow` and `egress_deny` take a destination (a name, `*.name`, `**.name`, an address, a CIDR or `*`; see "Rules") and these options:
`ports:`, `protocol:` (`:tls`, `:http`, `:ssh`, `:any`), `ech:` (`:allow`), `methods:`, `path_prefixes:`, `during: :provision`,
`expires_in:` (seconds) and `until_stop: true`. Through the API they are the `egress` object of a machine:
`{"isolation": "alone", "via": "proxy", "allow": [{"host": "pypi.org", "ports": [443]}]}` (and `"bytes_per_second"`, and `"peer_network"` for `peers`). A machine with `peers` and no `egress`
setting has `transparent`; `wei egress status` says which way out each machine has and whether it is the default.

A change of isolation or of the way out takes effect at the next `up` that restarts the machine (`halt`, then `up`, or
`reload`): the machine is reported as outdated until then. The rules of the Vagrantfile take effect when it is applied.

What is refused, naming the field: a way out for a machine that is not isolated, `:transparent` with `:alone`, a proxy port
with `:transparent`, a way out that the daemon's configuration does not allow or this computer can't carry, a destination that
can never be reached (below), `peer_network` without `peers`, `peer_network: routed` on a computer that can't route between the machines (the refusal names the missing part: the firewall program's right to write the bridge's forwarding setting, a kernel part, or an Incus without the API extension `instance_nic_bridged_port_isolation`), `peer_network: open` when the daemon's configuration forbids it, two levels in one environment, a port that is not a number from 1 to 65535, and a rule outside what the daemon's configuration
lets anybody allow ([configuration.md](configuration.md#egress)).

## The transparent way out

The machine has an address on its environment's network, a default route to the gateway (the host's address there,
`10.99.N.1`) and, when its agent is current, the agent's own resolver (`127.0.0.57`) as its resolver, which asks the daemon for every
name that is not in the environment ([The machine's names](#the-machines-names)); an older agent has the gateway as its resolver. Its programs do
nothing special: they look a name up and connect, as on any network.

- **Connections.** The host's firewall redirects every TCP connection from the network to anything but the network itself to
  the daemon. The daemon reads where the connection was going, finds the machine by its address, and runs the same decision as
  for the proxy: what is never reachable, the daemon's cap, the rules, the question to a person, then the connection to the
  destination and the restrictions on what it carries. A connection that waits for a person is **accepted and held** (the
  program sees a slow connect); a denied one is **reset**.
- **Names (R3).** All DNS requests, to the machine's resolver, to the gateway or to any other server (`8.8.8.8` too), UDP or TCP, are answered by the daemon
  alone (by the agent's resolver, which asks it, or, for a program that goes to the gateway or another server, by the gateway's own DNS: the same judgement). A name that a rule allows is looked up on the host (A and AAAA; CNAMEs are followed and the answer is flattened under
  the name asked) and the answer goes into the machine's list of recent lookups, which names the connections to those addresses
  afterwards. A name that no rule covers raises a question about the **name**, and the answer waits for a person (up to the hold
  time; the program's resolver retries meanwhile); a name that is denied is `NXDOMAIN`. A rule for a name allows the lookup
  whatever ports it lists, and a deny rule that lists a port does not stop the lookup. Addresses that are never reachable are
  never given. Other types than A, AAAA (and empty answers to HTTPS, SVCB and CNAME) are refused, and a machine may ask 50 times
  a second (100 at once). A flood (1000 refused in 10 seconds) mutes the machine's lookups for a minute; the log has a `limit` line.
- **Everything else is dropped.** UDP other than DNS (QUIC falls back to TCP), ICMP, other protocols, and any packet to the
  gateway but on its two ports.
- **Source binding.** Every machine's card has a fixed MAC address and an address, and the firewall drops packets to the
  gateway whose MAC and address are not a pair that the daemon gave a machine. A machine that takes a peer's address gets
  nothing, so it can't use the peer's approvals. With the default `peer_network: filtered` a machine can't take a peer's MAC address
  or IP address either (the next section says what it can do); with `peer_network: open` it can, and is then not told apart from
  that peer.

What it can't tell you: **which program** made a connection. The question shows the machine, the destination and, for an
address, the names the machine looked up; the proxy can say more because its agent is in the machine (the program, as the
machine reports it). A program that connects to an address it was handed (no lookup) is asked about as an address.

A machine whose agent is older than this feature can't set its route and resolver: its `wei egress` state is `down`
(`update the agent`), and it has no way out (never an open one). `wei up` updates the agent.


## What the machine sees with the proxy

When the proxy is on, the guest agent listens on `127.0.0.1` and `[::1]` at the proxy port, and writes the settings that make
the machine's programs use it, marking each as its own so that it can take them out again:

- `/etc/environment` and `/etc/profile.d/wei-egress.sh`: `http_proxy`, `https_proxy`, `no_proxy` and the capitalised forms;
- the services of systemd: `DefaultEnvironment` in `system.conf.d` and `user.conf.d`;
- apt (`/etc/apt/apt.conf.d/99wei-egress`) and dnf (one line in `[main]` of `dnf.conf`).

A file of that name that is somebody else's is left alone, and the status says so. A proxy setting of the machine's own is
not overridden. When the machine leaves proxy mode, or is stopped for good, the agent puts everything back. Programs that
ignore proxy settings can't reach anything: that is the point, and also the limit of this way out (see "What it does not do").

### SSH, git and other programs that are not HTTP

The proxy port speaks two protocols, told apart by the first byte of a connection: HTTP (`CONNECT` and plain requests) and
**SOCKS5** (RFC 1928; `CONNECT` only, with no authentication). A SOCKS5 request asks the host for exactly what a `CONNECT` does,
so the same rules, questions, SSH banner check (an SSH server on port 22 must say `SSH-`) and refusals apply. `BIND` and `UDP
ASSOCIATE` are answered "command not supported": nothing but TCP leaves the machine. A refusal comes as the SOCKS reply code
that fits (`2` connection not allowed for a rule or a person's no, `3` network unreachable when the host is not attached, `4`
host unreachable, `6` TTL expired for an unanswered question, `1` for a limit or a request that is not valid, `7` and `8` for
a command or an address type it does not carry).

```
ALL_PROXY=socks5h://127.0.0.1:3128 curl https://example.org/       # socks5h: the host looks the name up
```

For `ssh` there is also a command in the agent, `wei-agent connect HOST PORT`, that connects its standard input and output to a
destination through the proxy, for `ProxyCommand`:

```
# ~/.ssh/config in the machine
Host git.example.org
    ProxyCommand /usr/local/lib/wei/wei-agent connect %h %p
```

`git clone git@git.example.org:team/repo.git` then asks the host for `git.example.org:22` like any connection: with no rule, a
question waits for a person (`wei egress pending`). The command looks for the proxy at `127.0.0.1:3128` (or the loopback
address in `https_proxy`, `all_proxy` or `http_proxy`, or `--proxy HOST:PORT`) and, when the host refuses, says why on its
standard error and exits with 1. It takes only a destination, never a proxy that is not on the machine's own loopback.

### A Windows machine

The agent of a Windows machine runs the same proxy, on `127.0.0.1` and `[::1]`, and points the machine at it in three places
(see also [windows.md](windows.md#isolation-and-the-proxy)):

- **WinHTTP**, the machine's own (services, .NET, Windows Update, `netsh winhttp show proxy`), set with the system's
  `WinHttpSetDefaultProxyConfiguration`;
- **WinINet**, which Edge, Chrome and most programs ask for "the system's proxy": `ProxyEnable`, `ProxyServer` and
  `ProxyOverride` (and, where the profile has one, the connection settings with "detect automatically" and the script address
  turned off) in the registry of **every** user profile: the people signed in now, the ones signed out, the SYSTEM account's,
  and the Default profile that new users are made from;
- **`HTTP_PROXY`, `HTTPS_PROXY` and `NO_PROXY`** in the machine's environment, for Go, Python, Node, curl, git and the like.

Before the first change to each of these the agent saves what was there (or that nothing was) in its state folder, and puts it
back exactly when the machine leaves proxy mode and when the agent is uninstalled (`wei-agent uninstall`). A setting that a
person changed after the agent wrote it is left as they made it. A restart or an update of the agent changes nothing again. Unlike on Linux, a proxy that the machine already had in these places
is replaced while the machine is in proxy mode (it could only point at something the isolated machine can't reach) and put
back afterwards.
Services that were already running keep the environment they started with until they are restarted, and programs started by an
already running desktop shell get the new environment at the next sign-in; the registry settings (WinHTTP, WinINet) are read
fresh. The program shown with each question (`curl.exe`, pid 4120, user `WIN\vagrant`) is read from the machine's table
of TCP connections, and is the machine's word.

The proxy takes `CONNECT host:port` (TLS and anything else) and plain HTTP requests with the whole address. A refusal is an
HTTP answer the program can read:

| Status | `X-Wei-Egress` | Meaning |
|---|---|---|
| 403 | `denied` | A rule, the daemon's configuration, or a person said no. The body says which. |
| 403 | `refused` | The destination is never reachable (below). |
| 429 | `limit` | Too many connections or too many questions at once. |
| 502 | `unreachable` | The host could not connect, or could not find the name. |
| 503 | `away` | The daemon is not attached to this machine (it is starting, or restarting). Try again. |
| 503 | `inspection_down` | A rule inspects this connection and the environment's certificate manager (the `certs` plugin) is not running: nothing was sent to the server, and nothing is carried uninspected. The body names the plugin and its state. Try again when it runs ([below](#when-the-certificate-manager-is-not-running)). |
| 503 | `client_cert_missing` | The rule that let this request through names a client certificate that is not imported (a Vagrantfile may name one before it is). Nothing was sent to the server. Import it ([below](#client-certificates)). |
| 504 | `timeout` | Nobody answered the question in time. |
| 400 | `bad` | The request is not one the proxy takes. |

## Who decides

A **person** decides what a machine may reach. The daemon never takes a decision from a machine, from a program in it or
from an MCP token: the calls that change what machines may reach are refused with `insecure_origin` over plain `http` from
another computer, as secrets are, and are only on the daemon's socket and its web address, which a guest can't reach.

The first time a machine asks for a destination that no rule covers, the connection **waits**, and a question is raised: one
question for any number of connections to the same destination and port, from any of the environment's machines. It names
the destination, the port, the machine and the program that asked, as the machine reports them (the machine can lie about the
program, so it is shown and never used to decide). When the destination is a bare address, the question also lists the names
the host looked up for that machine lately, so that you can allow `pypi.org` and not an address that changes. With the
transparent way out, a question about a bare address also shows the name that the machine's own TLS hello (its SNI) or HTTP
`Host` claims, when it sends one in the moment the host waits for it (1.5 seconds): the machine says it, so it is shown as the
machine's word and is never used to decide. The answer is for the address and the port, and a rule for the claimed name does not
cover the address. A program that waits for the server to speak first (SSH) is asked by its address alone. With the proxy, a
`CONNECT` to a bare address can't be looked into: the program sends nothing before the proxy answers. The
connection waits for `egress.hold_seconds` (two minutes); when nobody answers, the program gets a 504, the question stays
listed as expired, and the next try raises a new one.

```
wei egress pending            # the questions that wait (--watch goes on listing)
wei egress allow p_12         # allow the question, for the machine that asked (--scope once|machine|environment)
wei egress deny p_12 --scope once
wei egress allow pypi.org --port 443 --machine build     # a rule with no question
wei egress rules              # the rules of the environment; rm removes yours
wei egress forget             # removes every rule that a person made in the environment (the Vagrantfile's stay)
wei egress log -f             # what happened (-f goes on showing what comes)
```

The answer is one of: allow or deny, for **once** (a few minutes, `egress.once_seconds`; a deny is remembered for one
minute), for the **machine**, or for the **environment** (a rule that every machine of the environment has). Anyone may change
the rule that goes with the answer (the host, the ports, the restrictions below) before saving it. Two windows that answer
the same question differently: the first answer stands and the second is told which it was (`already_decided`, with the answer that stands).
When several machines asked the same question, "only this machine" (`--scope machine --machine NAME`) names the one the rule is for. A machine that is
denied five times in a row is **muted**: its new questions are refused at once, without disturbing you, for ten minutes or
until `wei egress unmute`.

## Rules

A rule has an action (`allow` or `deny`), a destination, optional ports (none means every port), and optional restrictions.
A name matches that name; `*.example.org` matches **one label** under it (`archive.example.org`, as a wildcard of a TLS
certificate does), and not `a.b.example.org` or the bare `example.org`; `**.example.org` matches **any name under it, at any
depth** (`archive.example.org` and `a.b.example.org`), and not the bare name; an address or CIDR matches addresses; `*` matches
every public destination. A `*` anywhere else (`a*.example.org`, `*example.org`, `x.*.org`, `***.org`, `**`, `**.`) is refused,
naming the field. `deny` beats `allow`; the more specific rule wins between rules of the same action (the rule that is named in
the audit and counted): an address, then a name, then a CIDR (the longer prefix first), then `*.name`, then `**.name` (a longer
suffix first within each), then `*`. In the web UI's dialog that adds a rule, `:*` after the destination says any port, as no port
does (`**.example.org:*`, `*:*`); in a Vagrantfile and the API, no ports (`ports: []`) is every port. A rule is for one machine or for the environment. The order is: what is never reachable, the daemon's cap, deny
rules, allow rules, the question.

A rule for a name also covers a bare address that the machine looked up that name for, as long as the lookup is recent, so
that a program that connects to an address it got from a name is covered by the rule for the name.

### Never reachable

Whatever any rule, setting or answer says, a connection is refused, with no question, to:

- loopback, link-local (including the cloud metadata address `169.254.169.254`), private, shared (`100.64.0.0/10`),
  multicast, reserved, documentation, benchmarking and unspecified addresses, in IPv4 and IPv6, and the IPv4 addresses
  inside IPv6 forms (`::ffff:10.0.0.1`, 6to4, NAT64, Teredo);
- every address of the computer the daemon runs on, and of the networks it has;
- the daemon's own endpoints and Incus's;
- the names `localhost`, and names under `.local`, `.internal`, `.lan`, `.home.arpa` and `.localhost`;
- a name that resolves to any of those: the check is made on each address, at the moment of connecting, so a name that
  changes its answer is no way round it (and a name with some public and some private answers is dialed on the public ones
  only).

A rule that would allow one of them is refused when it is made, with the code `egress_refused_destination`. No setting
of the daemon makes the set smaller; the configuration can only make what is allowed smaller still.

### Access restrictions

A rule can say more than where. The restrictions are checked by the daemon on the bytes of the connection, where the machine
can't change them:

| Restriction | What it does |
|---|---|
| `protocol` | The connection must carry what the port says: TLS on 443 (the ClientHello is read and must be well formed), SSH on 22 (the server's banner), plain HTTP on 80, or what the rule names. A connection that carries something else is closed. `any` lifts it. |
| The server name | For a rule about a name, the server name in the TLS hello (SNI), or the `Host` of plain HTTP, must be the approved name. A hello that hides the name (ECH) is closed unless the rule says `ech: allow`. |
| `methods`, `path_prefixes` | Plain HTTP, or HTTPS with `inspect` (below): the request's method and path are checked against the lists; a path with `..`, an encoded dot or slash, a backslash or a control byte is never under any prefix. Plain HTTP carries one request per connection; an inspected connection judges every request. A refusal is a 403 answer. |
| `inspect` | HTTPS only: the host ends the TLS connection itself and judges each request (see "Looking inside HTTPS"). |
| headers added | Plain HTTP or inspected HTTPS only: the host adds a header, such as `Authorization`, to the requests of the rule (see "Headers the host adds"). |
| `during: provision` | The rule applies only while the machine is being provisioned. |
| `expires_in`, `until_stop` | The rule ends after that many seconds, or when the machine stops (or when the daemon restarts). |

The audit says what a restriction closed (`wei egress log`).

### Rules of the Vagrantfile

The `egress_allow` and `egress_deny` lines of a Vagrantfile are rules too, and are shown as the Vagrantfile's: change them in
the Vagrantfile (a person can't delete them; the API says `rule_from_vagrantfile`). Only a Vagrantfile makes such rules: the
destinations typed in the web UI's launch dialog for a machine launched from a box (which has no Vagrantfile) are **your own rules**
for that machine, as if you had added them one by one: they show as *You*, can be edited and deleted, and `egress.spec_rules` does
not apply to them (the cap still does). A machine launched before that change has them as the Vagrantfile's: run
`wei egress adopt --environment NAME` once to make them yours. A deny rule always holds. What an allow
rule does is the daemon's setting `egress.spec_rules`: `honor` (the default) puts them in force within the cap, `propose`
lists them as proposals until a person runs `wei egress adopt`, `ignore` does not use them. A rule outside the cap is refused
when the Vagrantfile is applied, naming the line.

A Vagrantfile rule may say `inspect: true` (`i.egress_allow "api.example.org", inspect: true, methods: ["GET"]`): inspection
only narrows what an allow already does, and the project already decides which machines exist. It can't carry a header to
add: a Vagrantfile is kept in version control and read by everyone who can see the project, so a key such as `credentials:`,
`headers:` or `token:` is refused, naming it. Add the header yourself (see below).

## Looking inside HTTPS

By default the host never reads an encrypted connection: it checks the name in the hello and carries the bytes. A rule with
`inspect: true` (`wei egress allow api.example.org --inspect --method GET --path /v1/`) opts one destination in to more:

Inspection runs on the environment's **certificate manager**, the [`certs` plugin](plugins.md): turn it on first (`wei plugin enable certs`).
A rule with `inspect` is refused while it is off, naming the field (`/inspect`, code `plugin_off`; in a Vagrantfile, the line's `inspect`), and the
refusal says how to turn it on: `wei plugin enable certs` shows what the plugin requires and asks you to accept it, and the web UI's rule form
has a **Turn on certs** button at the refusal that opens the same dialog (you read the manifest and accept it; nothing is turned on for you).
Turning certs on **never makes or proposes a rule that inspects**: add the rule again afterwards.

1. The plugin keeps **two certificate authorities for the environment**, so that what HTTPS inspection signs can never speak for the
   environment's own names ([The two authorities](#the-two-authorities)). The one for inspection is the **inspection CA**: a root (ECDSA
   P-256, valid 5 years, renewed when under 30 days are left) and an issuer under it (90 days) that may sign only for names that are **not**
   in the environment's own zone (`<environment>.wei.internal`) and not in the peers' range, so that it can never speak for the environment's
   machines (they have their own, under the **environment CA**, constrained to the zone:
   [Certificates for the machines](#certificates-for-the-machines)). The keys are in the plugin's volume
   and never leave it: the daemon does not hold them, and neither does a machine. Another environment's CA is refused for this one.
2. While some rule of the environment inspects, the **agent of each of its machines puts the inspection CA's root certificate in the machine's
   trust store** (`wei-egress-<tag>` under `/usr/local/share/ca-certificates` and `update-ca-certificates` on Debian, Ubuntu and
   Alpine; `/etc/pki/ca-trust/source/anchors` and `update-ca-trust extract` on Fedora and RHEL; the Arch and SUSE equivalents;
   the Windows machine's Trusted Root store). When no rule of the environment inspects, or the machine leaves isolation, or
   the environment is removed, the agent takes it out again. `wei egress` says whether a machine has it
   (`HTTPS inspection: on`). The environment CA is a separate certificate with a file of its own (`wei-env-<tag>`) that stays while the plugin is
   on: taking the inspection CA out leaves it.
3. For each connection the host ends the machine's TLS with a short-lived certificate for the one name that was asked for (the
   plugin signs it, for a key the daemon made; the server name in the hello is still checked first, as always), reads each HTTP/1.1
   request, and judges **each request on the connection**: its method, its path and its `Host` (which must be the name of the
   connection, or the host answers 421). What it lets through it writes again itself, to the real server, over a TLS connection of
   its own that **verifies the server** (see "What the environment trusts of servers"). A server that does not verify gets nothing:
   the machine is answered 502 and told why.

What the machine sees: the certificate the plugin's CA made (valid 24 hours; the daemon keeps the ones it made, at most 512, and
asks again at half their life). A program that uses the system's trust store works unchanged (curl, apt, pip, Go and .NET programs,
browsers that use the system's store). Programs with a store of their own are looked after by the agent, as far as it can, and it
**says what it did**: `wei egress` (and the machine's page in the web UI) lists the targets, each `covered`, `not covered` or
`unknown`, with a short reason. On Linux the agent writes a bundle (`/usr/local/share/wei-egress/ca-bundle.pem`, the system's store
plus the root) and the variables that name them (`NODE_EXTRA_CA_CERTS`, `REQUESTS_CA_BUNDLE`; a variable that is already set is left alone), in
`/etc/profile.d/wei-egress-ca.sh` and in `/etc/environment`, and puts the root in Java's `cacerts` when `keytool` is there. The files and the
variables cover **every** CA the machine holds (both authorities, as they come and go). Firefox's
own store and any program that pins a certificate are listed as not covered; `wei egress ca --pem` prints the inspection CA's certificate for
them.
That report is data the agent made, shown to you as text: the host never takes a path or a command from it. A Windows agent reports
only (it has not been run on a real Windows). Only HTTP/1.1 is offered inside: a client that insists on HTTP/2 or on a version of TLS
older than 1.2 fails its handshake (the audit log says why). A response with status 101 (a WebSocket) is carried on without being
read afterwards; what was judged is the request that asked for it.

A machine whose agent has no `egress-ca/1` (an agent older than this) can't trust the inspection CA: connections that a rule inspects are
**refused**, never carried uninspected, and `wei egress` says to update the agent. The same when a machine's system has no
`update-ca-certificates` or `update-ca-trust`. Rotating the inspection CA (`wei egress ca rotate` or `wei certs ca rotate inspection`, or the
Certificates section of the web UI) makes a new one: the machines get it, the daemon forgets the leaves it holds, and the old one stops being
trusted. A connection that was made under a rule keeps the rule it was made under until it ends.

### The two authorities

The certificate manager keeps **two roots** for an environment, each limited by the **X.509 name constraints of the root itself** and checked
again by the plugin when it issues. `wei certs ca` shows both, and the Certificates section of the web UI has a card for each, with its limits,
its issuer, a download of the root (public) and a button to make it again.

| | Environment CA | Inspection CA |
|---|---|---|
| What it signs | the environment's own names: Gossip's certificate and the machines' certificates | the certificates that HTTPS inspection shows the machines, for names outside the zone |
| Name constraints (root and issuer) | **permitted**: the zone `<environment>.wei.internal` and the peers' range `10.99.N.0/24`, and nothing else | **excluded**: that zone and that range; every other name is allowed |
| Who trusts it | **every machine of the environment** that has the guest agent, isolated or not, in its system trust store, **while the certs plugin is on** (kept while it is down; removed when it is turned off or removed) | the machines that a rule of the environment inspects for, **only while** some rule inspects |
| Made again with | `wei certs ca rotate environment` | `wei certs ca rotate inspection` (or `wei egress ca rotate`) |
| Certificate to download | `wei certs ca --environment --pem` | `wei certs ca --inspection --pem` (or `wei egress ca --pem`) |

So Gossip's repository at `https://gossip.<environment>.wei.internal:8418/` works in a machine with no step by the person: the machine already
trusts the environment CA, which signed Gossip's certificate. Nobody has to turn inspection on, and a machine that holds the environment CA but not
the inspection CA can't be shown a certificate for an outside site that would verify.

**What guards the zone.** Three things, from the strongest outward:

1. The plugin **refuses to issue** a name outside the zone from the environment CA, naming the field (`names/N`, or `csr/dns_names/N`): not for a
   machine's request, not for a person's issue, not for a plugin's service certificate.
2. The **roots carry the constraints** (critical), and so does the issuer under each. A program that checks them (Go and OpenSSL do, and they are
   tested here) rejects a certificate the environment CA's issuer should never have signed, and one that the inspection CA signed for a name in the
   zone. The checks run the other way too: a certificate signed by the inspection CA does not verify against the environment CA.
3. The two roots are **different keys**: leaking or making one again does not touch the other.

**A client may ignore constraints on a trust anchor.** Go and OpenSSL apply a root's name constraints; some clients and libraries are known not to,
and **Firefox/NSS, Java's PKIX, Windows' CryptoAPI, Apple's Security framework and BoringSSL were not checked here**. For a program like that the
guarantee is the plugin's refusal at issuance (point 1), not the root's constraints. This is why the environment CA, which the machines trust
for everything, only ever gets certificates for names that are the environment's own, and why the inspection CA, which signs for the outside world,
is trusted only while a person has turned inspection on.

**Rotating** either root makes a new key and certificate and puts it in the machines (the old one is taken out). Rotating the **environment CA** also
**revokes every certificate it signed**, marking each *rotated*: a machine's agent sees that at its next look (within 30 seconds), makes the
certificate again with a new key, and runs the reload command, so a server reads the new one with no action of yours; a certificate that a person
issued with `wei certs issue` has to be issued again. Gossip's certificate is made again by the Gossip plugin, which the daemon asks to at once. Rotating the **inspection CA** touches
nothing of the machines' own names.

**Every machine with the guest agent** gets the environment CA, with no rule and no setup step: an isolated machine, one with no way out
(`via none`), and an ordinary machine that is not isolated (its own network, its own way out) alike. It is put in when the machine runs and the
plugin is on, replaced in place when the CA is rotated, kept while the plugin is down, and taken out when the plugin is turned off or removed or
the machine is destroyed. A machine whose agent is too old for it (`egress-env-ca/1`) is told so, and gets it when the agent is updated
(`wei update-agent`); the plugin's own container is never given it. Only the **inspection CA** is limited to machines whose traffic goes through the
host and is inspected. What a machine holds is in the `environment_trust` of `GET .../machines/{machine}/egress`, and the certs plugin's health check
*trust* covers every machine with a certificate, isolated or not.

**An environment made before this split** (a development install, not a release) had one root that both signed inspection and, through a second
issuer, the machines' names. The plugin's file `ca.json` is of the earlier shape, and it is **made again** the next time the plugin is asked:
both roots are made new, every certificate on record is revoked and marked rotated (the agents make theirs again), and the grants and the policy
are kept. The old root is taken out of the machines when the new ones go in.

### The certificate manager

`wei certs` (the **Certificates** section of the environment's page in the web UI) is the plugin as a person sees it:

```
wei certs                                  # the plugin, the two authorities, what is trusted, the requests that wait
wei certs ca [--environment|--inspection] [--pem]   # one authority: its limits, its issuer; --pem prints its root certificate (public)
wei certs ca rotate environment|inspection      # makes that authority and its issuer again (a person)
wei certs issued [--kind inspection|ca|trust|internal|grant] [--name N] [--since 24h]
wei certs trust                            # anchors and pins
wei certs trust anchor ca.pem --host intranet.example --note "the company CA"
wei certs trust pin api.example.org --spki-sha256 HEX
wei certs trust remove ID
wei certs requests                         # what connections that failed asked to trust
wei certs requests trust ID | dismiss ID
wei certs grants | grant MACHINE [NAMES...] | issue MACHINE | list | revoke SERIAL | policy [DAYS]   # the machines' own certificates, below
```
**The issuance log** says which names the plugin made a certificate for (inspection leaves, once for a name and a day, with the
machine that asked and when the certificate ends), when the authority was made or rotated, and every change of the trust, each with who
caused it (`egress` for a leaf, `person`, or `plugin` for a renewal). It never holds a key, a certificate or a request. It is in the plugin's volume, newest last, and
keeps the last 5000 lines once it passes 4 MiB.

### Certificates for the machines

The same plugin can give **the machines their own certificates**, for names they own, so that `web` can serve HTTPS to `db` with a
certificate that `db` trusts, with no `-k` and no pinning. It is the **environment CA**'s work ([The two authorities](#the-two-authorities)): an
internal issuer under the environment root, which every machine with the guest agent trusts while the plugin is on.

**The names.** The environment has a zone, `<environment>.wei.internal` (the environment's name in lower case; no setting changes it). A machine
owns `<machine>.<zone>` and everything under it (`api.web.<zone>`), and a person may add names to its grant: a label such as `api` is
`api.<zone>`, a name that ends in the zone is taken as it is, and an address of the peers' network (`10.99.N.0/24`) is allowed. Anything else
(a name outside the zone, another environment's zone, a wildcard) is **refused, naming the field**, and so is a name that another machine's grant
holds (`409`, code `cert_name_taken`). A machine whose name is not a plain DNS label (it has an underscore, say, or is longer than 63 characters)
has no name of its own: give it names. The names resolve for the peers: with the transparent way out the host's DNS answers `web.<zone>` with web's
address (and a granted name with the address of the machine whose grant holds it); with the proxy, and with no way out, the guest agent's own
resolver answers the zone, with granted names and subdomains too ([The machine's names](#the-machines-names)), and `no_proxy` has the zone. The
zone is never forwarded to the real DNS and never judged by a rule.

**The issuer can sign nothing else.** The environment root and the internal issuer under it are CA certificates with **name constraints**: DNS names
only in the zone, IP addresses only in the peers' network. A program that trusts the root trusts it for these names and no others; a certificate
for `example.org` signed by it would fail verification, whatever the plugin did, and the plugin refuses to issue one in the first place. The
inspection CA is the mirror: it can sign for any name **except** the zone and the peers' range. Both directions are tested. Leaves are for `serverAuth` (and `clientAuth` when the request asks) and last **7 days by
default**; a person sets the lifetime for the environment, from 1 to 90 days (`wei certs policy 30`, or the Certificates section), and a
request may ask for fewer days, never more. The key of what the plugin issues stays in the plugin's volume; the keys of **machines**
are made in the machine, mode 0600, and are never sent to anyone.

**The proxy keeps out.** The proxy never inspects a name in the zone or an address of the peers' network, and a rule that tries to is refused at
creation, naming `/host`. Peers talk to each other directly.

**A grant is a person's.** A machine has no certificates until a person grants it:

```
wei certs grant web                 # web may hold certificates for web.<zone> and what is under it
wei certs grant web api admin       # and for api.<zone> and admin.<zone>
wei certs grant web --revoke        # takes the grant away, and revokes every certificate web holds
wei certs grants                    # the grants, and what the Vagrantfiles ask for
```

A Vagrantfile can only **propose**: `w.certificates = true` (the machine's own names), `w.certificates = "api"` or `["api", "admin"]` in the
provider block asks for those names too. Nothing is granted: the request shows in `wei certs grants`, in the Certificates section and in the
machine's page, and a person **adopts** it (`wei certs grant web --adopt`, the **Grant** button) or **declines** it (`--decline`; it is not
asked again until the Vagrantfile asks for something else). A name outside the zone is refused where the Vagrantfile is read, at
`/machines/N/certificates/names/M`. The environment CA is in the trust store of the machines whenever the plugin is on, grant or no grant.

**In the machine.** `wei-agent cert get NAME` (as root) makes a key and a certificate request in the machine, and sends **only the request**
through the plugin's relay. The plugin does not read the names from the request: it takes the machine from the daemon, the names from the grant,
re-parses the request and checks every field (the names, the key, the extensions), and refuses naming the field. The agent checks the answer
(the key must match, the chain must verify) and writes `cert.pem`, `key.pem` (0600), `chain.pem`, `fullchain.pem` and `root.pem` in
`/run/wei-agent/certs/NAME/` (memory, so a reboot starts clean and the agent makes them again). See [guest-agent.md](guest-agent.md#certificates-for-the-machine), and [certificates.md](certificates.md) for how to point nginx, Caddy, Traefik, Node and Go servers at the files. An AI agent can read how the manager stands, and which programs in its machine trust the root, through [three read-only tools](certificates.md#for-an-ai-agent-the-mcp-tools); it can't ask for, hand out or revoke a certificate.

```
wei-agent cert get web --reload 'systemctl reload nginx'
wei-agent cert get api --dir /etc/ssl/api --owner www-data
wei-agent cert list
wei-agent cert rm api
```

The agent renews each certificate after **two thirds of its life**, with a new key, and runs the `--reload` command afterwards (as root,
through `sh -c`, 60 seconds at most, with `WEI_CERT_NAME` and `WEI_CERT_DIR` set). If the plugin is down it changes nothing and tries again;
a failed renewal is retried every 5 minutes, and the old certificate stays in use until it ends.

**Revoking.** A person revokes one certificate (`wei certs revoke SERIAL`, **Revoke** in the web UI) or a machine's whole grant. There is **no
revocation list or OCSP** for other programs to read: certificates are short-lived instead. The plugin keeps the revoked serials for a day, the
agent asks every 30 seconds, and when its certificate is revoked, or the grant is gone, it removes the files and its record. It does not make a
new certificate by itself and does not run the reload hook (a revoked certificate stays in a running server's memory until the server is
reloaded, so reload it yourself); a person grants again and `cert get` makes a new one. Narrowing a grant revokes the certificates whose names
it no longer covers. **Rotating the environment CA** is different: it revokes what the old root signed and marks it *rotated*, and the agent, whose
machine is still granted, makes the certificate again at once with a new key and runs the reload hook.

**A person can issue too**, for a program that is not the agent: `wei certs issue web --csr web.csr` signs your request (you hold the key and
nothing of it is kept) and `wei certs issue web --out DIR` makes a key as well, **shows it once** (written 0600 into DIR, which must not hold files
of those names) and keeps no copy. The web UI's **Issue a certificate...** does the same and drops the key from the page when you close the dialog.
`wei certs list` shows the certificates that are live, with `--machine`, `--revoked` and `--live`. Every issue, revocation and grant is a line
in the issuance log (kinds `internal` and `grant`; never a key).

**Limits.** A machine that has no isolation (`via none`, or no isolation at all) does not get the root from the daemon, so it must be given it
(`wei certs ca --environment --pem`) to trust the certificates. A machine of a Windows guest does not run `wei-agent cert` (it says so); a person's
issue works for it. The environment CA's root can be downloaded (`wei certs ca --environment --pem`, or the card in the Certificates section) for a
machine that is not isolated or a program with a store of its own; the host's browser has no use for it, since the zone's names are not reachable
from the host.

### What the environment trusts of servers

The host's connection to the real server verifies it against the host's own roots, **plus what the environment trusts through the
plugin**, kept in the plugin's volume:

- an **anchor** is an authority (a certificate, PEM) trusted for some names only (up to 16 each, a name or `*.name` for one label;
  never `*`); at most 32 per environment. It is how a company's own authority is used without trusting it for the whole internet.
- a **pin** is the SHA-256 of a key (`SubjectPublicKeyInfo`) that the server's chain must hold for a name. Any of a name's pins is enough,
  and a name with a pin that is not met is refused before anything is sent to the server (the answer says it is a pin); at most 64.
- a **request** is made when a connection fails because the server's authority is not known: the host remembers what the server showed
  (the certificate, whether it is self-signed, the machines that asked, how many times; at most 16 per environment, kept 24 hours, in
  memory only) and you decide in the tray, `wei certs requests` or the Certificates section. **Trust** makes an anchor for that name only
  (never another); **Dismiss** forgets it (the same failure makes it again). The certificate is the one the host saw: a machine can't send
  one. A mismatch of a pin makes no request: it is not mended by trusting an authority.

Only a person adds, removes or answers. Changes are in the issuance log and in the change log.

### When the certificate manager is not running

Inspection **fails closed**: a connection that a rule inspects is never carried plain, and never with a certificate of another authority.
While the plugin is off, stopped for lack of a running machine, starting or in `error`:

- A name the daemon **already holds a valid certificate for** (one made while the plugin ran, kept in the daemon's memory) is still carried, with
  that certificate: a name that was visited before keeps working. The daemon renews nothing meanwhile, and does not show a certificate that has
  less than two minutes left, so a name is carried for what is left of its day (a certificate lasts 24 hours and is renewed at half of that while
  the plugin runs) and then refused. The cache is dropped when the root changes and when the plugin is turned off.
- Any other name is **refused** with `503` and `X-Wei-Egress: inspection_down` (in the transparent way out, whose connections have no name until
  the hello, the connection is reset), before anything reaches the server. The body names the plugin and its state.
- A plugin that is `starting` or `stopped` is **waited for**, for a connection that the cache does not serve, up to
  [`egress.inspect_wait_seconds`](configuration.md) (30 seconds unless the file says another; 0 refuses at once). A plugin that is `off` or in
  `error` is never waited for. A plugin that is `off` serves nothing from the cache: you turned it off.
- An environment can **opt out** to get strict refusal, the names with a certificate in the cache included: `wei certs outage --strict`
  (`--serve-cached` goes back), or the checkbox in the *HTTPS inspection* card of the Network tab, or `PUT /environments/{env}/egress/inspection`.
  It is a person's choice, kept with the rules, and goes with the environment. It is not a Vagrantfile setting: a project cannot choose it for the host.

Connections that no rule inspects are not affected. For a person it shows as: the machine's inspection state `down` naming the plugin, a line in
the egress audit when the state changes (it says whether the cache is serving), a banner in the tray of the web UI that links to the Certificates
section, and the plugin's own state in `wei plugin status certs`. A plugin that crashes is started again with its data (the same authority); one
that keeps failing is given up on (`error`) until you turn it on again. A machine that trusts the plugin's root keeps trusting it while the plugin
is down, and the daemon verifies the servers of the cached names against the trust (anchors and pins) it last read from the plugin.

### Client certificates

Some servers (a company's API, a registry behind mutual TLS) ask the **client** for a certificate. The host holds one for such a
server, and the machine never has the key:

```
wei certs client import corp --cert corp.pem --key corp-key.pem --env shop     # --key - reads it from standard input
wei certs client                                                               # the list: name, subject, issuer, serial, end, SHA-256, rules, last used
wei egress allow mtls.example.org --inspect --client-cert corp --env shop      # the rule that presents it
wei certs client rm corp [--force]
```

- **What is taken.** A PEM chain: the certificate first, then its intermediates, at most 8 and 24 KiB; and the key as an unencrypted PEM
  (`PRIVATE KEY`, `RSA PRIVATE KEY` or `EC PRIVATE KEY`): ECDSA (P-256, P-384, P-521), RSA of 2048 bits or more, or Ed25519. Each is
  refused naming its field (`/certificate`, `/private_key`, `/name`) when: it is not PEM, the key does not match the certificate, the
  certificate is a CA, has ended, does not allow `clientAuth` (when it lists extended key usages) or digital signatures, or its chain does not
  link. A PKCS#12 file (`.p12`, `.pfx`) and a key with a passphrase are **refused**: convert them first,
  `openssl pkcs12 -in file.p12 -clcerts -nokeys -out cert.pem`, `openssl pkcs12 -in file.p12 -nocerts -nodes -out key.pem` and, for a key
  with a passphrase, `openssl pkey -in key.pem -out key-plain.pem`. At most 32 per environment.
- **Where it is kept.** In the daemon's state directory with the egress secrets (`egress-clientcerts.json`, mode 0600), apart from the
  rules. The key is **write-only**: no API answer, command, event, audit line or message to a machine has it; only the certificate (public)
  can be downloaded (`wei certs client show NAME --pem`, or the Download button). It is never in the plugin's volume, and no machine has
  it. Removing the environment removes its certificates.
- **When it is presented.** Only on the upstream connection of a rule that names it (`client_cert`, on an allow rule that inspects: the
  field is refused on a deny rule or without `inspect`), only when the server asks for a certificate, and even when the server's list of
  accepted authorities does not name ours (many servers send an empty list). A server that does not ask is given none. A machine can't
  choose: it sees only the host's own certificate, and its headers say nothing about this. The upstream connection is made for the first request of a
  connection and reused; a later request on the same connection that a rule with **another** certificate lets through is answered
  `421` (`denied`): open a new connection.
- **A server that says no.** The machine gets `502` with `X-Wei-Egress: unreachable` and a body such as "refusing.example.org did not
  accept the client certificate corp (bad certificate)", and the audit log has a `restrict` line. A server that asks while the rule names none
  says so too ("set client_cert on the rule").
- **Audit.** The first time a certificate is presented to a host on a day (UTC) the audit log has one `client_cert` line (the name and
  the first 16 hex digits of the SHA-256, never the key). Importing and removing are in the change log (`wei changes --kind egress-rule`).
- **A rule that names one that is not imported.** From the API or the command line it is **refused**, naming `/client_cert`
  (`no_such_client_cert`). A Vagrantfile's is kept, as above. Removing a certificate that rules name is refused (`client_cert_in_use`, `409`,
  naming the rules) unless you use `--force`; the rules then stay, marked "not imported".
- **Ending.** A certificate that ends within 14 days is marked in `wei certs client`, in the web UI's list and in the Certificates
  section's warning. Renewal is by importing the new one under another name, naming it in the rules, and removing the old one; there
  is no enrolment (no CSR, no ACME) yet.

In the web UI: the Certificates section of the environment's Network tab has the **Client certificates** card (list, import from two
files or by pasting, remove), and the rule form has a **Client certificate** picker once *Look inside HTTPS* is on.

### Upgrading

An environment that had a CA of its own before the certificate manager (the daemon's `egress-ca.json`) changes at once and cleanly: the
daemon reads the list of machines that had it, removes the file and with it the old key, and the machines get the plugin's root under
the same label in place of the old one, when the plugin is on. Until it is turned on, a rule that already inspects stays in the
spec and is refused as above, and the machines' old CA is taken out.

## Headers the host adds

An allow rule of your own, for plain HTTP (`protocol: http`) or inspected HTTPS (`inspect: true`), may add headers to
the requests it lets through, so that a machine can use a service without holding its key:

```
echo -n "Bearer $TOKEN" | wei egress allow api.example.org --inspect --header-stdin Authorization
wei egress allow api.example.org --inspect --header-from-file Authorization=./token.txt
wei egress rules headers <rule> --header-stdin Authorization     # replace the value
wei egress rules headers <rule> --clear                          # remove the headers
```

The value is write-only: the API and the CLI say only that a header is set; the daemon keeps the value in its state directory
(`egress-secrets.json`, mode 0600), apart from the rules, and it is never in the audit log, an event or a message to a machine. A
header of the same name that the machine sent is taken off first (so is its spelling with underscores), and the host's goes on
instead. The CLI never takes a value as an argument (an argument is visible to every program on the computer); a value typed at
`--header NAME` is read from the terminal without echo. Headers can be set by a person through the API (a signed-in web session over https or loopback, or the Unix socket) or the
command line, and not by an MCP token or a Vagrantfile. The web UI has a form for them too (password boxes, write-only: see [the web UI](web-ui.md#network-access)).

The host adds them only where they can't be sent to a destination other than the rule's: the rule must name a host (a name, `*.name` or `**.name`; never `*`, an address or a network), and a request for another host on the connection is not carried. Take care with
plain HTTP: the header then crosses the internet in the clear. A rule may add up to 8 headers; `Host`, `Content-Length`,
`Transfer-Encoding`, `Connection`, `Upgrade`, `Expect`, `TE`, `Trailer`, `Keep-Alive`, `Content-Encoding` and `Proxy-*` can't be
set. If a rule has lost the value of a header, requests under it are refused (403) rather than sent without it.

## Limits and the audit

The daemon caps what one machine can do to the host: connections at once per machine and in all, and questions waiting per
machine and in all (`egress.limits` in [configuration.md](configuration.md#egress)). A connection over a limit gets a 429.

A **byte rate** holds a machine to a number of bytes a second through the host, **in each direction** (what it downloads and what
it uploads each have a bucket) and **across all its connections**: `egress_bytes_per_second` in the Vagrantfile, `bytes_per_second`
in the machine's `egress` object, or `egress.limits.bytes_per_second` in the daemon's configuration for every machine. When both are
set the lower holds: a spec can lower the daemon's rate and never raise it. It is from 1024 to 1099511627776 (1 TiB/s); 0 or
absent means none, and the spec's field is refused, naming `/egress/bytes_per_second`, for a machine that is not isolated or has
no way out. The rate applies to the proxy, to the transparent way out and to inspected connections (what the host writes to the
machine and to the server). A change takes effect for the connections that are open, at the next write. The host holds the bytes back
a little at a time (a burst of a quarter second, pieces of at most 32 KiB), so a terminal's keystrokes on another connection,
which are not on the same stream of bytes, are not held up behind a download (the terminal of a machine is the agent's own
channel, and is not counted). `wei egress` shows the rate of a machine.

Every question, answer, refusal by a restriction and attach is kept in the audit (`wei egress log`, and the state
directory's `egress-audit.jsonl`); denials are counted per minute and destination, so that a program that retries
in a loop does not fill it. A counted line is written when its minute is over, with the time of its first denial;
`wei egress log -f` asks again for the last two minutes each time, so it shows such a line when it comes, once. The file is
kept at 0600, rotated at 10 MiB, and the last three files are kept (`egress-audit.jsonl`, `.1`, `.2`).

**Changes to the rules are not in this audit.** A rule that a person added, changed or removed (by the CLI, the web UI, the answer to a question), what the Vagrantfile's rules did when they changed (only the difference from last time, one line for each rule that came or went, and a line when `ask: false` changed), `adopt`, `forget`, the CA made again, and the rules that went with a forgotten environment are lines of the daemon's **change log**: `wei changes --kind egress-rule`, and **Activity** in the web UI ([web-ui.md](web-ui.md#activity)). That log is one permanent file in the state directory (`changes.jsonl`, see [configuration.md](configuration.md#the-change-log)), apart from this one, which has the traffic and rotates quickly. A header's value is never in either: only its name.

### Names and the gate

A name that no rule covers is a question of its own kind (`dns`) the first time a machine looks it up: the lookup waits for
a person, so that a name is not told to a machine that may not have it. `egress.dns.gate: connect` in the configuration turns that
off: a lookup of a name that no rule denies is answered (the host still asks no one), and the question comes with the connection
to the address. The default is `strict`. A machine with `ask: false` is refused at the lookup either way.

With `connect`, DNS is a way out, and the log and the budgets say so: a lookup of a name that no rule covers carries a few bytes to whoever runs the
name's zone, and a program that makes a stream of different, long names can send data that way. So each machine has two **budgets a minute** for the
different names that no rule covers: `egress.dns.limits.unmatched_names_per_minute` (120) and, of those, `long_label_names_per_minute` (20: the names with
a label of 40 characters or more). Past one, the lookup is refused (`REFUSED`, with the reason in the extended error) and the log has one `limit`
line a minute with the count (the names are not in it). A name looked up in the last minute is answered again. At the limit a tunnel carries about two
names a second, some 300 bytes a second. The defaults are proposals that were not measured on the traffic of a real development machine (package managers
and CDNs have long labels): change them in the configuration (`-1` turns one off). Under `strict` such a name is a question for a person, and a name that a rule allows is never counted.

The same judgement holds for the lookups of a machine's resolver, whatever the machine's way out: the agent sends the name (and the type) to the daemon over
the channel it keeps open, and the daemon's answer is what a program gets. A name that waits for a person holds the lookup (up to the hold time, `egress.hold_seconds`);
the agent sends nothing in the meantime, and a program that asks again joins the same question. The log has a line for each name that was refused (the name is in it), and
a machine with `via: none` gets `NXDOMAIN` with the reason, which the log names too.

## Peers

All the `peers` machines of an environment share one network. The daemon makes it (a bridge named `iso` and eight hexadecimal
digits, marked as the daemon's own), gives each machine an address in `10.99.N.0/24`, and the guest agent sets that address
and gives the machine the names of the others (`db.<zone>` reaches `db` by name: [The machine's names](#the-machines-names); a machine whose agent is old has them in the hosts file, `/etc/hosts` or `drivers\etc\hosts`). The proxy's settings keep the peers' network and names out of the proxy (`no_proxy`). An address stays
with its machine across restarts. The network goes when the last machine of the environment is destroyed.

The host has one address on this network, `10.99.N.1`, the gateway. Incus serves nothing there (no DHCP, no DNS, no NAT, no
rules of its own), and the host's firewall lets only the cards of the machines reach its two ports (the daemon's, when the
machines have the transparent way out) and drops everything else. A machine of environment A has no path to a machine of
environment B. A network that an earlier version made, with no address, is given the gateway at the next `up`.

What is refused, naming the field:

- `private_network` together with isolation: a private network's bridge has an address on the host, which is a way to
  the host's services. Forwarded ports are fine.

## What the machines can do to each other

On a network that machines share, a machine is a stranger to the others. A machine that was hostile, or only compromised, could say that
it has a peer's IP address, or the gateway's, or act as the network's DHCP server or router, and so make the others send it their traffic.
Isolation from the host and from the internet would not have helped the peers. So **the host holds every machine to its own port**: on the
host's end of each machine's card, before anything reaches the other machines, a firewall chain of the host (`wei-isolate`, the table
`wei_ports`) drops a frame unless:

- its source MAC address is the card's own, and it is IPv4 or ARP (so a machine has no IPv6 on this network, and nothing else);
- an ARP message it carries says the card's own MAC address and the card's own IP address (or nothing yet, `0.0.0.0`);
- an IP packet comes from the card's own address, with the one exception of a DHCP client's first message (from `0.0.0.0`, port 68 to port
  67);
- it is not a DHCP server's reply (UDP from port 67), whatever the address;
- the machine is within the limit of 1000 broadcasts and multicasts a second (a burst of 2000 is let through first), which stops a flood
  of them from slowing the peers down.

**A machine does not read what is sent to a peer.** A network switch sends a frame for an address it does not know to every port, and a machine
that listens for everything reads it; this happens for a peer that is stopped or has been quiet, and after a restart of the host's bridge. So
the host also makes the network a **static switch**: each machine's card is entered in the bridge by hand, on the host's end of that card
(an entry that does not age out and cannot be moved to another port), the bridge's entries are given the longest ageing time the kernel
takes, and the host's end of each card does not take frames for addresses that the bridge does not know. A frame for a peer that is stopped
goes nowhere. What a shared network still shows each machine is what is sent to everyone: broadcast and multicast (ARP requests, name
announcements, DHCP requests), which is what makes it one network.

A peer is still a machine you can reach: it reaches what your machine serves on the network, as peers are meant to, and your machine's own
firewall is yours. What is not changed is the **names**: `db` is still `db`, by the hosts file and by the agent's resolver, which is inside the
machine and is not touched by any of this.

`peer_network` says how much of this a `peers` machine has:

| `peer_network` | What it means |
|---|---|
| `filtered` (the default) | The rules above, and the static switch. |
| `open` | No rule: the machines of the environment can do to each other whatever they can send. **Say it only of an environment whose machines you trust as much as each other**, and only when you must have what filtering costs (below). A machine can then take another's address (and its approvals, with the transparent way out), answer a peer's ARP, redirect its traffic, answer its DHCP request or advertise a router for IPv6. The traffic that is redirected to a machine is read and changed by it. |
| `routed` | Everything `filtered` does, and no machine can reach another without the host: each card's port is isolated from the others' (see the section after this table), and the host routes between the machines with its firewall in the way. Opt-in; it is never the default. |

### Routed peers

With `peer_network: routed` the machines do not share a segment any more. Each card is given the setting `security.port_isolation` (Incus sets
the kernel's `isolated` flag on the card's port on the bridge), and **no frame goes from one machine to another**: not a broadcast, not a
multicast, not a frame for an address the bridge doesn't know, and not an ARP request for a peer, which no peer answers. A machine
has a `/32` address, a route to the host's address on the network (on-link), and the way to the network of its peers through the host. The host
routes between the machines, and its firewall (`wei_isolate`, the chain `forward`) is the one place that decides what crosses: **by default every
machine reaches every port of every other machine, as it did on the segment**, so that what worked keeps working (names, by address and by name,
through the host); the packets that cross are counted in the chain. Which machine may reach which port of another is yours to say
([Between machines](#between-machines)).

What routed peers cost, in what a machine can no longer do on this network:

- Anything that finds its peers by **broadcast or multicast** (mDNS, SSDP, NetBIOS, a service that announces itself, DHCP between machines,
  clusters that discover their members that way): a machine hears none of it from another. A name (`db`, or `db.<zone>`) still resolves, by the
  hosts file and by the agent's resolver, and an address is still an address.
- Protocols **below IP** between machines (LLDP, spanning tree, a bridge or a macvlan in the machine, a guest with a MAC address of its own).
- A **second address on the card**, or an address outside `10.99.N.0/24`.
- **Speed**: every packet to a peer is routed by the host's kernel and goes through the host's firewall, once in each direction. The scenario
  that tests this records the figures (see "Looking at it").
- **Windows**: a firewall rule of the machine that is scoped to the *local subnet* no longer covers its peers, whose addresses are now outside the
  subnet of a `/32` address. Scope such a rule to the network of the environment (`10.99.N.0/24`) instead. (This part is written from what the
  documentation says and has not been run on a Windows machine.)
- The **agent** of a machine must know routed peers (the `net-peers-routed/1` capability). An older agent is not sent what it doesn't know: it keeps
  the ordinary `/24` address of the network, the machine can't reach its peers, and the output of `up` says to update the agent.
- It needs what `filtered` needs, the **forwarding setting of the bridge** that the firewall program turns on (below), and an Incus with the API
  extension `instance_nic_bridged_port_isolation`. Where any is lacking the spec is refused, naming `/egress/peer_network` and the part.

**What it changes on the host.** `wei-isolate` writes one kernel setting for a routed network, `net.ipv4.conf.<the network's bridge>.forwarding`,
for a bridge that wei made: not the host's global `net.ipv4.ip_forward`, and not the `all` or `default` settings (which would apply to every
interface). It puts the rules in the firewall before it turns the setting on, and turns it off before it takes the rules away. Incus writes the
same setting to `0` whenever it sets the network up (the network has `ipv4.routing: false`), so the program looks at it with its other checks and
puts it back. To be allowed to write it, the unit's sandbox is wider than before: `/proc/sys` is writable for the folder of the per-interface
settings and no other (`ProtectKernelTunables=yes` and `ReadWritePaths=/proc/sys/net/ipv4/conf`), and the unit sees the whole of `/proc` (it saw
only the processes). A package that does not have this unit says so in the refusal.

An environment has one level: it is a property of the network, and the machines on it share it. A spec with two levels is refused, and so is
the start of a machine whose level is not that of the running machines of its environment (stop them all, then `up`). Where an
administrator does not want `open` anywhere, `egress.allow_open_peers: false` in the daemon's configuration
([configuration.md](configuration.md#egress)) refuses it, naming the field.

What filtering costs, in what a machine can no longer do on this network:

- Nested virtualization or containers in a machine that bridge their guests onto the network: a guest with a MAC address of its own is not the
  card's, so its frames are dropped. (NAT inside the machine, which Docker's default network does, is fine: the frames have the card's
  address.)
- A machine that holds a second IP address of its own on the network (a virtual IP, VRRP, keepalived, a failover address).
- IPv6 on this network. The machines have only IPv4 between them.
- A DHCP server on a peer: the others would be offered nothing, and the DHCP client of every machine gets no answer from a peer.
- Another MAC address on the card (a bond, a macvlan, a bridge in the machine).

The cost to the machine whose chain isn't there is another: a machine is not started on a network whose filter the host doesn't hold, and a
machine whose port the host has not filtered a moment after it started (the interface appears a few milliseconds after the start, and
the program looks for it) is stopped, with a message that says so. The machine's first milliseconds are not covered (the interface exists a few
milliseconds before the chain is on it, and a machine that is hostile from its first instruction could send a frame in that time); the filter holds from
the moment the chain is in. If the host's kernel lacks the part the filter needs (the ingress hook of nftables'
`netdev` family), `peers` with the default level is refused, naming `/egress/peer_network` and the missing part: say `open`, or use `alone`,
which needs neither.

**What happens to an environment that was made before `peer_network` existed.** Its machines have no level in their record, which reads as
`filtered`, and no host-side name for their card, which the filter needs. The machines are reported as outdated; the next `up` makes them
again (the card gets its name) and restarts them, as it does for any change of isolation. Until then a halted one is not started by anything
else (the refusal says to run `up`), and one that is running is not filtered.

## Between machines

On **routed peers** (`peer_network: routed`) the host sees every packet that goes from one machine to another, so it can decide which machine
reaches which port of which other. On `filtered` and `open` peers the machines share one segment and the host sees none of it: a rule there is refused,
naming `/egress/peer_network`, and never kept and left to do nothing.

An environment is in one of two **modes**:

- `open` (what it is until you change it): every machine reaches every port of every other, as it did before there were rules. **Writing a rule does not
  change the mode.** An allow rule in an open environment has no effect (the list marks it); a deny rule always has.
- `restricted`: only what an allow rule says goes through, between the machines (ping included, DNS names still resolve and a machine still reaches the host's
  gateway for the transparent way out). Restricting is its own act, and the command says what is allowed when you do it.

A rule is `FROM -> TO[:PORTS]`, with machine names (or `*` for every machine of the environment), a protocol in front of the destination (`tcp` is the
default; `udp://`, `icmp://` and `any://` are the others) and ports (`5432`, `5432,5433`, `6000-6010`, or a mix; at most 16 entries; none means every port).
`icmp` is the echo request (the answers, and the errors of a connection, pass with it); `any` is every protocol and port. A **deny rule beats an
allow rule**. A rule is about machines, never about addresses: it follows the machine's name, so a machine that is destroyed and made again under
its name is in the same rules, and another machine that takes its address is not.

```sh
wei peers                                   # the mode, whether the host holds it, and the rules with how many packets each matched
wei peers allow 'web -> db:5432'            # or: wei peers allow web db 5432 (no quoting)
wei peers allow 'web,api -> udp://db:5433'  # one rule for each source
wei peers deny  'scan -> *'
wei peers mode restricted                   # only the allow rules count (and says what that is)
wei peers rules                             # the list with ids;  wei peers rules rm ID
wei peers denied                            # what the host denied lately: from, to, protocol, port, how often
wei peers mode open
```

What a change does:

- It is sent to the host's firewall program **first**, and kept when the program says it holds it: a rule the program refused (`502`,
  `peers_apply_failed`, with its words) is not in the list.
- It **cuts the connections the new rules no longer allow**, and only those: a connection that is still allowed goes on without a hiccup. If the
  host can't cut them now, the new rules hold for new connections and the host tries again every few seconds (`wei peers` says so).
- Rules are kept in the daemon's state (`egress.json`) and sent again when the daemon starts and when a machine starts. At most `egress.peers.max_rules`
  (200) for an environment.
- The mode `restricted` is also **marked on the environment's isolated network** (`user.wei.peer_mode`, which only a network wei made has), so that a
  daemon that has lost its state (the file is gone) finds the environment restricted, with nothing allowed, and not open. You write the allow rules
  again. An environment with no mark and no state is open.
- If something deletes or changes the host's table, the firewall program turns the network's forwarding off, makes the table again and turns it on: a
  gap of a few milliseconds (it reads the kernel's events), where the setting is off and not open.
- A level of the peers' network other than `routed` is refused for an environment that has rules or is restricted, naming `/egress/peer_network`
  (delete the rules and open it first).

Only a person writes rules (the command line at the socket, or a signed-in web session; over plain `http` from another computer it is refused as
the rest of egress is): there is no MCP tool, and a machine has no way to reach it. Every change is a line in `wei changes --kind peer-rule`.

### A Vagrantfile's rules

A Vagrantfile gives the rules between its machines in the provider block, so that no other provider reads them:

```ruby
config.vm.provider "incus" do |i|
  i.isolation    = :peers
  i.peer_network = :routed
  i.peer_default = :deny                 # :allow (the default) or :deny
  i.peer_rules   = [
    "web -> db:5432",                    # the same words as `wei peers allow`
    "api -> udp://db:5433",
    { from: "web", to: "cache", ports: [6379], action: :allow },
    { from: "scan", to: "*", action: :deny },
  ]
end
```

- `peer_default = :deny` makes the environment **restricted** whatever else is said, and a person can't open it from here (`409 mode_from_vagrantfile`):
  open it in the Vagrantfile. The default is the same for every machine of the environment (they share the network); `up` is refused, naming
  `peer_default`, when they differ.
- A rule belongs to the machine whose block lists it (`wei peers` says so) and is replaced as a set at each `up`. The same text in two blocks is one
  rule. A rule of a Vagrantfile is changed in the Vagrantfile (`409 rule_from_vagrantfile` for a delete); a person's own rules sit beside them.
- **Allow rules need `peer_default = :deny`**: otherwise they allow what is already allowed, and `up` is refused naming `peer_default`. A **deny rule
  always holds**, with or without it.
- A name that is not a machine of the Vagrantfile (with `isolation :peers`), an address and a machine to itself are refused, naming the rule. Rules on peers
  that are not routed are refused, naming `peer_rules` (`peer_network_not_routed`).
- `egress.spec_rules` in the daemon's configuration says what the Vagrantfile's **allow** rules do, as for the rules for the internet: `honor` (the default)
  puts them in force, `propose` lists them as held until a person runs `wei egress adopt` (which makes them the person's own: they stay when the
  Vagrantfile drops them), `ignore` does not use them. `peer_default = :deny` and the deny rules hold under all three, because they only narrow what the
  machines may do.

### What was denied

`wei peers denied` lists what the host denied between the machines lately: who tried to reach whom, on which port, how many times the host listed it
and when it last did. The host keeps each connection in its list for ten minutes after the last time, and lists at most a few hundred a second: the
**count is how often it was listed**, and `wei peers` has the exact number of packets that the end of the rules dropped. When a machine scans many
ports the list fills (`wei peers denied` says so) and the rest is dropped without being listed; the rules hold all the same. The audit
(`wei egress log`, kind `peer_deny`) has one line for each sender, receiver, protocol, port and minute. The daemon reads the host's own list: it never
reads a packet of a machine's.

What a machine that is denied sees: a **TCP** connection is refused at once (`Connection refused`, a reset from the host, at most 20 a second for the
environment), so a program fails fast instead of waiting for its timeout. Everything else (UDP, ICMP) is **dropped**: there is no answer, and the
program waits. The host could answer these with an ICMP error, but it sends a redirect to the sender first for a packet that it forwards back out of the
same bridge, and the two share one rate limit, so the error would not arrive; wei does not change the host's `send_redirects` setting, which is not
its own.

**What this does not do yet.** The web UI has no block for it, and no question goes to a person for a denied connection (it is dropped or refused, and
shows in the list). Windows machines on routed peers have not been run.

## The machine's names

Every running machine whose agent is current has a **resolver** in its guest agent (a Windows machine only when it is isolated: see the last rows of the table): a small DNS server on `127.0.0.57` (port 53, UDP and
TCP) that answers the names of the environment's zone from records the daemon sends it, and nothing else. It is the machine's own: only the machine
can ask it, and a name is never looked up outside. The records are the machines the asking machine can reach: the other `peers` machines for a
`peers` machine, the other machines that are not isolated for one that is not, nothing for an `alone` machine. A machine on another network, or in
another environment, is a name that does not exist. `wei egress status` and the machine's page show its resolver: whether the machine's own resolution
reaches it, how it was pointed there, the generation of the records and what it answered.

| The machine | How it reaches the resolver | Its other names |
| --- | --- | --- |
| `peers` or `alone`, with `via: none` or `via: proxy` | `/etc/resolv.conf` is the agent's: `nameserver 127.0.0.57`, `search <zone>`, `options ndots:3` (with systemd-resolved, a drop-in that routes everything to the agent; your own file is saved and put back when the resolver is taken away) | With `via: proxy`: asked of the daemon, which judges them by the rules as it does for the transparent way out (an allowed name gets its addresses, a denied one `NXDOMAIN`, an unknown one is a question to a person under `ask`). With `via: none`: `NXDOMAIN` at once, with an extended error (RFC 8914) that says there is no way out, and a line in the log that names the name. When the daemon is not attached (it restarts, the channel is down): `SERVFAIL` with an extended error that says so, after a second's wait; the machine's state is `away` until it is back. |
| `peers` with the transparent way out | `/etc/resolv.conf` is the agent's, as above (a machine with an older agent has the gateway, which answers as before) | The same: asked of the daemon, which judges them |
| Not isolated (`isolation: none`) | systemd-resolved 258 or later: a file in `/etc/systemd/dns-delegate.d/` sends the zone to the agent. systemd-resolved 255 to 257 (Debian 13, Ubuntu 24.04): an interface of the agent's own, `weidns0`, see below. Anything else (older resolved, NetworkManager, a resolv.conf that is yours, or a `weidns0` the agent can't use): the machines' short names in `/etc/hosts`, in a block the agent marks | The machine's own DNS, untouched |
| Windows, `peers` or `alone` | The DNS server of the machine's network interface (the one the agent manages, with a fixed address) is `127.0.0.57`, set with `netsh`; Windows' DNS Client asks it. The agent flushes the DNS Client's cache when it points the machine and when the records change. The zone is **not** a DNS suffix yet: `db.<zone>` resolves, `db` alone does not (use the full name). When the DNS Client does not reach the resolver, or the machine has no interface the agent manages (`alone`), the names of the machines are lines of `drivers\etc\hosts` in a block the agent marks, short names included, until it does | As for Linux, by the machine's way out (the transparent way out's gateway no longer answers DNS for a Windows machine whose agent is current). **Not run on a real Windows yet** |
| Windows, not isolated | Not yet: it needs a name resolution policy rule (NRPT), which is not built. The machine keeps its own DNS and does not get the names of its peers; its `wei egress status` line says `unsupported` | The machine's own DNS |

Every name the agent sends is a line on its own stream of the channel, and nothing is kept: the agent has no cache of outward answers, so what the rules say now is what the
next lookup gets (the answer's TTL is 60 seconds at most). Identical questions in flight are one question. The agent sends at most 50 questions a second (100 at once), 24 at a time;
what it does not send is dropped (no answer: the program's resolver retries), counted (`wei egress status`) and told to the daemon with the next question. The daemon has a bucket of
its own for each machine, and a name that cannot be looked up (a single label, an underscore, a number as the last label) is `NXDOMAIN` at the agent. A type the daemon does not carry (TXT, MX and the like) is `REFUSED`, and is in the log.

A short name such as `db` resolves on an isolated machine, through the search domain. **The full name always works**: `db.<zone>`, and
`api.web.<zone>` for what is under web's name or in its grant. A dotted short name such as `api.web` is looked up by the machine's own libraries
(glibc tries the search domain first, because of `ndots:3`; systemd-resolved does not), so use the full name in anything that must work everywhere.
Only the types a program needs are answered: `A` and `AAAA` (an empty answer when the machine has no address of that kind), `SOA` of the zone, an empty
`TXT`, `CNAME`, `HTTPS`, `SVCB` and `SRV`; `PTR` of **the address of one of the environment's machines** is answered from the records (`5.4.99.10.in-addr.arpa` is `web.<zone>`, the
machine's own name and not an alias, so that `sshd` and the like log a name), over IPv4 or IPv6, and never leaves the machine; the `PTR` of any other address is a name outside the zone (the daemon carries no `PTR`: it is refused, and the log says so); every other type (`MX`, `NS`, `ANY`, a zone transfer) is
refused. Questions from any address but the machine's own are not answered, so a container with its own network that can reach `127.0.0.57` through
the machine's address gets nothing.

**The interface `weidns0`.** systemd-resolved 255 to 257 can send one domain to one server only through an interface (a server set for all names would be asked
for every name you look up, and answer it). So on a machine that is not isolated the agent makes a **dummy network interface named `weidns0`** with the one address
`198.18.57.1/32` (a range that no network routes), brings it up, and tells resolved that `weidns0`'s server is the agent's resolver for the names under
`wei.internal` and for nothing else, and that it is not a route for other names. It **shows in `ip link` and `resolvectl status`**, with the alias
`wei-agent resolver link`; that alias is how the agent knows the interface is its own. It carries no traffic. The agent removes it with the resolver
(when the machine is isolated, leaves the environment, or the agent's resolver is removed), makes it again within about 30 seconds if something deletes it,
and **never changes an interface of that name that it did not make** (one with no such alias, or that is not a dummy): then the machine has the hosts-file
fallback, and the resolver's state is `fallback` with that reason. The same fallback, with the reason, when the kernel has no `dummy` module, the agent may
not make interfaces (no `CAP_NET_ADMIN`), or `198.18.57.1` is already another interface's address. Machines that run systemd-resolved 258 or later need no
interface (they use the file above), and so do isolated machines.

Programs that have a DNS of their own (DNS over HTTPS, a server written into the program), and containers in the machine, are not covered. Docker's
default bridge network uses `8.8.8.8` for its containers and so does not reach the resolver (Docker's user-defined networks, which Compose makes, and
`--network host` do); the machine's page says so. A machine with systemd-resolved that has a link the agent does not know (a network manager's) keeps
its own resolution, and the state is `fallback`.

**Something else rewrites the files.** DHCP clients, network managers and cloud-init rewrite `/etc/resolv.conf`. The agent watches the files it keeps (with inotify, and looks again
every 30 seconds whatever happens), and when it finds one changed or removed it writes it again and counts it: the counter `displaced` of `wei egress status`, a warning that names the
file, and one line of the log (`attach`). A program that rewrites a file as fast as the agent writes it back is not a loop: the watch starts at most 10 re-checks a minute (the check
every 30 seconds goes on), and the warning says someone is fighting for the file. For an **isolated** machine, where the agent's `resolv.conf` is a plain file, the agent also tells the program that
rewrites it, with a file or a block of its own and nothing else of the machine's:

- **NetworkManager** (when it runs): `/etc/NetworkManager/conf.d/wei-resolver.conf` with `dns=none`, so that it writes no `resolv.conf`; NetworkManager is told to read its files again (`systemctl reload`).
  A link to NetworkManager's own file (`/run/NetworkManager/...`) is replaced by the agent's file, and put back as the link it was.
- **dhcpcd** (when it is installed): one block of three lines at the very start of `/etc/dhcpcd.conf` (`nohook resolv.conf`), and `dhcpcd -n` so that a running one reads it. The block goes with the resolver and
  leaves the file as it was, byte for byte (a `dhcpcd.conf` that was not there is made with the block alone and removed with it).

Both go away with the resolver, and each is only ever written, changed or removed when it carries the agent's marker; a `wei-resolver.conf` of NetworkManager's that is not the agent's, or a
block in `dhcpcd.conf` that someone edited, is left as it is and the status warns. A machine with systemd-resolved is not changed this way. Not run on every image: Rocky 9 (NetworkManager) and Alpine (dhcpcd) were.

When the resolver can't listen (something else holds the port) the state is `down`, and the machine is still isolated: it has no DNS, and its short names
are lines of the hosts file until it is fixed. A machine whose agent is older than this build has no resolver (`unsupported`): `wei up` updates it, and
until then its names come from the hosts file as they did.

## Plugins

A [plugin](plugins.md) runs in a container with no network card, as a machine with `isolation: alone` does, and a plugin that the daemon gives a way out is
**a subject of egress of its own**: `plugin:gossip` in the environment where it is on. Its container's guest agent listens on `127.0.0.1:3128` and the daemon
judges everything that goes through, with the same rules, the same questions and the same audit as for a machine; the plugin's program is started with
`HTTPS_PROXY`, `HTTP_PROXY` (and the lower-case names) set to it, and `NO_PROXY` for the loopback. A plugin that has no way out has none of that.

What a plugin may reach comes in three parts, and each is shown in `wei egress status` and `wei plugin egress NAME`:

- **What its manifest asks for.** A first-party plugin lists `egress:HOST:PORT` entries (and `egress:daemon`) among the permissions you accept when you turn it
  on. Outside that list a destination is refused at once, with no question; inside it, a question waits for you as for a machine. The Gossip plugin asks for no
  destination of its own: it asks only for the daemon's rules.
- **What the daemon makes for a feature of its own.** A Gossip [remote](gossip.md#remotes) is a rule for the remote's host and port, made when you add the remote,
  with the credential's header added by the host. Such a rule is the daemon's (`source: daemon`): you can't remove or change it where it is shown (`rule_from_daemon`),
  you change the remote. It needs no declaration.
- **What you decide.** An answer to a plugin's question is `once` or `plugin` (a rule for that plugin, in this environment); `machine` and `environment` are refused
  naming `/scope`, because they mean something else. `wei egress allow HOST --plugin gossip` makes a rule with no question, and is refused naming `/host`
  (`egress_not_declared`) when the manifest does not ask for the destination. **An environment-wide allow rule does not reach a plugin**, a deny rule does.

A plugin has at most 16 connections open and 4 questions waiting. A plugin that was turned off keeps its rules, and they are in force again when it is on and its
manifest asks for them; `--delete-data` removes them. The plugin's health has a check `egress`, which says whether its proxy is attached.

Plugins from a third party can't have a way out yet: their manifest may not list `egress`.

## What keeps the host out

A bridge is still an interface of the host, and a hostile machine can make the host answer on it: it sets a static neighbour
for one of the host's addresses to the bridge's own MAC address, and the packet is delivered to the host (some kernels'
reverse-path filtering drops it, some settings do not). Incus's own network ACLs do not close this: they leave DNS and DHCP
ports open on the bridge. So the package has a second small program, `wei-isolate`, in its own service
(`wei-isolate.service`, with the one capability `CAP_NET_ADMIN`, in a user of its own), that keeps one firewall table,
`wei_isolate` (nftables, family `inet`). It touches nothing else (no table, interface or rule it did not make). In it:

- **input** drops everything that comes in from the bridges, except, for the machines that have the transparent way out, TCP to
  the gateway's connection port and TCP and UDP to its DNS port, and only from a card of the environment (the MAC and address
  pair the daemon gave a machine);
- **forward** drops what comes from a bridge and would leave by another interface (the host routes nothing for them), and
  **output** drops what the host would send to a bridge, except the answers to what the machines started;
- **prerouting** (a `nat` chain, only when a bridge has the transparent way out) redirects TCP to anything but the bridge's
  own network to the daemon's connection port, and DNS (UDP and TCP port 53, to the gateway or anywhere) to the daemon's DNS
  port. The daemon, with no privilege, listens on those ports on the gateway addresses.

The daemon asks it to isolate a bridge before the network is made, sends the pairs of the machines' cards before it starts a
machine, and **checks that the table is in force (the redirect and the pairs too) before it starts any machine on the
bridge**; for `peer_network: filtered` it also sends the list of the ports (the name of the interface at the host's end of the card,
its MAC address and its address) and, after the start, asks the program whether the port's chain is in force; if it is not, the machine is not started and the message says so (use `alone`, which needs none of this, or start the
service). The program looks at its table every ten seconds and makes it again. The ports are in a second table, `wei_ports` (family `netdev`,
one chain per machine, named like the interface and attached to its ingress), which the program makes when the interface appears (it follows
the host's interfaces as they come and go) and makes again if it is taken away, or if the interface of that name is a new one. It is a second
table because the `inet` family's ingress hook does not see the frames of a virtual machine's tap interface.

The same watcher makes the bridge a static switch: when a port's interface is on its bridge, the program enters the card's MAC on it as a static,
sticky entry (`bridge fdb`), turns that port's unicast flooding off and gives the bridge a long ageing time; the check after a start waits for
the entry too, and the program makes them again as it makes the chains. Only the bridges and ports that wei made are touched.

The transparent way out needs these parts of the kernel, which `wei-isolate` checks and the daemon names when one is
missing (the spec is refused, naming `via`, and `wei egress` says so): connection tracking (`nf_conntrack`), nat chains in the
`inet` family (`nft_nat`, kernel 5.2 or later), the redirect (`nft_redir`) and sets of pairs (`nft_concat_sets`). Isolation
without it (`via: none`, or `alone`) needs none of them.

Machines on the same bridge talk to each other directly (with `peer_network: routed`, through the host: see "Routed peers"): that traffic is switched, not routed, and `wei_isolate` leaves it alone
(also where the host filters bridged traffic, which it does when the `br_netfilter` module is loaded, so the redirect leaves
the bridge's own network alone). What a machine may put on it is the business of `wei_ports`, above.

The proxy does not need the table: the daemon makes the connections itself, from its own addresses, and refuses the host's.

## Forcing it for every machine

The daemon's settings can make isolation the least any machine gets, whatever its Vagrantfile says; see
[configuration.md](configuration.md#isolation). A machine that asks for less is raised, and the API refuses a spec that
explicitly asks for less (`isolation_forced`). The same file can turn the way out off (`egress.enabled: false`), allow
only some ways (`egress.allow_via`), say that nobody is asked (`egress.ask: false`) and set a cap on what anybody can allow.

## Boot time

Without a network, the images' own "wait for the network" service (systemd-networkd-wait-online, or NetworkManager's) fails after two
minutes, which keeps the boot "starting" the whole time, and the start of the guest agent waits for it too. So the first boot of an
isolated machine is helped by the daemon: while the machine says it is still starting, it asks Incus to stop those waiting
services, and the boot goes on at once. The guest agent then puts a drop-in for them in place
(`/etc/systemd/system/<unit>.d/wei-isolated.conf`, marked as the agent's own, removed when the machine is not isolated), so the
later boots need no help. A machine boots in a few seconds either way. A machine whose agent is older than this feature is
told so, and boots slowly after the first time until the agent is updated.

## What it does not do

- A machine with `via: none` resolves the environment's names and nothing else: every other name is `NXDOMAIN`. With `via: proxy` the names the rules allow resolve too (a
  program that resolves a name itself and then gives the proxy the address works); a program that gives the proxy the name (curl with `http_proxy` does) is not affected.
  Only A, AAAA, HTTPS, SVCB and CNAME questions are answered, and no name outside the zone is answered while the daemon is away.
- With the proxy, programs that do not use it (a raw socket, UDP, ICMP, DNS from the machine itself) reach nothing, and name
  lookups are the host's, made for the connection that asks for the name. With the transparent way out every TCP program works,
  and still nothing but TCP and DNS does.
- A rule says where a connection goes and, with the restrictions, what it looks like. It does not make a destination safe:
  allow `*` only for a machine you would give the whole internet.
- A Windows machine with `peers` has the transparent way out too (its agent sets the route, the resolver and the hosts
  file); with `alone` it has the proxy, and a program that ignores WinHTTP, WinINet and the environment (a raw socket, a program
  with its own proxy setting such as Firefox's own, a tool that reads only its own configuration) reaches nothing. That
  machine's agent has not been run on a real Windows yet (see [windows.md](windows.md#status)).
- Inspection reads HTTP/1.1 only, and only for programs that trust the environment's CA. It does not read other protocols
  inside TLS, and a connection of a program that pins a certificate can't be inspected (it is refused, not passed). The
  Windows store installation and the trust report have not been run on a real Windows (see [windows.md](windows.md#status)).
- Inspection needs the `certs` plugin running, and a plugin runs only while the environment has a running machine (an inspected
  connection is refused while it is down, see "When the certificate manager is not running").
- The byte rate is the host's own count of what it carries; it does not hold a program back before it sends (a program that
  writes faster than the rate waits on its own socket).
- The machine is told what is refused; it can't be told by what rule, or what else is allowed. With the transparent way out it
  is only a reset, or `NXDOMAIN`.
- A machine on `peer_network: open` that takes a peer's MAC address and address is that peer, as far as the host can tell (see "What the
  machines can do to each other").
- The filter is that of Incus's own bridge ports and of Linux's: it has been tried on containers. A virtual machine's port is the same
  kind of interface and the same chain, but it has not been run on a real host yet, and a Windows machine's has not either.
- A quiet network (the host's own answers to a flood of ARP requests) is not built. Routed peers have been tried on containers; a virtual machine's port is the same kind of interface, but it has not been run on a real host yet, and a Windows machine's address and route code has not been run on a real Windows.
- Rules between peers are written by a person (`wei peers`, or the API), and not yet by a Vagrantfile; nothing in the web UI shows them yet ([Between machines](#between-machines)).

## Looking at it

```
wei egress                                     # the machines' ways out, the questions that wait
incus config show <instance> | grep wei.egress     # the record: level, bridge, address, way out
sudo nft list table inet wei_isolate             # what the host drops, with counters
sudo nft list table netdev wei_ports             # the port of every machine on a filtered or routed network
sudo nft list chain inet wei_isolate forward      # routed peers: the set of the machines and the packets counted
sysctl net.ipv4.conf.<the network's bridge>.forwarding   # 1 on a routed network; the global ip_forward is not written
bridge -d fdb show br <the network's bridge>     # a static, sticky entry on each machine's port; bridge -d link show: "flood off"
systemctl status wei-isolate
```
