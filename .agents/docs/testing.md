# Testing

This is about the end-to-end tests: Starlark scenarios, run by
`wei-e2e` against a running `weid`. (Unit tests are
plain `go test ./...`. The harness has its own, in `internal/e2e`.)

## The layers, and what each one can tell you

| Layer | What runs | What a pass means | Time |
|---|---|---|---|
| `go test ./...` | unit tests, including the harness's own and `--check` of every scenario | the code does what its tests say; every scenario is well formed | about a minute (the harness's own tests: 8 s) |
| `make e2e-fake` | the real daemon code in a binary built with the `fakeengine` tag (`bin/weid-fake`; the shipped daemon has no fake), no Incus (21 scenarios) | the **API contract** holds: requests, errors, operations, events. **It says nothing about Incus**: the fake engine is a model, and passing against it means the model and the scenario agree | about 6 seconds |
| `make e2e-podman` | the real daemon and a real Incus in a rootless podman container | the product works against Incus | about 20 minutes for all 63 scenarios (a boot is 15 s with the images cached, a scenario 3 s to 80 s) |
| `--target host` | the daemon and Incus already on this machine | the same, on your machine or a WSL distribution | as podman |

A scenario that is only about the engine's behaviour (a guest file, an Incus
object, a restart) is not meant for `fake` and never runs there. A scenario that
is meant for `fake` states a contract that must hold for the real engine too,
and also runs on the others.

## Running

```
make e2e-check                         # parse, resolve and validate every scenario
make e2e-fake                          # the scenarios meant for the fake engine
make e2e-podman                        # the real-Incus scenarios, in podman (builds the .deb and the runner first)
make e2e-pkg                           # only the .deb the environment installs (build/e2e/pkg)
make e2e-one TARGET=fake SCENARIO=api_lifecycle
make e2e-podman E2E_ARGS='--keep'      # leave the environment for inspection
WEI_AGENT_MUX=on make e2e-podman   # the same, with every machine (Linux too) served over one long session
make e2e-podman-shell                  # a shell in the environment
make e2e-podman-down                   # remove it
make e2e-podman-clean-cache            # forget the downloaded images
```

`E2E_ARGS` goes to the runner. The runner's options:

| Option | |
|---|---|
| `--target fake\|host\|podman` | where to run (default `fake`) |
| `--check` | parse, **resolve** (undefined names are errors, even in a branch that never runs) and validate every scenario; run nothing |
| `--preflight` | say what the target needs and has; run nothing |
| `--list` | list scenarios with their targets and requirements |
| `--scenario-timeout 10m` | time limit of one scenario; the scenario is then failed, its child processes killed, its objects removed |
| `--repeat N` | run the selection N times, to find flaky scenarios |
| `--keep` | leave things for inspection: the target stays up (podman: the container), and **a failed scenario's objects are not removed** |
| `--require-no-skip[=caps]` | fail the run if a scenario is skipped; with `=vm,btrfs` only for skips caused by those capabilities |
| `--out DIR` | where logs and reports go (default `build/e2e/<target>`) |
| `--scenarios DIR` | where the `.star` files are (default `e2e/scenarios`) |
| names | `wei-e2e up_basic api_` selects by exact name (which selects that scenario alone), substring or glob; one that matches nothing is an error |
| `--builtins`, `--update-docs FILE` | print or regenerate the builtins reference below |
| `--daemon PATH` | fake: the `weid-fake` binary (default `bin/weid-fake`; `make e2e-fake` builds it with `-tags fakeengine`) |
| `--cli PATH` | the `wei` binary the `cli()` builtin runs (default `bin/wei`); `--cli-linux PATH` is the Linux one that podman copies into the environment |
| `--allow-host`, `--allow-daemon-control` | host: see below |
| `--runner PATH`, `--reuse` | podman: the static runner copied into the container; use the container an earlier `--keep` left |

Exit status: 0 everything passed, 1 a scenario failed or a skip was not
allowed, 2 usage or setup trouble.

### Results

Every scenario ends as one of:

- **PASS**
- **FAIL**: an assertion or builtin failed, it timed out, it left something
  behind, or its cleanup failed.
- **SKIP**: it is meant for this target but cannot run: a capability is missing
  (the reason says which and why), or the scenario called `skip(reason)`.
  Skips are counted and listed at the end of every run. **A skipped scenario
  checked nothing.** Use `--require-no-skip` in CI, so that a skip cannot sit
  unnoticed for weeks.
- **notrun**: it is not meant for this target. Neither pass nor skip; counted
  separately and listed by name.

Under `build/e2e/<target>/`: `report.json`, `junit.xml`, `logs/<scenario>.log`
(the scenario's own log, the last API requests it made, and the daemon's log
since it began) and, after a failed run, `target-logs/`.

A failure report names the scenario file and line, the builtin, the error, the
API request and response that explain it, and the daemon's log from that
scenario only.

## Targets and capabilities

A scenario declares what it needs with `requires(...)`. A target says which it
has, with the reason when it has not; a scenario whose requirement is missing is
skipped, and only that one.

| Capability | Means | `fake` | `host` | `podman` |
|---|---|---|---|---|
| `incus` | a real Incus behind the daemon | no | yes | yes |
| `unprivileged` | unprivileged containers can run (enough subordinate IDs) | no | from `/etc/subuid` | from the environment's probe |
| `vm` | `/dev/kvm` and `/dev/vhost-vsock` usable | no | probed | probed (usually no in rootless podman) |
| `btrfs` | a btrfs filesystem can be made and mounted | no | probed | probed (no in rootless podman) |
| `internet` | the image servers are reachable | no | probed | probed |
| `reset` | Incus and the daemon can be wiped and set up again | no | **no** | yes |
| `daemon-config` | the daemon's `config.yaml` can be replaced | yes | **no** | yes |
| `daemon-control` | the daemon can be restarted and killed | yes | only with `--allow-daemon-control` | yes |
| `osapi` | the IncusOS API can be switched on (needs `reset` and `daemon-config`) | no | no | yes |
| `windows-image` | `WEI_E2E_WINDOWS_IMAGE` names a Windows image (`image.os=windows`, `requirements.cdrom_agent=true`, `requirements.secureboot=false`) that is already in the target's Incus; `windows_image()` gives the name, `windows_memory_mib()` the VM's memory (`WEI_E2E_WINDOWS_MEMORY_MIB`, default 2048). A scenario that boots it also requires `vm`. The run cannot make the image and does not check that it is there | no | if the variable is set | if the variable is set (it is not passed into the environment, and rootless podman has no `vm`) |
| `windows-iso` | `WEI_TEST_WINDOWS_ISO` names a Windows installation ISO, a file of the runner (Windows Server 2025 or 2022); `windows_iso_path()` gives it and `upload_file(path)` sends it in pieces. The scenario builds a box from it through the real daemon (about 25 minutes, and about 800 MB of downloads unless the daemon has the drivers cached). Also requires `incus` and `vm` | no | **off unless the variable names a readable file** | same as `windows-image` |

`fake` starts `weid-fake --fake-engine` on temporary paths; nothing is
installed, and teardown removes it.

### The host target

`--target host` runs against the daemon and Incus that are already on the
machine. It **refuses to run** unless told the machine may be used for tests
(`--allow-host` or `WEI_E2E_ALLOW_HOST=1`), and then it only touches
what the scenarios create: names carry `e2e-<run id>`, and at the end of every
scenario the harness removes what the scenario made and checks nothing is left.
It never wipes Incus (no `reset`) and never replaces the daemon's configuration.
Restarting the daemon needs a second opt-in. Only scenarios that declare
`targets("host")` run on it.

### The podman target

`WEI_AGENT_MUX=on make e2e-podman` makes `test/incus/run.sh` start the daemon with that variable, so every
machine's traffic goes over the one-exec session of `internal/agent/mux` (the way a Windows machine is served, see
`design/windows-guests.md`) instead of an exec per connection. That is how the whole suite covers the session on
a real Incus without a Windows machine; run it after a change to `internal/agent/mux`, `internal/agent/host/session.go` or
`cmd/wei-agent`'s `mux` command.

`make e2e-podman` builds the `.deb` (`make e2e-pkg`, into `build/e2e/pkg`) and
a static runner, then `wei-e2e --target podman` boots the
environment of `test/incus`: a Debian container with systemd, a pinned Incus
and that `.deb`, started with `podman run --privileged --systemd=always`.
`test/incus/run.sh` owns the image and the container and only boots it (options
`--reuse`, `--shell`, `--down`, `--clean-cache`; environment `DEB`, `OUT`). The
runner copies a static build of itself and the scenarios in, and runs them
inside with `--target host`: there the marker `/run/incus-test/harness` makes
the host target the throwaway `podman` target, which wipes and sets up Incus
and the daemon again (`envctl reset`) before the first scenario and after every
scenario that changed their configuration. Reports and logs are copied back.
Only objects named `wei-test-*` are ever touched on your machine.
See `test/incus/` for the image, the capability probe (`capabilities`) and the
reset script (`envctl`).

The first boot downloads Incus and builds the image (a few minutes); the
guest images are kept in the volume `wei-test-images`, so later
runs boot in 15 s. A full run from a fresh container took 19 min 30 s to 20 min
30 s (three runs on one machine: 15 min 40 s, 20 min 27 s and 19 min 29 s for
growing numbers of scenarios). The slow ones are the ones that restart the
daemon while a long provisioner runs (about 40 s each), the Linux distribution
agents (10 to 20 s each), the environment snapshot scenarios (15 to 50 s) and
`package_and_reuse` (37 s); most take 8 to 15 s.

To work on one scenario without booting each time:

```
make e2e-podman E2E_ARGS='--keep up_basic'                   # leaves the container running
build/e2e/wei-e2e --target podman --keep --reuse up_basic   # reuse it
```

(rebuild the runner with `make e2e-bin e2e-runner` after changing the harness.)
A scenario that changes the environment's configuration (`env_reset`,
`daemon_config`) wipes the Incus of the container afterwards, including what an
earlier `--keep` left.

## Scenarios that drive a real browser

A scenario that declares `requires("browser")` signs in to the web UI with a
real login link and does what a person does, through the whole chain: page,
daemon, engine and a real machine. The plan and its reasons are in
`design/e2e-browser.md`; this is how it works.

The browser is Chromium driven by Playwright, in a podman container made from
`mcr.microsoft.com/playwright:v1.66.0-noble` (about 2.9 GB; it is not downloaded
unless you run with `--pull-browser-image`, and a missing image skips the
scenarios with the size in the reason) plus `test/browser`: a small program
(`driver.mjs`) that listens on `127.0.0.1` and takes commands as JSON lines.
The container is named `wei-test-browser-<run id>`, is started by the
outer runner only when a selected scenario needs `browser`, and is removed when
the run ends, also on Ctrl-C and on failure. On the `podman` target it shares
the environment container's network (`--network container:wei-test-env`),
so the browser reaches the daemon's web UI at `127.0.0.1` with the right
`Host` header; on `fake` and `host` it uses the host's network.

The driver:

- listens on loopback only, on a random port, and refuses every connection that
  does not start with the run's random secret (handed over by environment
  variable, never on a command line, and gone from the environment of every
  program a scenario starts);
- limits message sizes, gives every command a time limit, and answers a lost
  browser or a hung page with a clear error, not a hang;
- makes one browser context per `browser_open`; they are closed when the
  scenario ends, however it ends, and when the connection is lost;
- never reveals a login link, token or ticket: they are cut out of every message,
  log and failure report.

What a scenario can do (see the builtins `browser_open` and `page_*` below):

- The screen is a canvas of role `application` named "Desktop screen" or "Console screen", with its guest size in `data-guest-width` and `data-guest-height`. Elements are found only by **role and accessible name**, as a person using
  a screen reader finds them. An element with no usable name is a bug of the
  page: tell the people who own it. A name that matches several elements is an
  error that lists them (`within=` narrows to a region, dialog or table).
  There is no JavaScript in scenarios.
- Typing goes through real key presses with Shift (`page_type`); only the
  characters the US layout has can be typed this way. `page_compose` makes text the way
  an input method does.
- **Automatic failures.** Whatever the page does on its own fails the scenario:
  a script error, a Content Security Policy violation, a console error, a
  failed request, an HTTP status of 400 or more, a WebSocket that fails, a crash.
  A scenario that provokes one says so with `page_allow(...)`; an expectation
  that never happens fails the scenario too.
- **The screen** of a machine is a canvas in the page. `page_screen` works in
  the guest's pixels whatever the scaling, and reads pixels from the browser's own
  picture of the canvas, what the person sees; it does not use the native
  viewer. Pictures are checked by what they must contain (a program that draws blocks
  of known colours at known places), never against saved pictures.
- **Evidence.** When a scenario with a page fails, the report folder has
  `evidence/<scenario>/p<N>-screenshot.png`, `-page.txt` (the page's accessibility tree), `-console.txt`, and
  on the podman target `-trace.zip` (a Playwright trace; it holds tokens, which is why only
  the throw-away environment keeps one: `npx playwright show-trace`). `page_picture` and `page_screen_save` add
  pictures to the same folder.

The scenarios, each from its own machine (the desktop outlives a browser session, so windows pile up):

| Scenario | What a person does, and what must be true |
|---|---|
| `chain_box` | launches a machine from a box page, types in its terminal, stops, starts and terminates it (`fake`, `podman`, `host`) |
| `chain_desktop` | opens the desktop, starts foot from Apps, types with Shift; a program with known colours is seen at the right places, and clicks land on the right cells, also when the page scales the picture |
| `chain_session` | resize follows the window, a reload keeps the programs, a second browser takes over, a stopped machine is named |
| `chain_japanese`, `chain_japanese_burst` | composing and committing reach a GTK text field; texts committed within milliseconds all arrive |
| `chain_clipboard` | sharing is off in every new session; then text goes both ways |
| `chain_terminal_gui` | a program typed in the web terminal, and one from a real ssh login, open on the desktop |
| `chain_dbus` | the notice for a machine without D-Bus, Install D-Bus, and a program that needs the bus |
| `chain_terminal_tabs` | the web terminal keeps its shell, its variable and its size while another tab of the machine is shown |
| `chain_mcp` | an AI client's terminal is watched, taken and given back by a person; its desktop is taken over by a person; a person who is working on the desktop is not robbed by the client |
| `vm_chain_console` | a VM's console in the page and taking it over (`host`, needs VMs; written, never run) |

A failing check that shows a product bug stays in place and says so in its message.

The web UI the browser opens must be built into the daemon, with the screen
viewer: `make e2e-pkg` makes a package without it when `internal/webui/dist` is
missing (`PACKAGE_WITHOUT_UI=1`), and the runner then reports the `browser`
capability as missing with that reason (not a failing page). Build it with
`make screen ui` (needs `og`: `make tools`), then `make e2e-pkg`.

The desktop scenarios need programs the images do not have (a terminal emulator, a
GTK text field, fonts, D-Bus). They are installed once into a **prepared box**
(`prepared_box` in `e2e/scenarios/lib/chain.star`), named
`e2e/prepared-<key>-<hash of the script>`. The harness does not remove such a box and does not count its image
alias as a leak; on the podman target `envctl save-images` keeps it, with its
alias, in the image cache volume next to the image servers' images, so the
install happens once per script, not once per run. Change the script and a new box is
made; the old one stays in the cache until `run.sh --clean-cache`.

Flags: `--pull-browser-image` allows the download of the base image;
`--keep`, `--reuse`, `--repeat`, `--check`, `--list`, `--preflight` and
`--require-no-skip` work as for every scenario (`--preflight` says whether the
browser image is there; `--require-no-skip` turns a missing browser into a
failure, so that CI cannot pass by skipping).

The driver's protocol has its own tests (`test/browser/*.test.mjs`, run by
`node --test`, and by `go test ./internal/e2e` where node is installed), and the
Go side is tested against a fake driver and a stub podman
(`internal/e2e/browser_test.go`).

## Writing a scenario

A scenario is one file in `e2e/scenarios/`, about one subject, short enough to
read as documentation:

```python
describe("Halt stops the machines and closes their forwarded ports; up starts them again.")
targets("podman", "host")        # where it is meant to run
requires("incus")                # what it needs

load("lib/spec.star", "machine", "forward")

port = free_port()
env = env_put([machine("web", networks = [forward(8080, port, auto_correct = True)])])
up(env["name"])
halt(env["name"])
assert_eq(status(env["name"], "web")["state"], "poweroff")
assert_eq(port_listening(port), False, "the forwarded port is closed")
```

Rules:

- `describe`, `targets` and `requires` are top-level calls with string
  literals, read **before** the scenario runs. `describe` and `targets` are
  required. `targets` is where it is meant to run; say `fake` only for a
  contract that holds on the real engine as well.
- A scenario that calls a builtin that needs a capability (`incus`,
  `guest_exec`, `daemon_restart`, ...) must `requires` it: `--check` fails
  otherwise. A scenario meant for `fake` must not require what the fake never
  has.
- Name the environment's machines as you like: `env_put` makes the real name
  unique (`e2e-<run id>-<scenario>-...`). Pass the returned `env["name"]` on.
- **Cleanup is the harness's job**, and runs after a pass, a failure and a
  timeout alike: every environment `env_put` made is destroyed and forgotten,
  boxes added or packaged are removed, `temp_dir`s deleted, background followers
  stopped. For anything else that you create outside the daemon (an Incus
  instance, a trust entry) register its removal with `on_cleanup(script)`
  right after you create it. Something you break on purpose and the daemon
  needs mended to clean up (a read-only mount over a machine's storage) goes in
  `on_cleanup(..., early = True)`, which runs before the environments are
  removed.
- Then the harness **checks that nothing is left**: Incus instances, private
  networks the daemon made, box image aliases, environments, running
  operations, temporary snapshots (`provision-tmp-*`) and pause marks
  (`user.wei.paused`) that an environment snapshot leaves when it is
  interrupted (`leftovers()` shows them to a scenario), and ports you claimed with `free_port()` or in a forwarded port.
  Something left is a failure of the scenario, and so is removing something
  that existed before it.
- Do not `sleep` to wait: use `wait_state`, `retry(fn)` or `op_wait`.
  `retry(lambda: assert_contains(...), timeout = 60)` is the usual shape.
- To expect an error, give the call `expect_fail`:
  `up(env, machines = ["nosuch"], expect_fail = 404)`. A call that was meant
  to fail and does not is a failure.
- To look at an operation while it runs, `up(env, wait = False)` and
  `op_follow`/`follow_events`/`follow_wait`. This is how scenarios restart or
  kill the daemon in the middle of an operation.
- `lib/*.star` holds helpers (`machine`, `shell`, `private_net`, ...). Load them
  with a path relative to `e2e/scenarios`. A library must not call `describe`.
- Skip with `requires` when a capability is the reason. Use `skip(reason)` only
  for something the scenario finds out at run time.
- Fixtures go in a folder beside the scenarios.

Scenarios use the Go client in `client/` underneath, so what they exercise is
what the CLI and the web UI use.

## Builtins

<!-- builtins:begin (generated by wei-e2e --update-docs; do not edit) -->

Constants: `TARGET` (fake, host or podman), `CAPS` (capability name to true or false), `SCENARIO`, `RUN_ID` (names this run's objects) and `json` (`json.encode`, `json.decode`, `json.indent`).

Every builtin except `describe`, `targets` and `requires` accepts `expect_fail=`: `True`, a string the error must contain, or an HTTP status. The call then must fail that way, and returns the failure as a dict with `failed`, `error` and `http_status` (plus the operation's fields when an operation failed, or `fields` and `busy_operation` for an API error). Every builtin marked *API* accepts `client="name"`, a client made with `api_client`.

#### `api_client`

`api_client(name, address, cert=None, server_cert="")`

Makes another client of the provisioning API, for use with client="name" on the API builtins: the HTTPS route through incusd (/os/wei/1.0) with an Incus client certificate. `address` is host:port, `cert` a dict from client_cert() (None presents none), `server_cert` the PEM of incusd's certificate, which is pinned (empty accepts any: for checking an untrusted caller is refused).

#### `api_request`

`api_request(method, path, body=None, raw_body="", headers=None, timeout=30)` (API)

A raw request to the provisioning API, for checking what the contract says about requests the typed builtins would not send (malformed JSON, unknown fields, wrong methods). `path` is relative to /wei/1.0. Returns {status, headers, body, json}; `body` is encoded as JSON, `raw_body` is sent as it is.

#### `assert_contains`

`assert_contains(haystack, needle, message="")`

Fails unless the string, list or dict contains the value; for a string the failure shows the start and end of it.

#### `assert_eq`

`assert_eq(got, want, message="")`

Fails unless the two values are equal; the failure shows both.

#### `assert_matches`

`assert_matches(text, regexp, message="")`

Fails unless the regular expression (Go syntax) matches somewhere in the text.

#### `assert_ne`

`assert_ne(got, unwanted, message="")`

Fails if the two values are equal.

#### `assert_not_contains`

`assert_not_contains(haystack, needle, message="")`

The opposite of assert_contains.

#### `assert_true`

`assert_true(condition, message="")`

Fails unless the condition is true.

#### `attempt`

`attempt(fn)`

Calls fn() once and returns {ok, error, value}: a failure of fn (an assert, a request that fails, a fail()) is returned as `error` text instead of ending the scenario. It is for a scenario that checks many independent things and reports them all (a table), then fails once with the table. A skip() inside still skips the scenario, and a scenario that is being stopped is stopped. What fn did before it failed stays done: the environments and the like are still removed at the end.

#### `b64`

`b64(text)`

The text in base64, as the data of an ssh_agent_probe sign request is given.

#### `box_add`

`box_add(name, wait=True, **request)` (API)

Adds a box (fields: type, version, url, upload, checksum_sha256, force, suggested_plugins). Boxes the scenario adds are removed when it ends.

#### `box_launch`

`box_launch(id, label="", env="", wait=True, **request)` (API)

Launches a machine from a box, without a project: POST /boxes/{id}/:launch, which makes an environment with one machine, both named like the environment, and starts its `up`. `id` is a box's id (boxes() lists them). Fields: cpus, memory_mib, disk_gib, forwarded_ports. The environment's name is made unique like env_put's (`label` is a hint); the returned operation's `environment` is that name. `env=` launches under exactly that name instead, to check that a name in use is refused. The environment is destroyed and forgotten when the scenario ends, if it is still there; destroying its machine forgets it at once.

#### `box_remove`

`box_remove(id, wait=True)` (API)

Removes a box by id.

#### `boxes`

`boxes()` (API)

Lists the installed boxes.

#### `bridge_name`

`bridge_name("192.168.60.0/24")`

The name the daemon gives the managed bridge of a private network's subnet.

#### `browser_open`

`browser_open(login=True, locale="", size=None, path="/", timeout=60)` (needs `browser`, API)

Opens a new, separate browser session (its own storage, nothing shared with another) and returns the page: {id, path}. With login=True it is signed in by a real one-time login link, as a person's browser is, and the page waits for the web UI's first heading; the link is never written to a log or a report. locale is the browser's language ("ja-JP"), size [width, height] its window (default 1280x900), path the first page. A page that is still open when the scenario ends is closed, however it ends, and a failed scenario keeps a picture, the page's text and the console (and on podman Playwright's trace) in the report folder.

#### `cancel`

`cancel(op)` (API)

Asks a running operation to stop (what Ctrl-C does in the CLI). Follow it with op_wait(op, want="cancelled").

#### `catalog_build`

`catalog_build(name, wait=True, **request)` (API)

Builds a box of the catalog (POST /boxes/:create with a `catalog` source; `name` is the entry's, such as "base"; fields: version, type, force). A box that is built already is not built again: the operation ends at once and its last step says so. The box is removed when the scenario ends.

#### `catalog_list`

`catalog_list(check_base=False)` (API)

Lists the entries of the catalog of ready-made boxes (GET /box-catalog), each with its versions and, for every version and type, whether the box is built and whether it is outdated. Boxes that the catalog builds while the scenario runs (catalog_build, or an `up` of a machine whose box is `wei/...`) are removed when it ends.

#### `catalog_team_put`

`catalog_team_put(files)` (needs `daemon-control`)

Fake target only: writes files into the folder of the administrator's catalog entries that the fake daemon reads when it starts (what /etc/wei/catalogs is on a real machine), and returns the folder's path. `files` maps a path inside the folder (`shop.yaml`, `tools/entry.yaml`, `tools/build.sh`) to its text; a path may not leave the folder. The daemon reads the folder once, at its start, so a scenario calls `daemon_restart()` after it. When the scenario ends the folder is emptied and the daemon is restarted, so that the next scenario starts with the built-in catalog alone.

#### `claim_port`

`claim_port(port)`

Tells the harness the scenario will make something listen on the port, so that the leak check looks at it. Specs given to env_put are scanned for forwarded ports automatically.

#### `cli`

`cli(*args, cwd="", stdin="", check=True, timeout=300, env=None, stdout_to="")`

Runs the wei command line (the Vagrant-compatible client) on the machine the daemon runs on, against the target's daemon, and returns {code, output}, stdout and stderr together. `cwd` is the folder to run in (a project folder with a Vagrantfile; make one with sh()); `stdin` is the text typed to it (there is no terminal, so destroy needs -f); `env` is a dict of environment variables. With `stdout_to` (a path on that machine) the command's standard output goes to that file, and only its standard error is in the result: for output that something else is to read, such as `ssh-config`. Environments the command makes are removed when the scenario ends. A non-zero exit fails unless check=False. The command line comes from --cli (bin/wei by default; inside the podman environment it is copied in).

#### `cli_output`

`cli_output(handle)`

The output (stdout and stderr together) that a command started with cli_start has written so far.

#### `cli_signal`

`cli_signal(handle, signal="INT")`

Sends a signal to a command started with cli_start: INT is Ctrl-C. For a command on a terminal (tty=True) it is the command itself that gets it, not the terminal's own process.

#### `cli_start`

`cli_start(*args, cwd="", stdin="", env=None, tty=False)`

Starts the command line in the background, as cli() would, and returns a handle for cli_output, cli_signal and cli_wait. `stdin` is typed to it after a second. With tty=True it runs on a pseudo-terminal (as `script` makes one), so that it behaves as in a terminal: colour is off (NO_COLOR) but `ssh` and `destroy` see a terminal. Environments it makes are removed when the scenario ends.

#### `cli_wait`

`cli_wait(handle, timeout=300, check=True)`

Waits for a command started with cli_start to end and returns {code, output}, as cli() does. A non-zero exit fails unless check=False; a command still running after `timeout` seconds fails the scenario.

#### `client_cert`

`client_cert(name)`

Makes a self-signed client certificate and key (ECDSA P-384) in a temp_dir(). Returns {cert_pem, key_pem, cert_file, fingerprint}; fingerprint is the SHA-256 Incus shows. Trusting it with Incus is the scenario's business (`incus config trust add-certificate`), and so is removing the entry (on_cleanup).

#### `daemon_config`

`daemon_config(yaml)` (needs `daemon-config`)

Replaces the daemon's config.yaml with the text and restarts the daemon. Returns when the daemon answers, which may be before Incus is ready (or ever, if the configuration under test makes setup fail): use wait_ready() to wait for Incus. The next env_reset (or the end of a scenario that used one) brings back the default configuration.

#### `daemon_kill`

`daemon_kill()` (needs `daemon-control`)

Kills the daemon with SIGKILL, with no chance to clean up, and returns once it is back (its supervisor starts it again).

#### `daemon_log`

`daemon_log(since="scenario")`

The daemon's log. since="scenario" (the default) is what it logged since this scenario began; "all" is everything the target has. On failure the report includes the scenario's part of it anyway.

#### `daemon_pid`

`daemon_pid()` (needs `daemon-control`)

The daemon's process id, to prove that a restart happened.

#### `daemon_restart`

`daemon_restart()` (needs `daemon-control`)

Restarts the daemon cleanly (SIGTERM, as systemctl restart does) and returns once it answers again.

#### `daemon_start`

`daemon_start()` (needs `daemon-control`)

Starts the daemon after daemon_stop() and returns once it answers.

#### `daemon_stop`

`daemon_stop()` (needs `daemon-control`)

Stops the daemon cleanly (systemctl stop) and returns how long that took, in seconds. Nothing answers until daemon_start(); a scenario that stops the daemon and ends without starting it is repaired by the harness, which starts it for the cleanup.

#### `describe`

`describe("one sentence")` (read before the run)

Says what the scenario shows. Required, once, at the top level, with a string literal: the runner reads it before running anything.

#### `desktop_apps`

`desktop_apps(env, machine, query="", running=False)` (API)

Lists the applications of the machine's menu and the programs that have windows (GET .../desktop/apps): [{id, name, comment, running, windows, ...}]. `query` keeps those whose names, descriptions, categories or keywords have every word; `running` those that have a window.

#### `desktop_close`

`desktop_close(env, machine, window, wait_ms=0)` (API)

Asks a window to close, as its close button does (POST .../desktop/:close). Returns {outcome, window, dialogs}: outcome is closed, dialog (the program asked a question: dialogs) or nothing.

#### `desktop_install_deps`

`desktop_install_deps(env, machine)` (API)

Installs what the machine's desktop is missing (POST .../desktop/:install-deps), waits for the operation and returns it. Nothing else installs anything: opening a desktop never does.

#### `desktop_keymap`

`desktop_keymap(env, machine, keymap)` (API)

Changes the keyboard layout of the machine's running desktop (POST .../desktop/:keymap) and returns the desktop as the screens list shows it: {kind, keymap, size, ...}. The screens that are open stay open.

#### `desktop_launch`

`desktop_launch(env, machine, app="", command=[], wait_ms=0)` (API)

Starts an application (`app`, an id from desktop_apps) or a command (`command`, an argument list run without a shell) on the machine's desktop and waits for its window (POST .../desktop/:launch). Exactly one of the two. Returns {outcome, window, windows, via, running, exit_code, output}: outcome is window, existing, nothing or exited.

#### `desktop_stop`

`desktop_stop(env, machine)` (API)

Stops the machine's desktop and the programs on it; the sessions that show it end.

#### `desktop_switch`

`desktop_switch(env, machine, window)` (API)

Raises a window with its dialogs and gives it the keyboard (POST .../desktop/:switch). Returns {window, focus, raised, children}: focus is what has the keyboard then, an open dialog instead of its parent.

#### `desktop_windows`

`desktop_windows(env, machine)` (API)

Lists the windows of the machine's desktop, the lowest first (GET .../desktop/windows): {revision, windows: [{id, title, app, last_use, ...}]}.

#### `destroy`

`destroy(env, wait=True, **request)` (API)

Deletes the machines (not the environment). The keyword arguments are the fields of the request body (machines, provision, only, parallel, force, ...). With wait=True (the default) it follows the operation to its end and returns it, as a dict with status, error, events, output, steps and ok; an operation that does not succeed fails the scenario (or is returned, with failed=True, under expect_fail). With wait=False it returns as soon as the operation has started.

#### `direct_dns`

`direct_dns(env, machine, name, qtype="A", server="", tcp=False, bind="", timeout=40, wait=True)` (needs `egress`)

A program in the machine asks a DNS server for a name by itself (A, AAAA, TXT, MX, CNAME, HTTPS, PTR, NS or ANY), from the source address bind if given. server is the address to ask (default: the machine's own resolver, first line of /etc/resolv.conf); asking any other address makes no difference with the transparent way out, because the host redirects every DNS request to its resolver. Returns {rcode (NOERROR, NXDOMAIN, REFUSED, SERVFAIL...), answers, truncated, server, error, kind, elapsed}. An unknown name waits for a person, so wait=False returns a handle for proxy_wait. Runs in the machine of a real target only.

#### `direct_http`

`direct_http(env, machine, host, port=80, path="/", hostname="", tls=False, sni="", bind="", timeout=40, wait=True)` (needs `egress`)

A program in the machine with no proxy settings makes a plain HTTP request (or, with tls, an HTTPS one, not checking the certificate) to host:port, the way any program does: host is looked up with the machine's resolver and the connection goes by its default route. On the machines with the transparent way out that is the host's resolver and its redirect. hostname is the Host header (default host); bind is a source address to use. Returns {status, body (the first 4 KiB), length, error, kind (reset, refused, timeout, resolve, unreachable), elapsed}: a connection that the host denies is reset, so error and kind say so. wait=False returns a handle for proxy_wait. Runs in the machine of a real target only.

#### `direct_resolve`

`direct_resolve(env, machine, name, timeout=40)` (needs `egress`)

A program in the machine looks a name up with the system's resolver (getaddrinfo, as every program does). Returns {addresses, error, kind}: kind resolve is a name that did not resolve. Runs in the machine of a real target only.

#### `direct_tcp`

`direct_tcp(env, machine, host, port, send="", bind="", timeout=10, wait=True)` (needs `egress`)

A program in the machine with no proxy settings opens a TCP connection to host:port, sends `send` if given, and reads once. Returns {connected, data, closed, error, kind, elapsed}: connected is true when the handshake finished (with the transparent way out the host accepts and holds a connection that waits for a person, so connected does not mean allowed; a read that fails with kind reset means it was denied). Runs in the machine of a real target only.

#### `direct_udp`

`direct_udp(env, machine, host, port, send="x", bind="", timeout=4)` (needs `egress`)

A program in the machine sends one UDP datagram to host:port and waits for a reply. Returns {sent, reply, data, kind}. Nothing but DNS leaves an isolated machine over UDP, so a reply from a public address means the way out leaks. Runs in the machine of a real target only.

#### `env_delete`

`env_delete(env, volumes="")` (API)

DELETE the environment (the daemon refuses while machines exist). `volumes` is "keep" or "delete": what becomes of its volumes, which the daemon asks for when it has any.

#### `env_get`

`env_get(env)` (API)

GET the environment with its machines' live state.

#### `env_put`

`env_put(machines, name="", project="", owner=None, host_steps=None, update=None, plugins=None, gossip=None)` (API)

Stores an environment: the equivalent of what the CLI sends after reading a Vagrantfile. `machines` is a list of machine dicts (see lib/spec.star for helpers). The name is made unique (it starts with e2e- and carries the run id), the project folder defaults to a temp_dir(), and the environment is destroyed and forgotten when the scenario ends. Returns {name, project, owner, machines}; pass the returned dict's name to the other builtins. update=env (a dict env_put returned) puts a new spec under the same name, project and owner. plugins=[names or {name, sha256, url}] is what a Vagrantfile's `config.wei.plugins` says: proposals for a person (a third-party package by the digest of its file), never turned on, installed or fetched by the spec. gossip=[remote dicts] is what `config.wei.gossip.remotes` says (name, url, fetch, push): proposals that a person confirms, with no credential and nothing in force until then.

#### `env_reset`

`env_reset(pool="dir", network=True, profile="full", https="", daemon_config="", privileged="auto", btrfs_mount=False, start_daemon=True)` (needs `reset`)

Wipes Incus and the daemon's state and sets both up again as asked (the podman environment's envctl): pool dir, btrfs or none; the incusbr0 network; the default profile full or empty; an Incus HTTPS address ("" keeps envctl's default 127.0.0.1:8443, "none" turns it off); the daemon's config.yaml text; whether containers are privileged (auto: only if unprivileged ones cannot run). Everything in Incus is gone afterwards, so a scenario that calls it must not share the target with anything else: only targets with the `reset` capability allow it. After such a scenario the runner restores the default setup.

#### `env_snapshot_delete`

`env_snapshot_delete(env, name, wait=True, **request)` (API)

Deletes the snapshot of that name from every machine that has it. With wait=True (the default) it follows the operation to its end and returns it as a dict (status, error, events, output, steps, ok, ...); one that does not succeed fails the scenario, or is returned with failed=True under expect_fail. With wait=False it returns as soon as the operation has started.

#### `env_snapshot_restore`

`env_snapshot_restore(env, name, wait=True, **request)` (API)

Stops the machines, restores their snapshot of that name, and starts them. The keyword arguments are the request body: machines (default every machine that exists), start (default True), provision (auto, always, never). With wait=True (the default) it follows the operation to its end and returns it as a dict (status, error, events, output, steps, ok, ...); one that does not succeed fails the scenario, or is returned with failed=True under expect_fail. With wait=False it returns as soon as the operation has started.

#### `env_snapshot_save`

`env_snapshot_save(env, name, wait=True, **request)` (API)

Saves a snapshot of several machines under one name, all or nothing. The keyword arguments are the request body: machines (default every machine that exists), force (replace same-named snapshots), pause (default True: freeze the running machines while the snapshots are made). With wait=True (the default) it follows the operation to its end and returns it as a dict (status, error, events, output, steps, ok, ...); one that does not succeed fails the scenario, or is returned with failed=True under expect_fail. With wait=False it returns as soon as the operation has started.

#### `env_snapshots`

`env_snapshots(env)` (API)

Lists the environment's snapshots grouped by name: [{name, created_at, complete, machines: [{name, created_at}]}], oldest first. `complete` says every machine that exists has it. Temporary snapshots (provision-tmp-*) are never listed.

#### `env_spec`

`env_spec(env)` (API)

GET the stored spec as the API returns it: sensitive values are redacted.

#### `envs`

`envs()` (API)

GET /environments: every environment the daemon knows, not only the scenario's.

#### `events`

`events(count=0, until="", timeout=5)` (API)

Listens to the live state stream (GET /events) and returns what arrived, each as a dict with at_ms (milliseconds since the call). It stops after `count` events, at the first event whose kind is `until` (snapshot, environment, environment_removed, operation, boxes, server), or when `timeout` seconds have passed.

#### `fail`

`fail(message)`

Fails the scenario.

#### `fake_catalog`

`fake_catalog(offline=False, flaw="")` (needs `egress`)

Two things the fake target's catalogue and plugin images do on request, for the scenarios of the image of a plugin made from a box (plugin_box_image): offline=True makes every build of a catalogue box fail as on a host with no network (the build machine can't reach its package mirror); flaw names what is wrong with the box the plugins look at next, so that the checks of the image run against an image that is not a good one: vm (a virtual machine), arch (another architecture), unmarked (not marked as the plugin's image); profile, nic, device, raw-lxc (what the container made from it has); no-git, old-git, no-account, init-starting, nics, no-loopback (what the program finds inside). flaw="" and offline=False take both away. The target's own fake only: it is an error on the others, whose boxes are real. The markers are removed when the scenario ends.

#### `fake_obi_installed`

`fake_obi_installed(installed)`

Says whether the optional package wei-obi is installed on the computer the fake daemon pretends to be: it is, until this says it is not, and then turning eBPF tracing on is refused with 409 and the code obi_not_installed, the message naming the package. The fake target only.

#### `fake_obi_send`

`fake_obi_send(env, machine, signal, body, json=True, hex=False)`

Plays OBI (OpenTelemetry eBPF Instrumentation) exporting one OTLP/HTTP request for a machine whose eBPF tracing is on: signal is "traces" or "metrics", body the bytes of the request (with hex=True, body is their hex). In a container the request comes to the daemon's loopback listener with the machine's token, in a virtual machine through the guest agent's receiver; either way the daemon passes it on unread, stamped with the machine the channel belongs to, whatever the body says. Returns {ok, result}: ok is False, and result says why, when OBI does not trace the machine (the switch is off, telemetry is off, it is not running or it is unsupported). The fake target only: the fake engine takes the request from a folder.

#### `fake_obi_unsupported`

`fake_obi_unsupported(env, machine, reason)`

Makes the fake engine say that OBI can't run for the machine, with this reason (an old kernel, no BTF); an empty reason takes it back. The fake target only.

#### `fake_old_agent`

`fake_old_agent(env, machine, old=True)` (needs `egress`)

Makes the guest agent of a machine of the fake target one of an older build that has no `egress-ca/1` (it can't put a CA in a trust store), or, with old=False, a current one again. The machine's real agent can't be made old, so this runs on the fake target only (it is an error on the others). The marker is removed when the scenario ends.

#### `fake_otlp_send`

`fake_otlp_send(env, machine, signal, body, json=True, hex=False)`

Plays an application in a machine that sends one OTLP/HTTP request to the guest agent's receiver (127.0.0.1:4318): signal is "logs", "traces" or "metrics", body the bytes of the request (with hex=True, body is their hex, for bytes that are no text: the daemon must pass on whatever the guest sends, unread), json says whether it is OTLP/JSON or OTLP/protobuf. Returns {ok, result}: ok is False, and result says why, when nothing listens in the machine (its telemetry is off or has no destination, or it does not run), as a refused connection would. The fake target only: the fake engine takes the request from a folder and hands it to the router of the daemon, as the real engine does with what the agent sent over its stream.

#### `fake_plugin_folders`

`fake_plugin_folders(env, plugin)` (needs `egress`)

Where, on the computer, the fake target keeps what a third-party plugin's container and volumes hold: {root: path, volumes: {volume: path}}. The daemon writes it when it looks at the plugin's folders (to keep the soft disk limit), a moment after the plugin runs. A scenario writes files there as the plugin would (a real Incus has its own folders, and the plugin writes them from inside). The fake target only.

#### `fake_plugin_pool`

`fake_plugin_pool(driver="")` (needs `egress`)

Says which storage driver the fake target's pool has for the plugins' containers: "dir" (the default; it accepts a disk size and enforces none, so a third-party plugin's review says the limit is soft) or "btrfs" (it enforces them). The marker is removed when the scenario ends; driver="" takes it away. The fake target only: a real Incus has the pool it has.

#### `follow_events`

`follow_events(handle)`

What a background follower has received so far, as an operation dict (status running until it ends). Does not wait.

#### `follow_wait`

`follow_wait(handle, want="succeeded", timeout=600)`

Waits for a background follower to see the operation end, and returns it judged like op_wait.

#### `free_port`

`free_port()`

A TCP port nothing listens on, which the scenario may forward. The harness checks at the end that it is not left listening.

#### `getenv`

`getenv(name, default="")`

An environment variable of the runner.

#### `guest_cert`

`guest_cert(env, machine, *args, check=True)` (API)

Plays a program of the machine that runs `wei-agent cert get|list|rm ...` (as root, in the machine, through Incus on a real target; on the fake target here, the command of the machine's real guest agent, with the machine's own folders, and a `--dir` is a path inside the machine's file system). `get NAME [--name N]... [--dir DIR] [--owner USER] [--reload CMD] [--client]` makes a key in the machine, has the environment's `certs` plugin issue a certificate for the machine's own names and writes cert.pem, key.pem, chain.pem, fullchain.pem and root.pem in /run/wei-agent/certs/NAME (or DIR); the agent renews it at 2/3 of its life. `list [--json]`, `rm NAME`. Returns {code, output, stdout, stderr}. A non-zero exit fails unless check=False.

#### `guest_exec`

`guest_exec(env, machine, script, check=True, timeout=180)` (needs `incus`, API)

Runs a shell script inside the machine as root, through Incus (not through the agent: the machine is looked at from outside, the way the daemon does not), and returns {code, output}.

#### `guest_file`

`guest_file(env, machine, path)` (API)

Looks at a path of the machine from outside (through Incus on a real target; on the fake target, in the folder where the guest agent writes the machine's files) and returns {exists, kind (file, dir, dangling, or empty), mode (octal, of what a link leads to), owner, link (where the path points, when it is a link), fstype (the file system's type, on a real target: tmpfs for a secret), content (of a regular file)}.

#### `guest_git`

`guest_git(env, machine, script, check=True, timeout=180)` (API)

Runs a shell script in the machine's home folder where Git is: what a scenario does with the repository there (init, commit, push, fetch, ls-remote). On a real target it is a shell in the machine as root through Incus (Git must be installed there); on the fake target it is the host's shell and Git, in a home folder of the machine's own, with the machine's Git configuration (the trust that `guest_gossip(env, machine, "setup")` set) and the name of the repository mapped to the machine's relay, as the machine's hosts file does. Returns {code, output} (both streams); a non-zero code fails unless check=False.

#### `guest_gossip`

`guest_gossip(env, machine, *args, check=True)` (API)

Plays a program of the machine that runs `wei-agent gossip setup|push|fetch|gather|status ...` (docs/gossip.md): Git set up for the environment's own repository at https://gossip.<zone>:<port>/. `setup [-repo DIR] [-dir DIR] [-scope system|global]` fetches the environment's root through the plugin's socket, saves it, and tells Git to trust it for that URL only (and with -repo adds the remote `gossip`: fetch from /all.git, push to /me.git); `push ARGS` and `fetch ARGS` are `git push gossip ARGS` and `git fetch gossip ARGS`; `status` says the URL and whether the repository answers; `gather [-C DIR]... [-notes PATH=NAME]... [-private NAME]... [-skip PATH]... [-dry-run]` makes the snapshots of the trees and notes sources (the machine's spec says which when none is given), sends them to the machine's own place and has the plugin compose `wei/notes` (a path of -C, -notes or -skip is relative to the home, as it is to /root on a real target; a spec's paths are what `guest_home` says). On a real target it runs in the machine as root through Incus; on the fake target it is the command of the machine's real guest agent, as a user that is not root with a home folder of the machine's own (a path of -repo, -dir or -C is relative to that home, as it is to /root on a real target), and Git is the host's. Returns {code, output, stdout, stderr}. A non-zero exit fails unless check=False.

#### `guest_home`

`guest_home(env, machine)` (API)

The home folder of the programs that `guest_gossip` and `guest_git` run in the machine: where a scenario's files are, and the absolute path that a machine's `gossip` settings (paths, notes) name. A real target: /root; the fake target: a folder of the machine's own.

#### `guest_plugin`

`guest_plugin(env, machine, *args, relay="", stdin="", check=True)` (API)

Plays a program of the machine that runs `wei-agent plugin call|connect ...` (as root, in the machine, through Incus on a real target; on the fake target here, against the socket or loopback port that the machine's real guest agent made for the relay named by `relay`, and a -socket or -tcp among the arguments is dropped). `call [-H 'Name: value'] [-data TEXT|-] [-i] PLUGIN METHOD PATH` prints the answer's body (with -i the status line and headers first) and exits 0 for a 2xx, 22 for another status, 1 when there is no socket; `connect [-tcp HOST:PORT] [PLUGIN]` copies `stdin` to a stream endpoint and the endpoint to the output. Returns {code, output, stdout, stderr}. A non-zero exit fails unless check=False.

#### `guest_skills`

`guest_skills(env, machine, *args, check=True)` (API)

Plays a program of the machine that runs `wei-agent skills list|link|unlink ...` (docs/guest-agent.md): the skills that a plugin gives the machines' coding agents are folders at /usr/share/wei/skills/PLUGIN/SKILL, and `link -repo DIR` makes the links DIR/.agents/skills/PLUGIN-SKILL and DIR/.claude/skills/PLUGIN-SKILL to them (`-home` does the same in ~/.claude/skills), `unlink` takes away the links it made and no other file. On a real target it runs in the machine as root through Incus; on the fake target it is the command of the machine's real guest agent over the machine's own folders, with a home folder of the machine's own (a path of -repo is relative to that home, as it is to /root on a real target). Returns {code, output, stdout, stderr}. A non-zero exit fails unless check=False.

#### `guest_volume`

`guest_volume(env, machine, *args, check=True)` (API)

Plays a program of the machine that runs `wei-agent volume ...` (mount NAME [PATH], unmount NAME, list), as root, in the machine (through Incus on a real target; on the fake target here, against the machine's real socket). Returns {code, output}: the output is what the program printed, to the terminal and to the error stream.

#### `guest_volume_start`

`guest_volume_start(env, machine, *args)` (API)

Starts `wei-agent volume ...` in the machine as guest_volume does, but does not wait for it: a request for a volume waits for a person's answer, which the scenario gives through the API while it waits. Returns a handle for guest_volume_wait.

#### `guest_volume_wait`

`guest_volume_wait(handle, timeout=150, check=True)` (API)

Waits for what guest_volume_start began to end and returns {code, output} as guest_volume does. A non-zero exit fails unless check=False.

#### `halt`

`halt(env, wait=True, **request)` (API)

Stops the machines. The keyword arguments are the fields of the request body (machines, provision, only, parallel, force, ...). With wait=True (the default) it follows the operation to its end and returns it, as a dict with status, error, events, output, steps and ok; an operation that does not succeed fails the scenario (or is returned, with failed=True, under expect_fail). With wait=False it returns as soon as the operation has started.

#### `http`

`http(method, url, body="", headers=None, timeout=30, unix="")`

Makes one HTTP request from the runner and returns {status, headers, body, json}. A status of 400 or more is a result, not a failure (assert on it); only not getting an answer fails. `unix` sends it over that Unix socket (the URL's host is then ignored).

#### `http_get`

`http_get(url, retries=5, timeout=10, headers=None)`

GET from the runner. A refused or reset connection is retried (a forwarded port may take a moment); an HTTP status never is. Returns the same dict as http().

#### `incus`

`incus(*args, check=True, timeout=180)` (needs `incus`)

Runs the incus command-line client with the arguments, as given (no shell quoting needed), and returns {code, output}.

#### `incus_objects`

`incus_objects(*paths)` (needs `incus`)

Incus API objects by path, as a dict path -> object, with the fields that change by themselves (used_by, status, last_used_at) removed, for comparing before and after.

#### `incus_query`

`incus_query(path, method="GET", data=None)` (needs `incus`)

Calls Incus's own REST API through `incus query` and returns the reply's metadata as a value (None when it is empty). `data` is sent as the JSON body.

#### `instance`

`instance(env, machine)` (API)

The name of the Incus instance behind a machine.

#### `keyboard_layouts`

`keyboard_layouts()` (API)

Lists the keyboard layouts a desktop can have (GET /keyboard-layouts): [{id, description, indicator, languages, countries, extra}], ids in xkb's form ("de", "de(nodeadkeys)").

#### `leftovers`

`leftovers()` (needs `incus`)

What a snapshot operation leaves on an instance only when its cleanup failed: temporary snapshots (provision-tmp-*, never listed by the API) and pause marks (user.wei.paused). A list of strings, empty when there are none. The end of every scenario checks it, before the machines are destroyed, and fails the scenario if something stays for 20 s.

#### `log`

`log(*values)`

Writes to the scenario's log.

#### `machine_add`

`machine_add(env, box, name, wait=True, **request)` (API)

Adds a machine to an environment that box_launch made: POST /environments/{env}/:add-machine. `box` is a box's id (boxes() lists them); `name` the new machine's name, used as given (all three are positional). Fields: cpus, memory_mib, disk_gib, forwarded_ports, egress, forward_agent, parameters, plugin_machines. The operation is `up` for that machine alone. A refusal is an error to catch with `can_fail`; the machine stays in the environment when its `up` fails.

#### `mcp_call`

`mcp_call(mcp, tool, args={}, timeout=60, save_pictures="")` (API)

Calls an MCP tool and returns {text, is_error, pictures}: the reply's text, whether the server marked it as an error, and the pictures in it as a list of {mime, bytes, width, height, colors (how many distinct colours, up to 1000), rgb_hash (a hash of the colours, the same as screen_picture's of the same pixels)}. save_pictures, a path prefix, also writes each picture to prefix-N.png on the host (for collecting real pictures for tests). A protocol error (no such tool, wrong arguments) fails the scenario.

#### `mcp_close`

`mcp_close(mcp)` (API)

Ends an MCP session. The terminals it opened stay with the daemon until they are closed or idle.

#### `mcp_connect`

`mcp_connect(protocol="")` (API)

Connects the Go MCP SDK's client to the daemon's /mcp endpoint on the Unix socket, as an AI client does, and returns {id, tools}: the tools the server offers. protocol asks for an older protocol version such as "2025-11-25"; empty is the newest the SDK speaks. Sessions still open when the scenario ends are closed.

#### `mcp_connect_web`

`mcp_connect_web(name, allow=["terminal", "screen"])` (API)

Makes a token of the daemon's MCP endpoint (named `name`, for every environment, the tools of `allow`) and connects the Go MCP SDK's client to /mcp on the web UI's listener with it as a bearer token, as an AI client on another computer does: the way a person's AI clients page names it is the token's name. Returns {id, tools, token_id}; use `id` with mcp_call. The secret is never returned or logged. The token is revoked, and what it opened ended, when the scenario ends; mcp_close ends the connection only.

#### `mcp_exchange`

`mcp_exchange(env, machine, calls, timeout=60)` (API)

Plays the AI agent inside a machine: runs `wei-agent mcp` of the machine (in the machine, through Incus, on a real target; here, against the machine's real socket, on the fake target), sends `initialize` and then the calls, one after the other without waiting for answers, and returns {init, replies, other, stderr}. `calls` is a list of {"method": "tools/list"}, {"tool": name, "arguments": {...}} (a tools/call) or {"raw": line} (a line sent as it is). `replies` has the JSON-RPC answer of each call, in the same order ({result} or {error}); a call without an answer has an error with the message "no answer". The calls run at the same time, and what is not answered within about ten seconds after the last is lost: a scenario that needs a handle first (a terminal's) makes one exchange per step. The endpoint must be up: turn it on (PUT .../introspection {"enabled": true}) and wait until its state is connected.

#### `mcp_screens`

`mcp_screens()` (API)

Lists the screens that MCP clients hold (GET /mcp/screens), the way a person sees them: {id, environment, machine, kind, owner, client, state, reason, width, height, ...}. Ended screens stay listed for a few minutes, with the reason.

#### `now`

`now()`

Seconds since the Unix epoch, as a float.

#### `on_cleanup`

`on_cleanup(script_or_function, early=False)`

Registers something to run when the scenario ends, passed or failed, last registered first: a shell script (run on the target host) or a function. Use it for whatever the scenario creates outside the daemon (an Incus instance, a trust entry); environments, boxes and temp_dir()s are removed by the harness without it. Normally it runs after the environments are removed. early=True runs it before, for something the scenario broke on purpose and the daemon needs mended to clean up (a mount over a machine's storage).

#### `op_events`

`op_events(op, timeout=2)` (API)

What an operation has said so far, for looking at a running one: follows the stream for up to `timeout` seconds and returns the operation (status running if it has not ended) with its events and output.

#### `op_follow`

`op_follow(op)` (API)

Starts following an operation in the background (with the client's own reconnecting, as the CLI does) and returns a handle for follow_events and follow_wait. Use it to do something to the daemon or the operation while it is being watched.

#### `op_get`

`op_get(id)` (API)

GET one operation, without its events.

#### `op_output`

`op_output(op, machine="", provisioner="", stream="")`

The output text of an operation (from its events), narrowed to a machine, a provisioner or a stream (stdout, stderr).

#### `op_wait`

`op_wait(op, want="succeeded", timeout=0)` (API)

Follows an operation (from the first event) to its end and returns it with all its events and output. `want` is the status it must end in: succeeded, failed, cancelled or any. With a timeout, an operation still running at that time is returned with status running instead of waited for.

#### `ops`

`ops(env="", limit=0, machine="")` (API)

Lists recent operations, newest first. With `machine` (of `env`, which is then required), only those that covered that machine; the filter applies before `limit`.

#### `origin_client_cert`

`origin_client_cert(origin, name="wei-client", days=30, key="ecdsa", rogue=False)` (needs `egress`)

Makes a client certificate for a person to import (the daemon holds it and presents it to a server that asks): an origin started with client_auth has an authority of its own that issues them, and accepts only what it issued. days says how long it is valid (a negative number: it ended long ago), key is ecdsa, rsa or ed25519, and rogue=True signs it with another authority that the origin does not know, so that the origin refuses it. Returns {certificate, key} (PEM; the key is PKCS#8 and not encrypted) and `subject`.

#### `origin_file`

`origin_file(origin, path, body="", status=200, location="")` (needs `egress`)

Makes an http or https origin answer one path with bytes (body: for a third-party package, plugin_pack's or plugin_sign's `body`) and a status, or, with location, with a redirect to it (status 302 unless it is given). It is how a scenario stands for a place a package is published, for the daemon's own fetch (POST /plugin-packages/:fetch). The answer carries Content-Length and no content encoding.

#### `origin_git_commit`

`origin_git_commit(origin, branch="main", file="README", content="", message="")` (needs `egress`)

Adds a commit to a branch of a git origin's repository (a file with content; the branch is made when it is not there) and returns the commit's id. The repository is `https://<name>/org/repo.git`; the origin asks for the token it was started with (extra) as a bearer or a basic password.

#### `origin_git_delete`

`origin_git_delete(origin, branch)` (needs `egress`)

Deletes a branch of a git origin's repository.

#### `origin_git_log`

`origin_git_log(origin, ref)` (needs `egress`)

The commits of a ref of a git origin's repository, oldest first, each {commit, tree, parents, author, author_email, committer, committer_email, subject, message, signed, signer, signature}. `signature` is `none` (not signed), `valid` (OpenSSH's `ssh-keygen -Y check-novalidate -n git` accepts it over the commit as it is without its signature) or `invalid`; `signer` is the fingerprint of the key it names (`SHA256:...`). It is how a scenario sees that a pushed commit keeps its author, has the person as committer, and is signed by the key of the test agent.

#### `origin_git_refs`

`origin_git_refs(origin)` (needs `egress`)

The refs of a git origin's repository as {ref: commit}: what it holds now, after the pushes it received (a scenario of a push looks here to see that a refused push sent nothing).

#### `origin_requests`

`origin_requests(origin)` (needs `egress`)

What an origin has seen so far: a list of {kind, host, method, path, sni, bytes}, in order (for an https origin also `auth`, `headers` and, when its client_auth had the connection present a certificate, `client`). An empty list is how a scenario shows that nothing reached the origin.

#### `origin_start`

`origin_start(name="", kind="http", port=0, addr="", names=[], extra="", trusted=True, client_auth="")` (needs `egress`)

Starts a server that stands for the internet, and tells the daemon's egress seam (the build for tests) where it is: a public-looking address that the daemon's policy treats as any other public address, and, with name, a DNS name that resolves to it. kind is git (an https origin that serves one git repository, `/org/repo.git`, with git's smart-HTTP backend and asks for the token in extra, as a bearer or a basic password: origin_git_commit and origin_git_delete change it, origin_requests shows what each request carried), http (answers `origin <Host> <METHOD> <path>` and the extra text; /bulk/N sends N bytes; /slow/N answers after N seconds; /echo sends the body back), https (the same over TLS 1.2+ with HTTP/1.1, with a certificate for name and names that the daemon's seam trusts, so that a rule that inspects can verify it; origin_requests then also has `auth` and every `headers` of each request that reached it), tls (a self-signed certificate for name and names; answers `hello from <SNI> ...`) ssh (sends an SSH banner) or forward (passes every connection to a real server named by extra, `host:port`, and records one `forward` request for each; it is how a scenario lets a build reach a real package mirror and nothing else, and it needs the `internet` capability to be of use). addr reuses an address (another port, another name) of an earlier origin; without it a new one is taken. port defaults to 80 for http, 443 for https and tls, 22 for ssh and 80 for forward. trusted=False (https only) leaves the certificate out of what the daemon trusts, so that the host cannot verify the server: it is how a scenario makes an upstream whose authority the host does not know. client_auth (https only) makes the server ask its clients for a certificate: `request` goes on without one, `require` refuses a client that has none, or one that the origin's own client authority did not issue (origin_client_cert makes them; origin_requests then has the `client` common name of what a request's connection presented). Returns {id, name, addr, port, kind}, and for https and tls also `certificate` (PEM) and `spki_sha256` (hex SHA-256 of the key, what a pin names). Everything is removed when the scenario ends. Nothing of the real internet is contacted, except by a forward origin: the build for tests reaches only what the origins file lists.

#### `origin_stop`

`origin_stop(origin)` (needs `egress`)

Stops an origin: its address stays mapped, and nothing listens there, so a connect fails as to a host that is down.

#### `os_api`

`os_api(path, method="GET", data=None)` (needs `osapi`)

Calls the IncusOS-compatible API through incusd: `incus query /os<path>`, so os_api("/1.0/system/network") asks for /os/1.0/system/network. Returns the metadata.

#### `osapi_environment`

`osapi_environment(https="", daemon_config="")` (needs `osapi`)

Makes sure the IncusOS-compatible API is served, and Incus listens on the HTTPS address if one is given. Where the target may be reset, it does what env_reset(https=..., daemon_config=...) does. Where it may not (the host target), it changes nothing: the machine's own daemon must already serve the API (the capability osapi says so) and its Incus must already listen on the address, or the scenario is skipped.

#### `package`

`package(env, machine, box, wait=True, **request)` (API)

Turns a machine into a box (fields of the request: live, stop_first, suggested_plugins; a running machine needs live or stop_first). The box is removed when the scenario ends.

#### `page_allow`

`page_allow(page, kind, status=0, method="", path="", text="", why="", required=True)` (needs `browser`)

Says that the page is going to do something that would fail the scenario, and what: without this, a script error (kind "script"), a blocked resource ("csp"), an error message in the console ("console"), a request that failed ("request"), an HTTP response of 400 or more ("http", with status, method and a part of the path), a WebSocket error ("websocket") or a crash of the page fail the scenario by themselves. `text` is a regular expression for the message. What was expected must happen: an expectation that never comes true fails the scenario too, unless it says required=False (the thing is allowed, not required: it depends on timing the scenario cannot decide), which needs `why` to say why. `why` is for the reader of the scenario.

#### `page_canvas_events`

`page_canvas_events(page)` (needs `browser`)

What the page did to the screen's canvas since it loaded: a list of {t (ms), op ("added" or "removed"), picture (it had one), name, node (what was added or removed: the canvas or a container of it), parent}. A canvas that shows a picture should never be removed.

#### `page_check`

`page_check(page, role, name="", checked=True, exact=True, within=None, timeout=10)` (needs `browser`)

Ticks or unticks a checkbox (or radio). role (a button, link, tab, heading, textbox, dialog, ...) and name (its accessible name: the text a person reads, exactly; exact=False takes a part of it); within={"role": ..., "name": ...} looks inside another element. Zero matches wait up to `timeout` seconds; several matches are an error that lists them.

#### `page_click`

`page_click(page, role, name="", exact=True, within=None, timeout=10)` (needs `browser`)

Clicks an element, once it can be clicked (visible, enabled, still). role (a button, link, tab, heading, textbox, dialog, ...) and name (its accessible name: the text a person reads, exactly; exact=False takes a part of it); within={"role": ..., "name": ...} looks inside another element. Zero matches wait up to `timeout` seconds; several matches are an error that lists them.

#### `page_clipboard`

`page_clipboard(page)` (needs `browser`)

Reads the browser's clipboard (the page may, as the browser was given permission).

#### `page_clipboard_set`

`page_clipboard_set(page, text)` (needs `browser`)

Puts text on the browser's clipboard, as another program's copy would.

#### `page_close`

`page_close(page)` (needs `browser`)

Closes the page's browser session. Trouble the page got into that the scenario did not expect fails here, and so does an expectation (page_allow) that never came true.

#### `page_commit_burst`

`page_commit_burst(page, texts, timeout=30)` (needs `browser`)

Commits several texts of an input method one right after the other, with no pause between them (a fast typist or a conversion that commits a phrase in pieces). Like page_compose it waits up to `timeout` seconds for something that takes text to have the focus. What reaches the program is the texts in order, all of them: a check that texts committed within milliseconds are not lost.

#### `page_compose`

`page_compose(page, steps, commit="", timeout=30)` (needs `browser`)

Text from an input method, the way a person typing Japanese makes it: each of `steps` is the composition so far ("に", "にほん"), shown underlined while it is being made, and `commit` is what is finally chosen ("日本語"). It goes to the element that has the focus through the browser's own input-method events, not as key presses. Without commit the composition is cancelled. It waits up to `timeout` seconds for something that takes text to have the focus: a guest's text field gets the viewer's input method only while the guest has a text cursor and the viewer has the keyboard.

#### `page_count`

`page_count(page, role, name="", exact=True, within=None)` (needs `browser`)

How many elements match now, hidden ones included. It does not wait.

#### `page_expect`

`page_expect(page, role="", name="", text="", state="visible", count=-1, exact=True, within=None, timeout=10)` (needs `browser`)

Waits until something is true, or fails with what it saw. With a role: an element found by role (a button, link, tab, heading, textbox, dialog, ...) and name (its accessible name: the text a person reads, exactly; exact=False takes a part of it); within={"role": ..., "name": ...} looks inside another element. Zero matches wait up to `timeout` seconds; several matches are an error that lists them; state is visible (the default), hidden, gone (not in the page at all), present, enabled, disabled, checked, unchecked, editable or focused; text must be part of its text (when several elements have that role and name, the ones with that text are the ones meant: "the alert that says ..."); count says how many elements must match (and then they are not required to be one). Without a role: the page's text must contain `text` (state="gone" waits until it does not). Returns {matches}.

#### `page_fill`

`page_fill(page, role, name="", text="", exact=True, within=None, timeout=10)` (needs `browser`)

Replaces the text of a text box, as a person selecting all and typing does. role (a button, link, tab, heading, textbox, dialog, ...) and name (its accessible name: the text a person reads, exactly; exact=False takes a part of it); within={"role": ..., "name": ...} looks inside another element. Zero matches wait up to `timeout` seconds; several matches are an error that lists them.

#### `page_goto`

`page_goto(page, path)` (needs `browser`)

Goes to a path on the web UI ("/environments/shop/machines/web") and returns the path it ends on. Only paths of the web UI: the browser has no other address.

#### `page_key_down`

`page_key_down(page, key)` (needs `browser`)

Holds a key down ("Shift", "Control", "Alt", "a") on whatever has the focus, until page_key_up lets it go: for what happens while a modifier is held, such as clicking a tab with Shift down. A key still held when the page closes is released with it.

#### `page_key_up`

`page_key_up(page, key)` (needs `browser`)

Lets a key that page_key_down holds go.

#### `page_picture`

`page_picture(page, name)` (needs `browser`)

Saves a picture of the page with the report (evidence/<scenario>/<name>.png) and returns its path. For a person reading the report; scenarios check what a picture must contain, never against a saved one.

#### `page_press`

`page_press(page, key, role="", name="", exact=True, within=None, timeout=10)` (needs `browser`)

Presses a key or a chord ("Enter", "Escape", "Control+a") on an element, or on whatever has the focus when role is empty.

#### `page_reload`

`page_reload(page)` (needs `browser`)

Reloads the page, as the browser's reload button does (a screen session then ends with it, as a person's would), and returns the path.

#### `page_resize`

`page_resize(page, width, height)` (needs `browser`)

Changes the size of the browser window, as a person dragging its corner does.

#### `page_screen`

`page_screen(page, timeout=30)` (needs `browser`)

The viewer in the page: waits until the page shows a machine's screen (the canvas named "Desktop screen" or "Console screen", with a picture) and returns its handle {id, page, width, height, replaced, reattached}: the guest's size in pixels; `replaced` is how many times the page took a canvas that showed a picture out of itself (a person sees a flash and loses clicks: it should be 0), and `reattached` how many times the driver had to look the canvas up again because the page replaced it under an action. Everything the page_screen_* builtins take is in the guest's pixels, whatever size the canvas has on the page (scaled to fit, or the machine resized to it). The mouse and the picture are the browser's own: this tests the page's viewer, not the daemon's SPICE link. A screen that is only watched (an AI client's, shown read only: an image named "Desktop screen, a view that takes no keys") is found too, and can be seen (page_screen_picture, page_screen_hash, the colour and wait builtins) but not acted on: page_screen_click, page_screen_move, page_screen_drag, and page_click, page_press, page_fill and page_check on it fail with "this picture is only watched".

#### `page_screen_click`

`page_screen_click(screen, x, y, button="left", clicks=1)` (needs `browser`)

Moves the mouse to the guest pixel (x, y) and clicks (clicks=2 is a double click).

#### `page_screen_colors`

`page_screen_colors(screen, x=0, y=0, w=0, h=0, top=6)` (needs `browser`)

The colours that fill a region of the picture (the whole screen when w and h are 0), most common first: a list of {rgb: [r, g, b], percent}. For checking that the page shows something other than a blank or one colour.

#### `page_screen_drag`

`page_screen_drag(screen, x, y, x2, y2, button="left", steps=10)` (needs `browser`)

Presses the button at the guest pixel (x, y), moves to (x2, y2) in `steps` moves, and lets go.

#### `page_screen_find`

`page_screen_find(screen, color, tolerance=8, min_pixels=16)` (needs `browser`)

Looks for a colour ([r, g, b] or "#rrggbb", each channel within `tolerance`) in the picture and returns the box that holds every pixel of it, {x, y, w, h, pixels}, in guest pixels, or None when fewer than min_pixels have it. A program that draws blocks of known colours is how a scenario checks the page shows what the guest drew and where.

#### `page_screen_hash`

`page_screen_hash(screen)` (needs `browser`)

A short text that is the same for the same picture: what page_screen_wait_change compares with.

#### `page_screen_info`

`page_screen_info(screen)` (needs `browser`)

The screen now: {width, height} in guest pixels (they change when the machine is resized), {box} where the canvas is in the page (CSS pixels, so the scale is box.width / width), and {session}: the screen session the page has a channel open to (the newest; empty when none), and {cursor}: where the input method sits, {x, y, w, h} in guest pixels, while the guest has a text cursor and the viewer has given its input method the keyboard, otherwise None; and `replaced` and `reattached` as in page_screen.

#### `page_screen_move`

`page_screen_move(screen, x, y)` (needs `browser`)

Moves the mouse to the guest pixel (x, y).

#### `page_screen_pixel`

`page_screen_pixel(screen, x, y)` (needs `browser`)

The colour [r, g, b] the page shows at the guest pixel (x, y), read from the browser's picture of the canvas, so after whatever scaling the page does: use points inside blocks of a colour, not at their edges.

#### `page_screen_save`

`page_screen_save(screen, name)` (needs `browser`)

Saves the browser's picture of the screen (as the page shows it) with the report, evidence/<scenario>/<name>.png, and returns the path.

#### `page_screen_wait_change`

`page_screen_wait_change(screen, since, timeout=30)` (needs `browser`)

Waits until the picture differs from the one with hash `since` (from page_screen_hash or an earlier wait) and returns the new hash. Fails on timeout.

#### `page_screen_wait_still`

`page_screen_wait_still(screen, still_ms=500, timeout=30)` (needs `browser`)

Waits until the picture has not changed for still_ms and returns its hash. A screen with something that always moves (a clock, a blinking cursor with nothing else) never holds still: that fails on timeout, saying so.

#### `page_select`

`page_select(page, role, name="", option="", exact=True, within=None, timeout=10)` (needs `browser`)

Chooses an option of a list (role "combobox" for a select) by the text a person reads. role (a button, link, tab, heading, textbox, dialog, ...) and name (its accessible name: the text a person reads, exactly; exact=False takes a part of it); within={"role": ..., "name": ...} looks inside another element. Zero matches wait up to `timeout` seconds; several matches are an error that lists them.

#### `page_sockets`

`page_sockets(page)` (needs `browser`)

The WebSockets the page has opened since it loaded, oldest first: {path, open, session}, where `path` has no query (a ticket is in it), `open` is whether it is still open, and `session` is the screen session in /screens/<id>/channel (or empty). A page that kept its screen across a change of tab has the same session before and after, and no new socket.

#### `page_text`

`page_text(page, role="", name="", exact=True, within=None, timeout=10)` (needs `browser`)

Reads the text of an element now (of the whole page without a role). An element that is not there is waited for up to `timeout` seconds; what is read is read once, so use page_expect to wait for a text. role (a button, link, tab, heading, textbox, dialog, ...) and name (its accessible name: the text a person reads, exactly; exact=False takes a part of it); within={"role": ..., "name": ...} looks inside another element. Zero matches wait up to `timeout` seconds; several matches are an error that lists them.

#### `page_type`

`page_type(page, text, delay_ms=5)` (needs `browser`)

Presses the keys of a US keyboard that type `text` into whatever has the focus, holding Shift where a person would: a capital or a symbol such as $ goes as Shift and the physical key, which is what a guest's keyboard sees. A character that has no key there (Japanese, accents) is refused by name: it goes through page_compose.

#### `page_url`

`page_url(page)` (needs `browser`)

The path the page is at, without a query or a fragment (they can hold tokens).

#### `plugin_key`

`plugin_key(comment="")`

Makes an Ed25519 key for a publisher, as `ssh-keygen -t ed25519` would. Returns {seed, public, fingerprint, comment}: `seed` (hex) is what plugin_sign signs with, `public` is the line of the .pub file (what POST /plugin-trust takes as `key`) and `fingerprint` is the SHA256:... the daemon and the review show.

#### `plugin_pack`

`plugin_pack(manifest, files=None, readme="", arch="", program=False, check=True)`

Makes a third-party plugin package the way a publisher does: with `wei plugin pack`'s own library (plugin.Pack), from a folder with `plugin.yaml` (the `manifest` text; its images entry is filled in by the pack), an optional README and a root file system (`files`: a dict of path to text, made executable; with program=True the static program of the end-to-end build is put at /opt/probe/probe, which a real Incus needs and the fake target does not). The pack runs the checks the daemon runs at staging, so a manifest or an image it refuses is an error: with check=False the error comes back as {error} instead of failing the scenario. Returns {body, digest, size}: `body` is the package's bytes, to be given to api_request as raw_body with Content-Type application/octet-stream (POST /plugin-packages), and `digest` is its SHA-256.

#### `plugin_package_raw`

`plugin_package_raw(manifest, image=None, package=None, arch="", compress=True, patch_digest=True, program=False)`

Makes a package by hand, to give the daemon what `plugin_pack` would refuse to make. `image` is a list of the entries of the image's tar (dicts of name, type file|dir|symlink|hardlink|fifo, linkname, mode, uid, gid, content, and program=True for a file whose content is the static program of the end-to-end build, to have a copy of it with a mode or an owner of its own; the names are the tar's own, such as rootfs/etc/passwd or ../x), after a metadata.yaml; `package` is a list of more entries of the package's own tar (a folder, a link, a second plugin.yaml, plugin.sig: what the reader must refuse). The manifest's images entry for `arch` is set to the image's digest, unless patch_digest=False (a manifest that lies about its image). program=True adds the static program of the end-to-end build as rootfs/opt/probe/probe (which a real Incus needs). Returns {body, digest, size}.

#### `plugin_sign`

`plugin_sign(package, seed, namespace="wei-plugin", hash="sha512", of=None)`

Signs a package made by plugin_pack the way a publisher does with `wei plugin payload | ssh-keygen -Y sign -n wei-plugin` and `wei plugin sign`: the signature covers the package's payload (the digests of its files, the signature file left out) and is put in the package as plugin.sig. Returns {body, digest, size, fingerprint}: another package (its digest is not the unsigned one's). seed is plugin_key's. namespace and hash (sha256 or sha512) can be changed to make a signature that the daemon must refuse (a namespace other than wei-plugin). With of (another package made by plugin_pack) the signature is the one of that package's payload, put in this package: a signature that is not of the package it is in. Unlike `wei plugin sign` it does not check the signature against the package, so that the daemon is the one that refuses a wrong one.

#### `port_listening`

`port_listening(port)`

Whether something accepts TCP connections on 127.0.0.1:port, on the runner's machine.

#### `provision`

`provision(env, wait=True, **request)` (API)

Runs provisioners on running machines. The keyword arguments are the fields of the request body (machines, provision, only, parallel, force, ...). With wait=True (the default) it follows the operation to its end and returns it, as a dict with status, error, events, output, steps and ok; an operation that does not succeed fails the scenario (or is returned, with failed=True, under expect_fail). With wait=False it returns as soon as the operation has started.

#### `proxy_address`

`proxy_address(env, machine)` (needs `egress`)

The host:port the machine's programs use for the proxy. On a real target it is 127.0.0.1 and the machine's proxy port (inside the machine); on the fake target it is a port of the daemon's own computer.

#### `proxy_connect`

`proxy_connect(env, machine, host, port, tls=False, sni="", send="", proxy_port=0, timeout=40, wait=True)` (needs `egress`)

A program in the machine asks the proxy for CONNECT host:port. status is the proxy's answer (200, or a refusal with egress set to the X-Wei-Egress word). After a 200 the program, with tls, makes a TLS handshake with the server name sni (not checking the certificate), sends `send`, and reads until the server closes: body is the first 4 KiB of what came back, and error says what stopped it (a handshake the host closed, for example). Without tls the bytes are sent as they are. wait=False returns a handle for proxy_wait.

#### `proxy_http`

`proxy_http(env, machine, url, method="GET", body="", body_size=0, headers=None, proxy_port=0, timeout=40, wait=True)` (needs `egress`)

A program in the machine makes a plain HTTP request through the machine's proxy (a request with the whole address, as a program that has http_proxy set sends it). body_size sends that many bytes of "x" instead of body (a body that does not fit a command line). Returns {status, headers, body (the first 4 KiB), length, sha, egress (the X-Wei-Egress of a refusal), error}. A first reach waits for a person, so a scenario that needs to answer the question itself calls it with wait=False, which returns a handle, and collects the result with proxy_wait. proxy_port is the machine's egress.proxy_port (default 3128; the fake target ignores it).

#### `proxy_https`

`proxy_https(env, machine, host, path="/", method="GET", headers=None, requests=None, port=443, ca="", alpn=None, proxy_port=0, timeout=40, wait=True)` (needs `egress`)

A program in the machine makes HTTPS requests to host:port through the machine's proxy (CONNECT), verifying the server's certificate as a program does. ca says against what: empty is the system's trust store of the machine (a machine of a real target has the CA of the environment in it when a rule inspects, which is what this proves; on the fake target, whose program runs on the computer of the scenario, the environment's CA certificate is fetched from the daemon and trusted), `insecure` verifies nothing, any other text is a PEM certificate to trust. The requests are `requests` (a list of {method, path, headers, body}) or the one that path, method and headers make; they share a connection while the server and the host keep it, and `tunnels` says how many CONNECTs it took. alpn lists the protocols the program offers (a program that needs h2 offers ["h2"]). Returns the result of the first request ({status, headers, body (the first 4 KiB), length, egress (the X-Wei-Egress of a refusal), error}), `results` (all of them) and `tunnels`. A refusal of the CONNECT itself is status 403 with egress; a TLS handshake that fails is error. wait=False returns a handle for proxy_wait.

#### `proxy_wait`

`proxy_wait(handle, timeout=60)` (needs `egress`)

The result of a proxy_http, proxy_connect, direct_http, direct_tcp or direct_dns that was started with wait=False; waits for it.

#### `read_file`

`read_file(path)`

Reads a file of the runner's machine.

#### `reload`

`reload(env, wait=True, **request)` (API)

Halts, applies spec changes and starts again. The keyword arguments are the fields of the request body (machines, provision, only, parallel, force, ...). With wait=True (the default) it follows the operation to its end and returns it, as a dict with status, error, events, output, steps and ok; an operation that does not succeed fails the scenario (or is returned, with failed=True, under expect_fail). With wait=False it returns as soon as the operation has started.

#### `remove_all`

`remove_all(path)`

Deletes a file or folder inside a temp_dir() of this scenario. Anything outside is refused: the sandbox, not the argument check, is what makes this safe.

#### `requires`

`requires("incus", "unprivileged")` (read before the run)

Names the capabilities the scenario needs. Where the target lacks one, the scenario is skipped with the reason, and only then.

#### `resolver_dns`

`resolver_dns(env, machine, name, qtype="A", tcp=False, edns=False, timeout=10, wait=True)` (needs `egress`)

A program in the machine asks the machine's own resolver (the agent's, on 127.0.0.57:53) for a name by itself, by UDP or TCP, with an EDNS0 OPT if edns; with wait=False it returns a handle for proxy_wait (a name that waits for a person holds the answer). On a real target it runs in the machine and asks the agent's resolver itself, on 127.0.0.57:53, and not the first nameserver of /etc/resolv.conf: on a machine whose resolution goes through systemd-resolved's stub (127.0.0.53; the agent chooses that or a file of its own by whether the network link is routable at its first look, and both are covered) the answer would be the stub's, which never marks one authoritative and drops the extended errors; what the system path does is for `direct_resolve` and `resolver_ready` (its probe). On the fake target the machine is a guest agent in the daemon's process, and the program asks the address its resolver listens on. Returns {rcode, answers (addresses; for PTR the names, without a final dot), ttls, truncated, authoritative, size, serial (of a SOA answer), authority, ede ([{code, text}]), server, error, kind, elapsed}.

#### `resume`

`resume(env, wait=True, **request)` (API)

Starts suspended machines again. The keyword arguments are the fields of the request body (machines, provision, only, parallel, force, ...). With wait=True (the default) it follows the operation to its end and returns it, as a dict with status, error, events, output, steps and ok; an operation that does not succeed fails the scenario (or is returned, with failed=True, under expect_fail). With wait=False it returns as soon as the operation has started.

#### `retry`

`retry(fn, timeout=30, every=1)`

Calls fn() until it returns without failing, and returns its value. Use it for things that become true eventually. The failure of the last call is reported when the time runs out. Only failures of fn() itself are retried.

#### `screen_close`

`screen_close(screen)` (API)

Ends a screen session (DELETE .../screens/{id}); its channels close with "session closed". Fails with 404 if it has ended already.

#### `screen_key`

`screen_key(view, code, modifiers=[])`

Presses and releases one key, named by its KeyboardEvent.code ("Enter", "F2", "ArrowDown"), with the modifier keys ("ControlLeft", "AltLeft", ...) held around it.

#### `screen_open`

`screen_open(env, machine, kind, width=0, height=0, keymap="", take_over=False, watch=False)` (API)

Opens a screen session (POST .../screens) of kind "console" or "desktop" and returns its handle: {id, kind, environment, machine, expires_at, has_password, read_only, client}. With watch=True it is a read-only view of the screen an AI client holds (fails with 409 and code screen_not_held when none does; `client` is the client's own name for itself); screen_view works on it as on any session, and what it sends is dropped. The ticket and password stay with the harness. A console that is open elsewhere fails with 409 and error code screen_in_use (take_over=True forces it); a screen the machine's state does not allow is 409 screen_unavailable; both are in the failure's `code`. Sessions still open when the scenario ends are closed before its environments are removed.

#### `screen_picture`

`screen_picture(view)`

The view's picture now: {width, height, nonblank, hash, rgb_hash}. Compare `hash` before and after typing to see that the machine reacted; `rgb_hash` is the same for a picture and for an MCP screenshot (the `rgb_hash` of its picture entry) of the same pixels at full size, which is how a watcher's picture is compared with the client's.

#### `screen_pointer`

`screen_pointer(view, x, y, button="", down=True)`

Moves the pointer to x, y of the screen (the picture's own pixels) and, when button ("left", "middle" or "right") is given, presses it (down=True) or releases it (down=False) there. The button stays down until it is released or the view closes: a drag is a press, moves and a release. A desktop and a VM console in tablet mode take absolute positions; a console in server mode fails.

#### `screen_probe`

`screen_probe(screen, channel_type=1, count=1, hold=False, timeout=5)` (API)

Opens `count` raw channel WebSockets of the session and sends each a link message for `channel_type` (1 main, 2 display, 3 inputs, 4 cursor; 5 and above are refused by the daemon), without a SPICE client. Returns one {status, linked, close_code, close_reason} per channel: `status` is the HTTP status of the upgrade (101 when it opened), `linked` whether a link reply came back, and the close fields say how the daemon ended a refused one. With hold=True the channels that opened stay open until screen_release or the scenario's end, which is how to reach the limit of 8.

#### `screen_release`

`screen_release(screen)`

Closes the channels that screen_probe(hold=True) kept open.

#### `screen_type`

`screen_type(view, text, delay_ms=15, layout="us")`

Types text on a keyboard layout (an xkb name such as "us", "de" or "fr(bepo)"; the default is the US keyboard) through the SPICE inputs channel: key down and up for each character, with the modifiers the layout asks for (Shift, AltGr); "\n" is Enter. Give the layout the desktop has. A character that has no key on the layout (a dead key, a letter of the second group) fails.

#### `screen_view`

`screen_view(screen, timeout=30)` (API)

Connects a SPICE client (the same one the browser uses, built natively) to the session over its channel WebSockets, the way a viewer does: link handshake on the main channel, then display, inputs and cursor. Returns a handle for screen_wait_picture, screen_picture, screen_type and screen_key. Fails if the main channel does not come up in `timeout` seconds. The first input (screen_type, screen_key, screen_pointer) waits up to 20 seconds for the inputs channel to be linked, which can be later than the first picture.

#### `screen_view_close`

`screen_view_close(view)`

Disconnects a view: its channels close, the session stays open (it ends 10 seconds after its last channel).

#### `screen_view_state`

`screen_view_state(view)`

Whether the view is still connected: {ended, error}. `error` is the SPICE client's reason once it has ended, which includes the close reason the daemon gave ("session closed", "the machine stopped", ...).

#### `screen_wait_change`

`screen_wait_change(view, since, timeout=30)`

Waits until the view's picture differs from the one with hash `since` (from screen_wait_picture or screen_picture) and returns the new one. Fails on timeout.

#### `screen_wait_end`

`screen_wait_end(view, timeout=30)`

Waits for the view to end (the session was closed, the machine stopped, the login ended) and returns {error}: the SPICE client's reason, which carries the daemon's close reason. Fails on timeout.

#### `screen_wait_picture`

`screen_wait_picture(view, timeout=60, nonblank=True)`

Waits for the first picture: the display channel has made a surface and, with nonblank=True, it holds more than one colour (a booting machine's screen starts black). Returns {width, height, nonblank, hash}; `hash` changes whenever the picture does. Fails with the SPICE client's error if the session ends first.

#### `screens`

`screens(env, machine)` (API)

Lists the screens the machine can show (GET .../screens): {kind, available, reason, ...} for the console and the desktop.

#### `server`

`server()` (API)

GET / : version, features and host facts.

#### `sh`

`sh(script, check=True, timeout=120)`

Runs a bash script on the machine the daemon runs on (stdin closed, INCUS_SOCKET set) and returns {code, output}, output being stdout and stderr together. A non-zero exit fails unless check=False.

#### `sha256`

`sha256(text)`

The SHA-256 of a text, as lower-case hex: for a name that changes when what it names does (a prepared image is named after the script that made it).

#### `skip`

`skip(reason)`

Ends the scenario as SKIPPED, with the reason. For conditions only the scenario can test; a missing capability is better declared with requires().

#### `sleep`

`sleep(seconds)`

Waits. Prefer retry() or wait_state() to a fixed sleep.

#### `snapshot_delete`

`snapshot_delete(env, machine, name, wait=True)` (API)

Deletes a snapshot; returns the operation.

#### `snapshot_restore`

`snapshot_restore(env, machine, name, start=True, provision="auto", wait=True)` (API)

Restores a snapshot; returns the operation.

#### `snapshot_save`

`snapshot_save(env, machine, name, force=False, wait=True)` (API)

Takes a snapshot; returns the operation.

#### `snapshots`

`snapshots(env, machine)` (API)

Lists the machine's snapshots.

#### `ssh_agent_keys`

`ssh_agent_keys(agent)` (needs `ssh-agent`)

The fingerprints that the real agent started by ssh_agent_start holds now (ssh-add -l on its socket), to see that a refused request changed nothing: a list of strings.

#### `ssh_agent_list_cmd`

`ssh_agent_list_cmd()` (needs `ssh-agent`)

A shell command line (one line, to be typed into a terminal or given to `wei ssh -c`) that prints KEYS=[...], the fingerprints that the agent behind the SSH_AUTH_SOCK of the shell it runs in lists.

#### `ssh_agent_probe`

`ssh_agent_probe(env, machine, ops, timeout=40, wait=True, hold=0)` (needs `ssh-agent`, API)

Opens the machine's terminal through the daemon (what the web UI does) and finds the SSH_AUTH_SOCK of its shell, then plays a program of the machine against that socket: python3, in the machine on a real target, and on this computer on the fake target (where the socket is a file of this computer). `ops` is a list of requests, each on its own connection: {"op": "list"} gives {ok, keys: [{fingerprint, type, comment}]}; {"op": "sign", "key": <index or fingerprint>, "data": <base64>, "flags": 0} (with "namespace": "git" the data is the message to sign, wrapped as ssh-keygen -Y sign and git do: a signed message, not a login) gives {ok, type (14 is a signature, 5 a refusal), signature_bytes}; {"op": "raw", "type": <message type>, "body": <base64>} sends any message (17 adds a key, 18 removes one, 22 locks the agent) and gives its answer's type. Each result has `elapsed` (seconds: a signature that waits for a person takes that long). Returns {socket, mode, owner, results, gone}: socket is "" when the shell has none; mode and owner are the socket's; gone says whether the socket was removed within 15 seconds of the terminal's end (after `hold` seconds). A signature that waits for a person blocks the call, so a scenario that answers it itself calls it with wait=False, which returns a handle, and collects the result with ssh_agent_wait.

#### `ssh_agent_start`

`ssh_agent_start(keys=2)` (needs `ssh-agent`)

Starts a real ssh-agent on the target host (the machine the daemon runs on) with that many freshly generated ed25519 keys, and returns {socket, dir, keys: [{fingerprint, comment, type}]}. The agent and its keys are removed when the scenario ends. Name the socket as the daemon's own agent with daemon_config("ssh_agent:\n  socket: ..."). It is never the person's agent.

#### `ssh_agent_wait`

`ssh_agent_wait(handle, timeout=60)` (needs `ssh-agent`)

The result of an ssh_agent_probe that was started with wait=False; waits for it.

#### `ssh_config`

`ssh_config(env, machine)` (API)

GET the machine's ssh-config: host, port, user, host keys, forward_agent; it holds no private key (ssh_key gives it). The daemon refuses unless the machine runs.

#### `ssh_key`

`ssh_key(env, machine)` (API)

GET the machine's ssh-key: {private_key}, the only answer that holds it. The daemon refuses unless the machine runs.

#### `status`

`status(env, machine="")` (API)

The environment (with all machines), or one machine with its live ports, provisioners and agent.

#### `suspend`

`suspend(env, wait=True, **request)` (API)

Saves the machines' state and stops them. The keyword arguments are the fields of the request body (machines, provision, only, parallel, force, ...). With wait=True (the default) it follows the operation to its end and returns it, as a dict with status, error, events, output, steps and ok; an operation that does not succeed fails the scenario (or is returned, with failed=True, under expect_fail). With wait=False it returns as soon as the operation has started.

#### `tailnet_call`

`tailnet_call(op, peer='', target='', port=0, proto='', data='', bytes=0, dir='', count=0, down=False, a='', b='', timeout=20)` (needs `tailnet`)

One command to the simulated tailnet; lib/tailnet.star wraps the useful ones. Returns {text, lines, ip4, ip6, number, names}. An error of the command fails with its message and the tail of the host program's and the simulation's logs. Ops: peer_add (peer) starts a node 'peer' with the services on 7000 (TCP probe, UDP probe) and 7001 (answers with the caller's address); peer_stop; peer_ping (peer, target=address); peer_tcp (peer, target, port, data: sends data, half-closes, returns what comes back); peer_udp (same, one datagram); peer_rate (peer, target, port, bytes, dir=up|down: MB/s against a probe server); peer_rtt (peer, target, port, count: median round trip in ms); peer_serve (peer, port, proto: an echo service on the peer that records who came); peer_seen (peer: the remote addresses it has seen, in names); peer_resolve (peer, target=name: where the peer's MagicDNS sends the name, in text); peer_status; nodes (the names the control server knows); node_online (target=name: text online (the host program says the device is up; a halted machine keeps its device), loggedout or unknown); node_addrs (target=name: ip4, ip6); jail (a, b: the two nodes can no longer talk, as a rule of the tailnet; with down=True the rule is lifted); control (down=True: the control server is away; down=False: it is back at the same address); program (target=start|stop|kill: the host program); program_log (count=N: the last lines of the host program's log); state_dirs (the host program's directories of device keys, one line each, name, or name followed by pending when kept only to log the device out later; number = how many); leaks (what tried to leave the namespace: lines and number); stats (asks the program to log its counters).

#### `tailnet_clear_host_key`

`tailnet_clear_host_key()` (needs `daemon-control`)

Removes the host-wide auth key (DELETE /tailnet/auth-key).

#### `tailnet_default_off`

`tailnet_default_off(env)` (needs `tailnet`)

Ends the environment's default and leaves its machines as they are (DELETE /environments/{env}/tailnet/default).

#### `tailnet_disable`

`tailnet_disable(env, machine, wait=True, timeout=60)` (needs `tailnet`)

Takes the machine off the tailnet the way a person does (DELETE .../tailnet): the host program removes its device from the tailnet and the machine's interface goes. With wait, returns when the device has logged out (the control server keeps its record, with an expired key).

#### `tailnet_disable_all`

`tailnet_disable_all(env)` (needs `tailnet`)

Takes every member of the environment off the tailnet and ends its default (DELETE /environments/{env}/tailnet/members). Does not wait for the devices to log out. Returns {results: [{machine, ok}]}.

#### `tailnet_enable`

`tailnet_enable(env, machine, incoming_only=False, dns=True, ssh=False, wait=True, timeout=60, follow_recreate=False)` (needs `tailnet`)

Makes the machine a member of the simulated tailnet the way a person does: PUT /environments/{env}/machines/{machine}/tailnet on the daemon's socket. With wait, returns when the machine's device is online and its link is attached. incoming_only: connections that the machine starts are refused; dns: the machine may ask the network's MagicDNS; ssh: Tailscale SSH answers on port 22. The membership is bound to the machine as it is now (its Incus volatile.uuid); follow_recreate=True binds it to the name instead. An error of the API fails with its message (a machine that is not made yet, a daemon that has the feature off). Returns {node, ip4, ip6}.

#### `tailnet_enable_all`

`tailnet_enable_all(env, incoming_only=False, dns=True, ssh=False, follow_recreate=False, future=False)` (needs `tailnet`)

Puts every machine of the environment on the simulated tailnet with one set of settings, the way a person does: PUT /environments/{env}/tailnet/members. Does not wait for the devices. Returns {results: [{machine, ok, error?, member?}], default?}; a machine that can't be done (not made yet) is a result with ok false and error.code, the others are done. future=True also makes the settings the environment's default: a machine made or made again later joins by itself (within a few seconds of being made); without it a default is ended.

#### `tailnet_env_key`

`tailnet_env_key(env, key, ephemeral=False)` (needs `tailnet`)

Gives the environment an auth key of its own the way a person does: PUT /environments/{env}/tailnet/auth-key on the daemon's socket (the daemon hands it to the host program over the narrow socket, which keeps it). Its machines join with it, and with the host-wide key when it has none. Returns {auth_key_set, ephemeral, held}. The key is not echoed in an error or in the evidence. `tailnet_call('require_key', data=KEY)` makes the simulated control server accept that key only (the host-wide key of the simulation is none); `env_key_files` lists what the program keeps and their modes; `key_seen` (data=KEY) counts the files of the logs and the devices' folders that hold the key (it should be none).

#### `tailnet_env_key_remove`

`tailnet_env_key_remove(env)` (needs `tailnet`)

Takes the environment's own auth key away (DELETE /environments/{env}/tailnet/auth-key). Returns {auth_key_set}.

#### `tailnet_logs`

`tailnet_logs()` (needs `tailnet`)

The tail of the host program's log and the simulation's log, as one text.

#### `tailnet_overview`

`tailnet_overview()` (needs `tailnet`)

GET /tailnet: {configured, program: {connected}, tailnet, problems, machines: [...], environment_keys: [...], environment_defaults: [{environment, settings}]}; a machine has key (environment or host) and tailnet, an environment key has environment, auth_key_set, ephemeral, held. Never a key.

#### `tailnet_set_host_key`

`tailnet_set_host_key(key)` (needs `daemon-control`)

Keeps the host-wide auth key the way a person does (PUT /tailnet/auth-key on the daemon's socket). The key is not echoed in an error or in the evidence.

#### `tailnet_start`

`tailnet_start(host_key=True, feature_on=True)` (needs `tailnet`)

Starts a simulated tailnet in the machine the daemon runs on: Tailscale's own test control server, DERP and STUN, in a network namespace with no way out (a meter counts what tries to leave it), the host program wei-tailscale given that control server's address, and the daemon restarted with its narrow socket. No machine is a member yet (tailnet_enable). Everything is removed when the scenario ends. Returns {control_url, dir}; the program's and the simulation's logs are in dir (program.log, sim.log) and are part of the evidence of every tailnet_* failure. host_key=False starts the program without a host-wide auth key (only environments with a key of their own can join, and the others say that no key is there). feature_on=False leaves the feature off, as it is on a new computer: the program waits for the narrow socket until tailnet_switch(True).

#### `tailnet_start_real`

`tailnet_start_real()` (needs `tailnet-real`)

Like tailnet_start(), but against the person's REAL tailnet, with the auth key in the file that WEI_E2E_TAILNET_KEYFILE names (the path is the only thing passed on; the key never appears in a process argument, a log or the evidence). The devices of the run (the program's and the peers') are ephemeral and named `e2e-<run>-...`, so they can be told from the person's own, and they go when the run ends. What needs the simulated control server (tailnet_call ops jail, control, leaks, nodes, bait) is refused. Only runs when the person named the file.

#### `tailnet_status`

`tailnet_status(env, machine)` (needs `tailnet`)

What the daemon says about the machine's membership (GET .../tailnet): {environment, machine, enabled, state, node, ip4, ip6, incoming_only, dns, ssh, follow_recreate, dns_status, message}. state is off, pending, up, link_down, halted, replaced, missing, program_away or error. tailnet_overview() is the whole picture.

#### `tailnet_switch`

`tailnet_switch(on)` (needs `daemon-control`)

Turns the Tailscale feature on or off in the running daemon the way a person does (PUT /tailnet on its socket: `wei tailnet on|off`, the switch of the web UI). On: the daemon opens the narrow socket and, unless the configuration says manage_service: false, starts the program's systemd service; off: it stops the service and closes the socket. Returns the overview ({configured, locked, program, problems, ...}). A refusal (the configuration file settles it) fails with its message.

#### `targets`

`targets("podman", "host")` (read before the run)

Names the targets the scenario is meant for. Required. A scenario that is not meant for the target in use is left out of the run (it is listed, but it is neither a pass nor a skip). A scenario that passes on `fake` says nothing about Incus, so name `fake` only for contract checks that hold on both engines.

#### `temp_dir`

`temp_dir(label="", owner=None)`

Makes a directory that is removed when the scenario ends, and returns its path. It is the only place write_file and remove_all may touch. As root the directory is under /var/tmp/wei-e2e and owned by 1000:1000 (the owner of synced folders); owner="UID:GID" says otherwise.

#### `terminal`

`terminal(env, machine, steps, cols=80, rows=24, timeout=60)` (API)

Opens the machine's terminal (WebSocket) and plays steps, a list of tuples: ("expect", text) waits until the output so far contains text; ("send", text) types it; ("resize", cols, rows); ("eof",) waits for the shell to end. Returns {output, exit_code, closed}. An expect that times out fails with the output so far.

#### `terminal_echo`

`terminal_echo(env, machine, count=40, gap_ms=50, timeout=120)` (API)

Types count characters, gap_ms apart, into a `cat` in the machine's terminal and returns how long each took to come back, in milliseconds (a list of numbers): the delay a person feels. Used to see what a big transfer over the same guest agent does to it.

#### `terminal_sessions`

`terminal_sessions()` (API)

Lists the terminal sessions that MCP clients hold (GET /terminal-sessions), the way a person sees them: {id, environment, machine, owner, client, state, exit_code, reason, cols, rows, controller, watchers, ...}. Ended sessions stay listed for a few minutes.

#### `up`

`up(env, wait=True, **request)` (API)

Creates and starts the machines (and runs provisioners as the request says). The keyword arguments are the fields of the request body (machines, provision, only, parallel, force, ...). With wait=True (the default) it follows the operation to its end and returns it, as a dict with status, error, events, output, steps and ok; an operation that does not succeed fails the scenario (or is returned, with failed=True, under expect_fail). With wait=False it returns as soon as the operation has started.

#### `upload`

`upload(files=None, content=None, path="", content_type="")` (API)

POST /uploads. `files` is a dict of name to content, sent as a tar archive; `content` sends the string as it is; `path` sends a file of the runner. Returns {id, size}.

#### `upload_file`

`upload_file(path, name="")` (API)

Sends a file of the runner to the daemon in pieces (POST /uploads/sessions, then pieces, then :finish), reading it from disk as it goes: for files too large for a string, such as an installation ISO. Returns {id, size}.

#### `upload_finish`

`upload_finish(session)` (API)

POST /uploads/sessions/{id}/:finish: stores the file. Returns {id, size}, as upload() does.

#### `upload_piece`

`upload_piece(session, offset, content)` (API)

PATCH /uploads/sessions/{id}: sends `content` (a string, at most 16 MiB) as the piece that starts at `offset`. `session` is the id or the dict upload_session returned. Returns the session; a refused piece (409 with code upload_offset) has the server's position in `received`.

#### `upload_session`

`upload_session(size, name="")` (API)

POST /uploads/sessions: starts an upload in pieces of a file of `size` bytes. Returns {id, size, received, piece_max, name, expires_at}.

#### `upload_session_delete`

`upload_session_delete(session)` (API)

DELETE /uploads/sessions/{id}: gives the upload up.

#### `upload_session_get`

`upload_session_get(session)` (API)

GET /uploads/sessions/{id}: how far the upload got (`received`), which is where a page that was reloaded goes on.

#### `upload_to`

`upload_to(env, machine, upload, destination, wait=True)` (API)

Copies an upload into a running machine; returns the operation.

#### `usb_fake_host`

`usb_fake_host(devices)`

Fake target only: sets the USB devices the fake host has, replacing the earlier ones. `devices` is a list of dicts as Incus's resources API gives them: `bus_address`, `device_address`, `vendor_id`, `product_id` (four lower-case hexadecimal digits), `vendor`, `product`, `serial` and `interfaces` (each with `class_id` and `subclass_id`; class 9 is a hub, class 3 with subclass 1 a keyboard or mouse). An empty list unplugs everything. A real target has the devices that are plugged into the computer: a scenario for it reads them with `GET /usb` and skips when there is none to use.

#### `wait_ready`

`wait_ready(timeout=120)` (API)

Waits until the daemon answers and reports Incus ready (host.incus_ready), and returns server(). env_reset(daemon_config=...) returns as soon as the daemon answers, because a configuration that cannot work (bootstrap without btrfs) never becomes ready; use this when the scenario needs it to.

#### `wait_state`

`wait_state(env, machine, state, timeout=120)` (API)

Polls until the machine is in the state (running, poweroff, saved, not_created, error) and returns the machine.

#### `web_terminal`

`web_terminal(env, machine, steps, id=None, cols=80, rows=24, timeout=60)` (API)

Like terminal(), for the terminals the daemon keeps for the web UI: it attaches to the kept terminal `id` (it makes one when there is none), plays the steps and leaves, and the terminal stays, as when a page is reloaded. Output starts with the repaint of what the terminal showed. Returns {id, output, exit_code, closed, ended}; `ended` is the reason the terminal ended, when it ended other than by its shell's exit.

#### `web_terminal_end`

`web_terminal_end(env, machine, id)` (API)

Ends a kept terminal ("End session"), or removes one that has ended from the list.

#### `web_terminals`

`web_terminals(env, machine)` (API)

Lists the kept terminals of a machine (GET .../web-terminals): {id, state, exit_code, reason, cols, rows, viewers, detached_since, expires_at, kept_until, full_screen, ...}.

#### `windows_box_create`

`windows_box_create(upload, edition, name, wait=True, **request)` (API)

POST /boxes/:create: builds a Windows box from an uploaded ISO (fields: product_key, disk_gib, accept_licence, licence_sha256, keep_iso, fetch_drivers). Boxes the scenario creates are removed when it ends. The fake engine's builder installs nothing; a real Incus takes about 25 minutes (the scenario needs the capability windows-iso).

#### `windows_image`

`windows_image()` (needs `windows-image`)

The alias (or fingerprint) of the Windows image that is already in the target's Incus, named by the environment variable WEI_E2E_WINDOWS_IMAGE: an image with image.os=windows, requirements.cdrom_agent=true and requirements.secureboot=false. A scenario that uses it says `requires("windows-image")` (and `vm`). Adding the image as a box by this name is how a scenario names it.

#### `windows_iso`

`windows_iso(upload)` (API)

GET /uploads/{id}/windows: what the upload is if it is a Windows installation ISO (product, version, languages, editions, licences with their text and SHA-256, terms_url). A file that isn't one is a 422 with code iso_refused.

#### `windows_iso_path`

`windows_iso_path()` (needs `windows-iso`)

The path of the Windows installation ISO that the environment variable WEI_TEST_WINDOWS_ISO names, a file of the machine that runs the scenario. A scenario that uses it says `requires("incus", "vm", "windows-iso")`. The capability is off unless the variable is set.

#### `windows_memory_mib`

`windows_memory_mib()` (needs `windows-image`)

The memory, in MiB, to give a Windows virtual machine: the integer in the environment variable WEI_E2E_WINDOWS_MEMORY_MIB when it is set, else 2048 (2816 or more crashes the firmware on AMD under WSL). A value that is not an integer, or is below 1024, is refused.

#### `write_file`

`write_file(path, content, mode=0o644)`

Writes a file under a temp_dir() of this scenario, making the folders. Nowhere else. When the runner is root, the file and the folders it made get the owner of the temp_dir (a synced folder is only usable by its owner).

<!-- builtins:end -->

## The scenarios

98 in `e2e/scenarios` (`wei-e2e --list` says where each runs and
what it needs). Grouped:

| Group | Scenarios |
|---|---|
| API contract (13 of them run on `fake` too) | `api_boxes_uploads`, `api_busy_machine`, `api_cancel`, `api_env_snapshots`, `api_errors_terminal`, `api_lifecycle`, `api_operations`, `api_ports`, `api_provisioner_failure`, `api_sensitive_env`, `api_snapshots`, `api_suspend_resume`, `api_validation` |
| One machine, on real Incus | `up_basic`, `second_up_changes_nothing`, `provision_modes`, `provisioner_policies`, `provisioner_failure_retry`, `output_attributed_replayable`, `sensitive_env_on_disk`, `reload_applies_spec`, `halt_and_up`, `suspend_resume`, `snapshot_restore_content`, `destroy_leaves_nothing`, `terminal`, `ssh_config`, `forwarded_port`, `private_network`, `synced_folder`, `unprivileged_synced_folder`, `privileged_container`, `privileged_synced_folder_write`, `privileged_synced_folder_ids`, `package_and_reuse`, `existing_setup_unchanged`, `foreign_objects_untouched` |
| Interrupted work | `cancel_long_provisioner`, `resume_after_daemon_restart`, `daemon_restart_during_provisioner`, `daemon_kill9_during_provisioner`, `daemon_stop_during_provisioner` |
| Environment snapshots | `env_snapshot_save_restore`, `env_snapshot_same_moment`, `env_snapshot_all_or_nothing`, `env_snapshot_conflicts`, `env_snapshot_suspended_machine`, `env_snapshot_cancel`, `env_snapshot_daemon_kill9`, `env_snapshot_incus_restart` |
| Setting up Incus | `bootstrap_on_dir_pool`, `bootstrap_leaves_configured_incus_alone`, `bootstrap_without_btrfs`, `bootstrap_on_btrfs` |
| IncusOS API | `incusos_api`, `incusos_https_provisioning`, `incusos_untrusted_refused` |
| The guest agent per distribution | `agent_debian`, `agent_ubuntu`, `agent_fedora`, `agent_alpine`, `agent_replacement`, `agent_upgrade` (an older agent running: replaced within a minute after up, after a job, after a restart of the daemon and before a desktop; and by the daemon's slow check, within four minutes, while a terminal is open and goes on working) |
| RPM-based guests | `rpm_fedora`, `rpm_rocky9`, `rpm_rocky10`, `rpm_alma9`, `rpm_alma10`, `rpm_centos9`, `rpm_centos10`, `rpm_opensuse`: for each image, user and sudo, host name, private address, synced folder both ways, a package from a shell provisioner, `ansible_local` with install, a reboot during provisioning, sshd with `wei ssh` and plain ssh (Fedora also the desktop with D-Bus and a GTK program). Every feature is its own `attempt()`; the scenario ends with a table of them and fails with it when a row does not work |
| Graphical screens | `screen_refusals` (also on `fake`, `host` and `podman`), `screen_session` and `screen_desktop_session` (`fake`: real SPICE over the daemon's WebSockets, against a headless display), `screen_desktop_windows` (`fake`: the REST calls of the window switcher), `vm_screen` (a real VM's console, on a host with VMs), `desktop_screen` (a real desktop in a container or VM) |
| Kept web terminals | `web_terminal_kept` (also on `fake` and `podman`: the shell outlives the page, comes back with its screen, is not an AI client's, ends on End session, shell exit and machine stop, each with its reason), `web_terminal_kept_program` (a background job finishes while nobody looks; the size follows the viewer that attached) |
| Launching from a box | `box_launch` (also on `fake`), `box_launch_failed` (also on `fake`), `box_launch_image`, `box_launch_ports`, and `vm_box_launch` on a host with VMs |
| MCP terminals | `mcp_sessions` (also on `fake`, `host` and `podman`: the SDK's client on the daemon's `/mcp`, an old and the newest protocol version, handles, a person's view of the session), `mcp_terminal` (real programs: a command, Japanese output, Ctrl-C, `top` on the alternate screen, a password prompt that is not echoed, the exit code), `mcp_terminal_script` (`terminal_script` against a real shell: commands, a question that is answered, Ctrl-C, an error with its line, the shell ending, how the worker was confined), `mcp_terminal_script_limits` (also on `fake` and `host`: hostile scripts and the limits; the daemon is the same process after each; the engine is not in `-race` builds, so the unit tests of `internal/mcpscript` and `internal/mcpserver` run without `-race` too), `mcp_script_confinement` (the worker's probe as root under a copy of the shipped unit's restrictions, with and without the system call filter), `mcp_screen_script` (`screen_script` against a real desktop and program: window, picture, colours, click and type by the picture's pixels, resize, the picture limits), `mcp_screen_apps` (search the menu, start by id and by command, a program outside the menu, switching by window and by application, the order of last use, closing, and the REST calls of the web UI's window switcher) |
| Needs virtual machines | `vm_up` |

The environment snapshot scenarios, in one line each: `save_restore` rolls both
disks back and leaves the synced folder, the ports and the private network
working; `same_moment` has a writer in each machine stamping the time ten times a
second and asserts that the last stamps of the two snapshots are less than
0.5 s apart (the 0.1 s tick plus 0.4 s for two freezes issued together) while the
save took over a second, that db stayed frozen for most of the save although
its own copy takes a fraction of it, and that both machines were seen paused at
once and run afterwards; `all_or_nothing` makes Incus itself fail for db alone
(a read-only mount over db's snapshot folder on a directory pool) and checks
that no machine gets the new snapshot and that `force` keeps the old ones;
`conflicts` covers the 400 and 409 cases; `suspended_machine` that a suspended
machine stays suspended; `cancel`, `daemon_kill9` and `incus_restart` that
machines are thawed and nothing temporary is left when the save is interrupted
in those three ways.

### Known failures

None. A scenario that finds a product bug is left failing until the bug is
fixed, and is listed here in the meantime.

### What the guest-written file's owner means

A file a provisioner writes as guest root into the synced folder belongs to
`65537` in an unprivileged container (the shifted root of the folder's mapping)
and to `0` in a privileged one. That is expected, not a bug. The scenarios that
check the owner write as the SSH user (`privileged = False`), which is what the
folder promises.

### Where the old Go tests went

`internal/integration` (build tag `incus`, `make test-incus*`) was replaced by
these and removed after every one of its tests had an equivalent that passed in
two full runs from fresh environments:

| Go test | Scenario |
|---|---|
| TestShop/Up | `up_basic` |
| TestShop/OutputIsAttributedAndReplayable | `output_attributed_replayable` |
| TestShop/PrivateNetwork | `private_network` |
| TestShop/ForwardedPort | `forwarded_port`, `ssh_config` |
| TestShop/SyncedFolder | `synced_folder`, `unprivileged_synced_folder` |
| TestShop/Provisioners | `provisioner_policies` |
| TestShop/SensitiveEnvIsNeverStored | `sensitive_env_on_disk` |
| TestShop/SecondUpChangesNothing | `second_up_changes_nothing` |
| TestShop/ProvisionModes | `provision_modes` |
| TestShop/Terminal | `terminal` |
| TestShop/Snapshots | `snapshot_restore_content` |
| TestShop/ReloadAppliesSpecChanges | `reload_applies_spec` |
| TestShop/SuspendResume | `suspend_resume` |
| TestShop/ResumeAfterDaemonRestart | `resume_after_daemon_restart` |
| TestShop/HaltAndUp | `halt_and_up` |
| TestShop/UpFromThePackagedBox | `package_and_reuse` |
| TestShop/DestroyLeavesNothing | `destroy_leaves_nothing` |
| TestShop/ExistingSetupUnchanged | `existing_setup_unchanged` |
| TestProvisionerFailure | `provisioner_failure_retry` |
| TestCancelLongProvisioner | `cancel_long_provisioner` |
| TestDaemonRestartDuringProvisioner | `daemon_restart_during_provisioner` |
| TestDaemonKill9DuringProvisioner | `daemon_kill9_during_provisioner` |
| TestForeignObjectsUntouched | `foreign_objects_untouched` |
| TestBootstrapOnDirPool | `bootstrap_on_dir_pool` |
| TestBootstrapLeavesAConfiguredIncusAlone | `bootstrap_leaves_configured_incus_alone` |
| TestBootstrapWithoutBtrfsExplainsItself | `bootstrap_without_btrfs` |
| TestBootstrapOnBtrfs | `bootstrap_on_btrfs` (skips without btrfs, as the Go test did) |

## What is not covered

- **The CLI** (`wei`): the `cli_*` scenarios run it on the fake
  engine and on a real Incus (by machine ID, boxes) and on real Vagrantfiles,
  which the program reads with its own Ruby (the podman image has no Ruby;
  it has `ansible-core` for the `ansible` provisioner): `cli_realistic` (two machines,
  the whole life), `cli_vagrantfile`, `cli_ssh` (a real sshd: `ssh -c`,
  `ssh -F`, a terminal, host keys), `cli_ansible` and `cli_signals` (the daemon
  restarting during `up`, Ctrl-C). Its other
  tests are in `internal/vagrantcli` (a real daemon with the fake engine; the
  ones that need the computer's Ruby run with `test/vagrantcli/run.sh`; `test/vagrantfile/run.sh` compares the program's Ruby with Ruby 2.7 to 4.0). **The web UI** has its
  own tests; scenarios drive the provisioning API, not it.
- **Virtual machines and btrfs storage** run only where the environment can
  (`vm`, `btrfs`): not in rootless podman here, so the `vm_*` scenarios and
  `bootstrap_on_btrfs` are skipped there, visibly. `--target host` inside a WSL
  distribution made from our image runs the `vm_*` scenarios, on btrfs.
  `bootstrap_on_btrfs` itself has not run anywhere, because it wipes Incus and
  is podman-only.
- **WSL** specifics (importing the image, the first-user setup, `wsl.conf`)
  have no scenarios; they were checked by hand. `packaging/wsl/test-oobe.sh`
  tests the setup script in podman.
- **Environment snapshots on other pool drivers**: the fault injection of
  `env_snapshot_all_or_nothing` needs a directory pool and skips on another.
  Copy-on-write pools (btrfs, ZFS) make snapshots in milliseconds, so the
  window in which `daemon_kill9`, `cancel` and `incus_restart` interrupt a
  copy is only there on a directory pool.
- **Upgrades** of the package over a running installation.
- **Concurrency** between several clients; scenarios are sequential.
- **Other Incus versions**: the podman environment pins one.
- The fake engine's own fidelity: nothing compares it with the real engine
  except that the scenarios meant for both pass on both.

## CI

`.github/workflows/ci.yml` runs the rest of the checks in AGENTS.md on every push to `main` and every pull request: `go`
(gofmt, vet for Linux and the Windows agent, `make lint`, the race tests, `make logs-test`, `make notices-check`), `web` (typecheck, `make lint-js` and `make fmt-js-check`, the API
types against `npm run gen`, vitest, the browser suite through `scripts/pw.sh`) and `packages` (`make deb logs-deb` with their
verify scripts, `packaging/wsl/test-oobe.sh`). The log store's native files come from the cache or are built from the pinned sources by `.github/actions/imbh-native`.
Not in CI: `make wsl` and anything that
needs WSL or `/dev/kvm`. Not run yet: written before the repository was on GitHub.

`.github/workflows/e2e.yml` has these jobs:

- `check`: `make e2e-check` and the harness's own tests;
- `driver`: the browser driver's tests (`node --test` in `test/browser`);
- `builtin-ruby`: the built-in Ruby's tests, which fail on a skip;
- `ui`: builds the web UI once (`make tools`, `make screen ui`; og comes from `make tools`) and keeps `internal/webui/dist`;
- `fake` (needs `ui`): `make e2e-fake` with the browser, `--repeat 2`, no skip allowed;
- `podman` (needs `ui`): `make e2e-podman` with `--require-no-skip=internet,unprivileged,browser`. With the UI
  downloaded into `internal/webui/dist`, the package it installs is the real one (`PACKAGE_WITHOUT_UI` is honoured only
  when there is no UI).

Both `fake` and `podman` need rootless podman for the browser container, and pull its base image
(`--pull-browser-image`, about 2.9 GB; the runner has no layer cache between runs yet). What the runner cannot do
(no `/dev/kvm`, so no `vm` scenarios and `vm_chain_console`; no btrfs) is skipped, visibly. The workflow has not been
run: the repository has no remote yet.
