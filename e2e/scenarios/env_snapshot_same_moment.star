describe("With pause, the snapshots of two machines show the same moment: both are frozen together while the snapshots are made, and run again afterwards.")
targets("podman", "host")
requires("incus")

load("lib/spec.star", "machine")
load("lib/envsnap.star", "writer", "blob", "instances", "last_tick")

# What is asserted, and why.
#
# Each machine runs a writer that appends "<time> <counter>" every 0.1 s, so the last line of a snapshot says
# when that machine's disk stopped changing. web holds 800 MB under /opt, db almost nothing, so that the save
# takes seconds (web's copy) while the machines are paused.
# With pause=true the daemon freezes both machines (two Incus calls started together, each a cgroup freeze
# that takes milliseconds) and only then copies. The last tick of each snapshot is then at most one tick
# (0.1 s) before its machine froze, and the two machines froze within the time between two calls issued
# together. The assertion is that the two last ticks are less than 0.5 s apart: the 0.1 s tick period plus
# 0.4 s for the two freezes to be issued and take effect, more than the product should need and far less than
# the seconds that the save takes. Both machines are also seen paused at the same moment while the
# snapshots are made, and running again afterwards.
#
# What this cannot show, because Incus hides it: on a directory pool Incus freezes a running container itself
# for the copy of its own snapshot, so the same save with pause=false also gives snapshots that are close in
# time (measured: under 100 ms). The pause is the daemon's guarantee that does not depend on how the
# pool makes a snapshot. What does show it is db: its own copy takes well under a second, so a freeze that
# is Incus's own would leave a gap of that length in db's ticks, whereas the daemon's pause keeps db frozen for
# as long as web is being copied. The scenario asserts that db's longest gap between two ticks is at least
# half of the save.

env = env_put([
    machine("web", provisioners = [writer(), blob(800, "/opt/e2e")]),
    machine("db", provisioners = [writer()]),
])
e = env["name"]
up(e)
inst = instances(e)

# The writers run: their counters advance.
retry(lambda: assert_true(int(guest_exec(e, "web", "tail -n1 /var/lib/e2e/ticks")["output"].split()[1]) > 20), timeout = 60)

t_before = float(sh("date +%s.%N")["output"].strip())
op = env_snapshot_save(e, "same", wait = False)

# Both machines are paused at the same time, while the snapshots are made (a paused machine shows as saved).
both = []
def watch():
    states = [status(e, m)["state"] for m in ["web", "db"]]
    both.append(states)
    assert_eq(states, ["saved", "saved"], "both machines paused at once")
retry(watch, timeout = 60, every = 0.05)
r = op_wait(op["id"])
t_after = float(sh("date +%s.%N")["output"].strip())
assert_true(r["ok"])
assert_contains("\n".join(r["steps"]), "Pausing 2 running machine(s)")

# Both run afterwards, and their writers go on.
for m in ["web", "db"]:
    assert_eq(status(e, m)["state"], "running", m + " runs again")
for m in ["web", "db"]:
    first = int(guest_exec(e, m, "tail -n1 /var/lib/e2e/ticks")["output"].split()[1])
    retry(lambda: assert_true(int(guest_exec(e, m, "tail -n1 /var/lib/e2e/ticks")["output"].split()[1]) > first + 5), timeout = 30)
assert_eq(leftovers(), [])

took_ms = int((t_after - t_before) * 1000)

def epoch(timestamp):
    return float(sh("date -d '%s' +%%s.%%N" % timestamp)["output"].strip())

# When Incus made each snapshot, and when each machine was frozen (its longest gap between ticks).
made = []
frozen = {}
for m in ["web", "db"]:
    made += [epoch(x["created_at"]) for x in incus_query("/1.0/instances/%s/snapshots?recursion=1" % inst[m])]
    g = guest_exec(e, m, "awk '{if (NR>1 && $1-p>mx) {mx=$1-p; s=p; f=$1} p=$1} END{print s, f}' /var/lib/e2e/ticks")["output"].split()
    frozen[m] = (float(g[0]), float(g[1]))
first, last = min(made), max(made)
def ts(x):
    ms = str(int((x - int(x)) * 1000))
    return "%d.%s" % (int(x), ("00" + ms)[-3:])

log("snapshots made between %s and %s; frozen: web %s-%s, db %s-%s" % (ts(first), ts(last), ts(frozen["web"][0]), ts(frozen["web"][1]), ts(frozen["db"][0]), ts(frozen["db"][1])))
for m in ["web", "db"]:
    # A tick is 0.1 s, so the freeze is known to within that; allow a little more for the clocks.
    assert_true(frozen[m][0] < first + 0.15, m + " was still running when the first snapshot was taken (last tick before the freeze %s, snapshot %s)" % (ts(frozen[m][0]), ts(first)))
    assert_true(frozen[m][1] > last - 0.15, m + " was running again before the last snapshot was taken (first tick after the freeze %s, snapshot %s)" % (ts(frozen[m][1]), ts(last)))

pool = incus_query("/1.0/instances/%s?recursion=1" % inst["web"])["expanded_devices"]["root"]["pool"]
slow_pool = incus_query("/1.0/storage-pools/" + pool)["driver"] == "dir"
log("the pool is %s: %s" % (pool, "snapshots are copies, so the length of the save is checked" if slow_pool else "snapshots are instant, so the length of the save is not checked"))

gap = float(guest_exec(e, "db", "awk '{if (NR>1 && $1-p>m) m=$1-p; p=$1} END{print m}' /var/lib/e2e/ticks")["output"].strip())
gap_ms = int(gap * 1000)
log("db's longest gap between two ticks: %d ms, in a save of %d ms" % (gap_ms, took_ms))
assert_true(not slow_pool or (gap_ms > 1000 and gap_ms * 2 > took_ms), "db was frozen for %d ms of a %d ms save: the pause did not cover the copy of the other machine" % (gap_ms, took_ms))

# Read the snapshots: restore them without starting, and read the last tick of each stopped machine.
env_snapshot_restore(e, "same", start = False)
web = last_tick(inst["web"])
db = last_tick(inst["db"])
delta = web[0] - db[0]
apart_ms = int((delta if delta > 0 else -delta) * 1000)
log("last ticks: web %s db %s, apart by %d ms; the operation took %d ms" % (web, db, apart_ms, took_ms))
assert_true(not slow_pool or took_ms > 1000, "the save took only %d ms: not enough data to make the copy slower than a freeze" % took_ms)
assert_true(apart_ms < 500, "the snapshots are %d ms apart; they should show one moment (bound 500 ms)" % apart_ms)
for t in [web, db]:
    assert_true(t[0] > t_before - 0.2 and t[0] < t_after, "a snapshot shows a time outside the operation")

