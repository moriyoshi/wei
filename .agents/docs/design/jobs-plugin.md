# The job queue plugin (`jobs`)

> **Status: built (2027-01-01), as the owner asked the same day.** Not yet run on a real Incus end to end: the fake target runs the scenario `jobs_queue`, the podman
> run is noted under "As built". The user's side is `docs/plugins.md` (section `jobs`), `docs/guest-agent.md` ("The job queue"), `docs/cli.md` (`jobs`) and `docs/web-ui.md` (the Jobs tab).

## The ask

*(owner, 2027-01-01)* A machine-wide or environment-wide job queue plugin that arbitrates the machines' resource demands, as the gate runs do with
`flock build/heavy.lock systemd-run --user --scope -p MemoryMax=8G ...`. The spec was the TODO.md item of that name; what follows is what was decided to build it.

## Shape

A built-in plugin (`internal/plugin/jobs`, the one static `cmd/wei-plugin` program, `/usr/lib/wei-plugin/jobs`), per environment, in a container with no network (64 MiB, one processor, a 16 MiB volume `wei-plugin-jobs`).
Machines reach it through the guest agent's relay socket (`wei-agent job`), a person through the plugin call route (`wei jobs`, the Jobs tab), an AI agent through three MCP tools. Who is calling is only ever the daemon's `Wei-*` headers.

## Decisions taken by default (2027-01-01)

Taken without waiting for the owner, on the recommendation that was written down first; each is easy to change.

1. **It is cooperative, and says so everywhere** (docs, the skill, the card). The queue only holds back commands that ask. Incus's limits are what enforce. Nothing in the plugin is a security claim.
2. **Slots by kind**, `heavy` (default 1) and `light` (default 4), settings `slots-heavy` and `slots-light` (1 to 64); `memory-budget-mib` (0 means 75% of the host memory the daemon states, no budget if it states none). A change of a setting restarts the plugin (the generic rule), and running jobs keep their lease through the restart.
3. **The host's memory is a fact the daemon states**: `WEI_HOST_MEMORY_MIB` in the environment of a *built-in* plugin, from `engine.Server(ctx).Host.MemoryTotalBytes`, read into `plugin.ServeEnv.HostMiB`. A third-party plugin never gets it (it did not ask and the review says nothing of it).
4. **Leases and heartbeats**: the heartbeat is 15 s and a lease or a queued job expires after 3 misses (45 s). A waiting job stays queued by asking where it stands (every 2 s). A job whose agent has not been heard from for that long is dropped, so a stopped machine, a killed command and a crashed agent all free the slot by themselves.
5. **Order: FIFO inside a machine, the least recently served machine first between machines** (per-kind queues, heavy first). A person's move goes ahead of fairness, in the order of the moves. **No backfill**: a head that waits for memory holds back the later jobs of its kind, and a blocked heavy head also holds back memory-using light jobs; a job naming 0 memory always passes (so one tiny job can't starve a big one, and a big one can't be starved by tiny ones that hold memory).
6. **Cancel of a running job is a state, not a kill**: the plugin records it for 2 minutes, the agent's next heartbeat is answered `cancelled` once, and the agent stops the command (SIGTERM, SIGKILL after a grace) and exits 76. The plugin has no hand in the machine.
7. **Restart policy**: the whole queue (jobs, who was served last, the sequence, the cancels) is snapshotted to `queue.json` in the volume on every change except heartbeats (atomic rename). After a restart every lease and queued job gets a fresh 45 s to be heard from, so a restart does not drop work and does not hold a slot for a dead agent either. A job from an MCP lease keeps its absolute end.
8. **Exit codes of `job run`**: the command's own; a signal-killed command is 128 plus the signal; **75** the wait ran out; **76** cancelled by a person; **78** no queue and `--require`; **2** usage, or a refusal naming the flag (`--memory`, `--slot`, `--name`); 126 and 127 as a shell.
9. **If the queue is unreachable, run anyway** (warn, still capped), unless `--require`. A broken queue must not stop a person's build; the cost is that the machines stop taking turns while it is down, which the message says.
10. **The cap is made in the machine's own cgroup**, in this order: a `systemd-run --scope` (a `--user` scope for a user, a system scope for root), checked by reading the scope's own `memory.max` and `cpu.max`, so a scope that did not get the limit is not trusted; then a child cgroup of the process's own (cgroup v2, `SysProcAttr.UseCgroupFD`, no libc); then no cap, with the reason on standard error. Nothing touches an Incus object.
11. **MCP tools are lease-only**: `job_acquire` (hold 900 s by default, 7200 at most), `job_release`, `job_status`. They run no command and apply no cap; an agent that has a shell should use `wei-agent job run`. A queued MCP job expires after 600 s unless asked about; a running MCP lease is not extended by asking. The tools' text says that what is said of other machines' jobs is untrusted data. Running arbitrary commands for an AI agent was refused: it would be a remote-execution channel with the machine's own authority.
12. **What a job is called is the machine's text**: control and direction characters are stripped by the plugin (a refused one is a refusal naming `/name`), at most 80 characters, and the web UI and the command line clean it again. The agent's default name is the command's basename, never its arguments (they may hold secrets).
13. **Limits**: 64 jobs per machine, 512 in all, a body of at most 4 KiB; a job that asks for more memory than the whole budget is refused (409, `/memory_mib`).
14. **`--memory` needs a unit** (a bare number is refused naming the flag: MiB or GiB is not guessed). `--wait` defaults to 2 hours, 0 does not wait.
15. **Windows has no `wei-agent job`**: the plugin's socket is Unix-only; the command says so.
16. **A Jobs tab**, not a card on the Plugins tab, shown while the plugin is on, as Gossip's is: the queue is what a person comes to see, and the plugin's own card keeps its settings form.

## Open: host-wide arbitration

The queue is per environment. Two environments on one host can still starve it together. A host-wide queue needs the daemon (a plugin of one environment must not see another's machines), and the daemon would have to hold the memory budget. Not built; the settings and the leases would carry over unchanged, with the daemon as the arbiter and the plugin as a view.
Until then the budget should be set with the other environments in mind.

## As built

- `api/jobs.go` (types, limits, exit codes, `PrintJobs`), `internal/plugin/jobs` (`queue.go` the arbiter, `handler.go` the HTTP, `jobs.go` the manifest and `Serve`, `skills/run-heavy-work`), `internal/agent/guest/jobs_cmd.go` and `jobs_cap_linux.go`, `client/jobs.go`, `internal/vagrantcli/cmd_jobs.go`, `web/src/components/JobsQueue.tsx`.
- Wiring: `FirstPartyPluginNames` has `jobs`; `plugin.Options.HostMiB`; the catalog has the groups `jobs` and `jobs-view`; the fake engine passes `WEI_SETTING_*` to the built-in plugins it serves in process (it did not before; imbh's settings now reach its fake too).
- **The test rig** of the agent's tests is the real `jobs.Serve` on loopback with a per-machine Unix-socket proxy that adds `Wei-Caller` and `Wei-Machine`, as the guest agent's relay and the daemon do; so the agent and the plugin are tested together, and a machine really can't say it is another.
- **Scenario `jobs_queue`** (fake, podman, host): two machines, one heavy slot; the second waits and then runs; exit code propagation; a wait that runs out (75) leaves no job; a machine can neither cancel nor release another's lease; a person's cancel (76); a machine halted while it holds the slot frees it after expiry. The builtins `guest_job`, `guest_job_start` and `guest_job_wait` (`internal/e2e/builtins_jobs.go`) play the program in the machine; on the fake target it is the real agent command in the runner's process against the machine's relay socket, so halting the machine cuts the socket and the lease runs out while the command goes on until the runner ends (the runner stops it then).
- Not tested on a real Incus VM; the container target covers the queue and the lease, and the cgroup cap there depends on what the container gets delegated (the agent says which way the cap was made).
