# The real store (the plugin imbh, whose program is IMBH inside) in a scenario of a real Incus. A scenario that loads this must say
# requires("incus", "daemon-config") (and "daemon-control" for what restarts the daemon). The program, wei-logd, comes with the
# package wei at /usr/libexec/wei/wei-logd (or next to the daemon); a driver that has none skips the scenario. The plugin runs
# in a container of its own while a machine of the environment runs.

load("lib/plugin.star", "pdisable", "penable", "pget", "ppath", "pwait")

NAME = "imbh"

def store_on(e, settings = None):
    """Turns the plugin on for the environment, as a person does (the manifest's hash is the acceptance), and waits until it runs.
    `settings` (a dict of name to text) are set at once, as the card's form does. Skips when the daemon has no program for it."""
    p = pget(e, NAME)
    if p.get("state") == "error" and "no store program" in p.get("reason", ""):
        skip("this daemon has no store program (/usr/libexec/wei/wei-logd, amd64 only)")
    penable(e, NAME)
    if settings != None:
        r = api_request("PUT", ppath(e, NAME, "/settings"), body = {"config": settings})
        assert_eq(r["status"], 200, str(r))
        pwait(e, NAME, "running")

def store_off(e):
    """Turns the plugin off and keeps its data: reads then say there is no store, and what the machines write waits in their journals."""
    pdisable(e, NAME, delete_data = False)

def store_container(e):
    """The name of the Incus container of the plugin in the environment (made by the daemon, found by what it wrote in its config)."""
    got = [i["name"] for i in incus_query("/1.0/instances?recursion=1") if i["config"].get("user.wei.plugin") == NAME and i["config"].get("user.wei.environment", "") == e]
    assert_eq(len(got), 1, "the container of the plugin: %s" % got)
    return got[0]

def store_config(e):
    """The Incus config of the plugin's container (limits.memory, limits.cpu, ...)."""
    got = [i["config"] for i in incus_query("/1.0/instances?recursion=1") if i["config"].get("user.wei.plugin") == NAME and i["config"].get("user.wei.environment", "") == e]
    assert_eq(len(got), 1, "the container of the plugin: %s" % got)
    return got[0]

# The program is pushed to /usr/local/libexec/wei-plugin/imbh (the plugin's name) and run from there, so its process is named `imbh` inside the
# container, not `wei-logd` (the file's name on the host).
PROGRAM = "imbh"

def store_pids(e):
    """The pids of the program inside its container, sorted (empty while it is not running)."""
    r = incus("exec", store_container(e), "--", "sh", "-c", "pgrep -x %s || true" % PROGRAM)
    return sorted([int(x) for x in r["output"].split()])

def store_kill(e):
    """Kills the program inside its container (a crash) and returns the pids that were killed; the daemon starts it again (see store_up)."""
    old = store_pids(e)
    assert_true(len(old) > 0, "the plugin's program does not run in its container")
    incus("exec", store_container(e), "--", "pkill", "-9", "-x", PROGRAM)
    return old

def store_up(e, old = None, timeout = 120):
    """Waits until the plugin runs. With `old` (the pids that store_kill returned) it waits until the daemon has started the program again: a process
    that is none of the killed ones, and the plugin in the state running."""
    if old != None:
        def again():
            got = store_pids(e)
            assert_true(len(got) > 0 and not [x for x in got if x in old], "the program was not started again: now %s, killed %s" % (got, old))
        retry(again, timeout = timeout, every = 1)
    return pwait(e, NAME, "running", timeout)
