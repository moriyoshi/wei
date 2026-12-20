describe("An AI client drives real programs in a machine through MCP terminals: a full-screen program (top) that is read from the screen and left again, a program that waits for a password that is not echoed (sudo), Ctrl-C that stops a running command, and Japanese output that is two cells wide.")
targets("podman", "host")
requires("incus")

load("lib/spec.star", "machine")
load("lib/mcp.star", "PROMPT", "field", "open_terminal", "ready", "run", "screen", "tool", "wait")

env = env_put([machine("m")])
e = env["name"]
up(e)

m = mcp_connect()
h = open_terminal(m, e, "m", cols = 120, rows = 30)
ready(m, h)

# A command, and what it prints (not only the echo of what was typed).
out = run(m, h, "echo READY-$((20+22))")
assert_true("READY-42" in out, out)

# The login shell has what a full-screen program needs.
term = run(m, h, "echo TERM-$TERM-END")
assert_true("TERM-xterm" in term, "TERM is set in the terminal: " + term)

# --- Japanese -------------------------------------------------------------
# Typed as octal escapes, so that the shell's own line editing (which depends
# on the machine's locale) is not what is being tested; what the program
# prints is UTF-8, which has to arrive intact and take two cells a character.
out = run(m, h, r"printf '\346\227\245\346\234\254\350\252\236|\n'")
assert_true("日本語|" in out, out)
scr = screen(m, h)
assert_true("日本語|" in scr, "Japanese text is on the screen with its width: " + scr)

# --- Ctrl-C ---------------------------------------------------------------
tool(m, "terminal_send", {"handle": h, "text": "sleep 300\n"})
quiet = tool(m, "terminal_read", {"handle": h, "silence_ms": 700, "timeout_s": 20})
assert_eq(field(quiet, "wait"), "silence")
assert_true("running" in field(quiet, "state"))
tool(m, "terminal_send", {"handle": h, "keys": ["ctrl-c"]})
wait(m, h, PROMPT, timeout_s = 20)
out = run(m, h, "echo RC-$?")
assert_true("RC-130" in out, "sleep was interrupted by SIGINT (130): " + out)

# --- A full-screen program --------------------------------------------------
has = run(m, h, "command -v top >/dev/null && printf 'HAS-%s\\n' TOP || printf 'NO-%s\\n' TOP")
if "HAS-TOP" not in has:
    log("top is not in this image; the full-screen part is left out")
else:
    tool(m, "terminal_send", {"handle": h, "text": "top\n"})
    # It repaints in place, so the pattern is matched against the screen.
    wait(m, h, "load average", pattern_on_screen = True, timeout_s = 30)
    top_screen = screen(m, h)
    assert_true("load average" in top_screen and "PID" in top_screen, "top is on the screen: " + top_screen)
    tool(m, "terminal_send", {"handle": h, "text": "q"})
    tool(m, "terminal_read", {"handle": h, "silence_ms": 1000, "timeout_s": 20})
    back = screen(m, h)
    last = [l for l in back.split("\n") if l.strip() and "|" in l][-1]
    assert_true("$" in last, "the shell's prompt is the last line after top leaves: " + back)

# --- The alternate screen ------------------------------------------------------------
# A program that switches to the alternate screen (a pager, an editor) draws
# there; leaving it brings the shell's own screen back, with what was on it
# before. No pager is in the image, so a few lines of shell do what one does.
run(m, h, r"printf '\346\227\245\346\234\254\350\252\236|\n'")
tool(m, "terminal_send", {"handle": h, "text": "printf '\\033[?1049h\\033[2J\\033[H'; printf 'ALT-%s' SCREEN; read -rn1 k; printf '\\033[?1049l'\n"})
wait(m, h, "ALT-SCREEN", pattern_on_screen = True, timeout_s = 20)
alt = screen(m, h)
assert_true("日本語|" not in alt, "the alternate screen replaces the shell's: " + alt)
tool(m, "terminal_send", {"handle": h, "text": "x"})
tool(m, "terminal_read", {"handle": h, "silence_ms": 1000, "timeout_s": 20})
back = screen(m, h)
assert_true("ALT-SCREEN" not in back and "日本語|" in back, "the shell's screen is back after leaving: " + back)

# --- A prompt for a password -------------------------------------------------
# With sudo where it works (a file system mounted nosuid, as in the old podman
# environment, can't run it) and else with the shell's own read, which is the
# same thing for the client: a program that waits, with no echo of the answer.
secret = "pw-" + "e2e-not-echoed"
nosuid = "nosuid" in sh("findmnt -T /var/lib/incus -n -o OPTIONS 2>/dev/null; true", check = False)["output"]
if nosuid:
    tool(m, "terminal_send", {"handle": h, "text": "read -rs -p 'Password: ' pw; echo; echo LEN-${#pw}\n"})
    wait(m, h, "Password: $", timeout_s = 20)
    tool(m, "terminal_send", {"handle": h, "text": secret + "\n"})
    got = wait(m, h, r"LEN-[0-9]+\r?\n[^\n]*[$#] *$")
    assert_true("LEN-%d" % len(secret) in got, got)
else:
    who = run(m, h, "echo WHO-$(id -un)-END")
    user = who[who.rfind("WHO-") + 4:who.rfind("-END")]
    guest_exec(e, "m", "echo '%s ALL=(ALL) ALL' > /etc/sudoers.d/zz-mcp-e2e && chmod 440 /etc/sudoers.d/zz-mcp-e2e && echo '%s:%s' | chpasswd" % (user, user, secret))
    tool(m, "terminal_send", {"handle": h, "text": "sudo -k; sudo id -u\n"})
    wait(m, h, "[Pp]assword[^\n]*: *$", timeout_s = 20)
    tool(m, "terminal_send", {"handle": h, "text": secret + "\n"})
    got = wait(m, h, r"\n0\r?\n[^\n]*[$#] *$", timeout_s = 20)
    assert_true(secret not in got, "the password was not echoed")
assert_true(secret not in screen(m, h), "the password is not on the screen")

# --- The end -------------------------------------------------------------
tool(m, "terminal_send", {"handle": h, "text": "exit 3\n"})
fin = tool(m, "terminal_read", {"handle": h, "timeout_s": 20})
assert_eq(field(fin, "wait"), "exit")
assert_true("code 3" in field(fin, "state"), fin)
listed = [s for s in terminal_sessions() if s["id"] == h]
assert_eq(listed[0]["exit_code"], 3)
tool(m, "terminal_close", {"handle": h})
mcp_close(m)
