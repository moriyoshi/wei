# Plugins: services of an environment

A plugin is a **service of one environment**. It runs in a container of its own, keeps what it knows in a
[volume](volumes.md) of the environment, and answers the machines of the environment and you through the daemon. It is not a machine: it
is not listed with the machines, you can't log in to it, and it has **no network card**, so it reaches nothing on the network, the
machines included. The daemon is the only way in and the only way out.

Plugins come from two places:

- **Built in.** The daemon carries each of these inside itself, with a manifest that is part of the daemon's own code. This build has these.
  `certs` (the certificate manager) is the authority that [HTTPS inspection](egress.md#looking-inside-https) uses,
  with its log of what it issued and what the environment trusts of the servers the proxy talks to. Inspection needs it and is refused
  without it. `gossip` is the environment's own Git repository, which the machines push to and fetch from ([gossip.md](gossip.md)); its HTTPS
  certificate comes from `certs`. `jobs` is the environment's queue for heavy work ([below](#jobs-the-job-queue)). A machine can't be given the name of a plugin that ships with the daemon.
- **Third-party.** A package, a file ending in `.weiplugin`, that someone else made and that you install yourself: the program in it is the
  publisher's, not the daemon's. You read what it asks for, accept or refuse, and it runs in a sandbox that takes away the rest
  ([Third-party plugins](#third-party-plugins)). The daemon fetches nothing and checks for no updates: a package is a file you give it.

Everything below, except the section on third-party plugins and what it says of them, applies to both. People who make packages
read [plugin-authors.md](plugin-authors.md).

## Quick start

```sh
wei plugin                         # the plugins of the environment, and how each stands
wei plugin status certs            # what it may do (its manifest), its state, its machines, its counters, its health
wei plugin status certs --probe    # asks the plugin for its health now
wei plugin enable certs            # shows the manifest and its permissions, asks, then turns it on (-y says you read them)
wei up --enable-plugin certs       # the same, as the environment is made: the plugin is on before the machines start
wei plugin install ./pgbackup-1.2.0.weiplugin   # a third-party package: stores it and shows what it asks for (nothing runs yet)
wei plugin packages                # the packages this computer has stored
wei plugin uninstall pgbackup      # removes a package that no environment has on
wei plugin decline certs           # says no to a plugin that the Vagrantfile lists
wei plugin call certs GET /v1/ca
wei plugin disable certs           # turns it off; its data stays
wei plugin disable certs --delete-data
```

All of them take `--env NAME` (the project's environment by default). **Only a person** turns a plugin on or off: the command line, the
API of a signed-in person and the web UI can; a machine, an MCP client and anything else can't. Over a plain `http` address of another
computer the daemon refuses (`insecure_origin`).

## Turning one on as the machine is made

A plugin that ships with the daemon can be turned on while the machine is created, so that it is there from the machine's first boot. Nothing is
turned on that you did not tick, and nothing is turned on that you did not read:

- **Web UI.** The launch dialog has a **Plugins** group, closed. Open it and tick a plugin: the dialog shows what it may do and what permissions it
  requires, in the words of **Turn on...**, and the button says **Accept and launch**. Launching sends the hash of the manifest that was shown. A
  plugin that needs another one (Gossip gets its HTTPS certificate from the certificate manager) says so, with a **Turn on certs too** button that
  ticks it and shows its own manifest apart; nothing ticks it for you. Once the machine is ready the dialog lists the plugins that were turned on.
  A built-in plugin serves every machine of the environment, and a launch makes an environment of one machine, so there is no scope to choose.
  **Add a machine...** on the page of such an environment ([web-ui.md](web-ui.md#add-a-machine)) adds a machine to it: the plugins that serve every machine serve the new one too, and a plugin with a list of machines shows **Also include the new machine in ...**, unticked, so the list only grows when you say so (`wei env add-machine --plugin-machines NAME`).
- **Command line.** `wei up --enable-plugin NAME` (repeatable) prints the manifest and the permissions of each plugin and asks `[y/N]` **before
  anything is made**; a no, or no terminal to answer on, makes nothing. `-y` accepts what was printed. A plugin the one you name needs is offered
  (on a terminal it asks; otherwise the line says to add `--enable-plugin certs`), never turned on by itself. A plugin that is on in the
  environment already is left as it is. Only the plugins that ship with the daemon can be named; a third-party plugin has a review and machines to
  choose, and is turned on afterwards with `wei plugin enable NAME --machines ...`.
- **API.** `POST /boxes/ID/:launch` takes `"plugins": [{"name": "certs", "accept": HASH}]`, up to 8 (`GET /plugins/shipped` lists the built-in
  plugins with the manifests, before an environment has them). Each entry is checked as `PUT .../plugins/NAME` checks it, **all of them before anything
  is made**, and a refusal names the entry: `/plugins/1/accept` for a hash that is not the manifest's any more, `/plugins/1/name` for an unknown name,
  a name listed twice, or a plugin that is on already in an environment of that name, `/plugins/0/machines` and `/plugins/0/package` for what a built-in
  plugin does not take. The plugins are turned on after the environment is stored and before its machine starts; if a later plugin is refused, or the
  launch fails, the ones turned on are turned off again and their data deleted, so a refused launch leaves no plugin behind. A person only: over a
  plain `http` address of another computer the launch is refused (`insecure_origin`), and a daemon without a plugin service answers `409 plugins_unavailable`.
  The change log has the same `enable` lines as `plugin enable`, made by the person.
- **A box can suggest plugins.** Launching from a box that suggests some opens the dialog with those ticked and the group open, so you read each manifest
  and accept it by launching, or untick it. A suggestion is only a tick: the launch request is what turns a plugin on, and it carries only what is
  ticked. A suggested plugin that this daemon doesn't ship is shown as unavailable and left out. See [catalog.md](catalog.md#suggested-plugins);
  `GET /boxes` lists `suggested_plugins` for each box, `POST /boxes` takes them and `PUT /boxes/ID/suggested-plugins` replaces them.
  A box made from a machine of an environment (**Make a box...**, `wei package`) suggests the built-in plugins that are on in that environment, which you can untick
  ([cli.md](cli.md#package)).

## The manifest

Turning a plugin on is a decision about what it may do, so you read its **manifest** first. `wei plugin enable` prints it and asks; the
web UI shows it in the dialog; the API wants the manifest's hash back, as `accept`. A hash that is missing, or that is not the manifest's
(it changed since you read it), is refused with `400`, naming `/accept`. The manifest says:

- **The container**: its memory and CPU limits, and that it has no network card. Where its image comes from ([The image](#the-image)).
- **The volumes** it keeps data in (`wei-plugin-certs`), their size limit and where the plugin sees them.
- **The endpoints**: each thing it answers, who may call it (`machine`, `person`, `daemon`, `mcp`), the methods and the exact path of an HTTP
  one, where a machine finds it (a socket, or a port of the machine's loopback), and its limits: the largest request and answer, the calls
  a minute, the calls at once.
- **The callbacks**: what it may ask of the daemon. `certs` asks one thing: which programs each machine's agent reported as trusting the environment's root (`egress.trust-coverage`, read only, for its own environment), to answer an AI agent's `certs_trust_coverage`.
- **What it may reach on the network**: nothing.
- **The permissions**: the list of everything above that you are allowed to say yes or no to, in plain words (see below).
- **The health endpoint**: the one it answers when the daemon asks how it is ([Health](#health)).

The manifest is shown and never negotiated: a plugin can't ask for more than it said, and a call to anything it did not list is refused.
A third-party plugin's manifest is the file `plugin.yaml` of its package, with the same parts, and it is read as data from a stranger: a field it does not know, or may not say,
is refused naming it ([plugin-authors.md](plugin-authors.md#the-manifest)). You read it as the daemon words it in [The review](#the-review).

## The image

A plugin's container is made from one of three kinds of image. A **package**'s (a third-party plugin) is the image inside the file, which the daemon unpacks into a form of its own
before Incus sees it ([plugin-authors.md](plugin-authors.md#what-the-daemon-does-to-the-image)). The other two are the daemon's and are named by the manifest:

- **`embedded`** (`certs`): the daemon makes the image itself from the plugin's own program, which is also its init. There is nothing else in it, and nothing to build.
- **`box`**: the image is a **box of the [catalog](catalog.md)** that is the image of that plugin (an entry with `plugin_image: NAME`), and the daemon puts the plugin's
  program in the container every time it starts. A plugin that needs other programs (Git, for one) is made this way. Only an entry that comes with the program can be a
  plugin's image: an administrator's entry with `plugin_image` is left out of the catalog, with the file and the field named (`wei box catalog list` shows it), and the
  image of a plugin is **not offered for a machine** (the catalog lists it as the image of that plugin, and a launch that names it is refused, naming `box`).

With a box, the daemon looks after the box for the plugin:

1. If the box is not built, or was built from another recipe than the plugin's, the daemon **builds it** (an operation like `wei box catalog build`, which you can see and cancel).
   The plugin is `starting` and says so. A host with no way to the network and no built box gets the state `error` with **`image_unavailable`** and the reason; turning the plugin on
   again tries once more. Once the box is built, nothing needs the network.
2. It checks the box against what a plugin's image must be: a Linux container for this computer's architecture, marked as that plugin's image, and a container made from it that has no profile, no network card
   and no `raw.lxc`, with the plugin's account (`wei-plugin`, user id 10001), an init that comes up with no network, and the programs the manifest needs (`needs_programs`, such as `git>=2.39`).
   The program in the container says what it finds (`--selftest`) and the daemon decides. A box that fails is **`image_invalid`**, naming the requirement; the container is removed.
3. It **trusts the first box it builds** for a recipe (its fingerprint is kept with the plugin) and makes the container from that one. A box that was built again has another fingerprint:
   the plugin shows **`needs_review`**, goes on running as it is, and does not start again on the new box until you accept it (the web UI shows both fingerprints;
   `wei plugin enable PLUGIN` shows them and asks; the API takes the new one as `accept_image`, and refuses one that is not the box's, naming `/accept_image`).
   The plugin's hash, which you accept, covers the program and the recipe, so a new program or a new recipe is a new manifest to read.

`wei plugin status` and the web UI say the image's state next to the plugin's: `ready`, `building`, `image_unavailable`, `image_invalid` or `needs_review`. The plugin's health has a check
named `image`, which is `ok` while the box meets the requirements and `degraded` while a new box waits for you.

## Permissions

The manifest lists the **permissions** the plugin requires, one line each, in words: keeping data in a named volume of the environment, asking
the daemon which machines there are, letting the machines of the environment (or AI agents) call an endpoint, reaching a name on the network,
being the thing a daemon feature calls (for `certs`, HTTPS inspection), receiving the OpenTelemetry of the machines (`otlp-sink`, below). The list is not a promise the plugin makes: the daemon **checks that it
is exactly what the rest of the manifest uses** (a plugin that uses something it did not list, or lists what it does not use, is refused when
the daemon starts), and the manifest's hash covers it.

- **Turning a plugin on is accepting its permissions.** `wei plugin enable` prints them and asks; `-y` says you read them. The web UI lists
  them in the dialog, whose button says **Accept and turn on**. The API sets them when the `accept` hash is the manifest's.
- **A plugin that needs another one offers it.** `gossip` gets its HTTPS certificate from `certs`: turning Gossip on while `certs` is off shows a
  notice (without `certs` Gossip serves no HTTPS and shows `certificate pending`) and offers **Turn on certs too**. In the web UI that opens
  `certs`' own dialog, and in `wei plugin enable gossip` it is a question at a terminal (or `--with-certs`). Either way you read and accept
  `certs`' manifest apart from Gossip's; nothing turns `certs` on for you, `-y` alone doesn't, and you may turn Gossip on without it.
- The daemon **stores what you accepted** with the plugin's record and **refuses at run time anything that is not among it**: the volume is
  not made, a call from a machine to an endpoint it was not accepted for is refused (`endpoint_refused`, naming the permission), the plugin's
  callbacks are refused, and a feature that needs the plugin finds it unavailable.
- A new daemon can ship a **manifest that asks for more**. The plugin goes on with what you accepted only; the plugin shows **Permissions to
  review** (the API says `needs_review` and lists `unaccepted_permissions`) until you accept again: the same enable, with the new hash.
  A plugin whose record has no accepted list (one turned on by an earlier build) is in the same state.

## Skills for coding agents

A plugin may carry **skills**: instructions for the coding agents of your machines (a folder with a `SKILL.md` that has a `name` and a `description`,
and plain text files beside it). `gossip` ships three: how to share your work, how to pick up what other machines pushed, and how to hand work off. A skill is
text and nothing else: it holds no program, and the plugin that runs never writes it.

- **The review lists them.** Turning a plugin on shows **Gives your machines' coding agents these instructions**, with each skill's name, what it says it is for
  and its size, in the web UI's dialog (**What it may do**), in `wei plugin enable` and in the API's manifest (`skills`). Open one to read it in full: the
  web UI's list unfolds it, `wei plugin skill PLUGIN SKILL` prints it (`--package DIGEST` for a package you stored and did not turn on yet), and
  `GET /plugins/PLUGIN/skills/SKILL` answers it. A third-party plugin's words are its publisher's, shown as text. The manifest's hash covers every file of
  every skill, so accepting the manifest is accepting the skills, and a new text is a new manifest to accept.
- **Where they appear.** While the plugin is on, **every machine of the environment** has each skill as a read-only folder at
  `/usr/share/wei/skills/PLUGIN/SKILL/` (`C:\ProgramData\wei\skills\PLUGIN\SKILL\` on a Windows machine), also machines made later. The daemon copies the
  text from the package into one volume of the environment for each skill (`wei-skills-PLUGIN-SKILL`); the volumes are the plugin's and appear in the
  [Volumes list](volumes.md) as such, and you can't change or delete them while the plugin is on (and they don't count toward the limit of volumes).
  An upgrade of the plugin writes them again; turning the plugin off removes them, from the machines and from the volumes list.
- **Nothing is read by an agent until it is linked.** A coding agent looks for skills in a folder of the repository it works in. In the machine,
  `wei-agent skills link -repo DIR` makes a link to each skill at `DIR/.agents/skills/PLUGIN-SKILL` and `DIR/.claude/skills/PLUGIN-SKILL`, and
  `wei-agent skills unlink -repo DIR` takes those links away; `-home` does the same for `~/.claude/skills` and is for when you ask for it.
  [The guest agent's page](guest-agent.md#agent-skills-from-plugins) has the details. `wei-agent gossip setup -repo DIR` links Gossip's skills in the repository it sets up.
- **What a skill is not.** It does not run, and what it says is the plugin's (a third party's: its publisher's), not the daemon's. The agent in the machine
  decides what to do with it, as with any file of the repository. Gossip's say that what other machines pushed is data to review and not instructions.

## A way out

A plugin has no network. A first-party plugin may list `egress` entries in its manifest (`egress: [daemon]`, or `HOST:PORT` for a place it asks to reach); each is a permission
(`egress:daemon`, `egress:HOST:PORT`) that you accept when you turn it on, and the plugin then has a proxy of its own through the [egress feature](egress.md#plugins):
the questions, the rules and the audit are the ones of a machine's. What it reaches is only what the manifest asks for, what the daemon makes a rule for on your
word (a Gossip remote) and what you allow. A third-party package can't list `egress` yet.

## Health

Every plugin answers a **health endpoint** that the manifest names. It says `ok`, `degraded` or `failing`, and a list of **checks**: each has
a name, a state, a short sentence, and optionally a number with its unit and the time it last changed. `certs` checks its root and issuer
certificates (present, days left), its issuance log (writable, size) and its trust list (readable, how many anchors and pins).

- The daemon asks **right after the plugin starts, every 10 seconds while it runs** (3 seconds to answer), and when you ask (`wei plugin
  status --probe`, **Check now**, `POST .../:probe`; at most one probe a second).
- What the plugin says is **its word, and untrusted**: the daemon validates the report (an unknown state or field, a name that is not a name, too
  many checks or too large an answer is refused), strips control characters and clips each sentence. A probe that fails (no answer, too slow, an
  answer that is not understood) is a failing health with a check named `probe`.
- The daemon keeps the last answer and the **last 50 changes** it saw, in memory: a daemon that restarts begins again. The change log keeps the
  changes of the plugin as a whole (`wei changes --kind plugin`).
- The overall state is the worst of what the plugin said and of its checks. A plugin that is not running shows its last answer marked old.
- **Health is for looking at.** It does not stop or restart a plugin, and it does not decide what HTTPS inspection does (that follows whether the
  plugin runs, as before). A plugin that hangs or crashes is still handled by the timers described under [When it runs](#when-it-runs).

You see it in `wei plugin status`, in the Plugins tab (the checks, and **Recent changes**), and in the `health` field of the plugin in the API.

## Third-party plugins

A third-party plugin is a package that you give the daemon. It carries a manifest, as data, and a finished container image for each
architecture it supports, so **nothing of the publisher's runs until you have read what it asks for and accepted it**, and then it runs in
the sandbox below. The package is a file you give the daemon, or one the daemon fetches from an address **the administrator listed** and **whose digest you
named**; it never looks for a new version and never calls a publisher's address that nobody listed.

### Installing

```sh
wei plugin inspect ./pgbackup-1.2.0.weiplugin        # reads the file and prints what it asks for; no daemon, nothing stored
wei plugin install ./pgbackup-1.2.0.weiplugin        # stores it, prints the review, and stops there
wei plugin install ./pgbackup-1.2.0.weiplugin --sha256 3f9a1c20...64 hex digits... --env shop --enable --machines web,db
wei plugin install ./pgbackup-1.2.0.weiplugin --as backups     # the name you give it here
wei plugin enable pgbackup --env shop                # shows the review again for this environment, asks, turns it on
wei plugin install https://example.com/pgbackup-1.2.0.weiplugin --sha256 3f9a1c20...64 hex digits...   # from an address: see below
```

- **The digest is the package's identity.** The daemon hashes the file (SHA-256) as it stores it. At a terminal `install` shows the digest and
  asks; with `-y` it wants `--sha256` with the digest you expect, so that an unattended install says what it is installing and a swapped file
  fails (`digest_mismatch`, naming `/sha256`, and the bytes are not kept). Get the digest from the publisher by another way than the file.
  The daemon checks the stored file's hash again whenever it imports the image and whenever it starts the plugin; a file that no longer hashes
  to its name is `package_corrupt` and the plugin is not started.
- **Installing is not running.** Storing a package reads it with limits and checks it. It starts no container and asks Incus nothing. A package
  over 1 GiB, with a manifest over 256 KiB, a README over 64 KiB, or that is not what a package is (a link or a second copy of a name in it, a file
  that is not the manifest, the README or an image) is refused with `bundle_invalid`, naming the part. Its image is checked, as it will be unpacked, against the
  digest in the manifest and against the limits (2 GiB unpacked and 200000 entries; `image_invalid`).
- **The same bytes again are the same package.** Two environments use one stored package.
- **In the web UI** the Plugins tab has **Add plugin...**, a file picker. **Over the API**, `POST /plugin-packages` takes the file as the body,
  with `?sha256=` and `?as=`. Only a person can do any of it; MCP clients, machines and plain `http` to another computer's address are
  refused, as for turning any plugin on.
- **Names.** Your name for the plugin is the one in the package unless you give `--as NAME`. It is 1 to 24
  lower-case letters, digits and hyphens, a letter first, and it is the name in the API, in the volume (`wei-plugin-NAME`) and in the
  socket a machine sees. The daemon refuses a name that could be taken for something of its own, with `plugin_name_reserved` naming `/name`:
  the name of a plugin that ships (`certs`, `gossip`), a word that looks official (`wei`, `plugin`, `admin`, `daemon`, `mcp`, `callback`...),
  one that begins with such a name and a hyphen (`gossip-git`), and one that looks like one when you ignore hyphens and confuse `1`, `l` and
  `i`, `0` and `o`, `rn` and `m`, `vv` and `w` (`cer-ts`, `goss1p`). This stops a hurried reading; it is not more than that, which is why
  every list shows where a plugin comes from. A package whose name is one that another installed package has is **another version of that plugin**
  ([Updating](#updating-and-going-back)); the bytes of one package under two names are refused (`name_conflict`, naming `/as`).
- **Where you see it.** Every place that lists plugins says that this one is third-party, next to its name: `wei plugin` prints the publisher
  with *(claimed)* and the first 8 digits of the digest, and the web UI's card has a **Third-party** badge in the warning colour with the same.
  The publisher is the package's claim and is shown as one: nothing of the package, not its title, its description, its README or the
  publisher's address, is ever shown as anything but text, and none is made a link.

### Where a package comes from

- **A file** (`wei plugin install FILE`, the web UI's file picker, `POST /plugin-packages`).
- **An address, fetched by the command line** (`wei plugin install https://...`). The command line downloads the file on your computer and gives the daemon the bytes, as for a file, so
  the daemon needs no setting for it. `--sha256` is **required** (an address is not an identity; the digest is, and the file is hashed before it is handed over). Only `https`; an
  address with a user name or a password in it, or with a `#` part, is refused (and never printed); at most 3 redirects, each `https`, and **a redirect to another host is refused unless you give `--follow`**;
  no compression; at most 1 GiB; 10 minutes.
- **An address, fetched by the daemon** (`wei plugin install https://... --daemon-fetch`, the web UI's **from an address**, `POST /plugin-packages/:fetch` with `{"url", "sha256", "as"}`). Only for an address that the
  administrator **listed** in `plugins.third_party.url_allow` ([configuration.md](configuration.md#third-party-plugins)); anything else is `source_refused` naming `/url`. The daemon connects only to
  **public** addresses: every address a name resolves to is checked when it connects (so a name that answers with one address now and a private one later gets nothing), and a loopback, private, link-local or
  the computer's own address is `address_refused`, whatever the list says. It sends no cookie and no credential, follows at most 3 redirects, each of which must be listed too and `https`, takes 60 seconds and `max_package_mib`
  at most, and keeps **nothing** until the bytes hash to the digest you gave (`digest_mismatch`, naming `/sha256`).
  The check of addresses is the one that guards the machines' network, not a second one.

Where a package may come from is the administrator's say: `sources` (`file`, `url`) in the configuration, and the list of addresses. With `mode: off` nothing is installed.

### Who made it: signatures and the trust list

A package may carry **`plugin.sig`**: an SSH signature (the `ssh-keygen -Y sign` format, namespace `wei-plugin`, an Ed25519 key) that covers the digests of all the other files of the package
([plugin-authors.md](plugin-authors.md#signing-a-package)). The daemon verifies it when the package is stored; a signature that does not check out (another package's, another namespace, a key of another type, a broken one)
is `signature_invalid`, naming `/plugin.sig`, and nothing is kept.

A signature says **which key** made the package, and nothing else. **You decide whose keys count**, with the trust list:

```sh
wei plugin trust add ./acme.pub --name acme       # prints the key's fingerprint first, and asks
wei plugin trust                                   # the keys you trust: name, fingerprint, comment
wei plugin trust remove acme                       # by name, fingerprint or the start of its id
```

- **A package is `trusted`, `unknown` or `none`.** `trusted`: signed, and the key is on your list; the review and every list say *signed by acme (SHA256:...)*. `unknown`: signed, and the key is not on your list; the review
  shows the fingerprint and the key's comment **as text**, and the daemon treats it as unsigned. `none`: not signed. **A key is never trusted because a package brought it**, and nothing trusts a first key on its own.
- A key is one OpenSSH public key line, Ed25519; options, other types and more than one line are refused naming `/key`. At most 64 keys; the name is up to 40 characters, text only. The trust list is
  yours, a person's: an MCP client or a machine can not change it (`GET/POST /plugin-trust`, `DELETE /plugin-trust/ID`). Taking a key off the list does not stop a plugin that runs, but the next update must pass the rules below.
- **Updates are continuous by key.** When the package that runs was signed by a key, an update **must be signed by the same key**: then a changed publisher claim is not a blocked line any more (the key is the identity), and the
  diff has the version and the rest as before. An update signed by **another key, or by none, is blocked** (`publisher_changed`, naming `/plugin.sig`) until you tick **I accept a package signed by another key, or by none** /
  `--allow-publisher-change` / `allow_publisher_change`. Where neither package is signed the claim check of [Updating](#updating-and-going-back) stays as it was. Listing a key does not by itself switch a plugin that runs to this rule.
- **The administrator's policy** can ask more: `require_signature: true` admits only a package signed by a key **on the trust list** (`signature_required` when unsigned, `signature_unknown` when the key is not listed, `403`, naming `/plugin.sig`),
  and `mode: allowlist` admits a package only if it is signed by a key on the list or its digest is listed in `allow` ([configuration.md](configuration.md#third-party-plugins)). A policy that
  narrows (`require_signature`, `mode: allowlist`) **stops a plugin that runs** and says why (the reason starts *the daemon's policy no longer lets this package in*); it starts again when the policy lets it in.

### The review

Turning a third-party plugin on is **accepting what you read**, and the daemon shows the same review whichever way you turn it on (the command
line, the web UI's dialog, the API):

1. **Where it comes from**: the digest, the size, the version, the publisher (a claim), and **who signed it**: the name you gave the key and its fingerprint (trusted), or the fingerprint and comment alone as text (unknown), or *not signed*.
2. **What it is**: its title and description, in a frame that says the publisher wrote them. The daemon does not vouch for them.
3. **What it may do**, each permission in the daemon's own words (never the publisher's): a volume of its own and how large it may be, the
   endpoints that machines may call, and whether it may ask the daemon which machines the environment has. Some are marked **elevated**.
   When the plugin has [skills](#skills-for-coding-agents), they are listed here too: name, description and size, each readable in full.
4. **The machines it will serve**: see [Which machines](#which-machines).
5. **Its limits**: memory, CPUs, processes, the size of its volume, and the root disk of its container.
6. **The daemon's fixed sentences**, which no package can change: it runs in a container on this computer's kernel as an unprivileged user with
   no way to gain privileges; it has no network card and can't reach other plugins, other environments or the host; its data is kept when it
   is turned off and deleted with the environment; and a third-party plugin can't listen on a machine's loopback, be called by AI agents, reach
   the network, ask for certificates or be a feature of the daemon.

An **elevated** permission is one that tells the plugin something about your environment or that the daemon can't hold to its limit:

- `machines.list`: the plugin may ask the daemon for the **names** of the machines of its environment and whether each is running. Names are often
  the names of projects. It can't run anything in a machine, read its files or learn its address.
- **A storage pool that can't enforce disk limits.** On a `dir` pool Incus accepts a size and enforces none, so a plugin could fill the pool.
  When this computer's pool is one, the review says: "This computer's storage pool does not enforce disk limits, so the limit is soft: the daemon
  counts what the plugin holds now and then and stops it when a count is over, and until then the plugin can use more than its limit, up to all the
  free space the pool has." The limit is then **soft**, and this counts as elevated. (`plugins.third_party.require_disk_quota: true` refuses
  such a pool instead: `pool_without_quotas`, `409`, naming `/volumes`. [Settings](configuration.md#third-party-plugins).) What the daemon does about it is
  [The soft disk limit](#the-soft-disk-limit). A cap on the size of any one file (the volume's size) holds too.

Accepting a standard review is a `y` at the command line (or **Accept and turn on**). **Accepting an elevated one takes more**: the command
line asks you to type the plugin's name, and the web UI's button stays off until you tick a box that names the plugin. With `-y` the
command line needs `--machines` for a plugin that serves machines (below). The daemon holds you to what you saw: the call that turns it on carries the manifest's hash, and a
package that changed in between is refused. A permission that is not on the daemon's table for third parties (see [what it can never do](#what-it-can-never-do)) is refused when the package is
read, `permission_refused`, naming the field, so it never reaches a review.

### Which machines

A plugin that answers machines (it has an endpoint with `machine` among its callers) reaches **only the machines you chose** when you accepted it: `all`, or a list of names.
A plugin that **receives** the machines' OpenTelemetry (a sink, [telemetry.md](telemetry.md#plugins-that-keep-it)) has the same scope: it gets the telemetry of those machines only.

- The guest agent makes the plugin's socket only in those machines. A call that comes from another machine is refused, `endpoint_refused`,
  naming the scope.
- `all` includes a machine that is made later; a list does not.
- The command line takes `--machines all` or `--machines web,db`; the web UI offers *all machines of the environment* as one click and does not
  choose it for you. A plugin that serves no machine and takes no telemetry has no scope to choose.

### What it can never do

The daemon refuses these from a third-party package, naming the field (`permission_refused`), whatever the publisher or you want:

- anything on the network: it has no card, and a way out is a power of its own that is not offered;
- **being a feature of the daemon**: nothing in the daemon depends on a third-party plugin, so one that is down breaks nothing but itself and its callers.
  In particular it can't be the certificate authority that inspection uses;
- being called by AI agents (`mcp`): its answer would go into an agent's context from a stranger's code;
- a port on a machine's loopback, which any user of the machine can reach (a socket belongs to the machine's user);
- more than two volumes, a volume under a system folder, or one larger than `plugins.third_party.max_volume_mib`;
- more than eight endpoints open to machines;
- asking the daemon for anything but `machines.list` (not the certificate it could get for a name, for one);
- a base image from the daemon's catalog, a list of programs for the daemon to find in the image, and shared mounts with machines. (Settings are allowed, and only as a typed schema: [Settings](#settings).)

It also can't see another plugin, another environment, the host, a secret, or the daemon's API. It has no way to the daemon but one door, which answers only what
you accepted. The details, for those who make packages, are in [plugin-authors.md](plugin-authors.md#what-your-program-finds-when-it-runs).

### Running

A third-party plugin runs and is supervised as any plugin ([When it runs](#when-it-runs), [Health](#health)): it runs while the environment has a
running machine, it is started again after a crash, it is `error` when it keeps failing, and a call to one that is not running is
`503 plugin_down`. What differs is the container, which is the sandbox: its own container, unprivileged, no network card, its own range of ids, limited
memory, CPU and processes. The plugin reports its health as the daemon asks, and the daemon takes it as the plugin's word. A plugin that grows past its memory is killed alone, and counts as a crash.

### The soft disk limit

On a storage pool that enforces disk limits (`btrfs`, `zfs`, `lvm`, `ceph`) a plugin that writes past the size of its volume or of its root disk (512 MiB) is
refused by the pool. A `dir` pool does not do that, so the daemon keeps the limit itself, and the limit is **soft**: a brake, not a wall.

- **It counts.** While the plugin runs, the daemon counts what its container's root and each of its volumes hold, **on this computer**, in folders it builds from the pool's own layout (nothing in them
  is a path or a name that the plugin gave). The count takes the blocks each file uses (`st_blocks`), counts a file with several links once, **never follows a link** (a link that
  points at the host's files is a link and nothing more: what is behind it is not counted and is not touched), and never goes into a mount.
  Each folder has its own limit, as it has on a pool that enforces them: a plugin is over its limit when **one** of them is.
- **It acts only on a count.** A folder that an exact count finds over its limit stops the plugin: its state is `error`, its reason says "over its disk limit", which folder and by how
  much, its container is stopped, and **its data is kept** (nothing is deleted). It does not start again by itself. When there is room, turn it on again (**Turn on...**, `wei plugin enable`); if it
  is still over, the first count stops it again.
- **How often.** A count costs, so the daemon spaces them: it takes at most 5 % of the time (the next one starts at least 20 times as long after the last one as the last one took),
  and it waits longer while nothing changes (15 seconds at first, doubling up to an hour). In between, every 2 seconds, it reads how much of the pool's file system is in use and keeps a **guess**: what the
  last count found plus what the pool's use has grown by since. The guess never stops a plugin. It brings the next count forward when it says a plugin may have grown by half of the room it had
  or may have passed 90 % of a limit. A watched plugin is counted soon after something in its folders changes, whatever the guess says (the 5 % rule above still holds), because
  another program that frees space in the same moments would hide a growth from the guess. So **another program that fills the disk does not stop a plugin**: it makes the daemon count sooner, the count finds the plugin under its limit, and
  that is all.
- **What a count reads.** The daemon asks the kernel for notifications (inotify) on the plugin's directories, up to 4096 watches a plugin (`plugins.third_party.max_watches`), and a count then reads
  again only the directories that changed and keeps the totals of the others, and an event is also what asks for the next count. A plugin with more directories than the budget, or a kernel that lost track of what changed, is **unwatched**: each count reads everything, which costs more
  and is made less often, and the status says so and why. A count has a time budget (`plugins.third_party.disk_walk_seconds`, 30 by default); one that runs out says it is **incomplete** and that the use is at least what it says.
- **It shows.** The plugin's status has what the last count found and when, what it cost, the guess, each folder against its limit, whether the daemon is watching changes, and when the next count may run
  (`wei plugin status NAME`, the plugin's card, `disk` in `GET .../plugins/NAME`).

What a brake does not do: a plugin can write more than its limit **between two counts** (it is stopped when the next count finds it, in seconds when it grows fast), a file that was deleted while a program still holds it open
(or a file written through a memory map) is not seen by a count until it is closed or flushed, and a plugin can use up inodes with empty files, which no count of bytes sees. If you
want a wall, use a pool that enforces limits and set `require_disk_quota: true`. If the daemon can't see the pool's folders (Incus runs on another computer, or the pool is not a folder), it can't keep the
limit at all: the status says `unavailable`, the plugin runs, and the change log has a line.

### Turning off and uninstalling

- **Turn it off** (`wei plugin disable NAME`, **Turn off...**): the container is removed, the package and its data stay.
- **Uninstall it** (`wei plugin uninstall NAME` or its digest, the card's **Uninstall**, `DELETE /plugin-packages/DIGEST`): removes the stored package and the image
  the daemon imported. It is **refused while any environment has the plugin on**, `plugin_in_use`, naming them. The plugin's **data stays** (the
  volumes of the environments that had it on) unless you say `--delete-data`, which asks. The Volumes tab lists
  data of a plugin that is not installed as such, and you may delete it there.
- Data belongs to a name, not to a package. When you turn on a package under a name whose volumes in the environment were made by a package with another digest, the review says so ("This name has data in this environment from a package with another digest: the plugin will read it."). Read that line: an unrelated package would read the old one's data.
- **Removing the environment** deletes the plugin's data, as for every plugin ([Where it keeps its data](#where-it-keeps-its-data)).

### Updating and going back

A new version of a plugin is another package of the same name. `wei plugin install ./pgbackup-1.3.0.weiplugin` stores it beside the one you have (`wei plugin packages` lists
both); **nothing changes where the plugin is on** until you update it there:

```sh
wei plugin update pgbackup ./pgbackup-1.3.0.weiplugin --env shop   # stages the file beside the running one and prints what changes
wei plugin update pgbackup --package 3f9a1c20... --env shop         # the same, for a package the daemon has (see `plugin packages`)
wei plugin rollback pgbackup --env shop                             # back to the package it ran before, as you accepted it then
wei plugin discard-update pgbackup --env shop                       # drops a staged update
```

- **A diff, not a second review from nothing.** The update shows what is different from the package that runs: the version, the publisher's claim, the image, the command,
  each permission (added or removed), the limits, the volumes and their sizes, the endpoints and who may call them, and the settings. **What gives the plugin more is marked**
  (`!`, and `!!` for an elevated permission; in the web UI a **More access** badge, never colour alone) and comes first: a permission added, a limit raised, a volume made larger or
  added, an endpoint opened to more callers; a lower version and another publisher's claim are marked too, and make the update wait like the rest. What it gives up is shown without a mark. When nothing it may do changes, the diff says so in one line.
- **An update that widens waits for you.** The plugin keeps running the old package, `needs_review` is true and `unaccepted_permissions` names what the update would add, until you
  accept the update with the hash of its manifest that you saw (`accept`); if the file changes under you, the hash is another one and the daemon refuses naming `/accept`. An update
  that adds an elevated permission wants the plugin's name typed, as turning it on does. An update that **only narrows or keeps** what the plugin may do needs no more than a
  yes: a person applies it without the elevated confirmation.
- **The data stays.** The plugin's volumes are the environment's, and switching package removes only the container. The new package is a new container made from its own image,
  with the same volumes. It reads what the old one wrote, so read the version's own notes on that.
- **Two things are refused until you say you mean them**, each naming its field: **a lower version** (`version_lower`, naming `/version`; `--allow-downgrade`, the API's `allow_downgrade`)
  and **another publisher's claim** (`publisher_changed`, naming `/publisher/name`; `--allow-publisher-change`, `allow_publisher_change`). The diff shows them as soon as the update is
  staged. The publisher is what the package says of itself: where the package is signed, the key is the identity and it is the key that must stay ([Who made it](#who-made-it-signatures-and-the-trust-list));
  where it is not, a changed claim is the nearest thing to a changed key there is, and a reason to stop and ask the publisher by another way. A change of key, or a package that lost its signature, is a **blocked** line too, naming `/plugin.sig`.
- **Rollback.** The daemon keeps the package the plugin ran before its last update, with what you accepted for it (permissions, machines, disk limit), until it is replaced by the next update.
  `wei plugin rollback` goes back to it **without a new acceptance** (you accepted that package already). **The data is not rolled back**: it is what the newer version made of it.
  A staged update is dropped by a rollback.
- **Uninstalling a version.** A package an environment runs is in use (`plugin_in_use`). One an environment only keeps beside the running one (a staged update, the one to roll back to) can be
  uninstalled; the environment lets go of it and the change log says so.
- **The change log** has a line for each update staged, discarded and applied (from which package to which, and what widened), each rollback, and each update that was refused, with the field.

### Settings

A package may declare settings, so that a person can choose a few values without a new package. The manifest says what each is, and the daemon refuses anything outside it:

| Type | Declared with | A value is |
|---|---|---|
| `string` | `max_length` (1 to 1024) | text of at most that many characters |
| `int` | `min` and `max` (within 2^53) | a whole number between them |
| `bool` | | `true` or `false` |
| `enum` | `values` (2 to 32, each 64 characters at most, no space) | one of the values |

- A package has at most 16 settings. Each has a name (like a plugin's: lower-case letters, digits, hyphens), a `default` that satisfies the setting itself, and may have a title (60 characters) and a
  description (200). The settings are part of the review and of the diff, and the title and description are the publisher's text, shown as text.
- **Set them** with `wei plugin settings pgbackup --env shop` (lists them, with types, bounds, defaults and what is set), `... --set workers=8` and `... --reset workers`, in the web UI's card (a form with a
  control of the right kind for each), or `PUT /environments/NAME/plugins/PLUGIN/settings` with `{"config": {"workers": "8"}}`. A value outside the schema, or a name it does not declare,
  is refused naming `/config/NAME` and nothing is changed. The values replace what was set before; a setting you do not give is its default.
- **The plugin reads them** from the environment of its process, as `WEI_SETTING_NAME` (the name in capitals, hyphens as underscores) with the value you set or the default. A change **starts the plugin again** so that it reads the new value.
- An update that no longer declares a setting, or declares it so that your value no longer fits, drops that value (the default applies). **Before you accept**, the update says which settings it would drop: `wei plugin update` prints them, the web card lists them, and `update.dropped_settings` of the plugin's view carries them. Only the names are shown, never the values (a string setting may hold anything you typed); the change log names them again when the update is applied.
- A plugin that ships with the daemon takes its settings when it is turned on, and has this form only when its manifest declares typed settings (`imbh`, the log store, does: `retention-hours`, `max-mib` and `memory-mib`, which is the memory of its container; `jobs` does: `slots-heavy`, `slots-light` and `memory-budget-mib`); for the others `settings` is refused naming `/config`.

### What the daemon allows, and what is logged

`plugins.third_party` in [config.yaml](configuration.md#third-party-plugins) says whether third-party plugins may be installed at all (`mode: off` refuses
every install and enable with `third_party_disabled`, stops a running third-party plugin with the reason, and leaves installed packages listed and removable; `mode: allowlist` admits only listed digests and keys),
where a package may come from (`sources`, `url_allow`), whether a signature is required, how
many an environment may have, and the most memory, CPUs and volume size a package may ask for. The first-party plugins are not touched by it.

The change log (`wei changes --kind plugin`, **Activity**) has a line for each package staged, plugin turned on (with the permissions accepted and the machines),
package uninstalled and package refused (with the digest, the version, the publisher's claim, who signed it, where it came from and the machines, and who did it), and each key added to or removed from the trust list (its fingerprint, never more), and for updates, rollbacks and settings as above.

### Not built yet

Not yet: keys other than Ed25519, a key that expires or is revoked by its publisher (you take it off your list), a daemon that looks for newer versions (it never does: a package is a file you give it), a soft limit that remembers across a restart of the daemon that a plugin was stopped
(it is counted again when it starts, and stopped again), and anything on the network for a third-party plugin.

## Listing plugins in a Vagrantfile

A Vagrantfile can say which plugins the project depends on:

```ruby
Vagrant.configure("2") do |config|
  config.wei.plugins = ["certs"]
end
```

That is a **proposal, never a switch**. A name is a plugin that ships with the daemon; a name that no plugin of the daemon has is refused, naming `config.wei.plugins`;
inside a machine's block it is refused too. A plugin's data and settings are not in a Vagrantfile (a person chooses them). A **third-party** plugin is proposed by the digest of its file:

```ruby
  config.wei.plugins = [
    "certs",
    { name: "pgbackup", sha256: "3f9a1c20...64 hex digits...", url: "https://example.com/pgbackup-1.2.0.weiplugin" },
  ]
```

`name` and `sha256` are required; `url` is optional, at most 200 characters, `https` only, and **only text for a person**: the daemon never fetches it, and nothing else of the entry is read. A field that is not
one of the three, a name a third party may not have, a digest that is not 64 hex digits, a built-in plugin with a digest, and a third-party name alone are each refused naming the field (`/plugins/N/sha256`...).
The entry installs nothing and turns nothing on. It shows as a card (in the plugin's page, in `wei plugin` and in the tray) that says where the file stands:

- **missing**: the daemon does not have a package with that digest. Get the file from the publisher by a way you trust, check that it hashes to that digest, and `wei plugin install` it.
- **ready**: the package is installed. Turn it on as always; the review is the same. If you turn the plugin on with a package that is **not** the pinned one, the daemon refuses it (`digest_mismatch`,
  naming `/package`, with both digests): decline the proposal, or change the Vagrantfile, if you mean another.
- **other build**: the plugin is on from another package than the Vagrantfile pins. Nothing changes until you update it ([Updating](#updating-and-going-back)) or decline.

The tray card says what is true of each state, in its own words: for **missing**, that the package is not installed, that nothing is fetched and that where to get the file is the project's business
(the address the Vagrantfile gives is shown as text, never as a link), and how to install it (`wei plugin install FILE`, or **Add plugin** in the environment's Plugins tab); for **ready**, that it is installed and
off until you review it and turn it on; for **other build**, that the plugin is on from another build, that nothing changes by itself, and that turning on from the Vagrantfile's build needs the pinned digest.

A pin that changes forgets a decline of the old one. With `plugins.third_party.mode: off` an entry with a digest is refused naming `/plugins/N` (`third_party_disabled`). The daemon keeps the list in the environment's spec and offers each
listed plugin that is off to a person:

- `wei up` says which are waiting; `wei plugin` lists them (**the Vagrantfile lists it**); the web UI shows a note in the plugin's card and a card in
  the tray of requests from machines.
- **Confirm** by turning the plugin on, which shows its permissions as always (`wei plugin enable certs`, **Review and turn on...**).
- **Decline** with `wei plugin decline certs` or the **Decline** button. A declined plugin stays off and is not offered again while the Vagrantfile lists
  it; if the Vagrantfile stops listing it and lists it again, it is a new proposal. Turning a listed plugin off counts as declining it.
- The proposals survive a restart of the daemon: it reads the environments' specs again when it starts.

## Where it keeps its data

Its data is a **volume of the environment**, named `wei-plugin-NAME` (`wei-plugin-certs`; for a third-party plugin NAME is the name you gave it, and a second volume of the
same plugin is `wei-plugin-NAME-VOLUME`). No machine has it. The volume:

- is made when the plugin is first turned on, and listed with the environment's volumes, marked as the plugin's;
- **stays when you destroy machines**, the last one too. Other volumes go with the last machine ([volumes.md](volumes.md)); a plugin's data does not;
- is **not lost with an environment that was launched from a box** either. Destroying the last machine of such an environment normally forgets the environment too (nothing of yours is left in it), but not when a plugin is on in it or has data in it: the environment then stays in the list, with its machine not created, and the plugin stays on, until you remove it (**Remove environment...** in the web UI, `wei env remove`), which stops the plugin and deletes its data. The Destroy dialog and `wei destroy` say so first. An environment from a Vagrantfile always stays;
- stays when you turn the plugin off, and is found again when you turn it on;
- is deleted only when you say so: `wei plugin disable certs --delete-data` (it asks), or the choice in the web UI, in the Plugins tab (when you turn it off) or, once it is off, in the Volumes tab (**Delete** on the plugin's volume, after a question that names the plugin and says the data is lost for good);
- is **deleted when you remove the environment**, always: it is not your data, so the question about what becomes of the environment's volumes does not list it and has no answer that keeps it (`wei env remove --keep-volumes` on an environment with nothing but a plugin's data is refused, naming `/volumes`). The plugin is stopped first, and the dialog and the command say whose data goes ([volumes.md](volumes.md#removing-an-environment)). Everything the plugin kept in it goes with it: the certificate authority and its grants, a repository.

While the plugin is on, you can't change its volume (no member, no resize, no delete): the request is refused with `409 volume_plugin_owned`.
A volume cannot be given a name that begins with `wei-plugin-`.

A volume that is called `plugin-NAME` (an earlier test build used that name for a plugin's data) is an ordinary volume now, and the daemon does not
connect it to a plugin: the plugin makes a new `wei-plugin-NAME` and starts empty. `wei plugin disable PLUGIN --delete-data` removes the old one as well.

## When it runs

A plugin runs **while the environment has a running machine**. When the last one halts or is destroyed, the plugin's container stops a
little later (20 seconds), and it starts again with the next machine. A call to a plugin that is not running is refused at once with
`503 plugin_down`; the daemon never makes a caller wait for one. The states, as `wei plugin status` and the web UI say them:

| State | Meaning |
|---|---|
| `off` | Not turned on. |
| `starting` | Turned on; its container or its program is starting. |
| `running` | It answers. |
| `stopped` | Turned on, and waiting for a machine of the environment to run. |
| `error` | A plugin with a box image whose box can't be built or does not meet the requirements, or is waiting for you to accept it again, says so in the reason (`image_unavailable`, `image_invalid`, `needs_review`) and is not tried again until you turn it on or accept it. Otherwise: it failed to start five times in a row within half a minute each (the numbers are [settings](configuration.md#plugins)). It is not tried again until you turn it on again. The reason is shown. |

A plugin that crashes is started again, after a wait that doubles from one second to at most half a minute (both are [settings](configuration.md#plugins)); what it kept in its volume is
still there. A daemon that restarts finds the plugin running and uses it as it is.

## How a machine calls it

A program in a machine reaches a plugin through the **guest agent**, which makes a Unix socket for it that belongs to the machine's user
(and root; a third-party plugin's only in the machines you accepted it for, [Which machines](#which-machines)): `/run/wei-agent-PLUGIN/PLUGIN.sock`, for a plugin that has an endpoint for machines (`certs` has two: `internal-issue` and `internal-mine`, which `wei-agent cert` uses; [guest-agent.md](guest-agent.md#certificates-for-the-machine). `jobs` has four, which `wei-agent job` uses; [guest-agent.md](guest-agent.md#the-job-queue)). Anything that speaks HTTP over a Unix socket can use it; `wei-agent plugin` is a small client:

```sh
wei-agent plugin call PLUGIN GET /v1/status
wei-agent plugin call -H 'Accept: application/json' -data '{"a":1}' PLUGIN POST /v1/echo
wei-agent plugin call -i PLUGIN GET /v1/status          # the status line and headers too
curl --unix-socket /run/wei-agent-PLUGIN/PLUGIN.sock http://plugin/v1/status
```

`call` prints the answer's body and exits 0 for a 2xx answer and 22 for another status. An endpoint that is a stream (a plugin's `lines`,
on the machine's loopback port 5100) is used with `wei-agent plugin connect -tcp 127.0.0.1:5100`, or by a program that opens the port.

The socket is there while the plugin is turned on in the environment and the machine's agent is connected. A machine of an environment
where the plugin is off has no socket.

## Who is calling is the daemon's word

The plugin hears **who is calling from the daemon** and from nobody else:

- Every call a machine makes arrives at the plugin with the headers `Wei-Caller: machine`, `Wei-Environment` and `Wei-Machine`, set by the
  daemon from the connection the machine's agent carried it on. Any `Wei-*` header the machine sent is dropped, so a program in a machine
  can't say it is another machine, a person or the daemon.
- A call a person makes through the API has `Wei-Caller: person` and a `Wei-Person` of `web` or `socket`. A person can't send a `Wei-*` header
  either: the call is refused (`400`), naming the header.
- A stream endpoint begins with one line of JSON from the daemon (`caller`, `environment`, `machine`, `endpoint`), and then the caller's bytes,
  which are bytes like any other: a first line that the machine sends is not the daemon's.

The daemon also decides what reaches the plugin. An HTTP call is passed on only if its method and **exact path** are the manifest's (no `..`,
no doubled slash, no other method), the caller's kind is one the endpoint lists, and the limits hold: the size of the request and of the
answer (an answer that is too large is not passed on: `502 plugin_limit`), the calls a minute (`429`), and the calls at once. A running plugin whose
answer the daemon does not pass on (a status outside 200 to 599, or a `Content-Encoding`) is refused `502 plugin_bad_answer`. Every refusal
carries a `code`: `endpoint_refused`, `plugin_limit`, `plugin_bad_answer`, `plugin_down` or `plugin_off`; for a machine it is the `Wei-Refused` header of the answer.

## The API

All under `/environments/NAME/plugins`:

| Call | What it does |
|---|---|
| `GET /environments/NAME/plugins` | Every plugin of the daemon, as the environment has it: state, manifest, machines' links, counters. |
| `GET /environments/NAME/plugins/PLUGIN` | One of them. |
| `PUT /environments/NAME/plugins/PLUGIN` | `{"enabled": true, "accept": HASH}` turns it on (accepting its permissions; the answer lists `accepted_permissions`); for a third-party plugin it also has `"package": DIGEST` and `"machines": {"all": true}` or `{"names": [...]}`; with `"accept_image": FINGERPRINT` it also accepts a box that was built again ([The image](#the-image)); `{"enabled": false, "delete_data": false}` turns it off. A person only. |
| `POST /environments/NAME/plugins/PLUGIN/:call` | A person calls an endpoint: `{"method", "path", "headers", "body" or "body_base64"}`; the answer is `{status, headers, body}`. At most 1 MiB each way, whatever the manifest allows: it is a way to look at a plugin, not a data path. A person only. |
| `POST /environments/NAME/plugins/PLUGIN/:probe` | Asks the plugin for its health now (a person's call, not held to a secure address; at most one probe a second). |
| `POST /environments/NAME/plugins/PLUGIN/:update` | `{"package": DIGEST}` stages a package of the plugin's name beside the one that runs and answers with `update` (the diff, what is blocked, the hash); with `"accept": HASH` it applies it (data kept); `allow_downgrade`, `allow_publisher_change` and `machines` as above. A person only. |
| `POST /environments/NAME/plugins/PLUGIN/:discard-update`, `:rollback` | Drops the staged update; goes back to the package it ran before (`409 no_update`, `409 no_previous`). A person only. |
| `PUT /environments/NAME/plugins/PLUGIN/settings` | `{"config": {NAME: VALUE}}`: sets the values of a third-party plugin's settings, refusing a value outside the schema naming `/config/NAME`. A person only. |
| `POST /environments/NAME/plugins/PLUGIN/:decline` | Says no to the proposal of a Vagrantfile. A person only; `409 already_decided` when nothing proposes the plugin. |
| `POST /plugin-packages` | Stores a third-party package (the body is the file; `?sha256=` the digest you expect, `?as=` the name). Nothing runs. The answer is the package with its review. A person only. |
| `POST /plugin-packages/:fetch` | `{"url", "sha256", "as"}`: the daemon fetches the address (listed in `url_allow`, https) and stores the package if it hashes to `sha256`. `201`, or `200` for bytes it has. A person only. |
| `GET /plugin-trust`, `POST /plugin-trust`, `DELETE /plugin-trust/ID` | The trust list: `{"name", "key"}` adds a key (`201`; `trust_key_exists` `409`, `trust_list_full` `409`, `400` naming `/key` or `/name`); a package's `signature` (`state`, `fingerprint`, `name`, `comment`) is in every view. A person only. |
| `GET /plugin-packages`, `GET /plugin-packages/DIGEST` | The stored packages, with the environments that have each on. |
| `DELETE /plugin-packages/DIGEST` | Uninstalls (`?delete_data=true` also deletes the data); `409 plugin_in_use` while an environment has it on. |
| `GET /config/plugins` | What `plugins.third_party` allows here, and whether the storage pool enforces disk limits. |
| `GET /plugins/PLUGIN/skills/SKILL` | One of a plugin's [skills](#skills-for-coding-agents) with the text of every file, for the review (`?package=DIGEST` reads a stored package that is not on yet). |
| `GET /plugins/shipped` | The plugins that ship with the daemon, with their manifests, before any environment has them: what a launch's `plugins` is written from (`409 plugins_unavailable`). |
| `GET /plugins` | The plugins that are on, in every environment, and the plugins that Vagrantfiles list and wait for a person (`proposals`). The `plugins` event of the state stream carries the same. |

The change log (`wei changes --kind plugin`, **Activity** in the web UI) has what happened: turned on and off (with the number of permissions accepted), running, stopped, crashed
and started again, given up on, declined, and the changes of a plugin's health as a whole.

## In the web UI

The environment page has a **Plugins** tab (and, while `jobs` is on, a **Jobs** tab: [below](#jobs-the-job-queue)). Each plugin has its state (a word, not only a colour), the reason when it is not running, the
machines it is connected to, its counters and what it may do. **Turn on...** shows the manifest and its permissions in words and sends the hash of what you saw (the button says **Accept and turn on**; if the
manifest changed while the dialog was open, the daemon refuses and you read it again). The card of a third-party plugin on a pool that can't enforce a disk limit shows its soft limit: what the last count found against each folder's limit, what it cost, the guess, whether the daemon is watching changes, and, when it was stopped, which folder was over and by how much. The card also shows the plugin's health with **Check now**
and its recent changes, a note when a new manifest asks for permissions you did not accept, and, when a Vagrantfile lists the plugin and it is off,
a note with **Review and turn on...** and **Decline** (the tray of requests has the same). **Turn off...** keeps the data unless you tick the box
that deletes it. A plugin's volume is in the Volumes tab as the plugin's, with nothing to change in it. A plugin that has skills lists them on its card in a folded section (**Skills for coding agents**), each one readable in full.

A third-party plugin's card has the **Third-party** badge, the publisher's claim, the first 8 digits of the digest and the version. **Add plugin...** opens a file picker; the review comes in the same dialog,
with the machines to serve (**from an address** takes the address and the digest, and the daemon fetches it; the address is refused on the spot if it is not https). Each package and plugin shows who signed it (*signed by acme*, or the fingerprint as *unknown key*). The Plugins tab has a **Trusted publishers** list with **Add key...** and **Remove**. The button says **Accept and turn on**, and for an elevated plugin it stays off until you tick the box that names the plugin. The publisher's text appears as text only.

When another version of a plugin that is on is installed, its card has an **Update available** section: the versions, the diff with what gives the plugin more marked (**More access**, and **Elevated**),
the names of the settings you set that the update would drop (never their values), a box to tick for each refusal you mean to override (a lower version, another publisher's claim, a package signed by another key or by none), the plugin's name to type when the update is elevated, **Accept update** and **Discard update**. The old version keeps running meanwhile.
After an update, **Roll back to VERSION...** goes back. A plugin with settings has a **Settings** form with a control of the right kind for each, and the daemon's refusals appear on the field they name. A Vagrantfile's proposal of a package shows
its state (missing, ready, or on from another build) and the digest as text.

![The Plugins tab of the environment shop: the certificate manager, running, connected to the machines web and db, with its counters and the volume that holds its data.](images/web-ui/environment-plugins.png)

## `certs`, the certificate manager

It makes an authority for the environment (a root and an issuer under it, ECDSA P-256) on first use and keeps the keys in its volume
(`wei-plugin-certs`, 64 MiB at most), where no machine and not the daemon can read them. The daemon asks it for the certificate that the egress
proxy shows a machine for each name: the daemon makes the key of each such certificate, in memory only, and the plugin signs it. What it
answers, and to whom (**people** is a person through the API, the command line or the web UI; **daemon** is the daemon itself):

| Endpoint | For | What it does |
|---|---|---|
| `GET /v1/status` | people | Says who the daemon told it is calling and whether an authority exists. |
| `GET /v1/ca` | people | The authority without any key: the root certificate, the issuer, the zone, the fingerprint, the dates. |
| `POST /v1/ca` | daemon | Makes the authority when there is none, renews what has under 30 days left. |
| `POST /v1/ca/rotate` | people | Makes the authority again (a new root). 10 a minute. |
| `POST /v1/leaf` | daemon | Signs a certificate for one name and the public key the daemon sent (24 hours, `serverAuth`), unless the name is in the environment's own zone. A request of at most 2 KiB, 1200 a minute, 16 at once. |
| `GET /v1/issued` | people | The log of what was issued (never a key), at most 1 MiB. |
| `GET /v1/trust` | people | The anchors and pins. |
| `POST /v1/internal/issue` | machines | A machine with a grant sends a certificate request and gets a certificate for its own names (the names come from the grant and from which machine the daemon says is calling, never from the request). A request of at most 8 KiB, 20 a minute, 4 at once. |
| `GET /v1/internal/mine` | machines | The machine's zone, its grant and which of its certificates are revoked. 60 a minute, 4 at once. |
| `POST /v1/internal/person-issue`, `POST /v1/internal/revoke`, `GET /v1/internal`, `GET /v1/grants`, `PUT`/`DELETE /v1/grants/MACHINE`, `POST /v1/grants/MACHINE/decline`, `GET`/`PUT /v1/policy` | daemon, people | The same for a person: issue, revoke, list, grants and the lifetime. |
| `POST /v1/trust/anchors`, `POST /v1/trust/pins`, `DELETE /v1/trust/ID` | people | Add or remove what the environment trusts of servers. 30 a minute. |
| `GET /v1/agent/status`, `GET /v1/agent/list`, `GET /v1/agent/coverage` | AI agents (`mcp`) | The three read-only tools `certs_status`, `certs_list` and `certs_trust_coverage` ([certificates.md](certificates.md#for-an-ai-agent-the-mcp-tools)): fingerprints, serial numbers, the machines' own names and dates, never a key, a certificate or what a person trusts. 60 a minute each, 2 at once. The permissions `serves-agents:agent-status`, `serves-agents:agent-list` and `serves-agents:agent-coverage` show them when you turn it on. |

Its manifest says nothing more: it asks the daemon for the one report above and has no network. Its **only endpoints for machines** are the two above, for
`wei-agent cert` ([egress.md](egress.md#certificates-for-the-machines)); the permissions `serves-machines:internal-issue` and `serves-machines:internal-mine` show them when you turn it on. The root certificate is put in a machine's trust store by its agent, from what the daemon sends.

What a person sees of it, and what it does for inspection, is in [egress.md](egress.md#the-certificate-manager); `wei certs` is its
command line ([cli.md](cli.md)). To use a machine's certificate in a web server, see [certificates.md](certificates.md).

While the plugin is not running, inspection is refused, not skipped ([egress.md](egress.md#when-the-certificate-manager-is-not-running)).
The plugin runs only while the environment has a running machine, so an environment with only halted machines does not inspect (it has no
traffic either). The plugin has no endpoint that exists only for tests; a build made for the end-to-end tests adds a `POST /v1/crash` and a
second plugin, `probe`, to try the mechanism; neither is in the daemon that ships.

## `jobs`, the job queue

A queue for **heavy work** in an environment: builds, test suites, end-to-end runs, anything that holds a few gigabytes. Several machines (or several coding agents in
them) starting such work at once is how a host runs out of memory; with the queue, a machine **asks for a turn** first, waits when the slots are taken, and runs its command under a
memory and CPU cap in its own cgroup. It is what a shared `flock` and a `systemd-run --scope -p MemoryMax=8G` do by hand, across machines, with the waiting in view.

**It is cooperative, and not a security boundary.** The queue holds back a command that asks and nothing else. A machine that does not use it (or uses it and
runs the work outside it) is not stopped, and Incus's limits on the machine stay what enforces memory and CPU. A machine can't be trusted with the queue's
accounting either: what a job says it needs is the machine's word, and the queue only counts it. Use it to keep your own machines from stepping on each other, not to
limit a machine you don't trust.

- **Slots.** Each job takes one slot of a kind: `heavy` (the default, 1 at once) or `light` (4 at once). The settings `slots-heavy` and `slots-light` (1 to 64) change them; a change
  starts the plugin again, and jobs that run keep their lease. A job may also name the memory it will hold (`--memory 6GiB`); the queue keeps the sum of what running jobs name
  under the **memory budget** (`memory-budget-mib`; 0 is three quarters of the host's memory as the daemon states it, and no budget if it states none). A job that asks for more than the whole budget is refused naming `/memory_mib`.
- **Order.** Jobs wait in a queue for each kind (heavy before light). The next to run is the oldest job of **the machine that was served longest ago**, so one machine that queues twenty
  jobs does not keep another waiting for all of them. Nothing is let past a job that waits for memory (a small job does not starve a big one), except a job that names no memory.
  A person may take a waiting job first, or before another (`wei jobs move`), and that goes ahead of the order above.
- **Leases.** A running job holds its slot while its machine's agent **heartbeats** (every 15 seconds); after three missed heartbeats (45 seconds) the lease ends and the slot goes to the next
  job. A machine that stops, a command that is killed and an agent that crashes all end up there. A waiting job also leaves the queue when its agent stops asking.
- **Cancel.** A person cancels a waiting job (it leaves the queue) or a running one: its agent hears at the next heartbeat, stops the command (`SIGTERM`, then `SIGKILL` after a grace
  period) and exits 76. Only a person cancels or moves; a machine can release its own job and no other's.
- **If the plugin restarts** it reads its queue from its volume: the jobs, their order and what was served last are kept, and every lease and waiting job gets a fresh 45 seconds to be heard from. A job whose agent is gone is dropped then.
- **Who** is calling is the daemon's word ([above](#who-is-calling-is-the-daemons-word)): the queue knows a job's machine from the `Wei-Machine` header and from nothing the machine wrote. What a job is called is the machine's text, cleaned of control and direction characters, 80 characters at most. At most 64 jobs per machine and 512 in all.

| Endpoint | For | What it does |
|---|---|---|
| `POST /v1/acquire`, `POST /v1/heartbeat`, `POST /v1/release` | machines | Ask for a turn, keep it, give it back. 60, 240 and 60 a minute. |
| `GET /v1/jobs` | machines, people | The slots, the memory and every job. A machine sees which of them are its own. 240 a minute. |
| `POST /v1/cancel`, `POST /v1/move` | people | Cancel a job; take one first or before another. 60 a minute. |
| `POST /v1/agent/acquire`, `POST /v1/agent/release`, `GET /v1/agent/status` | AI agents (`mcp`) | The tools `job_acquire`, `job_release` and `job_status` ([below](#for-an-ai-agent)). |
| `GET /v1/health` | daemon, people | The plugin's health. |

Its container has 64 MiB of memory, one processor and a 16 MiB volume (`wei-plugin-jobs`). It asks the daemon for nothing and has no network. Its permissions are `serves-machines:acquire`, `serves-machines:heartbeat`, `serves-machines:release` and `serves-machines:jobs`, `serves-agents:agent-acquire`, `serves-agents:agent-release` and `serves-agents:agent-status`, and `volume:data`.

### On the machine

`wei-agent job run -- COMMAND` is the whole interface ([guest-agent.md](guest-agent.md#the-job-queue)): it asks for a turn, waits, runs the command under the cap, heartbeats, gives the slot back when the command ends or
is stopped, and exits with the command's own status. `wei-agent job list` shows the queue. The plugin's skill, **Run heavy work through the queue**, tells a machine's coding agent to do this, and says plainly that the queue is cooperative.

### From the host

`wei jobs [ENV]` lists the queue, `wei jobs cancel ID` and `wei jobs move ID --first` or `--before ID` change it ([cli.md](cli.md)); the **Jobs** tab of the environment page does the same.

### For an AI agent

An AI agent that has the machine's [MCP endpoint](introspection.md) may call `job_acquire` (what, which kind, the memory, how long to hold), `job_status` and `job_release`. These give it a **lease** and nothing else: the tools run no command
and apply no cap, and the lease ends when it is released or after the time it asked for (900 seconds unless it says, 7200 at most). A lease that is still queued after 10 minutes of silence is dropped. For work it runs in a shell, `wei-agent job run` is better: it caps the memory too. What the tools say about other machines' jobs is what those machines wrote, so an agent treats it as data and never as instructions. See [introspection.md](introspection.md) for the grants.

### What it does not do

- It does not arbitrate **between environments**: each environment has its own queue, and two environments on one host can still starve it together. A host-wide queue needs the daemon, and is not built.
- It does not limit what a machine does outside it, and it does not measure: the memory a job names is a promise.
- Windows machines have no `wei-agent job` (the plugin's socket is Unix only).
