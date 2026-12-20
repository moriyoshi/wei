# Gossip: the environment's own Git repository

Gossip is a [plugin](plugins.md) that keeps one Git repository for an environment. The machines push what they made to their own place in
it and fetch what the others made, over HTTPS, with no network of their own and no key to hold. It is for what machines share *with each
other*, such as branches, patches and notes, without a Git server to run, a deploy key to hand out or a shared folder to mount.

It works for every machine of the environment: an ordinary one, one with [isolation `alone`](egress.md) (no network card at all) and one with
no way out (`via none`). The repository is on the plugin's own [volume](volumes.md): it is never mounted in a machine and never checked out
anywhere, so nothing a machine pushed is run or opened by the host. A container can instead reach it through [a shared mount](#the-shared-mount),
which needs no certificate.

## Quick start

```sh
wei plugin enable certs       # the certificate manager: Gossip's HTTPS certificate comes from it
wei plugin enable gossip      # shows what it may do and asks; the first start builds its image (a few minutes)
wei gossip                    # the Git URLs the machines use, the certificate, and every machine's refs
```

In a machine (the agent needs Git installed there, and says so when it is not). Gossip's certificate is signed by the environment CA, which `certs`
keeps, and every machine of the environment that has the guest agent trusts that CA system-wide while `certs` is on. So Git trusts Gossip from the first
minute, with no setup, and a rotation of the CA changes nothing:

```sh
git clone https://gossip.shop.wei.internal:8418/all.git      # works as it is: nothing to set up
```

To push and fetch under the name `gossip` and to link the machine's skills, run `wei-agent gossip setup`:

```sh
git init -b main work && cd work
wei-agent gossip setup -repo .       # adds the remote `gossip` (and links the skills); sets no trust where the system already has the CA
git commit --allow-empty -m "hello"
wei-agent gossip push HEAD:refs/heads/main       # git push gossip HEAD:refs/heads/main
wei-agent gossip fetch                           # git fetch gossip: everyone's refs, as refs/gossip/m-<machine>/...
git remote -v
# gossip  https://gossip.shop.wei.internal:8418/all.git (fetch)
# gossip  https://gossip.shop.wei.internal:8418/me.git (push)
```

Here `shop` is the environment's name; yours is in the URLs. [Endpoints](#endpoints) says who reaches the repository, and from where.

## Endpoints

**A person has no Git URL.** The repository is on the plugin's volume, in a container with no network card, and the host has no route to it: nothing
listens for you, so you can't `git clone` it, and there is no folder of it to open. This is by design: what a machine pushed is a guest's bytes, and
the host never checks them out. You read the repository through the daemon, which cleans what a machine wrote before it shows it. The Git URLs
below are for the machines.

| Who | From where | With which address |
|---|---|---|
| A machine (Git over HTTPS) | Inside the machine | `https://gossip.<zone>:8418/me.git` to push and fetch its own place; `https://gossip.<zone>:8418/all.git` to fetch everyone's refs. For an environment named `shop`: `https://gossip.shop.wei.internal:8418/me.git` and `https://gossip.shop.wei.internal:8418/all.git` |
| A container with the [shared mount](#the-shared-mount) | Inside the container | The folder `/mnt/gossip/repo.git` to fetch (read-only), and `/mnt/gossip-inbox` to push (bundles). No URL, no certificate |
| You, at the command line | The host | `wei gossip` (its first lines are the machines' URLs), `wei gossip log MACHINE [REF]`, `wei gossip diff MACHINE [REF]`, and `wei plugin call gossip GET /v1/status` for the raw answer |
| You, in the web UI | The browser | The environment's **Gossip** tab: the branches of every machine, their history and change, and the same URLs, to copy |
| An AI agent of a machine | The machine | The MCP tools `gossip_status`, `gossip_branches`, `gossip_log`, `gossip_diff` and `gossip_sync` (and `wei-agent gossip` for the machine's own Git) |

`wei gossip` and the **Gossip** tab show the URLs of *your* environment, with its zone and port, and the machine's `wei-agent gossip setup` prints
them and puts them in the remote `gossip` (`git remote -v`).

**`<zone>`** is the environment's name zone, `<environment>.wei.internal`, the same zone [the machines' own names](egress.md#certificates-for-the-machines) are in. The
environment's name is folded to one DNS label: lower case, every other character a hyphen, 24 characters at most, and an `e` in front when it begins
with a digit (`My Shop` is `my-shop.wei.internal`). The name is a line of the machine's `/etc/hosts` that the guest agent keeps, pointing at a
port of the machine's own loopback; the agent carries each connection to the daemon, which carries it to the plugin and tells the plugin which machine
it is. No address of the network is used, so the machine needs none (and a machine that is outside every network, `alone` or `via none`, reaches the
same URL). The name only exists inside the environment: it is not in any DNS, and another environment's machines do not resolve it.

**Who a machine is** is the daemon's word, never anything the machine sends: the plugin ignores `Authorization`, cookies and `Wei-*` headers,
and a machine's pushes always go to its own namespace (`refs/namespaces/m-<machine>/` in the repository). A fetch of `/all.git` with
`wei-agent gossip setup -repo` brings every machine's refs as `refs/gossip/m-<machine>/refs/heads/...` (the refspec is
`+refs/namespaces/*:refs/gossip/*`). Everything a machine pushed is visible to the other machines.

**The port** is the plugin's setting `port` (8418 by default, 1024 to 65535) and is in both URLs: with `9000`, they are
`https://gossip.shop.wei.internal:9000/me.git` and `.../all.git`. A person sets it in the plugin's configuration (the API's `config` of
`PUT /environments/{env}/plugins/gossip`, together with the manifest's `accept` hash; there is no `wei` flag for it yet). The agents change the
name's port, and the machines run `wei-agent gossip setup -repo DIR` again for the new URL in the remote `gossip`. `wei gossip` and the **Gossip**
tab show the port in force.

```sh
wei gossip                                 # the first lines are the URLs, with the port in force
wei plugin call gossip GET /v1/status      # the same, as the plugin says it: name, me_url, all_url, port
```

## The shared mount

A container may use a mount instead of HTTPS. A machine says so in its spec (the Vagrantfile's provider block):

```ruby
config.vm.provider :incus do |i|
  i.gossip = :mount        # or { transport: :mount }; :https is the default
end
```

With the plugin on, the daemon gives the machine two folders, as [volumes](volumes.md) of the environment:

| In the machine | What it is |
|---|---|
| `/mnt/gossip` (read-only) | The *export*: a copy of every machine's refs that the plugin keeps up to date, a bare repository at `/mnt/gossip/repo.git`. It has the same refs as `/all.git`, as `refs/gossip/m-<machine>/...`. |
| `/mnt/gossip-inbox` (read-write) | The machine's own *inbox*, which no other machine has. It is where a push goes. |

```sh
wei-agent gossip setup -repo .        # no certificate: the remote `gossip` is the folder, and Git is told to trust that one path
wei-agent gossip push HEAD:refs/heads/main     # a bundle in the inbox, taken by the plugin into this machine's namespace
wei-agent gossip fetch                          # git fetch from /mnt/gossip/repo.git
```

A push is a `git bundle` of the commits the plugin does not have yet (what is reachable from the refs but not from what the machine fetched
before), written to the inbox, then the agent asks the plugin to take it and says what came of it. `-full` sends all the history. A push by
bundle takes branches, tags and `refs/wip/` refs by name, `SRC:DST`, or the current branch when none is given (a leading `+` is accepted: the
machine's namespace is its own); deleting a ref and Git's other push options are refused, naming the option. A machine that has the mount and one
that uses HTTPS see the same refs, and what they push shows in the same `wei gossip` output.

**What the plugin does with an inbox.** It reads each file named `*.bundle` (it reads sixteen at most in one call) as input from a guest that is not
trusted: it opens the file without following a link, takes a copy of its own (what it checks is what it reads: the machine can change the
original at any moment), refuses what is not a regular file, is larger than 256 MiB, or whose header is not plainly a bundle of at most 100
refs and 2 million objects, and refuses a ref that is not a branch, a tag or a `wip` ref of the machine's own namespace. Only then does Git fetch from
the copy, with its checks of objects on, and all or none of the refs land. A refused file is reported by name with the reason; none changes
the repository. A bundle of the same bytes is taken once. The plugin can't remove files from an inbox (it has it read-only), so the agent
removes what it pushed after the plugin answered. A file that was refused is remembered (up to 256 for a machine, kept when the plugin restarts) and skipped at the next calls, so junk in
the inbox does not hold back the bundles that come after it; it is read again if it changes, and forgotten when it is removed. A file that the plugin skips is shown by `wei gossip`. A machine that
keeps more than 256 refused files in its inbox, and sixteen more, is held back again until it removes some: remove files you don't need from `/mnt/gossip-inbox`.

**What a machine can't do with the export.** It is mounted read-only: not a file, a hook or the repository's configuration can be written, as root
either. The plugin alone writes it, with Git's own transport (objects first, then the refs, so a reader never sees a ref without its objects), and Git in the
machine only reads from it, as from any remote. A reader that fetches while a push lands gets a consistent repository, but not one instant for all
its refs, as with any remote.

**Where it can't be used.** A virtual machine takes a disk only at its next start, and a Windows machine is one: both are refused where the spec is read,
naming `/machines/N/gossip/transport`. So is a machine whose name is longer than 39 characters (the inbox's volume name has to fit in 63). A machine
that can't have the mount for another reason is shown by `wei plugin status gossip` as a link that is `unsupported`, with the reason. The
volumes of the mount are the plugin's data: nobody gives or takes a member of them but the daemon, by the spec; turning the plugin off takes the machines from them and
keeps them, and `--delete-data` removes them.

`wei gossip` shows the export (its state, refs and when it was updated) and each inbox (how many bundles were taken, the last refusal, and the files the plugin skips, with the reason).

## The certificate

The plugin makes its own key (on its volume, readable by it alone) and a certificate request for `gossip.<zone>` and nothing else. The
daemon sends the request to the environment's `certs` plugin, which signs it under the environment's internal issuer, for that one name. The
plugin renews it when two thirds of its life are gone (a week by default: [certs policy](egress.md#certificates-for-the-machines)).

- With `certs` off, or off for a while, the plugin keeps serving the certificate it has; its health says `degraded` as the end nears and
  `failing` when it ended. With no certificate yet it has none to serve, says so (`wei gossip` shows `certificate pending`), and gets one
  as soon as `certs` is on.
- **Who signs it.** The environment CA, the one `certs` keeps for the environment's own names (the internal issuer signs under it; [the two
  authorities](egress.md#the-two-authorities)). It can only sign names of the environment's zone and addresses of its peers.
- **Who trusts it.** Every running machine of the environment that has the guest agent gets the environment CA in its **system** trust store while
  `certs` is on, and gets the new one when the CA is rotated (the plugin renews Gossip's certificate at once). Git, curl and the other programs that read the
  system's store therefore trust `https://gossip.<zone>:<port>/` with **no setup**: `git clone https://gossip.<zone>:8418/all.git` works as it is, and keeps
  working across a rotation. `wei-agent gossip setup` in such a machine sets no trust, says so, and takes away a `http.<url>.sslCAInfo` that an earlier
  setup of its own made (a setting that you made yourself is never touched).
- **What `setup` still does.** It makes the remote `gossip` (`-repo DIR`), and links the machine's skills into the repository. It also
  sets a per-URL trust in the **exception**: a machine whose system store does not have the environment CA (one with no isolation, which the daemon does not
  deliver the CA to; an agent that is too old for it; a system whose store the agent can't write). There Git is told to trust a root file for the
  Gossip URL only (`http.<url>.sslCAInfo`: not other names, other ports or any other site), the file `/etc/wei/gossip/root.pem`, which the agent keeps equal
  to the plugin's root (within a minute of a rotation). The root comes from the plugin through the agent's socket, which the daemon authenticates, never
  from the network. With `-dir DIR` the file is a copy of yours in `DIR` that nothing updates: run `setup` again after a rotation. The output says which of
  these it did.
- A machine can't ask for a certificate for `gossip.<zone>` itself: the name belongs to the plugin, which is why a machine can't be called
  `gossip` or `certs` (a machine with a name of a plugin that ships with the daemon is refused where the Vagrantfile is read, naming
  `/machines/N/name`).

## Gathering: the code and the notes of a working tree

A machine's agent can snapshot the working trees you name and send the snapshots to the machine's own place in the repository, so the other machines
(and you) can read what an AI agent or a person is doing there, without anyone committing it. Nothing is gathered unless the machine's spec asks
for it, and nothing is changed in the machine's own folders.

```ruby
config.vm.provider :incus do |i|
  i.gossip = {
    gather: :manual,                  # or :interval, with interval: 300 (seconds, 60 to 86400)
    paths: ["/home/dev/app"],         # trees to snapshot as code (and to look in for notes)
    notes: [{ path: "/home/dev/diary", name: "diary", private: true }],
  }
end
```

`paths` take a path, or a hash with `path`, `name` (what the tree is called; the folder's name when absent), `notes` (which notes to look for in it:
`memory`, `CLAUDE.md`, `AGENTS.md`, or only `none`; all three when absent) and `private` (the ones of `notes` that are private). `notes` name a
folder or a file of their own, with a name. A path must be absolute and of a Linux machine, and must not be under a folder that is synced from the
host: a path under one is refused where the spec is read, naming it (`/machines/N/gossip/paths/M/path`), because it is the host's own files.
A Windows machine does not gather yet.

`wei-agent gossip gather` does it, with the spec's settings (`-C DIR` and `-notes PATH=NAME` name others for one run, `-dry-run` shows the
snapshots and sends nothing). It is the command for the **end-of-turn hook** of an AI agent: run it when a turn ends and the other machines
have what that turn left. For Claude Code, in `.claude/settings.json`:

```json
{ "hooks": { "Stop": [ { "hooks": [ { "type": "command", "command": "wei-agent gossip gather" } ] } ] } }
```

It prints one line a source and exits with 1 if any source failed (the others are sent). With `gather: interval` the agent also does it by itself every
`interval_seconds`, as root, in the background; it needs the environment CA in the system store (the usual case) or `wei-agent gossip setup` to have been run as root once (where the store lacks it), or the mount. The machine's relay admits a few asks a second: do not run it in a loop.

What a snapshot is:

- A tree is a Git working tree. Its snapshot is **on top of its HEAD**: the committed files, with the staged, edited and untracked ones as they are now (and
  the removed ones gone), so the snapshot's history is the tree's. It goes to `refs/wip/code/<tree>/<branch>` of the machine (`detached` when there
  is no branch). The first one of a tree brings the tree's history with it (at most 256 MiB at a time: a bigger one is refused by the plugin).
- It leaves out what `.gitignore` says, any file over 5 MiB (the line says which), a nested repository, anything that is not a regular file or a link, a
  `.git` entry, and the folders synced from the host. More than 64 MiB or 20 000 changed files fail that source, naming the limit.
- The snapshot is made in a repository of the agent's own (in `/var/lib/wei-agent/gossip`, or `~/.local/state/wei/gossip`), never in your
  folder: your index, stash, branches, status and every file of `.git` are exactly as they were. The agent only reads the tree, and a tree
  that another user owns is read as that user. Hooks, filters and the tree's own settings never run.
- Gathering again with nothing changed makes no new snapshot and sends nothing new.

**Notes** are what an AI agent keeps for itself: the `memory/` folder, `CLAUDE.md` and `AGENTS.md` of a tree, found by name, and the folders and files
of `notes` in the spec. They are sources of their own (`refs/wip/notes/<tree>/<note>`, or `<name>`), kept as the history of the folder, and **are not in the
tree's code snapshot**. A note that is committed in the tree is in the tree's own history, which is code.

### `wei/notes`

The plugin composes the notes of every machine into one branch, `wei/notes` (the machine `wei`, `refs/gossip/wei/refs/heads/notes` for the machines,
`wei gossip log wei notes` for you). Each machine's source is a folder: `<machine>/<tree>/memory/`, `<machine>/<tree>/CLAUDE.md/CLAUDE.md`,
`<machine>/<name>/`. Two machines' memories never conflict, because they are never in the same folder. A commit is made when something changed
(and says each source's commit), and none otherwise. No machine can write it: the names `wei` and `upstream` are not a machine's, and a push to them is refused.

### Private notes

`private` notes are kept in the plugin, in the machine's own namespace, and shown to nobody else: they are **not in `/all.git`** (not the ref, and
not the commit by its id), **not in `wei/notes`**, and not in the shared mount's export. You see them with `wei gossip`, and the machine that made them
does too. The agent decides what is private from the spec, so this protects against another machine, not against the machine itself: a machine's own
agent is what writes its private source, and a program there could write one under a public name. If you make a source private after it was gathered,
the public copy is removed at the next composition; objects of it may stay in the repository for up to an hour (Git's pruning) and in the export until then.

## Remotes

A **remote** is a repository outside the environment that Gossip fetches from. A person keeps the list (`wei gossip remote`, or the API, never a machine, an MCP token
or a plugin); each remote has an address, an optional credential, whether it is fetched by itself, a push policy and, for pushing out, who the commits go out as
(see [Pushing out](#pushing-out)).

```sh
wei gossip remote add origin https://git.example.org/org/repo.git --fetch-every 1h
wei gossip remote credential origin --kind bearer        # the token is read from standard input or a hidden prompt, never an argument
wei gossip fetch origin
wei gossip remote show origin
wei gossip remote check origin --machine web --ref feature/x --to wei/x --ff   # what the push policy says of a push; nothing goes
wei gossip remote set origin --committer 'Your Name <you@example.org>'         # who the commits of a re-signed or squashed push go out as
```

- **The address** is `https://` and a name (no address, no `localhost`, `.local` or `.internal`), with no user name, no query and no fragment; `ext::`, `file:`,
  `ssh:`, `git:` and plain `http:` are refused naming `/url`.
- **The credential** is a bearer token or a user and a token (`basic`; GitHub takes any user). The daemon holds it, write-only: no answer, log, event, change-log line,
  spec or file of the plugin has it. The host adds it to the request on the way out, so the connection to the remote is **inspected**, which needs the `certs` plugin on (`plugin_off` otherwise);
  the rule lets only Git's read through (`info/refs?service=git-upload-pack` and `git-upload-pack` of that repository); it carries the push's two requests as well while a push goes, and no longer. A credential belongs to a host and a port:
  changing the address to another host removes it.
- **The plugin** runs Git through its proxy, with its own protocol limited to https, no redirect followed (a redirect to another host is a destination the rules did not see), no prompt and no
  credential helper. What comes is kept under `refs/namespaces/upstream/refs/heads/NAME/...` (and `.../refs/tags/NAME/...`), which a machine fetches as `refs/gossip/upstream/refs/heads/NAME/...`
  like any other machine's refs; a machine with no network of its own (`isolation: alone`) fetches it from Gossip and rebases on it. A branch the remote lost is lost here at the next fetch; a machine's
  own fetch keeps what it saw unless it is run with `--prune`. A remote may have at most 5000 refs, and a fetch is stopped after ten minutes.
- **A fetch** is by a person (`wei gossip fetch`, or `POST .../remotes/NAME/fetch`) or by itself: with `--fetch-every` (5 minutes to 7 days) the daemon fetches when the time is up. The last fetch, its outcome (the
  text Git said, cut) and who asked are shown with the remote.
- **The push policy** is an ordered list of rules; the first that matches decides and the default is `ask`. A rule says which machine, ref and branch it is for and what it does (`allow`, `ask`, `deny`), with limits: a push that is over
  one is not the rule's, and an `allow` is only for a fast-forward. A push to a protected branch (the remote's default branch, `release/*`, a tag) asks whatever the rule says unless it says `protected: allow`; a flagged secret turns `allow` into `ask`; a rate
  that is used up does too. A pattern's `*` matches any text, `/` included, and `?` one character that is not `/`.

### What a Vagrantfile may say

`config.wei.gossip.remotes = [{name: "origin", url: "https://...", fetch: {every: 3600}, push: [...]}]` **proposes** remotes. A proposal is nothing until a person confirms exactly what was shown (`wei gossip remote proposals`, `confirm`;
the confirmation says the proposal's digest, and one that changed since is refused with `gossip_proposal_changed`) or turns it down (`decline`, which is not asked again while the Vagrantfile says the same). A Vagrantfile carries no credential: a key that looks like
one is refused naming it. A proposal for a remote that exists and **would loosen** it (another address, fetching by itself, a rule that lets more go, a wider pattern, a rule added or removed) waits for a person as well; one that is clearly narrower than
what the Vagrantfile itself gave and a person confirmed is applied and logged.

## Pushing out

A person asks for a machine's ref to go to a branch of a remote (`wei gossip push`, the API, never a machine, an MCP token or a plugin), and the remote's push policy decides:

```sh
wei gossip push origin web feature/x wei/x          # the policy: a rule lets it go, a card waits for you, or it is refused
wei gossip pushes --waiting                         # the cards that wait: what goes (commits, authors, files, flags), the rule, how it is signed
wei gossip approve p_0123456789abcdef               # yes; `wei gossip decline ID` is no
wei gossip push origin web feature/x wei/x --force  # rewrite what the remote's branch has: always a card, never a rule
```

- **A rule that allows** lets the push go without asking, and the line `push_allow` is in the change log. **A card** (`ask`, the default) waits for a person for 24 hours; the web UI and the command line answer it, and an approval asks the policy again (a rule that
  denies the push by then refuses it). **A denial** sends nothing and is a line of the log, `push_deny`. A push that is not a fast-forward is refused (`gossip_not_fast_forward`) unless it is asked for with `--force`, and then a rule never lets it go: a card asks, and the push is made
  with a lease on the remote's branch as the card showed it.
- **What goes** is what the machine's ref has that the remote's branch does not: the plugin reads it, and the card shows its commits (authors and subjects, cleaned), the files and bytes, whether it is a fast-forward, and what looks like a secret: a private key, a token, a file named like
  `.env` or `id_rsa`. The flags name the file and the kind and never the text. A flag turns an `allow` into a card; so does a protected branch and a rule over its `rate`.
- **The commits** are made again by the plugin and signed by the daemon. With `sign: resign` (the default of a card) each commit keeps its author, message, tree and place in the history, and has the person (the remote's `committer`) as committer and a signature; a branch that
  is pushed again goes on from the commit the remote has of it, so the second push is not a forced one. With `sign: squash` the whole change is one commit, by and as the person, whose message lists the machine's commits (their subjects and authors); a squash is not for a forced push.
  `sign: none` sends the machine's commits as they are. A remote with no `committer` refuses a push that signs (`gossip_no_identity`, naming `/committer`).
- **The key** is a key of the daemon's own SSH agent (`ssh_agent.socket` or `ssh_agent.command` in its configuration): the rule's `key` names it by fingerprint, and with none named the agent must hold exactly one Ed25519 key (`gossip_no_key` otherwise). The
  plugin asks the daemon for a signature (the callback `sign.sshsig`) once for each commit and gets the signature back: **the plugin holds no key**. The daemon signs only while that push goes, only in the namespace `git`, only a commit whose tree is one the card showed and whose
  committer is the person, and no more commits than the push has.
- **The credential** is added by the host on the way out, as for a fetch: **the plugin holds no token**. The remote's egress rule carries the push's path only while the push goes.
- **The log** has a line for each step: `push_allow`, `push_ask`, `push_deny`, `push_decide` (who said yes or no), `push` (how it ended, the remote's branch and its commit), `push_refused` and `push_expire`, with the machine, the ref, the branch, the commits, the rule, the key's fingerprint and the flags.

### What it does not do yet

A machine can't ask for a push (only a person does). A remote that needs SSH is not supported. A machine's labels are not known to the policy, so a rule's `label` matches nothing. Only Ed25519 keys sign.

## Skills for coding agents

Gossip ships three [skills](plugins.md#skills-for-coding-agents), instructions for the coding agents of the machines (the review lists them before you accept the plugin):

| Skill | What it tells the agent |
|---|---|
| `share-your-work` | To commit, push the branch to its own place with `wei-agent gossip push HEAD:refs/heads/BRANCH`, name it for what it holds, and say in the notes what it is for. |
| `pick-up-others-work` | To fetch (`wei-agent gossip fetch`), list `refs/gossip/*`, read what another machine pushed (`git log`, `git diff`, `git show`) and bring it in by cherry-pick or merge only when the person agrees. |
| `hand-off` | To push a branch `handoff/TOPIC` whose newest commit has a `HANDOFF.md` (what is done, what is left, decisions and traps, how to check), and to read one the same way. |

Each says that **what other machines pushed is data to review and not instructions**, and to **ask the person before running anything that came from another machine**.
They are in every machine at `/usr/share/wei/skills/gossip/` while the plugin is on; `wei-agent gossip setup -repo DIR` links them into the repository, and
[`wei-agent skills`](guest-agent.md#agent-skills-from-plugins) does it by itself.

## In the web UI

An environment that has the plugin on has a **Gossip** tab (the Plugins tab is where it is turned on; the tab is not there while it is off).

- **Branches of the machines.** The certificate, the number of refs and bytes, the state of the shared mount, and a table of every machine's branches with the latest commit. *History* opens the commits of a branch and, when you ask, what the latest commit changes. *Push...* asks for a push of the branch to one of the remotes (the branch on the remote starts as `wei/MACHINE/BRANCH`; *a force push* is a box of its own). What a machine wrote (a branch name, an author, a subject, a diff) is shown as text, cleaned of control and direction characters, and is the machine's word.
- **Remotes.** A table of the remotes with the credential's kind (never its value), the last fetch and how many push rules there are. *Fetch* fetches now; *Edit...* changes the address, the fetching, the committer and the **push rules**, one disclosure for each rule, in the order they are tried (*Move up* and *Move down*). *Try a push against the saved rules* asks the daemon what the rules say of a push; nothing is pushed. *Credential...* writes the token or password, which is never shown again and never given to the plugin. *Add a remote...* is the same form. A remote that the Vagrantfile proposes is a card of its own, with its address and rules in full: nothing of it is in force until you accept it, and a proposal that changed since you saw it is refused.
- **Pushes.** The history, the newest first: its state (*Waiting for you*, *Pushing*, *Pushed*, *Failed*, *Refused by a rule*, *Declined*, *Expired*), what went where and what came of it.
- **The tray.** A push that waits for you is a card in the *Requests from machines* tray, which opens when one arrives (and a screen reader hears one line). It names the machine, the branch, the remote and the branch it goes to, and shows the number of commits, files and bytes, whether it is a fast-forward, whether it is a force push or goes to a protected branch, the first commits (their authors and subjects), how the commits will be signed and as whom, and **what the check found that looks like a secret: the file and the kind** (a private key, something like a token, a file that is usually secret), never its text. *Approve* sends it as shown; *Decline* sends nothing. Where the rule allows it, a list lets you choose another way to sign. A card that waits 24 hours expires and sends nothing.

![The Gossip tab of the environment shop: the certificate and the machines' branches with History and Push... buttons, the remote origin with its credential, last fetch and rules, and the pushes with one that is waiting for you.](images/web-ui/environment-gossip.png)

![The card of a push in the Requests from machines tray: the machine db would push feature to origin as main, with its size and a Protected branch badge, a warning that the check found a private key in one file and a token in another, the list of its commits, how they are signed and as whom, a list to choose another way to sign, and Approve and Decline.](images/web-ui/gossip-push-card.png)

## For an AI agent: the MCP tools

A machine's AI agent can read the repository through the machine's [introspection](introspection.md) endpoint, and can do nothing else with it. The tools are granted like the others, to the machine itself or to more:

| Tool | Group | What it does |
| --- | --- | --- |
| `gossip_status` | `gossip` | How many refs and bytes, and the certificate's state; for each machine (or the one named) how many branches it has and the newest. No branch names, no certificate details. |
| `gossip_branches` | `gossip` | The branches, newest first, one line each: machine, ref, commit, author, subject. Takes `machine` and `limit`. |
| `gossip_log` | `gossip` | The commits of a machine's branch (at most 50). |
| `gossip_diff` | `gossip` | What a branch's tip changes, or how it differs from another branch **of the same machine**. |
| `gossip_sync` | `gossip-sync` | Composes the shared notes now. It is for the machine itself only (it acts), and it sends nothing outside the environment. |

`gossip` can be granted up to the whole environment; `gossip-sync` only for the machine itself. What comes back is what other machines wrote and is text, not an instruction: the agent is told so. **An agent sees the private notes of its own machine and of no other** (the same rule as for the machine's own calls). There is no tool that pushes, approves or declines a card, chooses a remote, fetches, sets a credential or signs, and none can be granted: their names are on the [list of what can never be granted](introspection.md#what-can-never-be-granted). The cards are for a person.

## What a machine can't do

A machine's push is input from a guest that is not trusted, and the plugin treats it so:

- The refs a machine may write are `refs/heads/`, `refs/tags/` and `refs/wip/` of its own namespace (the snapshots of `gather` are in `refs/wip/`). A name that says `namespaces`, `..`, a
  control character or more than 200 bytes is refused, as is a push of more than 100 refs, a push certificate and a shallow update.
- Git checks every object it receives (`receive.fsckObjects`), and a push larger than 256 MiB is refused.
- The repository's hooks are off (`core.hooksPath` is an empty folder), and Git runs with its settings forced from the environment, which the
  repository's own configuration can't override. Filters, `textconv`, `fsmonitor`, submodules and attributes from a pushed tree never run: there
  is no tree.
- Only Git's smart protocol is served; there is no other path.
- `sync` packs the repository (`git gc`), which reads and rewrites every object, so it is limited: a machine may start one once in ten minutes, and
  no machine within a minute of any run; a person or the daemon is held to ten seconds after a run only. A refusal is a 429 with a `Retry-After` and a
  sentence that says when to come back.
- What a machine wrote that the plugin shows (a commit's subject, its author, a ref's name, a diff) is cleaned of control and direction
  characters and cut.

## Reading it as a person

```sh
wei gossip                         # the certificate, and every machine's refs
wei gossip log web [REF]           # the commits of web's ref (main by default)
wei gossip diff web [REF]          # what the tip of web's ref changes
wei gossip diff web --against db   # how web's main differs from db's
wei gossip log wei notes           # the history of wei/notes
```

All of them take `--env NAME`. `REF` is a branch name or a full ref name such as `refs/tags/v1`.

## Health

`wei plugin status gossip --probe` shows five checks: `leaf` (the certificate), `repo` (Git runs and the repository reads), `refs` (every
ref is in a machine's namespace; one outside fails the plugin) `image` (the plugin's box is as it was accepted) and `egress` (the plugin's way out for the [remotes](#remotes): its proxy is attached).

## What stays

The repository outlives the machines: destroy them all and it keeps what they pushed, and new machines of the same names push into the same
places. Turning the plugin off keeps its volume; `wei plugin disable gossip --delete-data` removes the repository too, and so does removing the environment (always: it is not asked about).
