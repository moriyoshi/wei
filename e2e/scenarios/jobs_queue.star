describe("The job queue (docs/plugins.md, \"jobs\"): a machine runs heavy work with `wei-agent job run -- COMMAND`, which takes a turn at the environment's queue. With one heavy slot (the default) a second machine's job waits, in view of a person (`wei jobs`, the plugin's GET /v1/jobs) and of the machine (`wei-agent job list`, its own job marked); when the first command ends the second takes the slot and runs, and the exit code of each is its command's. A wait that runs out exits 75 and runs nothing and leaves no job behind; a person cancels a running job and its agent stops the command and exits 76; only a person cancels or moves, so a machine's call to those endpoints is refused and one machine can't release another's lease; and a machine that stops while it holds the slot frees it for the next job when its lease expires (three missed heartbeats), with no one to release it.")
targets("fake", "podman", "host")
load("lib/spec.star", "machine")
load("lib/plugin.star", "ppath", "pget", "penable", "pwait", "pcall", "pcode", "mcall", "jbody")

env = env_put([machine("web"), machine("db")])
e = env["name"]
up(e)

# ---- off: a call is refused, and the manifest says what it serves ----
p = pget(e, "jobs")
assert_eq((p["enabled"], p["state"]), (False, "off"), str(p))
perms = sorted([x["id"] for x in p["manifest"]["permissions"]])
assert_eq(perms, ["serves-agents:agent-acquire", "serves-agents:agent-release", "serves-agents:agent-status", "serves-machines:acquire", "serves-machines:heartbeat", "serves-machines:jobs", "serves-machines:release", "volume:data"], str(perms))
assert_eq(pcode(pcall(e, "GET", "/v1/jobs", name = "jobs", expect = 409)), "plugin_off")

# ---- on: both machines are connected, and the queue is empty with one heavy slot and four light ones ----
penable(e, "jobs", timeout = 1800)

def linked():
    links = {l["machine"]: l["state"] for l in pget(e, "jobs")["links"]}
    assert_eq(links, {"web": "connected", "db": "connected"}, str(links))
retry(linked, timeout = 90)

def queue():
    r = pcall(e, "GET", "/v1/jobs", name = "jobs")
    assert_eq(r["status"], 200, str(r))
    return jbody(r)

def job(name):
    found = [j for j in queue()["jobs"] if j.get("name") == name]
    assert_eq(len(found), 1, "no single job " + name + " in " + str(queue()["jobs"]))
    return found[0]

def in_state(name, state):
    def check():
        j = job(name)
        assert_eq(j["state"], state, str(j))
        return j
    return retry(check, timeout = 90, every = 1)

def gone(name):
    def check():
        assert_eq([j for j in queue()["jobs"] if j.get("name") == name], [], str(queue()["jobs"]))
    retry(check, timeout = 150, every = 2)

q = queue()
assert_eq({s["kind"]: s["total"] for s in q["slots"]}, {"heavy": 1, "light": 4}, str(q["slots"]))
assert_eq(q["jobs"], [])

# ---- two machines, one slot: the second waits, the first ends, the second runs ----
a = guest_job_start(e, "web", "run", "--name", "first", "--", "sh", "-c", "echo first-start; sleep 12; echo first-end")
ja = in_state("first", "running")
assert_eq(ja["machine"], "web", str(ja))
b = guest_job_start(e, "db", "run", "--name", "second", "--", "sh", "-c", "echo second-ran")
jb = in_state("second", "queued")
assert_eq((jb["machine"], jb["position"], jb["slot"]), ("db", 1, "heavy"), str(jb))
assert_eq(queue()["slots"][0]["used"], 1, "the slot is in use")

# A person sees both on the command line; the machine sees the queue with its own job marked.
out = cli("jobs", "--env", e)["output"]
assert_contains(out, "first")
assert_contains(out, "second")
assert_contains(out, "queued")
assert_contains(out, "running")
mine = guest_job(e, "db", "list")["output"]
assert_contains(mine, "second")
assert_contains(mine, "*")

ra = guest_job_wait(a, timeout = 90)
assert_eq(ra["code"], 0, str(ra))
assert_contains(ra["output"], "first-end")
rb = guest_job_wait(b, timeout = 90)
assert_eq(rb["code"], 0, str(rb))
assert_contains(rb["output"], "second-ran")
assert_eq(queue()["jobs"], [], "both ended, the queue is empty")

# ---- the exit code is the command's own ----
r = guest_job(e, "web", "run", "--name", "failing", "--", "sh", "-c", "exit 7", check = False)
assert_eq(r["code"], 7, str(r))
gone("failing")

# ---- a wait that runs out runs nothing and leaves nothing behind ----
c = guest_job_start(e, "web", "run", "--name", "holder", "--", "sh", "-c", "exec sleep 300")
holder = in_state("holder", "running")
r = guest_job(e, "db", "run", "--wait", "4s", "--name", "impatient", "--", "sh", "-c", "echo SHOULD-NOT-RUN", check = False)
assert_eq(r["code"], 75, str(r))
assert_contains(r["output"], "gave up waiting")
assert_true("SHOULD-NOT-RUN" not in r["output"], "the command ran: " + r["output"])
gone("impatient")

# ---- a machine can neither cancel nor release another machine's job ----
refused = mcall(e, "db", "POST", "/v1/cancel", "-data", json.encode({"id": holder["id"]}), relay = "jobs", plugin = "jobs")
assert_eq(refused["status"], 403, "a machine may not cancel: " + str(refused))
other = mcall(e, "db", "POST", "/v1/release", "-data", json.encode({"id": holder["id"]}), relay = "jobs", plugin = "jobs")
assert_true(other["status"] >= 400, "db released web's lease: " + str(other))
assert_eq(job("holder")["state"], "running", "the lease is still web's")

# ---- a person cancels the running job: its agent stops the command and exits 76 ----
r = pcall(e, "POST", "/v1/cancel", name = "jobs", body = json.encode({"id": holder["id"]}))
assert_eq(r["status"], 200, str(r))
rc = guest_job_wait(c, timeout = 90)
assert_eq(rc["code"], 76, str(rc))
gone("holder")
miss = pcall(e, "POST", "/v1/cancel", name = "jobs", body = json.encode({"id": holder["id"]}))
assert_eq(miss["status"], 404, "a job that ended can't be cancelled again: " + str(miss))

# ---- a machine that stops while it holds the slot frees it when the lease expires ----
d = guest_job_start(e, "web", "run", "--name", "doomed", "--", "sh", "-c", "exec sleep 300")
in_state("doomed", "running")
w = guest_job_start(e, "db", "run", "--name", "after", "--", "sh", "-c", "echo after-ran")
in_state("after", "queued")
halt(e, machines = ["web"])
rw = guest_job_wait(w, timeout = 240)
assert_eq(rw["code"], 0, "the next job did not run after the lease expired: " + str(rw))
assert_contains(rw["output"], "after-ran")
gone("doomed")
assert_eq(queue()["jobs"], [])
