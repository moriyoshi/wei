# Settings

The daemon reads one file, `/etc/wei/config.yaml`. The package installs it with every key commented out at its
default, so you only write down what you change.

- Every key is optional. An unknown key is an error, and the daemon says which one.
- Restart the service after editing: `sudo systemctl restart weid`. Machines keep running.
- On a package upgrade, `apt` keeps your edited file and puts the new one next to it
  ([install.md](install.md#upgrade-remove-purge)).
- In the WSL image the file is the same; the image's own choices are in [install-wsl.md](install-wsl.md).



| Key | Default | Meaning |
|---|---|---|
| `incusos_api` | `false` | Serve the IncusOS-compatible API. This switches `incusd` into IncusOS mode, which disables some of its features. Leave it off on a normal host. See [api-compat.md](api-compat.md). |
| `bootstrap` | `false` | Create the pool, bridge and default profile on first start. Needs `storage.path`. Never touches an existing setup when off. |
| `storage.pool` | empty | Pool for new machines. Empty means the pool of Incus's default profile. |
| `storage.path` | empty | The new directory in which `bootstrap` creates the pool, as an absolute path (for example on a btrfs mount). Required when `bootstrap` is on, ignored otherwise. |
| `forward_address` | `127.0.0.1` | Where forwarded ports listen. |
| `agent.auto_update` | `true` | The daemon replaces a machine's old guest agent by itself. `false`: only `up`, `agent update` and "Update now" do. A machine's `agent_auto_update` in the Vagrantfile overrides it. See [guest-agent.md](guest-agent.md). |
| `agent.update_over_network` | `true` | Guest agents may fetch their own update from the daemon, over the bridges the daemon created (port 8470 on the bridge's gateway address; signed; read only). `false`: the daemon does not listen for it. See [guest-agent.md](guest-agent.md#updates-over-the-network-on-by-default). |
| `ui.listen` | `127.0.0.1:8460` | Web UI address. Loopback IPs only. Empty turns the UI off. |
| `ui.public_urls` | empty | Other addresses at which the web UI is reached: an SSH tunnel on another port, a reverse proxy, HTTPS in front, a tailnet name (Tailscale on the host, with `tailscale serve`). A list of `http` or `https` URLs, each a host and an optional port. See [Reaching the UI by another address](#reaching-the-ui-by-another-address). |
| `ui.terminals.detach_minutes` | `10` | How long a web terminal that nobody looks at is kept (1 to 1440; 0 means 10). See [web-terminal.md](web-terminal.md). |
| `ui.terminals.max` | `8` | How many web terminals may run in all (1 to 64; 0 means 8). |
| `ui.terminals.max_per_machine` | `4` | How many may run on one machine (1 to 32; 0 means 4). |
| `incus_config.allow` | empty | More Incus options than the built-in list, applied without asking when a Vagrantfile sets them: exact keys or `name.*`. See [Incus options in a Vagrantfile](#incus-options-in-a-vagrantfile). |
| `egress.force_isolation` | empty | The least isolation any machine gets: `peers` or `alone`. A machine that asks for less is raised to it (it says so), a spec that explicitly asks for less is refused, and a machine started without it is refused. Empty: each machine has what its own settings say. See [Isolation](#isolation) and [egress.md](egress.md). |
| `egress.isolate_socket` | `/run/wei-isolate/isolate.sock` | Where the daemon asks the program `wei-isolate` to isolate the networks of `peers` machines. An absolute path. |
| `egress.enabled` | `true` | `false` turns every way out off: no machine may have `egress: proxy` or `transparent` (isolation itself stays, and a machine that says nothing has no way out). The API refuses a spec that asks for one (`egress_off`). See [egress.md](egress.md). |
| `egress.allow_via` | `[proxy, transparent]` | The ways out machines may have: `proxy`, `transparent`, or both. A machine whose way out is not listed is refused, naming `/egress/via`; that includes the default of its isolation. |
| `egress.allow_open_peers` | `true` | `false` refuses `peer_network: open` (isolation `peers` with no filter between the machines), naming `/egress/peer_network`. The default level of `peers`, `filtered`, always stays allowed, and so does `routed`. See [egress.md](egress.md#what-the-machines-can-do-to-each-other). |
| `egress.transparent_port` | `3129` | The port the daemon listens on, on the gateway address of each isolated network, for the TCP connections that the host's firewall redirects there (1024 to 65535). The firewall is told the same port. |
| `egress.transparent_dns_port` | `5300` | The same for DNS (UDP and TCP). |
| `egress.ask` | `true` | `false`: nobody is asked; a destination that no rule allows is refused at once. |
| `egress.hold_seconds` | `120` | How long a connection waits for a person to answer (5 to 3600; 0 means 120). After that the program gets a 504. |
| `egress.once_seconds` | `300` | How long "allow once" lasts (10 to 86400; 0 means 300). |
| `egress.inspect_wait_seconds` | `30` | How long a connection that a rule inspects waits for the environment's certificate manager (the `certs` plugin) when it is `starting` or `stopped`, before it is refused (`inspection_down`) (0 to 300; **0 refuses at once**, and a file that says nothing means 30). A plugin that is `off` or in `error` is never waited for. A value out of range stops the daemon with `egress.inspect_wait_seconds` named. See [egress.md](egress.md#when-the-certificate-manager-is-not-running). |
| `egress.spec_rules` | `honor` | What to do with the `egress_allow` lines of a Vagrantfile: `honor` puts them in force within the cap, `propose` lists them until a person adopts them (`wei egress adopt`), `ignore` does not use them. Its `egress_deny` lines always hold. The same for `peer_rules` (allow rules between the machines): its deny rules and `peer_default :deny` always hold ([egress.md](egress.md#a-vagrantfiles-rules)). |
| `egress.cap.allow` | empty | When not empty, the only destinations (names, `*.names` (one label), `**.names` (any depth), addresses, CIDRs). A cap on `*.name` lets a rule for `*.name` or for a name one label under it, not `**.name`; a cap on `**.name` lets all of them that any rule may allow. A rule outside it is refused when it is made, and rules that were made before the cap are kept but have no effect. |
| `egress.cap.deny` | empty | Destinations that are refused whatever a rule says. |
| `egress.cap.ports` | empty | When not empty, the only ports that rules may allow. |
| `egress.cap.max_rules_per_env` | `200` | The most rules an environment may have (1 to 5000). |
| `egress.peers.max_rules` | `200` | The most rules between the machines of an environment (routed peers: [egress.md](egress.md#between-machines)) it may have (1 to 1000). |
| `egress.limits.bytes_per_second` | `0` | The most bytes a second any machine may carry through the host, in each direction and over all its connections (0: no limit, or 1024 to 1099511627776). A machine's own `bytes_per_second` can lower it. See [egress.md](egress.md#limits-and-the-audit). |
| `egress.dns.gate` | `strict` | `strict`: a name that no rule covers raises a question the first time a machine looks it up. `connect`: a lookup of a name that no rule denies is answered, and the question comes with the connection ([egress.md](egress.md#names-and-the-gate)). |
| `egress.dns.limits.unmatched_names_per_minute`, `.long_label_names_per_minute` | `120`, `20` | With `egress.dns.gate: connect`: the most **different** names a machine may look up in a minute that no rule covers, and of those the most that have a label of 40 characters or more (a stream of different, long names is how data leaves through DNS). Past it the lookup is refused (REFUSED, with the reason) and the log has one `limit` line a minute with the count. A name looked up before in the last minute is not counted again. `-1` turns a budget off; 1 to 100000. They do not apply under `strict`, where such a name is a question for a person, or to a name a rule allows. The defaults are proposals that were not measured against real traffic. See [egress.md](egress.md#names-and-the-gate). |
| `egress.limits.connections_per_machine`, `.pending_per_machine`, `.connections_total`, `.pending_total` | `64`, `8`, `512`, `64` | Caps on connections at once and on questions waiting, per machine and in all (1 to 100000). A connection over a cap gets a 429. |
| `ssh_agent.enabled` | `true` | `false` turns agent forwarding off for every machine: no socket is made, and the API refuses to turn it on (`ssh_agent_off`). See [ssh-agent.md](ssh-agent.md). |
| `ssh_agent.socket` | empty | An agent's Unix socket (an absolute path) that machines which turned forwarding on may use, for every session they have, web terminals and provisioners included. The daemon's own `SSH_AUTH_SOCK` is never used. Not with `command`. |
| `ssh_agent.command` | empty | A program (a list: the program and its arguments, the first an absolute path) that speaks the agent protocol on its standard input and output; the daemon starts it for each connection. For an agent that is not a socket, such as a relay to the Windows OpenSSH agent. Not with `socket`. |
| `ssh_agent.known_hosts` | `[/etc/ssh/ssh_known_hosts]` | The files in which the daemon looks up the host names of a machine's `hosts` policy that the command line did not resolve (the command line resolves them from your own `known_hosts` first). |
| `ssh_agent.confirm_seconds` | `60` | How long a signature waits for a person (5 to 3600; 0 means 60). After that the program gets a failed signature. |
| `ssh_agent.max_grant_minutes` | `60` | The longest "allow for N minutes" (1 to 1440; 0 means 60); a longer answer is cut to it. |
| `ssh_agent.refuse_leases` | `false` | `true` takes no agent from a command line (`wei ssh` offers its own): only the daemon's is used. |
| `introspection.enabled` | `true` | `false` turns the feature off for every machine: no endpoint is made, nothing can be granted (`introspection_off`). See [introspection.md](introspection.md). |
| `introspection.spec` | `propose` | What the daemon does with the tools a Vagrantfile asks for: `propose` (shown to you, who adopt or decline), `honor` (they count as grants, after the table of what can be granted, the caps below and the limit of the environment) or `ignore`. |
| `introspection.allow_tools` | empty | A list of tools or groups: the only ones that can be granted (empty: all that can ever be). A grant outside it is refused (`introspection_cap`); one made before stays in the list and gives nothing. |
| `introspection.max_scope` | `environment` | The widest scope of any grant: `self`, `machines` or `environment`. |
| `introspection.log_entries` | `2000` | How many calls `wei introspect log` keeps in memory (10 to 1000000). |
| `introspection.calls_per_minute` | `300` | How many requests a machine's AI agent may make in a minute, all its connections together (1 to 100000). |
| `introspection.concurrent` | `8` | How many calls of one machine run at once (1 to 256); one connection runs at most 4. |
| `introspection.call_seconds` | `300` | The longest a call may take (1 to 86400). |
| `tailscale.funnel` | `allow` | `forbid` keeps [Funnel](tailscale.md#funnel) from ever being opened: the rules that exist are closed at start, a request is refused (`409`, `funnel_forbidden`), and a Vagrantfile's ask shows as forbidden. `allow` is the default, and still means only a person opens one. |
| `tailscale.enabled` | not set | Settles the [Tailscale feature](tailscale.md) in the file: `true` is on at every start, `false` is off, and the API, the command and the web UI can't change either. Not set: a person turns it on and off (`wei tailnet on`, the Tailnet page), and it is off until then. See [tailscale-setup.md](tailscale-setup.md#settings-of-the-daemon). |
| `tailscale.manage_service` | `true` | The daemon starts and stops the host program's systemd service with the feature. `false` leaves the program to you. |
| `tailscale.authkey_file` | `/etc/wei/tailscale.authkey` | Where the auth key is, for the daemon to check that it is there and that others cannot read it. An absolute path. |
| `metrics.disabled` | `false` | Stops the sampler of what machines use: Incus's metrics are not read and no series are kept. |
| `metrics.interval_seconds` | `15` | The time between samples (5 to 300; 0 means 15). With many machines the sampler takes longer, so that Incus spends the same small share of a processor on it. |
| `logs.store` | `plugin` | What keeps the logs of machines. `plugin` has each environment's plugin `imbh` (the log store, shipped in the package `wei`) keep them once a person turns it on for the environment; until then the logs API answers 503 and says which plugin to turn on. `off` keeps no logs: the logs API answers 501 and nothing is read from any machine. `memory` is for trying it out: the records are lost when the daemon stops. Other values, among them the `auto` and `remote` of earlier builds, are refused. Logs are off for every machine until a person or the Vagrantfile turns them on (see [logs.md](logs.md)). |
| `logs.memory_scan_budget` | `0` | For `logs.store: memory` only, for tests: a search looks at that many records at a time and answers with what it found (even nothing) and a next page, as the plugin's store does when a search runs out of time. 0 means no limit. |
| `logs.retention_hours` | `168` | How long records are kept (1 to 8760; 0 means 168, seven days). For `logs.store: memory`; the plugin `imbh` has its own, in its settings (`retention-hours`). |
| `logs.max_mib` | `512` | The most the store holds in all, each machine having a share so that a noisy one can't push out the others (16 to 1048576; 0 means 512). For `logs.store: memory`; the plugin `imbh` has its own, in its settings (`max-mib`). |

## Isolation

`egress.force_isolation` is for a host where no machine may reach beyond the environment, whoever wrote its Vagrantfile.
With `peers`, a machine whose spec says nothing about isolation is made a `peers` machine at its next `up` (the machine
list says it is outdated until then), and `alone` is allowed above it. A `private_network` is not compatible with isolation,
so a machine that has one is refused at its `up` with a message that names this setting. A machine that is not isolated as far as the setting says is
not started by anything but an `up` that applies it. Nothing is changed in Incus for machines that are not started.

```yaml
egress:
  force_isolation: peers
```

## Incus options in a Vagrantfile

A machine's `incus_config` is applied only for the options on a built-in list of safe ones; the others are held until a person allows
them ([vagrant-compat.md](vagrant-compat.md#incus-options-incus_config)). `incus_config.allow` adds to the list for every machine of the
host: each entry is an exact key, or a prefix that ends in `.*`. A key the daemon manages itself (`user.wei.*`, `volatile.*`, `image.*`,
`raw.idmap`, `limits.cpu`, `limits.memory`, `boot.autostart`, `migration.stateful`) cannot be added, and the daemon does not start with
an entry that is one. An isolated machine still refuses `raw.*` and the other keys that can undo isolation, whatever this says.

```yaml
incus_config:
  allow:
    - linux.sysctl.net.ipv4.ip_forward   # an exact key
    - nvidia.*                           # every key under a prefix
```

## Egress

An isolated machine may have a transparent way out (`peers`) or a proxy (`alone`) as its one way out ([egress.md](egress.md)). The settings under `egress` (above) only
make it smaller. Whatever they say, the host's own addresses, loopback, private, link-local and other reserved ranges, and the
daemon's and Incus's endpoints are never reachable, and no setting makes that set smaller. The decisions that people made
(rules, and the denials that count towards a mute) are kept in the daemon's state directory, in `egress.json`, with the audit
in `egress-audit.jsonl`.

```yaml
egress:
  ask: true
  spec_rules: propose        # a Vagrantfile's allow rules wait for a person
  cap:
    allow: ["**.debian.org", "pypi.org", "files.pythonhosted.org"]
    ports: [80, 443]
```

## The change log

The daemon keeps one permanent log of what changed and who changed it: operations (when they start and end), volumes, and changes of network rules. **Activity** in the web UI and `wei changes` list it. It is the file `changes.jsonl` in the state directory (mode `0600`, lines of JSON), and it survives restarts. It is cut by size: when the file passes the limit it becomes `changes.jsonl.1`, that one `.2`, and so on, and the oldest is dropped, so the log never takes more than `file_mib` times `files`. A forgotten environment's lines stay in it until they rotate out. It holds names and short texts, never a secret's value; the text that a machine's guest wrote is cleaned and shortened.

```yaml
changes:
  file_mib: 16   # rotate at this size (1 to 1024; 0 means 16)
  files: 4       # how many files are kept, the active one included (1 to 64; 0 means 4)
```

| Key | Default | |
|---|---|---|
| `changes.file_mib` | `16` | The size in MiB at which the file is rotated. |
| `changes.files` | `4` | How many files are kept (the active one and the older ones). |

The default keeps 64 MiB, which is several hundred thousand lines. The traffic of isolated machines is not in this log: it has its own, `egress-audit.jsonl` ([egress.md](egress.md#limits-and-the-audit)).

## Volumes

Volumes ([volumes.md](volumes.md)) have two settings:

```yaml
volumes:
  ask_nonmembers: false     # true: a program in a machine that asks for a volume it is not a member of makes a request that a person answers
  max_total_bytes: 0        # the most that all the shared volumes of all environments may add up to; 0 is no limit
```

`ask_nonmembers` is off by default: a machine that is not a member is refused and that is final. `max_total_bytes` is 0, or between 1 MiB and 1 PiB (a figure outside that stops the daemon, naming the field); it
refuses a bigger volume, naming the size (each snapshot of a shared volume counts at its volume's size: [volumes.md](volumes.md#limiting-the-size)), and does not touch a volume that exists. What the daemon keeps of them is in its state directory: `volumes.json` (the volumes, their members, the files of
config volumes, and what each machine's agent holds, so that a file is taken away again when its member goes), and `volumes-secrets.json` (the values of secret volumes: mode `0600`, in a directory
that only the daemon can enter, and in no other file, log or answer). Keep a copy of both with the rest of the state directory, and treat the second as you treat a password file; a restored copy of an old state
directory brings back old values, which the daemon sends to the machines at the next pass. A secret is written into a machine only when the machine can keep it in memory.

## Plugins

A plugin ([plugins.md](plugins.md)) whose container or program ended is started again, and the daemon gives up on one that keeps failing. These four
numbers say how. They are the daemon's, for every plugin alike (there is no setting per plugin), and each is a whole number of seconds or a count,
where 0 (or no line) is the default.

```yaml
plugins:
  restart:
    initial_seconds: 1       # the wait before the first new start; each failure in a row doubles it (1 to 300)
    max_seconds: 30          # the longest wait (1 to 3600, and not less than initial_seconds)
    max_fast_failures: 5     # how many fast failures in a row put the plugin in the state error (1 to 1000)
    fast_seconds: 30         # a start that ended within this long is a fast failure (1 to 86400)
```

The wait before the *n*th new start is `initial_seconds` times 2 to the *n*-1, and never more than `max_seconds`. A plugin that ran longer than `fast_seconds`
before it ended starts again from the first wait. When `max_fast_failures` starts in a row end fast, the plugin is in the state `error` and is started
again only by a person who turns it on again. The breaker can't be turned off (0 is the default, 5, not "never"); to keep trying nearly for ever, set a high
count, up to 1000, and a short `max_seconds`. A figure out of range, or a `max_seconds` below `initial_seconds`, stops the daemon, naming the field. The 20
seconds that a plugin runs on after the last machine of its environment stopped is not a setting.

### Third-party plugins

`plugins.third_party` is what you, as the administrator of this daemon, allow of the **third-party** plugins that people install from a package
([plugins.md](plugins.md#third-party-plugins), [plugin-authors.md](plugin-authors.md)). It bounds what a package may ask for and what a person may turn on; it
never makes more possible than the daemon's own table of what a third party may ask for, and it does not touch the plugins that ship with the daemon.
A whole number that is 0, or a key that is absent, is the default.

```yaml
plugins:
  third_party:
    mode: any                  # any (the default), allowlist or off
    sources: [file, url]       # the ways to install (the default is both; url does nothing without url_allow)
    url_allow: []              # addresses the daemon may fetch a package from: https://host/path/** (empty: it fetches nothing)
    require_signature: false   # true: only a package signed by a key on the trust list
    allow: []                  # with mode allowlist: "sha256:HEX" digests, or "key:SHA256:..." fingerprints of trusted keys
    max_per_environment: 4     # third-party plugins on in one environment (1 to 64)
    max_memory_mib: 1024       # the most memory a package may ask for (16 to 4096)
    max_cpus: 2                # the most CPUs (1 to 8)
    max_volume_mib: 1024       # the largest quota of one volume (up to 1048576)
    max_package_mib: 1024      # the largest package file (up to 65536)
    max_image_mib: 2048        # the most a package's image may unpack to (up to 1048576)
    max_image_entries: 200000  # the most entries in the image (up to 5000000)
    require_disk_quota: false  # true: refuse a plugin on a storage pool that can't enforce a disk limit
    max_watches: 4096          # inotify watches a plugin may have on a pool that can't enforce a limit (-1: none, up to 1048576)
    disk_walk_seconds: 30      # how long one count of a plugin's disk use may take (1 to 3600)
    forbid: []                 # callbacks a third party may not ask for: machines.list
```

- `mode: any` lets a person install a package and turn it on after reading the review; the digest and the acceptance are the gate. `mode: off` refuses every install and every turn-on
  (`third_party_disabled`, `403`), stops a third-party plugin that is running (with the reason), and leaves the installed packages listed so that you can uninstall them. Nothing
  else changes, and plugins that ship with the daemon go on. `mode: allowlist` admits a package only if **its digest is listed in `allow`** (`sha256:` and 64 hex digits) **or it is signed by a key on the trust list**;
  when `allow` also has `key:SHA256:...` entries, only those keys count (a narrower list than the whole trust list). Another package is refused `source_refused` naming `/`.
- `sources` is the list of ways to install: `file` (a person gives the daemon a file, with `wei plugin install` or the web UI) and `url` (the daemon fetches an address). Both by default; another value stops the daemon, naming the key. The daemon
  **checks for no updates**: it fetches an address only when a person asks, with the digest they gave.
- `url_allow` lists what the daemon may fetch: each entry is `https://HOST[:PORT]/PATH`, where the host is a name, `*.name` (one label) or `**.name` (any depth) and the path may end in `/**` (`*` stands for characters inside one segment); no `http`, no user name, no query, no fragment. An address with a `..`, an encoded slash or an encoded dot in its path matches nothing. **Empty means nothing: `url` is inert.**
  Every address a name resolves to is checked when the daemon connects (a loopback, private, link-local or the computer's own address is refused, `address_refused`, whatever this list says), a redirect must stay in the list, and nothing
  is kept that does not hash to the digest the person gave. A literal address in the list (`https://10.1.2.3/**`) is accepted by the syntax and refused when it is used. It is the same check that guards the machines' egress, not a second one.
- `require_signature: true` admits only packages signed by a key **on the trust list** (a person's `wei plugin trust add`): unsigned is `signature_required`, a key that is not listed is `signature_unknown`. It can not be combined with `sha256:` entries in `allow`
  (the daemon refuses to start, naming the key: a digest is not a signature). A plugin that runs when the policy narrows (this, or `mode: allowlist`) is **stopped** with the reason, and starts again when the policy admits it.
- The `max_*` keys are checked when a package is read and again when it is turned on: a package that asks for more is refused, naming the field (`permission_refused`). `max_per_environment` stops a person from turning
  on a fifth plugin in an environment. `max_image_mib` and `max_image_entries` stop a package whose image is a bomb before Incus unpacks one byte.
- `require_disk_quota: true` is for a computer whose storage pool can enforce a disk limit (`btrfs`, `zfs`, `lvm`, `ceph`) and a team that wants the limit to be a wall. A pool of type `dir` accepts a size and enforces none: with the
  default `false` a plugin may run on it, and the review says in a fixed sentence that the limit is soft and counts that as an **elevated** permission (the person types the plugin's name to accept it); with `true` the daemon refuses
  (`pool_without_quotas`, `409`, naming `/volumes`). `wei plugin` and `GET /config/plugins` say which kind of pool this computer has.
- `max_watches` and `disk_walk_seconds` are for a pool that can't enforce a disk limit, where the daemon counts what a plugin holds ([The soft disk limit](plugins.md#the-soft-disk-limit)). A count reads only the
  directories that changed, which the daemon learns by inotify watches on the plugin's directories; the watches belong to the daemon's user, so `max_watches` is how many one plugin may use (past it the plugin is counted by reading everything, and its status says so).
  `-1` asks for none. `disk_walk_seconds` is how long one count may take before it stops and says it is incomplete.
- `forbid: [machines.list]` takes a callback away from every third party: a package that lists it is refused, naming `/callbacks`. The only
  callback a third party may ask for at all is `machines.list`, so it is the only name allowed here; any other stops the daemon, naming the key.

Restart the daemon after changing them, as for every setting. A value out of range, or a key that does not exist, stops the daemon, naming it.

## USB

Giving the host's USB devices to machines ([usb.md](usb.md)) is on and needs no setting. The ones below make it smaller or turn it off.

```yaml
usb:
  enabled: true          # false: every USB route answers usb_off
  spec: refuse           # refuse (default): a Vagrantfile that names a USB device is refused; honor: `wei up` attaches them
  allow_isolated: false  # true: a machine with isolation may have USB devices too
  allow: []              # when not empty, only these devices: "vendor:product", "*" for either side
  deny: ["1234:*"]       # never these
```

The ids are four lower-case hexadecimal digits as `lsusb` shows them. Hubs and keyboards are refused whatever these say.

## SSH agent

A machine that turned agent forwarding on ([ssh-agent.md](ssh-agent.md)) can use the agent of the command line that opens the session. To give it the
keys in sessions that have no command line (web terminals, MCP terminals, provisioners), name an agent of the host:

```yaml
ssh_agent:
  socket: /run/user/1000/ssh-agent.socket
  confirm_seconds: 30
```

In the WSL distribution the file already holds `command: [/usr/lib/wei/windows-ssh-agent]`, the OpenSSH agent of Windows ([install-wsl.md](install-wsl.md#your-windows-ssh-keys)).

The daemon never takes the agent from its own environment, so a service started with a stray `SSH_AUTH_SOCK` uses nothing by accident. A
machine's policy (which keys, which hosts, whether each signature is confirmed) decides what is signed, whatever agent is behind. The policies that
people set are kept in the state directory, in `ssh-agent.json` (mode `0600`); the questions that wait and the grants "for some minutes" end with the daemon.

## Example

```yaml
# /etc/wei/config.yaml
storage:
  pool: fast            # new machines go to this Incus pool
ui:
  terminals:
    detach_minutes: 30  # keep a web terminal for half an hour after the last page left
metrics:
  interval_seconds: 30  # sample less often
```

## Reaching the UI by another address

For a tailnet address with `tailscale serve`, see [Through your tailnet](#through-your-tailnet).

The daemon accepts a request only if its `Host` is a loopback name (`127.0.0.1`, `localhost`, `[::1]`) with the port of
`ui.listen`. This is what stops a web page on another site from using the UI through your browser (DNS rebinding), so it
is not turned off, but widened: `ui.public_urls` lists the other addresses that are yours.

```yaml
ui:
  public_urls:
    - http://localhost:9000                    # ssh -L 9000:127.0.0.1:8460 HOST, on the computer with the browser
    - https://proxy.example:8443               # a reverse proxy with TLS in front
    - https://devbox.example.ts.net            # Tailscale on the host, with `tailscale serve`
```

Each entry must be an absolute URL with the scheme `http` or `https`, a host (a name, or an IP address; an IPv6 address
in brackets) and perhaps a port. A path (other than `/`), a query, a fragment, user information and `*` are refused,
and so is an entry that repeats another after the host is written in lowercase and the port of the scheme (80, 443)
is dropped. A name with non-ASCII letters is written in punycode. The daemon says which entry (`ui.public_urls[1]`) and why.
Two entries with the same host and port and different schemes are refused too, because a request can't tell them apart.
`ui.public_urls` needs `ui.listen` to be set. Changes take effect when the daemon starts, like every other setting.

The rules, for an entry:

| Request | Accepted when |
|---|---|
| `Host` | it is a loopback name with the listener's port (as without `public_urls`), or it is the host of an entry. The port may be left out when it is the scheme's default (`devbox.example.ts.net` and `devbox.example.ts.net:443` are both the entry `https://devbox.example.ts.net`). A different port is another address. |
| `Origin`, if there is one | it is exactly the origin of the entry that the `Host` named, scheme included (`https://devbox.example.ts.net`; an `http://` page on that host is refused), or `http://` plus the `Host` for the loopback listener. |
| the terminal and the screen | the same, and the `Origin` must be there. |
| `/mcp` | the same `Host` and `Origin` rules, and the bearer token as always: see [mcp.md](mcp.md#from-another-computer). |

A login link works only at the address it was made for, and the session it starts is accepted only at that address: a link
for `https://devbox.example.ts.net` is refused (and spent) at `localhost:9000` or at `127.0.0.1`, and the other way
round. Terminal tickets are bound the same way. Cookies are not used.

The daemon never reads `X-Forwarded-Host`, `X-Forwarded-Proto` or `Forwarded`: what counts is the `Host` the client sent.
A reverse proxy must pass it on (nginx: `proxy_set_header Host $host;`; Caddy and `tailscale serve` do), and must forward
WebSocket upgrades. The proxy may terminate TLS: the daemon itself speaks plain HTTP to it on the loopback listener.
Anything that can reach the loopback port can be a proxy, so the proxy, not the daemon, decides who may reach the page;
the login link and its token still stand between a visitor and the API.

`wei ui` (or `weid ui`) prints the link at the first entry, and a second link for the loopback
address on the standard error. `--url URL` makes the link for the entry you name (it must be in the list, or loopback).

### Behind a tunnel or an identity-aware proxy

A VS Code port forward or a Microsoft dev tunnel (`https://NAME-8460.REGION.devtunnels.ms`, private or public), and an
identity-aware proxy (Google Cloud IAP, Cloudflare Access, oauth2-proxy, Pomerium, Azure App Proxy) all work the same way:
list the proxy's `https` address and open the link for it.

```sh
weid ui --public-url https://NAME-8460.REGION.devtunnels.ms      # on HOST; or put it in ui.public_urls
```

What the web page does so that it works:

- **The proxy's cookie.** A private tunnel and most identity-aware proxies recognise the browser by a cookie of their own,
  and answer a call without it themselves (`401`, or a `302` to the identity provider). On any address that is not a loopback
  name the page sends same-origin cookies with its calls (a terminal or a screen is a WebSocket, which carries them
  anyway). On loopback it still sends none. The daemon sets no cookie and ignores every cookie it is sent; they are never logged.
- **The token is not in `Authorization`.** Google IAP and others read `Authorization: Bearer ...` as *their* credential and
  refuse or strip one they don't know. Away from loopback the page sends the session token in `X-Wei-Token`;
  the daemon accepts either (that header wins when both are there, because a proxy may add an `Authorization` of its own).
  A program that calls the API from behind such a proxy can use the header too. `/mcp` accepts the same header for an MCP
  token: put it in the client's header settings if the proxy owns `Authorization`.
- **A tunnel that rewrites `Host`.** A dev tunnel sends the daemon `Host: localhost:8460` (Microsoft documents this default)
  and keeps the browser's `Origin`. That works when the tunnel's address is listed: the page sends its own address in
  `X-Wei-Origin` with every call (a same-origin `GET` has no `Origin`), and for a request that reaches the daemon
  under a loopback `Host` that address, or the browser's `Origin`, decides which listed address the request is for, so the login
  link, session and terminal tickets must be the ones made for it. Only a listed address whose host is not a loopback name
  counts (`http://localhost:9000` does not), and nothing but your own list is believed.
- **A proxy's answers are told from the daemon's.** A `401` or `403` that is not the daemon's JSON error, or a redirect to
  a sign-in page (the page asks for redirects not to be followed), is shown on the sign-in page as the proxy's: "refused the
  request (it asked for: tunnel)" or "wants you to sign in again". Reload the page to sign in to the proxy again; the
  daemon's session is kept.
- **Identity headers are ignored.** `X-Goog-Authenticated-User-Email`, `X-Goog-Iap-Jwt-Assertion`,
  `Cf-Access-Authenticated-User-Email`, `X-Forwarded-User` and the like never log anyone in: the login link stays the only
  way in, so the proxy's sign-in and the daemon's link are two locks. Using the proxy's identity as the login (verifying its
  signed token) is not supported.
- `X-Forwarded-*` are never believed; they are shown in the log and on the refusal page.

The limits: the proxy has to pass the browser's `Origin` on (a proxy that replaces it makes the login fail with the reason on
the sign-in page, and the log shows what arrived), forward WebSocket upgrades, and
let the page's own requests through (an anti-phishing page of a tunnel is shown once for a page load, not for the
page's calls). An AI client reaching `/mcp` through an identity-aware proxy needs the proxy's credentials too (Cloudflare
Access service tokens, IAP programmatic access with a service-account token in `Proxy-Authorization`, or a tunnel
with anonymous access), and its MCP token in `X-Wei-Token` or `Authorization`; or use a tunnel instead.

If the page does not open or the sign-in fails, the page itself says which rule refused it and what address it is at (the
address is not allowed: add it with `--public-url`; the page's origin is not the address the request reached; the link was
made for another address; used, expired a number of seconds ago, or never made by this daemon run; or the proxy refused).
The daemon logs each refusal once a minute per kind (`web UI request refused` and `login refused`, with the rule, the
`Host`, `Origin` and `X-Forwarded-*` it saw and the addresses it accepts):

```sh
journalctl -u weid | grep -E "web UI request refused|login refused"
```

### Public URLs for a while

To accept an address without editing the file, add it when you need it:

```sh
ssh -L 9000:127.0.0.1:8460 HOST             # on the laptop
weid ui --public-url http://localhost:9000    # on HOST
```

The URL is accepted for `--ttl` (default 1 hour, at most 24 hours; `--ttl 4h`), the link it prints works at that address,
and running the command again for the same URL sets a new expiry and makes a new link, without ending the sessions that
are open. When it expires, or is removed with `weid ui --remove-public-url URL`, the address is refused and
the sessions that were started at it end, and the screens and terminal connections they opened close. (A terminal that
the UI keeps stays and can be opened again from another session.) `weid ui --list-public-urls` shows the
entries with their expiry. They are checked like those of the file, at most 16 are kept, and they are in memory only: a
restart forgets them. A program can do the same on the Unix socket with `POST`, `GET` and `DELETE` on
`/wei/1.0/public-urls`; the call sets the expiry and returns it, so it can be repeated to renew an address.

### Through your tailnet

With [Tailscale](https://tailscale.com/) that you run yourself, the web UI can be opened from any other device of your tailnet
at an address such as `https://devbox.example.ts.net`. This uses Tailscale's own `tailscale serve` in front of the daemon and
the setting `ui.public_urls`; the daemon needs nothing else.

The web UI listens on loopback only, and accepts other addresses only when you list them (this section). `tailscale serve`
is a reverse proxy that ends TLS, so it is one of those cases.

#### On a Linux host

1. Install Tailscale on the host and join your tailnet (see Tailscale's own instructions for your system), then check the
   device's name in `tailscale status`.
2. Serve the web UI's port. The port is the one of `ui.listen`, `8460` by default:

   ```sh
   tailscale serve --bg 8460
   ```

   (Use `sudo` if Tailscale says you may not.)

   Tailscale needs HTTPS certificates to be enabled for your tailnet; if they are not, the command tells you how, and waits.
   It prints the address, `https://DEVICE.TAILNET.ts.net`. `tailscale serve status` shows what is served, and
   `tailscale serve reset` removes it. The command's flags are Tailscale's: `tailscale serve --help` is the authority.
3. Tell the daemon about that address, in `/etc/wei/config.yaml`:

   ```yaml
   ui:
     public_urls:
       - https://DEVICE.TAILNET.ts.net
   ```

   and restart it: `sudo systemctl restart weid` (machines keep running). Or, to try it first, add the address for a
   while without editing the file:

   ```sh
   weid ui --public-url https://DEVICE.TAILNET.ts.net
   ```

   It is accepted for one hour (`--ttl` changes that, up to 24 hours) and is forgotten when the daemon restarts.
4. The command prints a login link at that address. Open it on the other device within a minute: it works once. The session it
   starts lasts 12 hours, and is bound to that address.

To get a new link later, run `weid ui` (with `--url https://DEVICE.TAILNET.ts.net` when you want the link for the
tailnet address; without it the link is made for the first entry of `ui.public_urls`).

#### On Windows with WSL

If Tailscale runs on **Windows**, which is what Tailscale recommends for WSL 2 (running it on Windows and inside the
distribution at once makes traffic from the distribution fail), serve the distribution's port from Windows:

```powershell
tailscale serve --bg http://127.0.0.1:8460
```

Then list the address in `ui.public_urls` inside the distribution, as above, and restart the daemon there. What lets Windows
reach `127.0.0.1:8460` in the distribution depends on WSL's networking mode (`%UserProfile%\.wslconfig`, section `[wsl2]`):

| Mode | What it takes |
|---|---|
| **NAT** (the default) | Nothing: `localhostForwarding` is on by default, and makes a port that a program in the distribution listens on at `localhost` reachable from Windows as `localhost:port`. Do not set it to `false`. |
| **Mirrored** (`networkingMode=mirrored`, Windows 11 22H2 or newer) | Nothing more: Windows and the distribution connect to each other with `127.0.0.1`. `hostAddressLoopback` is for reaching one by an address assigned to the other, and is not needed here. The Hyper-V firewall rule that Microsoft describes is for connections coming into the distribution from the network, not for Windows' own `localhost`. |

A change of `.wslconfig` takes effect only after WSL has stopped completely. `wsl --shutdown` does that, and **stops every
distribution**, so do it when that is acceptable. The distribution must be running (and not idle-stopped) for the tailnet address
to work: see [install-wsl.md](install-wsl.md).

If you install Tailscale **inside** the distribution instead, follow the Linux steps above in it, with systemd on. Do not run it
there and on Windows together.

#### What the daemon sees

From Tailscale's source (`ipn/ipnlocal/serve.go`), for a proxy to a local port or address, `tailscale serve` passes the client's
`Host` and `Origin` on unchanged, adds `X-Forwarded-Host`, `X-Forwarded-Proto` and `X-Forwarded-For`, and adds identity headers
(`Tailscale-User-Login`, `Tailscale-User-Name` and others) for requests from users. So the daemon normally sees the tailnet
name as `Host`, which is why that name must be in `ui.public_urls`. If a Tailscale version sent `Host: localhost:8460` instead,
the daemon still accepts the request when the page's own address (which the page sends along) is listed, as it does behind a dev
tunnel ([the section above](#behind-a-tunnel-or-an-identity-aware-proxy)). You need not tell the two cases
apart.

The daemon ignores every identity header, `X-Forwarded-*` too. Tailscale says who the person is to Tailscale; to the daemon,
**only the login link** is the way in. Anyone on your tailnet who can reach the address still needs a link, and links can only
be made by someone who can use the daemon's socket (the `incus-admin` group on the host).

#### Do not use Funnel

`tailscale funnel` makes a service **public on the internet**, with no tailnet in front of it. Do not use it for the web UI: the
sign-in link is the only lock, and the web UI is root-equivalent on the host. The daemon would accept a Funnel address if you
listed it in `ui.public_urls` (it cannot tell), and that is your choice and your risk. Tailscale also uses one port for either
Serve or Funnel, whichever command ran last. `wei`'s own Funnel ([for a machine's service](tailscale.md#funnel)) never covers the
web UI: it is only ever a port of a machine, opened by a person who types its address.

#### AI clients over the tailnet

An AI client on another device can use the daemon's MCP address, `https://DEVICE.TAILNET.ts.net/mcp`, because `/mcp` follows the
same listed addresses as the web UI. It needs an MCP token, which you make on the host
(`wei mcp token create --environment NAME`); the URL that the command prints is the loopback one, so write the
tailnet address in the client's settings. `/mcp` answers only while a token exists. See [mcp.md](mcp.md#from-another-computer).

#### If it does not work

The sign-in page says which rule refused the request and at which address the page is, and `journalctl -u weid`
has one line per refusal (once a minute for each kind):

```sh
journalctl -u weid | grep -E "web UI request refused|login refused"
```

| Reason | Usual cause here |
|---|---|
| `host_not_allowed` (403) | The tailnet name is not in `ui.public_urls`, or has a different port, or the daemon was not restarted after the edit. |
| `origin_not_allowed` (403) | The page's origin is not the entry that its `Host` named: an `http://` entry for an `https://` address, or the entry is written differently. |
| `token_origin_mismatch` | The link or session was made for another address (for example the loopback one). Run `ui --url https://DEVICE.TAILNET.ts.net`. |
| `login_expired`, `login_used`, `login_unknown` | A link works once and for one minute; `unknown` also means the daemon was restarted since. Make a new one. |

If the page does not load at all, check `tailscale serve status` on the machine that serves, and that the daemon listens
(`ui.listen`, `systemctl status weid`).

## Where to read more

| Setting | Page |
|---|---|
| `incusos_api` | [api-compat.md](api-compat.md) |
| `ui.terminals.*` | [web-terminal.md](web-terminal.md) |
| `ui.public_urls` | [web-ui.md](web-ui.md#from-another-computer), [mcp.md](mcp.md#from-another-computer) |
| `metrics.*` | [usage.md](usage.md) |
| `tailscale.*` | [tailscale-setup.md](tailscale-setup.md#settings-of-the-daemon) |
| `logs.*` | [logs.md](logs.md#the-log-store) (traces and metrics use the same store and limits: [telemetry.md](telemetry.md#how-long-it-is-kept)) |
| `bootstrap`, `storage.path` | [install.md](install.md) and, on WSL, [install-wsl.md](install-wsl.md#storage) |
