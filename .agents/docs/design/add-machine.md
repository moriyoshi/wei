# Adding a machine to an environment that a launch made

Asked for on 2027-01-01 ("Can we launch an additional machine in an existing environment?"; then: "instead of enhancing the existing Launch dialog, I'd rather see a new CTA in the environment detail page"). Status: **built** (API, daemon, command line, web UI, docs); what is open is at the end.

A launch makes an environment of one machine named like it. To have a second machine next to it, a person had to write a Vagrantfile or launch into a new environment, which has its own network, plugins and volumes. This adds the call that puts one more machine into the existing environment, brings it up and leaves the rest alone.

## Decisions taken by default (2027-01-01)

The owner gave the CTA and the dialog; the rest was left to the implementer.

| Question | Decision | Why |
|---|---|---|
| The call | `POST /environments/{env}/:add-machine` (`addMachine`), body `MachineAdd`: `box` (the box **id**), `name` and a launch's options (`cpus`, `memory_mib`, `disk_gib`, `forwarded_ports`, `egress`, `forward_agent`, `ssh_agent`, `parameters`) and `plugin_machines`. 202 with the operation (an `up` of that machine). | It is a verb on an environment like `:up`; the body is a launch's, so the dialog and the command line share one validation (`api.MachineAdd.Launch()` is validated by `BoxLaunch.validate`; the pointers are the same). The box is an id because the web UI and a launch pin an image by it. |
| Who | A person only (the same session rule as a launch). | An agent, an MCP client or a plugin must not change what runs in an environment this way. |
| Which environments | Only one that a launch made (`launched_from` set, no `project_path`). A Vagrantfile's environment is refused `409 machines_from_vagrantfile` ("its machines come from its Vagrantfile: add the machine there and run `wei up`"); one a client PUT without a launch is `409 environment_not_launched`. | A PUT of the spec replaces the machines, so a machine added behind a Vagrantfile's back would be removed by the next `wei up` and orphaned at once. The launched environment's stored spec is the daemon's own. |
| Validation | As a launch, naming the field: `/name` (invalid, taken in this environment, or a plugin's name), `/box` (missing: 404 for an unknown id), `/cpus`... the box's `/parameters/...`, `/plugin_machines/N`. | AGENTS.md: refuse what is not supported, naming the field. |
| What it does | Puts the machine in the **stored spec** of the environment (keeps `launched_from`; an `AddedBoxes` entry pins the machine's own box id), then runs `up` for **that machine only**, `provision: auto`. The machines that exist are not touched: a halted one stays halted. | The environment's spec is what `up` reads; one machine in the request is what keeps the others as they are. |
| When `up` fails | The machine **stays** in the spec: the log is readable, `:up` can be repeated, or it can be destroyed. The call is undone only when the request itself fails before `up` starts (a plugin refused, the store could not be written). | The same as a failed launch ("the environment stays"); deleting it would lose the log the person wants to read. |
| Plugins | The ones on in the environment apply. A built-in plugin serves every machine and needs nothing. A plugin with a **machine list** (third-party, or the built-in OTLP sink) is asked about in the dialog: "Also include the new machine in ...", **unticked**. The list grows only when asked (`plugin_machines`). | Widening what a plugin serves is a permission, so it is never the default. The accepted manifest is not asked again; the list is the only change (`Service.Set` with the hash that was accepted). |
| Destroy | The environment is forgotten when **every** machine is destroyed (all machines are counted, not the first), unless a plugin is on in it or has data (`KeepsLaunched`). | A launched environment of three machines must not vanish when the first is destroyed. |
| Web UI | A button **Add a machine...** in the environment's action row, beside **More**; it opens a **new** dialog (`AddMachineDialog.tsx`); the Launch dialog is not changed. For a Vagrantfile's environment the button is **shown and off**, with the reason in words beside it (`ReasonButton`, `visible`), not hidden. | The design system keeps a control that cannot act focusable and says why (design-system.md, "A control that is off for a reason"); a person who looks for it learns that the Vagrantfile is where to go. |
| Command line | `wei env add-machine ENV NAME --box BOX [options]` under the existing `env` noun. It refuses a Vagrantfile's environment up front with the same sentence. | One verb on an existing noun: no new top-level command, man page or completion. |

## The flow

`incusengine.AddMachine` (`internal/engine/incusengine/launch.go`): `requireReady`, read the stored spec, `engine.CheckAddable` (`internal/engine/addmachine.go`: Vagrantfile, not launched, name taken: the reasons the REST layer and the Fake share), find the box by id, the virtual-machine capability, `checkSpec` on a spec of the one machine, the box's parameters (`MissingParameterErrors`, with the launch's pointers mapped), a leftover instance of that name (`409`), then `Store.AddLaunchedMachine` (writes the spec and the box id in `AddedBoxes`), an optional **hook** (`engine.WithAddMachineHook`), `publishEnv` and `Up` for the one machine. If anything after the store write fails before `up` starts, `Store.RemoveAddedMachine` undoes it (it never touches a spec that a PUT has replaced meanwhile).

`launchedImage` used to resolve a launched environment's image through the box's **name**; it is now per machine (`StoredSpec.BoxIDFor(machine, box)`), because a second machine can come from another box. A launched environment's first machine is still pinned by `LaunchedBoxID`.

The REST handler (`internal/rest/provision/addmachine.go`) does what the engine must not know: the person check, `plugin_machines` (check each plugin: enabled, has a list, not "all", not waiting for review; then in the hook, `Service.Set` for each, undone together if a later one fails or `up` cannot start: all or nothing, the refusal keeps its status and code and names `/plugin_machines/N`), the egress and SSH-agent services (they hold per-environment state that replaces the spec's wholesale, so the whole stored spec is synced after the add, with typed `Allow` rules stripped and the person's made rules only for the new machine), and `response.Accepted`.

## Edges worth knowing

- **Forget when the others are not created.** `forgetLaunched` forgets the environment when every machine is `not_created`. If a machine's first `up` failed and left it `not_created`, destroying the other machine forgets the environment, including the failed one. It matches the existing rule for a one-machine launch (a failed first launch plus a destroy forgets it) and is kept.
- **A name in two places.** A machine named like a plugin is refused (`/name`), as in a Vagrantfile.
- **Insecure origin.** `plugin_machines` needs the same secure origin as turning a plugin on (`insecure_origin` 403 for plain `http` of another computer); a daemon without a plugin service answers `409 plugins_unavailable` for it.
- **Egress with destinations** needs a person as a launch does.

## Tests

Go: `api/add_machine_test.go` (decoding and each refusal), `internal/state/addmachine_test.go`, `internal/engine/incusengine/addmachine_test.go` (only the new machine is made, the first stays halted; the machine's own box image; refusals; a failed first start stays and `up` works again; the hook runs between store and `up` and undoes; the forget rule incl. `KeepsLaunched`; a PUT environment refused), `internal/engine/enginetest/addmachine_test.go` (the Fake does the same), `internal/rest/provision/addmachine_test.go` (the endpoint, 13 refusals, plugin lists joined, all-or-nothing, secure origin), `internal/vagrantcli/env_add_machine_test.go`. E2E: `e2e/scenarios/box_add_machine.star` (fake, host, podman). Web: `web/tests/add-machine.test.tsx`, `web/e2e/add-machine.spec.ts` (the flow, a refused name, a failed start, the disabled button with its reason, 360 px, an axe scan of each state); the mock server answers `:add-machine` (`web/mock/server.mjs`).

## As built

- The dialog's Parameters, More options, Network and SSH agent sections are in `web/src/components/LaunchOptions.tsx` (`createLaunchOptions`, `LaunchOptionSections`), and both `LaunchDialog.tsx` and `AddMachineDialog.tsx` use them (2027-01-01: `LaunchDialog` switched, so a change to one of those sections is made once; the Plugins group of the launch dialog is passed in as `afterNetwork`, between the Network group and the SSH agent).
- `plugin_machines` is checked for its shape only in the web mock; the real daemon is the reference.

## Open

- No dialog yet to add a machine from the machine's own page or to choose which machines of the environment a new plugin serves in the same dialog.
- A box from a live environment ("Make a box...", TODO) starts after this.
