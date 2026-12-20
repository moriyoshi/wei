# SSH agent forwarding

A program in a machine (`git push`, `ssh`, `ssh-keygen -Y sign`, a deploy script) can use the keys of an SSH agent on your computer
without the keys ever being copied into the machine. The guest agent makes a socket in the machine, the daemon on the host
stands between it and your real agent, and the daemon decides: which keys the machine sees, which signatures it gets, and
whether you are asked first. The machine never reaches your agent itself, and it never sees the private keys, only signatures.

It is **off** unless you turn it on for a machine. When it is on, the default is the careful one: **you confirm every
signature**, and the machine sees every key your agent holds, without the comments you gave them.

## Turning it on

In the Vagrantfile:

```ruby
Vagrant.configure("2") do |config|
  config.vm.box = "images:debian/13/cloud"
  config.ssh.forward_agent = true            # the machine gets an agent socket
  config.vm.provider :incus do |i|
    # optional: say what may be done with it
    i.ssh_agent = {
      keys: ["SHA256:Xm3...43 characters"],  # only these keys (as `ssh-add -l` prints them); default: every key
      hosts: ["github.com"],                 # sign only for logins to these hosts; default: any host
      confirm: :each,                        # :each (the default): you decide each signature; :never: no questions
      source: :any,                          # :any (the default), :cli or :daemon: see "Which agent"
    }
  end
end
```

Through the API a machine's spec has `ssh: {forward_agent: true, agent: {...}}` (the same four words), and a machine can be
launched with `forward_agent` and `ssh_agent`. `wei ssh-agent` shows and changes the policy of running machines, and
so does the web UI's machine page ([in the web UI](#in-the-web-ui)); its launch dialog has **Forward my SSH agent**.

A program finds the agent the usual way: the `SSH_AUTH_SOCK` of its shell. Every shell the daemon opens in the machine has one:
`wei ssh` (and `wei ssh -c`), the web terminal, a terminal of an MCP client, and the scripts of the shell provisioners. Each session gets
a socket of its own, `/run/wei-agent-ssh/<id>/agent.sock`, in a folder only its user can enter, with mode `0600`; it is removed
when the session ends. A program of another user in the machine can't use it. A machine without `forward_agent` has no
socket, and `SSH_AUTH_SOCK` is not set.

An isolated machine ([egress.md](egress.md)) works the same: the agent is not a network, it rides on the channel that Incus gives every machine.

## Which agent

There are two agents it can talk to.

- **Your command line's own agent.** `wei ssh` and `wei ssh -c` offer the `SSH_AUTH_SOCK` of the shell you run them in, for the
  session they open and only while it lives (what `ssh -A` does). The daemon never sees your socket path, only requests that
  come through the command line. A real `ssh -A` through `wei ssh-config` keeps working as before.
- **The daemon's agent.** The daemon can be told one agent of the host to use for every session of every machine that has
  it turned on, web terminals and provisioners included, since those have no command line behind them. Set `ssh_agent.socket` (a path) or
  `ssh_agent.command` (a program that speaks the agent protocol on its standard input and output) in the daemon's
  configuration ([configuration.md](configuration.md#ssh-agent)). The daemon never reads its own `SSH_AUTH_SOCK`: it uses
  what you wrote, so a daemon started by a service manager does not pick up an agent by accident. Without it, only sessions
  opened by the command line have an agent.

`source` says which one a machine may use: `any` (the command line's agent for a session it opened, else the daemon's),
`cli` or `daemon`.

## Web terminals and provisioners

A web terminal, a terminal of an MCP client and the scripts of the shell provisioners have no command line behind them, so they have no agent of
their own to offer. They get an agent socket only from **the daemon's agent**: `ssh_agent.socket` or `ssh_agent.command`
([configuration.md](configuration.md#ssh-agent)). With neither set, a machine that has forwarding on starts those shells **without**
`SSH_AUTH_SOCK`, and says why instead of leaving you to guess:

- the **SSH agent** section of the machine's Settings tab says "Web terminals and provisioners get no agent: the daemon has none", and what to
  set;
- the Overview's **SSH agent** row has a word beside **On**: *No agent for web terminals* (*Agent not answering* when the daemon has an agent that
  fails, *Only for wei ssh* when the machine's source is `cli`);
- the machine's web terminal shows one line above the screen, with a link to the section; **Dismiss** hides it for that machine, in that tab;
- `wei ssh-agent status` prints the same under the machine, and the API's `last_session` (`GET .../ssh-agent`) is where they all read it: whether
  the last session got a socket, and if not, why (`no_agent`, `no_lease`, `no_daemon_agent`, or `machine_failed` with the machine's reason), or
  that the socket is there and the agent behind it does not answer (`agent_down`, with what the agent's program or socket said).

To give them an agent: name one in the daemon's configuration (a socket, or a program that speaks the agent protocol on its standard input and
output), or use `wei ssh` from a shell that has an agent, which offers that agent to the session it opens. The WSL distribution may set one up for
you ([below](#windows-and-wsl)). A change of the daemon's configuration is seen by shells started afterwards, not by those that are open.

## What the machine may ask

The machine gets a view of the agent, not the agent. It may list keys and ask for signatures; **everything else is refused**: adding a
key, removing one, removing all, locking, unlocking, smart cards and extensions. A request that is too big, or not well formed, closes the connection. The
agent behind keeps exactly what it had.

- **Keys.** With `keys`, only those keys are listed, and a request to sign with another is refused. The comments of your keys
  (often a name or an email address) are never sent to the machine.
- **Hosts.** With `hosts`, a signature is made only for a login to one of those hosts: the client says which host key it talks to
  (`session-bind@openssh.com`, which OpenSSH sends since 8.9), and the daemon checks the host's key against your `known_hosts`. A
  client that does not say, signs nothing. Names are looked up when you set the policy (by the command line in your own `known_hosts` and `/etc/ssh/ssh_known_hosts`, by the
  daemon in `ssh_agent.known_hosts`); a name that is not there is an error, never "any host". A host can also be given as `name SHA256:...`. Signed
  messages (`ssh-keygen -Y sign`, Git commit signing) are not logins and are not allowed by `hosts`.
- **Confirmation.** With `confirm: each` a signature waits until you decide. See below.

`confirm: never` with no `keys` and no `hosts` lets every program in the machine, whoever's it is, sign with every key you
have, without asking. `wei ssh-agent set` asks "Continue?" before it does that (`--yes` means it). That is a choice for a machine you trust as you trust your own
shell. Even then the machine can't take the keys with it.

## Deciding

A signature that needs you becomes a **pending request**: the machine, the key (with your comment, which the machine does not
see), what it is for (a login to a host, with the host's key's fingerprint and the host names that your `known_hosts` has for it; a signed message in a
namespace such as `git`; or something else, with the digest of the data), and which program in the machine asked. The program waits for
up to `ssh_agent.confirm_seconds` (60 by default); after that it gets a failed signature.

```
$ wei ssh-agent pending
sa_8f2c1d09a3e47b10 myenv/lab  login to github.com as git [waiting]
                    with key SHA256:Xm3... (work laptop)
                    asked by ssh (pid 4121), as the machine reports
$ wei ssh-agent allow sa_8f2c1d09a3e47b10                   # this once
$ wei ssh-agent allow sa_8f2c1d09a3e47b10 --minutes 15      # and the same kind of thing for 15 minutes
$ wei ssh-agent deny sa_8f2c1d09a3e47b10
```

`pending -w` goes on listing new requests. "For some minutes" covers the same key for logins to the same host, or for signed messages in the same
namespace; a request that is neither (the data is something else) can be allowed once only. The daemon caps the minutes (`ssh_agent.max_grant_minutes`, 60 by default). The same answer again is
accepted; a different one for a request already decided is refused (409). A machine that is denied or ignored again and again is muted for ten minutes, and
at most eight different requests per machine wait at once.

Only a person decides: the web session or the daemon's Unix socket. An MCP token can't, and neither can the machine. The commands refuse to run through a plain-`http` address of another computer.

## In the web UI

The web UI has all three: the questions, the policy and the launch dialog.

**The questions.** A request that needs you opens a card in the **Requests from machines** tray at the bottom right of the page (above the
tray of [network access requests](egress.md) when that one is open too). The top bar has a shield with the number of requests that wait;
it is there only while something waits, and the page's title starts with the count (`(1) Overview - wei`). A card says which machine wants
to do what (`web (shop) wants to log in to github.com as git`), the key (its type, a short form of its fingerprint, and your comment), how many
times it asked and how long ago the first was, and how long it waits (`waits 0:48 more`). The program and the user are what the machine says
of itself: the card marks them so, and they are shown as plain text, cut short. Three buttons answer: **Allow once**, **Allow for 15 minutes**
(the arrow beside it opens the other lengths, up to the daemon's `ssh_agent.max_grant_minutes`) and **Deny**. A request that is not a login or a
signed message has only **Allow once**, and says why. Every window shows the same cards; an answer in one takes the card away in all, and
the one who answers second is told what was decided. The tray does not take the keyboard focus, one line is read out for each new request, and **Esc**
collapses it; the shield opens it again. A checkbox of the Network tab (*notify you of a new request while the tab is hidden*) covers these too.

**The policy.** The machine's **Settings** tab has an **SSH agent** section; the Overview has a row that says whether forwarding is on, whether web terminals get an agent, how many signatures wait for this machine, and a **Settings** link to the section. The switch is "Forward my SSH agent into this machine"; the line beside it
says whose setting it is (*From the Vagrantfile*, *Set by a person*, *Not set by anyone*), with **Use the Vagrantfile's** to go back
(`wei ssh-agent reset`). Under it: whether the machine may ask for **each signature** or **never** (no questions; with every key and every
host, the page asks once more before it switches forwarding on with it, or saves it while on), **every key** your agent has or **only these keys** (fingerprints, one on each line, as
`ssh-add -l` prints them), **any host** or **only these hosts** (a name that your `known_hosts` has, or a name with a fingerprint or a key), and **which
agent** ([above](#which-agent)). Under the hosts the page lists what each line resolved to; a name no `known_hosts` file of the
daemon has is refused at that line. Nothing is saved until **Save policy**, and the switch saves the form as it stands. The section also tells how many
sessions are open and what was asked, signed and refused, **Allowed for a while** (the grants in force, read from the log) and the last
requests. The API has no list of grants and no way to end one: **a change of the policy, switching it off, or the machine stopping ends
them all**, and the section says so instead of showing a button. It says too when the daemon has the feature off (`ssh_agent.enabled`) or
has no agent of its own where the policy needs one (the lines of [Web terminals and provisioners](#web-terminals-and-provisioners)). Over plain `http` from another computer the page does not decide any of it.

![The SSH agent section of the machine db: the switch on, from the Vagrantfile, the policy form (ask for each signature, every key, only logins to github.com), the counters, the grants that are allowed for a while and a folded Recent activity.](images/web-ui/machine-ssh-agent.png)

*The SSH agent section of a machine.*

**The launch dialog.** Under **SSH agent**, **Forward my SSH agent** gives the new machine the daemon's defaults: you are asked for each
signature. Change it afterwards in the SSH agent section of the machine's Settings tab. It is off when the daemon has forwarding turned off.

## Your own policy and the Vagrantfile's

The Vagrantfile says what a machine starts with. What you set with `wei ssh-agent set` (or the API's `PUT`) is yours, and it wins until you
`reset` it, even when the Vagrantfile changes. You can also turn forwarding off for a machine whatever the Vagrantfile says (`set --off`).

```
wei ssh-agent                              # the machines, whose policy it is, and what waits for you
wei ssh-agent set lab --key SHA256:Xm3... --host github.com
wei ssh-agent set lab --confirm never --yes
wei ssh-agent set lab --off
wei ssh-agent reset lab
wei ssh-agent log -n 20                    # the last requests, questions and decisions
```

`--env NAME` picks another environment than the project's. The log never contains signatures, signed data or key comments: the key's
fingerprint, what it was for and what became of it.

**Destroying a machine forgets your policy for it**, the questions that waited for you and the machine's sockets: a machine made again under
the name has the Vagrantfile's policy (applied at the next `up`) and nothing you set before, so a key you allowed for the old machine is not
allowed for the new one. The Vagrantfile's own policy is not forgotten, because the environment's Vagrantfile is still there. Removing the
environment forgets all of it. `halt`, `reload`, `suspend` and re-provisioning keep your policy.

A policy that can't be applied is closed, not opened: a host that can't be resolved leaves the machine unable to sign for any host until it is fixed, and the command says so.

## What it does not do

- It can't stop a program in the machine that you allowed (or that `confirm: never` lets) from using the access the key gives
  while the session lasts. That is what forwarding is. The question shows the host and the user the machine says it is
  logging in as, not why.
- It does not protect the keys from your own account on the host: whoever can talk to your agent can sign with it.
- A guest can say anything about itself: the program name and process id in a question are the machine's own word.
- It needs a Linux machine with a current guest agent ([guest-agent.md](guest-agent.md)). A Windows machine gets no socket (the pipe it would need is not built yet), and the machine's agent forwarding status says why.
- `SSH_AUTH_SOCK` of a shell that was already open is not changed when you turn forwarding on; open a new one.

## Windows and WSL

**In the WSL distribution** the daemon's agent is the **OpenSSH Authentication Agent of Windows**, with nothing for you to set up: web terminals,
MCP terminals and provisioners of a machine that has forwarding on use the keys that you added to it with `ssh-add` in Windows. How it works is in
[install-wsl.md](install-wsl.md#your-windows-ssh-keys). When it does not work, the **SSH agent** section of the machine's Settings tab and
`wei ssh-agent status` say why, in the words of the Windows side: the service is not running or is disabled. In Windows, set the
"OpenSSH Authentication Agent" service to Manual or Automatic in Services, start it, and run `ssh-add` for your keys (in PowerShell, `ssh-add -l` lists what it holds).
The change is seen at once, with no restart of anything. The signature questions and the machine's policy work as for any agent.

Only a distribution made from the image gets this. A distribution that you made earlier has its own `/etc/wei/config.yaml`, which is never changed
for you; it also lacks the relay program, so for it, reinstall from a new image.

The command line on Windows has no relay yet: `wei ssh` still runs `ssh` without `-A` for a machine the daemon manages. For a daemon that is not in the
image of this project, `ssh_agent.command` can name any program that connects the agent protocol on its standard input and output to an
agent.
