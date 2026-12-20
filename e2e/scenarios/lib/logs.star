# Reading the logs that the daemon keeps of what a machine wrote to its journal (GET .../logs).

def logs_base(env, machine):
    return "/environments/%s/machines/%s/logs" % (env, machine)

def logs_set(env, machine, enabled, **fields):
    """PUT .../logs/settings; the answer is the machine's LogStatus. `enabled` is True, False or None (forget)."""
    body = {"enabled": enabled}
    body.update(fields)
    r = api_request("PUT", logs_base(env, machine) + "/settings", body = body)
    assert_eq(r["status"], 200, "logs settings of %s: %s" % (machine, r["body"]))
    return r["json"]["metadata"]

def logs_status(env, machine):
    r = api_request("GET", logs_base(env, machine) + "/status")
    assert_eq(r["status"], 200, "logs status of %s: %s" % (machine, r["body"]))
    return r["json"]["metadata"]

def logs_all(env, machine, query = ""):
    """Every record that matches, oldest first, paged through."""
    out = []
    page = ""
    for _ in range(200):
        r = api_request("GET", logs_base(env, machine) + "?order=asc&limit=1000" + query + page)
        assert_eq(r["status"], 200, "logs of %s: %s" % (machine, r["body"]))
        md = r["json"]["metadata"]
        out += md["records"]
        if not md.get("next"):
            return out
        page = "&page=" + md["next"]
    fail("more than 200 pages of logs")

def entries(recs):
    return [r for r in recs if r["kind"] == "entry"]

def messages(recs):
    return [r.get("message", "") for r in entries(recs)]

def wait_state(env, machine, state, timeout = 30):
    def check():
        got = logs_status(env, machine)["state"]
        assert_eq(got, state, "the logs of %s are %s, want %s" % (machine, got, state))
    retry(check, timeout = timeout, every = 0.5)

def machine_ids(env):
    """Machine name -> the ID of global-status, for the machines of this environment: the command line finds a
    machine that has no Vagrantfile by that."""
    nowhere = temp_dir("nowhere")
    ident, name, home = {}, {}, {}
    for line in cli("global-status", "--machine-readable", cwd = nowhere)["output"].split("\n"):
        f = line.split(",")
        if len(f) < 5 or f[2] != "metadata":
            continue
        for key, into in (("machine-id-", ident), ("machine-name-", name), ("machine-home-", home)):
            if f[3].startswith(key):
                into[f[3][len(key):]] = f[4]
    return {name[n]: ident[n] for n in ident if home.get(n) == env["project"]}

# Finds the agent's processes from /proc (busybox has no pgrep everywhere) and kills them: the daemon's session
# to the machine ends, and the next use opens a new one.
KILL_AGENT = """
for p in /proc/[0-9]*; do
  if tr '\\0' ' ' < $p/cmdline 2>/dev/null | grep -q '[i]ncus-provision-agent'; then kill -9 ${p#/proc/}; fi
done
exit 0
"""

def wait_records(env, machine, text, count = 1, timeout = 60):
    """Waits until `count` entries with that text are kept; returns all the records."""
    got = []
    def check():
        got.clear()
        got.extend(logs_all(env, machine))
        n = len([r for r in got if r["kind"] == "entry" and text in r.get("message", "")])
        assert_true(n >= count, "%d of %d records with %r so far" % (n, count, text))
    retry(check, timeout = timeout, every = 1)
    return got

def numbered(recs, tag):
    """The numbers of the entries 'tag N', in the order they were kept."""
    out = []
    for r in recs:
        if r["kind"] == "entry" and r.get("message", "").startswith(tag + " "):
            out.append(int(r.get("message", "").split(" ")[1]))
    return out
