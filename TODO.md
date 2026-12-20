# To do

Open work, most useful first within each section. Check an item against the code
before you start: it may be out of date. When something is finished, remove it
here, and add an entry to [JOURNAL.md](JOURNAL.md) if it taught us anything.

Last checked against the code: 2026-12-16.

## Native Windows frontend

- [ ] Include the untracked `desktop/` module in version control with the desktop targets already in the Makefile. Verify both Windows builds from a fresh checkout with the sibling Reactor repository.

- [ ] Test the WinUI guest viewer during sustained motion and when moving the window between monitors with different DPI settings.

- [ ] Validate the native Windows preview on interactive x64 and ARM64 desktops. Finish terminal tabs, screen audio, held keys, clipboard and watch mode, monitoring and administration parity, distribution integration and release packaging.

## To decide

- [ ] Remove or keep the VM path of the guest desktop. The daemon offers a desktop to containers only (2026-12-19), so
  the guest agent's desktop code for a VM (Linux: the compositor in a VM; the `desktop_windows.go` refusal) is not reached.
  Keep it until the Windows console helper no longer shares its routes, then delete what is dead.
- [ ] The final product name. `wei` is a working name, set in
  `internal/product`, the Makefile, the Go module path and `packaging/`.
- [ ] The package maintainer. `packaging/deb/build.sh` defaults to an address at
  `localhost.invalid`.
- [ ] Where to host the downloads. The WSL manifest has a placeholder URL
  (`packaging/wsl/manifest.sh`).

## Before the team uses it

- [ ] Tag a version before handing out packages. Without a tag, the version is a
  commit hash (`0~a1b2c3d`), and hashes don't sort by age, so apt can take a
  newer build for a downgrade.
- [ ] Import the current image into a real WSL, and check: the account with UID
  10000; that the "Failed to start the systemd user session" warning is gone;
  who owns `/mnt/c`; and that the first normal start asks nothing.
- [ ] Launch from a box, other parts. `internal/vagrantcli` must treat an empty
  `ProjectPath` as "no folder": `global-status` (a launched environment counts as
  stale and `--prune` would delete it; live ones print an empty directory) and
  `project.go` (`samePath`, `originalClaims`, `byProjectPath`). The web UI needs
  a launch form and the "forgotten" handling. Run `vm_box_launch` and
  `box_launch_ports` on a host target (`--allow-host`).

## Being tried

- [ ] Tailscale, machines as full members of a tailnet (2026-12-19: merged; docs in `docs/tailscale*.md`, design and evidence in
  [.agents/docs/design/tailscale-membership.md](.agents/docs/design/tailscale-membership.md)). Built: API, daemon, program status,
  the `tailnet` command (kong), the program in the main package (it was a package of its own until 2026-12-19), per-machine SSH and SFTP, device labels, and the host
  auth key through the API (`/tailnet/auth-key`, write-only). **Done 2026-12-19:** the web UI (a Tailnet section on each machine's Overview, a Tailnet page in the sidebar with the auth key
  dialog; [design/tailnet-web-ui.md](.agents/docs/design/tailnet-web-ui.md) says what was left out) and the path unit
  (`wei-tailscale.path`) that restarts the program's service when the key file changes. **Open:**
  **Done 2026-12-19:** the host program is in the main `wei` package (and so in the WSL image); one step turns it on
  (`wei tailnet on|off`, the switch on the Tailnet page, `PUT /tailnet`; `tailscale.enabled` in config.yaml is the
  administrator's lock), the daemon starts and stops the service itself; the host-wide key is optional when environments have keys.
  Upgrade from the separate package tested in a container (`packaging/deb/test-tailscale-upgrade.sh`); podman scenarios
  `tailnet_service`, `tailnet_switch`, `tailnet_env_keys_only`.
  **Done 2026-12-19:** the per-environment auth key (`tailnet key set|remove|status [--env]`, API under
  `/environments/{env}/tailnet/auth-key`, kept by the host program 0600, ephemeral per key, the key and tailnet shown per
  machine, refused in the Vagrantfile, the environment page's Tailnet panel). **Still open:**
  (4) Funnel (planned, per port, by a person only, off after
  recreate; needs a real tailnet to prove); (5) a run against a real tailnet; (6) ~~screenshots of the page in the docs~~ (made 2026-12-19: `machine-tailnet.png`, `environment-tailnet.png`).
  The first trial's notes are in [.agents/docs/design/tailscale.md](.agents/docs/design/tailscale.md).
- [ ] Observability in four steps: [.agents/docs/design/observability.md](.agents/docs/design/observability.md).
  Step 1 (charts of CPU, memory, disk and network on the machine's page) is approved.
  The daemon side of step 1 is built (2026-12-17: sampler, `GET .../metrics`, the latest values of
  an environment, `client` methods, scenarios `metrics_basic`, `metrics_api` and
  `idle_metrics_sampler`); the charts in the page
  are built too: the machine's **Usage** tab and the latest figures in the environment's list (`docs/usage.md`).
  Open: charts of the file system's space (in the API, not drawn), a real Incus run of the tab. Still to run on a real Incus
  after the release: `metrics_basic`, `idle_metrics_sampler` and the two matrix rows with publish-once
  (podman). VMs were not run (no KVM here), their figures are from Incus's source; a restricted
  client certificate was not tried; the `io` controller on WSL was not looked at.
  Step 2 (logs) is built and merged (2026-12-18): `logstore.Store` with a memory implementation for tests (`logs: {store: memory}`),
  the guest agent's journal follower (`journalctl -o export` as a child, no libc), the `logs` stream over the mux with
  acknowledgements, the limits and their counts, the API (`.../logs`, `/follow`, `/status`, `PUT .../logs/settings`,
  `/environments/{env}/logs/status`), `MachineSpec.logs` and the Vagrantfile key `logs`, `wei observe logs|status`
  (on kong), `docs/logs.md`, the real store (`wei-logd`, IMBH through bao, the package `wei-logs`, in the
  WSL image), the Logs tab of the machine's page (`web/mock/logs.mjs`, `web/e2e/logs.spec.ts`, `web/tests/logs.test.ts`, and one
  case against the daemon). The operation log is now the **Operations** section of the Overview (it was the Log tab). On real
  Incus (podman): `logs_remote` and `logs_remote_short_pages` 3 of 3 each, `logs_journal`, `logs_identity`, `logs_cursor_*`;
  the cause of the earlier `logs_remote` failures (the new store had no position, so the daemon began following where it
  connected) is confirmed. Open: a search over all machines of an environment (the contract has none: only the log status of
  every machine); the Windows event log (state `unsupported`); a restore with memory (CRIU or a VM) was not tried; a restricted
  client certificate was not tried against the logs endpoints. The native files tarball
  (`make native NATIVE_URL=...`) is a local file because nothing is published (decide where it lives, and put its address in
  `packaging/imbh/native.sha256`'s neighbour `fetch-native.sh`); the package was not run on Ubuntu 22.04 or Debian 12, and
  `lintian` was not run (not installed here); a real host (not a container) for the sandbox lines.
  Step 3 (OTLP) is built in main (2026-12-19; design in the file above): the agent's receiver (OTLP/HTTP on 127.0.0.1:4318, no
  decoding), the `otlp` mux target, `internal/otlpintake`, traces and metrics in the store (`logstore.Telemetry`: memory, remote,
  IMBH), the API (`.../telemetry/*`, `trace` and `source` on logs), `observe telemetry|traces|metrics`, the Vagrantfile key
  `telemetry`, MCP `--allow observe` with seven tools, `docs/telemetry.md`. The web UI is built (Telemetry tab: switch and status, traces
  with a waterfall, metrics charts; Logs filters `trace` and `source`; the token form offers `observe`; `.agents/docs/design/observability.md`).
  Open: a marker in the API for values the daemon cut (the page infers it from their length); histogram buckets in the API (the page
  draws the mean); a daemon-backed spec with data (the harness has no OTLP feed); the gRPC
  form of OTLP (4317); `OTEL_EXPORTER_OTLP_ENDPOINT` drop-ins in machines; Windows machines (`unsupported`); the `events` column of
  `spans` is decoded best effort (its format was not seen on a real trace with events); a real Incus run of `otlp_basic`.

- [ ] Rebuild the native files for arm64 with IMBH v0.10.0 / bao v0.0.10: rustc for the shim (fat LTO, aarch64) was OOM-killed at
  8 GB and at 10 GB; needs a bigger machine or a smaller profile (thin LTO changes the output: decide). Until then
  `native.sha256` names an amd64-only tarball.

## Bugs

- [ ] The daemon floods Incus with requests after it loses the event stream: fixed in
  the code on 2026-12-16 (see the journal). Still to do: run `idle_daemon` and
  `idle_after_incus_restart` on WSL, and update the installed distributions.

## Windows evaluation licence

- [x] "Buy a license" for Windows machines on an evaluation edition (2026-12-20): guest agent reads `EditionID` and the end from the
  licensing service (`slc.dll`), `windows_license` on the machine, web button and `status` line.
- [ ] Check the end date (`SLGetLicensingStatusInformation`: `qwValidityExpiration`, `dwGraceTime`) on a real evaluation Windows
  Server; until then the daemon shows it only when plausible.
- [ ] Possible follow-up: enter the product key in the web UI and run `DISM /Set-Edition` through the agent. A key is a secret:
  never in a log, the chat or the operation output; this pass only documents the commands.

## Command-line client

- [x] `wei`, a Vagrant-compatible CLI (2026-12-16): `internal/vagrantfile`
  evaluates Vagrantfiles with the host's Ruby, `internal/vagrantcli` has the commands
  ([docs/cli.md](docs/cli.md)).
- [x] In the `.deb` and the WSL image (2026-12-16), with `openssh-client`, completion for bash and
  zsh, and the manuals (`docs/cli.md`, `screens.md`, `mcp.md`). Ruby is only suggested (the command
  has its own). Still to do: try real Vagrantfiles from the team.
- [x] The `cli_*` scenarios pass on a real Incus in podman (2026-12-16): a real Vagrantfile,
  `ssh` against a real sshd (status, `ssh -F`, a terminal, host keys after destroy and up),
  host `ansible` with a real `ansible-playbook`, the daemon restarting during `up`, Ctrl-C.
- [ ] Run the `cli_*` scenarios with `--target host` in a WSL distribution made from our image
  (VMs, btrfs), and on a host whose Incus storage is on ZFS or btrfs.
- [ ] `ansible` with `become: true` (needs sudo in the guest; the podman environment now allows
  it, the scenario doesn't use it yet) and `ssh` window resizing in a real terminal.
- [ ] Triggers of a command that names several machines run around the whole command, not
  around each machine's own part.
- [ ] `box outdated` can't check anything (no catalogue). Image servers could say whether a
  newer image exists.

## Ruby inside the CLI

The CLI reads Vagrantfiles with an mruby 4.1.1 that is built into it (`internal/mruby`, run as
WebAssembly that was translated to Go; `internal/vagrantfile` has the prelude and the libraries
in Ruby). The computer's Ruby is the fallback for what mruby lacks. Docs: `docs/cli.md`, "Which
Ruby"; findings: `JOURNAL.md`, 2026-12-16.

- [x] mruby in the CLI, with the host's Ruby as a fallback (2026-12-16).
- [x] `loader.rb` serves both; `require`, YAML (Psych 4 rules), JSON, `Dir.glob`, commands and the
  rest come from Go through one host call.
- [x] Every example Vagrantfile and `internal/vagrantfile/testdata/core/*.rb` run through both
  Rubies and give the same result (`test/vagrantfile/run.sh`).
- [x] Packaging (2026-12-16): Ruby is Suggested in the `.deb` and not in the WSL image;
  `THIRD_PARTY_NOTICES.txt` has the texts of mruby and its gems, Prism, wasi-libc, compiler-rt and
  wasm2go (`packaging/notices/`).
- [x] Pattern matching (`case/in`, `=>`, `in`) replaced in the compiler and compared with Ruby 3.4
  (2026-12-16, second entry); missing core methods and constants are a reason for the computer's
  Ruby (`corelist.txt`); IPAddr; syntax differential test (`test/vagrantfile/syntax`).
- [ ] At the next mruby release: drop the patches that it makes unnecessary. Pattern matching (7) is
  fixed on mruby's `master` (#7507, #7539, #7562, #7563) but not in 4.1.1; check 8 to 17 as well.
- [ ] Known differences from Ruby that are not detected (documented in `docs/cli.md`): `Time#<`
  against a non-Time and `[3, nil].max` word their errors differently (words only); `Hash` change
  during `each` doesn't raise; `coerce`/`to_str` of an object aren't used by `3 + obj`/`'a' + obj`
  (a TypeError, loud); `private` before `attr_reader`; `Array#pack` is UTF-8; Range and Set aren't frozen.
- [ ] Flip-flop, `BEGIN`, `alias $a $b`, `A::B ||= 1` and `defined?` of a call with a receiver
  are errors of mruby's compiler, so they use the computer's Ruby; writing them in the compiler would
  remove that need.
- [ ] `Psych::SyntaxError` messages lack "while parsing ..." and the column.
- [ ] `pp` of a value longer than one line uses the computer's Ruby (CRuby breaks it into lines).
- [ ] Ruby 4.0's `json` differs from 3.4's in a few places; the built-in follows 3.4.
- [ ] Ctrl-C in the CLI during a Vagrantfile is only tested with a cancelled context
  (`TestBuiltinCancel`), not with a real signal.
- [ ] The step budget (`mruby.Config.StepLimit`) is built in but not used for Vagrantfiles (Ctrl-C
  and the 512 MiB limit stop a runaway one).
- [ ] Rebuilding the wasm needs podman and the network once (`scripts/ruby/build-wasm.sh`); the
  committed Go needs neither.
- [ ] Scripts for MCP (step 2 below) can use `internal/mruby` as it is: it knows nothing about
  Vagrantfiles.

## Tests that fail now and then

- [ ] `web/tests/claude.integration.test.ts` (the real Claude Code, 2.1.351): in some runs an entry added by `claude mcp add` isn't there
  for the next command, or is "already there" in an empty configuration, for all retries of that run. By hand 12 of 12 pass, and the
  person's own configuration isn't touched. Cause not found.

## Console sign-in of Windows machines

- [x] Built: password made and kept by the daemon (`keys/INSTANCE/console-password`), set by the agent (`PUT /v1/signin`, LogonUser to check,
  NetUserSetInfo, Winlogon AutoAdminLogon with the LSA secret `DefaultPassword`), `GET .../sign-in`, `POST .../:reset-sign-in`,
  `wei password [--reset]`, the Overview row, `auto_sign_in` in the provider block. Design and findings: JOURNAL.md, docs/windows.md#console-sign-in.
- [ ] Linux VMs: the same for a VM's console (a display manager's autologin: GDM, SDDM, LightDM, or a getty for a text console), with the same rules
  for the password (host only, 0600, `password` command, `--reset`, change detection). Not now: the user decided Windows first.
- [ ] A **Reset password** button in the web UI (`POST .../:reset-sign-in` exists; only the CLI uses it).
- [ ] Windows pictures that changed: see the list in the journal entry of the console sign-in (the owner retakes them).

## Windows boxes from an ISO

- [ ] Plan: [.agents/docs/design/windows-boxes.md](.agents/docs/design/windows-boxes.md). Built: `internal/udf`, `internal/winiso`, upload
  in pieces, `GET /uploads/{id}/windows` (child process, 2 GiB limit), `POST /boxes/:create` (operation `box_create`, stages, key never
  stored), `box create --iso`, the dialog on the Boxes page, a fake builder, the scenario `api_windows_box_from_iso`, and the real
  builder (`internal/winbox/winbuild`, `internal/isowrite`; scenario `vm_windows_box_from_iso`, capability `windows-iso`, off by
  default). Open: the confinement of the inspector as root (nobody and namespaces) is untested; Windows Server 2022 and a licensed
  (non-evaluation) edition are not built for real yet; Windows 11 is not supported.
- [ ] `up` of a halted Windows machine hung twice at "Waiting for the network" (once for 10 minutes, once cancelled by us at 393 s),
  although the machine had its address and `incus exec` worked. First start and `reload` were fine. Not understood and not fixed.
  Evidence: `build/windows-iso-trial/trial.md` section 4. First suspect: the viosock fault of virtio-win 0.1.285 (the agent answers
  a few connections, then `incus exec` fails with "connection timed out" and only `incus restart -f` recovers; see `docs/windows.md`).
  The box itself is not at fault.

## Packages and licences
- [ ] Test the installed first-run prompt and interactive .wsl setup on a clean Windows host.
- [ ] Sign both x64 MSIX variants and test installed Start menu launch, upgrade, Open wei Desktop, tray Quit and removal (see [build notes](packaging/wsl/msix/README.md)).

`make packages` (OUT_DIR, IMAGE_TAG) builds and checks the `.deb` and the WSL image; see
[.agents/docs/packaging.md](.agents/docs/packaging.md#build-the-package-yourself).

- [ ] Run `packaging/deb/test-install.sh OLD.deb NEW.deb` again with a build that has the new
  `config.yaml` (it now lists `storage.path`): the conffile changed, so an upgrade over an edited file asks. Not run
  since the documents were reorganised (`make deb` and its `verify.sh` pass).
- [ ] A man page for the two programs (the documents are Markdown in `/usr/share/doc/wei`).
- [ ] Try `wei-firmware` (WSL image: firmware without SMM for VMs without secure boot on AMD under
  Hyper-V) on the affected machine: a 4 GiB VM with `security.secureboot=false` must boot. Not tested on a VM yet.
  Secure boot VMs of 2816 MiB or more still fail there (documented in `docs/install-wsl.md`).
- [ ] The WSL image contains GPL programs (Debian's, and QEMU with Incus). Whoever passes the image on has to
  offer their source: not prepared. Have somebody check what is needed before the image leaves the company.
- [ ] ararat-web's own NOTICE file, if it has one, has to be added to `packaging/notices/bundled.txt`
  (Apache-2.0, section 4(d)); there is no copy of it in this repository.
- [ ] The Prism sources in mruby carry Unicode-derived tables; mruby's release does not reproduce a
  separate Unicode licence for them. Not looked at further.
- [ ] `github.com/rootless-containers/proto/go-proto` has no licence file; the notices print the
  Apache-2.0 header its source files carry.
- [ ] `lintian` has never been run on the package (it is not installed here).

## Opening the web UI

- [ ] `weid ui` opens the browser, and the WSL image has `$BROWSER`,
  `xdg-open` and `explorer.exe` commands that use the Windows one (in progress,
  2026-12-16). Then try it on a real WSL.

## Build and CI

- [ ] Run `.github/workflows/e2e.yml` for the first time.
- [ ] Add to CI: `go vet`, the whole race suite, the web UI's tests, and
  `packaging/wsl/test-oobe.sh`. It runs only the E2E harness and its unit tests.

## Whole-chain tests

Approved on 2026-12-16. Plan: [.agents/docs/design/e2e-browser.md](.agents/docs/design/e2e-browser.md).

- [x] Step 1: the browser driver, its image, the `browser` capability, the first builtins, `chain_box` (fake, and a real Incus in podman).
- [x] Step 2: `page_screen`, the test program, the prepared image, `chain_desktop`, `chain_session` (10 runs each on podman, no failures).
- [x] Step 3 (2026-12-16): `chain_japanese`, `chain_japanese_burst`, `chain_clipboard`, `chain_terminal_gui`,
  `chain_terminal_tabs`, `chain_dbus`, `chain_mcp` (a real MCP client over HTTP with a token), and
  `vm_chain_console` (written and checked with `--check`; it has never run: no VMs here). The checks of
  `test/screen/incus.sh` are all here, and it, `test/screen/incus/` and `web/e2e-incus/` are removed.
- [x] (done 2026-12-17: `api/query.ts`, `web/e2e/screen-canvas-stays.spec.ts` passes; `open_desktop` in `chain.star` can assert `replaced == 0`) The page replaces the screen's canvas while the machine's state changes (flash, lost focus; journal 2026-12-17): fix `ScreenTab`/`useScreens`, make `web/e2e/screen-canvas-stays.spec.ts` pass, then make `open_desktop` in `e2e/scenarios/lib/chain.star` fail when `replaced` is not 0.
- [ ] `vm_chain_console`: run it on a host with VMs (`--target host`) and correct its words.
- [ ] `rpm_*` scenarios (RPM-based guests): first run 2026-12-17 (see the journal): every row passes except `ansible_local with install` on all eight (product: a one-file upload to a new `provisioning_path`); run again with the fix.
- [x] Step 4 (2026-12-16): `.github/workflows/e2e.yml` builds the UI in its own job and gives it to the `fake` and
  `podman` jobs (not run: no remote yet). A layer cache for the browser and environment images is still to add.
- [ ] Decide whether `web/e2e-daemon` is still needed now that `chain_*` run in CI.

## Not tested yet

- [ ] The bridge name fallback on a real WSL. It passes in podman
  (`bootstrap_foreign_bridge`).
- [ ] `bootstrap_on_btrfs`. It needs a disposable machine with loop devices.
- [ ] A password hash piped through `wsl.exe` into `oobe.sh --password-hash-stdin`.
  A byte order mark, if PowerShell adds one, would be refused.
- [ ] Two distributions made from our image, running at once. They share UID 10000
  and with it systemd's cgroups.
- [ ] Synced folders from `/mnt/c`.
- [ ] `systemctl poweroff` inside the distribution.
- [ ] Several clients at once. Scenarios run one after another.
- [ ] Package upgrades are tested by `packaging/deb/test-upgrade-env.sh` (containers, a running
  machine), which nothing runs by itself yet. Still untested: an upgrade with a running VM, with a
  desktop in use, and while an operation runs.
- [ ] Other Incus versions than the pinned 7.7.

## Screen tab kept, idle disconnect, fit default (2026-12-17)

- [x] The Screen tab is kept like the terminal (one `kept()` helper in `Machine.tsx`), no query suspends an open screen, idle
  disconnect after 10 minutes out of sight, the Disconnect button is gone, a Desktop | Console choice in the toolbar when
  both exist, a desktop starts with "Resize the machine's screen". Tests: vitest, `web/e2e/screen-kept.spec.ts`,
  `web/e2e/screen-canvas-stays.spec.ts`, `web/e2e-screen`, scenario `e2e/scenarios/chain_screen_tabs.star`
  (checked with `make e2e-check`, not yet run on a real Incus), a tab round trip in `vm_chain_console.star`.
- [ ] Run `chain_screen_tabs` and `chain_session` on a real Incus (HARNESS), then give `open_desktop` its `replaced == 0` assertion.
- [ ] The race between the list's answer and a stop: the open request can still start a desktop that was just stopped
  (no "only if running" in `ScreenRequest`); needs the API (DAEMON) if it matters.
- [x] Keyboard layouts (2026-12-17): every layout and variant of xkeyboard-config 2.42 (737, with the extras) by xkb's name,
  `GET /keyboard-layouts`, modifiers from the layout (AltGr, locks, latches), a second group `us` for the 268 non-Latin
  layouts, MCP/script typing on the active layout, a default from the locale. GUEST side done (see JOURNAL 2026-12-17);
  the page (CLIENT) takes its picker from the list.
- [x] Layouts, the page (2026-12-17): no choice in the chooser; a searchable picker in the toolbar (`KeyboardLayoutPicker`,
  `lib/layouts.ts`); a started desktop gets the person's last pick, else nothing when the machine has a `last_keymap`, else a
  guess from `navigator.languages`; a running one keeps its layout. The viewer drops the synthetic ControlLeft of AltGr.
- [ ] Layouts: the AltGr sequences in the tests are from documentation, not recorded in a Windows browser. Record one when a
  Windows machine is at hand (and see whether 20 ms between the two events holds); the guest still delivers both if one
  arrives (a layout with AltGr as level three then sees Ctrl+AltGr+key). Drop the synthetic Ctrl in the compositor too if a
  real Windows browser shows the fault.
- [ ] Layouts: a layout switch key (Alt+Shift, a Caps Lock group) is not in the keymap: the person switches in the picker.
  Add `grp:` options if somebody wants it; the group is already sent with the modifiers.

## Screen viewer: painter (2026-12-19)

- [x] Timing in the worker and the wasm client, the "Performance" panel, the measuring rig (`perfdesk`, `e2e/perf-screen.spec.ts`), and a WebGL2
  painter with a 2D fallback (journal 2026-12-19). Tests: `e2e/screen-painter.spec.ts` (both painters, context loss, auto), the
  screen specs run once with `E2E_PAINTER=webgl2` and once with `2d`.
- [x] Arrival timing in the Performance panel (browser and daemon, with a verdict on the link where gaps first show; journal 2026-12-19, second
  entry). Tests: `internal/screen/client/arrivals_test.go`, `internal/screensession/relaystats_test.go`, `tests/screenverdict.test.ts`,
  `e2e/screen-arrival.spec.ts`.
- [x] Paint scheduling (2026-12-19, third entry): `web/src/screen/scheduler.ts` (a paint when a burst ends, at most one between two frame
  callbacks, a frame callback for each refresh while the screen changes). Tests `tests/screenscheduler.test.ts`.
- [x] Display streams in the viewer (2026-12-19): `internal/screen/client/video.go`, `web/src/screen/video.ts`, both painters. Tests
  `client/video_test.go`, `tests/screenvideo.test.ts`, `e2e/screen-video.spec.ts` (MJPEG only: no encoder to make VP8 or H.264 here).
  Open: try VP8 and H.264 against a server that sends them (QEMU's, with the codec list set, ended its process at the preferred-codec message:
  journal); the stream report (`DisplayCapStreamReport`) is not sent.
- [ ] Video for our own Desktop (design `.agents/docs/design/screen-video.md`): detect a region that repaints at video rate in the compositor and send
  it as a stream. First measure in a real browser whether WebGL2 and decoding keep up at 25 MB/s (the number that decides it).
- [ ] Measure a real VM console (QEMU virtio-vga over SPICE) with the new numbers in a real browser and act on the verdict; not possible in
  the podman harness (containers only).
- [ ] Measure both painters on a real GPU (a Windows browser, the Performance panel; how is in the journal entry) and decide whether `auto`
  should stay WebGL2 on hardware. Not measurable here: no GPU in the container.
- [ ] Only if a real browser shows decoding, not painting, at the top: move the draw operations (`internal/screen/client/draw.go`) to the GPU, and send
  the damage's parts instead of its bounding box (a scrolling terminal is uploaded about eight times what came over the wire).
- [ ] Mipmaps or a two-step reduction in the WebGL2 painter for a picture shown under half its size (text aliases with plain LINEAR).

## Graphical screens

Planned, with a trial under way since 2026-12-16 in `build/screen-trial/` (not in
Git). Design so far:

- SPICE from end to end: the daemon only checks access and forwards bytes, one
  WebSocket per channel. The client is Go compiled to WebAssembly, partly ported from
  ararat-web (Apache-2.0: keep its notices).
- VM screens come from Incus's `vga` console.
- Containers, and VMs without a desktop, get a small Wayland compositor with a SPICE
  server, compiled into the guest agent. Everything stays pure Go.
- Clipboard sharing is off by default; no sound, USB, microphone or folder sharing.

- [x] Trial of both halves (2026-12-16): they work. Numbers are in `JOURNAL.md`.
- [ ] Decided on 2026-12-16: build both. In progress (`internal/screen/`).
- [x] Client part (2026-12-16): `internal/screen/spice`, `internal/screen/client`,
  `cmd/wei-screen` (Go to WebAssembly, `make screen`) and `web/src/screen`
  (`ScreenView`, a worker with OffscreenCanvas). Tests: Go unit and fuzz, 34 browser tests
  against a scripted SPICE server (`test/screen/browser.sh`), and a real QEMU in podman
  without KVM (`test/screen/qemu.sh text|x [jp]`).
- [x] Viewer options for the page (2026-12-16): `focus()` works as soon as the state is `connected`,
  `onFocusChange`, `onLeave` with the constant `LEAVE_KEYS` (Shift+Escape), `onProgress` for the
  wasm download; `LiveScreen` uses them instead of its workarounds.
- [x] The whole chain on a real Incus (2026-12-16): first as `test/screen/incus.sh` (7 tests, a real browser, the
  release daemon, real containers); its checks are now the harness's browser scenarios (above), and it was removed
  on 2026-12-17 after chain_terminal_tabs, agent_upgrade and chain_mcp passed 10 of 10 each from the frozen package.
- [ ] The compositor's text input (`internal/screen/compositor/textinput.go`) sends `done` with the
  commits it has received; a `done` that crosses a commit of GTK's is ignored, and a commit is lost now
  and then (see the journal, 2026-12-16, "A commit can be lost by GTK").
  The guest queue and the guest side of the order of text and keys (cap 49) are done; what remains is
  a run on a real Incus with the viewer side: done (200 runs without pauses, journal 2026-12-16, "the keyboard focus of the screen, and text and keys in order").
- [x] Keys lost in chain_clipboard (2026-12-17): the page's viewer was hidden by a Suspense fallback; fixed in the page
  (journal 2026-12-17, two entries). Guest guards: `TestKeysArriveWhole` (spiceserver) and the podman tests
  `podman_keys_test.go`, `podman_keys_browser_test.go` (`internal/agent/host`, tag `podman`; the browser one needs
  `web/.screen-test`, built by `test/screen/browser.sh`).
- [x] A viewer is told "The session ended." when a container stops (the channel ends before the daemon's
  watcher says why; `endGrace` in `internal/screensession/session.go` is 500 ms): the page says "The machine
  stopped." when the machine is not running and the daemon gave no reason. The daemon's own reason would be better.
- [ ] The client refuses by name, with a notice, the draw operations nothing sends yet
  (stroke, text, composite, opaque with a brush, masks that are not 1-bit); no GLZ, QUIC
  or video streams (real QEMU does not send them with our preferences).
- [ ] Still to show on a real VM: typing in the browser, delay, resizing with
  `spice-vdagent` (Linux), a visible pointer and a graphical desktop. Windows resizing and the clipboard were shown on a real VM on 2026-12-20 (our own agent).
- [x] Run the compositor as a separate, unprivileged process, not in the root agent.
- [x] Package (2026-12-16): the COPYRIGHT files of the font, keymaps and Wayland protocols are in
  `THIRD_PARTY_NOTICES.txt` (`packaging/notices/bundled.txt`).
- [x] Daemon part (2026-12-16): the contract (`api/openapi.yaml`, tag `screens`), sessions
  with one ticket per session (`internal/screensession`), Incus's `vga` console and a fake
  of it, the desktop through the guest agent, the terminal's `WAYLAND_DISPLAY`, the CSP
  and gzipped wasm, the client methods, the e2e builtins and `screen_*` scenarios,
  `docs/screens.md`.
- [x] The desktop of a real container: `desktop_screen` passes on podman with a real Incus
  (2026-12-16).
- [ ] Not tried on a real Incus yet: the console of a real VM (`vm_screen`, needs the
  host target and `/dev/kvm`) and a browser through the web UI listener's ticket. Their
  scenarios are written and pass `make e2e-check`.
- [x] GUI programs from any shell (guest part, 2026-12-16): `enabled` state with restart at boot
  and after a crash, absolute `WAYLAND_DISPLAY` and the shared variable list in `DesktopStatus.Env`,
  profile scripts for login shells, `Missing`/`InstallDesktopDeps`. Left for others: the daemon's terminal
  and REST (`:install-deps`, `enabled`, `missing`), and the page.
- [ ] A crashed desktop does not end its sessions at once: its viewers' channels end,
  and the session goes 10 seconds later. The daemon does not poll the guest.
- [ ] Sessions do not survive a daemon restart (they are in memory); a viewer reconnects
  by opening a new one.

## MCP endpoint

Terminals and screens for AI clients, with mruby scripts. Approved on 2026-12-16; the plan
is in [.agents/docs/design/mcp.md](.agents/docs/design/mcp.md).

- [x] Step 1: terminal sessions and tools, over stdio and HTTP with tokens (2026-12-16). Docs:
  [docs/mcp.md](docs/mcp.md). Left for it: the web page that lists, watches and takes over terminal
  sessions (PAGES; the API is in `api/openapi.yaml`), registering `wei mcp` and its token
  commands in `cmd/wei` (RUBY; the code is `internal/mcpcmd`), and a real Claude Code on
  Windows through `wsl.exe` (untested).
- [x] How to connect an AI client (2026-12-17): the first section of the "AI clients (MCP)" page (`/ai`, sidebar
  entry always shown), `web/src/lib/connect.ts`, `web/src/components/ai/Connect.tsx`, [docs/mcp.md](docs/mcp.md#connecting)
  (the page and the guide are compared by `web/tests/connect-docs.test.ts`). Claude Code was run for real against fakes;
  left for it:
  - [ ] Try the Windows way (`wsl.exe -d NAME -- wei mcp`) from a real Windows Claude Code, and Claude
    Desktop, Cursor and VS Code with the files the page shows (written from their documentation, not run).
  - [ ] Codex and Muse Code (commands, files, `muse mcp add ... --user`, Muse Code's path on Windows, `headers`) were written
    from their documentation and not run.
  - [ ] Try the SSH tunnel (same port at both ends, and another port with `ui.public_urls`) against a real daemon and a real
    AI client; and a TLS reverse proxy. The Host/Origin/WebSocket rules are tested with a forwarder and fakes.
  - [x] The CLI's hint after `mcp token create` carried a fixed `http://127.0.0.1:8460/mcp`: the daemon now answers with
    `mcp_url` (its web UI's address followed by `/mcp`, left out when the UI is off) and the hint uses it.
- [x] Step 2: terminal scripts (2026-12-16): `terminal_script` runs an mruby script in a worker process
  (`internal/mcpscript`, `internal/mcpscript/worker`; `weid script-worker`). Docs:
  [docs/mcp-scripts.md](docs/mcp-scripts.md#scripts-terminal_script). Left for it:
  - [ ] `script_result` and `script_cancel` (scripts that run in the background) were not built: a
    script runs to the end inside the call, and cancelling the request or revoking the token stops it.
  - [ ] The script tests need the engine, which is not in `-race` builds (`mruby.Available`): run
    `go test ./internal/mcpscript/... ./internal/mcpserver` without `-race` too.
  - [ ] Not tried with a real Claude Code, and the namespaces of the worker's sandbox only in the podman
    environment (root daemon); an unprivileged daemon runs the worker as itself (`sandbox="none"` in the log).
- [x] The daemon brings old guest agents up to date (2026-12-17, `internal/engine/incusengine/agentupgrade.go`): an
  upgrade that `Ensure` deferred because jobs run is tried again until it is done (after an operation ends, and by
  polling with growing pauses); at the daemon's start, and after every pass over Incus, each running machine whose
  record says it is not current gets a task (two at a time, back-off, six failures and then left alone for an hour),
  and every two minutes each machine's agent is asked what it is, in case the record is wrong. One log line says what
  came of each. The record `user.wei.agent` is written, so "Outdated agent" clears by itself.
  - [x] A desktop that runs keeps the old program until it is stopped and started (the agent doesn't replace it):
    `ScreenInfo.outdated` says so (from `DesktopStatus.exe_sha256`) and the daemon logs it. The page's "Restart the
    desktop" button (a stop and an open) is the viewer agent's. Restarting a stale desktop without a person is the
    guest agent's (its TODO).
  - [ ] Windows: whether an upgrade ends a terminal there is not known; the daemon waits while one is open.
  - [x] `agent_upgrade` passed on a real Incus in podman (2026-12-20, 2m57s, with the update state and the kept `.previous` asserted).
- [x] Guest agent updates, visible and safe (2026-12-20, [.agents/docs/agent-updates.md](.agents/docs/agent-updates.md)): the state
  `Machine.agent.update` and "Update now" (`POST .../:update-agent`, `agent status|update`, `agent.auto_update`,
  `agent_auto_update`); rollback in the guest (`.previous`, health check, exit 75, `ErrRolledBack`, held off); a desktop that
  runs is restarted when quiet; the update over the network on bridges we made (`agent.update_over_network`, on by default,
  signed per build). Left:
  - [ ] The web page: `AgentUpdateLine` is built (`web/src/components/AgentUpdate.tsx`) but not yet put in `MachineParts.tsx`
    (replace the "Outdated agent ... Reload to update it." line; `MachineNotes` needs an `env` prop); its Playwright spec
    `web/e2e/agent-update.spec.ts` has not run until then.
  - [ ] A new agent that passes the health check and then fails at the next boot is not rolled back (only the unit's restart policy).
  - [ ] The daemon learns of a guest's own update only at the next probe (Windows: at the next `Ensure`).
  - [ ] The network update is not run on a real Incus (no podman scenario: the container's bridge is Incus's own, inside
    a container, with the daemon outside); the fakes and the loopback tests cover the listener and the agent.
  - [ ] A host firewall that drops input from our bridges silences the network update (nothing created, nothing to clean).
- [x] Kept web terminals, daemon side (2026-12-16; the page is the viewer agent's): the web UI's terminal
  is a session held by a manager of its own (`termsession.Options.Shared`, owner `web`, handles `wterm_...`),
  which survives a reload, another page and a dropped connection for 10 minutes after the last viewer left,
  and ends on End session, the shell's exit, the machine stopping or the daemon stopping. REST under
  `.../machines/{machine}/web-terminals` (list, create, get, delete, `attach` WebSocket with the machine's
  terminal ticket), scrollback (2000 lines) sent first on attach, `ui.terminals.*` settings, client calls and
  `web_terminal*` builtins, scenarios `web_terminal_kept` and `web_terminal_kept_program`
  ([docs/web-terminal.md](docs/web-terminal.md)). Left for it:
  - [x] The page (2026-12-17; `web/src/components/TerminalView.tsx`, `web/src/lib/webterminal.ts`): attach per tab with
    the id in `sessionStorage`, reattach after a drop, "Sessions on this machine" only with another running one,
    End session (asks only when `full_screen`), the `viewers`/`size`/`lost`/`exit`/`ended` messages, the screen reset
    before each attach, the old terminal on a 404. Mock (`web/mock/webterm.mjs`), daemon and axe tests. The hint uses the list's `detach_minutes`.
  - [ ] Shells do not survive a daemon restart (the shell is a process of the Incus exec session, which
    ends with the daemon's connection); a person who restarts the daemon loses them.
  - [ ] `podman` run of `web_terminal_kept` and `web_terminal_kept_program` (not run yet).
- [ ] Windows guests: [.agents/docs/design/windows-guests.md](.agents/docs/design/windows-guests.md) (requested 2026-12-16).
  - [x] Round 1 written (2026-12-16): agent split by build tags, `.exe` embedded (`make agent`), service, install,
    upgrade, `connect`; jobs (job objects), PowerShell and cmd scripts, files, users without stored passwords,
    terminal (`shell`); the host and engine choose the system from `image.os` (agent disk device, secure boot, longer
    waits); `interpreter` on shell provisioners; CLI accepts `guest = :windows`.
  - [~] Real Windows (2026-12-17, Windows Server 2025): first-run steps 1 to 8 pass after three fixes (group member by
    SID, S4U request in one buffer, network-logon fallback; JOURNAL.md 2026-12-17). Not yet run: steps 9 to 14, the
    daemon's own path (`up`), round 2 and round 3.
  - [~] One long session per Windows machine (`internal/agent/mux`, `wei-agent mux`, `host/session.go`,
    guard in `guest/watchdog.go`): the Incus agent of a Windows guest goes deaf after some new connections (virtio-win
    viosock bug, issue 1684), so the daemon starts one exec per boot and multiplexes. Written and unit-tested
    (race detector, fuzzers, a model of the stall: `TestWindowsMachineDoesNotStallTheIncusAgent`,
    `incustest.StallWindowsAgentAfter`); `WEI_AGENT_MUX=on make e2e-podman` runs the whole suite over it on
    a real Incus. Done on the real VM (17 Dec): 40 forced losses, 4 induced stalls, bulk bytes, the ConPTY terminal (build/windows-tmp/real-run.md). Still open: the full suite over the mux on podman (`WEI_AGENT_MUX=on make e2e-podman` was stopped half way: 38 pass; agent_replacement fixed and 3 of 3 with and without the mux; chain_session's 409 after a halt allowed in the scenario, 3 of 3 over the mux); `up`, endurance with a daemon restart, folders and apps on the VM wait for the daemon in the dev distribution to be upgraded; the engine's reads of running Windows VMs now skip the state and take addresses from the session (DAEMON,
    `incus.WithoutGuestContact`; the filtered full read `ListInstancesFullExcept` is not yet tried on a real incusd); terminals: host/guest/fake built (`Client.OpenShell`, target `shell`, ConPTY in `guest/terminal_windows.go` UNPROVEN, pty on Linux), the engine's Windows terminal must use `incus.ShellAgent` (DAEMON); a virtio-win with the fix (tag mm327 or later)
    in images needs the user's decision before anything is downloaded.
    Terminal review (17 Dec, adversary on Linux, Windows read only): four faults fixed with tests (blocked write ignoring a host close, `Fd()` on the pty master, SIGHUP only, descriptors inherited); a Windows terminal now needs its job object; at most 8 terminals per session. Still unproven on the VM: that review's Windows changes, a non-admin or signed-in user's terminal, and that no process is left after Close (JOURNAL 2026-12-17).
  - [ ] **Run it on a real Windows (the rest).** Everything in `*_windows.go` was only compiled and vetted: service, AF_UNIX
    endpoint and ACL, job objects, tokens, `NetUserAdd`, boot state, the upgrade, sftp paths, `shell` and ConPTY. See
    "What is proven" in the design page. `vm_windows_*` scenarios need the capability `windows-image` (HARNESS).
  - [x] Round 2 written, unproven on Windows: fixed addresses (IP Helper, by MAC), firewall rules for forwarded
    ports (`open_ports`), synced folders by virtiofs (`/v1/shares`, `virtiofs.exe` supervised by the agent).
  - [ ] Run round 2 on a real Windows: see `docs/windows.md` (synced folders, networks) and the first-run list. Open
    questions there: the options of `virtiofs.exe`, a folder as mount point, `netsh` exit status 1 for "no rule",
    whether the IP Helper rows take the prefix as given.
  - [ ] Windows: install the virtio-win folder driver and WinFsp from the agent when a person asks (an image
    without them now works, with the default folder noted as not mounted).
  - [x] Round 3 written, unproven on Windows: applications and windows through a session helper (see item 7 of the
    design page). Left: Store (UWP) apps, `arrange` and `capture`, `launch`/`token` match levels, a way to tell the
    helper's list to refresh on a window event instead of every look, and running it on a real Windows
    (`build/windows-tmp/first-real-run.md`, step 14).
  - [ ] `ssh -c COMMAND` on a Windows machine is refused by name. The command path (`terminalExec`) types a script
    into an interactive terminal and reads marks back; for PowerShell under ConPTY that means PSReadLine's echo and
    cursor sequences between the marks, which could not be tried without a Windows VM, so it was not guessed. The
    fix is a daemon-side way to run a command (a job through the agent) instead of typing into a terminal; the same
    would remove the typed-script trick for Linux machines without SSH.
  - [ ] Not built in round 1: `privileged` as an elevated administrator, the image guide (`docs/windows.md` has
    the settings, not a build recipe).
- [x] A window switcher in the web UI's Screen tab: list, switch, close, start an application (2026-12-16;
  `web/src/components/screen/WindowSwitcher.tsx`, the launcher in `AppLauncher.tsx`, long poll in
  `web/src/lib/windowpoll.ts`). Shown where `ScreenInfo.windows` says so. Open: the screen's windows are asked
  of `.../desktop/...` whatever the kind, so a Windows VM console needs the daemon to say where; a dialog drawn
  inside a window is not listed (only windows are); the switcher is above the screen, not beside it.
- [x] Restart notice for a desktop from before an agent update (`ScreenInfo.outdated`, 2026-12-17): Screen tab
  notice, "Restart desktop" asks first, stop and open in one go, clear messages for each failing step; mock option
  `desktop_outdated`, tests in `web/tests/screentab.test.tsx`, `screen.spec.ts`, `a11y.spec.ts`, `layout.spec.ts`.
- [x] Step 3b: `screen_apps`, `screen_app_launch`, `screen_window_switch` (requested 2026-12-16, done
  the same day), `screen_windows` with the application and the order of use, the same in screen
  scripts (`screen.apps`, `screen.launch`, `window.switch`, `window.close`, `screen.previous_window`).
  Engine calls `FindDesktopApps`, `WatchDesktopWindows`, `OpenDesktopApp`, `SwitchDesktopWindow`,
  `CloseDesktopWindow` and `Screen.HasWindows()` (tools decide by what the engine says, not by the
  screen's kind). Docs: [docs/mcp-screens.md](docs/mcp-screens.md). Left for it:
  - [x] `mcp_screen_apps` against a real desktop (podman, foot and zenity): passed on 2026-12-16 (35 s).
  - [ ] Windows guests: the tools work on a console when the engine says it has windows
    (`consoleScreen.HasWindows` is false until the Windows agent exists; the fake has
    `SetConsoleWindows`). [.agents/docs/design/windows-guests.md](.agents/docs/design/windows-guests.md) item 7.
  - [x] One way to launch on a desktop and on a VM's console (2026-12-17): `screen_apps`, `screen_app_launch`,
    `screen.apps`, `screen.launch` take the same arguments and return the same shape on both; a console answers
    `started` where a desktop answers `window`. Linux guests: capability `console-launch/1`, logind's seat0 session,
    a transient unit of the user's own manager (fallback: a process in the session's scope). Windows guests: the
    engine sends the call as a desktop call (no target) and the Windows agent's session helper answers. Passes on
    a real VM (2026-12-18, lightdm and Openbox on Debian 13): `e2e/scenarios/vm_console_launch.star`.
    Open:
    - [ ] X11 consoles could answer window/existing/nothing by reading `_NET_CLIENT_LIST` (Xauthority, the unix
      socket, about 300 lines and a fake X server); Wayland ones cannot without the compositor's own protocol.
    - [ ] A lock that never reaches logind (some window managers never set LockedHint) cannot be seen: menu
      applications then start behind the lock. Said in docs/mcp-screens.md.
    - [ ] The fallback start (a process in the session's scope) runs in the agent's SELinux context; not tried
      with SELinux enforcing (Fedora, Rocky).
    - [ ] "Picture changed" as a launch outcome was left out: the clock and the cursor change pictures.
    - [ ] Windows console: the free-command rule (the machine's own user only) is checked by the Windows agent by SID
      (capability `command-user/1`), proven with fakes only; the daemon refuses a command for an older agent.
  - [ ] A person dragging a window makes `switch` and `close` fail as busy; there is no way to
    reach that through the daemon (one viewer at a time), so only the compositor's tests cover it. Guest side and `host.Client` done (search, links, open, switch, close, watch, order of last use; tests incl. real programs in podman); the MCP tools, the web switcher and the Windows agent's part are open. Not done: a dialog drawn inside a window is only seen on a picture (an accessibility tree would name it).
- [x] Step 3: screen tools (2026-12-16): `screen_open/_list/_close`, `screen_screenshot`, `screen_input`,
  `screen_windows`, `screen_window_arrange`, `screen_scrollbars`; daemon-side sessions in
  `internal/mcpscreen`, tools in `internal/mcpserver/screen_tools.go`, picture analysis in
  `internal/scrollbars`. Docs: [docs/mcp-screens.md](docs/mcp-screens.md). Left for it:
  - [ ] The web page that lists MCP clients' screens and asks before taking a desktop over
    (PAGES, CLIENT: `GET/DELETE /mcp/screens`, `screen_in_use` on `POST .../screens`).
  - [ ] `screen_scrollbars`: pictures of Chromium inner panes, horizontal bars of real programs, Qt overlay
    mode and more themes in `internal/scrollbars/testdata/real` (`go test -tags capture` takes them);
    overlay scrollbars are found only while they are shown, and thumb-only ones at 0.4 to 0.55.
  - [ ] A real Claude Code driving a real desktop (untested).
- [x] Step 4a: screen scripts (2026-12-16): `screen_script`, the same worker with a `screen` object
  (`internal/mcpscript/worker/prelude_screen.rb`, host side `internal/mcpserver/script_screen.go`). Docs:
  [docs/mcp-scripts.md](docs/mcp-scripts.md#scripts-screen_script). Limits per script: 60 pictures taken, 8 (and 128 MiB)
  held, 4 attached. Left for it:
  - [ ] Not tried with a real Claude Code; a console has pictures and input only (no windows).
- [ ] Step 4b: sharing a screen between a person and the AI. Done, daemon side (2026-12-17): a person can
  WATCH a screen an AI client holds (`watch: true`, read-only, from the daemon's own viewer; see
  [.agents/docs/screens-internals.md](.agents/docs/screens-internals.md)), and the Screen tab watches by
  itself. Left for it:
  - [ ] Several real viewers with input on one desktop (not just watching) is large and belongs to the guest
    server (it takes one viewer today); not built.
  - [ ] Show `clipboard_read_at` of a screen with the watch, when it exists.
- [x] `screen_clipboard` and `screen.clipboard` (2026-12-17): the tool, script functions, the guard against a person's
  text at `screen_open`, `clipboard_read_at` in `MCPScreenInfo`. Docs: [docs/mcp-screens.md](docs/mcp-screens.md#the-clipboard-and-a-persons-passwords).
  - [ ] Show `clipboard_read_at` in the AI clients page (CLIENT).
  - [ ] Windows: the guard and the tool are reached only in fakes while the real console screen has `HasWindows()` false;
    nothing has run on a real Windows.
  - [ ] The podman scenarios `mcp_screen_clipboard` and `mcp_screen_clipboard_person` (real GTK, Qt, foot, wl-copy and a
    browser viewer) have not passed yet: the one run that got that far failed on two mistakes in the scenarios, both fixed
    (see JOURNAL.md, 2026-12-17, the clipboard); the round on the main tree decides. Then say in docs/mcp-screens.md which
    programs were tried.
  - [ ] An agent from before `clipboard/1` (a machine not yet restarted since the daemon was replaced) cannot be guarded: the
    open works, the tool is refused with the reason, and a person's text may still be on its clipboard. Nothing is
    released, so this exists only for such machines; if it matters, refuse the open for them while a person's sharing is on.

## Known limits that could be improved

- [ ] A command typed right after resizing a VM's terminal can see the old size.
- [ ] In VMs, files that root writes to a synced folder belong to root on the host.
- [ ] A guest crash that Incus doesn't report is noticed only after 30 s
  (`Options.RebootGrace`). Shortening it risks mistaking a slow reboot for a stop.

## Queued 2026-12-19 (after the work in progress)

- Sound, in this order (decided 2026-12-20); our own sound server for the Desktop has landed (`internal/agent/pulse`):
  1. Recording (microphone): the browser's microphone, only after the person switches it on for that session and the
     browser's permission; never stored or logged. Desktop: our sound server's record streams (CREATE_RECORD_STREAM, today PA_ERR_NOTSUPPORTED, would map to it; the source `desktop.monitor` is the only one now, a "Microphone" source would be added). Console: SPICE's record
     channel (QEMU's virtio-sound input). Design in `.agents/docs/design/screen-audio.md`.
  2. Stream compression: Opus (or another lossy codec the guest agent can encode without libc) for the Desktop's sound
     and for the microphone, instead of plain PCM.
- ~~Rename to wei~~ done 2026-12-20 (see JOURNAL "The rename to wei"). Was: (wei, weid, wei-agent, wei-logd, wei-tailscale; packages wei and wei-logs; /etc/wei, /var/lib/wei, /run/wei), all the way with migration: API path and headers, Incus labels and config keys, sockets, MCP server name, Go module path. The daemon adopts objects with the old labels and moves old state once. Check name clashes (Debian/Ubuntu packages, a common `wei` command) first. Then rebuild the .deb and the WSL image.
- ~~Logo for wei~~ done 2026-12-20 (`web/src/components/Logo.tsx`, `scripts/logo/render.sh`). Was: `assets/logo.svg` (the 维 mark, one colour #231815). Web UI (decided 2026-12-20): light theme, the circle in the main content's colour (#f4f3ef), on the white sidebar too (corrected by the person the same day); dark theme, a white circle and the letter's face (`.cls-2`, white in the file) in the theme accent (`--accent`, #55c7bb), the dark edge unchanged. Do it with CSS variables on an inline SVG (no second file). Outside the web UI (WSL icon, MSIX, README, docs) the white circle with the mark as drawn. Places: the web UI's sidebar mark, browser tab icon and login page; the WSL distribution icon (.ico, several sizes) and MSIX logos; the README and docs. Rendered 2026-12-20 (the redrawn mark: a white letter over a dark edge): clean from 32 px, readable at 24, mush at 16; padding 14%. No 16-px mark (decided: not feasible): the tab icon is the SVG (sharp on high-density screens), plus 32 and 48 px PNGs; the .ico has 24, 32, 48, 64 and 256 px and no 16-px image, so Windows scales the 24 down. Not in the package: logo.ai, logo.webp.
- Windows console in the web UI: the Apps dialog and the window strip for a Windows VM console (the agent's session helper already lists and starts apps and switches windows; the screen reports `windows: false` for consoles). Leave out arranging and capturing windows; say so on the lock screen or a UAC prompt.
- FreeBSD guests, first step: build the agent for GOOS=freebsd (terminal, pw users, syslog reader, stubbed link setup), detect FreeBSD images, set security.secureboot=false, require a managed network, refuse synced folders by name (no virtiofs in FreeBSD yet; 9p untested); verify exec, terminal and file push on images:freebsd/15. Open: our mux over FreeBSD's incus-agent, PTYs without cgo, 9p, the AMD memory hang.
- ~~Pointer on a Windows console's lock screen~~ done 2026-12-20: the pointer is done by a SYSTEM input process on the input desktop (JOURNAL "The console's pointer over elevated windows"). Left: a UAC consent prompt was not raised on a real machine (the same Winlogon desktop path as the lock screen, which was).
- Linux X11 sessions for our SPICE agent (resize via XRandR, clipboard via selections): the Windows agent is done (2026-12-20, `.agents/docs/design/vdagent.md`); on Linux the channel is not opened, so `spice-vdagent` can have it. The resize hint (cap 50) is the same message there.

## Lossy pictures on the Desktop (2026-12-20)

Design and measurements: `.agents/docs/design/screen-lossy.md`.

- [x] Phase 0: the viewer decodes JPEG and JPEG_ALPHA with bounds, counts and resyncs on a bad draw; browser decode (`createImageBitmap` in the Worker) for large images because wasm took 22 ms for 1280x720.
- [x] Phase 1: grid, classifier with the compositor's video hint, JPEG regions, refinement queue (at most 64 regions, 4 MB/s), Picture setting (Sharp, Balanced, Fast) in the status line, bytes by encoding in the Performance panel.
- [ ] Phase 2: a controller driven by acks and arrival-to-paint, per-session caps, quality over time under `tc` throttling; stats in the daemon's relay numbers.
- [ ] Phase 3: MJPEG streams (STREAM_CREATE/DATA/CLIP) for sustained regions.
- [ ] Phase 4: optional VP8/H.264 helper, only if slow-link bytes stay a complaint.
- [ ] Unmeasured: the encode's CPU in a real guest; JPEG_ALPHA against a real producer; the first lossy picture takes 0.7 s (plan: 0.3 s); a real video of flat graphics saves only 2.7 times (consider a lower colour threshold for hinted surfaces, checked against terminals).
- [ ] Screenshots in `docs/images/web-ui/` do not show the Picture select yet.

## Sound in the screen viewer (2026-12-20)

- [x] Playback channel in the viewer (raw S16 and Opus via WebCodecs), a **Sound** switch (off per session; volume and mute kept in the browser), AudioWorklet jitter buffer, "No sound device in this machine" with the reason.
- [x] Desktop (container): our own sound server in pure Go (`internal/agent/pulse`, PulseAudio's native protocol on `$XDG_RUNTIME_DIR/pulse/native`, `PULSE_SERVER` for programs and terminals), mixed into 20 ms chunks and handed to the SPICE playback channel. Nothing to install in the machine. Silence is not sent after half a second.
- [x] Daemon: type 5 passes (one a session, never a watch), 1 MiB/s cap, `audio_bytes` in the relay stats. Record (microphone) stays refused.
- [x] MCP `screen_audio_capture` (WAV clip, 1 to 30 s).
- [ ] Opus for the desktop (needs an encoder that keeps the agent libc-free; PCM is 190 KB/s while a program plays).
- [ ] The desktop's sound server: more of the protocol if a program needs it (sample cache for event sounds, `module-*` queries, source-output info once recording exists); a better resampler (linear/box today); per-channel stream volume (the mean of the channels is used); absolute and backward seeks of a stream (ignored).
- [ ] A Chromium and an mpv run against the desktop's sound server (Firefox ESR, GStreamer, `paplay`, `pactl`, ALSA's pulse plugin were tried on a real container).
- [ ] The microphone (record channel): design only, in [screen-audio.md](.agents/docs/design/screen-audio.md).
- [ ] Playwright real-browser check of Opus decoding (the real VM sent PCM: QEMU used raw mode because the test had no Opus capable page; the Opus path is tested with the fake server only for negotiation, not decoding).
- [ ] A real MCP `screen_audio_capture` call against the real VM (tested with the fake only).

## Guest 3D rendering (queued 2026-12-19, after the work in progress)

Two paths for off-screen rendering in guests, both through a virtio-gpu back end of our own (`vhost-user-gpu` for VMs, Mesa's
vtest socket for containers), so that the guest's virgl or Venus stream can go to either:

- [ ] **Study 1, render on the host:** in the test distribution, plain QEMU with `virtio-gpu-gl` and Venus; does virglrenderer
  run on Mesa's dozen (Vulkan over D3D12, `/dev/dxg`), on lavapipe, or not at all? `vkcube` in a Debian guest, measured.
  Frames go to the browser as today; screenshots and AI clients keep working without a viewer.
- [ ] **Study 2, render in the browser:** a vtest server in a container receives virgl commands from Mesa and replays a simple
  GL program in WebGL2 in the browser, using donpositor's VirGL player (`internal/virgl`); measure the round trips (fences,
  readbacks, mapped memory). Venus would map onto WebGPU (SPIR-V to WGSL). Needs path 1 as the fallback when nobody watches.
- Venus vs virgl (reasoned, not measured): on the host Venus should win (thin Vulkan serialisation, SPIR-V passed through,
  explicit sync so few round trips, blob memory mapped into the guest so no transfer copies; GL apps through Zink). In the
  browser it is mixed: the guest writes mapped memory without commands, so a remote renderer needs dirty-page tracking and
  sends it over the network, while virgl's explicit transfers say what moved. Start study 1 with Venus, study 2 with virgl;
  try Venus over WebGPU after, measuring the mapped-memory traffic.
- [ ] Incus's own `gputype: native-context` (QEMU 11, egl-headless, a host DRM render node): offer it on Linux hosts with an
  AMD or Intel GPU; refuse it by name where there is no render node (WSL has only `/dev/dxg`).

## Ideas

- [ ] VM snapshots that include memory.
- [ ] Scheduled snapshots.
- [ ] A ready-made box with an SSH server, so that provisioners needn't install it.
- [ ] E2E scenarios that drive the web UI (the CLI has `cli_*`).
- [ ] `public_network` on ordinary Linux hosts: join an existing bridge, or share a
  wired card (macvlan; the host can't reach the machine at its LAN address then).
  Looked into on 2026-12-16 and not planned. It can't work on WSL's default
  network, over most Wi-Fi, or on most cloud servers.

- [x] (done 2026-12-20: `desktopManager.keepFresh` restarts it when no viewer, window or program is open.) After an agent upgrade a running desktop (`desktop run`) is still the old binary: the new guest asks it for open,
  switch and close and gets "unknown operation". Restart a stale desktop from the guest (same user, size, keymap), or answer
  with a coded error the host maps to `ErrAgentTooOld` (found 2026-12-17).
- [ ] OpenRC: `connect` before the init system is ready still starts a detached agent (`install` ends it now, but the
  early copy is not prevented as it is for systemd).
- [x] Screen and Terminal tabs fit the window (2026-12-17): the stage / terminal take the height that is left (CSS, no measured pixels; minimum 18rem / 16rem), compact controls (one toolbar row, clipboard as a switch, windows as a one-line strip, one status line, notices over the stage), the new desktop is asked for the measured stage size. Pictures `build/client-shots/fit-*.png`; tests `web/e2e/fit.spec.ts`.
- [x] The watching page (2026-12-17): the Screen tab opens by itself with a read-only watch of a screen an AI client holds ("NAME is using this desktop. You're watching.", Take over as the main button, full screen / screenshot / fit kept, everything that acts gone, a dashed frame and a "Watching" tag, a place for "read the clipboard N minutes ago"); closes 4001 (go over to watching, no "Screen closed"), 4010 (has finished, with Open), 4011; `screen_not_held` and `screen_watchers_full` handled; Watch on the AI clients page. Mock: watch, caps, the close codes, `clipboard_read_at`. Tests `web/e2e/watch.spec.ts`, `web/tests/screenwatch.test.tsx`, a11y, fit at five sizes; pictures `build/client-shots/watch-*.png`. Daemon browser test (`web/e2e-daemon/daemon.spec.ts`, last test) passes against the real handler, 19/19. Open: `clipboard_read_at` is read defensively (`MCPScreenInfo` has no such field in `schema.d.ts` yet).
- [x] Web UI behind a dev tunnel and identity-aware proxies, diagnostics for refusals (2026-12-18): see JOURNAL. Open: not tried against a real dev tunnel, IAP or Cloudflare Access; `mcp_url` of a new token is still the loopback address; a WebSocket that a proxy refuses says nothing of why (the event stream says it).
- [ ] Log in with the identity an identity-aware proxy asserts (verify its signed JWT: Google IAP `X-Goog-Iap-Jwt-Assertion`, Cloudflare Access `Cf-Access-Jwt-Assertion`) instead of, or beside, the login link. Not built: today the identity headers are ignored and the link is the only way in.
