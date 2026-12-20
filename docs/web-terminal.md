# The web terminal

The terminal tab of a machine opens a login shell in it. The daemon keeps that
shell, so it is not lost when the page goes away.

![The Terminal tab of the machine web: a connected login shell with a prompt, and a note under it that the shell is kept for 10 minutes after you leave the page.](images/web-ui/machine-terminal.png)

*The Terminal tab.*

## What survives

- A page reload, a visit to another page of the web UI, a closed laptop, a
  dropped connection: the shell goes on, and so does the program in it. When
  the page comes back it shows the screen as it is, with the colours, the
  cursor and the lines that had scrolled off (the last 2000, as far as they
  were not cleared).
- A shell is kept for **10 minutes after the last page that looked at it
  left**, then it ends ("nobody came back in 10 minutes"). While a page looks at
  it, it is kept for ever: a long build is not cut. The time is
  `ui.terminals.detach_minutes` in [the settings](configuration.md). The hint
  under the terminal says how long a shell is kept, using the daemon's own time.
- The machine stopping, being suspended or removed ends its shells at once
  ("the machine stopped"); so does stopping the daemon. Restarting the daemon
  does not bring a shell back: the page starts a new one and says so.
- A dropped connection is retried by itself a few times. The shell is kept
  meanwhile.

## Sessions and tabs

- Each browser tab remembers the session it was using for each machine, and
  reattaches to it after a reload or a visit to another page, without asking.
  If the shell exited while the page was away, the page shows its last screen
  and says so. If it was ended (the machine stopped, nobody came back in time),
  the page says why and has one button, **New session**.
- A new tab does not take over another tab's shell: it starts a new one. The
  **Sessions on this machine** list, which shows only when another running
  shell of the machine is there to pick up, lets it attach to one of them. The
  list says when each was started and used and, if nobody looks at it, when it
  ends.
- A duplicated tab is a second viewer of the same shell. Both see it and both
  may type. The shell has one size: that of the viewer that attached, resized
  or typed last; the other viewer is told.
- **End session** ends the shell and removes it from the list. It asks first
  only while a full-screen program (an editor, a pager, `top`) shows, because
  ending it loses what is in it. A program in the foreground that is not
  full-screen is not noticed, so it is ended without asking. A shell that
  exited by itself stays in the list for 5 minutes with its exit status, and
  can be removed.
- At most 8 shells run in all and 4 on one machine (`ui.terminals.max`,
  `ui.terminals.max_per_machine`); starting another says so.
- **More room.** The Terminal and Screen tabs use the whole width of the window (other pages keep a readable
  maximum width). On a wide window the sidebar can be hidden (the button in its
  head; a button at the top left of the page brings it back, and the choice is
  kept in this browser). The terminal is fitted to the room it then has, once,
  and the shell goes on. The terminal is not asked for a size while the window
  is not in sight.
- **The terminal fills the window.** The terminal takes the height that is left under the head, so that its last line
  is in view with the page at rest (at least 16 rem; in a smaller window the page scrolls). A line about the page's
  actions on the machine, and the links to the Screen tab, share the head's row.

## What it is not

- These shells are the person's. AI clients (see [mcp.md](mcp.md)) can neither
  list, read, type into nor end them, and the AI clients page does not count
  them. Revoking an MCP token never touches them.
- `wei ssh` does not use these shells: it ends with its connection.
- These shells have `SSH_AUTH_SOCK` only from the daemon's own agent: a web terminal has no command line to offer one. On a machine that
  forwards your SSH agent, when the daemon has none, the terminal shows a line that says so, with a link to the machine's SSH agent
  settings ([ssh-agent.md](ssh-agent.md#web-terminals-and-provisioners)).
- Anyone who is logged in to the web UI, or can use the daemon's Unix socket,
  can attach to every kept shell: there is one operator.
- A terminal program that asks the terminal a question (the cursor position,
  the device attributes) is answered by the page's terminal while a page looks,
  and by the daemon while nobody does, so that it does not wait for nobody.

The API is under `.../machines/{machine}/web-terminals`, described in
`api/openapi.yaml` (installed as `/usr/share/doc/wei/openapi.yaml`).
