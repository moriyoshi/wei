describe("An AI client runs Ruby scripts against a real shell through terminal_script: commands and their output, a program that asks a question, Ctrl-C, the shell ending, an error that names its line, and that the script's process is confined (the hostile scripts and the limits are in mcp_terminal_script_limits).")
targets("podman", "host")
requires("incus")

load("lib/spec.star", "machine")
load("lib/mcp.star", "field", "guest_text", "open_terminal", "ready", "run", "script", "tool")

env = env_put([machine("m")])
e = env["name"]
up(e)

m = mcp_connect()
assert_true("terminal_script" in m["tools"], "the server offers terminal_script")
h = open_terminal(m, e, "m", cols = 120, rows = 30)
ready(m, h)

# --- A command and what it printed ----------------------------------------------
out = script(m, h, """
term.wait(/[$#] \\z/)
n = term.run("echo $((20+22))").strip
puts "computed " + n
result n
""")
assert_eq(field(out, "script"), "finished", out)
assert_true("computed 42" in out, out)
assert_true("[script value begins" in out and "\n42\n" in out, "the value is returned in its fence: " + out)

# --- A program that asks a question ------------------------------------------------
out = script(m, h, """
term.send "read -rp 'Name: ' n; echo hello-$n\\n"
term.wait("Name: ", timeout: 20)
term.send "bob\\n"
m = term.wait(/hello-(\\w+)/, timeout: 20)
result m[1]
""")
assert_eq(field(out, "script"), "finished", out)
assert_true("\nbob\n" in out, out)

# --- Ctrl-C, and the exit status of what was interrupted ---------------------------------
out = script(m, h, """
term.wait(/[$#] \\z/)
term.send "sleep 300\\n"
term.wait_silence(0.7)
term.keys "ctrl-c"
term.wait(/[$#] \\z/, timeout: 20)
term.send "echo RC-$?\\n"
result term.wait(/RC-(\\d+)/)[1]
""")
assert_eq(field(out, "script"), "finished", out)
assert_true("\n130\n" in out, "sleep was interrupted by SIGINT: " + out)

# --- An error names the line ---------------------------------------------------------
out = script(m, h, "a = 1\nb = 2\nterm.run('echo x')\nraise 'on line four'\n")
assert_eq(field(out, "script"), "failed", out)
assert_eq(field(out, "line"), "4", out)
assert_true("on line four" in out, out)

# A syntax error is an error too, not a crash.
out = script(m, h, "puts 'a'\nputs (1 + \n")
assert_eq(field(out, "script"), "failed", out)

# --- The shell ends -----------------------------------------------------------------------
out = script(m, h, """
term.send "exit 3\\n"
begin
  term.wait(/never/, timeout: 20)
rescue Term::Gone
  puts "the shell ended"
end
result term.exit_status
""")
assert_eq(field(out, "script"), "finished", out)
assert_true("the shell ended" in out and "\n3\n" in out, out)

# --- What the log says -----------------------------------------------------------------
dlog = daemon_log()
assert_true("script ended" in dlog, "scripts are logged")
assert_true("on line four" not in dlog, "the log has no script text")
assert_true("system call filter" in dlog, "the script's process was confined:\n" + dlog[-2000:])
log("how the script process was confined: " + [l for l in dlog.split("\n") if "script ended" in l][-1])

tool(m, "terminal_close", {"handle": h})
mcp_close(m)
