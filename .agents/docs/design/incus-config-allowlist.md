# The list of safe Incus options in a Vagrantfile

Asked for on 2026-12-27 (the owner's answer 1 to the plugin review, [plugins.md](plugins.md)): keep a list of safe Incus config items,
audit a Vagrantfile's `incus_config` against it, warn, and ask the person to allow anything outside it. Status: **built**, with
the decisions below marked **PROPOSED** open to the owner.

## What it is

A machine's `incus_config` (a map of Incus instance options, no devices) used to be copied to the instance as written, apart from the
daemon's own keys. A Vagrantfile is a project file: a cloned repository's file may set `raw.lxc` or `security.privileged` and
take away the confinement the daemon relies on (isolation, egress, the host). Now:

1. A key on the **list** is applied, as before, when its value is within the list's bounds.
2. A key that is **not on the list** (or whose value is outside the bounds) is **held**: the machine is made and started without it,
   the daemon says why (a class and a sentence), and a person is asked. Nothing is applied until a person allows it.
3. A key that is the daemon's own (`ReservedIncusKey`: `user.wei.*`, `volatile.*`, `image.*`, `raw.idmap`, `limits.cpu`,
   `limits.memory`, `boot.autostart`, `migration.stateful`) is **refused** when the spec is checked, naming the field
   (`/machines/N/incus_config/<key>`, code `incus_config_refused`). It is never asked, never allowable.
4. A machine that is **isolated** (its own spec or `egress.force_isolation` says `peers` or `alone`) has the keys that can give an
   instance a way around the bridge refused the same way (`raw.*`, `security.privileged`, `security.syscalls.*`, `security.bpffs.*`,
   `initial.*`, `linux.kernel_modules`, `agent.nic_config`): isolation is the daemon's promise, not a question for a person. The gate also never
   applies them to such a machine, whatever an allowance or the daemon's extra list says.

`egress.force_isolation` and the existing isolation rules stay authoritative: the list only narrows what a Vagrantfile may add.

## Where it sits

- `api/incuscfg.go`: the tables (`incusSafe`, `incusNotSafe`), `CheckIncusKey(key, value)`, the types, the spec check
  (`MachineSpec.validateIncusConfig`, called from `MachineSpec.validate`). The API, the CLI, the web UI and the documents all read the same
  tables (`GET /incus-config/allowlist`).
- `internal/incuscfg`: the `Service`. It judges a machine's keys (`IncusConfig(env, machine, cfg, isolated)` returns what is applied, the
  view and what is refused), keeps the allowances and declines in `incus-config.json` (mode 0600, atomic), writes the change log
  (kind `incus-config`: allow, decline, revoke) and is told of a spec put (`SyncSpec`) and of a machine or environment going away.
- `internal/engine`: `IncusConfigGate` (an interface), given to the Incus engine as `Options.IncusConfig`. The engine's one hook is
  `gatedSpec`, next to `effectiveSpec` (force_isolation): the plan, the spec hash and the machine's view all use the gated spec. So
  allowing a key makes the machine **out of date** (`spec_pending`) until `reload`, with no new mechanism; the fake engine does the same.
- The service is made **before** the engine (resumed operations ask it too), and bound to the engine afterwards (`Bind`): a gate that
  is not there yet would apply everything. With no gate at all (a test rig) everything is applied, as before; the daemon always has one.
- The state goes with the machine's view (`Machine.incus_config`: `held`, `allowed`) on the `environment` events that already exist:
  **no new stream kind**; the web tray derives its cards from the environments list. The service re-publishes a view after a decision
  (`EnvironmentRefresher`).

## The list and why each class is safe

The research is in the Incus documentation for instance options ("Instance options" in the reference, and the pages for
containers and VMs), read on 2026-12-27. The test of each line: it cannot (a) give the instance a path to the host or the network that the
daemon's isolation and egress did not set up, (b) take away the instance's confinement or lend it host devices, kernel or memory it was not
given, (c) hide or change what the daemon manages (the labels, the autostart, limits it derives from the spec), or (d) hurt the host
with a number that has no top.

| Class | Keys | Bounds | Why it is safe |
|---|---|---|---|
| `environment` | `environment.NAME` | a valid variable name; the value is text | Variables of the instance's processes (what `incus exec` sets). The guest's own business. |
| `user` | `user.*` except `user.wei.*` and `user.network-config` | none | Incus stores it and does nothing with it (it is the free-form key space). `user.wei.*` are the daemon's labels; `user.network-config` is the cloud-init network seed (below). |
| `cloud-init` | `user.user-data`, `user.vendor-data`, `cloud-init.user-data`, `cloud-init.vendor-data` | none | Runs inside the guest as the guest's root at first boot: the same power the machine's provisioners have. It does not change the instance's devices or confinement. |
| `limits` | `limits.cpu.allowance`, `limits.cpu.priority`, `limits.disk.priority`, `limits.memory.enforce`, `limits.memory.oom_priority`, `limits.memory.swap`, `limits.memory.swap.priority`, `limits.processes`, `limits.kernel.{nofile,nproc,core,stack,sigpending,locks,fsize}` | numbers in the range Incus documents; `limits.cpu.allowance` 1 to 100 per cent or a quota not above its period; rlimits at most 2147483647 (`unlimited` only for `core`) | They cap or weight what the instance uses of its own cgroup. `limits.cpu` and `limits.memory` (the sizes) are the daemon's, from `cpus` and `memory_mib`. A bounded value cannot make the instance take what the host does not lend. |
| `boot` | `boot.host_shutdown_action` (`stop`, `force-stop`), `boot.host_shutdown_timeout` (1 to 3600), `boot.stop.priority` (-1000 to 1000) | as shown | How the instance is stopped when the host shuts down; it changes nothing about what runs. `boot.autostart*` is the daemon's decision. |
| `snapshots` | `snapshots.schedule` (an alias or five-field cron, no oftener than every five minutes), `snapshots.schedule.stopped`, `snapshots.expiry`, `snapshots.expiry.manual`, `snapshots.pattern` (letters, digits, `_ . % -`, no template) | as shown | Incus's own snapshots of the instance. The bounds keep it from filling the pool (a schedule of every minute) or from writing a template that Incus expands. |
| `firmware` | `security.secureboot`, `security.csm` | true or false | They choose what the VM's firmware does with the guest's own boot. The daemon already sets `security.secureboot=false` for Windows images that need it, and a person's Vagrantfile has set it since the first version. |
| `agent` | `security.agent.metrics` | true or false | Whether Incus reads metrics through the guest's own agent. |

### What is held, and the reason shown for each

| Class | Keys | Reason |
|---|---|---|
| `raw` | `raw.*` | Incus's own configuration (LXC lines, QEMU arguments, AppArmor and seccomp profiles, QMP commands): it can add devices, networks and mounts that nothing here saw. The standing example of a hostile Vagrantfile. |
| `privilege` | `security.privileged`, `security.nesting`, `security.syscalls.*`, `security.bpffs.*`, `security.idmap.*`, `security.selinux.*`, `security.tags` | Root of the container is the host's root, or the confinement is loosened, or Incus's authorization reads it. A box of the catalog that needs nesting asks for it with `grants: [nesting]`, which is applied after the gate and untouched by it. |
| `host` | `security.sev*`, `security.iommu`, `initial.*`, `linux.kernel_modules`, `linux.sysctl.*`, `nvidia.*`, `limits.hugepages.*`, `limits.memory.hugepages`, `limits.memory.hotplug`, `limits.cpu.nodes` | Take from, or load into, the host: kernel modules, sysctls that are not namespaced, a shared pool of huge pages, NUMA nodes it may not have, host libraries. |
| `network` | `agent.nic_config`, `user.network-config`, `cloud-init.network-config` | Re-address or rename the guest's cards after the daemon's private networks and isolation set them up. |
| `management` | `security.guestapi*`, `security.protection.*`, `boot.autostart*`, `boot.autorestart`, `boot.pxe`, `boot.kernel.cmdline`, `migration.*`, `cluster.*`, `oci.*` | Change what the daemon's own operations rely on: the guest API its set-up uses, delete and shift protection, restart behind its back, stateful stops. |
| `unchecked` | `smbios11.*`, `systemd.credential*`, any other `security.`, `limits.`, `boot.`, `snapshots.` or `linux.` key | Nobody judged it. New Incus keys are held until a person (or a later version of the list) says otherwise. |
| `unknown` | anything else | A typing mistake, or a key newer than the daemon. |
| `value` | a key on the list with a value outside its bounds | The reason says which bound. |

The tables are exported (`IncusAllowRules`, `IncusHeldRules`, `IncusNeverKeys`) and a test checks that no key is on two of them, so
one list cannot contradict another.

## Decisions

**PROPOSED** means the owner did not say, and may change it.

The owner accepted every **PROPOSED** decision below on 2026-12-27 ("I'd follow the recommendations for the allowlist").

1. **`up` does not wait and does not fail** because keys are held (PROPOSED). The machine is made without them, `up` prints a warning that
   names each key and why (and the operation has the step "Not applying incus_config ..."). Reason: a Vagrantfile from a stranger must not
   be able to hang or break `up`, and an unattended `up` (CI, a script) has to work. The person allows with `wei incus-config allow`
   or the tray, then `reload`.
2. **An allowance is for one environment, one machine, one key and the exact value** (PROPOSED). A changed value asks again, and the old
   value leaves the instance at the next reload. Dropped when the machine is destroyed (an allowance of the old machine is not for a new
   one of the same name; the same rule as the owner's answer 3 for introspection and SSH-agent policy), when the key leaves the Vagrantfile
   and when the environment is removed.
3. **A decline is remembered until the value changes** (PROPOSED), so a person is not asked each `up`. `revoke` takes back an allowance (the
   key is held again).
4. **The daemon's configuration may extend the list** (PROPOSED): `incus_config.allow`, exact keys or `name.*`. The daemon's own keys
   cannot be added, and an isolated machine still refuses the isolation-escaping keys.
5. **Isolated machines refuse the escape keys outright** (PROPOSED), instead of asking: asking would let a click undo the promise that
   `force_isolation` makes.
6. **`security.nesting` is held** (PROPOSED): the catalog's `grants: [nesting]` is the sanctioned route for boxes that need it.
7. **`security.secureboot`, `security.csm` and cloud-init user and vendor data are on the list** (PROPOSED): they are the guest's own
   inside, and the shipped docs for Windows images tell people to set `security.secureboot`.
8. **A person only**: the decision routes refuse a plain-`http` origin that is not the host (`insecure_origin`), like the other proposals;
   never an MCP token or a guest.

## The surfaces

- API (`api/openapi.yaml`, tag `incus-config`): `GET /incus-config/allowlist`, `GET /environments/{env}/machines/{machine}/incus-config`,
  `POST .../incus-config/:decide` (`allow`, `decline`, `revoke`, each key with the value that was shown: `409 incus_config_changed` when it
  is not what the Vagrantfile says now, nothing changed). The spec check's code is `incus_config_refused`.
- CLI: `wei incus-config` (`list`, `allow`, `decline`, `revoke`, `allowlist`); `wei up` and `wei reload` print the warning when a spec
  with held keys is put.
- Web: a card in the requests tray (each key, value, class and reason; Allow or Decline for each, Decline all), and on the machine's
  Overview each key of the spec says how it stands, with "Take back" for an allowed one. The change log has the kind **Incus options**.

## What is proved and what is not

Proved by tests: each class in a table (`api/incuscfg_test.go`); the decisions and their persistence, the pruning, the data race that
an early version had (`internal/incuscfg`); the engine path with the fake (`internal/engine/incusengine/incuscfg_test.go`, a rig that
asserts the instance's own config); the routes and a hostile spec (own labels, `raw.lxc`) through the daemon; the CLI; the web card
with vitest and Playwright against the mock; two scenarios: `incus_config_gate` (the API and the CLI-facing flow on the fake, and on a real Incus too) and `incus_config_instance` (reads the real instance's config on the podman target: held keys are not on it, an allowed one arrives at the reload and not before, an old value leaves; it passed on 2026-12-27).

Not proved: the list against **every** Incus version's behaviour (the keys were judged from the documentation, not each tried on a real
instance: the podman scenario tries `user.*`, `limits.processes`, a held `raw.lxc` and one allowed sysctl); VMs (`security.secureboot`, `security.csm`) and the
web card against a real daemon (only the mock).
