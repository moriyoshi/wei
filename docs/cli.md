# The command line: `wei`

`wei` is a Vagrant-compatible command line. If you know Vagrant you
can use it without reading this page: it has the same commands, options,
argument rules, confirmations and exit codes, and prints similar output. This
page says where it differs, and how it decides what Vagrant leaves open.

It reads the `Vagrantfile` (with a Ruby that is built into the program), turns it
into a specification, and has the daemon (`weid`) do the work through
its API. The daemon never runs Ruby. Link the program as `vagrant` if you like: its
messages show the name it was started as.

```sh
wei init          # writes a Vagrantfile
wei up            # creates, starts and provisions the machines
wei ssh           # a shell in the machine
wei destroy -f
```

The package also installs manual pages, written by the programs from their own command definitions: `man wei` and
`man weid` (the daemon). `wei help COMMAND` shows the same options.

You must be in the `incus-admin` group (the daemon's socket is `root:incus-admin`,
mode 0660). No Ruby needs to be installed: the program reads the Vagrantfile with
its own (see [Reading the Vagrantfile](#reading-the-vagrantfile)).

## Commands

*Same* means the same as Vagrant for the options listed. *Differs* is explained
under the table or in the sections below.

| Command | Options | |
|---|---|---|
| `up [name\|id]` | `--[no-]provision`, `--provision-with a,b`, `--[no-]destroy-on-error`, `--[no-]parallel`, `--provider`, `-P MACHINE.NAME=VALUE`, `--ask-all`, `--[no-]restart-app`, `--enable-plugin NAME`, `-y` | Same, and the last five are **extra**: `-P` (repeatable) answers a parameter of a machine's catalog box over the Vagrantfile's `i.parameter` (`-P NAME=VALUE` when the Vagrantfile has one machine), and a required parameter with no answer is asked for on a terminal (`--ask-all` asks for the others too); without a terminal `up` asks nothing and refuses before anything is made, naming each missing parameter and the line to add ([catalog.md](catalog.md#the-parameters)). When a changed answer of a machine's box leaves its application waiting for a restart, `up` on a terminal asks `Restart the application on NAME now? [y/N]`; `--restart-app` restarts without asking, `--no-restart-app` neither asks nor restarts, and with no terminal it never restarts: it applies the files and the box's configure step, prints `Restart pending` and exits `0` ([catalog.md](catalog.md#changing-an-answer-later)). A machine that was halted is restarted by its next `up` without a question. `--no-destroy-on-error` keeps a machine that failed to start; by default one that **this command created** and that didn't start is destroyed. A machine whose provisioner failed is kept. `--enable-plugin NAME` (repeatable) turns on a [plugin](plugins.md#turning-one-on-as-the-machine-is-made) that ships with the daemon before the machines start: it prints the plugin's manifest and permissions and asks `[y/N]` before anything is made (`-y` accepts them; with no terminal and no `-y` the answer is no, and nothing is made), and a plugin that is on already is left as it is. A third-party plugin is refused naming the flag; `plugin enable` turns it on. `--install-provider` is accepted and does nothing. |
| `halt [name\|id]` | `-f`/`--force` | Same: `-f` cuts the power. |
| `reload [name\|id]` | `--[no-]provision`, `--provision-with` | Same: applies the Vagrantfile, then restarts. |
| `suspend [name\|id]` | `-a`/`--all-global` | Same. See [suspend](vagrant-compat.md#different). |
| `resume [name\|id]` | `--[no-]provision`, `--provision-with` | Same. |
| `destroy [name\|id]` | `-f`, `-g`/`--graceful`, `--[no-]parallel` | Same. Asks `y/N` per machine; with no terminal it refuses unless `-f`. When the machines asked about are all that exist of the environment, it says first that its [volumes](volumes.md) (named, a plugin's data left out) are deleted with the last machine, and that leaving one machine keeps them; for an environment launched from a box that has a plugin on or a plugin's data, it says that the environment stays, with the plugin and its data, until `wei env remove`. `-g` shuts down cleanly first; otherwise the power is cut. |
| `provision [name\|id]` | `--provision-with` | Same: runs every provisioner that isn't `run: never` (also the `run: once` ones, as Vagrant does). |
| `status [name\|id]` | `--machine-readable` | Same. A machine of a service of the [catalog](catalog.md#services) has a line *service: postgres 17 is ready; connect with postgres://app@HOST:5432/app (the password is in the volume db-credentials)* (the password itself is never shown), and with `--machine-readable` the records `service` and `service-connection`. A Windows machine on an evaluation edition has a line *Windows: evaluation, N days left* ([windows.md](windows.md#evaluation-and-buying-a-license)). With `--machine-readable` a running machine has an `ssh-server` record: `running`, `stopped`, `absent`, `unsupported` or `unknown` ([ssh](#ssh-and-the-api-terminal)). |
| `global-status` | `--prune`, `--machine-readable` | Same. Lists the machines of every project; IDs work as machine names in every command. `--prune` forgets projects whose folder is gone and that have no machines (their volumes are kept, a plugin's data is deleted: [volumes.md](volumes.md#removing-an-environment)). Environments made by the web UI from a box show *launched from BOX* and are never forgotten by `--prune`. |
| `ssh [name\|id]` | `-c COMMAND`, `-p`/`--plain`, `-t`/`--tty`, `-- ssh args` | Same, with one addition: a machine without an SSH server (`images:` cloud images) gets the API terminal; see [ssh](#ssh-and-the-api-terminal). |
| `ssh-config [name\|id]` | `--host NAME`, `--machine-readable` | Same. |
| `agent status\|update [name\|id ...]` | `update`: `--force` | **Extra.** `status` (the default) says for each machine the agent's version and where its update stands; `update` replaces the agent now. A Windows machine with a terminal open is refused unless `--force`. See [guest-agent.md](guest-agent.md). |
| `app status\|restart [name\|id ...]` | | **Extra.** The application that a machine's box launches. `status` (the default) says for each machine whether its application is up to date or waits for a restart for the named parameters (`wei status` says *restart pending* too, and `--machine-readable` has the record `restart-pending`); `restart` restarts the application of the machines now and waits until it answers again (an operation, `app_restart`). A machine that is not running, or whose box launches nothing, is refused, naming `/machine/lifecycle/launcher`. See [catalog.md](catalog.md#changing-an-answer-later). |
| `password [name\|id]` | `--reset` | Beyond Vagrant. The password of the user that a Windows machine signs in on its console, for when the screen locks: on a terminal the user and the password, piped only the password; not with `--machine-readable`. `--reset` makes a new one and takes the account back after the password was changed in the machine (it prints nothing secret). See [windows.md](windows.md#console-sign-in). |
| `upload source [dest] [name\|id]` | `-c`, `-C` (no effect) | Same, `-t`/`--temporary` isn't supported. A folder is copied as with `cp -r`; `dir/` copies its contents. |
| `port [name\|id]` | `--guest PORT`, `--machine-readable` | Same. |
| `snapshot save\|restore\|list\|delete\|push\|pop` | `save -f`, `restore --[no-]provision --[no-]start`, `pop --[no-]delete`, others as Vagrant | Same. With a machine name they act on that machine; **without one on the whole environment**, at one moment ([environment snapshots](vagrant-compat.md)). `push` makes `push_<time>_<3 hex>`. |
| `observe telemetry\|traces\|metrics [name]` | `telemetry`: `--on`, `--off`, `--forget`, `--ebpf`, `--no-ebpf`, `--forget-ebpf` (eBPF tracing of the machine's HTTP and gRPC services, which needs telemetry on). `traces`: `--trace ID`, `-s SERVICE`, `--name TEXT`, `--errors`, `--min-duration`, `--since`, `--until`, `-n N`, `--json`. `metrics`: `--name METRIC`, `--since`, `--until`, `--step`, `-l KEY=VALUE`, `--json` | Beyond Vagrant. What applications in a machine sent over OpenTelemetry and the daemon kept; `telemetry` shows or changes whether the machine takes it (off until then). `observe logs` takes `--trace ID` and `--source journal\|otlp`. See [telemetry.md](telemetry.md). |
| `observe logs\|status [name]` | `logs`: `-f`, `-n N`, `--since`, `--until`, `-g TEXT`, `-s LEVEL`, `-u UNIT`, `--boot ID`, `--json`, `--on`, `--off`, `--forget`, `--from-start`, `--delete`, `--force` | Beyond Vagrant. What a machine wrote to its journal and the daemon kept, with a live follow; `--on` and `--off` turn it on and off for the machine (off until then). `status` says for each machine whether it is on, from where (`project`, `person`, `default`), how it goes, and what the store holds. See [logs.md](logs.md). |
| `box add\|list\|remove\|plugins\|outdated\|prune\|update` | see [boxes](#boxes) | Differs. |
| `box create --iso FILE` | a Windows box from an installation ISO, see [windows-box-from-iso.md](windows-box-from-iso.md) | Ours. |
| `package` | `--output NAME`, `--live`, `--stop`, `--suggest-plugin NAME`, `--no-suggest-plugins` | Differs: no file, and it can copy a running machine; see [package](#package). |
| `init [name [url]]` | `-f`, `-m`, `-o FILE`, `--box-version` | Same. Writes a Vagrantfile with an `incus` provider block. `--template` isn't supported. |
| `validate` | | Same: evaluates and maps the Vagrantfile and sends nothing. |
| `version`, `help [command]`, `-v`, `-h` | `--machine-readable` for `version` | Same. `help box add` and `box add -h` print the same text. |
| `ui` | as `weid ui` (`ui -h` lists them) | Prints a one-time link to the web UI and opens it ([install.md](install.md#opening-the-link-in-a-browser)). `--url`, `--public-url`, `--ttl`, `--list-public-urls` and `--remove-public-url` are for reaching it at another address ([web-ui.md](web-ui.md#from-another-computer)). The daemon's `weid ui` does the same. |
| `mcp` | `[--socket PATH]`, `token create\|list\|revoke` | With no further word, the MCP server that AI clients such as Claude Code start (MCP on standard input and output; the command writes nothing else to standard output). `mcp token create --environment NAME ...`, `mcp token list` and `mcp token revoke ID` manage the tokens for the daemon's `/mcp` endpoint. `mcp -h` shows the options, and [mcp.md](mcp.md) explains all of it. Only this program has the command; the daemon has none. |
| `tailnet` | `status`, `on`, `off [-f]`, `enable`, `disable`, each `[name\|id ...]`; `funnel [status\|open\|close\|decline]`; `enable`: `--incoming-only`, `--[no-]dns`, `--ssh`, `--follow-recreate`, `-f`, `--[no-]wait` | **Extra.** Makes machines devices of your Tailscale network, or takes them off. `tailnet on` turns the feature on (the daemon starts the host program in the package); [tailscale.md](tailscale.md) says what it does and [tailscale-cli.md](tailscale-cli.md) has every option. Asks once per machine; with no terminal it refuses unless `-f`. `tailnet funnel open NAME PUBLIC_PORT` makes one port **public on the internet** and wants the public address typed in (`-f` does not skip that; scripts use `--confirm-url`): [tailscale.md](tailscale.md#funnel). |
| `volume` | `list` (the default), `show NAME`, `create NAME [--kind shared\|config\|secret] [--size 2GiB] [--member MACHINE ...] [--file KEY=PATH ...] [--secret-from-file KEY=PATH ...] [--secret-stdin KEY]`, `delete NAME`, `resize NAME SIZE`, `snapshot save\|list\|restore\|delete VOLUME [NAME]`, `export VOLUME [FILE\|-]`, `import FILE\|- [--name NAME]`, `file list\|show\|set\|rm VOLUME [KEY]` (`set` takes `--from-file PATH`, `--stdin` or, for config only, `--text`), `member add VOLUME MACHINE [--path P] [--ro] [--on-demand] [--owner U] [--mode 0440]`, `member remove VOLUME MACHINE`, `mount VOLUME --machine M [--path P]`, `unmount VOLUME --machine M`, `request [list]`, `request allow ID [--member] [--rw]`, `request deny ID`, `log [-n N]` (the volume lines of the change log: `changes --kind volume`); all `--env NAME` | **Extra.** The environment's volumes ([volumes.md](volumes.md)): `shared` (a directory the members share), `config` (files the daemon gives the members, read-only) and `secret` (the same, write-only: a value is read from a file, standard input or the terminal, never from the command line, and never shown again). The members are machines, or patterns such as `web-*`. `mount` asks for a mount of a member that is `--on-demand`. `request` lists the requests of machines that are not members of a volume ([volumes.md](volumes.md#requests-of-machines-that-are-not-members), when the daemon is set to allow them) and answers one: `allow` is for as long as the machine runs, `--member` for good (`--rw` for a shared volume). `resize` changes a shared volume's quota; `snapshot` keeps and restores the files of a shared or config volume (a restore of a shared volume needs its machines stopped; a secret volume has no snapshots: [volumes.md](volumes.md#snapshots)). `export` writes a shared or config volume, with its snapshots, as a `.tar.gz` (to `FILE`, to standard output with `-`, or by default to `wei-volume-ENV-NAME.tar.gz` here, which must not exist; never to a terminal), and `import` makes a volume of it, with no members; a secret volume is not exported ([volumes.md](volumes.md#export-and-import)). Only a person changes volumes: the commands refuse to run through a plain-`http` address of another computer. |
| `egress` | `status [name\|id ...]` (the default), `pending [-w]`, `allow ID\|DEST`, `deny ID\|DEST`, `rules [rm ID ...]`, `rules headers ID`, `ca [--pem]` (the inspection CA), `ca rotate`, `log [-f] [-n N]` (`-f` follows, showing each new line once), `unmute [name\|id ...]`, `adopt`, `forget`; all `--env NAME`; `allow` and `deny`: `--scope once\|machine\|environment\|plugin`, `--machine`, `--plugin NAME`, `--once`, `-p/--port`, `--protocol`, `--allow-ech`, `--method`, `--path`, `--inspect`, `--client-cert NAME`, `--header-from-file NAME=PATH`, `--header-stdin NAME`, `--header NAME`, `--during-provision`, `--for`, `--until-stop` | **Extra.** What isolated machines may reach through their proxy ([egress.md](egress.md)). `pending` lists the connections that wait for a person (`-w` goes on listing new ones); `allow` and `deny` take a question's ID or a destination (a name, `*.name` for one label, `**.name` for any depth, an address, a CIDR; the ports are `--port`); `rules` lists the rules, and `rules rm` removes the ones a person made; `log` is the audit of the traffic (the changes to the rules are in `changes --kind egress-rule`); `unmute` asks about a muted machine again; `adopt` makes the allow rules of the Vagrantfile your own (when the daemon only proposes them, or to change them yourself); `forget` removes every rule that a person made in the environment (the Vagrantfile's stay). With `--scope machine`, `--machine` picks the one machine of a question that several machines asked. `--client-cert NAME` (with `--inspect`) has the host present a client certificate that `wei certs client import` stored, when the server asks ([egress.md](egress.md#client-certificates)); `--inspect` has the host look inside the HTTPS of one rule (the environment's CA, made by the `certs` plugin, which must be on, goes in the machines' trust stores); `--header-*` add a header (with a secret value read from a file, standard input or the terminal, never an argument) to a rule's requests; `rules headers ID` replaces or clears them; `ca` shows the CA certificate (`--pem` prints it) and `ca rotate` makes it again; `status` also lists, for each machine, which programs trust the CA, as its agent reported ([egress.md](egress.md#looking-inside-https)). `--plugin NAME` makes a rule for a [plugin's way out](egress.md#plugins) (only for a destination its manifest asks for; a plugin's question is answered `once` or for the `plugin`), and `rules` shows who a rule is for and who made it (a rule the daemon made for a Gossip remote has no `rm`). Only a person decides: the commands refuse to run through a plain-`http` address of another computer. |
| `peers` | `status` (the default), `allow RULE`, `deny RULE`, `rules [rm ID ...]`, `mode open\|restricted`, `denied`; all `--env NAME` | **Extra.** Which machine of an environment may reach which port of another, on routed peers (`peer_network: routed`; [egress.md](egress.md#between-machines)). A rule is `'web -> db:5432'` (or `web db 5432`, which needs no quoting): machine names or `*`, a protocol in front of the destination (`udp://`, `icmp://`, `any://`), ports as `5432`, `5432,5433` or `6000-6010`; `web,api -> db` makes a rule for each source. `allow` and `deny` write a rule (a deny rule beats an allow rule); `mode restricted` lets only the allow rules through, and `mode open` (what it is until you change it) lets every machine reach every port. Writing a rule does not change the mode. `status` shows the mode, whether the host's firewall holds it and how many packets each rule matched. A rule is sent to the host's firewall before it is kept, and cuts the connections it no longer allows. `denied` lists what the host denied between the machines lately (from, to, protocol, port, how often, when). Only a person writes rules here; a Vagrantfile gives its own (`peer_rules`, `peer_default`), which `status` shows as the Vagrantfile's and which are changed there (`wei egress adopt` makes its allow rules yours). An environment whose peers are not routed refuses rules, naming `/egress/peer_network`. Every change is in `changes --kind peer-rule`. |
| `ssh-agent` | `status` (the default), `pending [-w]`, `allow ID [--minutes N]`, `deny ID`, `set [name\|id ...]`, `reset [name\|id ...]`, `log [-n N]`; all `--env NAME`; `set`: `--key SHA256:...`, `--host NAME`, `--confirm each\|never`, `--source any\|cli\|daemon`, `--off`, `-y/--yes` | **Extra.** Agent forwarding into machines ([ssh-agent.md](ssh-agent.md)). With no word it shows each machine's forwarding and the signatures that wait for you; `pending` lists them (`-w` goes on listing new ones); `allow` and `deny` decide one by its ID (`--minutes` also lets the same kind of thing through for a while); `set` is your own policy for machines (it wins over the Vagrantfile's until `reset`); `log` is the audit. `ssh` and `ssh -c` offer your own agent to the session they open while it lives. Only a person decides: the commands refuse to run through a plain-`http` address of another computer. |
| `usb` | `list` (the default), `status [name\|id ...]`, `attach MACHINE DEVICE`, `detach MACHINE DEVICE` | **Extra.** The USB devices of the host (on WSL, those attached with usbipd-win): lists them with whether each can be attached and who has it, gives one to a machine by its place (`1-3`) or ids (`0483:df11`), takes it off. A person only; refusals name the reason. See [usb.md](usb.md). |
| `introspect` | `list` (the default), `grant TOOL [name\|id ...]`, `revoke TOOL [name\|id ...]`, `adopt`, `decline`, `endpoint on\|off\|default`, `tools`, `log [-n N] [--machine NAME] [--all]`; all `--env NAME`; `grant`: `--scope self\|machines\|environment`, `--peer NAME`, `-y/--yes`; `adopt`, `decline`: `--id ID` | **Extra.** What the AI agent inside a machine may use of the host's MCP tools through `wei-agent mcp` ([introspection.md](introspection.md)). With no word it shows each machine's endpoint, grants and proposals; `grant` and `revoke` change them (a scope of `environment` lets the machine read its neighbours' data, so it asks, or needs `-y`); `adopt` and `decline` decide what a Vagrantfile asks for; `log` is the audit of the calls. Only a person decides: the commands refuse to run through a plain-`http` address of another computer. |
| `incus-config` | `list` (the default), `allow`, `decline`, `revoke`, `allowlist`; all `--env NAME`; `allow`, `decline`: `-k/--key KEY` (repeatable), `allow`: `-y/--yes`; `revoke`: `-k/--key KEY` | **Extra.** The Incus options that a Vagrantfile's `incus_config` sets and that are not on the daemon's list of safe ones ([vagrant-compat.md](vagrant-compat.md#incus-options-incus_config)). The machine is made without them. With no word it shows each machine's options that wait for you (each with its value and why it is held), those you allowed and the ones applied; `allow` applies them at the next `reload` (it prints each and asks, unless `-y`), `decline` leaves them out and stops asking until the value changes, `revoke` takes an allowance back, `allowlist` prints the list. Only a person decides: the commands refuse to run through a plain-`http` address of another computer. |
| `plugin` | `list` (the default), `status PLUGIN [--probe]`, `enable PLUGIN [-y] [--with-certs]`, `decline PLUGIN`, `disable PLUGIN [--delete-data] [-y]`, `call PLUGIN METHOD PATH [-H NAME:VALUE ...] [--data TEXT\|-]`, `install FILE\|URL [--sha256 HEX] [--as NAME] [--follow] [--daemon-fetch] [--enable] [--machines all\|NAME,...] [-y]`, `packages`, `inspect FILE`, `trust [list\|add KEYFILE --name NAME\|remove KEY]`, `payload FILE`, `sign FILE SIG [-o FILE] [-f]`, `uninstall NAME\|DIGEST [--delete-data]`, `pack DIR [-o FILE] [--arch amd64\|arm64] [--rootfs DIR] [--force]`, `egress PLUGIN`; the commands that act on one environment take `--env NAME` (`install` with `--enable`) | **Extra.** The plugins of the environment ([plugins.md](plugins.md)): services that ship with the daemon, and third-party packages you install, each in a container of its own with its data in a volume of the environment. `enable` prints the manifest and the permissions the plugin requires, and asks before it turns the plugin on (turning it on accepts them); `-y` says you read them. For a plugin that needs another one, which is off (`gossip` needs `certs` for its HTTPS certificate), it also prints a notice saying what is lost without it; at a terminal it asks "Turn certs on too?" and, on yes, shows certs' own manifest and permissions and asks for those first, then goes on to the plugin. `-y` never turns the other plugin on; `--with-certs` does (with `-y`, after printing both manifests; without it, each is asked), and away from a terminal and without the flag the command only prints the notice. `status` also prints the plugin's health (`--probe` asks the plugin now). `decline` says no to a plugin that the Vagrantfile lists with `config.wei.plugins`. `disable` keeps the data; `--delete-data` removes it too and asks. `call` calls an endpoint as you, to look at the plugin. `enable` of a third-party plugin shows its [review](plugins.md#the-review): where it comes from, what it is, each permission in words, the machines it will serve, its limits and the daemon's fixed sentences; accepting a plugin with an elevated permission (`machines.list`, or a storage pool that can't enforce disk limits) means typing the plugin's name, and `--machines all\|NAME,...` chooses the machines it serves ([Which machines](plugins.md#which-machines)); `-y` for one that serves machines needs `--machines`. `install` stores a third-party package (a `.weiplugin` file; [plugins.md](plugins.md#third-party-plugins)) and prints the review, and stops there unless `--enable` (with `--env`) also turns it on: at a terminal it shows the package's SHA-256 and asks, and with `-y` it wants `--sha256` with the digest you expect (a different file is refused, `digest_mismatch`). `--as` gives the plugin the local name (it must not look like one of the daemon's: `plugin_name_reserved`). `install` of an `https` address downloads it on your computer (`--sha256` is required; a redirect to another host wants `--follow`), or, with `--daemon-fetch`, has the daemon fetch it from an address its administrator listed ([plugins.md](plugins.md#where-a-package-comes-from)). Nothing runs until you accept. `trust` is the list of publishers' SSH keys that you trust ([plugins.md](plugins.md#who-made-it-signatures-and-the-trust-list)); `payload` prints what a publisher signs and `sign` puts the signature that `ssh-keygen -Y sign -n wei-plugin` made into a package ([plugin-authors.md](plugin-authors.md#signing-a-package)). `packages` lists the stored packages (name, version, publisher as a claim, digest, size, the environments that have it on). `inspect` reads a file **with no daemon**, checks it and prints the review: for a person who wants to look before installing, and for a publisher. `uninstall` removes a stored package and its image; it is refused while any environment has the plugin on (`plugin_in_use`), and keeps the plugin's data unless `--delete-data` (which asks). `pack` is for publishers: it makes a package from a folder with `plugin.yaml` and a `rootfs/`, and checks it the way the daemon does ([plugin-authors.md](plugin-authors.md#testing-it)); `-o` names the file, `--force` replaces it. `egress PLUGIN` shows a plugin's way out: what its manifest asks to reach, its rules and its questions, and whether its proxy is attached ([egress.md](egress.md#plugins)). `update`, `expunge`, `repair` and `license` are Vagrant's: they answer with one sentence. Only a person changes plugins: the commands refuse to run through a plain-`http` address of another computer. |
| `certs` | `status` (the default), `ca [--environment\|--inspection] [--pem]` (one of the environment's two authorities; `--pem` prints its root, public), `ca rotate environment\|inspection` (makes that authority again), `issued [--kind inspection\|ca\|trust\|internal\|grant] [--name N] [--since 24h] [--limit N]`, `trust` (lists), `trust anchor FILE --host NAME ... [--note]`, `trust pin NAME --spki-sha256 HEX \| --from-cert FILE`, `trust remove ID`, `requests` (lists), `requests trust ID [--host NAME ...]`, `requests dismiss ID`, `client` (lists; the default), `client import NAME --cert FILE\|- --key FILE\|-`, `client show NAME [--pem]`, `client rm NAME [--force]`, `grants`, `grant MACHINE [NAME ...] [--adopt\|--decline\|--revoke]`, `list [--machine M] [--revoked\|--live]`, `issue MACHINE [--name N ...] [--csr FILE\|-] [--client] [--days N] [--out DIR]`, `revoke SERIAL`, `policy [DAYS]`, `outage [--strict\|--serve-cached]`; all `--env NAME` | **Extra.** The environment's certificate manager (the `certs` [plugin](plugins.md)): the authority that HTTPS inspection uses, what it issued (never a key), what the environment trusts of the servers it talks to (anchors and pins), the requests that failed connections made to trust a server's authority ([egress.md](egress.md#the-certificate-manager)), and the client certificates the host presents to a server that asks for one (certificate and key imported by a person; the key is write-only and never shown, read from a file or standard input, never an argument; [egress.md](egress.md#client-certificates)), and the machines' own certificates ([egress.md](egress.md#certificates-for-the-machines)): `grant` lets a machine hold certificates for its own names and more (`--adopt` and `--decline` answer what its Vagrantfile asks for, `--revoke` takes the grant away and revokes what it holds), `issue` has one made for a person (`--csr` keeps the key with you; without it the key is made once and written, mode 0600, into `--out`, never printed), `list` shows the live ones, `revoke` revokes one by its serial, `policy` shows or sets how many days they last (1 to 90; 7 unless set), `outage` shows or sets what inspected connections do while the plugin is not running: carry the names the daemon holds a valid certificate for (the default) or, with `--strict`, refuse them all ([egress.md](egress.md#when-the-certificate-manager-is-not-running)). Only a person changes the trust or answers: the commands refuse to run through a plain-`http` address of another computer. |
| `jobs` | `list [ENV]` (the default), `cancel ID`, `move ID --first\|--before ID`; all `--env NAME` (or the environment as the first word) | **Extra.** The environment's job queue (the `jobs` [plugin](plugins.md#jobs-the-job-queue), which must be on): the slots in use, the memory the running jobs hold of the budget, and the jobs, running first and then in the order they will run, with the machine, the kind, the memory and how long each has waited (a job's name is its machine's text, cleaned). `cancel` takes a waiting job out of the queue, or stops a running one at its machine's next heartbeat. `move` takes a waiting job first, or before another of the same kind; it needs exactly one of `--first` and `--before`, and says where the job is now. Only a person cancels or moves. The machines use the queue with `wei-agent job` ([guest-agent.md](guest-agent.md#the-job-queue)). |
| `gossip` | `status` (the default), `log MACHINE [REF] [-n N]`, `diff MACHINE [REF] [--against MACHINE[:REF]]`, `fetch [REMOTE\|--all]`, `remote ls\|show\|add\|set\|rm\|credential\|check\|proposals\|confirm\|decline`; all `--env NAME` | **Extra.** The environment's own Git repository (the `gossip` [plugin](gossip.md), which must be on): the Git URLs the machines use (its first lines; you have no Git URL yourself), its certificate, every machine's refs, the state of the shared mount (the export and each machine's inbox), the commits of one machine's ref (`log wei notes` is the history of the composed `wei/notes`), and what a ref changes or how it differs from another machine's. What a machine pushed is shown cleaned of control and direction characters. `remote` keeps the repositories outside the environment that Gossip fetches from ([gossip.md](gossip.md#remotes)): `add NAME URL` (`--fetch-every`, `--no-fetch`, `--push-rule`, `--policy FILE`), `set`, `rm`, `credential NAME --kind basic\|bearer [--user U]` (the secret is read from standard input, a file with `--secret-file` or a hidden prompt, never an argument; `--clear` removes it), `check NAME` (what the push policy says of a push, nothing is pushed), and `proposals`, `confirm` and `decline` for the remotes that a Vagrantfile lists. `fetch` fetches now. The machines use Git itself, with `wei-agent gossip` ([gossip.md](gossip.md)). |
| `env` | `add-machine ENV NAME --box BOX`, `remove [NAME]` with `--keep-volumes` or `--delete-volumes` | **Extra.** `env add-machine` adds one machine to an environment that a launch made, from a box (`--box` takes an id or a name; `--box-version` and `--vm` tell boxes of one name apart), and brings it up alone, leaving the others as they are. It takes the options of a launch for that machine (`--cpus`, `--memory`, `--disk`, `--port HOST:GUEST` (repeatable), `-P NAME=VALUE` for a box's parameters, `--forward-ssh-agent`) and `--plugin-machines PLUGIN` (repeatable) to add the machine to the machine list of a [plugin](plugins.md) that serves only some machines. It is refused for an environment of a Vagrantfile (its machines come from the file: add the machine there and run `wei up`) and names the field the daemon refuses. `env remove` removes an environment whose machines are all gone (never created, or destroyed), and forgets its egress rules, SSH-agent policy and introspection grants. When it has volumes of yours it asks what becomes of them (keep or delete) at a terminal, and without one wants `--keep-volumes` or `--delete-volumes`; it refuses while a machine exists, naming it. A [plugin's](plugins.md#where-it-keeps-its-data) data is not asked about: it is deleted with the environment either way, the command says so, and `--keep-volumes` on an environment whose only volumes are plugins' data is refused. ([volumes.md](volumes.md#removing-an-environment)) |
| `changes` | `--env NAME`, `--machine NAME` (needs `--env`), `--kind operation\|volume\|egress-rule\|ssh-server\|service\|usb\|lifecycle\|plugin\|incus-config\|funnel\|peer-rule` (repeatable), `--by person\|vagrantfile\|machine\|daemon`, `--since 2h`, `-n N` (50, at most 500) | **Extra.** The change log of the daemon: what changed in the environments and who changed it (operations when they start and end, volumes, network rules, the state of a machine's SSH server), the last at the bottom. The same list as **Activity** in the web UI ([web-ui.md](web-ui.md#activity)). Without `--env` it lists every environment, also one that was forgotten. A secret's value is never in it. `volume log` is `changes --kind volume` for the environment. |
| `operation [ID]` | `--cancel` | **Extra.** Without an ID lists recent operations; with one, replays its output and follows it. |
| `completion bash\|zsh` | | **Extra.** Prints a completion script: commands, subcommands (`box add`) and options, including the `--no-` forms. |
| `cloud`, `login`, `share`, `rdp`, `winrm`, `winrm-config`, `powershell`, `serve`, `push` | | **Not supported.** One sentence on stderr, exit status 1. |

Global options (before or after the command): `--[no-]color`,
`--machine-readable`, `--no-tty`, `--timestamp`, `-h`, `-v`. `--debug` is accepted
and does nothing. Options may stand among the arguments (`destroy web -f db`), and `--`
ends them: for `ssh`, what follows goes to `ssh` as it is. `ui` and `mcp` take
every word after their name as their own.

### Help and mistakes

`COMMAND -h` (or `help COMMAND`) prints the command's usage, its arguments and its options to
standard output and exits `0`. `wei -h` lists the commands in two groups, and
names the Vagrant commands that aren't available. A mistake of the command line
(an unknown command or option, a missing value, the wrong number of arguments) prints the
usage of the command and then `wei: error: MESSAGE` on standard error, and exits `1`;
the message names the option or word at fault. An option that Vagrant has and this program
can't honour (for example `package --base`, `box add --insecure`, `init --template`) is refused
by name, with the reason.

Machine arguments are names, `/regular expressions/` (matched against the
names), or the IDs of `global-status` (a prefix of three or more characters is
enough; a name wins over an ID). Commands that need one machine (`ssh`, `port`,
`package`, `upload`) take the primary machine, or the only one, or else say that
a name is needed. `up` without names starts the machines that don't say
`autostart: false`; other commands take every machine.

An ID works from any folder and without a Vagrantfile, using the configuration
the daemon already holds. Then triggers and Ansible on the host (which are in the
Vagrantfile) don't run, and the CLI says so.

### Environment variables

| Variable | |
|---|---|
| `VAGRANT_CWD` | Where to look for the Vagrantfile. |
| `VAGRANT_VAGRANTFILE` | The Vagrantfile's name. It is also searched for in the folders above. |
| `VAGRANT_DEFAULT_PROVIDER` | `incus` is accepted; another value gives a warning and `incus` is used. |
| `VAGRANT_LOG` | Ignored. |
| `NO_COLOR`, `VAGRANT_NO_COLOR`, `VAGRANT_FORCE_COLOR` | Colour only on a terminal, unless forced. |
| `WEI_SOCKET` | The daemon's socket (default `/run/wei/api.socket`). |
| `WEI_RUBY` | Which Ruby reads the Vagrantfile: unset or `builtin`, `host`, or the path of a Ruby. See [Which Ruby](#which-ruby). |

### Exit codes

`0` success; `1` any failure, including a declined `destroy`, a Ctrl-C and a
command without a name; `ssh -c` returns the remote command's status; a trigger
with `abort` returns its status. `-h` exits `0`; running with no command prints
the help and exits `1`.

## Reading the Vagrantfile

Ruby evaluates the Vagrantfile and only reports what it says; all decisions are
made by the CLI.

- **Problems** are settings the CLI can't honour (`public_network`, an unknown
  provisioner, an option it doesn't know...). Every command that sends the
  specification stops before anything is changed, and lists *all* problems with
  `file:line`.
- **Warnings** are settings that are accepted but have no effect. They go to
  stderr, once per run.
- Commands that don't need the Vagrantfile (`status`, `halt`, `ssh`,
  `destroy` of what exists, and commands by ID) keep working when it is broken or
  has problems, with a warning that they go on with what the daemon knows.
- A Vagrantfile that raises an error or has a syntax error is reported with its
  file, line and the frames in your own files.
- The Vagrantfile's own `puts` goes to stdout, except for commands whose output is data
  (`ssh-config`, `ssh`, `port`, `status`, `global-status`, `box`, `version`) and
  with `--machine-readable`, where it goes to stderr.
- `config.vagrant.sensitive` and `sensitive: true` provisioners: their values
  are never printed, not in output, errors, debug text or `ssh-config`; they
  appear as `***`.
- `config.vagrant.plugins` are not installed; a warning says so. `Vagrant.has_plugin?`
  is always false.
- The `incus` provider block: `type` (`"container"` or `"vm"`), `cpus`,
  `memory` (MiB, or text such as `"2GB"`), `disk` (GiB, or text), `config` (a
  hash of Incus instance options). If there is no `incus` block, `cpus` and
  `memory` of the provider blocks of other providers (`virtualbox`, ...) are
  used, because the same numbers mean the same thing; their other settings give a
  warning. `incus` wins where both set a value.

### Environments

The daemon knows a project as an *environment*. The CLI keeps the name in
`.wei/environment.json` next to the Vagrantfile (not in
`.vagrant/`), with a `.gitignore` of its own that keeps the folder out of Git.
The folder is `0700`: it holds the machines' private SSH keys (each in a `0600`
file).

The name is the folder's name and six random hex digits, unique and valid for
the API. The CLI never takes over another folder's environment:

- **A copy of a project folder** (the record is copied with it, but the
  daemon has the environment under the original's path, and the original still
  names it) gets a *new* environment, with a note.
- **A moved folder** (the original path no longer has that record) keeps its
  environment; the next specification sent updates its path.
- **A deleted record** is found again by the folder's path.

### Owner

Synced files get the user and group IDs of the **project folder's owner**. If
root owns it, which is what `/mnt/c` looks like in WSL whoever you are, the
CLI takes `SUDO_UID` and `SUDO_GID` when it was started with `sudo`; otherwise
the user it runs as, if that isn't root; only a real root with no one behind it
keeps root, and the daemon says so when it makes the folders available.

### Which Ruby

The program has a small Ruby inside it (mruby 4.1), so a Vagrantfile is read on a computer without Ruby, on Windows and
in the WSL image too. It has no network, no sub-processes except the commands the
Vagrantfile itself runs, and it can't use more than 512 MiB. `WEI_RUBY`
chooses:

| Value | Meaning |
|---|---|
| unset or `builtin` | The built-in Ruby; the computer's Ruby (2.7 or newer) only when the Vagrantfile needs something that the built-in Ruby lacks (below). |
| `host` | Always the `ruby` in `PATH`. The same result as the built-in one, for everything that both have. |
| a path | Always that Ruby. |

**When it uses the computer's Ruby anyway.** If the Vagrantfile uses a library or
gem that the built-in Ruby doesn't have (`nokogiri`, `net/http`...), a method or
constant of Ruby's core that mruby lacks, a syntax that mruby can't read, or a
seeded random number generator (`srand(1)`: Ruby's numbers for a seed differ), the
program starts again with the computer's Ruby, if there is one, and nothing is shown
twice: the Vagrantfile's output is held back until it is known which Ruby runs it.
That is only possible while the Vagrantfile has not yet run a command (`system`,
backticks...), written a file, or read its input. After that, or with no Ruby installed, it
stops and says what is missing:

```
The Vagrantfile can't be read by the built-in Ruby:
  Vagrantfile: the Vagrantfile needs more than the built-in Ruby has: Marshal. Install Ruby
  2.7 or newer (for example `sudo apt install ruby`) and the computer's Ruby is used for
  this Vagrantfile, or set WEI_RUBY=host to always use it.
```

A plain mistake in the Vagrantfile (a typo, a missing file, a wrong argument) gives
the same error as with Ruby: file, line, message and the frames in your own files.

**What the built-in Ruby has.** Ruby's core classes (String, Integer, Float, Array,
Hash, Range, Regexp, Time, Struct, Set, Comparable, Enumerable and the others; `format`
and `Float#round` as CRuby does them, Unicode strings by character), `File`, `Dir`,
`ENV`, `Process`, `Kernel#system` and backticks, and from the standard library:
`yaml` (Psych's rules: `YAML.load` is safe, aliases need `aliases: true`), `json`,
`erb`, `fileutils`, `pathname`, `tmpdir`, `tempfile`, `securerandom`, `digest`, `base64`,
`shellwords`, `ostruct`, `ipaddr`, `open3`, `stringio`, `forwardable`, `singleton`, `delegate`,
`logger`, `benchmark`, `timeout`, `monitor`, `etc`, `socket` (`gethostname`), `uri`, `time`
and `date` (the common parts), `set`, `rbconfig`.

**Where it differs from Ruby.** For everything else the results were compared with Ruby 2.7 to 4.0
on the same programs, and only these differ:

- A binary string and a UTF-8 string with the same bytes compare equal; `encode` to
  UTF-16, UTF-32, ISO-8859-1 and ASCII works, but the result is labelled binary (its
  bytes are right); other encodings need the computer's Ruby.
- `$~` and `$1` after `case`/`when` on a regular expression, or `grep` with a block, are
  not set: such a Vagrantfile uses the computer's Ruby. So does
  `/(?<name>..)/ =~ string` that makes the local variable `name`, `\p{Han}`-style regular
  expression classes, and atomic groups.
- Pattern matching (`case`/`in`, `=>` and `in`) works as in Ruby for value, array, find and hash
  patterns, `**nil`, `**rest`, `|`, pins, guards, `deconstruct` and `deconstruct_keys` of your own
  classes and of Struct and Data, and the messages of `NoMatchingPatternError` and
  `NoMatchingPatternKeyError`. It was compared with Ruby on thousands of generated patterns.
- What the compiler can't read or generate (a flip-flop `if (a)..(b)`, `BEGIN { }`,
  `alias $new $old`, `A::B ||= 1`, `defined?` of a call with a receiver such as
  `defined?(String.new)`, the arity or parameters of a method with keyword arguments) uses the
  computer's Ruby; so does anything that asks whether Ruby's own method or constant exists
  (`respond_to?`, `method_defined?`, `const_defined?`, `method`, `instance_method`) and gets
  "no" where Ruby says "yes" (`Module#refine`, `using`, `private_class_method`,
  `private_constant`, `Hash#compare_by_identity`, `Ractor`, `ObjectSpace::WeakMap`,
  `Float#rationalize`, `String#to_r`...).
- Smaller differences that are not detected (a Vagrantfile that depends on them gives another
  result with `WEI_RUBY=host`): `private` (without arguments) before `attr_reader`
  doesn't make the reader private; adding a key to a Hash while iterating over it isn't an
  error; a Range and a Set aren't frozen; `Array#pack` returns a UTF-8 string, not a binary
  one; `Kernel` functions such as `puts` are public methods of every object; an object's
  `coerce` and `to_str` are not used by `3 + obj` and `'a' + obj` (a `TypeError`; `to_ary` is
  used by multiple assignment and block parameters); `prepend` of a module that the class
  already includes is not done; `$!` is put back when a `begin` ends or a `return` leaves a
  `rescue` clause, but not for `break` or `next` out of one; an exception raised inside a
  `rescue` has `cause` set, also one that Ruby raises itself, but only while `$!` is set.
- IPAddr is the library's documented interface (new, to_s, to_range, include?, succ, `|`, `&`,
  `mask`, prefix, the family tests and the `IPAddr::Error` family) written for this program; its
  messages and edge cases are those of Ruby 3.4 and 4.0 (the zone, `::ffff:127.0.0.1` and the
  mask of `ipv4_mapped` differ in older Rubies).
- `Thread`, `Marshal`, `ObjectSpace.each_object`, `fork`, `spawn` and sockets are not there.
- `Time` and `Date` are written in Ruby on nanoseconds; the zone is `TZ` or the computer's
  (the zone database is built in). A time made from a Float that has more digits than a
  nanosecond (`Time.utc(2000, 1, 1, 0, 0, 0.1)`) can't show its exact fraction: `inspect`,
  `subsec` and `to_r` of it use the computer's Ruby.
- `JSON` follows the `json` of Ruby 3.4 (comments, `\q` as `q`, floats written as `1.0e+20` from
  `1e20`); Ruby 4.0's `json` is stricter in a few places. `pp` and `pretty_inspect` are `p`
  for what fits in a line; a longer value uses the computer's Ruby (Ruby breaks it into lines).
- Error messages are worded as Ruby 3.4 words them (a Ruby of another version words some
  differently); those of a few of Ruby's own methods still have mruby's words, never another class.
- Ctrl-C stops a Vagrantfile that loops (Ruby has no limit of time either); endless recursion
  ends with `SystemStackError`; a Vagrantfile that wants more than 512 MiB fails with an error
  that says so.

## Boxes

A `config.vm.box` name that Incus knows as an image (`images:debian/13/cloud`,
`ubuntu:24.04`, ...) goes through as it is. An added box is used by its name and
`box_version`. The CLI **never substitutes a box silently**: a Vagrant name such
as `debian/bookworm64` fails, naming the image to use. It knows these:

| Vagrant box | Image |
|---|---|
| `debian/bookworm64`, `generic/debian12`, `bento/debian-12` | `images:debian/12/cloud` |
| `ubuntu/jammy64`, `generic/ubuntu2204`, `bento/ubuntu-22.04` | `images:ubuntu/22.04/cloud` |
| `generic/alpine322` | `images:alpine/3.22/cloud` |
| `centos/9`, `centos/10`, `rockylinux/9`, `rockylinux/10`, `almalinux/9`, `almalinux/10`, `fedora/43`, `archlinux/archlinux`, `opensuse/Tumbleweed.x86_64` | `images:centos/9-Stream/cloud`, `images:centos/10-Stream/cloud`, `images:rockylinux/9/cloud`, `images:rockylinux/10/cloud`, `images:almalinux/9/cloud`, `images:almalinux/10/cloud`, `images:fedora/43/cloud`, `images:archlinux/cloud`, `images:opensuse/tumbleweed/cloud` |

(Debian and Ubuntu code names and versions follow the same pattern. The image server drops old
releases, so the number in a name may map to an image that is gone: `incus image list images: os=Fedora` shows
what it has.)

`config.vm.box_url` (an `https` address or a file) is added first if the box
isn't there; checksums are `sha256` only. `box add` takes a name, an `https`
address or a file (gzip, zstd or an uncompressed tar), `--name`, `--box-version`, `--checksum`, `-f`; `--vm` makes a
virtual-machine box (extra). `--insecure` and the other TLS options are
refused. `box list` shows `name (incus, version)`; `box remove` needs
`--box-version` or `--all` when several versions exist; `box update` fetches
boxes that came from an image server again (a box from a file has no newer
version to look for); `box outdated` checks the boxes of the [catalog](catalog.md) (a recipe that has changed, and with the image server the base image) and says
that it can't ask about any other box; `box catalog list|show NAME|build NAME[@VERSION]` is the catalog (`--type`, `-f`; `show` of a service says its ports, its credentials volume, and its parameters with `i.parameter`); `box prune` keeps the most recently added version of each name (`-n`, `-f`,
`-k`).

A box can [suggest plugins](catalog.md#suggested-plugins) for the web UI's launch dialog (nothing is turned on by it): `box add NAME --suggest-plugin NAME` (repeatable, at most 8, built-in plugins), and
`box plugins NAME` shows them, `box plugins NAME --suggest certs --suggest gossip` replaces them and `box plugins NAME --clear` says none. A name is refused naming the flag, or
the daemon's field (`/suggested_plugins/0`) when it ships no such plugin. `box list --box-info` and `--machine-readable` (`box-suggested-plugins`) show them. `up` does not read them; a Vagrantfile's
`config.wei.plugins` is the project's own proposal.

### package

`package` turns a machine into a box on the daemon. The API can't
give a file, so `--output NAME` is the *name* of the box (`mybox`, `me/mybox`);
a name that looks like a file (`out.box`, `./x`) is refused. `--base`,
`--include` and `--vagrantfile` aren't supported. Use the box with
`config.vm.box = "NAME"`.

**A running machine** is refused unless you say how it is copied (the refusal says so):

- `--live` makes the box from a snapshot of the machine that the daemon takes while it runs. The machine keeps running and
  nothing in it changes. The copy is **crash-consistent**: it is what the disk held at that moment, as if the power had been cut, so a program
  that was in the middle of writing may have left a file half done. A database that recovers from a crash does, and a file you were saving may not be whole.
- `--stop` halts the machine first, cleanly, and makes the box from the stopped machine, which is a clean copy. The machine stays halted.

Give one of them, not both. Neither does anything to a machine that is already halted. A Windows machine is packaged halted: `--live` is
refused for it, and `--stop` works.

**What is left out.** The box is not a copy of the machine's identity. The daemon starts a copy of the machine with no network, has
the guest agent take the following out of it, stops it and makes the box from that copy; the machine itself is never changed. A box made from a
halted machine is made the same way. The box keeps your files and the software you installed, and not:

- the machine's id (`/etc/machine-id`; the new machine makes its own), its SSH host keys, and cloud-init's record of having run;
- the certificates the agent made for the machine and their private keys, and the agent's own state (its jobs and records);
- the CA entries that the environment and the egress inspection put in the machine's trust store, and the proxy and isolation settings they made;
- the hosts-file blocks of the peers and the resolver, and the telemetry profile script;
- the keys the daemon put in `authorized_keys` (the machine's own SSH user stays; a new machine gets its own keys), and the state of a Tailscale
  program that you ran inside the machine (`/var/lib/tailscale/tailscaled.state`; the daemon's own tailnet membership is on the host and is not in the box).

Your Git remotes and settings (for example the `gossip` remote of a working tree) are your files and stay; they point at a place that does not
exist in another environment, and `git remote remove gossip` takes one out. The window of the copy is a few minutes at most; if the daemon stops in the
middle, the temporary copy and snapshot are removed when it starts again.

**Suggested plugins.** The box suggests the [built-in plugins](plugins.md) that are on in the machine's environment, so that a machine
launched from it is offered them ticked ([catalog.md](catalog.md#suggested-plugins)). `--suggest-plugin NAME` (repeatable, at most 8) says which instead,
and `--no-suggest-plugins` says none. They are only suggestions: nothing is turned on by them, and a plugin that someone installed (a package) is never
suggested. `wei box plugins NAME` changes them later.

The box's image is compressed with zstd, which is much smaller than the
uncompressed image and several times faster to make than gzip, Incus's own
default. A host without the `zstd` program stores the box uncompressed instead,
and packaging still works. The box stays in the daemon's Incus and never becomes
a `.box` file, so the compression isn't visible to other tools. If you export
its image yourself with `incus image export`, the file is a zstd tar that
Incus and any tool that reads zstd can open, and `wei box add` takes it back
(a box file may be gzip, zstd or an uncompressed tar, told from its first bytes; a
zstd file that asks for a window over 128 MiB is refused, so compress it with
`zstd --long=27` or less).

## Provisioners

- **shell**: `inline`, `path` (relative to the Vagrantfile, or an `https` address with
  `md5`/`sha1`/`sha256`/`sha384`/`sha512` checks; plain `http` is refused),
  `args` (a string, split like a shell without expanding anything, with a
  warning when it holds `$ ; | & < > * ~`; or a list), `env`, `privileged`,
  `reboot`, `keep_color`, `binary`, `sensitive`, `name`, `run`. `upload_path`
  is warned about; the PowerShell options are refused.
- **file**: a file or folder is uploaded; a folder behaves as `cp -r` (the
  destination names it, or contains it when it exists). `dir/` copies the
  contents.
- **ansible_local**: runs inside the machine.
- **ansible** (on the host): runs `ansible-playbook` from the CLI with an
  inventory made from the machine's SSH details (private key in a `0600` file),
  `playbook_command`, `extra_vars` (in a `0600` file), `galaxy_role_file` and the
  common options. If Ansible isn't installed, the message says what to
  install.
- Any other provisioner type, `before:`/`after:` with a name that doesn't exist,
  and unknown options are **refused**, naming the file and line.

`before:` and `after:` are resolved by the CLI: next to the named provisioner;
`:all` first or last; `:each` repeats the provisioner around each other one,
named `name@other`.

Unnamed provisioners are named `<type>-N` (`shell-1`, `shell-2`, ...) in the
order of the Vagrantfile, so that `run: once` holds. A name may not be a type's
name (`shell`), because `--provision-with` takes names and types.

**Mixing host and guest provisioners.** The daemon runs `shell`, `file` and
`ansible_local`; `ansible` runs on the host. When a machine has both, the CLI
keeps the Vagrantfile's order by splitting the work: it brings the machine up
without provisioning, then goes through the provisioners in order. Each run of
guest provisioners is one `:provision` call that names exactly the ones that
should run, which the CLI works out from the daemon's state (so `run: once` is
honoured; the daemon would run a named provisioner whatever its policy), and each
host provisioner runs in the CLI. The state of the host ones (did the `once`
provisioner run?) is kept in `.wei/machines/NAME/` and starts again
when the machine is made again.

## Triggers

`config.trigger.before`/`after` run in the CLI. `run` (host), `run_remote` (in the
machine), `info`, `warn`, `name`, `on_error`, `ignore`, `only_on`, `exit_codes` and
`abort` are honoured. Host steps are listed in the specification's `host_steps`, so
the web UI can say that it skips them. The commands that fire triggers are `up`,
`destroy`, `halt`, `reload`, `provision`, `resume`, `suspend`, `ssh` (and `ssh -c`),
`snapshot save`/`restore`/`delete`/`push`/`pop` and `package`, and `:all` means
those.

**Triggers of the default type** (and `type: :action`, which is treated the same
way, with a warning once) run around each machine, as the documentation says: before
a machine's part of the command, then that machine's part, then the triggers that
wait for `after`. Outer triggers (written outside `config.vm.define`) run for every
machine the command names, then the machine's own, in that order. `only_on` picks
the machines. With `up a b --no-parallel`:

```
before a, up a, after a, before b, up b, after b
```

Without `--no-parallel`, the machines that have a trigger for the command go at the
same time, each with its triggers around its own part; the machines without one are
started together, in one request to the daemon. A project that has no trigger for
the command sends one request for all machines, as it always did.

- A failing trigger (`on_error` is `:halt` unless it says `:continue`) ends that
  machine's part. One after another (`--no-parallel`), the machines after it are not
  started and the command fails. At the same time, the other machines' parts that
  are already running are not interrupted, and the command fails when they end.
  `abort` ends the command with its status in the same way. The after-triggers of
  a machine whose part failed don't run.
- Only `up` and `destroy` have `--[no-]parallel`; the other commands act on their
  machines at the same time, which is the parallel behaviour above.
- The Vagrantfile is sent and the boxes are fetched once, before the first
  machine's trigger, so when a machine's before-trigger fails, the daemon already
  holds the specification that was sent.

**`type: :command`** triggers run before or after the command itself, once,
whatever number of machines it names. The documentation says that they are not tied
to a machine, so these are refused, naming the field: a `:command` trigger inside
`config.vm.define`, `run_remote` and `only_on` in one. They can wait for the commands
above and for `status`, so the example of the documentation (`config.trigger.after
:status, type: :command`) works. A `:command` trigger runs when the command has a
machine to work on (`up` with no machine to start, or `halt` with none created, says
so and runs none).

`type: :hook` is refused, and so is a Ruby block (`t.ruby`): it can't run once the
Ruby process is gone, and is reported as a problem. `type: :action` with the
internal action's class names (`GracefulHalt`...) is refused as an action that a
trigger can't wait for.

**One snapshot of the whole environment** (`snapshot save`, `restore` or `delete`
with no machine name) is one operation of the daemon for all machines at one moment,
so each machine's before-trigger runs, then the operation, then each machine's
after-trigger. A snapshot that names a machine has the machine's own.

## ssh and the API terminal

`ssh` uses the system `ssh` with the details from the daemon: the private key
in a `0600` file in `.wei/`, the host key in a `known_hosts` file
(strict checking), `IdentitiesOnly`. Many images (`images:` cloud images) have
**no SSH server**. Then `ssh-config` says so, and `ssh` uses the daemon's API
terminal (a login shell), said once. `ssh -c COMMAND` works too and returns the
command's status; there is no separate stderr then, since a terminal has one
stream. Extra `ssh` arguments (after `--`) need the SSH server.

A machine whose box has no SSH server at `up` does not stay that way if you
install one: the guest agent looks every 15 seconds, and the daemon adds the SSH
forward and keeps the host keys within a few seconds of `sshd` answering, with no
`up --provision` and no provisioner run. The next `ssh` or `ssh-config` then uses
it. One that stops is shown as stopped after about a minute (a restart is not a
change); the forward stays, so the port is the same when it comes back. The
machine's `ssh` field (`status --json`, and the SSH pane of the web UI) says which
it is and why. A machine whose guest agent is older than this one still needs a
`provision` to find the server. Windows machines have none of ours.

## Output

Progress lines are `==> web: step`; output of provisioners is `    web: line`,
shown live and a line at a time, so parallel machines don't mix lines. Text
from a guest is cleaned of terminal control sequences (a guest is untrusted),
except colours with `keep_color`. Colour only appears on a terminal (see the
variables above).

**Ctrl-C** asks the daemon to cancel the operation and waits for it to end; a
second one leaves at once and prints how to look at it again (`operation ID`).
A Ctrl-C that comes while the daemon is still making the operation is kept, and
cancels the operation as soon as the daemon has named it.
A machine that is busy with another operation (409) says which operation holds
it, and how to watch or cancel it.

## Differences from Vagrant

This list comes from running a two-machine Vagrantfile (private network,
forwarded port, synced folder, `run: once` and `run: always`, triggers) through
`up`, a second `up`, `reload`, `provision`, `halt`, `suspend`, `resume`,
snapshots and `destroy` on a real Incus, and comparing what happens with
[Vagrant's documentation](https://developer.hashicorp.com/vagrant/docs). Real
Vagrant was not run for the comparison. Where the
documentation doesn't say, the entry says "not specified".

| Vagrant (documentation) | Here |
|---|---|
| Provider is `virtualbox`, `libvirt`, ... : `Bringing machine 'web' up with 'virtualbox' provider...` | The provider is called `incus`. The line is the same with that name. |
| State is kept in `.vagrant/` | It is kept in `.wei/` (see above). |
| Machine IDs in `global-status` are 7 hex digits, picked at random when the machine is created | 7 hex digits as well, but computed from the environment and machine names: the same on every host, and different from any Vagrant ID. |
| `reload`, `resume`, `provision`, `halt`, `suspend` on a machine that isn't created | Each says `NAME: The machine isn't created. Moving on...` and goes on with the other machines, exit 0 (as Vagrant does). `provision` on a created machine that isn't running is an error. |
| `vagrant ssh` is always an SSH connection | Only when the machine has an SSH server. Most `images:` cloud images don't; then `ssh` and `ssh -c` use the daemon's terminal API, as the SSH user (`vagrant`), with a login shell. `-c` returns the command's status, but stdout and stderr come as one stream; ssh options after `--`, port forwarding, agent forwarding and X11 don't work (a message says so, once). With an SSH server, the system `ssh` is used with the key file and host keys kept in `.wei/`. One installed after `up` is found by itself (see [ssh](#ssh-and-the-api-terminal)). |
| `ssh-config` prints `StrictHostKeyChecking no` and `UserKnownHostsFile /dev/null` | It prints a known-hosts file with the machine's real host keys and checks them, so a new machine under the same port is not mistaken for the old one. `ssh -F` with its output works unchanged. |
| `vagrant ssh -c` exits with the command's status | The same, also through the terminal. |
| `destroy` asks `Are you sure you want to destroy the 'web' VM? [y/N]` | It asks about each machine; with no terminal it refuses (exit 1) unless `-f`. |
| `run: once` provisioners run again with `--provision` or `provision --provision-with NAME` | The same. A plain `up` or `reload` doesn't run them again. |
| The project folder is shared as `/vagrant` | The same, unless `synced_folder ".", "/vagrant", disabled: true`. Files written in the guest belong to the project folder's owner on the host (see [Owner](#owner)). |
| Suspend saves memory | Containers are paused only, so a suspended container doesn't survive a host restart (see [vagrant-compat](vagrant-compat.md)). |
| Snapshots can restore memory (provider dependent) | Files only; the machine restarts when restored. A snapshot with no machine name covers all machines at one moment. |
| `halt` runs a graceful shutdown, `-f` forces | The same. |
| Triggers of the default type run before and after each guest | The same: around each machine's own part (see [Triggers](#triggers)). Machines with no trigger for the command are handled together in one request. An environment-wide snapshot is one operation, so its triggers wrap it. Ruby blocks (`t.ruby`) and `type: :hook` are refused. |
| `type: :command` triggers run before or after a command, not tied to a guest | The same: once per command. Refused inside a machine's block, and with `run_remote` or `only_on`. |
| Global and machine triggers run in the order they are defined in the Vagrantfile (the documentation's example: global 1, global 2, machine 3, global 4 runs 1, 2, 3, 4) | Not the same: the outer triggers run first, then the machine's own (1, 2, 4, 3). |
| `up` starts machines in parallel when the provider supports it; `--no-parallel` turns that off | The same default (parallel), `--no-parallel` one after another. Output is prefixed with the machine name, a line at a time. |
| Boxes are downloaded from a catalogue by `user/name` | A box is an Incus image (`images:...`) or a file or address. The common catalogue names are refused with the image to use instead; nothing is substituted. The names `wei/...` are the program's own [catalog](catalog.md): built on your computer from a recipe, not downloaded. |
| `vagrant package` writes `package.box` | It makes a box on the daemon (see [package](#package)). |
| `sudo` is available to the SSH user | Yes: the SSH user has passwordless sudo and `privileged: false` provisioners can use it. Where the file system under Incus's storage is mounted `nosuid`, `sudo` fails in every machine, because a setuid program can't work there. |
| Port forwards on VMs can be UDP | TCP only on VMs. |
| `vagrant up` of a box with a plugin in `config.vagrant.plugins` installs it | Warns and goes on; `Vagrant.has_plugin?` is false. |

Not specified in the documentation, and so chosen here: what a failing machine's
trigger does to the other machines of the command (see [Triggers](#triggers)); the
exact wording of messages; the IDs; the layout of `status`, which follows
`Current machine states:` and the list but not the text after it; and the exit
status of `up` when one of several machines fails (1).

## What the CLI can't do, and why

| | Why |
|---|---|
| `package --output FILE`, `box add --insecure`, TLS options | The API stores boxes itself and gives no file. |
| `ssh-config` or `ssh` options for a machine with no SSH server | There is nothing to connect to; the API terminal is used. |
| Triggers *around each machine* of an environment-wide snapshot | The daemon has one operation for all machines. |
| `box outdated` for a box that is not of the catalog | There is no catalogue to ask. The boxes of the [catalog](catalog.md) (`wei/...`) are checked. |
| `public_network`, `rsync`/`nfs` features | See [vagrant-compat](vagrant-compat.md). `rsync` and `nfs` folders are ordinary shared folders, said once. |
