# What the sampler costs: Incus's own log of the requests it handled, and CPU time. A scenario that loads this file
# must say requires("incus", "daemon-control").

def metrics_requests(seconds):
    """How many times incusd handled GET /1.0/metrics in `seconds`, from its own debug log."""
    out = sh("timeout %d incus monitor --type=logging --loglevel=debug --pretty </dev/null 2>&1 | grep -c 'Handling API request.*url=.*/1.0/metrics' || true" % seconds, timeout = seconds + 60)["output"].strip()
    return int(out.split("\n")[-1])

def _ticks(pid):
    """User and system CPU time of a process (all its threads), in clock ticks (100 a second)."""
    f = sh("cat /proc/%d/stat" % pid)["output"].strip().split(") ")[-1].split(" ")
    return int(f[11]) + int(f[12])

def incusd_pid():
    """The main incusd (the oldest process of that name; the helpers it starts have the same name)."""
    return int(sh("pgrep -xo incusd")["output"].strip())

def cpu_used(seconds):
    """Waits `seconds` and returns (ticks incusd used, ticks the daemon used) in that time. One tick is 10 ms."""
    pids = (incusd_pid(), daemon_pid())
    before = (_ticks(pids[0]), _ticks(pids[1]))
    sleep(seconds)
    return (_ticks(pids[0]) - before[0], _ticks(pids[1]) - before[1])
