# Tailscale: the `tailnet` command

Every subcommand of `wei tailnet`, with its options, output and exit status. Read the [overview](tailscale.md) first. To open the **web UI** from your tailnet, which is another matter, see [Through your tailnet](configuration.md#through-your-tailnet).

## The command `tailnet`

```
wei tailnet [status] [name|id ...]
wei tailnet on
wei tailnet off [-f]
wei tailnet enable  [options] [name|id ...]
wei tailnet enable  --all [--env ENV] [--future|--no-future] [options]
wei tailnet disable [-f] [name|id ...]
wei tailnet disable --all [--env ENV] [-f]
wei tailnet disable --future [--env ENV]
wei tailnet key set|remove|status [options]
wei tailnet funnel [status] [name|id ...]
wei tailnet funnel open NAME PUBLIC_PORT [--machine-port N] [--confirm-url ADDRESS]
wei tailnet funnel close NAME PUBLIC_PORT
wei tailnet funnel decline NAME PUBLIC_PORT
```
A machine that is named `key` is shadowed by the subcommand: write `tailnet status key`.


`name|id` are machines, as for every other command: names in the current project, or the IDs that `global-status` shows. With
none given, `enable` and `disable` are about every machine of the project, one by one. Words that are not a subcommand are taken
as machines of `status`: `tailnet web` is `tailnet status web`. The global options (`--machine-readable`, `--no-tty`, `--color`,
`--timestamp`) apply.

**`tailnet on`** turns the feature on in the running daemon, which opens its socket and starts the host program's service (no restart,
nothing to install or enable); it says what is still missing (an auth key). **`tailnet off`** asks first (`-f` does not; with no terminal
it refuses without `-f`), and stops the program: the devices go offline, keep their keys, and the machines stay chosen. Both are
refused with `tailnet_locked` when `tailscale.enabled` in the configuration file settles it. See
[turning it on and off](tailscale-setup.md#turning-it-on-and-off).

**`tailnet status`** with no machine gives the whole picture: whether the feature is on in the daemon, the network's name once a
device has joined, every problem that stops machines from joining (each says what to do), and a line for each member. With machines
named, it shows those, in detail: the state, the addresses, `device` (the name to use, with what was asked for when the network
changed it), the choices and, for a machine that is not up, why. The whole picture also says whether a **host-wide auth key** is kept, which environments have a key **of their own** (never a key), and which environments put the machines added to them later on the tailnet by themselves (the environment's default, below).

```
$ wei tailnet
Tailscale is on; the network is tail1234.ts.net.
Host-wide auth key: kept.
Environments with a key of their own: none.
Environment shop puts machines added or made again later on the tailnet: both ways, names, SSH.

shop/web                     up  100.64.0.7 fd7a:115c:a1e0::7
shop/db                      host program not running
                             device db-shop; both ways, names
                             The host program (wei-tailscale) is not running or can't reach the daemon.
```

**`tailnet enable`** tells you, for each machine, in plain words, what will happen: the device's name, which direction, whether
names work, whether SSH is on, what happens if the machine is made again, and that the keys stay on this computer. Then it asks
`Make it a member? [y/N]`. With no terminal it refuses unless you give `-f`.

| Option | Meaning |
|---|---|
| `--incoming-only` | The machine only answers: devices connect to it, and it starts no connection of its own. Default: both ways. |
| `--dns` / `--no-dns` | Whether the machine looks up the network's names (MagicDNS). Default: on. |
| `--ssh` | Tailscale SSH on port 22, in place of the machine's own sshd. Default: off. |
| `--follow-recreate` | The choice is for the name: a machine made again under it joins without asking again. Default: off. |
| `-f`, `--force` | Do not ask. |
| `--wait` / `--no-wait` | Wait until the machine's device is up, at most a minute (the default), or return at once. |

Enabling a machine that is a member already changes its choices (the body replaces them; an option you leave out is its default)
and does not join it again. A machine that is not made yet is skipped with `The machine isn't created. Moving on...`.

**`tailnet disable`** asks `Take it off the tailnet? Its device is removed from the network and its keys are deleted.` for each
member (`-f` skips that), and says `Taken off the tailnet.` A machine that is not a member is skipped with
`Not a member of the tailnet. Moving on...`.

## Keys of an environment

`tailnet key` keeps the auth key that machines join with: the host-wide one, or that of one environment (`--env`).

```
wei tailnet key set [--env ENV] [--auth-key-file FILE | --auth-key -] [--ephemeral]
wei tailnet key remove [--env ENV]
wei tailnet key status [--env ENV]
```

| Option | Meaning |
|---|---|
| `--env ENV` | The environment's own key. Without it, the host-wide key. |
| `--auth-key-file FILE` | Read the key from the file. |
| `--auth-key -` | Read it from standard input (at most 4096 bytes). |
| `--ephemeral` | The devices of that environment are ephemeral. Needs `--env`. |

With neither option, and a terminal, it prompts `Auth key (not shown): ` and does not echo. **The key is never an argument:** any
value other than `-` for `--auth-key` is refused, without repeating it, because an argument is visible in the process list and the
shell's history. It is not shown in the output, with `--machine-readable` either. `key set` for an environment needs the host
program running (it says so when not: nothing is kept). `key status` shows whether the host-wide key and each environment's key
are kept, and the tailnet an environment is on; it never shows a key. `key remove` asks nothing: machines on the tailnet keep their own
keys. See [setting it up](tailscale-setup.md#the-host-program-and-its-files) for what happens to the key.

**`tailnet enable --all`** puts every machine of one environment on the tailnet with one set of settings, in one request (`--env` names the environment; without it, the project's). It asks once, saying what will happen to each machine, and `-f` does not ask. Names are not given with `--all`. It prints a line for each machine; a machine that can't be done (one that is not made yet) is listed with the reason, the others are done, and the exit status is 1. A stopped machine is a member that joins when it runs. The options are the same as for one machine (`--incoming-only`, `--dns`/`--no-dns`, `--ssh`, `--follow-recreate`).

**`--future`** also makes the settings the environment's **default**: a machine that is made, or made again under its name, in that environment joins by itself within a few seconds with those settings (the daemon keeps it; it is not in the Vagrantfile). A machine that you take off by hand is not put back. `--no-future` (the default) ends a default that the environment has. **`tailnet disable --future`** ends only the default and leaves the machines. **`tailnet disable --all`** asks first, takes every member of the environment off and ends the default.

## Funnel

`tailnet funnel` is for [Tailscale Funnel](tailscale.md#funnel): a port of a machine made **public on the internet**. A machine named
`funnel` is shadowed by the subcommand.

| Command | What it does |
|---|---|
| `tailnet funnel [status] [name ...]` | Lists what is public (`PUBLIC  https://web-shop.tail1234.ts.net -> port 8080  up`) and what Vagrantfiles ask for (`asks   public port 443 -> port 8080  waiting for you`, `declined`, `needs the machine to be a member of the tailnet first`, or `this daemon does not allow Funnel`). With names, only those machines. |
| `tailnet funnel open NAME PUBLIC_PORT` | Opens a rule. `PUBLIC_PORT` is 443, 8443 or 10000. `--machine-port N` (`-p`) is the machine's port it leads to; it may be left out when the machine's Vagrantfile asks for that public port. It prints the address, says *Anyone on the internet can reach this service. Nothing on this computer or in the tailnet's rules asks them who they are.* and asks you to **type the address**. A wrong answer opens nothing (exit status 1). |
| `tailnet funnel close NAME PUBLIC_PORT` | Closes a rule. Asks nothing (making less public needs no confirmation), and is harmless when nothing is open. |
| `tailnet funnel decline NAME PUBLIC_PORT` | Says no to what the machine's Vagrantfile asks for on that public port. The ask stays listed as declined until the Vagrantfile asks for something else. |

**`-f` does not skip the typed address**, and is refused with a message that says so. A script gives the address with
`--confirm-url ADDRESS`: it is sent as it is and the daemon compares it with the address it computed (case and one last `/` do not
matter), so a script has to know the address and cannot open "whatever the machine is called". Without a terminal and without
`--confirm-url` the command refuses and opens nothing. The address is not known before the machine's device is up
(`tailnet status NAME` says): the command says so and opens nothing.

`status` of a machine that is public says `PUBLIC on the internet: https://...` under its line, and `tailnet status` lists the rules
under the machine. With `--machine-readable`, `status` has `tailnet-public` (`true` or `false`) for each machine when the feature is
on, and `tailnet funnel` has, per machine, `funnel-PORT-state`, `funnel-PORT-machine-port`, `funnel-PORT-url`, `funnel-PORT-message` and
`funnel-PORT-source` for a rule, and `funnel-ask-PORT-state` and `funnel-ask-PORT-machine-port` for an ask.

**Exit status.** 0 when everything asked was done. 1 when anything was refused, declined, failed, or when there is no terminal
and no `-f`. A usage mistake (an unknown option) is reported by the parser as for every command.

**Other commands.** `status` of a machine that is a member has a line `Tailnet: web is a member as 100.64.0.7 (up).`

**`--machine-readable`** writes records `time,target,type,data` (the format of the other commands). For `tailnet status`:

| Type | Data |
|---|---|
| `tailnet-configured` | `true` or `false` (the feature is on in the daemon) |
| `tailnet-program` | `true` or `false` (the host program is connected) |
| `tailnet-problem` | one problem, in words (once for each) |
| `tailnet-host-key` | `true` or `false` (the host-wide auth key is kept) |
| `tailnet-env-key` | for an environment that has a key of its own: `true`; also `tailnet-env-key-held`, `tailnet-env-key-ephemeral`, `tailnet-env-tailnet`; target is the environment |
| `tailnet-default` | the environment's default for later machines, in words; target is the environment |
| `tailnet-error` | why one machine of `enable --all` was not done; target is `environment/machine` |
| `tailnet-state` | the machine's state (see [the states](tailscale-machines.md#what-a-person-sees-the-states)); target is `environment/machine` |
| `tailnet-enabled` | `true` or `false` |
| `tailnet-key`, `tailnet-network` | which key the machine joined with (`environment` or `host`), and the name of its tailnet |
| `tailnet-node`, `tailnet-assigned` | the name asked for, and the name the network gave |
| `tailnet-ip4`, `tailnet-ip6` | the addresses, once there are any |
| `tailnet-choices` | `both ways` or `incoming only`, then `names`, `SSH`, `follows re-creation` as chosen |
| `tailnet-message` | what is wrong or being waited for |

---

Other pages: [overview](tailscale.md), [setting it up](tailscale-setup.md), [machines on the network](tailscale-machines.md), [SSH and SFTP](tailscale-ssh.md), [from the web UI](tailscale-web.md), [the `tailnet` command](tailscale-cli.md), [the API](tailscale-api.md), [troubleshooting, limits and security](tailscale-troubleshooting.md).
