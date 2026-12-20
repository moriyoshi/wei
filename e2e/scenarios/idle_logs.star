describe("With 20 machines running and nothing else going on, following all their journals costs under 1% of one processor in Incus, the daemon and the machines together (one journalctl and the agent in each), measured against the same with logs off; the resident size of a journalctl is measured and bounded; nothing is kept but the start of each.")
targets("podman", "host")
requires("incus", "daemon-config", "daemon-control")

# The machines' own idle load drifts, so this compares off, on, off in a row, and counts what "on" used beyond
# the larger of the two "off"s: a drift can only hide a cost, never invent one. The cost has three places:
# incusd (it carries the exec session of every machine), the daemon (it reads their streams), and the machines
# (the journalctl that waits and the agent that reads it), which the sum of /proc/<pid>/stat of those two
# processes in each machine shows.

load("lib/spec.star", "machine")
load("lib/logs_store.star", "logs_store_on")
load("lib/logs.star", "entries", "logs_all", "logs_set", "logs_status", "wait_state")
load("lib/logs_cost.star", "guest_ticks")
load("lib/metrics_cost.star", "cpu_used")

WINDOW = 120
N = 20
names = ["m%d" % i for i in range(N)]
logs_store_on()
env = env_put([machine(n) for n in names])
e = env["name"]
up(e)

def window():
    g0 = guest_ticks(e, names)
    host = cpu_used(WINDOW)
    g1 = guest_ticks(e, names)
    return (host[0], host[1], g1[0] - g0[0])

def pct(ticks):
    return ticks / (WINDOW * 1.0)

off1 = window()
for n in names:
    logs_set(e, n, True)
for n in names:
    wait_state(e, n, "following", timeout = 120)
sleep(20)  # what the start of following does is not idle
on = window()
rss = guest_ticks(e, names)[1]
for n in names:
    logs_set(e, n, False)
sleep(20)
off2 = window()

base = [max(off1[i], off2[i]) for i in range(3)]
added = [on[i] - base[i] for i in range(3)]
log("incusd: off %s%% and %s%%, on %s%% of a processor" % (pct(off1[0]), pct(off2[0]), pct(on[0])))
log("daemon: off %s%% and %s%%, on %s%% of a processor" % (pct(off1[1]), pct(off2[1]), pct(on[1])))
log("in the machines (journalctl and agent): off %s%% and %s%%, on %s%% of a processor" % (pct(off1[2]), pct(off2[2]), pct(on[2])))
log("logs added %s%% (incusd), %s%% (daemon), %s%% (machines) of a processor" % (pct(added[0]), pct(added[1]), pct(added[2])))
log("largest resident size of a journalctl or agent: %d KiB" % rss)
total = pct(added[0] + added[1] + added[2])
assert_true(total < 1.0, "following %d journals costs %s%% of a processor, the budget is 1%%" % (N, total))
assert_true(rss < 64 * 1024, "a journalctl or agent holds %d KiB resident" % rss)

# Nothing is kept but what the start of following says: an idle machine writes nothing worth keeping.
for n in names[:3]:
    st = logs_status(e, n)
    assert_true(st["records"] <= 50, "an idle machine kept %d records" % st["records"])
destroy(e)
