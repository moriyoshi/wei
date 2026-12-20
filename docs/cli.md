# The command line: `wei`

`wei` is a Vagrant-compatible command line. If you know Vagrant you
can use it without reading this page: it has the same commands, options,
argument rules, confirmations and exit codes, and prints similar output. This
page says where it differs, and how it decides what Vagrant leaves open.

It reads the `Vagrantfile` (with a Ruby that is built into the program), turns it
into a specification, and has the daemon (`weid`) do the work through
its API. The daemon never runs Ruby. Link the program as `vagrant` if you like: its
messages show the name it was started as.

```sh
wei init          # writes a Vagrantfile
wei up            # creates, starts and provisions the machines
wei ssh           # a shell in the machine
wei destroy -f
```

You must be in the `incus-admin` group (the daemon's socket is `root:incus-admin`,
mode 0660). No Ruby needs to be installed: the program reads the Vagrantfile with
its own (see [Reading the Vagrantfile](#reading-the-vagrantfile)).

## Commands

*Same* means the same as Vagrant for the options listed. *Differs* is explained
under the table or in the sections below.

| Command | Options | |
|---|---|---|
| `up [name\|id]` | `--[no-]provision`, `--provision-with a,b`, `--[no-]destroy-on-error`, `--[no-]parallel`, `--provider` | Same. `--no-destroy-on-error` keeps a machine that failed to start; by default one that **this command created** and that didn't start is destroyed. A machine whose provisioner failed is kept. `--install-provider` is accepted and does nothing. |
| `halt [name\|id]` | `-f`/`--force` | Same: `-f` cuts the power. |
| `reload [name\|id]` | `--[no-]provision`, `--provision-with` | Same: applies the Vagrantfile, then restarts. |
| `suspend [name\|id]` | `-a`/`--all-global` | Same. See [suspend](vagrant-compat.md#different). |
| `resume [name\|id]` | `--[no-]provision`, `--provision-with` | Same. |
| `destroy [name\|id]` | `-f`, `-g`/`--graceful`, `--[no-]parallel` | Same. Asks `y/N` per machine; with no terminal it refuses unless `-f`. `-g` shuts down cleanly first; otherwise the power is cut. |
| `provision [name\|id]` | `--provision-with` | Same: runs every provisioner that isn't `run: never` (also the `run: once` ones, as Vagrant does). |
| `status [name\|id]` | `--machine-readable` | Same. A Windows machine on an evaluation edition has a line *Windows: evaluation, N days left* ([windows.md](windows.md#evaluation-and-buying-a-license)). |
| `global-status` | `--prune`, `--machine-readable` | Same. Lists the machines of every project; IDs work as machine names in every command. `--prune` forgets projects whose folder is gone and that have no machines. Environments made by the web UI from a box show *launched from BOX* and are never forgotten by `--prune`. |
| `ssh [name\|id]` | `-c COMMAND`, `-p`/`--plain`, `-t`/`--tty`, `-- ssh args` | Same, with one addition: a machine without an SSH server (`images:` cloud images) gets the API terminal; see [ssh](#ssh-and-the-api-terminal). |
| `ssh-config [name\|id]` | `--host NAME`, `--machine-readable` | Same. |
| `agent status\|update [name\|id ...]` | `update`: `--force` | **Extra.** `status` (the default) says for each machine the agent's version and where its update stands; `update` replaces the agent now. A Windows machine with a terminal open is refused unless `--force`. See [guest-agent.md](guest-agent.md). |
| `password [name\|id]` | `--reset` | Beyond Vagrant. The password of the user that a Windows machine signs in on its console, for when the screen locks: on a terminal the user and the password, piped only the password; not with `--machine-readable`. `--reset` makes a new one and takes the account back after the password was changed in the machine (it prints nothing secret). See [windows.md](windows.md#console-sign-in). |
| `upload source [dest] [name\|id]` | `-c`, `-C` (no effect) | Same, `-t`/`--temporary` isn't supported. A folder is copied as with `cp -r`; `dir/` copies its contents. |
| `port [name\|id]` | `--guest PORT`, `--machine-readable` | Same. |
| `snapshot save\|restore\|list\|delete\|push\|pop` | `save -f`, `restore --[no-]provision --[no-]start`, `pop --[no-]delete`, others as Vagrant | Same. With a machine name they act on that machine; **without one on the whole environment**, at one moment ([environment snapshots](vagrant-compat.md)). `push` makes `push_<time>_<3 hex>`. |
| `observe telemetry\|traces\|metrics [name]` | `telemetry`: `--on`, `--off`, `--forget`. `traces`: `--trace ID`, `-s SERVICE`, `--name TEXT`, `--errors`, `--min-duration`, `--since`, `--until`, `-n N`, `--json`. `metrics`: `--name METRIC`, `--since`, `--until`, `--step`, `-l KEY=VALUE`, `--json` | Beyond Vagrant. What applications in a machine sent over OpenTelemetry and the daemon kept; `telemetry` shows or changes whether the machine takes it (off until then). `observe logs` takes `--trace ID` and `--source journal\|otlp`. See [telemetry.md](telemetry.md). |
| `observe logs\|status [name]` | `logs`: `-f`, `-n N`, `--since`, `--until`, `-g TEXT`, `-s LEVEL`, `-u UNIT`, `--boot ID`, `--json`, `--on`, `--off`, `--forget`, `--from-start`, `--delete`, `--force` | Beyond Vagrant. What a machine wrote to its journal and the daemon kept, with a live follow; `--on` and `--off` turn it on and off for the machine (off until then). `status` says for each machine whether it is on, from where (`project`, `person`, `default`), how it goes, and what the store holds. See [logs.md](logs.md). |
| `box add\|list\|remove\|outdated\|prune\|update` | see [boxes](#boxes) | Differs. |
| `box create --iso FILE` | a Windows box from an installation ISO, see [windows-box-from-iso.md](windows-box-from-iso.md) | Ours. |
| `package` | `--output NAME` | Differs: no file; see [package](#package). |
| `init [name [url]]` | `-f`, `-m`, `-o FILE`, `--box-version` | Same. Writes a Vagrantfile with an `incus` provider block. `--template` isn't supported. |
| `validate` | | Same: evaluates and maps the Vagrantfile and sends nothing. |
| `version`, `help [command]`, `-v`, `-h` | `--machine-readable` for `version` | Same. `help box add` and `box add -h` print the same text. |
| `ui` | as `weid ui` (`ui -h` lists them) | Prints a one-time link to the web UI and opens it ([install.md](install.md#opening-the-link-in-a-browser)). `--url`, `--public-url`, `--ttl`, `--list-public-urls` and `--remove-public-url` are for reaching it at another address ([web-ui.md](web-ui.md#from-another-computer)). The daemon's `weid ui` does the same. |
| `mcp` | `[--socket PATH]`, `token create\|list\|revoke` | With no further word, the MCP server that AI clients such as Claude Code start (MCP on standard input and output; the command writes nothing else to standard output). `mcp token create --environment NAME ...`, `mcp token list` and `mcp token revoke ID` manage the tokens for the daemon's `/mcp` endpoint. `mcp -h` shows the options, and [mcp.md](mcp.md) explains all of it. Only this program has the command; the daemon has none. |
| `tailnet` | `status`, `on`, `off [-f]`, `enable`, `disable`, each `[name\|id ...]`; `enable`: `--incoming-only`, `--[no-]dns`, `--ssh`, `--follow-recreate`, `-f`, `--[no-]wait` | **Extra.** Makes machines devices of your Tailscale network, or takes them off. `tailnet on` turns the feature on (the daemon starts the host program in the package); [tailscale.md](tailscale.md) says what it does and [tailscale-cli.md](tailscale-cli.md) has every option. Asks once per machine; with no terminal it refuses unless `-f`. |
| `operation [ID]` | `--cancel` | **Extra.** Without an ID lists recent operations; with one, replays its output and follows it. |
| `completion bash\|zsh` | | **Extra.** Prints a completion script: commands, subcommands (`box add`) and options, including the `--no-` forms. |
| `plugin`, `cloud`, `login`, `share`, `rdp`, `winrm`, `winrm-config`, `powershell`, `serve`, `push` | | **Not supported.** One sentence on stderr, exit status 1. |

Global options (before or after the command): `--[no-]color`,
`--machine-readable`, `--no-tty`, `--timestamp`, `-h`, `-v`. `--debug` is accepted
and does nothing. Options may stand among the arguments (`destroy web -f db`), and `--`
ends them: for `ssh`, what follows goes to `ssh` as it is. `ui` and `mcp` take
every word after their name as their own.

### Help and mistakes

`COMMAND -h` (or `help COMMAND`) prints the command's usage, its arguments and its options to
standard output and exits `0`. `wei -h` lists the commands in two groups, and
names the Vagrant commands that aren't available. A mistake of the command line
(an unknown command or option, a missing value, the wrong number of arguments) prints the
usage of the command and then `wei: error: MESSAGE` on standard error, and exits `1`;
the message names the option or word at fault. An option that Vagrant has and this program
can't honour (for example `package --base`, `box add --insecure`, `init --template`) is refused
by name, with the reason.

Machine arguments are names, `/regular expressions/` (matched against the
names), or the IDs of `global-status` (a prefix of three or more characters is
enough; a name wins over an ID). Commands that need one machine (`ssh`, `port`,
`package`, `upload`) take the primary machine, or the only one, or else say that
a name is needed. `up` without names starts the machines that don't say
`autostart: false`; other commands take every machine.

An ID works from any folder and without a Vagrantfile, using the configuration
the daemon already holds. Then triggers and Ansible on the host (which are in the
Vagrantfile) don't run, and the CLI says so.

### Environment variables

| Variable | |
|---|---|
| `VAGRANT_CWD` | Where to look for the Vagrantfile. |
| `VAGRANT_VAGRANTFILE` | The Vagrantfile's name. It is also searched for in the folders above. |
| `VAGRANT_DEFAULT_PROVIDER` | `incus` is accepted; another value gives a warning and `incus` is used. |
| `VAGRANT_LOG` | Ignored. |
| `NO_COLOR`, `VAGRANT_NO_COLOR`, `VAGRANT_FORCE_COLOR` | Colour only on a terminal, unless forced. |
| `WEI_SOCKET` | The daemon's socket (default `/run/wei/api.socket`). |
| `WEI_RUBY` | Which Ruby reads the Vagrantfile: unset or `builtin`, `host`, or the path of a Ruby. See [Which Ruby](#which-ruby). |

### Exit codes

`0` success; `1` any failure, including a declined `destroy`, a Ctrl-C and a
command without a name; `ssh -c` returns the remote command's status; a trigger
with `abort` returns its status. `-h` exits `0`; running with no command prints
the help and exits `1`.

## Reading the Vagrantfile

Ruby evaluates the Vagrantfile and only reports what it says; all decisions are
made by the CLI.

- **Problems** are settings the CLI can't honour (`public_network`, an unknown
  provisioner, an option it doesn't know...). Every command that sends the
  specification stops before anything is changed, and lists *all* problems with
  `file:line`.
- **Warnings** are settings that are accepted but have no effect. They go to
  stderr, once per run.
- Commands that don't need the Vagrantfile (`status`, `halt`, `ssh`,
  `destroy` of what exists, and commands by ID) keep working when it is broken or
  has problems, with a warning that they go on with what the daemon knows.
- A Vagrantfile that raises an error or has a syntax error is reported with its
  file, line and the frames in your own files.
- The Vagrantfile's own `puts` goes to stdout, except for commands whose output is data
  (`ssh-config`, `ssh`, `port`, `status`, `global-status`, `box`, `version`) and
  with `--machine-readable`, where it goes to stderr.
- `config.vagrant.sensitive` and `sensitive: true` provisioners: their values
  are never printed, not in output, errors, debug text or `ssh-config`; they
  appear as `***`.
- `config.vagrant.plugins` are not installed; a warning says so. `Vagrant.has_plugin?`
  is always false.
- The `incus` provider block: `type` (`"container"` or `"vm"`), `cpus`,
  `memory` (MiB, or text such as `"2GB"`), `disk` (GiB, or text), `config` (a
  hash of Incus instance options). If there is no `incus` block, `cpus` and
  `memory` of the provider blocks of other providers (`virtualbox`, ...) are
  used, because the same numbers mean the same thing; their other settings give a
  warning. `incus` wins where both set a value.

### Environments

The daemon knows a project as an *environment*. The CLI keeps the name in
`.wei/environment.json` next to the Vagrantfile (not in
`.vagrant/`), with a `.gitignore` of its own that keeps the folder out of Git.
The folder is `0700`: it holds the machines' private SSH keys (each in a `0600`
file).

The name is the folder's name and six random hex digits, unique and valid for
the API. The CLI never takes over another folder's environment:

- **A copy of a project folder** (the record is copied with it, but the
  daemon has the environment under the original's path, and the original still
  names it) gets a *new* environment, with a note.
- **A moved folder** (the original path no longer has that record) keeps its
  environment; the next specification sent updates its path.
- **A deleted record** is found again by the folder's path.

### Owner

Synced files get the user and group IDs of the **project folder's owner**. If
root owns it, which is what `/mnt/c` looks like in WSL whoever you are, the
CLI takes `SUDO_UID` and `SUDO_GID` when it was started with `sudo`; otherwise
the user it runs as, if that isn't root; only a real root with no one behind it
keeps root, and the daemon says so when it makes the folders available.

### Which Ruby

The program has a small Ruby inside it (mruby 4.1), so a Vagrantfile is read on a computer without Ruby, on Windows and
in the WSL image too. It has no network, no sub-processes except the commands the
Vagrantfile itself runs, and it can't use more than 512 MiB. `WEI_RUBY`
chooses:

| Value | Meaning |
|---|---|
| unset or `builtin` | The built-in Ruby; the computer's Ruby (2.7 or newer) only when the Vagrantfile needs something that the built-in Ruby lacks (below). |
| `host` | Always the `ruby` in `PATH`. The same result as the built-in one, for everything that both have. |
| a path | Always that Ruby. |

**When it uses the computer's Ruby anyway.** If the Vagrantfile uses a library or
gem that the built-in Ruby doesn't have (`nokogiri`, `net/http`...), a method or
constant of Ruby's core that mruby lacks, a syntax that mruby can't read, or a
seeded random number generator (`srand(1)`: Ruby's numbers for a seed differ), the
program starts again with the computer's Ruby, if there is one, and nothing is shown
twice: the Vagrantfile's output is held back until it is known which Ruby runs it.
That is only possible while the Vagrantfile has not yet run a command (`system`,
backticks...), written a file, or read its input. After that, or with no Ruby installed, it
stops and says what is missing:

```
The Vagrantfile can't be read by the built-in Ruby:
  Vagrantfile: the Vagrantfile needs more than the built-in Ruby has: Marshal. Install Ruby
  2.7 or newer (for example `sudo apt install ruby`) and the computer's Ruby is used for
  this Vagrantfile, or set WEI_RUBY=host to always use it.
```

A plain mistake in the Vagrantfile (a typo, a missing file, a wrong argument) gives
the same error as with Ruby: file, line, message and the frames in your own files.

**What the built-in Ruby has.** Ruby's core classes (String, Integer, Float, Array,
Hash, Range, Regexp, Time, Struct, Set, Comparable, Enumerable and the others; `format`
and `Float#round` as CRuby does them, Unicode strings by character), `File`, `Dir`,
`ENV`, `Process`, `Kernel#system` and backticks, and from the standard library:
`yaml` (Psych's rules: `YAML.load` is safe, aliases need `aliases: true`), `json`,
`erb`, `fileutils`, `pathname`, `tmpdir`, `tempfile`, `securerandom`, `digest`, `base64`,
`shellwords`, `ostruct`, `ipaddr`, `open3`, `stringio`, `forwardable`, `singleton`, `delegate`,
`logger`, `benchmark`, `timeout`, `monitor`, `etc`, `socket` (`gethostname`), `uri`, `time`
and `date` (the common parts), `set`, `rbconfig`.

**Where it differs from Ruby.** For everything else the results were compared with Ruby 2.7 to 4.0
on the same programs, and only these differ:

- A binary string and a UTF-8 string with the same bytes compare equal; `encode` to
  UTF-16, UTF-32, ISO-8859-1 and ASCII works, but the result is labelled binary (its
  bytes are right); other encodings need the computer's Ruby.
- `$~` and `$1` after `case`/`when` on a regular expression, or `grep` with a block, are
  not set: such a Vagrantfile uses the computer's Ruby. So does
  `/(?<name>..)/ =~ string` that makes the local variable `name`, `\p{Han}`-style regular
  expression classes, and atomic groups.
- Pattern matching (`case`/`in`, `=>` and `in`) works as in Ruby for value, array, find and hash
  patterns, `**nil`, `**rest`, `|`, pins, guards, `deconstruct` and `deconstruct_keys` of your own
  classes and of Struct and Data, and the messages of `NoMatchingPatternError` and
  `NoMatchingPatternKeyError`. It was compared with Ruby on thousands of generated patterns.
- What the compiler can't read or generate (a flip-flop `if (a)..(b)`, `BEGIN { }`,
  `alias $new $old`, `A::B ||= 1`, `defined?` of a call with a receiver such as
  `defined?(String.new)`, the arity or parameters of a method with keyword arguments) uses the
  computer's Ruby; so does anything that asks whether Ruby's own method or constant exists
  (`respond_to?`, `method_defined?`, `const_defined?`, `method`, `instance_method`) and gets
  "no" where Ruby says "yes" (`Module#refine`, `using`, `private_class_method`,
  `private_constant`, `Hash#compare_by_identity`, `Ractor`, `ObjectSpace::WeakMap`,
  `Float#rationalize`, `String#to_r`...).
- Smaller differences that are not detected (a Vagrantfile that depends on them gives another
  result with `WEI_RUBY=host`): `private` (without arguments) before `attr_reader`
  doesn't make the reader private; adding a key to a Hash while iterating over it isn't an
  error; a Range and a Set aren't frozen; `Array#pack` returns a UTF-8 string, not a binary
  one; `Kernel` functions such as `puts` are public methods of every object; an object's
  `coerce` and `to_str` are not used by `3 + obj` and `'a' + obj` (a `TypeError`; `to_ary` is
  used by multiple assignment and block parameters); `prepend` of a module that the class
  already includes is not done; `$!` is put back when a `begin` ends or a `return` leaves a
  `rescue` clause, but not for `break` or `next` out of one; an exception raised inside a
  `rescue` has `cause` set, also one that Ruby raises itself, but only while `$!` is set.
- IPAddr is the library's documented interface (new, to_s, to_range, include?, succ, `|`, `&`,
  `mask`, prefix, the family tests and the `IPAddr::Error` family) written for this program; its
  messages and edge cases are those of Ruby 3.4 and 4.0 (the zone, `::ffff:127.0.0.1` and the
  mask of `ipv4_mapped` differ in older Rubies).
- `Thread`, `Marshal`, `ObjectSpace.each_object`, `fork`, `spawn` and sockets are not there.
- `Time` and `Date` are written in Ruby on nanoseconds; the zone is `TZ` or the computer's
  (the zone database is built in). A time made from a Float that has more digits than a
  nanosecond (`Time.utc(2000, 1, 1, 0, 0, 0.1)`) can't show its exact fraction: `inspect`,
  `subsec` and `to_r` of it use the computer's Ruby.
- `JSON` follows the `json` of Ruby 3.4 (comments, `\q` as `q`, floats written as `1.0e+20` from
  `1e20`); Ruby 4.0's `json` is stricter in a few places. `pp` and `pretty_inspect` are `p`
  for what fits in a line; a longer value uses the computer's Ruby (Ruby breaks it into lines).
- Error messages are worded as Ruby 3.4 words them (a Ruby of another version words some
  differently); those of a few of Ruby's own methods still have mruby's words, never another class.
- Ctrl-C stops a Vagrantfile that loops (Ruby has no limit of time either); endless recursion
  ends with `SystemStackError`; a Vagrantfile that wants more than 512 MiB fails with an error
  that says so.

## Boxes

A `config.vm.box` name that Incus knows as an image (`images:debian/13/cloud`,
`ubuntu:24.04`, ...) goes through as it is. An added box is used by its name and
`box_version`. The CLI **never substitutes a box silently**: a Vagrant name such
as `debian/bookworm64` fails, naming the image to use. It knows these:

| Vagrant box | Image |
|---|---|
| `debian/bookworm64`, `generic/debian12`, `bento/debian-12` | `images:debian/12/cloud` |
| `ubuntu/jammy64`, `generic/ubuntu2204`, `bento/ubuntu-22.04` | `images:ubuntu/22.04/cloud` |
| `generic/alpine322` | `images:alpine/3.22/cloud` |
| `centos/9`, `centos/10`, `rockylinux/9`, `rockylinux/10`, `almalinux/9`, `almalinux/10`, `fedora/43`, `archlinux/archlinux`, `opensuse/Tumbleweed.x86_64` | `images:centos/9-Stream/cloud`, `images:centos/10-Stream/cloud`, `images:rockylinux/9/cloud`, `images:rockylinux/10/cloud`, `images:almalinux/9/cloud`, `images:almalinux/10/cloud`, `images:fedora/43/cloud`, `images:archlinux/cloud`, `images:opensuse/tumbleweed/cloud` |

(Debian and Ubuntu code names and versions follow the same pattern. The image server drops old
releases, so the number in a name may map to an image that is gone: `incus image list images: os=Fedora` shows
what it has.)

`config.vm.box_url` (an `https` address or a file) is added first if the box
isn't there; checksums are `sha256` only. `box add` takes a name, an `https`
address or a file, `--name`, `--box-version`, `--checksum`, `-f`; `--vm` makes a
virtual-machine box (extra). `--insecure` and the other TLS options are
refused. `box list` shows `name (incus, version)`; `box remove` needs
`--box-version` or `--all` when several versions exist; `box update` fetches
boxes that came from an image server again (a box from a file has no newer
version to look for); `box outdated` says honestly that there is no catalogue to
ask; `box prune` keeps the most recently added version of each name (`-n`, `-f`,
`-k`).

### package

`package` turns a **halted** machine into a box on the daemon. The API can't
give a file, so `--output NAME` is the *name* of the box (`mybox`, `me/mybox`);
a name that looks like a file (`out.box`, `./x`) is refused. `--base`,
`--include` and `--vagrantfile` aren't supported. Use the box with
`config.vm.box = "NAME"`.

## Provisioners

- **shell**: `inline`, `path` (relative to the Vagrantfile, or an `https` address with
  `md5`/`sha1`/`sha256`/`sha384`/`sha512` checks; plain `http` is refused),
  `args` (a string, split like a shell without expanding anything, with a
  warning when it holds `$ ; | & < > * ~`; or a list), `env`, `privileged`,
  `reboot`, `keep_color`, `binary`, `sensitive`, `name`, `run`. `upload_path`
  is warned about; the PowerShell options are refused.
- **file**: a file or folder is uploaded; a folder behaves as `cp -r` (the
  destination names it, or contains it when it exists). `dir/` copies the
  contents.
- **ansible_local**: runs inside the machine.
- **ansible** (on the host): runs `ansible-playbook` from the CLI with an
  inventory made from the machine's SSH details (private key in a `0600` file),
  `playbook_command`, `extra_vars` (in a `0600` file), `galaxy_role_file` and the
  common options. If Ansible isn't installed, the message says what to
  install.
- Any other provisioner type, `before:`/`after:` with a name that doesn't exist,
  and unknown options are **refused**, naming the file and line.

`before:` and `after:` are resolved by the CLI: next to the named provisioner;
`:all` first or last; `:each` repeats the provisioner around each other one,
named `name@other`.

Unnamed provisioners are named `<type>-N` (`shell-1`, `shell-2`, ...) in the
order of the Vagrantfile, so that `run: once` holds. A name may not be a type's
name (`shell`), because `--provision-with` takes names and types.

**Mixing host and guest provisioners.** The daemon runs `shell`, `file` and
`ansible_local`; `ansible` runs on the host. When a machine has both, the CLI
keeps the Vagrantfile's order by splitting the work: it brings the machine up
without provisioning, then goes through the provisioners in order. Each run of
guest provisioners is one `:provision` call that names exactly the ones that
should run, which the CLI works out from the daemon's state (so `run: once` is
honoured; the daemon would run a named provisioner whatever its policy), and each
host provisioner runs in the CLI. The state of the host ones (did the `once`
provisioner run?) is kept in `.wei/machines/NAME/` and starts again
when the machine is made again.

## Triggers

`config.trigger.before`/`after` run in the CLI, in Vagrant's order: the outer
triggers first, then the machine's own, each once for the machine. `run`
(host), `run_remote` (in the machine), `info`, `warn`, `on_error`, `ignore`,
`only_on`, `exit_codes` and `abort` are honoured. Host steps are listed in the
specification's `host_steps`, so the web UI can say that it skips them. A
trigger with `type: :hook` is refused; a Ruby block can't run once the Ruby
process is gone, and is reported as a problem.

One difference: triggers of a command run before and after the command as a
whole, not around each machine's own part of it.

## ssh and the API terminal

`ssh` uses the system `ssh` with the details from the daemon: the private key
in a `0600` file in `.wei/`, the host key in a `known_hosts` file
(strict checking), `IdentitiesOnly`. Many images (`images:` cloud images) have
**no SSH server**. Then `ssh-config` says so, and `ssh` uses the daemon's API
terminal (a login shell), said once. `ssh -c COMMAND` works too and returns the
command's status; there is no separate stderr then, since a terminal has one
stream. Extra `ssh` arguments (after `--`) need the SSH server.

## Output

Progress lines are `==> web: step`; output of provisioners is `    web: line`,
shown live and a line at a time, so parallel machines don't mix lines. Text
from a guest is cleaned of terminal control sequences (a guest is untrusted),
except colours with `keep_color`. Colour only appears on a terminal (see the
variables above).

**Ctrl-C** asks the daemon to cancel the operation and waits for it to end; a
second one leaves at once and prints how to look at it again (`operation ID`).
A machine that is busy with another operation (409) says which operation holds
it, and how to watch or cancel it.

## Differences from Vagrant

This list comes from running a two-machine Vagrantfile (private network,
forwarded port, synced folder, `run: once` and `run: always`, triggers) through
`up`, a second `up`, `reload`, `provision`, `halt`, `suspend`, `resume`,
snapshots and `destroy` on a real Incus, and comparing what happens with
[Vagrant's documentation](https://developer.hashicorp.com/vagrant/docs). Real
Vagrant was not run for the comparison. Where the
documentation doesn't say, the entry says "not specified".

| Vagrant (documentation) | Here |
|---|---|
| Provider is `virtualbox`, `libvirt`, ... : `Bringing machine 'web' up with 'virtualbox' provider...` | The provider is called `incus`. The line is the same with that name. |
| State is kept in `.vagrant/` | It is kept in `.wei/` (see above). |
| Machine IDs in `global-status` are 7 hex digits, picked at random when the machine is created | 7 hex digits as well, but computed from the environment and machine names: the same on every host, and different from any Vagrant ID. |
| `reload`, `resume`, `provision`, `halt`, `suspend` on a machine that isn't created | Each says `NAME: The machine isn't created. Moving on...` and goes on with the other machines, exit 0 (as Vagrant does). `provision` on a created machine that isn't running is an error. |
| `vagrant ssh` is always an SSH connection | Only when the machine has an SSH server. Most `images:` cloud images don't; then `ssh` and `ssh -c` use the daemon's terminal API, as the SSH user (`vagrant`), with a login shell. `-c` returns the command's status, but stdout and stderr come as one stream; ssh options after `--`, port forwarding, agent forwarding and X11 don't work (a message says so, once). With an SSH server, the system `ssh` is used with the key file and host keys kept in `.wei/`. |
| `ssh-config` prints `StrictHostKeyChecking no` and `UserKnownHostsFile /dev/null` | It prints a known-hosts file with the machine's real host keys and checks them, so a new machine under the same port is not mistaken for the old one. `ssh -F` with its output works unchanged. |
| `vagrant ssh -c` exits with the command's status | The same, also through the terminal. |
| `destroy` asks `Are you sure you want to destroy the 'web' VM? [y/N]` | It asks about each machine; with no terminal it refuses (exit 1) unless `-f`. |
| `run: once` provisioners run again with `--provision` or `provision --provision-with NAME` | The same. A plain `up` or `reload` doesn't run them again. |
| The project folder is shared as `/vagrant` | The same, unless `synced_folder ".", "/vagrant", disabled: true`. Files written in the guest belong to the project folder's owner on the host (see [Owner](#owner)). |
| Suspend saves memory | Containers are paused only, so a suspended container doesn't survive a host restart (see [vagrant-compat](vagrant-compat.md)). |
| Snapshots can restore memory (provider dependent) | Files only; the machine restarts when restored. A snapshot with no machine name covers all machines at one moment. |
| `halt` runs a graceful shutdown, `-f` forces | The same. |
| Triggers wrap each machine's own part of a command | They wrap the whole command, once per machine named, before it starts and after it ends. Ruby blocks (`t.ruby`) are refused. |
| `up` starts machines in parallel when the provider supports it; `--no-parallel` turns that off | The same default (parallel), `--no-parallel` one after another. Output is prefixed with the machine name, a line at a time. |
| Boxes are downloaded from a catalogue by `user/name` | A box is an Incus image (`images:...`) or a file or address. The common catalogue names are refused with the image to use instead; nothing is substituted. |
| `vagrant package` writes `package.box` | It makes a box on the daemon (see [package](#package)). |
| `sudo` is available to the SSH user | Yes: the SSH user has passwordless sudo and `privileged: false` provisioners can use it. Where the file system under Incus's storage is mounted `nosuid`, `sudo` fails in every machine, because a setuid program can't work there. |
| Port forwards on VMs can be UDP | TCP only on VMs. |
| `vagrant up` of a box with a plugin in `config.vagrant.plugins` installs it | Warns and goes on; `Vagrant.has_plugin?` is false. |

Not specified in the documentation, and so chosen here: the exact wording of
messages; the IDs; the layout of `status`, which follows
`Current machine states:` and the list but not the text after it; and the exit
status of `up` when one of several machines fails (1).

## What the CLI can't do, and why

| | Why |
|---|---|
| `package --output FILE`, `box add --insecure`, TLS options | The API stores boxes itself and gives no file. |
| `ssh-config` or `ssh` options for a machine with no SSH server | There is nothing to connect to; the API terminal is used. |
| Triggers *around each machine* of a multi-machine command | The daemon has one operation for the whole command. |
| `box outdated` | There is no catalogue to ask. |
| `public_network`, `rsync`/`nfs` features | See [vagrant-compat](vagrant-compat.md). `rsync` and `nfs` folders are ordinary shared folders, said once. |
