describe("With 20 machines running and nothing else going on, the sampler of what they use costs Incus and the daemon together under 1% of one processor, measured against the same with the sampler off.")
targets("podman", "host")
requires("incus", "daemon-control", "daemon-config")

# What the budget is made of. One sample is one GET /1.0/metrics of the project, which costs incusd about 10 ms and
# 3 ms for each running container (measured on Incus 7.7: 70 ms for 20, 310 ms for 100), and the daemon the time to
# read 77 KB of text. Every 15 seconds that is 0.5% of a processor for 20 machines. The interval grows with the number
# of machines (0.6 s each), so that 100 machines is a sample a minute and the same share.
#
# The comparison is made three times in a row, off, on, off: the machines' own idle load (about 1% of a processor
# for 20 containers) is much more than the sampler's, and it drifts. The sampler's cost is what "on" used beyond the
# larger of the two "off"s, so a drift can only hide it, never invent it; and the sampler must be seen at work in
# the same window, or the scenario would measure nothing.

load("lib/spec.star", "machine")
load("lib/metrics.star", "wait_for_points")
load("lib/metrics_cost.star", "cpu_used", "metrics_requests")

# Three windows of 90 s with a settle of 30 s before each, the start of 20 machines (up to 70 s), 50 s of reading Incus's metrics and the destroy
# make 8.5 minutes, under the runner's 10 (at 120 s windows it was 9m49s before the destroy, and a slow start met the limit).
WINDOW = 90
N = 20

env = env_put([machine("m%d" % i) for i in range(N)])
e = env["name"]
up(e)

def settle(config):
    daemon_config(config)
    wait_ready()
    # The daemon has read Incus again after its start; what it does while it learns the machines is not idle.
    sleep(30)

OFF = "metrics:\n  disabled: true\n"
ON = "metrics:\n  interval_seconds: 15\n"

settle(OFF)
off1 = cpu_used(WINDOW)
settle(ON)
wait_for_points(e, "m0", "system.cpu.usage", count = 3)
reads = metrics_requests(30)
assert_true(reads >= 1, "the sampler is on and Incus's metrics were not read in 30 s")
assert_true(reads <= 3, "the sampler read Incus's metrics %d times in 30 s: it should be at most 3 for a 15 s interval" % reads)
on = cpu_used(WINDOW)
settle(OFF)
assert_eq(metrics_requests(20), 0, "the sampler is off and Incus's metrics were read")
off2 = cpu_used(WINDOW)

def pct(ticks):
    # ticks of 10 ms in WINDOW seconds, as a percent of one processor
    return ticks / (WINDOW * 1.0)

base = (max(off1[0], off2[0]), max(off1[1], off2[1]))
added = (on[0] - base[0], on[1] - base[1])
log("incusd: off %s%% and %s%%, on %s%% of a processor" % (pct(off1[0]), pct(off2[0]), pct(on[0])))
log("daemon: off %s%% and %s%%, on %s%% of a processor" % (pct(off1[1]), pct(off2[1]), pct(on[1])))
log("the sampler added %s%% (incusd) and %s%% (daemon) of a processor" % (pct(added[0]), pct(added[1])))
assert_true(pct(added[0] + added[1]) < 1.0, "the sampler costs %s%% of a processor with %d machines, the budget is 1%%" % (pct(added[0] + added[1]), N))

destroy(e)
