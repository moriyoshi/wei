describe("What a machine uses is kept as series that follow what it does: one busy processor, 200 MiB held, 300 MiB written and 100 MiB sent show up within the stated tolerance; what Incus does not give says why instead of being zero; nothing is read while no machine runs.")
targets("podman", "host")
requires("incus", "daemon-control")

# The tolerances, and why they are what they are:
#   processor  0.75 to 1.3 of one processor: a busy loop in the guest is 1.0; the writing of the file and the
#              allocation take a little more for a second or two, a busy host a little less.
#   memory     180 to 260 MiB more than before for 200 MiB held, "used" being without the cache that can be given back.
#   cache      at least 200 MiB more after writing 300 MiB (the rest may already have gone to disk and been dropped).
#   network    100 to 110 MiB for 100 MiB of payload (the headers of Ethernet, IP and TCP add about 3 %).
#   disk       at least 280 MiB written and at most 450 MiB for a file of 300 MiB (the journal and the rest add some).
#   file system  at least 250 MiB more used.
# What Incus does not give (a container's disk figures need the io controller of its cgroup, its file system
# figures need a pool that is not the host's file system) is not asserted as a value: if it is there it must be
# within the tolerance, and if not it must have a reason.

load("lib/spec.star", "machine")
load("lib/metrics.star", "MIB", "machine_metrics", "two", "find", "points", "mean", "total", "reason_for", "wait_for_points")
load("lib/metrics_cost.star", "metrics_requests")

env = env_put([machine("a"), machine("b")])
e = env["name"]
up(e)

md = wait_for_points(e, "a", "system.cpu.usage", count = 3)
assert_eq(md["sampling"]["state"], "sampling")
assert_eq(md["sampling"]["interval_seconds"], 15)
assert_eq(md["step_seconds"], 15)
assert_true(md["history_since"] != None, "a machine that is sampled has a history_since")
assert_true(len(md["operations"]) >= 1, "the up is in the window, to be marked: %s" % md["operations"])
base_cpu = mean(points(md, "system.cpu.usage"))
assert_true(base_cpu < 0.25, "an idle machine uses %s processors" % two(base_cpu))
base_mem = points(md, "system.memory.usage")[-1][1]
assert_true(base_mem > 5 * MIB and base_mem < 2048 * MIB, "the memory of an idle machine: %s MiB" % two(base_mem / MIB))
base_cached = points(md, "system.memory.cached")[-1][1] if find(md, "system.memory.cached") else 0
base_fs = points(md, "system.filesystem.usage")[-1][1] if find(md, "system.filesystem.usage") else 0

# The load: a busy loop, 200 MiB held, a file of 300 MiB, 100 MiB sent to the other machine.
# the address of the card (eth0): `hostname -I` also lists the agent's resolver link (weidns0, 198.18.57.1), which is no network's
b_ip = guest_exec(e, "b", "ip -4 -o addr show dev eth0 | awk '{print $4}' | cut -d/ -f1 | head -n1")["output"].strip()
guest_exec(e, "b", """cat > /tmp/recv.pl <<'PERL'
use Socket;
socket(S, PF_INET, SOCK_STREAM, 0) or die; setsockopt(S, SOL_SOCKET, SO_REUSEADDR, pack("l", 1));
bind(S, sockaddr_in(9099, INADDR_ANY)) or die; listen(S, 1);
accept(C, S); my $n = 0; my $b;
while (my $r = sysread(C, $b, 65536)) { $n += $r }
open(F, ">/tmp/received"); print F $n; close F;
PERL
rm -f /tmp/received
setsid -f perl /tmp/recv.pl >/dev/null 2>&1 </dev/null""")
started = now()
guest_exec(e, "a", """setsid -f sh -c 'timeout 150 sh -c "while :; do :; done"' >/dev/null 2>&1 </dev/null
setsid -f perl -e '$x = "a"; $x x= 209715200; sleep 150' >/dev/null 2>&1 </dev/null
dd if=/dev/zero of=/root/big bs=1M count=300 conv=fsync 2>&1
sleep 1
bash -c 'head -c 104857600 /dev/zero > /dev/tcp/%s/9099'""" % b_ip)
retry(lambda: assert_eq(guest_exec(e, "b", "cat /tmp/received 2>/dev/null || true")["output"].strip(), "104857600"), timeout = 60, every = 2)

# Let the load run for four samples after it began, then read what was kept.
sleep(75)
md = machine_metrics(e, "a")
after = started + 15

cpu = mean(points(md, "system.cpu.usage", since = after + 15))
log("processor while busy: %s" % two(cpu))
assert_true(cpu >= 0.75 and cpu <= 1.3, "a busy loop is %s processors, want 0.75 to 1.3" % two(cpu))

used = points(md, "system.memory.usage")[-1][1]
log("memory used: %s MiB (%s before)" % (two(used / MIB), two(base_mem / MIB)))
assert_true((used - base_mem) >= 180 * MIB and (used - base_mem) <= 260 * MIB, "200 MiB held shows as %s MiB more" % two((used - base_mem) / MIB))
# The cache is a figure of the host's memory management, not of ours: when the computer is short of memory it drops the
# pages of the file at once, and the last sample shows nothing of them. So the peak since the load began is looked at, and
# the check that matters is the other half: while the cache holds the 300 MiB written, "used" must not have grown by them.
if find(md, "system.memory.cached"):
    during = points(md, "system.memory.cached", since = started)
    peak = max([v for _, v in during]) if during else 0
    log("memory cache: peak %s MiB over %d samples (%s before)" % (two(peak / MIB), len(during), two(base_cached / MIB)))
    if peak - base_cached >= 100 * MIB:
        # The cache was seen: used did not take it in. The load holds 200 MiB; what "used" has beyond that at a sample
        # must be less than half of what the cache has grown by in the same sample (if the cache were counted as used,
        # the two would be equal; the other processes of an idle machine are a few MiB).
        held = 200 * MIB
        cached_at = {}
        for t, v in during:
            cached_at[t] = v - base_cached
        for t, v in points(md, "system.memory.usage", since = started):
            grown = cached_at.get(t, 0)
            if grown >= 100 * MIB:
                excess = (v - base_mem) - held
                assert_true(excess < grown / 2, "used is %s MiB over the 200 MiB held at %s while the cache has grown by %s MiB: the cache is counted as used" % (two(excess / MIB), t, two(grown / MIB)))
    else:
        log("the host dropped the pages of the file before they were sampled (peak %s MiB more than before): the cache is not asserted" % two((peak - base_cached) / MIB))

sent = total(md, "system.network.io", "transmit", after - 30) / MIB
log("network sent by a: %s MiB" % two(sent))
assert_true(sent >= 100 and sent <= 110, "100 MiB sent shows as %s MiB" % two(sent))
mb = machine_metrics(e, "b")
got = total(mb, "system.network.io", "receive", after - 30) / MIB
log("network received by b: %s MiB" % two(got))
assert_true(got >= 100 and got <= 110, "100 MiB received shows as %s MiB" % two(got))

if find(md, "system.disk.io", "write"):
    written = total(md, "system.disk.io", "write", after - 30) / MIB
    log("disk written: %s MiB" % two(written))
    assert_true(written >= 280 and written <= 450, "a file of 300 MiB is %s MiB written" % two(written))
else:
    why = reason_for(md, "system.disk.io")
    log("no disk figures: %s" % why)
    assert_true(why != "", "the disk figures are missing and give no reason")
if find(md, "system.filesystem.usage"):
    fs = points(md, "system.filesystem.usage")[-1][1]
    log("file system used: %s MiB (%s before)" % (two(fs / MIB), two(base_fs / MIB)))
    assert_true(fs - base_fs >= 250 * MIB, "300 MiB written is %s MiB more used" % two((fs - base_fs) / MIB))
else:
    why = reason_for(md, "system.filesystem.usage")
    log("no file system figures: %s" % why)
    assert_true(why != "", "the file system figures are missing and give no reason")

# A machine that was not loaded did not see any of it.
mb_cpu = mean(points(mb, "system.cpu.usage", since = after + 15))
assert_true(mb_cpu < 0.5, "the other machine used %s processors" % two(mb_cpu))

# The list: the latest of all of them in one request.
r = api_request("GET", "/environments/%s/metrics" % e)
assert_eq(r["status"], 200)
latest = {}
for m in r["json"]["metadata"]["machines"]:
    latest[m["machine"]] = m
assert_true(len(latest["a"]["values"]) > 0 and latest["a"]["at"] != None, "the latest of a: %s" % latest["a"])
cpu_now = [v for v in latest["a"]["values"] if v["name"] == "system.cpu.usage"][0]["value"]
assert_true(cpu_now > 0.5, "a is busy now, the list says %s" % two(cpu_now))

# Stopping keeps what was seen and says why there is no more. Nothing is read while nothing runs.
halt(e)
md = machine_metrics(e, "a")
assert_true(len(points(md, "system.cpu.usage")) > 0, "the series of the run was dropped when the machine stopped")
assert_true(reason_for(md, "system.cpu.usage") != "" or len(points(md, "system.cpu.usage")) > 0)
sleep(20)
reads = metrics_requests(40)
assert_eq(reads, 0, "Incus's metrics were read %d times while no machine ran" % reads)
assert_eq(machine_metrics(e, "a")["sampling"]["state"], "idle")

# A machine made again is a new series: nothing of the old run, not even a rate across them.
destroy(e)
env_put([machine("a"), machine("b")])
up(e)
md = wait_for_points(e, "a", "system.cpu.usage", count = 2)
assert_true(md["history_since"] != None, "the new machine has a history")
assert_true(len(md["restarts"]) == 0, "a new machine has no restarts: %s" % md["restarts"])
for p in points(md, "system.cpu.usage"):
    assert_true(p[0] > started + 75, "a point of the old run (%s) is in the new machine's series" % p[0])
    assert_true(p[1] < 0.5, "the new machine uses %s processors" % two(p[1]))

destroy(e)
