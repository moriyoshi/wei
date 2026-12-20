# Guest agent updates

Code: `internal/engine/incusengine/agentupgrade.go` (the task per machine), `agentupdate.go` (state, "Update now"),
`internal/agent/host/manager.go` (`Ensure`), `cmd/wei-agent/rollback.go` (the swap in the guest),
`internal/agent/update` and `internal/agentupdate` (over the network). User text: `docs/guest-agent.md`.

## The state

`Machine.agent.update` (`api.AgentUpdate`): `current | waiting | updating | failed | unreachable | disabled`, with `reason`
(`jobs operation windows_terminal holdoff queued incus_agent rolled_back error`), `detail`, `jobs`, `next_try_at`. It is kept in
memory per instance (`agentUpgrades.state`); absent means nothing is going on, and the view then says `current` (record = the
daemon's hash), `disabled` (old and no automatic updates) or `waiting/queued`. `setUpdate` publishes the environment only when the
state differs from the stored one, and `publishView` drops what equals the last view sent: a poll that finds the same wait
changes nothing (the loop does not say "updating" again while it waits for jobs, which flapped the state at every poll:
`TestTheStateOfAWaitingUpdateIsPublishedOnlyWhenItChanges`). `next_try_at` is set once, when the hold-off starts.

`POST .../machines/{m}/:update-agent` (`engine.AgentUpdater`) = `startAgentUpgrade(manual)`: ends the hold-off, skips the first
pause, ignores the automatic-update switches; jobs and operations still hold it; a Windows terminal refuses (`terminal_open`)
unless `force`. Switches: `agent.auto_update` (daemon) and `agent_auto_update` (spec, not in the spec hash).

## Compatibility rule

The daemon keeps working with the previous agent's API version (`api.APIVersion` is unchanged by an update; features are
`Capabilities`). A feature that needs the new agent and meets an old one answers `409` naming the machine and saying the guest
agent **is being updated** (or, when it is not being updated, why and `agent update`): `Engine.agentOldText`. It never blocks a
terminal: terminals are Incus exec processes and need no agent feature. An update never waits on a terminal, except on Windows
(where whether it ends one is unproven). `ErrAgentTooOld` is what hosts map from the agent's `not_found`.

## The swap and the rollback (guest)

`install` copies the file it replaces to `<install path>.previous` (`keepPrevious`), moves the new file in, restarts the
service, then `verify`: `GET /v1/info` on the agent's socket must report the new file's hash and keep doing so for 3 s (a program
that answers once and ends fails), within 25 s. Otherwise `rollBack`: stop (Windows), rename `.previous` over the file, restart,
wait for it, and exit 75 (`exitRolledBack`). `host.runInstall` maps 75 to `host.ErrRolledBack`; the engine holds the machine
off at once (not a retry loop) and says `failed / rolled_back`. Not covered: a program that passes the check and fails at the
next boot (the unit's restart policy only). Tests: `cmd/wei-agent/rollback_test.go` (a program that never
answers, one that answers and ends), `manager_rollback_test.go`, `TestARolledBackUpdateIsFailedAndHeldOff`.

## The move from incus-provision-agent to wei-agent

An agent of the name before wei is replaced by the same `install` (cmd/wei-agent/migrate_unix.go, migrate_win.go): it stops the
old service (systemd, OpenRC, the Windows service), **renames** the state folder (`/var/lib/incus-provision-agent` to
`/var/lib/wei-agent`, `C:\ProgramData\...` likewise; it refuses when both hold data), runs the usual swap and `verify`, and only
then deletes the old unit, program and run folders and renames what the agent left in the guest (the sudoers drop-in, the
`/etc/hosts` marker, the desktop shell files, the Windows firewall rules). A failure takes the same road as a failed swap:
`swapSteps.undo` puts the state back and starts the old service again, and `install` exits 75. The host side
(`host.Manager.Ensure`) probes the new layout, then `api.LegacyLayoutFor`; it talks to an old agent at its old paths, uploads the
new program to the new place and switches the client to the new layout after the install. A running job defers the move, as it
defers any update. Tests: `cmd/wei-agent/migrate_*_test.go` (fakes of the init system and of the Windows service manager),
`internal/agent/host/legacy_test.go`.

## Long-lived programs after an update

Linux: `desktopManager.keepFresh` (`internal/agent/guest/desktop_refresh.go`, started next to `desk.watch`) restarts a desktop
(`desktop run`) that runs the previous program (state file `exe_sha256` differs; empty is unknown and left alone) when it is
quiet: `CtlStatus.Viewers == 0` (no SPICE client), `Windows == 0` and `Programs == 0`. Otherwise it looks again every 30 s.
It stops the desktop and starts it again with the same user, size, keymap and locale. Windows: the session helper is a child of
the service in a job object and ends with it (`desktopManager.watch`), so the next helper is the new program; nothing to do.

## Update over the network (Option B)

On by default (`agent.update_over_network`). Why it exists: when Incus's agent in a VM does not answer, the host has no way to the
guest agent at all (its session is an Incus exec), so only the guest can start an update.

- **Signing.** `make agent` makes an ed25519 key for each build in `build/agent-sign/` (not in Git; `build/` is ignored), builds
  both agents with `-X ...update.PublicKeyHex=<pub>` and `-X ...update.Serial=<unix seconds>`, then
  `cmd/wei-sign sign` writes `internal/agent/embedded/bin/manifest.json` and `manifest.sig` (hashes and sizes of
  both agents, serial). The private key is never embedded or committed. The daemon serves the manifest only when every
  program in it equals the embedded one (`EmbeddedSource.check`).
- **Agent.** `cmd/wei-agent/netupdate.go`: 45 s after it starts and every 10 minutes it asks the default route's
  gateway on port 8470 (`guest.DefaultGateway`) for `/agent-update/v1/manifest.json` and `.sig`, verifies (`update.Verify`:
  signature, plain file names, hashes, sizes), refuses a serial below its own, and if its own hash differs downloads the
  program for its OS and architecture, checks size and hash, writes it next to the install path and runs its `install`
  detached (so the swap, health check and rollback above apply). No key built in: it does nothing.
- **Daemon.** `internal/agentupdate`: `Service.Sync` (every 30 s, from the engine) listens on `gateway:8470` of each network that is
  ours (`machine.IsOurBridge`, or `user.wei.bootstrap=true`), and closes the listener of a bridge that is gone; a bridge
  of anybody else is never listened on. `Handler`: GET only, five fixed paths, a file only if the manifest lists it, 30 manifest
  requests and 4 downloads per minute per guest address, 4 downloads at once. No firewall rule is created (so none to clean up):
  a host firewall that drops input from the bridge makes the feature silent. `GET /server` `agent_updates` says on/idle/off and why.
- **Gaps.** The daemon does not learn at once that a guest updated itself; its record catches up at the next probe (Linux: within
  two minutes; Windows machines are not probed, so their record catches up at the next `Ensure`, and `unreachable` may show
  until then). A guest on a bridge not made by us is not served. A downgrade of the daemon is not taken by the network (serial);
  the host's own way installs any differing agent.
