# Vagrant compatibility

The Vagrant-compatible CLI, `wei` ([its page](cli.md)), reads the
Vagrantfile (with the Ruby inside the program, or the computer's Ruby when that is
needed) and sends the resolved result to weid as JSON. The daemon never runs Ruby. This page is about what
that JSON can express, taken from the API description (`api/openapi.yaml`, version 1.0, installed as
`/usr/share/doc/wei/openapi.yaml`), and what the CLI does around it.

> **Status.** Pre-release. See [features](features.md).

## Supported

| Vagrant | In wei |
|---|---|
| `up`, `halt`, `reload`, `suspend`, `resume`, `destroy`, `provision` | `POST /environments/{env}/:up` and so on. `--provision`, `--no-provision`, `--provision-with`, `--force` and `--[no-]parallel` map to `provision`, `only`, `force`, `parallel`. `up` can be rerun and continues from what exists. |
| `status`, `global-status` | `GET /environments/{env}`, `GET /environments` |
| `port` | In the machine details |
| `ssh`, `ssh-config` | `.../ssh-config` returns host, port, user and key; the CLI runs `ssh`, or the API terminal when the machine has no SSH server |
| `snapshot save/list/restore/delete` | With a machine: `.../machines/{m}/snapshots`. Without: `/environments/{env}/snapshots`, which covers all machines and saves them at the same moment. |
| `snapshot push/pop` | Built by the CLI from save, list, restore and delete |
| `box add/list/remove/prune`, `box update`, `box outdated` | `/boxes`: an Incus image such as `images:debian/13/cloud`, or a box from a URL or an upload. `update` fetches an image again; `outdated` says that nothing can be checked. |
| `package` | `.../:package` on a halted machine. The result is a box on the daemon, not a file. |
| `upload` and `file` provisioner | `/uploads`, then `:upload` or a `file` provisioner |
| `config.vm.box`, `box_version`, `hostname`, `primary`, `autostart` | Machine fields |
| CPU, memory, disk | `cpus`, `memory_mib`, `disk_gib` |
| `agent_auto_update` in the provider block | `agent_auto_update = false` stops the daemon from replacing this machine's old guest agent by itself (only `up` and "Update now" do); see [guest-agent.md](guest-agent.md). Beyond Vagrant. |
| `auto_sign_in` in the provider block | `auto_sign_in = false` turns off a Windows machine's console sign-in (on by default; only with `config.vm.guest = :windows`); see [windows.md](windows.md#console-sign-in). Beyond Vagrant. |
| `telemetry` in the provider block | `telemetry`: turns the machine's OpenTelemetry intake (logs, traces and metrics sent by applications to `127.0.0.1:4318`) on or off at each `up` that says so; see [telemetry.md](telemetry.md). Beyond Vagrant. |
| `logs` in the provider block | `logs`: turns the machine's logs on or off at each `up` that says so; see [logs.md](logs.md). Beyond Vagrant. |
| `forwarded_port` | `guest`, `host`, `host_ip`, `protocol`, `auto_correct` |
| `private_network` | `ip`, `prefix_length`, `auto_config`, or DHCP |
| `synced_folder` | `host`, `guest`, `create`, `read_only`, `owner`, `group` |
| `shell` provisioner | `script`, `args`, `env`, `sensitive_env`, `privileged`, `reboot`, `run: once/always/never` |
| `ansible_local` provisioner | playbook, inventory, limit, tags, `extra_vars`, galaxy role file, `become`, `install`, raw arguments |
| `ansible` provisioner (on the host) | Run by the CLI with `ansible-playbook` and an inventory made from the SSH details; the CLI keeps the order of the provisioners |
| Triggers, `before:`/`after:` of provisioners, `config.vagrant.sensitive` | Run or resolved by the CLI; see [the CLI page](cli.md) |
| SSH settings | `user` (default `vagrant`), `forward_agent`, extra `authorized_keys` |
| Provider-specific settings | `incus_config`, a map of Incus instance options |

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

## Not supported

- VirtualBox, VMware and Hyper-V boxes, and settings specific to those
  providers (use `incus_config` for Incus options).
- `public_network` (bridged networking). It cannot work on WSL's default NAT
  network, and is not in version 1.
- Guests other than Linux and Windows on x86_64. Windows guests are accepted with limits: see [windows.md](windows.md). RPM-based Linux guests (Fedora, Rocky, Alma, CentOS Stream, openSUSE) were tested as containers, not as virtual machines.
- Incus options that the daemon manages itself (`user.wei.*`,
  `raw.idmap`, `limits.cpu`, `limits.memory`, `boot.autostart`,
  `migration.stateful`, `volatile.*`, `image.*`) in `incus_config`.
- Provisioners other than `shell`, `file`, `ansible_local` and `ansible` (for
  example Puppet, Chef, Docker): the CLI refuses them, naming the line.
- Vagrant plugins (`config.vagrant.plugins` only warns; `has_plugin?` is false),
  Ruby blocks in triggers, `type: :hook` triggers, `vagrant cloud`, `share`,
  `rdp`, `winrm`, `winrm-config`, `powershell`, `plugin`, `push`.
- UDP forwarded ports on VMs.

Anything unsupported in a spec returns `400` and names the field. The CLI turns
that field back into the Vagrantfile setting and its line. Nothing is silently
ignored.
