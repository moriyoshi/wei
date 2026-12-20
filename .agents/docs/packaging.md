# Packaging: the .deb and the WSL image

For whoever builds, checks or changes the packages. What users need is in
[docs/install.md](../../docs/install.md) and [docs/install-wsl.md](../../docs/install-wsl.md).

## Build the package yourself

```sh
make tools                    # once: the pinned Go and og, into .tools/
make deb                      # build/wei_VERSION_amd64.deb
make packages                 # both .debs and the WSL image (which holds both), and their checks
make packages OUT_DIR=build/next IMAGE_TAG=localhost/wei-next:build   # elsewhere
```

`make deb` builds everything the package holds, in order: the screen viewer
(`make screen`, Go compiled to WebAssembly), the web UI that bundles it (`make ui`,
which needs og), the guest agent, the daemon and the command line. It then:

- **refuses a daemon that is not a release build.** `scripts/check-release.sh`
  fails if the daemon links the fake engine (`make release-check` runs it alone),
  and `packaging/deb/build.sh` fails if the daemon has no command line beside it,
  no screen viewer (its WebAssembly file and worker) in its web UI, or a list of
  dependencies and licences that nobody has reviewed;
- packs, and then looks into the finished package and runs its programs
  (`packaging/deb/verify.sh`): the web UI is served with a policy that lets the
  viewer run, the WebAssembly is served, `wei mcp --help` works, a
  Vagrantfile is read with no Ruby on the computer, and the notices are complete.

`make wsl` makes the WSL image from that package and checks the archive the same way.
Run each as its own command after `make tools`; the Go part needs only the module
cache (or the module proxy, once). `make cli` builds only the command line
(`bin/wei`, static).

On Windows 11 x64 with Windows SDK tools and WSL interop, run `make msix`
after `make wsl` for the tray launcher and image. For a local preview that
also opens the WinUI client, run `make msix-desktop` with the same `OUT_DIR`.
The latter needs the separate Desktop module and sibling Reactor checkout.
See the [MSIX build and verification notes](../../packaging/wsl/msix/README.md)
for prerequisites, signing, and how to test the two variants.

`make tools` downloads the official Go release (from go.dev) and og, the tool
that builds the web UI (from its GitHub release), checks both against the
SHA-256 values in `scripts/tools.sha256`, and only then unpacks them into
`.tools/`, which Git ignores. It does nothing when the right versions are
already there, and a wrong checksum stops it before anything is unpacked. The
versions are in `scripts/tools.versions`; the Go one must equal the `go` line
of `go.mod`. It supports Linux on x86-64 only; elsewhere install Go and og
yourself (the Makefile uses `go` from `PATH` when `.tools/go` is absent), or
set `TOOLS_GO_URL` / `TOOLS_OG_URL` to a mirror (the checksums still apply).
Run it as its own command, before the other targets.

`make build` works without the web UI (the daemon then answers 503 on its UI
address); `make ui` needs og. The package script needs `dpkg-deb`; without it, it
packs inside a `debian:trixie-slim` container with podman.

## Built on GitHub Actions

`.github/workflows/packages.yml` runs `make wsl` (both packages and the WSL image, each through its verify script) and
`packaging/wsl/test-oobe.sh`, writes `SHA256SUMS` and a build provenance attestation (`gh attestation verify FILE --repo
moriyoshi/wei`), and keeps the files as an artifact for 14 days. Start it by hand (Actions, "packages", "Run workflow"), or
push a tag `vX.Y.Z`: then it also makes a **draft** release with the files, which a person reads and publishes. The version is
`git describe`'s, so an untagged build is `0~<hash>`. The MSIX is not built there (Windows and a signing certificate). The
`packages` job of `ci.yml` builds and verifies the two `.deb` files on every push, without the image.

## The Tailscale host program (in the main package)

`wei-tailscale` (static Go, built with `make tailscale`, about 25 MB unpacked, 7 MB packed) is in the main `.deb`
(`/usr/libexec/wei/wei-tailscale`), with its units (`wei-tailscale.service`, `.path`,
`-reload.service`), `tailscale.env` (a second conffile) and the user in `wei.sysusers`. It was a package of its own
until 2026-12-19; the main package now `Replaces:`/`Breaks: wei-tailscale (<< VERSION)`, so dpkg moves the files,
keeps the edits of `tailscale.env`, the state in `/var/lib/wei-tailscale`, the user and group. `postinst` removes the
old package's enable links; `postrm purge` deletes the state of both. Properties of the units that other code relies on:

- No `[Install]`: nothing enables them. The daemon starts them when the feature is on (`internal/daemon/narrow.go`,
  `internal/tailnet/units.go`) and checks every 20 seconds; the service has `ConditionPathExists=/run/wei/narrow.sock`,
  which the daemon makes only while the feature is on, so a `systemctl start` with the feature off is skipped.
- The host key is optional. `ExecStartPre=+` copies `/etc/wei/tailscale.authkey` (when not empty) to
  `/run/wei-tailscale/authkey` (0400, the service's user; `RuntimeDirectory`, so it goes with the service); the program
  reads `$CREDENTIALS_DIRECTORY/authkey` or `$RUNTIME_DIRECTORY/authkey`. Never an argument or a variable.
- `tailscale.manage_service: false` makes the daemon leave the units alone; the e2e simulation uses it because it runs the program
  itself in a network namespace.
- Checks: `packaging/deb/verify.sh` (control, files, the unit block, notices), `make notices-check STRICT=--strict`,
  `packaging/deb/test-tailscale-upgrade.sh OLD-TAILSCALE.deb NEW.deb` (podman, systemd container: upgrade from the separate package,
  the unit as the daemon uses it, sandbox line by line, remove, purge; run under heavy.lock). The WSL image gets the program with
  the main package, with no other file to fetch (`make wsl` needs no extra deb for it).

## The log store package (wei-logs)

The program that keeps machines' logs, `wei-logd`, is a Go program that links IMBH (Rust) through
`.syso` files that bao made, with `CGO_ENABLED=0`. It is 82 MB (stripped) and needs glibc 2.35, so it is a package of its
own and the daemon's package stays static: that one only `Suggests: wei-logs (= VERSION)`. The package
`Depends: libc6 (>= 2.35), wei (= VERSION)`: both are upgraded together. Where the evidence for the choice
is: `build/imbh/trial.md` (not in Git) and the journal.

```sh
make native NATIVE_URL=/path/to/imbh-native.tar.xz   # once: the checked tarball of the Rust part, into packaging/imbh/out/native
make logd                      # bin/wei-logd (stock Go, no cgo; checks _cgo_init and the glibc floor)
make logs-deb                  # build/wei-logs_VERSION_amd64.deb, then packaging/logd/verify.sh on it
make logs-test                 # go test in logd/ (the store, the socket protocol, the program)
make packages                  # both .debs and the WSL image; a missing store package or native files is an error
packaging/logd/test-install.sh OLD.deb NEW.deb   # a Debian 13 container with systemd: install, use, upgrade, kill,
                                                 # remove, purge; podman, run under heavy.lock
```

- **The native files** (the 100 MB of `.syso` per architecture) are not in Git. `packaging/imbh/native.sha256` holds
  the checksum of `imbh-native.tar.xz` (23 MB for both architectures; the one pinned now, 11.7 MB, holds amd64 only, and amd64 is all we ship: see the arm64 item in TODO.md); `packaging/imbh/fetch-native.sh` (behind `make native`)
  takes the tarball from a file or an http(s) URL, refuses one with another checksum, checks the names inside and
  the `SHA256SUMS` and the glibc floor, and unpacks it into `packaging/imbh/out/native`, where `logd/go.mod` points.
  Nothing is published yet, so the source is a local file. `packaging/imbh/build-native.sh` makes the tarball from the
  pinned sources (`pins.env`) and the shim, needs Rust and fetches it into its own directory, and a new build means a new
  `native.sha256` in the same change. The same sources give the same bytes, wherever the tree is: the build maps the tree's
  and the cargo cache's paths to fixed names (`--remap-path-prefix`, `-ffile-prefix-map`), and fetches IMBH into
  `shim/vendor/imbh` (ignored), inside the shim's workspace folder, because Cargo hashes a path dependency outside it by its
  absolute path into every symbol name. CI builds it with `.github/actions/imbh-native` (cached by the inputs) and
  `make native` checks it against `native.sha256` like any other copy.
- **The shim** (`packaging/imbh/shim/`, in Git, crate `imbhbao`, Apache-2.0) is the C ABI between IMBH and Go: `ib_open`,
  `ib_call` (an operation number, a request id and a JSON request; the answer is JSON in a buffer that `ib_free` releases),
  `ib_cancel`, `ib_close`, `ib_free`, `ib_version` (reports `IMBH_VERSION` and `IMBH_COMMIT` of `pins.env`) and
  `ib_uncaught_panic` (a test hook). `shim/signatures.json` is what bao reads to make the Go bindings, so a changed
  signature is a changed Go call in `logd/imbhstore/engine.go`. `shim/Cargo.lock` is IMBH's own lock plus the shim's entry;
  its checksum is `SHIM_LOCK_SHA256` in `pins.env` and the build is `--locked`. The profile is size-optimised fat LTO
  (`opt-level = "s"`, one codegen unit): amd64 needs about 5.4 GB for rustc, and arm64 was OOM-killed at 10 GB (TODO.md).
- **How it runs.** `wei-logd.socket` listens on `/run/wei-logd/logd.sock` (root, 0600, directory
  0700) from boot; the first connection of the daemon starts `wei-logd.service`, which has no `[Install]`
  section. A computer that never turns logs on never runs the program. The service is a user of its own
  (`wei-logd`, from sysusers), `StateDirectory=` makes `/var/lib/wei-logd` (0700), and
  the unit limits memory (1 GB), tasks and files and is sandboxed line by line (the container test names each line).
  The program also checks the connecting user itself (`SO_PEERCRED`, `--allow-uid=0`).
- **How the daemon finds it.** `logs.store` is `auto` by default: `internal/logstore/remote/auto.go` stats `logs.socket` at
  every call while it is missing (and at the first call), uses a normal client when it exists, and answers "not
  installed" (an `ErrUnavailable`, so a 503 with the install command) when it is gone, letting go of the connection. So
  installing or removing the package while the daemon runs needs no restart. `remote` always asks; `off` is the only
  value that makes the API answer 501. The package's socket unit makes the file from boot and removes it on stop
  (`RemoveOnStop=yes`): a missing file means "not installed", a file nobody answers on means "not running".
- **In the WSL image.** Decided: the image holds both packages, because the people who use it have no package source to
  fetch the store from. `packaging/wsl/build.sh` takes `DEB` and `LOGS_DEB` (default: `wei-logs_VERSION_amd64.deb`
  next to the daemon's), refuses a missing one or one of another version, and the Containerfile installs both in one apt
  command (the store depends on the daemon at exactly its version). `make wsl` depends on `logs-deb`, so `make packages`
  builds both and needs the native files (`make native`); there is no image without the store. The image needs no setting
  of its own: `logs.store` is `auto`, the socket unit is enabled by the package and the service is not started at boot.
  `packaging/wsl/verify-tar.py` checks the package and its version, the program, both units, the enabled socket, the
  service not enabled, the user, an empty data folder, the licence files and the store's notices. Measured (2026-12-18, version
  0~dev): the `.wsl` is 408,707,358 bytes against 385,514,468 without the store (+23.2 MB, +6.0%), and the unpacked archive
  is 1,148,190,720 against 1,064,888,320 bytes (+83.3 MB, +7.8%).
- **Upgrade** restarts the program (`try-restart`); calls wait in the socket. **Remove** stops both units and keeps
  the data and `/etc/wei/logd.env` (a conffile with the limits); **purge** deletes
  `/var/lib/wei-logd` and says so; the user stays.
- **Licences.** `packaging/logd/notices.py` writes `THIRD_PARTY_NOTICES.txt` of the package: the Go standard library and
  modules of the program, IMBH's licence and its list of Rust crates, bao's three notice files, and a note on libgcc and zstd;
  `build.sh` and `verify.sh` refuse an incomplete one.
- **After a change of Go**, run `packaging/imbh/verify-native.sh`; after a new tarball, `make logd`, `make logs-test` and the
  container test.

## Licences

The package contains the licence of everything linked into its programs, in
`/usr/share/doc/wei/THIRD_PARTY_NOTICES.txt` (with `copyright`, in
Debian's format, and the project's `NOTICE`). It is made at build time by
`packaging/notices/notices.py` from what the build links: the Go standard library
and modules (`go list -deps` for the daemon, the agent, the command line and the
viewer), the npm packages of the web UI (the file og writes), and
`packaging/notices/bundled.txt`, which lists the rest: mruby and its gems, Prism,
the C library mruby was built against (wasi-libc), the LLVM runtime library, the
wasm2go runtime, the font, the keymaps, the Wayland protocol files and the SPICE
code ported from ararat-web. Their texts are in `packaging/notices/texts/` or in
the source tree.

`packaging/notices/inventory.txt` is the reviewed list: every Go module and npm
package, its version, the licence found and a status. The build fails when a
dependency is new, gone or changed (version or licence) until
`python3 -I packaging/notices/notices.py inventory` has been run and the change
read, and `make notices-check` runs that check alone. A licence that is not
permissive is never accepted by the script: it stays `undecided` until a person
changes it, and `make notices-check STRICT=--strict` fails while one is.
`packaging/notices/test.sh` tests the checks.

`filepath-securejoin` is accepted for one reason: its files are under BSD-3-Clause or
under MPL-2.0, each under one of them, and we link only BSD-3-Clause ones. `LINKED_FILES` in
`notices.py` holds that condition: the check reads the licence line of every file that is
linked, and fails when one is under another licence or has none.

Our own code is under the Apache License, Version 2.0 (`LICENSE`, the owner's decision of
2026-12-17). Code adapted from others keeps its notice in the file's header and in `NOTICE`.

`packaging/deb/test-install.sh OLD.deb NEW.deb` (podman) installs, upgrades,
removes and purges two builds of the package in a Debian container, and checks
the command with no Ruby on the computer, the web UI and screen viewer of the
packaged daemon, an upgrade over an older package with a state directory and
running processes, the completion files (zsh in a pty) and what each step leaves
behind. `packaging/deb/verify.sh PACKAGE.deb` looks into a finished package and
runs its programs without installing it (`make deb` does that after building).

`packaging/deb/test-rename.sh OLD OLD-LOGS NEW NEW-LOGS` (podman, no systemd) and
`packaging/deb/test-rename-env.sh` (the real test environment, a machine that keeps running) test the upgrade from the packages
of the name before wei: see the next section.

Not yet done: a man page, and checks on hosts other than Debian 13.

## The rename from incus-provision

The product was called incus-provision (test builds only: nothing was released). The packages `wei` and `wei-logs` have
unversioned `Replaces` and `Conflicts` on `incus-provision`, `incus-provision-tailscale` and `incus-provision-logs` (a versioned
one would not match: the test builds were all `0~dev`), so `apt install ./wei_*.deb` removes the old package first (its prerm
stops the old units, its postrm masks the old unit and withdraws the IncusOS marker) and configures the new one.

The new `postinst` then moves the state, once, with `weid migrate` (`internal/legacy/migrate.go`): `/var/lib/incus-provision` to
`/var/lib/wei`, the log store's folder to `/var/lib/wei-logd`, the Tailscale folder to `/var/lib/wei-tailscale`, and the settings files
of `/etc/incus-provision` to `/etc/wei` (an edited `config.yaml`, `tailscale.env` or `logd.env` is kept with its old paths and names
rewritten; one that is only the old package's default is left to the new package's own). It is done here, and not by the daemon,
because it must happen while every unit is stopped, covers the state of three programs and can be tested without a daemon. When the
old and the new folder both hold data it moves nothing and says so, and `weid serve` refuses to start (`legacy.CheckState`)
until a person decides. It is safe to repeat. The postinst also drops the enabling and masking that the old units left, and, in a
WSL distribution made before the rename, joins the storage units (which keep their old names: Incus recorded the pool's path) to
the new daemon with drop-ins named `legacy-*.conf`.

What the daemon does after that: it reads the old Incus labels (`user.provision.*`, `user.incus-provision.bootstrap`) as the new
ones (`incus.WithLegacyLabels`), and the engine rewrites them on objects that are its own, when nothing holds the machine
(`adoptLegacyLabels`). It never touches an object that has none of our labels. The names of the objects Incus holds are not
renamed (`prv*` bridges, `provision-*` devices and snapshots, `provision-box/` aliases): they say "provision" as a verb, and
renaming a bridge or a device cuts a running machine off. The guest agent moves itself on its next `install`
(`cmd/wei-agent/migrate_*.go`, inside the swap and its rollback: [agent-updates.md](agent-updates.md)); the daemon reads and
talks to an old agent where it is (`api.LegacyLayoutFor`) until then.

The old API path `/provision/1.0` answers 404 with a message that names `/wei/1.0` (no redirect: a client that follows it would
send its token to a path it was not written for). Environment variables are not read under the old names. Vagrantfiles never
named the product (the provider key is `incus`), so they need nothing.

## Checking the WSL image

```sh
make deb logs-deb && packaging/wsl/build.sh      # both .debs, of the same version; or just: make wsl
packaging/wsl/verify.sh              # inspects build/wei.wsl
```

`build.sh` needs podman and python3 and both packages (the daemon's and `wei-logs`). It builds the image, exports it with
numeric owners and file capabilities kept, and writes
`build/wei.wsl`, a `.sha256` file and
`build/wei-manifest.json`. The manifest holds a placeholder URL
until we decide where to host the file. `verify.sh` checks the finished
archive against the rules in Microsoft's guide and ours, without installing
it.

To move to another Incus version, change `packaging/wsl/incus-version.txt`
and rebuild. There is no automatic update in this version.

The scripts in the image have tests that need no WSL: `packaging/wsl/test-oobe.sh`
(first run), `test-storage.sh`, `test-open.sh` and `test-firmware.sh` (the
firmware choice, with a model of Incus's firmware lookup read from the Incus
source in the Go module cache). When you move to another Incus version, read
the firmware lists in its `internal/server/instance/drivers/edk2/driver_edk2.go`
again, run `test-firmware.sh`, and only then change `REVIEWED_INCUS` in
`wei-firmware`; `verify.sh` fails until you do.

## The agents' signing key

`make agent` makes a new ed25519 key for each build with `cmd/wei-sign gen build/agent-sign` (the file
`agent-sign.key`, mode 0600, under `build/`, which Git ignores), builds the Linux and Windows agents with the public half
(`-X github.com/moriyoshi/wei/internal/agent/update.PublicKeyHex`) and the build's serial (`...update.Serial`), and signs a manifest of
both with it (`internal/agent/embedded/bin/manifest.json`, `manifest.sig`, also ignored). The private key is not embedded
anywhere and is not in the package; a build that is kept (a frozen package) keeps its `build/agent-sign` if it wants to
sign again, and nothing else needs it. The agents of one build can only take updates signed by that build's key, so a package
and the agents inside it must come from the same `make agent`: the daemon refuses to serve a manifest that does not match its
embedded agents. See [agent-updates.md](agent-updates.md).

## The documents in the package

`packaging/deb/build.sh` installs every `docs/*.md` and `api/openapi.yaml` in
`/usr/share/doc/wei/`. The documents may link only to each other
(the package has nothing else, and `openapi.yaml` is a sibling that they name in
text, not as a link). `scripts/check-doc-links.py` checks this for the
repository, and `packaging/deb/verify.sh` runs it on the installed folder of the
finished package. `make docs-check` runs it on the repository, and
`scripts/test-doc-links.sh` shows that it fails when it should.

The WSL image gets its documents from the .deb; `packaging/wsl/build.sh` adds
`docs/install-wsl.md` to the build context only so that an image can be built
from a tree without a package.

## Notes on how WSL starts the first-run script

(From the source of WSL, github.com/microsoft/WSL, master, and Microsoft's
documentation; the user page says only what a user needs.)

- The `[oobe]` command runs only when `wsl --install --from-file` registered the
  distribution (`wsl --import` turns it off) and WSL starts a process with no
  command line: `src/windows/service/exe/LxssInstance.cpp` and
  `WslCoreInstance.cpp` set the flag only if `RunOOBE` is set and both the file
  name and the command line are empty. So `-e ...` and `--no-launch` skip it,
  while `wsl -d NAME -u root` (no command) still runs it.
- `src/linux/init/init.cpp` runs it as `sh -c <command>` as root, and only on
  success starts the shell as `oobe.defaultUid` (unless `-u` was given). Then
  `WslCoreInstance::ReadOOBEResult` clears `RunOOBE` and stores that UID as the
  distribution's default. A failing command blocks the shell and runs again next
  time, which is why the script is written to be repeated. Nothing in WSL's code
  requires the UID to be 1000. The one place the number appears is
  `LX_INIT_DEFAULT_PLAN9_MOUNT_OPTIONS` (`uid=1000;gid=1000`, `lxinitshared.h`),
  the default options of the virtiofs share of each fixed drive; whether that
  overrides the `uid=` of the guest's own mount of `/mnt/c` was not read, so
  `stat -c %u /mnt/c` on a real WSL is the check.
- The owner of `/mnt/c` is meant to follow the default user: `config.cpp` takes
  the UID from `[user] default` (`getpwnam`) when the distribution starts, else
  the stored `DefaultUid`, mounts DrvFs with `uid=` and the user's `gid=`, and
  `init.cpp` re-applies it after a successful OOBE.
- `--cd DIR` with a path starting with `/` (or `~`) is used as the Linux
  directory as it is (`ChangeDirectory` in `WslClient.cpp`).
- `defaultUid` is applied only by a run of the first-run script that WSL starts
  itself. The unattended way relies on `[user] default=` in `/etc/wsl.conf`,
  which `init.cpp` prefers to the stored UID and which `config.cpp` reads once,
  when the distribution starts, so `wsl --terminate` is needed afterwards.
- The Windows program of `xdg-open`/`explorer.exe` is started directly by its
  absolute path, with no `cmd` or PowerShell. WSL's `/init` builds the Windows
  command line with the standard quoting for `CommandLineToArgvW`
  (`FormatCommandLine` in `src/windows/common/interop.cpp`), and the only program
  that sees the address is `rundll32.exe url.dll,FileProtocolHandler`. Before
  that, every byte that is not a URL character and every `%` that does not start
  a `%XX` escape is written as `%XX`. Programs start from the Windows folder, so
  Windows does not warn about a UNC current directory.
- Where `$BROWSER` is set: login shells (`/etc/profile.d`), interactive bash
  that is not a login shell (`/etc/bash.bashrc`), and systemd user sessions
  (`/etc/environment.d`). It cannot be set for `wsl -d NAME -e COMMAND`: WSL
  builds that environment itself.
- Tests that need no WSL: `packaging/wsl/test-oobe.sh` (first run),
  `test-storage.sh`, `test-open.sh` (stand-ins for the Windows programs) and
  `test-firmware.sh` (the firmware choice, with a model of Incus's firmware
  lookup read from the Incus source in the Go module cache). When you move to
  another Incus version, read the firmware lists in its
  `internal/server/instance/drivers/edk2/driver_edk2.go` again, run
  `test-firmware.sh`, and only then change `REVIEWED_INCUS` in
  `wei-firmware`; `verify.sh` fails until you do. `packaging/wsl/verify.sh`
  also fails while the pinned Incus version has either of the two firmware names.
