# MCP: notes for the code

What users need is in [docs/mcp.md](../../docs/mcp.md). This is what was taken out
of it because only someone who changes the code needs it.

## Script worker confinement, in full

The worker confines itself, in this order, before it reads the script, and does not
run if the first, third or last step fails:

1. it closes every inherited descriptor but the three standard ones and the pipe
   that tells it when the daemon is gone;
2. it drops all capabilities, may not gain privileges, and is not dumpable;
3. it asks Landlock, where the kernel has it, to allow no file access at all (best
   effort; the log says whether it was there);
4. it installs a system call **allow list** (seccomp, for all threads): only what a
   Go program needs to run and to read and write its two pipes. There is no `open`,
   `creat`, `unlink`, `rename`, `chmod`, no `socket`, no `execve`, no `ptrace`, no
   `kill`, `tkill` or `pidfd_*`, no `io_uring`, no `clone` that makes a process or a
   namespace (threads only; `clone3` answers "not implemented", so that a C library
   falls back to `clone`), `tgkill` only for the worker's own threads, `prlimit64`
   only for itself, and no call of the x32 table or of another architecture.
   Everything else answers `EPERM`.

The shipped unit gives the daemon no `CAP_SETUID`, forbids new namespaces and filters
`setuid`, so under it the worker runs as the daemon's own user (root), with no
capabilities.

## Tests of the sandbox and of the script surface

- A test lists every constant, class and method a script can reach and compares the
  list with `internal/mcpscript/worker/testdata/surface.txt`: adding something to
  Ruby's side shows up there and has to be decided on.
- The examples in the user page are run as tests (`go test ./internal/mcpscript`,
  without `-race`, which the engine does not support).
- `internal/mcpscript/worker` has a probe that tries opening host files, creating,
  removing and renaming files, `io_uring`, an x32 call, signals, `prlimit`, `ptrace`,
  a socket, `execve` and a fork, in the confined worker and in a control run without
  the filter; the scenario `mcp_script_confinement` runs it as root under a copy of
  the shipped unit's restrictions. An x32 call is answered with `EPERM` by the
  worker's own filter, but under the shipped unit it never gets that far:
  `SystemCallArchitectures=native` kills the process.
- A syntax error in a script is reported without a line number because the engine
  does not say where.

## Scrollbars

The analysis (`internal/scrollbars`) is a pure function of the picture. It is tested
on pictures taken from real programs (GTK 3 and GTK 4 demos, Qt 6 examples, Firefox,
Chromium, light and dark, an inner list pane, with and without the wheel turned) and on
things that look like scrollbars but are not (the GTK widget factory's sliders, level
and progress bars, a Qt slider and dial, tables, forms). Nothing reaches 0.6 in a
picture that has no scrollbar.

AT-SPI is not used: it gives exact rectangles, but only for programs started with
accessibility on; it needs the guest to run an accessibility bus and the agent to
speak D-Bus with it; and a Wayland compositor gives clients no screen coordinates, so
the rectangles would be relative to windows that the toolkit positions itself. The
picture works with every program and nothing in the machine has to change.

## The connection page

`web/tests/connect-docs.test.ts` reads `docs/mcp.md`: the commands and JSON files of
its "Connecting" section must appear there word for word, the date and the three
documentation links must stay, and some phrases must not come back. The `Host` rule
of the web address is tested in `internal/webui/mcp_test.go`. Claude Code was run
against fakes in `web/tests/claude.integration.test.ts` (skipped when there is no
`claude`).
