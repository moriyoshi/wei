# The guest agent and its updates

Every machine runs a small program, the guest agent, that the daemon puts there. It runs commands, copies files,
sets up the network and opens terminals and screens. The daemon carries the agent inside itself, so when the daemon is
updated, the agents of the machines are older than the daemon's. The daemon replaces them.

## Where an update stands

`agent.update` of a machine (the machine's page in the web UI, and `wei agent status`) says one of:

| State | Meaning |
|---|---|
| `current` | The machine runs the daemon's agent. Nothing is shown. |
| `waiting` | The agent is older and the update waits: for **jobs** to finish (a provisioner or a script runs), for an **operation** on the machine to end, for a **terminal** on a Windows machine to close, or because the daemon gave up for a while after repeated failures (**holdoff**; it says when it tries again). |
| `updating` | The daemon is replacing the agent now. |
| `failed` | The last attempt did not work. It says why and when the daemon tries again. If the new agent did not answer, the guest put the previous agent back (see below) and says `rolled back`. |
| `unreachable` | The daemon cannot reach the machine's agent at all. On a virtual machine, `incus_agent` means Incus's own agent in the guest does not answer; Windows guests are known for it (restart the machine or the Incus agent service in it). |
| `disabled` | The agent is older, and automatic updates are off for this machine. |

The page shows one line for it (for example "Agent update waits for 2 jobs to finish") with an **Update now** button.

## Update now

`wei agent update [MACHINE] [--force]` and the **Update now** button end any pause and start the update at
once, even when automatic updates are off. Jobs and operations still hold it back: they are never cut short.

On a Windows machine with a terminal open the update is refused (`terminal_open`): replacing the agent may end the
terminal. Close it, or say `--force` ("Update anyway" in the web UI).

## Turning automatic updates off

- For every machine: `agent.auto_update: false` in the [daemon's settings](configuration.md).
- For one machine: `config.vm.provider :incus do |i| i.agent_auto_update = false end` in the Vagrantfile.

Then only `up`, `agent update` and "Update now" replace an old agent. A feature that the old agent lacks answers `409` and
says the agent is being updated, or that updates are off and `agent update` does it.

## Rolling back

An update keeps the previous program next to the new one (`wei-agent.previous`). After the swap, the new agent
has to answer a health check within 25 seconds and keep answering for three more. If it does not, the guest puts the
previous program back and starts it, by itself (systemd, OpenRC, no init system, and the Windows service), and the daemon
reports `failed` / `rolled back` with the reason and does not try again for an hour (or until you ask).

## Updates over the network (on by default)

A machine whose Incus agent is unreachable cannot be updated by the daemon through Incus. So guest agents also fetch their
own update from the daemon, over the bridge of the machine.

**What it is.** The daemon listens on port 8470 on the gateway address of each Incus bridge that **it created** (the
bridge it sets up at first start and the private networks it makes). An agent asks that address, from time to time, for a
manifest of the agents the daemon carries, signed with a key that is made for each build. The agent checks the signature
with the public key that was built into it, then the size and hash of the program it downloads, and only then replaces itself
(and rolls back as above if the new program does not answer).

**What a guest can reach.** Only that port, on the gateway of its own bridge: two files (the manifest and its signature)
and the agent programs the manifest lists. Read only, no listing, nothing else of the host, a limit on how often one guest
may ask. A guest can download the agent programs, which are not secret. It cannot make the daemon do anything, and nothing a
guest says is used. A bridge that the daemon did not create is never listened on. The daemon creates no firewall rule: a host
firewall that blocks input from the bridge keeps guests out of this, and the daemon then updates agents through Incus as before.

**What it protects against.** A program that was changed on the way or on the daemon's disk is refused by the agent
(its hash is not the signed one), as is a manifest signed by another key or from an earlier build than the agent's own.
It does not defend against someone who has the daemon's own files (they hold the signing key of the build).

**Turning it off.** `agent.update_over_network: false` in the [daemon's settings](configuration.md); the daemon stops
listening. `GET /server` (`agent_updates`) says whether it listens and where, or why not (for example, the daemon has made
no bridge). A guest that finds nothing there keeps its agent and the daemon's own way updates it.

An agent from a build that had no signing key (a development build) takes no update over the network.
