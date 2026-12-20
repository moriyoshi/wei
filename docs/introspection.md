# Introspection: the host's tools for the AI agent inside a machine

An AI agent that works inside a machine (Claude Code, say, started in a terminal there) can use some of the host's
[MCP tools](mcp.md) about that machine: look at its own logs and traces, read its own terminal, take a screenshot of its own
desktop. It does this through a small program of the guest agent, `wei-agent mcp`, and **only as far as you granted**.

It is **off** unless you turn it on for a machine, and even when it is on the machine has **no tool at all** until you grant some.
Nothing the machine says changes that; a Vagrantfile can ask for tools, and you decide.

## Quick start

1. Turn the endpoint on and grant what the machine's AI agent needs:

   ```sh
   wei introspect endpoint on web
   wei introspect grant observe web          # its own logs, traces, metrics, usage
   wei introspect grant terminal web         # its own terminals (it can type into them)
   wei introspect list                       # what is granted, and in what state the endpoint is
   ```

2. In the machine, tell the AI agent about it. For Claude Code:

   ```sh
   claude mcp add wei -- /usr/local/lib/wei/wei-agent mcp
   ```

   Any MCP client that starts a local server by a command works the same way: the command is
   `/usr/local/lib/wei/wei-agent mcp`, speaking MCP on its standard input and output. The machine's user is the one that may use
   it (the socket is theirs); `root` may too.

3. What it did is in `wei introspect log`, refused calls included.

## What can be granted

A grant names a **tool** or a **group**, and a **scope**.

| Group | What it lets the AI agent do | Scopes |
|---|---|---|
| `observe` | Read logs, traces, application metrics and usage figures; list machines. Read only. | `self`, `machines`, `environment` |
| `screen-view` | Look at screens: open one, take screenshots, list windows and applications, listen to the machine's sound. It never takes a screen from a person who is using it. | `self`, `machines`, `environment` |
| `terminal` | Open terminals **in the machine itself**, type into them, read them, run scripts against them. | `self` |
| `screen-control` | Use the machine's own desktop: click and type, launch and switch applications, arrange windows, use the clipboard. | `self` |
| `gossip` | Read the environment's [Gossip](gossip.md#for-an-ai-agent-the-mcp-tools) repository: which machines have which branches, a branch's commits and its change. Read only; what comes back is what other machines wrote. Needs the Gossip plugin on in the environment. | `self`, `machines`, `environment` |
| `gossip-sync` | Ask Gossip to compose the shared notes now. It sends nothing outside the environment. | `self` |
| `certs` | Read the environment's [certificate manager](certificates.md#for-an-ai-agent-the-mcp-tools): its root and issuers (fingerprints and dates), the names a machine may hold certificates for, and the machines' own certificates (serial numbers, names, dates, live or revoked). Never a key or a certificate, never what HTTPS inspection issued, never what a person trusts. Read only. Needs the `certs` plugin on in the environment. | `self`, `machines`, `environment` |
| `certs-coverage` | Read which programs in the machine trust the environment's root, as the machine's own agent reported it. Read only. For the machine itself only: the report is that machine's own words about itself. | `self` |
| `jobs` | Ask the environment's [job queue](plugins.md#jobs-the-job-queue) for a slot for the machine itself to run heavy work in (`job_acquire`), and give it back (`job_release`). It runs nothing and caps nothing: the lease is cooperative. Needs the `jobs` plugin on in the environment. | `self` |
| `jobs-view` | Read the job queue (`job_status`): the slots, the memory budget, who runs and who waits. Read only. For the machine itself only: the names of other machines' jobs are what those machines wrote. | `self` |

`wei introspect tools` lists the tools of each group. Reading and acting are separate groups, so you can let a machine look and not act.

The scopes:

- **`self`** (the default): the machine itself. The machine's name and environment are fixed; the AI agent does not name them.
- **`machines`**: named machines of the machine's own environment (`--scope machines --peer db`).
- **`environment`**: every machine of the machine's own environment. **Think before you give this**: the AI agent can read what
  those machines show and log, which may hold private data and secrets, and what it reads (a screen, a log line) is text that
  another machine's programs wrote. The command line asks you to confirm it.

A scope never reaches another environment. Tools that act (`terminal`, `screen-control`, `gossip-sync`, `jobs`) are for the machine itself only, and so are `certs-coverage` and `jobs-view`, which only read: what it
reads is a machine's own account of itself, in its own words, and another machine's would be a stranger's text in this one's context.

### What can never be granted

Whatever the name or the scope, a grant of any of these is refused, naming the field, by the API, the command line and a Vagrantfile
that asks for it: managing MCP tokens; everything that decides what a machine may reach on the network (`egress`) or sign with
(`ssh-agent`); this feature's own grants; changing policies or settings; creating, changing or destroying machines,
environments, snapshots and boxes; anything that reaches the host's files or runs a command outside the machine; plugins'
and Gossip's decisions about what leaves the host; making, importing, revoking or granting a certificate, and what HTTPS inspection trusts of servers. `wei introspect tools` prints the list with the reasons.

## What the machine sees

`tools/list` shows only the granted tools. Each description says the scope ("only this machine (shop/web)"), and the arguments that
the scope fixes are not offered: with `self` the machine and environment are not arguments at all. A call to a tool that is not
granted, or that does not exist, or with an argument the scope does not allow (another machine, another environment) is
refused with a message that names what is granted. There are limits on message size, the number of calls per minute and at once,
and the time a call may take; they are in [configuration.md](configuration.md).

When the grant is **revoked**, the next call is refused and what the machine opened with it (terminals, screens) is closed.

## From a Vagrantfile

A Vagrantfile can turn the endpoint on and **ask** for tools. What it asks for is shown to you as a proposal; nothing is granted
until you adopt it.

```ruby
config.vm.provider :incus do |i|
  i.mcp = true                                  # the endpoint is on (it lists nothing until you grant)
  i.introspection = [
    "observe",                                  # a group, at the scope self
    "screen_screenshot@environment",            # a tool, at a scope
    { tool: "usage_get", scope: :machines, machines: ["db"] },
  ]
end
```

```sh
wei introspect list web                         # proposals show as [pending]
wei introspect adopt web                        # grant them all (or --id ip_...)
wei introspect decline web
```

A request for what can never be granted, or for a scope a tool does not have, makes the Vagrantfile fail when it is stored,
naming the setting. The daemon's `introspection.spec` says what requests count for: `propose` (the default, as above), `honor`
(they are grants, after the same checks and the daemon's caps; you can still revoke them) or `ignore` (they are shown as ignored).

## A container or a virtual machine

An AI agent can work in either, and both are supported. The endpoint, the grants, the limits and the log are the same, and the isolation
settings that keep the machine from reaching what it should not ([egress.md](egress.md)) are not refused for either (they are tested on containers; virtual machines are not tried). What differs is the machine:

| | Container (the default) | Virtual machine (`incus.type = "vm"`) |
|---|---|---|
| The wall around the agent | Namespaces and limits of the host's own kernel: the machine's programs are processes of the host, and the kernel is shared. | Its own kernel behind the hardware's virtualisation: a stronger wall, which is what you want for code you do not trust to share your kernel. |
| Cost | Starts in seconds, little memory, needs nothing special. | More memory, a slower start, and it needs KVM ([install.md](install.md#requirements)). |
| What an AI client sees | A **desktop**, with windows and a clipboard ([mcp-screens.md](mcp-screens.md)). | The **console**, pixels and a keyboard only. A Windows machine is always a virtual machine ([windows.md](windows.md)). |
| How far it has been tried | Tested, including isolated machines against a real Incus. | Tested less: see [features.md](features.md), which says which parts. |

Neither is a promise that the agent can do no harm. Whichever you pick, give the machine only the grants it needs, isolate it
(`isolation = :peers` or `:alone`) when it should not roam the network, and share only the folders it must change: a synced folder is
the host's own files, written by the agent.

## When a machine is destroyed

Your decisions belong to the machine, not to its name: `wei destroy` forgets the machine's grants, what you chose for its endpoint and the
proposals you declined or revoked. A machine that the next `up` makes under the same name starts with nothing granted, and what its
Vagrantfile asks for is a new proposal that you confirm (or, under `introspection.spec: honor`, the daemon grants as it does for any new
machine). Removing the environment forgets the grants of all its machines. Halting, reloading, suspending and re-provisioning keep them.

## In the web UI

The **Settings** tab of a machine has an **Introspection** section. The machine's Overview shows only whether the endpoint is on, a word for its state when it is not *Connected*, and how many proposals wait, with a **Settings** link to the section. The switch turns the endpoint on or off (**Use the Vagrantfile's** goes back to
what the Vagrantfile says), and beside it is its state: *Off*, *Waiting* (the machine is not running yet), *Connected*, *Not supported*, *Error*
or *Turned off in the daemon*, with the reason. When it is connected the section shows the command that tells the AI agent about it
(`claude mcp add wei -- /usr/local/lib/wei/wei-agent mcp`), with a copy button.

- **What the Vagrantfile asks for.** Each proposal says the tool or group, the scope and its state; **Adopt** makes it a grant of yours,
  **Decline** leaves it ungranted (a declined one can be adopted later), and with two or more waiting there are **Adopt all** and
  **Decline all**. A proposal that can't be granted (a tool that can never be, a scope too wide, outside the daemon's `introspection.allow_tools` or
  `max_scope`) says why and has no **Adopt**.
- **What the AI agent may use.** The grants, each with its scope, whose it is (the Vagrantfile's or a person's) and **Revoke**. A grant that the
  daemon holds back says why. A grant of the scope **environment** or **machines** always shows the warning: *Every machine of this
  environment: its AI agent can read what they show and log: screens, terminals' text, logs. Private data and secrets may be among it.*
  A grant of `terminal` says *It can type into a terminal of this machine, as the machine's user.*, and one of `screen-control` that it can click and type in the machine's desktop.
- **Grant.** A form with the groups and the tools the daemon's table has (the names that can never be granted are not in it, and are listed under *What can never be granted*), and
  the scope: *This machine only*, *Named machines of this environment* (with the machines to tick) or *Every machine of this environment*. Only the scopes
  that the choice allows are offered, and choosing a wide one shows the warning above before you press **Grant**.
- **Calls the AI agent made.** The last calls, refused ones included, with the scope each ran under, the result and how long it took.

![The Introspection section of the machine db: the endpoint on and connected, a proposal for observe that was adopted and one for usage_get on web that waits with a warning, the grant of observe with Revoke, the form that adds a grant, and the Requests from machines tray over the corner of the page with the card of the waiting proposal.](images/web-ui/machine-introspection.png)

*The Introspection section of a machine.*

When a Vagrantfile asks for tools, a card in the **Requests from machines** tray names the machine, repeats the warning for the scopes that need it, and has
**Adopt** and **Decline** for all it asks (the Introspection section of the machine's Settings tab decides one by one; the card links to it). The shield counts the cards; the page's title counts signature
requests only, because a proposal can wait as long as you like. Nothing is granted by a card that you ignore. Over plain `http` from another
computer the page does not grant, revoke or adopt.

## The commands

| Command | |
|---|---|
| `wei introspect` or `list [name ...]` | The endpoint's state, the grants (with whose they are), the proposals, and how many calls were made, refused or failed. |
| `grant TOOL [name ...] [--scope self\|machines\|environment] [--peer NAME] [-y]` | Grant a tool or a group. `--peer` (repeatable) names machines for `--scope machines`. |
| `revoke TOOL [name ...] [--scope S]` | Take away every grant that names TOOL (or only the one at that scope). |
| `adopt` / `decline [name ...] [--id ID]` | Decide what the Vagrantfile asks for. |
| `endpoint on\|off\|default [name ...]` | Turn the endpoint on or off whatever the Vagrantfile says; `default` goes back to what it says. |
| `tools` | The groups and tools, and what can never be granted. |
| `log [-n N] [--machine NAME] [--all]` | The calls: time, machine, tool, the scope it ran under, the result. |

All take `--env NAME`. Only a person decides: the commands refuse to run through a plain-`http` address of another computer.

## The log

`wei introspect log` (and `GET /introspection/log`) has every request of a machine's AI agent: the machine, the method, the tool, the
scope the call was allowed under, the result (`ok`, `refused`, `invalid`, `error`, `timeout`, `limited`, `too_large`, `cancelled`),
how long it took and how many bytes went each way. It does not have what was asked or answered. The daemon keeps the last
`introspection.log_entries` in memory and writes each to its own log.

## If it does not work

`wei introspect list` says in what state the endpoint is:

| State | Meaning |
|---|---|
| `off` | Nothing turned it on: `wei introspect endpoint on NAME`. |
| `waiting` | The machine is not running yet, or has not finished its setup; the daemon connects when it can. |
| `connected` | Up. If the AI agent still sees no tool, nothing is granted. |
| `unsupported` | The guest agent in the machine is older than the daemon (it updates at the next `up`, see [guest-agent.md](guest-agent.md)), or the machine is of a kind that has no such socket (Windows guests). |
| `error` | The reason is shown. |
| `disabled` | The daemon's `introspection.enabled` is `false`. |

`wei-agent mcp` says where it looked for the socket when it finds none (`/run/wei-agent-mcp/mcp.sock`, or `$WEI_MCP_SOCKET`, or
`--socket`). `wei-agent mcp --http SOCKET` serves the same endpoint as Streamable HTTP on a Unix socket of the machine, for a
client that wants a URL.
