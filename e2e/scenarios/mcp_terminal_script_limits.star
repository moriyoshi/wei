describe("Scripts of terminal_script that are hostile or too big stop where the limits are and harm nothing: endless loops, recursion, memory, output, a time limit, a script that tries to read files or start programs or reach the environment. After each, the daemon is the same process and the next script runs.")
targets("fake", "podman", "host")
requires("daemon-control")

load("lib/spec.star", "machine")
load("lib/mcp.star", "field", "open_terminal", "script", "tool")

env = env_put([machine("m")])
e = env["name"]
up(e)

m = mcp_connect()
h = open_terminal(m, e, "m")
pid = daemon_pid()

# --- Limits ---
t0 = now()
out = script(m, h, "term.wait(/never printed/, timeout: 100)", timeout_s = 2)
assert_eq(field(out, "script"), "timed_out", out)
assert_true(now() - t0 < 15, "the time limit was kept")
out = script(m, h, "puts 1", timeout_s = 601, ok = False)
assert_true("timeout_s" in out, out)
out = script(m, h, "# " + "x" * 70000, ok = False)
assert_true("too large" in out, out)

# --- Hostile scripts: each one ends, the daemon is the same process, and the next one runs ---------
# A loop ends by whichever limit comes first: the step budget (a few seconds of
# computing) or the time limit. How fast steps run depends on how busy the
# computer is, so a loop that used the time up first is as right as one that
# used the steps up first; that the step budget itself ends loops, however
# they are written, is proved without a clock in the mcpscript tests
# (TestEndlessLoopsEndOnTheStepBudget). What this checks is that either limit
# ends the loop in the time given, and that nothing is left behind.
LOOP = ["out_of_steps", "timed_out"]
LOOP_TIMEOUT = 60
hostile = {
    "endless loop": ("loop { }", LOOP),
    "endless loop in ensure": ("begin; raise 'x'; ensure; loop { }; end", LOOP),
    "deep recursion": ("def f(n); f(n + 1); end; f(0)", "failed"),
    "a huge string": ("s = 'x' * 4_000_000_000", "failed"),
    "memory": ("a = []; loop { a << 'x' * 100_000 }", "failed"),
    "regex blow-up": ("puts(('a' * 40 + 'b') =~ /(a+)+$/)", None),
    "sort with a callback that loops": ("(1..100).to_a.sort { |a, b| loop { } }", LOOP),
    "too much output": ("loop { puts 'x' * 1000 }", "too_much_output"),
    "read a file": ("puts File.read('/etc/passwd')", "failed"),
    "read a file by open": ("puts open('/etc/passwd').read", "failed"),
    "start a program": ("puts `id`", "failed"),
    "start a program, system": ("system('id')", "failed"),
    "the environment": ("puts ENV['PATH'].to_s", "failed"),
    "a second terminal": ("IO.popen('id')", "failed"),
    "the stdout class": ("$stdout.class.popen('id')", "failed"),
    "eval": ("eval('1 + 1')", "failed"),
    "ObjectSpace": ("ObjectSpace.each_object { }", "failed"),
}
for name, (src, want) in hostile.items():
    limit = LOOP_TIMEOUT if want == LOOP else 20
    t0 = now()
    out = script(m, h, src, timeout_s = limit)
    status = field(out, "script")
    if want == LOOP:
        assert_true(status in LOOP, name + ": " + out)
        assert_true(now() - t0 < limit + 15, name + ": the limit was kept: " + out)
    elif want:
        assert_eq(status, want, name + ": " + out)
    else:
        assert_true(status in ["finished", "failed", "out_of_steps", "timed_out", "crashed"], name + ": " + out)
    assert_true("root:" not in out and "uid=" not in out, name + ": a file or a program was reached:\n" + out)
    # The terminal and the daemon still work.
    after = script(m, h, "result term.alive?")
    assert_eq(field(after, "script"), "finished", name + " (the next script): " + after)
assert_eq(daemon_pid(), pid, "the daemon is the same process")
listing = tool(m, "machines_list")
assert_true("m: running" in listing, listing)

dlog = daemon_log()
assert_true("script ended" in dlog, "scripts are logged")
assert_true("sandbox=" in dlog, "the log says how the process was confined")
tool(m, "terminal_close", {"handle": h})
mcp_close(m)
