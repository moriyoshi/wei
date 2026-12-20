# A box from a live environment

Asked for on 2027-01-01 (owner): build a box back from an environment that is running. Status: **built**; the container path is checked by the fake Incus
(which runs the real `guest.Seal`) and by `e2e/scenarios/box_from_live.star` on podman; the virtual-machine path is **not checked on a real Incus** (see
Open). Every decision below was **taken by default (2027-01-01)** unless it says the owner chose it.

## What it is

| Where | What |
|---|---|
| API | `POST .../machines/{machine}/:package` takes `live` (copy a running machine from a snapshot), `stop_first` (halt it cleanly first) and `suggested_plugins` (at most 8 built-in names). |
| Daemon | `incusengine.Package` (`extra.go`), the copy-seal-publish in `boxfrom.go`; `incus.API.CopyInstance`; the guest's `wei-agent seal` (`internal/agent/guest/seal.go`, `cmd/wei-agent/seal_unix.go`). |
| Web | **Make a box...** in the environment's More menu (`MakeBoxDialog`), and the machine page's **Package as a box...**, now for a running machine too. |
| CLI | `wei package --live`, `--stop`, `--suggest-plugin NAME`, `--no-suggest-plugins`. |

## Decisions

1. **A running machine is never packaged by accident.** Without `live` or `stop_first` the daemon refuses with `409` and a sentence that names both ways out.
   `live` and `stop_first` together are `400 /stop_first`. A halted machine accepts either (a no-op). Frozen, starting and other states are `409`.
2. **`live` is crash-consistent, and says so.** Incus takes a snapshot of a running container or VM without freezing the file system (no quiesce, no guest
   cooperation). The dialog, the CLI help and the first step of the operation say "crash-consistent: as if the power had been cut". No stateful snapshot:
   the box is a disk, not a memory image, and a stateful snapshot needs `migration.stateful` and a size the machines don't have. **Stop it first**
   (`stop_first`, `wei package --stop`) halts the machine cleanly (`m.halt`, the same as `halt`) and leaves it halted: it does not start it again, because the
   person asked for a box and a restart would be something else done to the machine. The web dialog defaults to **Copy it while it runs**, which changes nothing
   in the machine; the CLI has no default for a running machine (it refuses).
3. **Incus facts** (read from the Incus 7.7 source, `shared/api` and `cmd/incusd`): an image can be published from a snapshot (`source.type: snapshot`) and
   a snapshot of a running instance is not "running", so the export refuses nothing; `InstancesPost{Source: {Type: copy, Source: "inst/snap", InstanceOnly: true}}`
   makes a new instance from a snapshot. **A copy merges**: the server puts the source's local config (without `volatile.*`) and local devices into the request,
   and what the request names wins key by key. A key or device the request does not mention is kept. So to take something out, the request must override it: our
   `user.wei.*` keys are set to the empty string (the copy is not managed, so nothing that walks the machines sees it) and every device but the root disk
   is set to `{type: none}` (which also hides a device that comes from a profile): no NIC, no volume, no USB, no proxy.
4. **Stripping is done in the image, by our code, never by the host from a guest's list.** The daemon starts the copy (no network), writes its own embedded
   agent to a path beside the agent's (`/usr/local/lib/wei/wei-agent.seal`: not `/tmp` or `/run`, which may be `noexec`; the command removes its own file), and runs `wei-agent seal` with a fixed argument list. The
   command works under `/`, removes a fixed list of paths and edits a fixed list of files (below), and nothing in the command line, the paths or the
   output comes from the guest. The guest can't make the host run or open anything: the host reads only the exit code and the last lines of what the command said (as
   text, in the operation's log). If the copy doesn't start, doesn't answer within the machine's boot limit, or `seal` fails, the packaging fails and **nothing is
   published**. Then the copy is stopped, published (zstd, as before) and deleted.
5. **A halted machine takes the same path** (decision "check what `package` strips today and make both paths the same"). Today's `package` stripped one
   thing: the Windows console sign-in password (`scrubSignIn`), which is Windows only and stays. Linux boxes kept the machine id, the SSH host keys, the agent's
   state and the CA entries. Now a halted Linux machine is copied, sealed and published too; the machine is not changed. A Windows machine is published as it was
   (halted, scrubbed): there is no Linux `seal` for it, and `live` for it is refused (`400 /live`).
6. **What `seal` removes** (`SealPaths` in `seal.go` is the list): the agent's state under `/var/lib/wei-agent` (jobs, records, the certificates' records and
   the files they name: `cert.pem`, `key.pem`, `chain.pem`, `fullchain.pem`, `root.pem`); the egress proxy settings (by the marker `wei-egress`); the CA
   entries of **both** kinds (`wei-env-*`, the environment's, and `wei-egress-*`, inspection's), found by the prefixes of the agent's own CA managers
   so a rename there is followed here, and the trust store is rebuilt; the `# wei-peers` and `# wei-resolver` blocks of `/etc/hosts` and the resolver's
   drop-ins; `wei-isolated.conf`; the telemetry profile script; the managed block of the SSH user's `authorized_keys`; `/etc/ssh/ssh_host_*`;
   `/etc/machine-id` (emptied: systemd makes a new one at first boot) and `/var/lib/dbus/machine-id`, and the journal directory named by the old id;
   cloud-init's instance state and logs (the seed stays); `random-seed` and systemd's `credential.secret`; and a guest-run Tailscale's state
   (`tailscaled.state`, its SSH host key). The agent is stopped first (and its unit file stays: the new machine's boot starts it). **Left**: the agent's binary and unit,
   the SSH user and its sudoers drop-in, the box's own hooks, and every file of the person's (including Git remotes: see 8).
7. **The node key of the tailnet membership is on the host** (`tailscale-membership.md`), so the box has none; only a Tailscale a person ran inside the machine has a
   state file, and `seal` removes it.
8. **Gossip remotes stay.** A `gossip` remote and `http.<url>.sslCAInfo` are in the person's working trees: their files, which we don't edit. They name a zone that
   does not exist in the next environment, and `git remote remove gossip` takes one out; docs/cli.md says so. The agent's own gossip state is cleared with the rest of its state.
9. **Suggested plugins.** The API default (nothing said) is none. The clients compute the default: the built-in plugins that are on in the environment, at most 8
   (`client.OnBuiltinPlugins`; the web dialog reads the same list), shown in the dialog as ticks that a person can remove or add. `wei package` uses them unless
   `--suggest-plugin` or `--no-suggest-plugins` says otherwise. A package plugin is never suggested (only built-ins can be: `box-plugin-suggestions.md`). The daemon stores the list
   with `SetBoxSuggestions` once the box is published; a store failure is said in the operation's log and doesn't fail the box.
10. **Where the buttons are.** **Make a box...** is in the environment's **More** menu, between Provision and Destroy: it is done once in a while, like those, and the bar's
    buttons are for what keeps machines going (`design-system.md`). It is off, with the reason, when no machine can be packaged (the rules: halted or running, not busy). The dialog
    names the machine, and has a select only when more than one can be packaged. The machine page keeps **Package as a box...**; its rule now allows running.
11. **Progress** is the operation's steps (a snapshot, a copy, starting it, waiting for it, taking the identity out, stopping it, packaging), its log (what `seal` said, as the
    provisioner `seal`), and the usual toast with a link to the log.
12. **No leftovers.** The temporary snapshot is named `provision-tmp-<operation>` (the reconcile pass already removes one whose operation is over). The copy is named
    `wei-box-<12 characters of the operation id>` and carries `user.wei.box-temp` with the operation's id; it is deleted on success, failure and cancel (with a context that outlives the cancel).
    When the engine reads the instances after a start, a copy with that key that no running operation of this daemon owns is stopped and deleted.

## Tests

- `internal/agent/guest/seal_test.go`: the strip list on a made-up root, the CAs by the manager's prefixes, nothing of ours is no error, an agent that won't stop.
- `internal/incus/incustest`: the fake copy merges as Incus does; files travel with snapshots, copies and images; a boot makes a machine id; `seal` runs the real `guest.Seal`.
- `internal/engine/incusengine/boxfrom_test.go`: running without a flag, live (snapshot taken and deleted, copy gone, box without keys and with the person's file, the machine untouched,
  suggestions stored), stop first, halted, a seal that fails (nothing published, nothing left), a leftover copy swept at start, the copy's request.
- `api`, `internal/rest/provision`, `internal/vagrantcli`, `client`: the request, the refusals naming fields, the flags.
- `e2e/scenarios/box_from_live_api.star` (fake and podman) and `box_from_live.star` (podman: files present, machine id and host key differ, nothing left in Incus).
- Web: `tests/make-box.test.tsx`, `e2e/make-box.spec.ts` (with an accessibility scan).

## Open

- **Virtual machines on a real Incus are not checked.** The podman target runs containers only, and the WSL distribution with VMs was not touched. What is unproven: that `CopyInstance` of
  a snapshot of a running VM with all but the root disk set to `none` starts, and that the VM's agent takes `WriteFile` and `Exec` in time (the engine waits for the machine's boot limit).
  Check it with `--target host` in a distribution made from our image.
- A real-root run of `seal` (the resolver's removal needs a real `/etc/hosts` and the real unit) is covered only by the tests on a made-up root.
- The copy of a machine on a `dir` pool is a full copy, so a big machine takes a while and needs room for itself twice; on btrfs or ZFS it is cheap.
- `live` of a machine that has USB, GPU or volume devices copies the disk without them (they are `none` in the copy).
- A box can't be made from a machine that is `frozen` or being started; the refusal says so.
