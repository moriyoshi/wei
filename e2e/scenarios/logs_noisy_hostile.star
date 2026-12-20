describe("A machine that writes far more than the limit is held to it, and says so in counts and in a record, while a quiet machine beside it loses nothing and a terminal open on the noisy one stays usable; text with escape sequences, bidi overrides and NUL is kept as the facts (counted) and never reaches a terminal raw; the long and the many-fielded are cut and counted.")
targets("fake")

load("lib/spec.star", "machine", "shell")
load("lib/logs.star", "machine_ids", "entries", "logs_all", "logs_set", "logs_status", "messages", "wait_state")

NOISY = 6000  # lines in one provisioner run: more than the burst of 2000
env = env_put([
    machine("noisy", provisioners = [shell("flood", "\n".join(["noise %d" % i for i in range(NOISY)]), run = "always")]),
    machine("quiet", provisioners = [shell("hello", "quiet one\nquiet two", run = "always")]),
    machine("hostile", provisioners = [shell("bad", "\n".join([
        "plain line",
        "clear \x1b[2J\x1b]0;owned\x07 screen",
        "reversed \u202egnp.exe\u202c text",
        "zero\u200bwidth",
        "nul \x00 byte",
        "bell \x07 and backspace \x08\x08",
        "x" * 100000,
    ]), run = "always")]),
])
e = env["name"]
up(e, provision = "never")
for m in ["noisy", "quiet", "hostile"]:
    logs_set(e, m, True)
    wait_state(e, m, "following")

# A terminal on the noisy machine, open while it floods.
terminal(e, "noisy", [("send", "echo before\n"), ("expect", "before")])
provision(e, machines = ["noisy", "quiet"])
terminal(e, "noisy", [("send", "echo after\n"), ("expect", "after"), ("send", "exit\n"), ("eof",)])

# The noisy one: held to the limit, and told so.
st = logs_status(e, "noisy")
assert_true(st.get("dropped") != None and st["dropped"]["rate"] > 0, "a flood of %d lines was taken whole: %s" % (NOISY, st["dropped"]))
recs = logs_all(e, "noisy")
kept = len(entries(recs))
dropped = [r for r in recs if r["kind"] == "dropped"]
assert_true(len(dropped) >= 1, "no record says that lines were dropped")
assert_true(kept < NOISY and kept >= 1000, "kept %d of %d" % (kept, NOISY))
assert_eq(kept + st["dropped"]["rate"], NOISY, "kept and dropped do not add up to what was written")
counted = 0
for r in dropped:
    counted += r["dropped"]["rate"]
assert_eq(counted, st["dropped"]["rate"], "the records and the count disagree")
assert_eq(messages(recs)[0], "noise 0", "the first lines are kept, in order")

# The quiet one beside it lost nothing, and has no dropped record.
q = logs_all(e, "quiet")
assert_eq(messages(q), ["quiet one", "quiet two"])
assert_eq([r for r in q if r["kind"] == "dropped"], [])
assert_eq(logs_status(e, "quiet").get("dropped"), None)

# Hostile text.
provision(e, machines = ["hostile"])
h = logs_all(e, "hostile")
by = {}
for r in entries(h):
    by[r.get("message", "")[:6]] = r
assert_true("plain " in by, "the plain line is missing")
assert_eq(by["plain "].get("control", 0), 0)
clear = [r for r in entries(h) if r.get("message", "").startswith("clear")][0]
assert_contains(clear.get("message", ""), "\x1b[2J")
assert_true(clear.get("control", 0) >= 3, "control characters of an escape sequence: %s" % clear.get("control"))
rev = [r for r in entries(h) if r.get("message", "").startswith("reversed")][0]
assert_true(rev.get("control", 0) >= 2, "bidi overrides are counted: %s" % rev.get("control"))
nul = [r for r in entries(h) if r.get("message", "").startswith("nul")][0]
assert_true(nul.get("control", 0) >= 1)
big = [r for r in entries(h) if r.get("message", "").startswith("xxxx")][0]
assert_true(big.get("truncated"), "a line of 100000 characters was kept whole")
assert_true(len(big["message"]) <= 65536, "the message is %d bytes" % len(big["message"]))
assert_true(logs_status(e, "hostile")["dropped"]["control"] >= 4, "the status does not count the control characters: %s" % logs_status(e, "hostile"))

# The CLI shows them as marks, never raw.
ids = machine_ids(env)
nowhere = temp_dir("nowhere")
out = cli("observe", "logs", "-n", "all", ids["hostile"], cwd = nowhere)["output"]
for raw in ["\x1b", "\x07", "\x00", "\u202e", "\u200b", "\x08"]:
    assert_true(raw not in out, "the terminal output has the raw character %s" % repr(raw))
assert_contains(out, "plain line")
js = cli("observe", "logs", "-n", "all", "--json", ids["hostile"], cwd = nowhere)["output"]
for raw in ["\x1b", "\x07", "\x00", "\u202e", "\u200b"]:
    assert_true(raw not in js, "the JSON has the raw character %s" % repr(raw))
assert_contains(js, "\\u202e")
