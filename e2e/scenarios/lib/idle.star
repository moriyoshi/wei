# Measuring what an idle daemon asks of Incus and how much CPU it uses. A scenario that loads this file must say
# requires("incus", "daemon-control") (daemon_pid needs it).

def _ticks(pid):
    """User and system CPU time of a process, in clock ticks (100 a second)."""
    f = sh("cat /proc/%d/stat" % pid)["output"].strip().split(") ")[-1].split(" ")
    return int(f[11]) + int(f[12])

def measure(seconds = 8):
    """Watches the idle daemon for `seconds` and returns (full reads of the instance list that incusd handled,
    CPU ticks the daemon used). The reads are counted from incusd's own debug log through `incus monitor`, so
    they are what Incus received whatever the daemon believes it sent."""
    pid = daemon_pid()
    t0 = _ticks(pid)
    out = sh("timeout %d incus monitor --type=logging --loglevel=debug --pretty </dev/null 2>&1 | grep -c 'Handling API request.*url=.*/1.0/instances?.*recursion' || true" % seconds, timeout = seconds + 60)["output"].strip()
    reads = int(out.split("\n")[-1])
    return reads, _ticks(pid) - t0

def assert_idle(what, seconds = 8):
    """An idle daemon reads the instance list a few times at most (its timer is 30 s) and uses next to no CPU."""
    reads, ticks = measure(seconds)
    log("%s: %d full reads of the instance list and %d CPU ticks in %d s" % (what, reads, ticks, seconds))
    assert_true(reads <= 6, "%s: %d full reads of the instance list in %d s, with nothing going on" % (what, reads, seconds))
    assert_true(ticks <= 25, "%s: the daemon used %d CPU ticks (%d ms) in %d s, with nothing going on" % (what, ticks, ticks * 10, seconds))
