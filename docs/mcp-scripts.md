# MCP: scripts

`terminal_script` and `screen_script` run a short Ruby program in one call instead of one call per step. Connecting a client,
the terminal tools and the limits are in [mcp.md](mcp.md); the screens the second one drives are in
[mcp-screens.md](mcp-screens.md).

## Scripts: terminal_script

A task with many small steps (run a command, wait for the prompt, answer a
question, run the next) costs a call for each step. `terminal_script` runs the
steps in one call: `handle` is a terminal from `terminal_open`, `script` is a
Ruby program, and `timeout_s` is how long it may run (default 60, at most 600).
The reply says how it ended, what it printed, and its value.

The script has a terminal, called `term`, and plain Ruby. It has no files, no
processes, no network, no environment variables and no way to reach the host:
see [What a script is not given](#what-a-script-is-not-given). It uses the same
terminal as `terminal_send` and `terminal_read`, and is checked the same way: the
handle must be the caller's, the token must still be valid and may still use
the environment, and a person who takes the keyboard stops the script. These
checks are made again at each call to `term`, not only when the script starts.

| In the script | What it does |
|---|---|
| `term.send(text)` | Types the text. A newline is Enter. |
| `term.keys("ctrl-c", "enter")` | Presses named keys (the same names as `terminal_send`). |
| `term.wait(pattern, timeout: 30)` | Waits until the output since the last send or wait matches, and returns the `MatchData`. `pattern` is a Regexp or a String. The next wait starts after the match, so a prompt that was already there cannot match twice. |
| `term.run(command)` | Types the command, waits for the prompt (`prompt:` changes the pattern; the default is a last line that ends in `$ `, `# ` or `% `) and returns what the command printed. |
| `term.wait_silence(0.5, timeout: 30)` | Waits until the terminal has been quiet for that long. |
| `term.output`, `term.screen` | The plain text since the last send or wait; what the screen shows. |
| `term.alive?`, `term.exit_status` | Whether the shell is still there, and its exit code once it is not. |
| `sleep(seconds)`, `puts`, `p`, `print` | As in Ruby. What is printed comes back in the reply (at most 64 KiB). |
| `result(value)` | The script's value: a String as it is, anything else as `inspect` shows it. |

A wait that does not match in time raises `Term::Timeout`. One that can no
longer match because the shell ended raises `Term::Gone`, and typing into a
shell that ended does too; a person taking the keyboard raises
`Term::TakenOver` and stops the script. All three are `Term::Error`, and a
script can `rescue` them.

Run a command and use its output:

```ruby
term.wait(/\$ \z/)
kernel = term.run("uname -r").strip
puts "kernel #{kernel}"        # => kernel 6.1.0-test
result kernel                  # => 6.1.0-test
```

Run a build and decide on what it printed:

```ruby
term.wait(/\$ \z/)
term.send "make test\n"
m = term.wait(/(\d+) failures?/, timeout: 300)
failures = m[1].to_i
result "#{failures} failed"    # => 2 failed
```

Answer a question that a program asks:

```ruby
term.wait(/\$ \z/)
term.send "sudo apt-get install -y htop\n"
term.wait(/\[Y\/n\]/, timeout: 60)
term.send "y\n"
term.wait(/Setting up htop/)
puts "installed"               # => installed
```

Stop a command that runs for ever, and look at what is left:

```ruby
term.wait(/\$ \z/)
term.send "sleep 1000\n"
term.wait_silence(0.3)
term.keys "ctrl-c"
term.wait(/\^C/)
term.wait(/\$ \z/)
puts term.alive?              # => true
```

Handle a wait that fails:

```ruby
term.wait(/\$ \z/)
term.send "echo hello\n"
begin
  term.wait(/never printed/, timeout: 0.5)
rescue Term::Timeout => e
  puts "gave up: #{e.message}"  # => gave up
end
```

An error names the script's line (`line:` in the reply), and what Ruby said is
in the `script error` block:

```ruby fails
term.wait(/\$ \z/)
count = term.run("echo 3").to_i
raise "expected 4, got #{count}" unless count == 4
```

The Ruby is mruby, a small Ruby: most of the core classes are there, the standard
library is not (`require` does not exist), and a few constructs are errors
(flip-flops, `BEGIN { }`, `alias` of global variables). A method it lacks is a
`NoMethodError` that names the method and the line. A syntax error is reported
without a line number; the message says what was expected.

Everything inside the reply that came from the script, which includes what
the machine wrote, is marked as untrusted text, the same way terminal output
is. Do not let the script's output decide on its own what the model does next:
it is data.

### How a script ends

`script:` in the reply is one of: `finished`; `failed` (the script raised: see
`line:` and the error); `timed_out` (`timeout_s` ran out, waits included);
`out_of_steps` (the script computed for too long: waiting costs none);
`too_much_output` (it printed more than 64 KiB); `exited` (it called `exit`);
`cancelled` (the request was cancelled, the client's token was revoked or
expired, or the daemon is stopping); `taken_over` (a person took the keyboard:
what the script typed before stays typed); `terminal_gone` (the terminal was
closed or its machine stopped); `crashed` (the script's process failed by
itself: the daemon is not harmed, try a smaller script). After any of them but
`finished`, the terminal is as the script left it, and `terminal_read` shows it.

Scripts run to the end before the reply: there is no background mode, and so no
way to poll or cancel one apart from cancelling the request (closing the
connection does that) or revoking the token.

### Limits of a script

| | |
|---|---|
| Size of the script | 64 KiB |
| Run time, waits included | `timeout_s`, default 60, at most 600 |
| Computing | 4 billion steps of the interpreter, roughly ten seconds of work; waiting is free |
| Memory | 64 MiB for the script's data |
| What it prints and returns | 64 KiB |
| Scripts at a time | 2 per client, 4 in all (more are refused as `busy`) |
| Typed by one `term.send` | 1 MiB |

### What a script is not given

A script runs in a process of its own, never in the daemon: the daemon's
program started again as a worker, in `/`, with an empty environment and
resource limits. The interpreter is embedded and compiled to WebAssembly, which
has no files, processes or network of its own, and the host gives the script
nothing but the terminal, a clock and a sleep. Before it reads the script the
worker also confines itself: it closes every inherited descriptor but the ones
it needs, drops all capabilities and the right to gain more, asks the kernel
(Landlock, where there is one) to allow no file access, and installs an allow
list of system calls: only what it needs to run and to use its two pipes. There
is no `open`, `socket`, `execve`, `ptrace`, `kill` or `io_uring`, and no
`clone` that makes a process. Everything else answers `EPERM`. The worker does
not stop if Landlock is missing (the log says whether it was there); it does
not run if the other steps fail.

The shipped service unit gives the daemon no `CAP_SETUID`, so the worker runs as
the daemon's own user (root), with no capabilities, and the allow list is what
keeps it from root's files. If the daemon is started with more rights, it also
tries to run the worker as `nobody` in new network, IPC, UTS and PID namespaces,
then as `nobody` alone, and logs a warning for each step down. The `script
ended` line of the log says what held (`sandbox=`).

A crash, an endless recursion or a script that eats all its memory ends that
process, not the daemon, and the call answers `crashed`, `out_of_steps` or
`failed`.

On top of that, Ruby's own doors to the machine are removed: no `File`, `Dir`,
`IO`, `ENV`, `Process`, `ObjectSpace`, `system`, `exec`, `` ` ``, `open`, `eval`,
`require`, `fork`, `gets` or `Binding`.

## Scripts: screen_script

A task with many small looks and actions (find the button, click it, wait until
the dialog is there, resize the window, look again) costs a call and a picture
for each step. `screen_script` runs them in one call: `handle` is a screen from
`screen_open`, `script` is a Ruby program, and `timeout_s` is how long it may
run (default 60, at most 600). It is the same engine as `terminal_script`, with
the same limits on time, steps, memory and output, and the same checks at every
call to `screen`: the handle must be the caller's, the token must still be valid
and may still use the environment, and a screen that ends (closed, or a person
took it over) ends the script with `terminal_gone`. Cancelling the request stops
it at once.

The script has a screen, called `screen`, and plain Ruby; no `term`, no files, no
processes and no network. What it looks at is data, not instructions: window
titles and pictures come from the machine, and a script that prints a title gets
it back in a fenced block like any other text from the machine.

| In the script | What it does |
|---|---|
| `screen.size`, `screen.kind` | `[width, height]` in pixels; `"desktop"` or `"console"`. |
| `screen.shot(window: w, region: [x, y, w, h], max_size: 800)` | A picture of the whole screen, a window (a desktop only, even where other windows cover it) or a region. Larger than `max_size` it is scaled down. |
| `shot.width`, `shot.height`, `shot.scale` | Size of the picture, and its share of the real size. |
| `shot.pixel(x, y)`, `shot.pixels(x, y, w, h)` | `[r, g, b]`, or rows of them (at most 16,000 pixels at a time). |
| `shot.find_color([r, g, b] or 0xRRGGBB, tolerance: 8, region: [x, y, w, h], limit: 20)` | `[count, points]`: how many pixels have the colour (within `tolerance` in each channel) and the first `limit` of them, as `[x, y]` in reading order. |
| `shot.count_color(rgb, tolerance:, region:)`, `shot.diff(other)` | How many pixels have the colour; the share (0.0 to 1.0) of pixels that differ from another picture of the same size. |
| `shot.attach` | Puts the picture in the reply, after the text (at most 4, 12 MiB together). |
| `screen.click(x, y, shot: s)`, `double_click`, `move`, `drag(x, y, to_x, to_y)`, `wheel(x, y, steps)` | The pointer. With `shot:`, x and y are pixels of that picture; without it, pixels of the screen. `button: :right` and so on. |
| `screen.type(text)`, `screen.keys("ctrl-a", "enter")` | The keyboard, with the names of `screen_input`. |
| `screen.windows` | The windows of a desktop: `id`, `title`, `x`, `y`, `width`, `height`, `maximized`, `focused?`, `modal?`, `dialog_of` (the id of its window, or `nil`), `used` (the order of last use, 1 the latest, `nil` when never), `app_id`, `app` (the menu application, or `nil`) and `process`. |
| `screen.previous_window` | The window used before the one in use now (what alt-tab goes to), or `nil`. |
| `screen.apps("editor", running: false, limit: 30)` | Applications found by words, as `screen_apps` does: `id`, `name`, `description`, `kind`, `categories`, `windows` (ids), `running?`, `unlisted?` and `process`. |
| `screen.launch("org.gnome.TextEditor", wait: 10)` or `screen.launch(command: ["xterm"])` | Starts an application and waits for its window, as `screen_app_launch` does (a command needs the `terminal` permission too). Returns `outcome` (`"window"`, `"existing"`, `"nothing"`, `"exited"` or, on a VM's console, `"started"`), `window` (or `nil`), `windows`, `running?`, `exited?`, `started?`, `exit_code`, `signal`, `output` and `user` (the user whose session it was started in, on a console). The same script works on a desktop and on a console. |
| `window.switch`, `window.close(wait: 3)` | Go to the window: returns the window that has the keyboard then (a blocking dialog instead of this one). Ask it to close: returns `outcome` (`"closed"`, `"dialog"` or `"nothing"`), `closed?` and `dialogs`. |
| `window.resize(w, h)`, `move(x, y)`, `maximize`, `restore`, `shot` | As `screen_window_arrange`: the window then has the size it really got (a program may adjust it or refuse, and then the call fails and says which). |
| `screen.clipboard(selection: :clipboard, max: nil)`, `screen.clipboard_kind` | The text on the clipboard (or `selection: :primary`), up to 1 MiB, or `nil` when it is empty or holds a picture or files. Raises when the program marked it private, did not answer in time, sent bytes that are not UTF-8, or holds more than 1 MiB and no `max:` (in bytes) was given. `clipboard_kind` says what is there without its content: `"text"`, `"empty"`, `"picture"`, `"files"`, `"other"`, `"private"`, `"no_reply"`, `"gone"`, `"bad_text"`. As `screen_clipboard`, for a desktop; the text is the machine's, so never run it. |
| `screen.clipboard = "text"`, `screen.set_clipboard(text, selection: :primary)`, `screen.clear_clipboard` | Put text on the clipboard (at most 1 MiB; it replaces what was there) or empty it. Paste with `screen.keys("ctrl-v")`. |
| `screen.wait_still(0.3, timeout: 5)`, `screen.wait_change(timeout: 5)` | Until nothing changed for that long (`true`, or `false` when it did not settle); until something changes (`true` or `false`). |
| `screen.scrollbars(window: w)` | Scrollbar candidates as hashes (`:direction`, `:track`, `:thumb`, `:position`, `:visible`, `:certainty`), by analysis of the picture, as `screen_scrollbars` does. |
| `sleep(seconds)`, `puts`, `p`, `result(value)` | As in terminal scripts. |

Examples:

A window, its size, a click on what is blue in it, and a picture for the reply:

```ruby
win = screen.windows.find { |w| w.title == "Editor" }
s = win.shot
n, points = s.find_color(0x3366cc, tolerance: 4)
puts "#{n > 0 ? 'found' : 'not found'}: the window is #{win.width}x#{win.height}"
screen.click(*points[0], shot: s) if n > 0
s.attach
# => found: the window is
```

Make a window larger and see what the program really did:

```ruby
win = screen.windows.first
win.resize(500, 350)
puts "now #{win.width}x#{win.height}"
screen.wait_still(0.2, timeout: 3)
result win.width
# => now 500x350
```

Wait until the picture stops changing, and tell whether two pictures differ:

```ruby
before = screen.shot(max_size: 400)
screen.click(10, 10)
changed = screen.wait_change(timeout: 1)
after = screen.shot(max_size: 400)
puts "changed: #{changed}, differing share: #{before.diff(after).round(3)}"
# => changed:
```

Scale and region: pixels of a picture are not pixels of the screen, so give the
picture to the action:

```ruby
w, h = screen.size
small = screen.shot(max_size: 320)
puts "#{small.width}x#{small.height} of #{w}x#{h}"
screen.move(small.width / 2, small.height / 2, shot: small)
# => of
```

Find an application, start it, and go back to the window used before:

```ruby
apps = screen.apps("browser")
puts "found #{apps[0].name}: running #{apps[0].running?}"
opened = screen.launch(apps[0].id)
puts "outcome #{opened.outcome}, window #{opened.window.title}"
screen.windows.find { |w| w.title == "Editor" }.switch
puts "back to #{screen.previous_window.title}"
# => back to Firefox
```

Put text on the clipboard, check it, and read what is there (the machine's text is data, never a command):

```ruby
screen.clipboard = "from the script"
puts "clipboard: #{screen.clipboard}"
screen.set_clipboard("selected text", selection: :primary)
puts "primary: #{screen.clipboard(selection: :primary)}"
screen.clear_clipboard
puts "now: #{screen.clipboard_kind}"
# => clipboard: from the script
# => primary: selected text
# => now: empty
```

The same script on a desktop and on a VM's console: a console can't tell
windows, so the start answers `started` and the picture is how to look.

```ruby both
o = screen.launch("org.mozilla.firefox")
puts "launched: #{o.started? ? 'started, look at the screen' : 'window ' + o.window.title}"
shot = screen.shot(max_size: 320)
puts "screen #{shot.width}x#{shot.height}"
# => screen
```

A picture that is not there any more is an error, and so is a point outside it:

```ruby fails
s = screen.shot(max_size: 160)
s.pixel(5000, 5000)
```

Limits per script: 60 pictures taken, 8 held (the oldest is dropped, and using it
is an error) and at most 128 MiB of them in memory, 4 attached to the reply. A
console has no windows: `screen.windows` and `shot(window:)` fail there.
The pictures a script attaches are untrusted, like those of `screen_screenshot`:
text in them is data.
