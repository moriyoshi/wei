# Plugins at machine creation

Asked for on 2026-12-31: "the user should be able to turn on plugins on machine creation". Until then a plugin was turned on per
environment afterwards (the Plugins tab, `wei plugin enable NAME`). Status: **built** for the plugins that ship with the daemon, in the
API, the launch dialog and `wei up`. Decisions below were **taken by default** (the owner was not asked; each is cheap to reverse).

## What was built

| Where | What |
|---|---|
| API | `POST /boxes/{id}/:launch` takes `plugins: [{name, accept, package?, machines?}]` (at most 8). `GET /plugins/shipped` lists the built-in plugins with their manifests, because the launch dialog needs to show a manifest before the environment exists. |
| Daemon | `plugin.Service.CheckEnable` (the checks of `Set`, changing nothing) and `Service.Shipped`; `engine.WithLaunchHook` (a hook the engine calls after the launch is stored and before `up`); the REST handler (`internal/rest/provision/plugins.go`, `machines.go`) validates, enables in the hook and rolls back. |
| Web | `LaunchDialog` has a closed **Plugins** group (`LaunchPlugins.tsx`): a checkbox per plugin, the manifest of a ticked one (`ManifestView` of the Plugins tab), the offer of certs for gossip, the button **Accept and launch**, field errors at `/plugins/N/...`, and a line in the ready state. |
| CLI | `wei up --enable-plugin NAME` (repeatable) and `-y` (`internal/vagrantcli/cmd_up_plugins.go`). |

## Decisions (taken by default)

1. **Same rules as enable, one request.** An entry is a `PluginSetRequest` with `enabled: true`: the same validation, the same refusals, naming
   `/plugins/N/name`, `/accept`, `/package`, `/machines`. Validation of **every** entry happens before anything is made (`CheckEnable`), so a
   wrong hash, an unknown name or a duplicate refuses the launch with nothing created.
2. **Person only.** The same gate as the Plugins tab: `insecure_origin` (403) over plain http of another computer, `plugins_unavailable` (409)
   without a plugin service. The REST API only reaches people; machines and MCP clients have no route to a launch.
3. **Before the machine starts, and all or nothing.** A launch makes a new environment and stores its specification; the plugins are turned on
   then, before `up`, through a hook in the context of `LaunchBox` (the engine knows nothing of plugins). The plugin's relays attach to a machine when it
   runs, so they are there from its first boot. If a later plugin is refused, or the launch fails after plugins were turned on, the ones turned on are
   turned off with `delete_data` and the launch is undone: a refused launch leaves no plugin and no data. The change log has the normal `enable`
   line, by the person (a rollback logs `disable`).
4. **A new environment means "already on" is rare.** `LaunchBox` always makes the environment (409 when the name is taken), so a plugin cannot be on
   already, except through a leftover record (see Open). It is refused naming `/plugins/N/name`, with the way out (another name, or turn it off).
5. **Dependencies are offered, never automatic.** Gossip gets its HTTPS certificate from certs. The dialog shows a notice with **Turn on certs too**,
   which ticks certs and shows its own manifest apart; `wei up` prints the same notice, asks on a terminal, and otherwise says to add
   `--enable-plugin certs`. `-y` alone never turns certs on, as with `plugin enable`. The hash sent for each plugin is the one shown when it was ticked.
6. **Built-ins only in the web UI and the CLI; the API takes third-party entries.** The API accepts `package` and `machines` with the rules of `PUT`
   (a scope may name only the launch's one machine). The dialog and `wei up` offer built-ins, because a third-party plugin needs its review, the
   elevated confirmation and the typed name of the Plugins tab, and a scope to choose; reusing those in a launch dialog would mean either a second
   copy of that flow or weakening it. A third-party name in `--enable-plugin` is refused naming the flag, and points to `plugin enable --machines`.
   A built-in has no scope (it serves every machine, and a launch makes one), so the dialog has no scope control and nothing silently picks `all`.
7. **Words.** The button says **Accept and launch** when a plugin is ticked, as **Accept and turn on** does in the Plugins tab; the note under the
   plugins says that launching accepts the permissions above. In the CLI the question is the one of `plugin enable`, asked **before** anything is
   made, so a no leaves nothing behind; no terminal and no `-y` is a no.

## Tests

`internal/rest/provision/launch_plugins_test.go` (each refusal and its pointer, all or nothing, origin, no service), `internal/plugin/checkenable_test.go`
(`CheckEnable` answers as `Set` does and changes nothing), `api/launch_test.go` and the contract tests, the fake scenario `e2e/scenarios/box_plugin.star`
(fake only: the launch turns the plugin on, the relay link connects, a refused launch makes nothing), `web/tests/launch-plugins.test.tsx`,
`web/e2e/launch-plugins.spec.ts`, `TestUpEnablesPlugins` in `internal/vagrantcli`. The scenario's name is short on purpose: a launch's
environment and machine have the same name, and both are in the plugin relay's Unix socket path (108 bytes at most).

## Open

- A launched environment is forgotten when its last machine is destroyed, but the plugin records and the plugin's data volume are cleaned up only by
  `DELETE /environments/NAME` (the data staying with the volumes is intended; the plugin record is not). A relaunch of the same name with the same
  plugin is refused as "on already". Make the forgetting of a launched environment call the plugin service's `RemoveEnvironment`.
- Third-party plugins in the launch dialog and `wei up` (needs the review and the typed name in one place, shared with the Plugins tab).
