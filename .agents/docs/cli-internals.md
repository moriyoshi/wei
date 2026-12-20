# The command line: notes for the code

What users need is in [docs/cli.md](../../docs/cli.md).

## Design notes

- **kong.** The command line is a [kong](https://github.com/alecthomas/kong) model (MIT, no
  dependencies of its own that we build): `CLI` in `internal/vagrantcli/cli.go` is the root, every
  command is one struct with its options and arguments as tagged fields and a
  `Run(s *session) error` method. Help, errors, `completion` and the model test read it; nothing
  else lists commands. The old hand-written parser could do `--[no-]provision`, bundled short options
  (`-fg`), options among the arguments and `--`, which is what Vagrant users type; kong does all of
  that except what is in the next list, and the project prefers it to cobra/pflag.
- **How to add a command.** (1) Write a struct next to the command's code, for example
  `type FooCmd struct { machineArgs; Force bool `short:"f" help:"..."` }`, with
  `func (c *FooCmd) Run(s *session) error`. Give every command and option a `help:` (the model test fails
  without). A command with subcommands is a struct of `cmd:""` fields (`BoxCmd`, `SnapshotCmd`).
  (2) Add one field to `CLI` with `cmd:"" group:"common"` or `group:"other"` (and `name:"..."` when the
  field name isn't the command's name). (3) Add the command to `inventory` in `cli_model_test.go`
  and to `docs/cli.md`. Completion, help and the model test need nothing else. `machineArgs`,
  `provisionSwitch`, `provisionOnly` and `parallelSwitch` are the shared groups of options (embed them).
  A command that parses its own words (`ui`, `mcp`) is `cmd:"" passthrough:""` with one `[]string` argument.
  Global options are fields of `Globals`; the session reads them as `s.g`.
- **What kong does differently, and what we did about it.**
  - A list of arguments ends at the first option, so `destroy web -f db` failed. `hoistArguments`
    (`cli.go`) moves the arguments behind the options before kong sees them.
  - `--` ends the options but merges what follows with the arguments; `ssh` needs the two apart, so
    `splitArgs` cuts the line at the first `--` and the session keeps the rest (`s.rest`).
  - `--[no-]x` is `*bool` with `negatable:""`: nil means "not given", which the commands use (they
    take their own defaults).
  - `ssh --[no-]tty` never worked: the global `--no-tty` always won, so `--tty` is a plain switch.
    kong refuses the duplicate, which is how this was found.
  - A bool option accepts `--force=true`/`=false`; the old parser refused a value. Unknown commands
    and options are reported by kong ("unexpected argument", "unknown flag"), with a suggestion.
  - An option's value that starts with a dash needs `--opt=-x` (kong's `WithHyphenPrefixedParameters` would take it
    after a space, but then a missing value at the end of the line is silently empty, which is worse).
  - A command's own mistakes (the wrong number of arguments) are `usagef` errors: the session prints
    the usage of the command, then `prog: error: ...`, as for kong's own.
- **Triggers around each machine.** The daemon runs one operation per request, for all the machines
  in it, so a trigger "around a machine's part" needs a request for that machine. `aroundEach`
  (`triggers_each.go`) is what `up`, `reload`, `resume`, `provision`, `halt`, `suspend` and `destroy`
  call with a `part(names)` function that sends the request: it looks at which machines have a trigger
  for the action; with none it calls `part` once for all of them (one request, as before); otherwise
  each such machine becomes a unit (before-triggers, `part([n])`, after-triggers) and the rest stay
  together as one unit. With `--no-parallel` the units go in the order of the names (machines
  without triggers that follow each other stay in one request) and the first failure ends the
  command; otherwise the units run at the same time, none is interrupted by another's failure, and
  the first error is returned (the others are shown). `type: :command` triggers are not in this
  list: `mapper.triggers` leaves them out and `fireCommand` runs them once, from the outer
  configuration only (`commandTriggersFor`), in every command that fires triggers (and `status`).
  Not split: an environment-wide snapshot (one operation), `package` and `ssh` (one machine). Tests:
  `triggers_each_test.go` records the state of each machine when a trigger starts, and the
  requests that reach the daemon (through the proxy of the harness).
- **Licence.** The CLI and the Vagrantfile reader were written from Vagrant's
  public documentation only. Vagrant's source code, whose licence does not allow
  this use, was not read, and no help text or message is copied.
- **Dependencies.** `github.com/alecthomas/kong` (the model above), and `golang.org/x/term`
  (terminal check), as the daemon's `ui` command.

## For packagers

- The binary is `/usr/bin/wei`, from `cmd/wei` (`make cli`
  builds `bin/wei`, static). An optional symlink `/usr/bin/vagrant`
  is fine; do not install it by default, so as not to take over a real Vagrant.
- Depends: nothing but libc (it is static). Recommends: `openssh-client`. Suggests:
  `ruby` (2.7 or newer; only for the Vagrantfiles that need more than the Ruby inside
  the program, see [Which Ruby](../../docs/cli.md#which-ruby)) and `ansible`.
- Shell completion: `wei completion bash > /usr/share/bash-completion/completions/wei`.
- zsh: `completion zsh` prints a script to be sourced. As a file in a completion
  folder (`/usr/share/zsh/vendor-completions/_wei`) it needs a
  `#compdef wei` first line, which compinit looks for, and a last line
  that answers the first Tab, which is the one that loads the file; the .deb build
  adds both (`packaging/deb/build.sh`).
- This page installs as `/usr/share/doc/wei/cli.md`.

## Notes on the built-in Ruby

- mruby 4.1, compiled to WebAssembly and run by a Go interpreter (`internal/mruby`). The
  Vagrantfile reader is `internal/vagrantfile`: Ruby evaluates the Vagrantfile and only
  reports; the CLI (`internal/vagrantcli`) decides everything.
- The program's own pattern matching: mruby's gave wrong answers (a bound variable
  that was lost, a value without `deconstruct` that raised), so the compiler's code
  for it was replaced, and tests compare it with Ruby on thousands of generated
  patterns.
- The lists of what Ruby 2.7 to 4.0 have (so that the program knows when to fall
  back to the computer's Ruby) come from the Rubies themselves: `scripts/ruby/corelist.sh`.
- Everything not on the list of differences is held to Ruby's results by tests that
  run the same programs through both (they need a Ruby, and run in podman).
- The scenarios `cli_realistic`, `cli_vagrantfile` and `cli_ssh` run the two-machine
  Vagrantfile of the differences table; see [testing.md](testing.md).
