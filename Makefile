# Build for wei. Everything configurable is up here.

PRODUCT        := wei
DAEMON         := weid
# The daemon with the in-memory engine, for the fake end-to-end target and for
# UI development. Never packaged: scripts/check-release.sh makes sure of it.
DAEMON_FAKE    := weid-fake
AGENT          := wei-agent
MODULE         := github.com/moriyoshi/wei

# The pinned toolchain: GO_VERSION and OG_VERSION. `make tools` fetches it into
# .tools/ (see scripts/tools.sh).
include scripts/tools.versions

# Prefer the repository's pinned toolchain when it is present. This is decided
# when make starts, so run `make tools` on its own before the other targets.
GO_ROOT        := $(CURDIR)/.tools/go
GO             := $(if $(wildcard $(GO_ROOT)/bin/go),$(GO_ROOT)/bin/go,go)
export GOTOOLCHAIN := local

# og (Oganesson) builds the web UI; it needs no Node or npm. The UI's own
# toolchain pins Vite 8.3.8.
OG             := $(CURDIR)/.tools/og/og-v$(OG_VERSION)-linux-amd64/og
WEB_DIR        := web
UI_DIST        := internal/webui/dist

AGENT_EMBED    := internal/agent/embedded/bin/$(AGENT)
# The agent for Windows guests (amd64), embedded next to the Linux one.
AGENT_EMBED_WIN := internal/agent/embedded/bin/$(AGENT).exe
# The graphical screen client (Go compiled to WebAssembly, run by the page in a
# Web Worker) and the Go runtime's loader for it. Both are built by `make screen`
# and bundled by `make ui`. They are not in Git.
SCREEN_DIR     := web/src/screen
SCREEN_WASM    := $(SCREEN_DIR)/screen.wasm
SCREEN_EXEC    := $(SCREEN_DIR)/wasm_exec.js
# The compressed wasm must stay small: it is downloaded when a screen is opened.
SCREEN_MAX_GZ  := 1300000
BIN_DIR        := bin

VERSION        ?= $(shell git describe --tags --always --dirty 2>/dev/null || echo dev)
LDFLAGS        := -s -w -X $(MODULE)/internal/product.Version=$(VERSION)

.PHONY: all test test-builtin vet build agent daemon daemon-fake cli screen ui release release-check clean help tools docs-check docs-site docs-dev docs-screenshots

all: build

help:
	@echo "make tools     fetch the pinned Go and og into .tools/ (checksummed; linux/amd64 only)"
	@echo "make test      run all Go tests with the race detector, then the built-in Ruby tests without it"
	@echo "make e2e-check|e2e-fake|e2e-podman   the end-to-end scenarios (.agents/docs/testing.md)"
	@echo "make vet       go vet"
	@echo "make build     build the guest agent, the daemon and the command line (into $(BIN_DIR)/)"
	@echo "make screen    build the graphical screen client (WebAssembly) for the web UI"
	@echo "make ui        build the web UI with og and place it for embedding (needs make screen first)"
	@echo "make release   build the daemon, failing if the agent, the web UI or the command line was not built first"
	@echo "make deb|wsl|packages   the packages and their checks (OUT_DIR=build); see Packages below"
	@echo "make notices-check      is the list of licences reviewed, and does each have a text"
	@echo "make docs-check         no dead link or anchor in docs/ and .agents/docs/, and none from docs/ out of docs/"
	@echo "make docs-screenshots   remake the pictures of docs/images/web-ui from the mock (needs podman, and a fresh web/.og build)"
	@echo "make lint-js   oxlint; make fmt-js formats with oxfmt, fmt-js-check only checks (pinned in scripts/oxc)"
	@echo "make lint      golangci-lint (.golangci.yml), the pinned version, built into .tools/ on first use"
	@echo "make docs-site         build the documentation site (VitePress) into docs/.vitepress/dist; docs-dev serves it"
	@echo "make clean     remove generated build output"

# Checks the downloads against scripts/tools.sha256 before unpacking anything,
# and does nothing when the right versions are in place.
tools:
	scripts/tools.sh

test:
	$(GO) test -race -timeout 300s ./...
	$(MAKE) test-builtin

# The built-in Ruby (internal/mruby) is left out of race builds, so its tests skip in the run
# above. This run has no -race, and fails rather than skips if the engine is missing.
test-builtin:
	WEI_REQUIRE_BUILTIN=1 $(GO) test -count=1 -timeout 600s ./internal/mruby/ ./internal/vagrantfile/

vet:
	$(GO) vet ./...

# The agent runs inside guests of unknown distributions, so it is static, and it
# is built first because the daemon embeds it: the Linux one, and the .exe that
# Windows guests get (same program, other build tags; it has no Wayland desktop).
# A key is made for each build (the private half stays in build/agent-sign, which is not in Git; the public half goes into
# the agents, which check the signature of the manifest with it before they take an update over the network): see
# .agents/docs/packaging.md. A manifest left over from an earlier build is harmless: the daemon serves it only when it
# matches the embedded agents.
SIGN_DIR := build/agent-sign
agent:
	mkdir -p $(dir $(AGENT_EMBED))
	$(GO) build -o $(SIGN_DIR)-tool ./cmd/wei-sign
	serial=$$(date +%s); pub=$$($(SIGN_DIR)-tool gen $(SIGN_DIR)); \
	agentflags="$(LDFLAGS) -X $(MODULE)/internal/agent/update.PublicKeyHex=$$pub -X $(MODULE)/internal/agent/update.Serial=$$serial"; \
	CGO_ENABLED=0 GOOS=linux GOARCH=amd64 $(GO) build -trimpath -ldflags "$$agentflags" -o $(AGENT_EMBED) ./cmd/$(AGENT) && \
	CGO_ENABLED=0 GOOS=windows GOARCH=amd64 $(GO) build -trimpath -ldflags "$$agentflags" -o $(AGENT_EMBED_WIN) ./cmd/$(AGENT) && \
	$(SIGN_DIR)-tool sign $(SIGN_DIR) $(dir $(AGENT_EMBED)) "$(VERSION)" $$serial

daemon: agent
	mkdir -p $(BIN_DIR)
	CGO_ENABLED=0 $(GO) build -trimpath -ldflags '$(LDFLAGS)' -o $(BIN_DIR)/$(DAEMON) ./cmd/$(DAEMON)

daemon-fake: agent
	mkdir -p $(BIN_DIR)
	CGO_ENABLED=0 $(GO) build -tags fakeengine -trimpath -ldflags '$(LDFLAGS)' -o $(BIN_DIR)/$(DAEMON_FAKE) ./cmd/$(DAEMON)

# The Vagrant-compatible command line. It needs no agent, so it builds on its own.
cli:
	mkdir -p $(BIN_DIR)
	CGO_ENABLED=0 $(GO) build -trimpath -ldflags '$(LDFLAGS)' -o $(BIN_DIR)/$(PRODUCT) ./cmd/$(PRODUCT)

build: daemon cli

# The screen client is Go compiled to WebAssembly. wasm_exec.js is the loader that
# belongs to the pinned Go, so it is copied from there and never from a download.
screen:
	mkdir -p $(SCREEN_DIR)
	CGO_ENABLED=0 GOOS=js GOARCH=wasm $(GO) build -trimpath -ldflags '-s -w' -o $(SCREEN_WASM) ./cmd/wei-screen
	cp -f "$$($(GO) env GOROOT)/lib/wasm/wasm_exec.js" $(SCREEN_EXEC)
	@raw=$$(wc -c < $(SCREEN_WASM)); gz=$$(gzip -9 -c $(SCREEN_WASM) | wc -c); \
	echo "screen: $$raw bytes, $$gz gzipped"; \
	test $$gz -le $(SCREEN_MAX_GZ) || { echo "screen: over $(SCREEN_MAX_GZ) bytes gzipped"; exit 1; }

# og install writes WebAssembly node_modules that differ from the ones npm
# installs, so it runs in a scratch copy and leaves web/node_modules alone.
# The licence notices for bundled packages must travel with the files.
ui:
	@test -s $(SCREEN_WASM) && test -s $(SCREEN_EXEC) || { echo "ui: the screen client is missing; run make screen"; exit 1; }
	@test -x '$(OG)' || { echo "og is missing (expected at $(OG)); run make tools"; exit 1; }
	work=$$(mktemp -d) && trap 'rm -rf -- "$$work"' EXIT && \
	tar -C $(WEB_DIR) --exclude=./node_modules --exclude=./.og --exclude=./dist \
	    --exclude=./test-results* --exclude=./playwright-report -cf - . | tar -C "$$work" -xf - && \
	'$(OG)' install "$$work" && '$(OG)' check "$$work" && '$(OG)' build "$$work" && \
	test -f "$$work/.og/client/index.html" && \
	rm -rf -- $(UI_DIST).tmp && mkdir -p $(UI_DIST).tmp && \
	cp -R "$$work/.og/client/." $(UI_DIST).tmp/ && \
	cp "$$work/.og/THIRD_PARTY_NOTICES.txt" $(UI_DIST).tmp/THIRD_PARTY_NOTICES.txt && \
	rm -rf -- $(UI_DIST) && mv $(UI_DIST).tmp $(UI_DIST) && touch $(UI_DIST)/.gitkeep

# A release must never ship without the agent, the UI or the command line: an
# absent agent makes every `up` fail, an absent UI serves a 503, and a package
# without wei has no Vagrant-compatible command. It builds nothing
# but the daemon, so run `make agent screen ui cli` first (CI does the same).
release:
	@test -s $(AGENT_EMBED) || { echo "release: the guest agent is missing; run make agent"; exit 1; }
	@test -s $(AGENT_EMBED_WIN) || { echo "release: the Windows guest agent ($(AGENT_EMBED_WIN)) is missing; run make agent"; exit 1; }
	@test -f $(UI_DIST)/index.html || { echo "release: the web UI is missing; run make ui"; exit 1; }
	@test -s $(BIN_DIR)/$(PRODUCT) || { echo "release: the command line is missing; run make cli"; exit 1; }
	@find $(UI_DIST) -name '*.wasm' -size +0 | grep -q . || { echo "release: the web UI has no screen client; run make screen ui"; exit 1; }
	mkdir -p $(BIN_DIR)
	CGO_ENABLED=0 $(GO) build -trimpath -ldflags '$(LDFLAGS)' -o $(BIN_DIR)/$(DAEMON) ./cmd/$(DAEMON)
	GO='$(GO)' scripts/check-release.sh $(BIN_DIR)/$(DAEMON)

# The shipped daemon has neither the fake engine nor the headless screen.
release-check:
	GO='$(GO)' scripts/check-release.sh $(BIN_DIR)/$(DAEMON)

# Only generated output; never sources, web/node_modules or tool downloads.
clean:
	rm -f $(AGENT_EMBED) $(AGENT_EMBED_WIN) $(SCREEN_WASM) $(SCREEN_EXEC)
	rm -rf -- $(BIN_DIR) $(UI_DIST).tmp
	find $(UI_DIST) -mindepth 1 ! -name .gitkeep -delete 2>/dev/null || true

# --- The Tailscale host program ------------------------------------------------------
# The program that makes machines members of a Tailscale network: a static program of about 25 MB (7 MB packed), in the one
# package, off until a person turns the feature on. It is built without Tailscale's web client (ts_omit_webclient), which it
# never serves, so that the client's JavaScript and font are not in it.
TAILSCALE_TAGS := ts_omit_webclient
.PHONY: tailscale
tailscale:
	mkdir -p $(BIN_DIR)
	CGO_ENABLED=0 $(GO) build -trimpath -tags '$(TAILSCALE_TAGS)' -ldflags '$(LDFLAGS)' -o $(BIN_DIR)/wei-tailscale ./cmd/wei-tailscale

# --- Packages ----------------------------------------------------------------
# One command makes and checks everything, from a tree where `make tools` has run:
#   make packages                  build/wei_VERSION_amd64.deb (with the Tailscale host program),
#                                  build/wei-logs_VERSION_amd64.deb and build/wei.wsl (which holds both)
#   make packages OUT_DIR=build/next IMAGE_TAG=localhost/wei-next:build
# `deb` builds the screen viewer (WebAssembly), the web UI that bundles it, the agent, the
# daemon and the command line, refuses a daemon that links a fake (release-check) and a licence
# inventory that was not reviewed, packs, and then looks into the finished package and runs its
# programs (packaging/deb/verify.sh). `wsl` makes the image from that .deb and checks the archive.
# The Go part needs the module cache (or the network, once); the web UI needs og's packages
# (make ui). Nothing writes to OUT_DIR but the packages.
VERSION_DEB := $(patsubst v%,%,$(VERSION))
OUT_DIR     ?= build

.PHONY: deb wsl wsl-verify packages notices-check
deb: screen ui build tailscale release
	mkdir -p $(OUT_DIR)
	OUT_DIR=$(abspath $(OUT_DIR)) VERSION=$(VERSION_DEB) packaging/deb/build.sh
	packaging/deb/verify.sh "$$(ls -t $(OUT_DIR)/wei_*_amd64.deb | head -n 1)"

wsl: deb logs-deb
	OUT_DIR=$(abspath $(OUT_DIR)) DEB="$$(ls -t $(abspath $(OUT_DIR))/wei_*_amd64.deb | head -n 1)" \
	  LOGS_DEB="$$(ls -t $(abspath $(OUT_DIR))/wei-logs_*_amd64.deb | head -n 1)" packaging/wsl/build.sh
	packaging/wsl/verify.sh $(OUT_DIR)/wei.wsl

wsl-verify:
	packaging/wsl/verify.sh $(OUT_DIR)/wei.wsl

.PHONY: msix-launcher
msix-launcher:
	mkdir -p "$(OUT_DIR)"
	GOOS=windows GOARCH=amd64 CGO_ENABLED=0 $(GO) build -trimpath -ldflags="-H=windowsgui" -o "$(OUT_DIR)/launcher.exe" ./packaging/wsl/msix/launcher
	@{ for mod in github.com/ebitengine/purego golang.org/x/sys; do \
		dir=$$($(GO) list -m -f '{{.Dir}}' "$$mod") || exit 1; \
		echo "$$mod"; cat "$$dir/LICENSE" || exit 1; echo; \
	done; } > "$(OUT_DIR)/launcher-notices.txt"

# Windows interop from WSL. Use a verified image from make wsl in OUT_DIR.
.PHONY: msix msix-verify msix-test-signing
MSIX_PS = powershell.exe -NoProfile -NonInteractive -ExecutionPolicy Bypass -File
MSIX_INPUTS = -Launcher "$$(wslpath -w "$(abspath $(OUT_DIR))/launcher.exe")" -Image "$$(wslpath -w "$(abspath $(OUT_DIR))/wei.wsl")"
MSIX_FILE = "$$(wslpath -w "$(abspath $(OUT_DIR))/wei.msix")"

# Local WinUI preview. Keep Reactor out of the default package and daemon.
.PHONY: msix-desktop msix-desktop-verify
MSIX_DESKTOP = -Desktop "$$(wslpath -w "$(abspath $(BIN_DIR))/desktop/amd64/wei-desktop.exe")"
MSIX_DESKTOP_FILE = "$$(wslpath -w "$(abspath $(OUT_DIR))/wei-desktop.msix")"

msix-desktop: wsl-verify msix-launcher desktop-windows-amd64
	$(MSIX_PS) "$$(wslpath -w "$(CURDIR)/packaging/wsl/msix/build.ps1")" $(MSIX_INPUTS) $(MSIX_DESKTOP) -Version 0.3.0.0 -Output $(MSIX_DESKTOP_FILE)

msix-desktop-verify:
	$(MSIX_PS) "$$(wslpath -w "$(CURDIR)/packaging/wsl/msix/verify.ps1")" $(MSIX_INPUTS) $(MSIX_DESKTOP) -Package $(MSIX_DESKTOP_FILE)

msix: wsl-verify msix-launcher
	$(MSIX_PS) "$$(wslpath -w "$(CURDIR)/packaging/wsl/msix/build.ps1")" $(MSIX_INPUTS) -Output $(MSIX_FILE)

msix-test-signing:
	packaging/wsl/msix/test-signing.sh "$(OUT_DIR)/wei.msix"

msix-verify:
	$(MSIX_PS) "$$(wslpath -w "$(CURDIR)/packaging/wsl/msix/verify.ps1")" $(MSIX_INPUTS) -Package $(MSIX_FILE)

packages: wsl

# --- The log store package (wei-logs) ------------------------------------------
# A package of its own: the store program contains IMBH (a Rust database) and needs the system's glibc, while the
# daemon's package stays one static program. The Rust part is not built here: `make native` takes the
# checked tarball that packaging/imbh/build-native.sh makes (its sha256 is in packaging/imbh/native.sha256), from
# a file or a URL you name; nothing is published, so for now it is a local file:
#   make native NATIVE_URL=/path/to/imbh-native.tar.xz
#   make logs-deb                  build/wei-logs_VERSION_amd64.deb, checked (packaging/logd/verify.sh)
# make wsl and make packages build it too: the WSL image holds both packages of the same version, and stops with
# the message of `make native` when the native files are not there.
NATIVE_URL ?=
.PHONY: native logd logs-deb logs-test
native:
	packaging/imbh/fetch-native.sh '$(NATIVE_URL)'

logd: native
	mkdir -p $(BIN_DIR)/logd-build
	GO='$(GO)' ARCHS=amd64 VERSION='$(VERSION_DEB)' packaging/imbh/build-logd.sh $(abspath $(BIN_DIR))/logd-build
	cp -f $(BIN_DIR)/logd-build/wei-logd-amd64.stripped $(BIN_DIR)/wei-logd

logs-deb: logd
	mkdir -p $(OUT_DIR)
	GO='$(GO)' OUT_DIR=$(abspath $(OUT_DIR)) VERSION=$(VERSION_DEB) packaging/logd/build.sh
	packaging/logd/verify.sh "$$(ls -t $(OUT_DIR)/wei-logs_*_amd64.deb | head -n 1)"

# The tests of the Go side of the store (the program, the store on IMBH and the socket protocol). A Unix socket path
# holds 108 bytes and the suite's test names are long: a deep TMPDIR makes those tests skip.
logs-test: native
	cd logd && GOFLAGS=-mod=mod CGO_ENABLED=0 $(GO) test -tags "netgo osusergo" -count=1 ./...

# Is the reviewed list of dependencies and licences up to date, and does each have a text?
# (the web UI must have been built: make ui). `make notices-check STRICT=--strict` also fails
# on a licence that is not permissive and still undecided.
# oxlint and oxfmt (.oxlintrc.json, .oxfmtrc.json) over our JavaScript and TypeScript: the web UI, the docs site's
# config and theme, the browser driver and the scripts. Pinned in scripts/oxc (its own lock: og installs web/'s as WASM,
# and neither tool has a WASM build). fmt-js writes, fmt-js-check only checks.
OXC_BIN   := $(CURDIR)/scripts/oxc/node_modules/.bin
JS_PATHS  := web docs/.vitepress scripts test/browser internal/agent/host/testdata
JS_GLOBS  := 'web/**/*.{ts,tsx,mjs,js}' 'docs/.vitepress/**/*.{ts,mts}' 'scripts/**/*.mjs' 'test/browser/**/*.{js,mjs}' 'internal/agent/host/testdata/**/*.ts'
.PHONY: oxc-tools lint-js fmt-js fmt-js-check
$(OXC_BIN)/oxlint $(OXC_BIN)/oxfmt: scripts/oxc/package-lock.json
	cd scripts/oxc && npm ci --ignore-scripts --no-audit --no-fund
	touch $(OXC_BIN)/oxlint $(OXC_BIN)/oxfmt
oxc-tools: $(OXC_BIN)/oxlint $(OXC_BIN)/oxfmt
lint-js: oxc-tools
	$(OXC_BIN)/oxlint -c .oxlintrc.json --deny-warnings $(JS_PATHS)
fmt-js: oxc-tools
	$(OXC_BIN)/oxfmt --write $(JS_GLOBS)
fmt-js-check: oxc-tools
	$(OXC_BIN)/oxfmt --check $(JS_GLOBS)

# golangci-lint (.golangci.yml), the pinned version, built once into .tools/ with the pinned Go.
GOLANGCI_LINT := $(CURDIR)/.tools/golangci-lint-v$(GOLANGCI_LINT_VERSION)/golangci-lint
.PHONY: lint
$(GOLANGCI_LINT):
	GOBIN='$(dir $(GOLANGCI_LINT))' GOFLAGS=-mod=mod $(GO) install github.com/golangci/golangci-lint/v2/cmd/golangci-lint@v$(GOLANGCI_LINT_VERSION)
lint: $(GOLANGCI_LINT)
	$(GOLANGCI_LINT) run ./...

notices-check:
	GO='$(GO)' python3 -I packaging/notices/notices.py check $(STRICT)

# The documents: no dead relative link or anchor in docs/ and .agents/docs/, and no link from
# docs/ (which the package ships) to anything outside docs/. The second command shows that
# the check fails on a planted fault.
docs-check:
	python3 -I scripts/check-doc-links.py
	scripts/test-doc-links.sh

# The documentation site: VitePress reads the Markdown of docs/ in place (docs/.vitepress/config.mts).
# It fails on a dead link; the anchors are checked by docs-check, since the site uses the same
# heading rule. The site is not part of the package, which ships docs/*.md only.
docs-site:
	cd docs && npm ci --no-audit --no-fund && npx vitepress build

docs-dev:
	cd docs && npm install --no-audit --no-fund && npx vitepress dev

# The pictures in docs/images/web-ui: the web UI's mock daemon (web/mock, scenario "docs") driven by Playwright in its container,
# at a fixed window, time zone and theme (web/e2e-docs). They are shipped with the manuals. Run `npm run build:og` in web/ first
# when the sources changed. See .agents/docs/docs-site.md.
docs-screenshots:
	rm -rf $(WEB_DIR)/.docs-shots
	cd $(WEB_DIR) && sh scripts/screen-mock.sh
	cd $(WEB_DIR) && SHOTS_DIR=.docs-shots scripts/pw.sh -c playwright.docs.config.ts
	rm -f docs/images/web-ui/*.png
	$(GO) run ./scripts/pngshrink docs/images/web-ui $(WEB_DIR)/.docs-shots/*.png

# --- End-to-end scenarios (cmd/wei-e2e, e2e/scenarios/*.star) -----
# See .agents/docs/testing.md.
#   make e2e-check                      parse, resolve and validate every scenario
#   make e2e-fake                       run the scenarios meant for the fake engine (seconds)
#   make e2e-podman                     run the real-Incus scenarios in the podman environment
#   make e2e-podman E2E_ARGS='--keep'   leave the environment running afterwards
#   make e2e-one TARGET=fake SCENARIO=api_lifecycle     one scenario (TARGET: fake, podman or host)
#   make e2e-podman-shell | e2e-podman-down | e2e-podman-clean-cache
#   make e2e-docs                       regenerate the builtins reference in .agents/docs/testing.md
# E2E_ARGS is passed to the runner (--repeat 3, --scenario-timeout 20m, --require-no-skip, ...).
# Logs and reports go to build/e2e/<target>/.
E2E_DIR    := build/e2e
E2E_BIN    := $(E2E_DIR)/wei-e2e
E2E_RUNNER := $(E2E_DIR)/wei-e2e-linux
E2E_CLI    := $(E2E_DIR)/wei-linux
E2E_ARGS   ?=
TARGET     ?= fake
SCENARIO   ?=

.PHONY: e2e-pkg e2e-bin e2e-runner e2e-cli-linux e2e-check e2e-fake e2e-podman e2e-one e2e-docs e2e-podman-shell e2e-podman-down e2e-podman-clean-cache

e2e-bin:
	mkdir -p $(E2E_DIR)
	$(GO) build -o $(E2E_BIN) ./cmd/wei-e2e

# The copy that runs inside the podman environment: static, for the container's libc.
e2e-runner:
	mkdir -p $(E2E_DIR)
	CGO_ENABLED=0 GOOS=linux $(GO) build -o $(E2E_RUNNER) ./cmd/wei-e2e
	CGO_ENABLED=0 GOOS=linux $(GO) build -tags '$(TAILSCALE_TAGS)' -ldflags '-X $(MODULE)/internal/product.Version=$(VERSION)' -o $(dir $(E2E_RUNNER))wei-tailscale ./cmd/wei-tailscale

# The package the environment installs (the daemon with its embedded agent, and
# the command line).
e2e-pkg: agent daemon cli tailscale
	mkdir -p $(E2E_DIR)/pkg
	rm -f $(E2E_DIR)/pkg/wei_*_amd64.deb
	PACKAGE_WITHOUT_UI=1 OUT_DIR=$(CURDIR)/$(E2E_DIR)/pkg VERSION=$(VERSION_DEB) packaging/deb/build.sh

e2e-check: e2e-bin
	$(E2E_BIN) --check

# A skip on the fake target means a scenario that checks nothing there: refused.
e2e-fake: e2e-bin daemon-fake cli
	$(E2E_BIN) --target fake --daemon $(BIN_DIR)/$(DAEMON_FAKE) --cli $(BIN_DIR)/$(PRODUCT) --require-no-skip $(E2E_ARGS)

e2e-podman: e2e-bin e2e-runner e2e-cli-linux e2e-pkg
	$(E2E_BIN) --target podman --runner $(E2E_RUNNER) --cli-linux $(E2E_CLI) $(E2E_ARGS)

# The command line for the podman environment: static, for the container's libc.
e2e-cli-linux:
	mkdir -p $(E2E_DIR)
	CGO_ENABLED=0 GOOS=linux $(GO) build -o $(E2E_CLI) ./cmd/$(PRODUCT)

e2e-one: e2e-bin $(if $(filter podman,$(TARGET)),e2e-runner e2e-cli-linux e2e-pkg,$(if $(filter fake,$(TARGET)),daemon-fake cli))
	$(E2E_BIN) --target $(TARGET) $(if $(filter fake,$(TARGET)),--daemon $(BIN_DIR)/$(DAEMON_FAKE) --cli $(BIN_DIR)/$(PRODUCT)) $(if $(filter podman,$(TARGET)),--runner $(E2E_RUNNER) --cli-linux $(E2E_CLI)) $(E2E_ARGS) $(SCENARIO)

e2e-docs: e2e-bin
	$(E2E_BIN) --update-docs .agents/docs/testing.md

e2e-podman-shell: e2e-pkg
	test/incus/run.sh --shell
e2e-podman-down:
	test/incus/run.sh --down
e2e-podman-clean-cache:
	test/incus/run.sh --clean-cache

# Standalone Windows frontend, built only with the sibling Reactor checkout.
.PHONY: desktop-check desktop-windows-amd64 desktop-windows-arm64 desktop-fake
desktop-check:
	$(GO) test ./packaging/wsl/desktoplogin
	cd desktop && $(GO) vet ./... && $(GO) test -race ./...
	cd desktop && GOOS=windows GOARCH=amd64 CGO_ENABLED=0 $(GO) vet ./...

desktop-windows-amd64 desktop-windows-arm64: desktop-windows-%:
	mkdir -p $(BIN_DIR)/desktop/$*
	cd desktop && GOOS=windows GOARCH=$* CGO_ENABLED=0 $(GO) build -trimpath -ldflags="-H=windowsgui" -o ../$(BIN_DIR)/desktop/$*/$(PRODUCT)-desktop.exe ./cmd/$(PRODUCT)-desktop

desktop-fake: daemon-fake
	cd desktop && DESKTOP_FAKE_DAEMON="$(abspath $(BIN_DIR)/$(DAEMON_FAKE))" $(GO) test -race -count=1 -run TestDesktopFake ./internal/app
