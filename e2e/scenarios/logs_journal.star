describe("Against a real machine: logs are off until turned on; on, what the machine logs is kept with its unit, severity and process; killing the agent in the middle of writing neither loses a line nor repeats one; a stop and start gives a new boot id without a gap or a double; a flood is held to the limit while a quiet machine and a terminal beside it are not held up; escape sequences and a huge entry are kept as the facts and counted; destroy deletes the records.")
targets("podman", "host")
requires("incus", "daemon-config")

load("lib/spec.star", "machine")
load("lib/logs_store.star", "logs_store_on")
load("lib/logs.star", "KILL_AGENT", "entries", "logs_all", "logs_set", "logs_status", "messages", "numbered", "wait_records", "wait_state")

logs_store_on()
env = env_put([machine("web"), machine("noisy"), machine("quiet")])
e = env["name"]
up(e)

def say(m, text, tag = "e2e", prio = "info"):
    guest_exec(e, m, "logger -t %s -p user.%s -- %s" % (tag, prio, text))

# Off by default; what was written while off is not kept.
assert_eq(logs_status(e, "web")["state"], "off")
say("web", "written while off")
sleep(2)
assert_eq(logs_all(e, "web"), [])

# On.
logs_set(e, "web", True)
wait_state(e, "web", "following")
st = logs_status(e, "web")
assert_eq(st["reader"], "systemd journal")
say("web", "hello from logger", prio = "warning")
recs = wait_records(e, "web", "hello from logger")
assert_true("written while off" not in "\n".join(messages(recs)), "a line written while off was kept")
hello = [r for r in entries(recs) if r.get("message", "") == "hello from logger"][0]
assert_eq(hello["severity"], "warning")
assert_eq(hello["identifier"], "e2e")
assert_true(hello.get("pid", 0) > 0 and hello.get("boot", "") != "", "pid and boot: %s" % hello)

# The agent is killed while lines are being written: all of them arrive, each once.
for i in range(30):
    say("web", "a %d" % i)
guest_exec(e, "web", KILL_AGENT)
for i in range(30, 60):
    say("web", "a %d" % i)
recs = wait_records(e, "web", "a 59")
got = numbered(recs, "a")
assert_eq(got, list(range(60)), "lines lost or repeated across the death of the agent: %s" % got)
assert_eq([r for r in recs if r["kind"] == "gap"], [])

# Stop and start again: a new boot.
first_boot = hello["boot"]
halt(e, machines = ["web"])
up(e, machines = ["web"])
wait_state(e, "web", "following")
say("web", "b 0")
recs = wait_records(e, "web", "b 0")
assert_eq(numbered(recs, "a"), list(range(60)), "the first start's lines changed or doubled")
b = [r for r in entries(recs) if r.get("message", "") == "b 0"][0]
assert_ne(b["boot"], first_boot, "the second start has the first start's boot id")
assert_eq(len([r for r in recs if r.get("message", "") == "b 0"]), 1)

# A flood on one machine: held to the limit and said so; the quiet one and a terminal are not held up.
for m in ["noisy", "quiet"]:
    logs_set(e, m, True)
    wait_state(e, m, "following")
guest_exec(e, "noisy", "for i in $(seq 1 8000); do echo \"n $i\"; done | systemd-cat -t flood", timeout = 120)
terminal(e, "noisy", [("send", "echo still-here\n"), ("expect", "still-here")])
say("quiet", "q 1")
say("quiet", "q 2")
recs = wait_records(e, "quiet", "q 2")
assert_eq(numbered(recs, "q"), [1, 2])
def flooded():
    st = logs_status(e, "noisy")
    assert_true(st.get("dropped") != None and st["dropped"].get("rate", 0) > 0, "no drops counted: %s" % st)
retry(flooded, timeout = 60, every = 2)
nr = logs_all(e, "noisy")
kept = len([r for r in nr if r["kind"] == "entry" and r.get("message", "").startswith("n ")])
assert_true(kept >= 1500 and kept < 8000, "kept %d of 8000" % kept)
assert_true(len([r for r in nr if r["kind"] == "dropped"]) >= 1, "no dropped record")
assert_eq(logs_status(e, "quiet").get("dropped"), None)

# Hostile text and a huge entry.
guest_exec(e, "web", "printf 'esc \\033[2J\\033]0;owned\\007 end\\n' | systemd-cat -t evil")
# journald cuts what a program writes to a stream (systemd-cat) at LineMax (48 KiB), so a stream cannot make an entry
# over the agent's 64 KiB; the native protocol can (logger --journald, util-linux 2.37 and later).
native = guest_exec(e, "web", "{ printf 'MESSAGE='; head -c 300000 /dev/zero | tr '\\0' x; printf '\\nPRIORITY=6\\nSYSLOG_IDENTIFIER=bignative\\n'; } | logger --journald", check = False, timeout = 60)
guest_exec(e, "web", "head -c 300000 /dev/zero | tr '\\0' y | systemd-cat -t bigstream", timeout = 60)
recs = wait_records(e, "web", "esc ")
evil = [r for r in entries(recs) if r.get("message", "").startswith("esc ")][0]
assert_contains(evil["message"], "\x1b[2J")
assert_true(evil.get("control", 0) >= 3, "control characters counted: %s" % evil.get("control"))
recs = wait_records(e, "web", "yyyyyyyy")
for r in entries(recs):
    assert_true(len(r.get("message", "")) <= 65536, "a message of %d bytes was kept" % len(r.get("message", "")))
if native["code"] == 0:
    recs = wait_records(e, "web", "xxxxxxxx")
    big = [r for r in entries(recs) if r.get("message", "").startswith("xxxx")][0]
    assert_true(big.get("truncated"), "an entry of 300000 bytes was kept whole")
    assert_true(len(big["message"]) > 60000 and len(big["message"]) <= 65536, "the message was cut to %d bytes" % len(big["message"]))
    assert_true(logs_status(e, "web")["dropped"].get("truncated", 0) >= 1, "the cut is not counted")
else:
    log("no logger --journald here (%s): the cut of a long entry is not checked on this image" % native["output"].strip())

# Destroying a machine deletes its records.
assert_true(logs_status(e, "web")["records"] > 0)
destroy(e, machines = ["web"])
assert_eq(logs_all(e, "web"), [])
assert_eq(logs_status(e, "web")["records"], 0)
