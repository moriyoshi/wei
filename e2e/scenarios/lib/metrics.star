# Reading the series that the daemon keeps of what a machine uses (GET .../metrics).

MIB = 1024.0 * 1024.0

def two(x):
    """A number with two decimals, for messages (Starlark has no precision in its formats)."""
    return str(int(x * 100.0) / 100.0)

def machine_metrics(env, machine, query = ""):
    """The answer of GET /environments/{env}/machines/{machine}/metrics, as the metadata dict."""
    r = api_request("GET", "/environments/%s/machines/%s/metrics%s" % (env, machine, query))
    assert_eq(r["status"], 200, "the metrics of %s: %s" % (machine, r["body"]))
    return r["json"]["metadata"]

def find(md, name, direction = ""):
    """The series with that name (and direction), or None."""
    for s in md["series"]:
        if s["name"] != name:
            continue
        if direction and (s.get("attributes") or {}).get("direction") != direction:
            continue
        return s
    return None

def points(md, name, direction = "", since = 0):
    """[(time, value)] of the series from `since` (seconds since the epoch) on, leaving out the gaps."""
    s = find(md, name, direction)
    if s == None:
        return []
    out = []
    for i in range(len(md["times"])):
        v = s["values"][i]
        if v != None and md["times"][i] >= since:
            out.append((md["times"][i], v))
    return out

def mean(pts):
    if not pts:
        fail("no points to take the mean of")
    t = 0.0
    for p in pts:
        t += p[1]
    return t / len(pts)

def total(md, name, direction, since):
    """What a rate series adds up to from `since` on (rate times the step of each point), in the unit of the figure."""
    t = 0.0
    for p in points(md, name, direction, since):
        t += p[1] * md["step_seconds"]
    return t

def reason_for(md, name):
    """Why the figure has no series ("" if it has none and no reason is given)."""
    for u in md["unavailable"]:
        if u["name"] == name:
            return u["reason"]
    return ""

def wait_for_points(env, machine, name, count = 2, timeout = 120):
    """Waits until the series has `count` values, and returns the answer."""
    def check():
        md = machine_metrics(env, machine)
        if len(points(md, name)) < count:
            fail("%s of %s has %d values, want %d" % (name, machine, len(points(md, name)), count))
        return md
    return retry(check, timeout = timeout, every = 3)
