# ssh-agent forwarding through the guest agent

Asked for on 2026-12-22. Status: **phase 1 (daemon, guest agent for Linux, API, command line), the web UI and the WSL relay (2026-12-23) are built; Windows guests are not** (see "Phasing"). Where the code differs from this text, "As built" at the end says so.

A person who works in a machine often needs their keys there for `git`, `ssh` and signing, and does not want the private
keys in the machine. `ssh -A` gives the machine the whole agent for as long as the session lives, with no say over what it
signs. This feature puts the **daemon between the machine and the agent**: programs in the machine talk to a Unix socket
that the guest agent made for the session; every request goes over the agent's mux to the daemon; the daemon speaks the
agent protocol to the machine (filtering it), applies the machine's policy, asks a person when the policy says so, and only
then talks to the real agent. The private keys never leave the person's agent.

## Decisions (the owner's, and what follows from them)

| # | Decision | Where it bites |
|---|---|---|
| 1 | **Two sources** of the real agent. (a) The command line forwards **its own** `SSH_AUTH_SOCK` for the session it opens (`wei ssh`, `wei exec`), like `ssh -A`, and only while that session lives (a *lease*). (b) The daemon may proxy a **host-global agent** it is configured with (`ssh_agent.socket` or `ssh_agent.command`), for every session of opted-in machines, web terminals and provisioners included. | `internal/sshagent/upstream.go`, `lease.go`, the daemon's configuration. |
| 2 | The daemon stays generic: a **socket path** or a **command** whose standard input and output speak the agent protocol (so a relay to a Windows named pipe plugs in). It never reads its own `SSH_AUTH_SOCK`. Anything WSL-specific is in `packaging/wsl/`. | Configuration; "WSL". |
| 3 | **Restrictions**, per machine (or environment spec): `keys` (only chosen keys), `confirm` (a person decides each signature), `hosts` (signing only for named hosts, by `session-bind@openssh.com`), and `confirm: never` with no other restriction as the explicit "all keys, no prompts". | `internal/sshagent/policy.go`, `filter.go`. |
| 4 | **Safe defaults** (the owner's lean, recorded): `confirm: each`, all keys listed, no host restriction, `source: any`. Turning forwarding on without saying more gives exactly that. | Spec, API, CLI. |
| 5 | The guest is untrusted: the daemon answers **only** request-identities, sign-request and `session-bind@openssh.com`; add, remove, remove-all, lock, unlock, smartcard, constraints and unknown extensions are **refused**; sizes are capped. | `filter.go`, tests, fuzz. |
| 6 | **On** by the Vagrantfile's `config.ssh.forward_agent = true` (as Vagrant does) and by the web UI (machine page, launch form: later) through the API. **Off** by default. Isolated machines (egress) work too: the proxy rides the agent's mux, not the network. | `loader.rb`, spec, API. |
| 7 | Only a **person** decides a request or changes a policy: the web session or the Unix socket; never an MCP token, never the guest. Same rule as the egress decisions (`insecureOrigin` for plain http). | REST handlers. |
| 8 | Guest side (Linux): a per-session Unix socket under the agent's runtime directory, owned by the session's user, mode 0600, named in `SSH_AUTH_SOCK` of what the session runs, removed when the session ends; libc-free. Windows guests: a per-session named pipe (designed, not built). `sshd` sessions of a real `ssh -A` keep working as before. | `internal/agent/guest/sshagent*.go`. |

## What it looks like

```
program in the machine ──unix socket (SSH_AUTH_SOCK, 0600, the session's user)
        │                      guest agent (wei-agent): one mux stream per connection, tagged with the session
        ▼
   host: the daemon  ── filter (identities, sign, session-bind only)
        │               policy: keys, hosts, confirm  ──►  pending request ──► person (web, `wei ssh-agent`)
        ▼
   upstream agent: the session's lease (the CLI's own agent)   or   the daemon's global agent
```

Which sessions have a socket:

| Session | Socket | Source |
|---|---|---|
| `wei ssh` / `wei exec` on a machine **with sshd** | the real `ssh` runs with `SSH_AUTH_SOCK` set to a **relay socket** the CLI makes in a private temporary folder; `sshd` forwards the guest's agent connections to it (`-A`); each connection is relayed to the daemon as if it came from a guest | the CLI's lease |
| `wei ssh` / `wei exec` through the **API terminal** (no sshd) | the daemon (engine) asks the agent for a session socket before it starts the shell; the terminal request carries the lease | the CLI's lease |
| **Web terminal** (kept terminals, MCP terminals) | the same | the global agent only (a lease belongs to a CLI process) |
| **Provisioners** (jobs the daemon starts) | the same, one socket per job, ended when the job is cleaned up | the global agent |
| A real `ssh -A` to the machine, or `ssh-config` used with plain `ssh` | none of ours: OpenSSH's own forwarding, as today. It is the person's own client and agent, outside the policy; `docs/ssh-agent.md` says so | — |

`source: any` (default) uses the lease when the session has one and the global agent otherwise; `cli` only leases;
`daemon` only the global agent. A session with no source available lists no identities and signs nothing.

## The protocol, and what is refused

The agent protocol (draft-miller-ssh-agent): a message is a 32-bit big-endian length, a type byte and the body.

| Request from the machine | Handling |
|---|---|
| `REQUEST_IDENTITIES` (11) | asked of the upstream; the answer is parsed; keys outside `keys` are dropped; a blob the daemon can't parse is dropped; at most 256 keys; **comments are replaced by an empty string** (they are the person's words about their files and the machine is untrusted); answer `IDENTITIES_ANSWER` (12). |
| `SIGN_REQUEST` (13) | parsed (key blob, data, flags); key checked against `keys`; flags other than none, `RSA_SHA2_256` (2) or `RSA_SHA2_512` (4), or both, refused; the data is classified (below); `hosts` and `confirm` are applied; the request goes upstream as it came, and the signature is returned. Any refusal answers `FAILURE` (5): a client sees a failed signature, never the reason (the reason is in the log and the pending list for the person). |
| `EXTENSION` (27) `session-bind@openssh.com` | parsed (host key, session identifier, signature, is_forwarding); the signature **is verified** with the host key; accepted binds are remembered for the connection (at most 16, as OpenSSH's agent); forwarded to the upstream too (so that its own destination constraints work), whose answer does not matter. Bad signature: `FAILURE`. |
| `EXTENSION` `query` | answered with the one extension supported. Other extensions: `FAILURE`. |
| everything else (`ADD_IDENTITY`, `REMOVE_*`, `LOCK`, `UNLOCK`, `ADD_SMARTCARD_KEY`, `*_CONSTRAINED`, unknown types) | `FAILURE`, logged once per connection. |
| A message longer than 64 KiB, a short or malformed body, a second message before the answer is read is not a problem (requests are answered in order), a connection idle for 10 minutes, more than 16 connections per machine | the connection is closed (the first two) or refused (the last). |

**What the data of a signature is** (`signdata.go`). OpenSSH signs three kinds of data with an agent:

- *User authentication*: `string session_id, byte 50, string user, string "ssh-connection", string "publickey" or
  "publickey-hostbound-v00@openssh.com", bool true, string algorithm, string key blob [, string host key]`. It is
  `userauth` when it parses exactly, its key blob is the key being asked for, and its session identifier equals the one of a
  **bound** connection. The host it is for is the host key of that bind.
- *SSHSIG* (`ssh-keygen -Y sign`, git): `"SSHSIG"`, then strings (namespace, reserved, hash algorithm, hash). It is `sshsig`
  with the namespace, and has no host.
- Anything else is `other` (an SSH certificate being signed, raw data). It is shown to the person as such, with the SHA-256
  of the data; it is never allowed by a `hosts` restriction.

**session-bind.** OpenSSH 8.9 and later send `session-bind@openssh.com` to the agent after the key exchange, naming the
server's host key. The signature in the message proves that the connection the client has is with the holder of that host
key (a machine cannot invent a bind for a server whose private key it does not have; it can run a client that really
connects to the server, which is what the policy allows, or to its own server, whose key is not in `hosts`).
The forwarding bit: a chain `person → machine → github` sends a bind with `is_forwarding` for the hop to the machine, which
arrives first on connections that come through `ssh -A` and the CLI's relay, and then the machine's own client sends a bind
for github. **The host of a signature is the last bind whose forwarding bit is clear**; a connection whose binds are all
forwarding ones has no host.

**`hosts` and clients that send no bind.** With `hosts` set, a signature needs a `userauth` classification with a host key that
matches an entry. A client that sends no `session-bind` (OpenSSH before 8.9, libssh, some Go and Java clients) is **refused**,
not asked: a restriction that a person can be asked to waive is no restriction, and `confirm` is the setting for that.
The refusal is logged and listed (`reason: "no session-bind"`) so that a person who sees "signing failed" can find out.
Without `hosts`, an unbound signature is allowed to go to the confirmation, and the question says "host unknown".

**Names to host keys.** An entry of `hosts` is a line in the shape of known_hosts and nothing else is accepted:

- `github.com SHA256:uNiVztksCsDhcc0u9e8BujQXVUpKZIDTMczCvj3tD2s`: a name (or `name,name2`, or a pattern with `*` and `?`)
  and a fingerprint;
- `github.com ssh-ed25519 AAAAC3...`: a name and the public key (the fingerprint is computed);
- `github.com`: a bare name, **resolved** in known_hosts files: the daemon's (`ssh_agent.known_hosts`, default
  `/etc/ssh/ssh_known_hosts`) and, in the command line, the user's own (`~/.ssh/known_hosts`) before it sends the spec. Hashed
  names (`|1|salt|hash`) are matched. A bare name that nothing resolves gives no entry, and the policy reports it
  (`problems`), and the CLI refuses the command naming the field. Resolution is at the time the policy is set, never at the time of a
  signature, so that a name can't be pointed at another key later. No key is fetched from the network: that would be trust on
  first use, decided by a daemon the machine may be able to influence through DNS.
- `@cert-authority` and `@revoked` lines of a known_hosts file are not entries (a CA is not supported; a revoked key is a
  reason to drop a key from a name, and is honoured while resolving).

The name is only a label for the person ("signing for github.com"); the **fingerprint decides**. A signature for a host whose key
is in no entry is refused whatever name the machine used.

## The policy

```yaml
# the Vagrantfile (incus provider block), the spec's ssh.agent, the API's SSHAgentPolicy
config.ssh.forward_agent = true           # turns it on
config.vm.provider :incus do |i|
  i.ssh_agent = { keys: ["SHA256:..."], hosts: ["github.com"], confirm: "each", source: "any" }
end
```

| Field | Values | Default |
|---|---|---|
| `enabled` (API; `forward_agent` in the spec) | bool | false |
| `keys` | fingerprints (`SHA256:...`); empty means every key the agent offers | all |
| `hosts` | entries above; empty means no restriction | none |
| `confirm` | `each`: a person decides every signature; `never`: the policy alone decides | `each` |
| `source` | `any`, `cli`, `daemon` | `any` |

`confirm: never` with no `keys` (and no `hosts`) is "all keys, no prompts": **the only way to turn the question off is to say `confirm: never` on
purpose**; the CLI asks "sign without asking, for every key?" before `ssh-agent set --confirm never` with no `--key` and no `--host`, unless `--yes`.
Setting `keys` or `hosts` is a restriction; it does not turn the question off.

**Who sets it.** The Vagrantfile (applied at every `up` and `reload`, as the egress rules of a spec are) and a person
(API `PUT .../ssh-agent`, web UI later, `wei ssh-agent set`). A person's policy wins until it is deleted
(`DELETE`, `wei ssh-agent reset`), which goes back to the Vagrantfile's. Both are kept in `<StateDir>/ssh-agent.json`
(0600, written atomically), forgotten when the machine is destroyed. (Until 2026-12-27 the text said so and the code did not: nothing told the
service about a destroyed machine, and a person's policy stayed with the name until the environment was removed. See "A destroyed machine's
state is gone" at the end.)

## Confirmation: pending requests, grants, decisions

Modelled on egress: a signature that needs a person becomes a **pending request**: id, machine, key (fingerprint, type, the comment the
person's agent gave), the purpose (`userauth` as user U to host H [names the entry gave], `sshsig` namespace N, `other` with a
digest), the program in the machine that asked (name, pid, user: the machine's word, shown as such), attempts, the time it
expires. The connection waits. Rules:

- The same key and purpose asked again while one waits adds an **attempt**, no second prompt (a client retries).
- At most **8** waiting per machine; the ninth is refused at once (`FAILURE`, logged). A machine whose requests were denied or expired
  five times in ten minutes is **muted** for ten minutes (refused without a prompt), so that a machine cannot flood a person's screen.
- The hold is `ssh_agent.confirm_seconds` (default 60), after which the request is `expired` (listed ten minutes), the connection
  gets `FAILURE`, and a late decision does nothing but is accepted (idempotent).
- **Decisions**: `allow` with `scope: once` (this signature; the waiting retries of the same key and purpose share it) or
  `scope: minutes` with `minutes` N (a **grant** for this machine, this key and this purpose: the same host for `userauth`, the
  same namespace for `sshsig`, `other` only for once; N is capped by `ssh_agent.max_grant_minutes`, default 60, and a
  grant is dropped when the machine stops or its policy changes); `deny` (once: the waiters and the same request for 30 s).
- A decision from another window of the same person gets `409 already_decided` with the standing answer, as egress.
- Prompts live in memory; a daemon restart drops them and grants and the guests ask again.
- Every request, decision, refusal and grant is a log line and an entry of `GET .../ssh-agent/log` (the last 200 per environment);
  nothing logged holds signature bytes or data beyond the digest; guest text is escaped.

The API objects carry what the web tray needs (the same shape of `ssh_agent` event as `egress`), so the web part is UI only.

## API (`api/openapi.yaml` first; tag `ssh-agent`)

| Request | Answers |
|---|---|
| `GET /ssh-agent` | `SSHAgentOverview`: feature `enabled`, the daemon's global agent (`global`: `configured`, `kind` socket/command, `state` ok/absent/down, `message`), `confirm_seconds`, and `pending` (every environment). Always 200. Also the payload of the `ssh_agent` event of `GET /events`. |
| `GET /environments/{env}/machines/{m}/ssh-agent` | `SSHAgentMachine`: `enabled`, `origin` (`off`, `vagrantfile`, `person`), the effective `policy`, `problems`, sessions open, counters, the sources that exist now. 404 for a machine that does not exist. |
| `PUT .../ssh-agent` | a person sets the policy (`SSHAgentPolicy`). `400` naming the field (`keys[2]`, `hosts[0]`, `confirm`), `403 insecure_origin`. |
| `DELETE .../ssh-agent` | back to the Vagrantfile's. |
| `GET /environments/{env}/ssh-agent/pending` | waiting and recently expired requests of the environment. |
| `POST /environments/{env}/ssh-agent/pending/{id}` | `SSHAgentDecision`; `404`, `409 already_decided`, `403 insecure_origin`. |
| `GET /environments/{env}/ssh-agent/log` | the audit entries in memory. |
| `GET /environments/{env}/machines/{m}/ssh-agent/lease` | WebSocket: the client offers **its** agent (see below). |
| `GET /environments/{env}/machines/{m}/ssh-agent/connect?lease=ID` | WebSocket: one agent connection as a machine's program would make it (the CLI's relay for `sshd` sessions). |
| `GET .../terminal?ssh_agent_lease=ID` | the terminal's shell gets a socket whose upstream is the lease. |

Error codes: `ssh_agent_off` (the daemon's feature is off), `ssh_agent_not_enabled` (the machine did not opt in), `ssh_agent_unsupported`
(the machine's agent can't: Windows, or an agent without `ssh-agent/1`; the answer says which), `already_decided`.

**Lease protocol.** The client opens the `lease` WebSocket; the daemon makes a mux session on it (package `internal/agent/mux`) with
the daemon as the client, tells the lease id in the first text message (`{"lease":"..."}`), and for each upstream connection it
needs it opens a stream on that session; the client dials its own `SSH_AUTH_SOCK` for each stream and copies bytes.
Everything that happens to a lease happens with the policy applied by the daemon: the client's agent is the *upstream*, never a decider.
The lease ends with the WebSocket. A lease is for one machine and refused for another. A client that offers no agent
(`SSH_AUTH_SOCK` unset, or not connectable) simply makes no lease and says so.

Who may call the lease and connect routes: the Unix socket and a web session (not an MCP token, which reaches `/mcp` only).

## The guest agent (`internal/agent/guest/sshagent*.go`)

Capability `ssh-agent/1`. Routes of the agent's API (`api/sshagent.go` in `internal/agent/api`):

```
PUT    /v1/ssh-agent/sessions/{id}   {user}   -> {path}     make the socket (idempotent for the same user)
DELETE /v1/ssh-agent/sessions/{id}                        remove it
GET    /v1/ssh-agent/control         Upgrade: wei-ssh-agent/1   the control session (the agent is the mux client)
```

The socket is `/run/wei-agent-ssh/<id>/agent.sock` (the parent is root-owned 0711; the per-session folder is made 0700 and handed to the user's uid and gid
before the socket exists in it, so that the socket is never reachable by anyone else, not even for an instant), chown'ed to the user's uid and gid, mode
0600; `id` is 1 to 32 characters of `[a-z0-9]`. The user is resolved **by the agent in the guest** (an unknown user is refused). A connection whose
peer (`SO_PEERCRED`) is neither the user nor root is closed. For each accepted connection the agent opens a stream on the control session, sends one
JSON line `{session, peer: {pid, name, user}}` (the machine's word), and reads `{ok}` or `{ok:false, reason}`; then bytes go both ways. With no control
session attached, a connection is closed at once. Limits: 64 sessions, 16 connections per session. Sockets of a daemon that went away are
removed when the control session ends; stale session folders are removed when the agent starts; a session's socket is also removed by `DELETE`, and
by the daemon when the terminal or job ends.

Provisioners: the daemon asks for a session named after the job (so a resumed run finds the same path), sets `SSH_AUTH_SOCK` in the job's environment and
deletes the session when the job is cleaned up. Terminals through Incus exec: the shell's environment names the socket and the session ends
with the terminal. Windows terminals through the agent's own ConPTY: the same variable naming the pipe (below).

**Windows guests (designed, not built).** A per-session named pipe `\\.\pipe\wei-ssh-agent-<id>` with a security descriptor that gives access to the
session user's SID and SYSTEM only, created by the agent (SYSTEM) with `CreateNamedPipe` (`PIPE_REJECT_REMOTE_CLIENTS`), served like the Unix socket; `SSH_AUTH_SOCK`
is the pipe's name (Windows OpenSSH reads it). The peer user is read with `GetNamedPipeClientProcessId`. It needs the agent's Windows build
(`internal/agent/guest/*_windows.go`) and a real Windows to test: `TODO.md`.

## WSL (packaging, designed)

The daemon needs an agent that speaks the protocol on standard input and output. For a Windows service (`\\.\pipe\openssh-ssh-agent`) the relay is a
Windows program started through WSL's interop: `ssh_agent.command: ["/mnt/c/.../wei-agent.exe", "ssh-agent-relay"]`. The subcommand
`ssh-agent-relay` of the Windows build of the agent opens the pipe and copies both ways (about forty lines, no new dependency: a named pipe opens
with `os.OpenFile`). The distribution cannot put a file on the Windows side; the Windows app (MSIX, `desktop/`, which this work does not touch) would carry it, and the
first-run script would write the `ssh_agent` block. Nothing of this is in the daemon. See "As built" for what exists.

## Security

Guests are untrusted (AGENTS.md); every row is a test that fails without the rule.

| What the machine tries | Result |
|---|---|
| `ADD_IDENTITY`, `REMOVE_ALL_IDENTITIES`, `LOCK`, `UNLOCK`, smartcards, unknown extensions or types | `FAILURE`; the upstream agent never sees them |
| A key outside `keys` (listed or signed) | not listed; a sign request for it is refused without being forwarded |
| A signature without a bound session for `hosts`; a bind for another host; a bind with a bad signature; sign data with another session id or another key than asked | refused |
| Two connections sharing binds | binds belong to one connection |
| A huge or truncated message, a length that lies, a flood of connections | closed; caps; no allocation beyond the cap; fuzzed |
| Asking again and again, many different requests | one prompt per request, at most 8 waiting, muting |
| A guest that approves its own request | cannot: no listener it can reach takes a decision; MCP tokens cannot |
| The guest names another session id | selects among this machine's sessions only (a machine's sessions share its policy; only their lease differs) |
| A program of another user in the machine | the socket is 0600 and owned by the session's user; the agent checks `SO_PEERCRED` as well |
| Reading the comment, or a path, from the agent's identities | comments are dropped |
| Signature bytes or data in logs | never: key fingerprint, purpose and the data's digest only |
| A machine uses the daemon's agent that a machine did not opt in to | no socket without `enabled`; the daemon uses the global agent only for opted-in machines |
| The daemon's own `SSH_AUTH_SOCK` | never read |

What it does **not** do (stated in the docs): it cannot stop a program in the machine that the person allowed (or `confirm: never`) from signing in to
anything the keys reach while the session lasts, which is what agent forwarding is; the confirmation shows what the machine says it is doing
(host by key, user), not why; a machine that is allowed to sign for a host can use the access on that host.

## Tests

- `internal/sshagent`: the wire and the filter against an in-memory agent (x/crypto's keyring), session-bind with real host keys and the
  forwarding chain, sign-data classification, every refusal of the table, known_hosts resolution, pending, grants, muting, the service with a lease, the
  command upstream; **fuzz** of the message reader, the sign-data parser, the bind parser and the identities answer parser (`fuzz_test.go`).
- `internal/agent/guest`: the socket's owner, mode, removal, the peer check, the connection limit, no control session; the agent stays free of libc.
- The service end to end in one process: a real guest `Server` (as `internal/egress/fakeguest`), the control session, a real client library (`x/crypto/ssh/agent`)
  on the socket, a real SSH server accepting the key with `session-bind`.
- `make e2e-fake`: scenarios `ssh_agent_policy`, `ssh_agent_confirm`, `ssh_agent_vagrantfile` and `ssh_agent_noagent` (a real `ssh-agent` with generated keys started by the harness
  (`ssh_agent_start`), configured as the daemon's global agent; nothing of the person's agent or keys; python3 plays the program of the machine through
  the machine's terminal: `ssh_agent_probe`). `make e2e-podman`: the same three and `ssh_agent_machine` (real container and an isolated one, the web terminal, python3 in the guest).

## Phasing

1. **Built:** daemon service, guest agent (Linux), API, CLI (`ssh`, `exec`, `ssh-agent`), docs, scenarios.
2. **Built (2026-12-23):** web UI: the tray (the `ssh_agent` event, decisions), the machine page's switch and policy form, the launch form's "Forward my SSH agent" (see "As built, web UI").
3. Windows guests (the pipe). **Built (2026-12-23):** the WSL relay (see "As built, the WSL relay").
4. Inline prompting from the CLI for the session it forwards; `confirm` per key.

## As built

Phase 1 is as designed, with these choices where the design left room.

- **Where it lives.** `internal/sshagent` (the filter, the policy, pending requests, upstreams, the service, and the command line's `Offer`/`Relay`), `internal/agent/guest/sshagent*.go`
  (the sockets), `internal/agent/host/sshagent.go` and `internal/agent/api/sshagent.go` (the host's end of the control session and the agent's routes), `internal/engine/sshagent.go`
  (`SSHAgenter`, `SSHAgentHook`) with `internal/engine/incusengine/sshagent.go` (Incus), `internal/daemon/sshagent.go`, `internal/rest/provision/sshagent.go`, `client/sshagent.go`,
  `internal/vagrantcli/cmd_sshagent.go` and `sshagent.go`, and the Vagrantfile's `ssh_agent` in `internal/vagrantfile/loader.rb`.
- **Terminals ask the daemon.** The Incus engine calls `engine.SSHAgentHook` before it starts a shell and puts `SSH_AUTH_SOCK` in the exec environment; so web terminals and MCP terminals
  have the daemon's agent (or a lease: the terminal's query `ssh_agent_lease`), and a failure to make a socket never fails the session (it is logged). Provisioner jobs go through
  a wrapping `provisioner.Agent` (`sshAgentJobs`) that adds the variable for jobs without an interpreter; their session ids come from the job id.
- **Policy origin.** A policy is the Vagrantfile's (the spec, applied by `SyncSpec` on every `PUT` of the spec and on launch) or a person's (`PUT`, kept in `<state>/ssh-agent.json`, 0600);
  the person's wins until `DELETE`. Pending questions and grants are in memory (they end with the daemon).
- **The questions.** One question per (machine, key, purpose); at most 8 waiting per machine; five denials or expiries in ten minutes mute the machine for ten; a denial is remembered for 30 s; a
  finished question is listed for ten minutes; a question that nobody waits for any more is withdrawn, and that does not count against the machine. A grant is for (machine, key, host's key
  for a login or namespace for a signed message); other data is allowed once only. Decisions are idempotent for the same answer and a 409 (`already_decided`) for another.
- **The command line, with sshd.** `wei ssh` and `ssh -c` make a lease (a WebSocket whose end the daemon is the mux client of; the CLI serves it and dials its own `SSH_AUTH_SOCK`) and
  a relay socket in a private folder that they give the `ssh` child as `SSH_AUTH_SOCK`, so `-A` stays. When the machine is managed and the relay cannot be made, or a person turned forwarding off, `-A` is dropped.
  With an old daemon or the feature off nothing changes. The Windows command line has no relay: `-A` is dropped for a managed machine.
- **Failing closed.** A policy entry that can't be resolved (`hosts`) is kept as a `problem`, and the machine signs for no host until it is fixed. A client that sends no `session-bind` signs nothing
  when `hosts` is set (it is not asked).
- **Fakes and tests.** The fake engine makes a real guest (`internal/egress/fakeguest`) for every machine that has a state, not only isolated ones (see the journal of 2026-12-23), prints the terminal's `SSH_AUTH_SOCK`
  as its first line, and the scenarios drive it through the harness's `ssh_agent_start`, `ssh_agent_probe`, `ssh_agent_wait`, `ssh_agent_keys` and `ssh_agent_list_cmd`. Fuzz: `FuzzReadMessage`, `FuzzParsers`, `FuzzFilterConn` in `internal/sshagent`.

Open: Windows guests (the named pipe), the Windows command line's relay, an inline question in the terminal of the command line, a lease for `wei up`'s provisioners, and sockets that do not survive the
control session (they close when it drops; the next session makes a new one).

### As built, web UI

- **Where it lives.** `web/src/api/sshagent.ts` (queries and calls), `web/src/lib/sshagent.ts` (wording, the form's rules, the grants read from the log), `web/src/lib/requests.ts` (the tray's window state),
  `web/src/components/MachineRequests.tsx` (the tray, `RequestsShield`, `SignatureCard`), `web/src/pages/machine/SshAgentSection.tsx`, the launch dialog's "SSH agent" part, `web/mock/sshagent.mjs`, `web/e2e/sshagent.spec.ts`.
- **One tray for both features.** The network tray is not changed: "Requests from machines" is a second region (`.req-tray`) that stacks above it (CSS variables for the heights) and has its own shield, which shows only while something waits.
  The page title adds the waiting signatures to the network requests'; proposals of the introspection feature are in the shield but not in the title (they wait as long as a person likes).
- **No grants list and no revoke in the API.** The machine page's "Allowed for a while" is read from the log (`grant` lines whose `reason` is the end time, dropped when a later `policy` line says the policy changed) and has no button: the page says
  that a change of the policy, switching it off or stopping the machine ends them. If a revoke route is wanted, the list should come from the daemon, not the log.
- **`409 already_decided` carries no `pending`.** The egress route does; this one does not. The card takes the answer that stands from the stream's list when it has it ("Already denied once in another window") and says only "Already decided in another window" when it does not.
- **No list of the agent's keys.** "Only these keys" is a text box of fingerprints, as `ssh-add -l` prints them; the page checks the shape before the request and puts the daemon's field errors (`/keys/N`, `/hosts/N`) at the line.
- **Hosts.** A bare name resolves in the daemon's `known_hosts` files only (the command line also reads the person's own); the page shows what each line resolved to.
- **Confirmation.** "Never ask" with every key and host asks once more, but only when forwarding is on (the switch, or Save while on); a saved policy of a machine that is off is not in force.
- **Form and events.** The policy has no event of its own: the overview of the stream lists questions only, so the machine's policy is read again on the stream's changes, every 15 s, and from each answer. An untouched form follows the policy; a form that a person edited is kept.

### As built, a session with no socket says why

- **The problem.** `Service.Begin` returned `nil, nil` when a session had no source (a web terminal, a terminal of an MCP client and a provisioner carry no lease, and the daemon has no `ssh_agent.socket` or `ssh_agent.command`): the shell
  had no `SSH_AUTH_SOCK` and nothing said why.
- **What is kept.** Each Begin of a machine that forwards notes how it went in memory (`mstate.last`): the time, whether a socket was made, and a reason. `GET .../ssh-agent` shows it as `last_session`
  (`why`: `no_agent`, `no_lease`, `no_daemon_agent`, `machine_failed` with the daemon's text of the error, `agent_down`). The note is cleared by a change of the machine's policy (it was made under the old one) and by a restart (not persisted).
  `agent_down` is worked out when the machine is read: a socket was made through the daemon's agent and either its probe is down or the last `list` of a connection was refused (`mstate.agentErr`, the text the
  upstream gave, cleared by a list that works). No new probe is made by Begin.
- **The web works the same out of the policy when no session began yet** (`agentReach` in `web/src/lib/sshagent.ts`): a web terminal never carries a lease, so what it gets follows from `source` and the daemon's `global` state; the note of the last
  session wins when there is one. The Overview row, the section and the terminal's one-line note read the same function. The terminal does not ask for the view itself when a shell opens: Begin notifies the service's watchers, so the `ssh_agent` event refreshes it (an extra invalidation at the moment the socket opened took the keyboard focus away from the terminal in the browser tests).
- **Not done.** A session of `wei ssh` that has a lease is not explained anywhere (it has a socket); nothing says why a lease's own agent failed beyond the audit line.

### As built, the WSL relay

The design above ("WSL (packaging, designed)") is replaced by this.

- **A program of its own, in the image.** `cmd/wei-pipe-relay` (Windows only; `make pipe-relay` builds `bin/wei-pipe-relay.exe`), not a subcommand of the guest agent, and not on the Windows side: WSL's interop runs a
  .exe that lives in the Linux file system, so the image carries it as `/usr/lib/wei/wei-pipe-relay.exe` and the Windows app is not needed. It copies stdin/stdout to a pipe and
  never reads the protocol. It uses go-winio (overlapped I/O: a synchronous handle blocks a write behind a pending read), already a dependency, so no notices entry is new. The image is amd64 only, so is the relay (the
  arm64 build vets).
- **The daemon's unit cannot run it.** Interop needs `AF_VSOCK` and `weid.service` restricts the address families. The command is a script, `/usr/lib/wei/windows-ssh-agent`, that has systemd run the relay as a transient unit of its own
  (`systemd-run --pipe --wait --quiet --collect`, `AF_UNIX` and `AF_VSOCK`, `NoNewPrivileges`, system call filter), so the daemon keeps its restrictions. The image's `/etc/wei/config.yaml` sets
  `ssh_agent.command: [/usr/lib/wei/windows-ssh-agent]`; the .deb's file and the daemon are unchanged.
- **Why it is down is visible.** `CommandUpstream` keeps the last 512 bytes of the program's standard error and returns them as the error (`programError`), so `global.message` (cut at 200 characters), `wei ssh-agent status`, the web section and
  the audit lines (`the agent gave no list: ...`) say "the Windows ssh-agent is not running: in Windows, start the "OpenSSH Authentication Agent" service ...". The relay fails at once on a missing pipe; a busy pipe waits 3 s.
- **Checked:** `packaging/wsl/test-windows-ssh-agent.sh` (the script with a fake systemd-run), `verify-tar.py` (the files, the config, the PE header, no `AF_VSOCK` in the daemon's unit), `cmd/wei-pipe-relay` tests (portable and Windows, the latter run through interop from WSL),
  `internal/sshagent/upstream_test.go`. **Not checked:** a real Windows agent with keys (the service is disabled where this was built), and the start from the system manager as root inside the `wei` distribution.

## A destroyed machine's state is gone (2026-12-27)

The owner decided (answer 3 to the review's thirteen questions, `plugins.md`) that **policies and grants do not survive `destroy`**. The service
now implements `service.Service` (`internal/sshagent/service.go`; it is on the daemon's hub, which is the listed move of ssh-agent onto
`service.Hub`): `SyncSpec` takes the policies out of the spec (the handler no longer does, except for a box launch's one-machine policy, which
calls `SyncPolicies` directly: it is not a spec), `EnvironmentGone` is `Forget(env, "")`, and **`MachineGone` is `ForgetMachine`**: a person's
policy for the machine is deleted and saved (the audit log says so, `policy / reset / the machine was destroyed`), the waiting questions and
the grants of its keys are dropped, its sockets are closed and what the last session found is cleared. **The Vagrantfile's own policy stays**:
it is derived from the environment's stored spec, which a destroy leaves, and the next `up` puts the spec again; forgetting it would leave the
machine without forwarding until then for no reason a person asked for. So a key a person allowed for the old machine is not allowed for the new one,
and the Vagrantfile's policy applies as before. Test: `TestAMachineGoneForgetsWhatAPersonSetAndWasAsked` (a person's policy, a waiting question,
the socket, the audit line, another machine untouched, nothing of it after a restart, `EnvironmentGone`) and
`TestSSHAgentFollowsTheSpecAndTheEnvironmentsDeletion` (through the REST handler and the hub). The method `SyncSpec(env, map)` is now
`SyncPolicies`: the name belongs to the contract.

