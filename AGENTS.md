# Guide for coding agents

`wei` supervises development machines for your edit, run and test loop, on Incus: a Go
daemon (`weid`) with an embedded guest agent and web UI, shipped as a
`.deb` and as a WSL distribution.

## Read first

- [JOURNAL.md](JOURNAL.md): findings, decisions and their reasons. Search it
  before you "fix" something that looks odd.
- [TODO.md](TODO.md): open work. Update it when you start or finish an item.
- [api/openapi.yaml](api/openapi.yaml): the API contract. Change it first, then
  the code, then run `npm run gen` in `web/`.
- [.agents/docs/testing.md](.agents/docs/testing.md): the test layers and the E2E harness.
- [.agents/docs/](.agents/docs/README.md): notes for people who change the code (designs,
  packaging, internals). Put there what a user does not need.
- [docs/](docs/): what the product does, for its users. It ships in the package, so it
  must not link to anything outside `docs/` (`make docs-check`).

## Rules

- No WSL-specific code in the daemon, and no "wsl" in product names. WSL belongs in
  `packaging/wsl/`.
- Never change or delete Incus objects, network interfaces or firewall rules that
  we didn't create.
- Guests are untrusted: don't use a path, command or address from a guest on the
  host.
- The guest agent stays free of libc: no cgo and no native code (`.syso`), since it runs
  in guests we know nothing about. `cmd/wei-agent/libcfree_test.go` checks it.
- Refuse what isn't supported, naming the field. Don't ignore it silently.
- A bug found on a real Incus gets three things: the fix, a fake that behaves like
  the real thing, and a test that fails without the fix.
- The builtin reference in `.agents/docs/testing.md` and `web/src/api/schema.d.ts` are
  generated (`make e2e-docs`, `npm run gen`). Don't edit them by hand.

## Before you call it done

The Makefile uses Go and `og` from `.tools/`, which isn't in Git: `make tools`
fetches the pinned versions there (versions in `scripts/tools.versions`,
checksums in `scripts/tools.sha256`; change them together with `go.mod`). Put
`.tools/go/bin` first in `PATH` and set `GOTOOLCHAIN=local`.

```sh
go vet ./... && gofmt -l api client cmd internal
make lint              # golangci-lint, pinned; .golangci.yml says what it leaves out
CGO_ENABLED=1 go test -race ./...
make e2e-check e2e-fake
make docs-check        # dead links, and links from docs/ into .agents/
make e2e-podman        # a real Incus, containers only, about 20 minutes
```

For JavaScript and TypeScript anywhere: `make lint-js` and `make fmt-js-check` (`make fmt-js` formats). For `web/`: `npm run typecheck`, `npm test` and `npm run e2e` (or `scripts/pw.sh`,
which runs the browser tests in a container when no browser is installed). For
`packaging/wsl/`: `packaging/wsl/test-oobe.sh`, `make wsl` and `make wsl-verify`.

VMs and btrfs need `--target host` inside a WSL distribution made from our image.
Ask before importing, stopping or removing a distribution, and never run
`wsl --shutdown`: it stops everyone's. Run one harness at a time.

## Keep the journal

After work that taught you something, append a dated entry to `JOURNAL.md`: what
was wrong, why, what you decided, and the evidence. Don't rewrite old entries,
and don't log routine changes. Leave out names, email addresses and other
personal details.
