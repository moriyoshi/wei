# Notes for people who change the code

`docs/` is for users: whoever installs, runs or uses the product, or calls its API. It
ships in the package. What only a developer needs lives here.

| File | What it is |
|---|---|
| [testing.md](testing.md) | The test layers, the end-to-end harness and its generated builtins reference (`make e2e-docs`; do not edit that block). |
| [agent-updates.md](agent-updates.md) | How the guest agent is kept up to date: the state, "Update now", the rollback in the guest, what a feature needing a newer agent says (compatibility), and the update over the network with its signing and listener. |
| [packaging.md](packaging.md) | Building and checking the .deb, the log store package and the WSL image, licences, the documents in the package, how WSL starts the first-run script. |
| [cli-internals.md](cli-internals.md) | Design notes for the Vagrant-compatible command line and its built-in Ruby. |
| [mcp-internals.md](mcp-internals.md) | The script sandbox, scrollbar analysis and the tests behind the MCP page. |
| [screens-internals.md](screens-internals.md) | AltGr filter, layouts, input errors. |
| [windows-internals.md](windows-internals.md) | The long connection, the mount tag rule, what is tested with fakes. |
| [design-system.md](design-system.md) | The web UI's design system, deduced from the code: tokens (light and both dark blocks), type, icons, components and patterns, layout, the logo, writing, accessibility, tests, known inconsistencies. The skill `web-ui-design` follows it. |
| [web-ui-security.md](web-ui-security.md) | Which Host, Origin and credentials the web listener accepts, public URLs, what is bound to an origin, and the tests. |
| [docs-site.md](docs-site.md) | The documentation site: VitePress over `docs/`, how to build it, and why it reads the files in place. |
| [design/](design/) | Designs and their rounds: [e2e-browser](design/e2e-browser.md), [mcp](design/mcp.md), [observability](design/observability.md), [tailscale](design/tailscale.md) (the first trial), [tailscale-membership](design/tailscale-membership.md) (machines as full members: built), [windows-guests](design/windows-guests.md), [windows-boxes](design/windows-boxes.md), [vdagent](design/vdagent.md) (the SPICE agent in our guest agent), [tailnet-web-ui](design/tailnet-web-ui.md) (a plan). |

Rules: user documents never link here; links between documents are checked by
`make docs-check` (`scripts/check-doc-links.py`). `JOURNAL.md`, `TODO.md` and
`AGENTS.md` stay at the root.
