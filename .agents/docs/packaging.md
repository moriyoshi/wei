# Packaging: the .deb and the WSL image

For whoever builds, checks or changes the packages. What users need is in
[docs/install.md](../../docs/install.md) and [docs/install-wsl.md](../../docs/install-wsl.md).

## Build the package yourself

```sh
make tools                    # once: the pinned Go and og, into .tools/
make deb                      # build/wei_VERSION_amd64.deb and build/wei-obi_VERSION_amd64.deb (optional: OBI), and the OBI source beside them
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
after `make wsl` for the tray launcher and image. Both packages use go-winui for first-launch setup and require Windows App Runtime 1.8 x64. For a local preview that
also opens the WinUI client, run `make msix-desktop` with the same `OUT_DIR`.
The latter uses the separate Desktop module with go-winui pinned in `desktop/go.mod`.
For certificate-free installation on a Windows 11 test host, use
`make msix-dev` or `make msix-desktop-dev`. The same targets build single-file setup executables that request elevation for deployment and then activate wei in the original session. Installing these executable
packages with `-AllowUnsigned` requires elevation and affects all users.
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

## The package version (`packaging/debversion.sh`)

One script, `packaging/debversion.sh`, turns the build's `VERSION` (the Makefile's `git describe --tags --always --dirty`, or
`dev` without Git) into the Debian version. The Makefile (`VERSION_DEB`), `packaging/deb/build.sh` both call it, so the package and the WSL image (which takes the version from the file names
and checks the control fields) agree; its output is accepted as its input, so passing it twice changes nothing. The
programs keep saying the `git describe` text (`weid version`, `wei --version`, `wei-tailscale --version`,
`wei-logd --version`); the build scripts convert what they say with the same script before comparing it to the package
version.

| `git describe` says | Debian version | Why |
|---|---|---|
| `v0.4.0` | `0.4.0` | a release: `vX.Y.Z` |
| `v0.4.0-3-g1a2b3c4` | `0.4.0+3.g1a2b3c4` | after 0.4.0, before 0.4.1 (`3` and `12` compare as numbers) |
| `...-dirty` | `+dirty` appended | a tree with changes: after what it was made from |
| `2412581-dirty`, `dev`, `v0.4.0-rc1` | `0~2412581+dirty`, `0~dev`, `0~v0.4.0.rc1` | not a release: below every release |

Only `vX.Y.Z` (and what `git describe` adds to it) is a release. The rule used to be "starts with a digit", and a commit
hash can start with one: `2412581-dirty` became a package version that Debian sorts **above** 0.4.0, so a test build would
have replaced a release on `apt upgrade`, and its hyphen made it a non-native package (lintian wanted
`changelog.Debian.gz`). The packages have no revision (no hyphen), so they are native and carry `changelog.gz`.
`packaging/test-debversion.sh` has the table above and the orderings (`dpkg --compare-versions`); `make debversion-test`
runs it. A version that is not made by the script (`0~dev1` for the upgrade tests) is fine as long as it passes through
it unchanged.

## Manual pages

`wei(1)` and `weid(8)` are written by the programs while the package is built (`wei man`, `weid man`; `packaging/deb/build.sh`
gzips them into `usr/share/man`), from `internal/manpage` and the programs' own definitions: the kong model for `wei` (every
visible command and option; `internal/vagrantcli/man.go`) and the command table and flag sets for `weid` (`cmd/weid/man.go`,
the `ui` flags from `internal/uicmd`). A new command or flag therefore appears by itself; a test in each package fails if
one is missing. The date in the footer is `SOURCE_DATE_EPOCH`, so the page is reproducible. `weid` is section 8 (a daemon,
though people run `weid ui`). `packaging/deb/verify.sh` checks that they exist, that `groff -man -ww` has no warning, that
`man -l` renders them, and that each command of `--help` has a heading.

## Lintian

The package is clean with `lintian --info --pedantic` (Debian 13, lintian 2.122):

```sh
podman run --rm -v $PWD/build:/b:ro docker.io/library/debian:trixie-slim sh -c \
  "apt-get update -qq && apt-get install -y -qq --no-install-recommends lintian >/dev/null && \
   lintian --info --pedantic /b/wei_*.deb"
```

The overrides (`packaging/deb/lintian-overrides`) are for what is intended and each has a
comment (`wei-obi` has its own file, `wei-obi.lintian-overrides`): static Go programs, no hardening flags on the Go program that uses glibc, a service with no `[Install]`
(started by its socket), and `LICENSE` in the doc folder (the documents and the WSL verifier point to it). An override that
lintian reports as unused or mismatched is removed, not kept "in case". The maintainer scripts do not use `adduser`:
`systemd-sysusers` makes the users, and the packages depend on it (`systemd | systemd-standalone-sysusers |
systemd-sysusers`), so a fallback would be a path that is never taken and would need a dependency of its own. The binary
control files have no `Vcs-*` fields (they belong to source packages), and changelog lines are at most 80 characters.

## Built on GitHub Actions

`.github/workflows/packages.yml` runs `make wsl` (both packages and the WSL image, each through its verify script) and
`packaging/wsl/test-oobe.sh`, writes `SHA256SUMS` and a build provenance attestation (`gh attestation verify FILE --repo
moriyoshi/wei`), and keeps the files as an artifact for 14 days. Start it by hand (Actions, "packages", "Run workflow"), or
push a tag `vX.Y.Z`: then it also makes a **draft** release with the files, which a person reads and publishes. The version is
`git describe`'s converted by `packaging/debversion.sh` (above), so an untagged build is `0~<hash>`. The MSIX is not built there (Windows and a signing certificate). The
`packages` job of `ci.yml` builds and verifies the two `.deb` files on every push, without the image.

## The Tailscale host program (in the main package)

`wei-tailscale` (static Go, built with `make tailscale`, about 25 MB unpacked, 7 MB packed) is in the main `.deb`
(`/usr/libexec/wei/wei-tailscale`), with its units (`wei-tailscale.service`, `.path`,
`-reload.service`), `tailscale.env` (a second conffile) and the user in `wei.sysusers`. There is no package of its own
(nothing was released with one). `postinst` removes an enabling an administrator made by hand, so that nothing starts the program
while the feature is off; `postrm purge` deletes the state. Properties of the units that other code relies on:

- No `[Install]`: nothing enables them. The daemon starts them when the feature is on (`internal/daemon/narrow.go`,
  `internal/tailnet/units.go`) and checks every 20 seconds; the service has `ConditionPathExists=/run/wei/narrow.sock`,
  which the daemon makes only while the feature is on, so a `systemctl start` with the feature off is skipped.
- The host key is optional. `ExecStartPre=+` copies `/etc/wei/tailscale.authkey` (when not empty) to
  `/run/wei-tailscale/authkey` (0400, the service's user; `RuntimeDirectory`, so it goes with the service); the program
  reads `$CREDENTIALS_DIRECTORY/authkey` or `$RUNTIME_DIRECTORY/authkey`. Never an argument or a variable.
- `tailscale.manage_service: false` makes the daemon leave the units alone; the e2e simulation uses it because it runs the program
  itself in a network namespace.
- Checks: `packaging/deb/verify.sh` (control, files, the unit block, notices), `make notices-check STRICT=--strict`,
  `packaging/deb/test-upgrade-env.sh OLD.deb NEW.deb` (the upgrade, remove and purge of the whole package in the real test environment;
  run under heavy.lock). The WSL image gets the program with
  the main package, with no other file to fetch (`make wsl` needs no extra deb for it).

## The log store program (wei-logd, in the package wei)

The log store is the first-party plugin `imbh` (`internal/plugin/logsplugin`); its program, `wei-logd`, is a Go program that links
IMBH (Rust) through `.syso` files that bao made, with `CGO_ENABLED=0`. It is 82 MB (stripped) and needs glibc 2.35 (the plugin's
box is Debian 13, glibc 2.41), so it is the one file of the package `wei` that is not static, at `/usr/libexec/wei/wei-logd`,
and it never runs on the host: the daemon pushes it into the plugin's container at every start and runs `--selftest`. There is no
separate package (`wei-logs` was retired 2026-12-31, nothing having been released) and no host-wide collector. Where the
evidence for the choice is: `build/imbh/trial.md` (not in Git) and the journal.

```sh
make native NATIVE_URL=/path/to/imbh-native.tar.xz   # once: the checked tarball of the Rust part, into packaging/imbh/out/native
make logd                      # bin/wei-logd (stock Go, no cgo; checks _cgo_init and the glibc floor)
make logs-test                 # go test in logd/ (the store behind the plugin's HTTP handler, the program)
make deb                       # build/wei_VERSION_amd64.deb: needs bin/wei-logd (amd64 only; arm64 gets no store program)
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
- **How it runs.** As the plugin `imbh`, in a container of its own (catalogue entry `logs-image`, `plugin_image: imbh`, Debian 13,
  account `wei-plugin` uid 10001), with the volume `data` at `/var/lib/wei-plugin/data` (quota 4 GiB), while a machine of the
  environment runs and for the grace after (a read of a stopped store wakes it). The program listens on port 9006 and speaks
  plain HTTP: `POST /v1/logs|traces|metrics` (the daemon's delivery of unread OTLP), `POST /v1/store` (the store protocol,
  JSON, `internal/logstore/remote`), `POST /v1/forget` and `GET /v1/health`. Its limits come from the plugin's settings
  (`retention-hours`, `max-mib`, as `WEI_SETTING_*`); its container has 256 MiB and 1 CPU by default (the setting `memory-mib` raises the memory), and the program sizes its buffers to a quarter of the container's memory, read from its cgroup ("Resources" in the observability design). The leaf package `internal/logstore/logsrv` is all the program links of the
  daemon's tree (the handler, the OTLP intake and the checks), so `logd/` needs few modules.
- **How the daemon finds it.** `logs.store` is `plugin` by default: `internal/logstore/pluginstore` routes each call to the
  environment's plugin (`StoreCall`), answering 503 `log_store_unavailable` ("turn on the plugin imbh") when it is off.
  `off` is the only value that makes the API answer 501; `memory` is for tests and the fake daemon. `/usr/libexec/wei/wei-logd`
  is looked up there, then next to the daemon's executable; `internal/plugin/builtin/logsprogram.go` hashes it (cached by stat)
  into the manifest's program digest.
- **In the WSL image.** The image holds the one package, so the store program is there with no other file to fetch. `make wsl`
  depends on `deb`; `packaging/wsl/verify-tar.py` checks the file, its notices and that no `wei-logs` package, units or user exist.
- **Upgrade, remove, purge.** Like any file of the package: a new program is a new manifest digest, and the plugin's card asks
  for acceptance. The data is in the environment's volume, which the package never touches.
- **Licences.** `packaging/imbh/notices.py` writes `THIRD_PARTY_NOTICES-wei-logd.txt` into the package: the Go standard library
  and modules of the program, IMBH's licence and its list of Rust crates, bao's three notice files, and a note on libgcc and
  zstd; `packaging/deb/build.sh` and `verify.sh` refuse an incomplete one.
- **After a change of Go**, run `packaging/imbh/verify-native.sh`; after a new tarball, `make logd`, `make logs-test` and the
  `make e2e-pkg`.

## OBI, the eBPF instrumentation (the optional package wei-obi)

OBI is **not in the package `wei`**: it is the optional package `wei-obi` (decided 2027-01-01, so that `wei` stays about 69 MB and ships and touches nothing
of it). The package holds [OBI](https://opentelemetry.io/docs/zero-code/obi/) (OpenTelemetry eBPF Instrumentation) and the small program that runs it for
containers; the design and why are in [design/obi.md](design/obi.md). What is in it:

| File | What |
|---|---|
| `/usr/libexec/wei/obi` (0755, root) | the release's own program (static Go, about 149 MB, with its debug information), **unmodified**: its sha256 is the one in `scripts/obi.sha256` |
| `/usr/libexec/wei/wei-obi` (0755, root) | the helper (`cmd/wei-obi`, static Go, `make obi-helper`) that starts OBI for each opted-in container; the guest agent runs OBI in VMs, from bytes the daemon sends |
| `/usr/lib/systemd/system/wei-obi.service` | the helper's unit; enabled and started by the package's `postinst` like `wei-isolate.service`. `weid.service` does not name it (the daemon looks for the helper when a person turns the switch on), and the unit only says `Before=weid.service` |
| `/usr/lib/sysusers.d/wei-obi.conf` | the user `wei-obi` (made by `postinst`; never removed) |
| `/usr/share/doc/wei-obi/{copyright,changelog.gz,THIRD_PARTY_NOTICES.txt}` | its own copyright file (`packaging/deb/wei-obi.copyright`), and the notices of what is compiled into the helper and of OBI's licences that matter beyond Apache-2.0 (`notices.py generate --package obi`) |
| `/usr/share/doc/wei-obi/obi/{LICENSE,NOTICE,NOTICES/}` | the release's own notices (the licence text of every module compiled into it, 276 files, about 11 MB unpacked), copied as they come |

`Depends:` is `wei (= <the same version>)`, `util-linux (>= 2.38)` (the helper runs `nsenter`, `unshare` and `setpriv`; a versioned dependency, because lintian
refuses an unversioned one on an essential package), `init-system-helpers` and the sysusers provider. So `wei-obi` cannot be installed with another `wei`,
and removing `wei` removes it. Sizes (v1.0.1, amd64): `wei` 68.9 MB compressed and 248 MB installed (as before OBI), `wei-obi` 51.8 MB and 162 MB.
The WSL image **has `wei-obi` installed** (decided 2027-01-01: it is a whole distribution, and a person would otherwise have to install it with apt in a
distribution that has no way to be told); `packaging/wsl/build.sh` takes `OBI_DEB` (default: the newest `wei-obi_*.deb` beside the `wei` one, and its version must
be that one's), the `Containerfile` installs both, and `packaging/wsl/` has no size limit that this touches (the image grew by about 50 MB).

**The pins.** `scripts/obi.versions` (`OBI_VERSION`, `OBI_URL_BASE`) and `scripts/obi.sha256` (the sha256 of the release's tarball and of the `obi` program
inside it, for amd64 and arm64, and of the source tarball). Two more places must say the same version: the constant `Version` of `internal/obi` and
`packaging/notices/bundled.txt` (the record "OBI (OpenTelemetry eBPF Instrumentation)", which says `in: obi`, so that `notices.py` puts it in the notices of
`wei-obi` and not of `wei`). `go test ./internal/obi` (`TestPinnedVersion`), `make notices-check` and `packaging/deb/build-obi.sh` each fail when they disagree.

**`make obi`** runs `scripts/obi.sh` for the host's architecture. When `build/obi/<version>/<arch>/obi` is there and has the pinned sha256 it does nothing
and uses no network. Otherwise it downloads the tarball into `build/obi/<version>/dl/` (a new folder for each version), checks the tarball's sha256 **before**
it unpacks anything, lists it and refuses one that holds anything but `obi`, `LICENSE`, `NOTICE` and `NOTICES/` (links, devices and paths that leave the folder
too), unpacks it in a scratch folder, checks the program's sha256 and that it is a static ELF of the right architecture, and moves the files into place:
`build/obi/<version>/<arch>/obi`, `build/obi/<version>/{NOTICES,LICENSE,NOTICE}` (the same for both architectures; a second architecture's must agree with the
first's or the script stops). Then the Makefile copies the program to `bin/obi`. **`make obi-source`** (`scripts/obi.sh --source`) fetches and checks the
release's source tarball, `obi-v<version>-source-generated.tar.gz`, into the same `dl/` folder, and unpacks nothing. With no network and nothing fetched the
script stops within about a minute and says what to do: `OBI_TARBALL=/path/to/obi-v<version>-linux-<arch>.tar.gz scripts/obi.sh` (checked like a download), or
`OBI_URL_BASE=` a mirror (`file://` works; the checksums still apply). `make obi-test` (`scripts/test-obi.sh`, in CI, no network) runs the script against a
stand-in release: a good one, a changed program, a wrong checksum, a link, a stray file, a path with `..`, a script as the program, an unpinned version, no
network, and the source tarball. `scripts/obi.sh arm64` fetches the arm64 release as well (pinned, so a later arm64 package needs no new pin); the package
itself is amd64 only, and `build-obi.sh` refuses anything else.

**The packages.** `make deb` depends on `obi`, `obi-source` and `obi-helper`, runs `packaging/deb/build.sh` (wei) and then `packaging/deb/build-obi.sh` (wei-obi,
with `OBI_WITH_SOURCE=1`), and `packaging/deb/verify.sh WEI.deb WEI-OBI.deb` checks both (without the second argument only wei is checked, and that it holds
nothing of OBI). `make e2e-pkg` (so `make e2e-podman`) builds both too, without the source: the podman harness image installs both (`test/incus/Containerfile`
takes `wei-obi.deb` if `run.sh` found one beside the `wei` package, and the image's label covers both: `internal/e2e/podman.go` computes the same key).
`build-obi.sh` refuses to pack when `bin/obi` is not a static x86-64 ELF with exactly the pinned sha256, when the notices folder is missing, a link, or has a name
with a space, when `internal/obi.Version` and `scripts/obi.versions` differ, or when `bin/wei-obi` is not static, does not run, or says another version than
`VERSION`. `verify.sh` checks the files and modes (and that there are no others), the program's sha256 against the pin, the unit (capabilities only from the ten the
design lists, none ambient, sandbox keys, `systemd-analyze verify`, no `Requires=`/`BindsTo=` of the daemon), that `weid.service` does not name it, the maintainer
scripts, the user, the exact dependency on `wei`, the notices and the copyright file's source note. `test-install.sh OLD NEW WEI-OBI` installs, removes and purges
`wei-obi` on top of `wei` in a container. In the WSL image `packaging/wsl/verify-tar.py` checks the same files, the program's sha256 (read while the archive is
read, nothing written out), that the unit is enabled, the user exists and `wei-obi` is installed at wei's version.

**The licences and the source.** `bundled.txt` lists OBI (Apache-2.0 for the program; the notices folder has the rest). The eBPF programs inside it say "Dual
MIT/GPL" (two say "GPL") in their licence section, and the libbpf headers compiled into them are LGPL-2.1 OR BSD-2-Clause (`compiler.h`: GPL-2.0-only OR
BSD-2-Clause), so the notices of `wei-obi` carry the GPL-2.0, LGPL-2.1 and BSD-2-Clause texts (`packaging/notices/texts/obi/`, copied from the release) and the
MPL-2.0 text (two HashiCorp modules are in it). The owner decided (2027-01-01) to publish **the exact source ourselves**: `make deb` copies the verified
source tarball to `build/wei-obi_<version>_source/obi-v<version>-source-generated.tar.gz` (with a `SHA256SUMS`), and `wei-obi`'s copyright file says it is
"published next to this package in the release of wei" under that name, with its sha256. **The release workflow must publish that file beside the debs**:
`packages.yml` uploads it and lists it in `SHA256SUMS` and in the draft release (never run yet: TODO.md). A package that is passed on without the release (a
mirror of the `.deb` only) does not carry it; the copyright file names the upstream release as the other place.

**To bump OBI**: read the release notes; take the sha256 of the new tarballs from the release's `SHA256SUMS` (and of the source tarball); fetch each into a new
folder, check them, unpack, and compute the sha256 of `obi`; change `scripts/obi.versions` and `scripts/obi.sha256` (tarballs, programs, source), `internal/obi.Version`
and the `version:` of the record in `packaging/notices/bundled.txt` together, and the file names and sha256 in `packaging/deb/wei-obi.copyright`; compare the new
`NOTICES/` with the texts in `packaging/notices/texts/obi/` (a new licence is a decision); run `make obi obi-source obi-test notices-check`, `go test ./internal/obi`,
and a package build. The sizes of the amd64 release (v1.0.1): tarball 61 MB, program 149 MB (debug information included: the package is not stripped, so that the
checksum is the release's; stripping would save about 27 MB of the 52), source 27 MB.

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

Not yet done: a man page, and checks on hosts other than Debian 13.

## Checking the WSL image

```sh
make deb && packaging/wsl/build.sh      # the .deb; or just: make wsl
packaging/wsl/verify.sh              # inspects build/wei.wsl
```

`build.sh` needs podman and python3 and the package. It builds the image, exports it with
numeric owners and file capabilities kept, and writes
`build/wei.wsl`, a `.sha256` file and
`build/wei-manifest.json`. The manifest holds a placeholder URL
until we decide where to host the file. `verify.sh` checks the finished
archive against the rules in Microsoft's guide and ours, without installing
it.

To move to another Incus version, change `packaging/wsl/incus-version.txt`
and rebuild. There is no automatic update in this version.

The image also carries `wei-pipe-relay.exe` (`make pipe-relay`; `build.sh` refuses a file that is not a Windows x86-64 program, and `verify.sh` looks at its PE header)
and `windows-ssh-agent`, the script that is the daemon's `ssh_agent.command` there ([design/ssh-agent.md](design/ssh-agent.md#as-built-the-wsl-relay)). The relay needs no notices
entry of its own (go-winio and x/sys are listed for the daemon). The daemon's unit stays without `AF_VSOCK`, which interop needs: the script runs the relay as a unit of its own.

The scripts in the image have tests that need no WSL: `packaging/wsl/test-oobe.sh`
(first run), `test-storage.sh`, `test-open.sh`, `test-windows-ssh-agent.sh` and `test-firmware.sh` (the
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
