# Vagrant compatibility

The Vagrant-compatible CLI, `wei` ([its page](cli.md)), reads the
Vagrantfile (with the Ruby inside the program, or the computer's Ruby when that is
needed) and sends the resolved result to weid as JSON. The daemon never runs Ruby. This page is about what
that JSON can express, taken from the API description (`api/openapi.yaml`, version 1.0, installed as
`/usr/share/doc/wei/openapi.yaml`), and what the CLI does around it.

> **Status.** Pre-release. See [features](features.md).

The Vagrantfile is the way to describe an environment in wei: the front door, not a path for migrating away from Vagrant. A person who has
never used Vagrant starts with `wei init` and writes the same file, and what only wei has (isolation, volumes, certificates, plugins,
introspection) is said in it as settings of the provider block, marked *Beyond Vagrant* below.

## Supported

| Vagrant | In wei |
|---|---|
| `up`, `halt`, `reload`, `suspend`, `resume`, `destroy`, `provision` | `POST /environments/{env}/:up` and so on. `--provision`, `--no-provision`, `--provision-with`, `--force` and `--[no-]parallel` map to `provision`, `only`, `force`, `parallel`. `up` can be rerun and continues from what exists. |
| `status`, `global-status` | `GET /environments/{env}`, `GET /environments` |
| `port` | In the machine details |
| `ssh`, `ssh-config` | `.../ssh-config` returns host, port, user and host keys, and `.../ssh-key` the machine's private key (nothing else carries it); the CLI runs `ssh`, or the API terminal when the machine has no SSH server. Where Vagrant needs `up --provision` again after a provisioner installs `sshd`, here the machine finds it by itself ([cli.md](cli.md#ssh-and-the-api-terminal)) |
| `snapshot save/list/restore/delete` | With a machine: `.../machines/{m}/snapshots`. Without: `/environments/{env}/snapshots`, which covers all machines and saves them at the same moment. |
| `snapshot push/pop` | Built by the CLI from save, list, restore and delete |
| `box add/list/remove/prune`, `box update`, `box outdated` | `/boxes`: an Incus image such as `images:debian/13/cloud`, or a box from a URL or an upload. `update` fetches an image again; `outdated` says that nothing can be checked. |
| `package` | `.../:package` on a halted machine. The result is a box on the daemon, not a file. |
| `upload` and `file` provisioner | `/uploads`, then `:upload` or a `file` provisioner |
| `config.vm.box`, `box_version`, `hostname`, `primary`, `autostart` | Machine fields |
| CPU, memory, disk | `cpus`, `memory_mib`, `disk_gib` |
| `agent_auto_update` in the provider block | `agent_auto_update = false` stops the daemon from replacing this machine's old guest agent by itself (only `up` and "Update now" do); see [guest-agent.md](guest-agent.md). Beyond Vagrant. |
| `auto_sign_in` in the provider block | `auto_sign_in = false` turns off a Windows machine's console sign-in (on by default; only with `config.vm.guest = :windows`); see [windows.md](windows.md#console-sign-in). Beyond Vagrant. |
| `isolation`, `peer_network`, `peer_default`, `peer_rules`, `egress`, `egress_allow`, `egress_deny`, `egress_ask`, `egress_proxy_port` and `egress_bytes_per_second` in the provider block | `isolation = :peers` (a network of the environment's machines, with the host as the gateway) or `:alone` (no network card); `peer_network` (`:peers` only) is `:filtered` (the default: the host holds each machine to its own MAC and IP address on the network, so a peer can't pose as another) or `:open` (no filter; the machines can do to each other whatever they can send, **including redirecting each other's traffic**; refused when the daemon's `egress.allow_open_peers` is false), and `:routed` (filtered, and the machines reach each other only through the host's firewall: no broadcast or multicast between them, a `/32` address and a route through the host; opt-in; refused, naming the field, where this computer can't route); `egress` is the isolated machine's one way out, which the daemon decides on: `:transparent` (the default of `:peers`: every program, with no settings; refused with `:alone`), `:proxy` (the default of `:alone`: a proxy in the machine) or `:none`. `egress_bytes_per_second` (1024 to 1099511627776) holds the machine to a byte rate through the host in each direction (it can lower the daemon's `egress.limits.bytes_per_second`, never raise it). `egress_allow` and `egress_deny` say what it may reach (`egress_allow` takes `inspect: true` to have the host look inside HTTPS, and `client_cert: "name"` to name a client certificate a person imported; it never takes a credential, a header with a value, or a certificate or key: a Vagrantfile is kept in version control, so the loader refuses such a key, naming it). A `private_network` is refused with isolation. `peer_rules` (strings like `"web -> db:5432"`, or hashes with `from`, `to`, `ports`, `proto`, `action`) and `peer_default` (`:allow` or `:deny`) say which machine reaches which port of another on `:routed` peers ([egress.md](egress.md#a-vagrantfiles-rules)). See [egress.md](egress.md). Beyond Vagrant. |
| `volume` in the provider block | `i.volume "data", size: "2GiB", path: "/srv/data", access: :ro, mount: :on_demand`: the machine is a member of the environment's shared volume `data` ([volumes.md](volumes.md)). The machines that name a volume make one volume, so they must agree on `size` (512 MiB to 1 TiB; default 1 GiB) and `kind` (`:shared`, the default, `:config` or `:secret`). `path` is where it appears in the machine (default `/mnt/volumes/NAME`; no system directory), `access` is `:rw` (default) or `:ro` (config and secret volumes are read-only), `mount: :on_demand` leaves the mount until the machine asks for it, `owner:` and `mode:` (`"0440"`) are the owner and permissions of the files of a config or secret volume. A config volume names project files: `files: { "app.yml" => "config/app.yml" }` (the key is the name in the volume: any ordinary name, such as `設定 (本番).yml`, stored composed (NFC) and refused for what Windows would not keep, see [volumes.md](volumes.md#file-names); the path is inside the project, at most 1 MiB a file, 4 MiB and 128 files in all; a link out of the project, and a key that looks like a secret's such as `db_password`, `token` or `tls.key`, are refused naming the key). A secret volume takes no files from a Vagrantfile (`files:` is refused naming the setting): its values are set with `wei volume file set`. What a Vagrantfile may not carry, a key such as `value`, `password` or `token`, is refused naming it. A volume the Vagrantfile stops declaring stays, as a person's; a file it stops declaring is removed. Beyond Vagrant. |
| `usb` in the provider block | `i.usb vendor: "0483", product: "df11"` (optionally `serial:`): a USB device of the host that the machine is to have. **Refused, naming `/machines/N/usb`, unless the daemon's `usb.spec` is `honor`** (a Vagrantfile is shared; a device is the host's). See [usb.md](usb.md#a-vagrantfile). Beyond Vagrant. |
| `config.volume` at the top | `config.volume "cache", size: "4GiB", kind: :shared, path: "/srv/cache", access: :ro, mount: :on_demand, members: ["web", "worker-*"]`: a volume of the whole environment, declared once with its members in the line (a machine name or a pattern, each with the `path`, `access` and `mount` of the line). The options and the checks are those of `volume` in the provider block (`files:` for a config volume, `owner:`, `mode:`), and a volume that a machine also names must say the same size and kind. **A `config.volume` with no `members:` has no members** (nothing is defaulted to every machine; a person, or a machine's request, adds them). A member that is not a machine name or a pattern (letters, digits, `.`, `_`, `-`, `*`, `?`) is refused naming it, and the line is refused inside `config.vm.define` (use `volume` in the provider block there). A machine that names the volume too keeps its own `path`, `access` and `mount`. Beyond Vagrant. |
| `parameter` in the provider block | `i.parameter "database", "shop"`: an answer for a parameter that the machine's box declares (the services of the catalog: `wei/postgres`, `wei/mariadb`, `wei/valkey`, `wei/nats`, `wei/rustfs`, `wei/seaweedfs`, `wei/k3s`; [catalog.md](catalog.md#the-parameters)). The value is text (a number or `true` is written as text), or `from_env: "NAME"` (the same as `ENV["NAME"]` as the value; the CLI reads the variable when it runs, and an unset one is refused naming the line), or `from_file: "path", encoding: "base64"` (a regular file of the project, at most 4 KiB; UTF-8 text unless `encoding: "base64"` is given). The same name twice, a missing value, and a setting other than those three are refused naming the line, and a value is never repeated in a message. The daemon checks the name and the value against the entry (`wei box catalog show postgres` lists them) and refuses what does not match, naming the parameter; a machine whose box declares none takes none. `wei up -P MACHINE.NAME=VALUE` gives or overrides an answer, and `wei up` asks for the required ones that are missing on a terminal. `i.parameter "password", "..."` is a fixed password for development (8 to 128 of letters, digits and `. _ ~ -`): it goes into the machine's credentials volume, the CLI never prints it and the daemon's stored spec hides it when read. Another machine reads the credentials by being a member of the volume: `i.volume "db-credentials", kind: :secret` ([volumes.md](volumes.md#the-credentials-of-a-service)). **`i.service_option` of earlier builds is gone, with no alias**: it is refused as an unknown setting. Beyond Vagrant. |
| `config.wei.plugins` | `config.wei.plugins = ["certs", { name: "pgbackup", sha256: "...64 hex...", url: "https://example.com/pgbackup.weiplugin" }]`: the plugins that the project depends on. A name is a plugin the daemon ships; an entry with `name` and `sha256` proposes a third-party package by the digest of its file (`url`, optional, `https`, is text for a person and is never fetched). **A proposal, never a switch**: a Vagrantfile installs nothing, fetches nothing and turns nothing on; the plugin stays off until a person turns it on and accepts its permissions (or declines), and a person who turns it on with a file that is not the pinned one is refused (`digest_mismatch`). A third-party name alone, a field other than the three (a plugin's settings do not belong in a shared file), a name or a digest that is not valid and a name that no plugin has are refused naming the entry (`config.wei.plugins[N].field`); the line is refused inside `config.vm.define`. See [plugins.md](plugins.md#listing-plugins-in-a-vagrantfile). Beyond Vagrant. |
| `ssh_agent` in the provider block | A hash with `keys` (fingerprints), `hosts`, `confirm` (`:each`, the default, or `:never`) and `source` (`:any`, `:cli`, `:daemon`): what may be done with the agent that `config.ssh.forward_agent = true` gives the machine. Refused without `forward_agent`. See [ssh-agent.md](ssh-agent.md). Beyond Vagrant. |
| `tailnet_funnel` in the provider block | `tailnet_funnel = 8080` (public port 443 to the machine's port 8080), `{ port: 3000, public: 8443 }` (public port 443, 8443 or 10000) or a list of those: the machine asks for [Tailscale Funnel](tailscale.md#funnel) on those ports. **An ask, never a rule**: nothing is public until a person allows it by typing the public address (`wei tailnet funnel open`, or the web UI); the allowance ends when the machine is destroyed, made again or copied, or when the Vagrantfile stops asking. Another public port, a port out of range or the same public port twice is refused where the Vagrantfile is read, naming the setting. `config.tailnet.*` is still refused. Beyond Vagrant. |
| `certificates` in the provider block | `certificates = true` (the machine's own names), `"api"` or `["api", "admin"]` (more names under the environment's zone): the machine asks the certificate manager for certificates. **A proposal, never a grant**: a person adopts it or declines it (`wei certs grant MACHINE --adopt`). A name outside the zone is refused where the Vagrantfile is read, naming the setting; `false` asks for nothing. See [egress.md](egress.md#certificates-for-the-machines). Beyond Vagrant. |
| `gossip` in the provider block | `gossip = :mount` (or `{ transport: :mount }`, or `:https`, the default): how the machine reaches the environment's [Gossip](gossip.md) repository. `mount` gives a container a read-only folder with the refs and an inbox of its own, and needs no certificate. A virtual machine, or a name longer than 39 characters, is refused naming `/machines/N/gossip/transport`. The hash also takes `gather: :manual` (the default) or `:interval` with `interval: SECONDS`, `paths: [...]` (the working trees to snapshot, each a path or `{ path:, name:, notes:, private: }`) and `notes: [{ path:, name:, private: }]`: what the machine's agent gathers ([gossip.md](gossip.md#gathering-the-code-and-the-notes-of-a-working-tree)); a path under a synced folder, a relative path, and `gather: :provision` (not built) are refused naming the setting. See [gossip.md](gossip.md#the-shared-mount). Beyond Vagrant. |
| `mcp` and `introspection` in the provider block | `mcp = true` turns on the machine's MCP endpoint for the AI agent inside it (`wei-agent mcp`). `introspection` is a list of what that AI agent asks to use of the host's tools: `"observe"` (a group or tool, at the scope `self`), `"observe@environment"`, or `{ tool: "usage_get", scope: :machines, machines: ["db"] }`. They are requests: you adopt them with `wei introspect adopt` (or the daemon honors them, by its configuration). Refused when it names a tool that can never be granted. See [introspection.md](introspection.md). Beyond Vagrant. |
| `telemetry` in the provider block | `telemetry`: turns the machine's OpenTelemetry intake (logs, traces and metrics sent by applications to `127.0.0.1:4318`) on or off at each `up` that says so; see [telemetry.md](telemetry.md). Beyond Vagrant. |
| `telemetry_ebpf` in the provider block | `telemetry_ebpf`: traces the machine's HTTP and gRPC services with OpenTelemetry eBPF Instrumentation, without changing them; needs `telemetry = true` (refused otherwise, naming the setting). See [telemetry.md](telemetry.md#tracing-a-machines-services-with-ebpf). Beyond Vagrant. |
| `logs` in the provider block | `logs`: turns the machine's logs on or off at each `up` that says so; see [logs.md](logs.md). Beyond Vagrant. |
| `forwarded_port` | `guest`, `host`, `host_ip`, `protocol`, `auto_correct` |
| `private_network` | `ip`, `prefix_length`, `auto_config`, or DHCP |
| `synced_folder` | `host`, `guest`, `create`, `read_only`, `owner`, `group` |
| `shell` provisioner | `script`, `args`, `env`, `sensitive_env`, `privileged`, `reboot`, `run: once/always/never` |
| `ansible_local` provisioner | playbook, inventory, limit, tags, `extra_vars`, galaxy role file, `become`, `install`, raw arguments |
| `ansible` provisioner (on the host) | Run by the CLI with `ansible-playbook` and an inventory made from the SSH details; the CLI keeps the order of the provisioners |
| Triggers, `before:`/`after:` of provisioners, `config.vagrant.sensitive` | Run or resolved by the CLI; see [the CLI page](cli.md) |
| SSH settings | `user` (default `vagrant`), `forward_agent`, extra `authorized_keys`. `forward_agent = true` does not put your agent in the machine for everything: the daemon proxies it with the machine's policy, and each signature waits for you by default ([ssh-agent.md](ssh-agent.md)). `ssh -A` through `ssh-config` is unchanged. |
| Provider-specific settings | `incus_config`, a map of Incus instance options. The ones on the daemon's list of safe options are applied; any other waits until you allow it ([below](#incus-options-incus_config)) |

Plus, beyond Vagrant: a web UI with live state, logs, a terminal and
snapshots; containers by default and VMs with `type: vm`.

## Different

- **Containers are the default.** A machine is an Incus container unless it
  says `type: vm`.
- **Boxes are Incus images**, or Vagrant `lxc`-format boxes, converted when
  added. They are not VirtualBox or VMware boxes.
- **Forwarded ports** on containers are Incus `proxy` devices on
  `127.0.0.1` (or `forward_address`). On VMs they are a TCP forwarder inside
  the daemon, because Incus VM proxies only support NAT mode: **TCP only**,
  and they are down while the daemon is stopped.
- **Private networks** use one managed bridge per subnet, and the guest agent
  sets the fixed address inside the machine.
- **Synced folders** on containers use an Incus `disk` device with
  `raw.idmap` set to the owner's UID/GID from the spec. VMs use virtiofs. Files
  belong to the SSH user in the guest; another `owner` or `group` is refused.
  On WSL, `/mnt/c` is slow and does not report changes reliably.
- **The image's own account may be renumbered.** In VMs and privileged
  containers, user IDs aren't mapped, so the SSH user needs the project owner's
  ID to write to synced folders. If the image's default account (`debian`,
  `ubuntu`, ...) has that ID, the first `up` moves it to a free one and says so.
- **Suspend**: VMs without synced folders save memory to disk. Containers, and
  VMs with synced folders, are only paused, so their suspended state does not
  survive a host restart or a WSL stop.
- **Snapshots** hold a machine's files, not its memory, and not its synced
  folders. Restoring restarts the machine. `destroy` deletes them.
- **`run: once`** is tracked by provisioner name, so the CLI must give
  unnamed provisioners stable names (`shell-1`, ...).
- **Host-side steps** (triggers, `ansible` that runs on the host, local
  provisioners) are run by the CLI between daemon calls. The spec can list
  them in `host_steps`, so the web UI can warn that it skips them.
- **Destroy asks no questions.** Confirmation is the CLI's job (it asks, and refuses without a terminal unless `-f`).
- **A guest agent** (`wei-agent`) runs in every machine and does
  the in-guest work. A machine where it cannot start fails `up` with an error.
  VM images must include Incus's own `incus-agent`.
- **Environments are created by the CLI.** The web UI acts on the last spec
  the CLI sent.

## Incus options (`incus_config`)

A Vagrantfile is a project file, and a cloned project's file may ask for anything. So the daemon holds a list of Incus options that are safe to
apply as written, and asks you before it applies any other.

- **On the list**, applied as the Vagrantfile says (when the value is within the bounds): `environment.*` (variables of the machine's
  processes), `user.*` (notes that Incus stores and ignores; not `user.wei.*`, the daemon's own labels, and not `user.network-config`),
  cloud-init data (`user.user-data`, `user.vendor-data`, `cloud-init.user-data`, `cloud-init.vendor-data`), the soft limits
  (`limits.cpu.allowance`, `limits.cpu.priority`, `limits.disk.priority`, `limits.memory.enforce`, `limits.memory.oom_priority`,
  `limits.memory.swap`, `limits.memory.swap.priority`, `limits.processes`, and `limits.kernel.nofile`, `nproc`, `core`, `stack`,
  `sigpending`, `locks` and `fsize`), how the machine is stopped when the host shuts down (`boot.host_shutdown_action`,
  `boot.host_shutdown_timeout`, `boot.stop.priority`), Incus's own snapshots (`snapshots.schedule` no oftener than every five minutes,
  `snapshots.schedule.stopped`, `snapshots.expiry`, `snapshots.expiry.manual`, `snapshots.pattern`) and the guest's firmware and agent
  (`security.secureboot`, `security.csm`, `security.agent.metrics`). `wei incus-config allowlist` prints the list the daemon has, with each
  bound.
- **Not on the list**: everything else. The ones that matter most are `raw.*` (Incus's own configuration: it can undo the machine's
  confinement and isolation), `security.privileged`, `security.nesting` and the other `security.*` keys, `linux.*`, `nvidia.*`, the huge-page and
  NUMA limits, and the network seeds (`agent.nic_config`, `user.network-config`, `cloud-init.network-config`). A key the daemon does not know
  (a typing mistake) is not on it either.
- **What happens to a key that is not on the list.** `up` does not stop and does not wait: the machine is made **without** that key, and `up`
  prints a warning naming each key and why it is held. The key waits for you in the requests tray of the web UI (a card for the machine), and
  `wei incus-config` lists it. `wei incus-config allow` (or **Allow** in the web UI) applies it at the machine's next `reload`;
  `decline` leaves it out and stops asking until the Vagrantfile says another value.
- **Your answer is for that machine, that key and that value.** A Vagrantfile that changes the value asks again. An answer ends when the
  machine is destroyed. `wei incus-config revoke` takes an allowance back (the key leaves the machine at its next `reload`).
- **The daemon's own options are refused**, not asked: the spec is refused naming the key (`user.wei.*`, `volatile.*`, `image.*`, `raw.idmap`,
  `limits.cpu`, `limits.memory`, `boot.autostart`, `migration.stateful`). Use `cpus` and `memory_mib` for the sizes.
- **An isolated machine** ([egress.md](egress.md)) is stricter: `raw.*`, `security.privileged`, `security.syscalls.*`, `security.bpffs.*`,
  `initial.*`, `linux.kernel_modules` and `agent.nic_config` are refused, naming the key, and nobody can allow them, because they can give the
  machine a way around the isolation. That includes a machine that `egress.force_isolation` makes isolated.
- **An administrator can add to the list** with `incus_config.allow` in the daemon's configuration ([configuration.md](configuration.md#incus-options-in-a-vagrantfile)).
- Only a person answers. The commands and the web UI refuse to decide over a plain-`http` address of another computer, as for the other
  requests from machines. A box of the catalog that needs `security.nesting` asks for it by name ([catalog.md](catalog.md)) and is not
  held.

## Not supported

- VirtualBox, VMware and Hyper-V boxes, and settings specific to those
  providers (use `incus_config` for Incus options).
- `public_network` (bridged networking). It cannot work on WSL's default NAT
  network, and is not in version 1.
- Guests other than Linux and Windows on x86_64. Windows guests are accepted with limits: see [windows.md](windows.md). RPM-based Linux guests (Fedora, Rocky, Alma, CentOS Stream, openSUSE) were tested as containers, not as virtual machines.
- Incus options that the daemon manages itself (`user.wei.*`,
  `raw.idmap`, `limits.cpu`, `limits.memory`, `boot.autostart`,
  `migration.stateful`, `volatile.*`, `image.*`) in `incus_config`: the spec is refused, naming the key.
- Provisioners other than `shell`, `file`, `ansible_local` and `ansible` (for
  example Puppet, Chef, Docker): the CLI refuses them, naming the line.
- Vagrant plugins (`config.vagrant.plugins` only warns; `has_plugin?` is false),
  Ruby blocks in triggers, `type: :hook` triggers, `vagrant cloud`, `share`,
  `rdp`, `winrm`, `winrm-config`, `powershell`, `plugin expunge`, `plugin repair`, `plugin license` and the other plugin commands of Vagrant (`wei plugin` is the daemon's own, and its `install`, `update` and `uninstall` are for the daemon's third-party plugins, not Vagrant's: [plugins.md](plugins.md); `wei plugin update` with no name, or a name that no plugin of the daemon has, answers as Vagrant's command does here), `push`.
- UDP forwarded ports on VMs.

Anything unsupported in a spec returns `400` and names the field. The CLI turns
that field back into the Vagrantfile setting and its line. Nothing is silently
ignored.
