# Plan: whole-chain tests in Starlark

Status: approved on 2026-12-16; being built.

Goal: one scenario drives a real browser, the web UI, the daemon, Incus, the guest
desktop, the command line and an MCP client, and checks in the guest what happened.

## What exists

The harness already has builtins for the API, machines, guest commands, terminals, the
CLI, screens (a native SPICE viewer) and MCP. Only the browser is missing. The browser
tests in `web/` can't fill the gap: they have no Incus.

## How the browser fits in

    podman container: test environment          podman container: browser
      systemd, Incus, the .deb                    Chromium, driver (Node, Playwright)
      wei-e2e (Starlark)  <-- TCP on the shared loopback -->
      web UI on 127.0.0.1:8460        <-- HTTP, as a person's browser --

- The scenarios run inside the environment's container. The web UI listens on that
  container's loopback and checks `Host`, so the browser container joins its network
  (`--network container:…`). Tried on 2026-12-16 with a small page: the page, the
  clipboard, Japanese composition and finding buttons by name all work.
- The driver is a small program (about 300 lines) around Playwright. It takes one JSON
  command per line, after a random secret. Playwright rather than raw DevTools commands,
  because it waits until a button can be pressed, finds elements as a person does (role
  and name), and records what happened. The browser tests in `web/` use it too.
- The image is Playwright's pinned one plus the driver. The outer runner starts and
  removes it, only when a selected scenario needs it.
- New capability `browser`. `podman`: the container above. `fake` and `host`: the same image
  on the host's network, where podman exists; else the scenario is skipped, with the
  reason. So page tests can also run in seconds against the fake engine.

## Builtins

| Builtin | Does |
|---|---|
| `browser_open(login=True, locale=, size=)` | A new, separate browser session, logged in by a real login link. Returns a page |
| `page_goto`, `page_reload`, `page_resize`, `page_close` | |
| `page_click`, `page_fill`, `page_select`, `page_check`, `page_press` | On an element, by role and name |
| `page_expect(p, role, name, text=, state=, timeout=)` | Waits until it is true, or fails |
| `page_text`, `page_count` | Reads without waiting |
| `page_type(p, text)`, `page_compose(p, steps, commit)` | Keys, and text from an input method |
| `page_clipboard`, `page_clipboard_set` | The browser's clipboard |
| `page_screen(p)` | The viewer in the page: click and drag in the guest's pixels, wait for a change or a still picture, read pixels |
| `page_picture(p, name)` | Saves a screenshot with the results |

Names are the ones that a person reads, so a scenario also checks that they exist. There
is no way to run JavaScript from a scenario: what can't be said with these builtins gets
a builtin.

    p = browser_open(locale = "ja-JP")
    page_goto(p, "/environments/%s/machines/m" % e)
    page_click(p, role = "tab", name = "Screen")
    page_click(p, role = "button", name = "Open the desktop")
    scr = page_screen(p)
    screen_wait_still(scr)

    page_click(p, role = "button", name = "Apps")
    page_click(p, role = "button", name = "Foot")
    screen_wait_change(scr)
    page_type(p, "cat > /tmp/typed\n")
    page_compose(p, ["に", "にほん"], commit = "日本語")
    retry(lambda: assert_contains(guest_exec(e, "m", "cat /tmp/typed")["output"], "日本語"))

## What fails a scenario by itself

An uncaught script error, a blocked resource (Content Security Policy), or a failed
request, unless the scenario expects it by name. On any failure the report gets a screenshot, the
page's text as a screen reader sees it, the console, and Playwright's trace.

Traces hold tokens and tickets. On `podman` these die with the environment. On `host`,
traces are off and addresses are written without their query.

## Scenarios

| Scenario | Checks |
|---|---|
| `chain_desktop` | Log in, open the desktop, start an app, type; the command ran as the normal user |
| `chain_japanese` | Composition reaches the app, and the candidate position follows the cursor |
| `chain_clipboard` | Nothing passes before opting in; then both ways |
| `chain_terminal_gui` | A program typed in the web terminal, and over ssh, appears on the screen |
| `chain_dbus` | The notice, "Install D-Bus", and a program that needs it |
| `chain_session` | Resize, reload, a second browser takes over, the machine stops |
| `chain_mcp` | An MCP client works; a person watches, takes over, gives back, ends |
| `chain_box` | Launch from a box page, open its terminal, terminate |
| `vm_chain_console` | A VM's console in the browser, and taking it over (`host`, needs VMs) |

Pictures are checked by what they must contain, not against saved ones: fonts and
versions change. A small test program with known colours at known places gives exact checks.

The apps are installed once into a prepared image that is kept with the other cached
images, not in every scenario.

## Order of work

1. The driver, its image, the capability and the first builtins, with `chain_box` on
   the fake engine and on a real Incus.
2. `page_screen`, the test program, the prepared image, `chain_desktop` and
   `chain_session`.
3. The other scenarios (done: the checks of the old whole-chain script were moved here, and it was removed).
4. CI: the fake ones on every change, all of them with the podman run. Then decide
   whether `web/e2e-daemon` is still needed.

The harness's own tests cover the driver (a lost connection, a slow page, a browser that
crashes), and every wait has a limit.
