describe("An environment snapshot of a VM and a container pauses both together, shows one moment of each disk, rolls both back, and leaves them running with their network, folder and forwarded port.")
targets("host")
requires("incus", "vm", "internet")

load("lib/spec.star", "machine", "vm", "shell", "private_net", "forward", "folder", "http_server_script")
load("lib/envsnap.star", "writer", "tick_before_boot", "instances", "incus_snapshots", "WEB_IP", "DB_IP")
load("lib/guest.star", "guest_http_get")

# web is the VM, db the container. Each runs a writer that records the time ten times a second; the VM's
# flushes every tick so that the snapshot of its disk holds them. After a restore the writer starts again and
# marks it, so the last tick before the mark is the last one the snapshot holds. Both guests keep the time of
# the host (the VM from its clock at boot and the time service), so the two moments are comparable to a second.

proj = temp_dir("vmenv")
port = free_port()
env = env_put([
    vm("web", networks = [private_net(WEB_IP), forward(8080, port, auto_correct = True)], synced_folders = [folder(proj, "/vagrant")],
       provisioners = [shell("serve", http_server_script(8080, "hello-from-web")), writer(marks = True, sync = True)]),
    machine("db", networks = [private_net(DB_IP)], provisioners = [shell("db-listen", http_server_script(5432, "hello-from-db")), writer(marks = True)]),
], project = proj)
e = env["name"]
up(e)
inst = instances(e)
for m in ["web", "db"]:
    retry(lambda: assert_true(int(guest_exec(e, m, "tail -n1 /var/lib/e2e/ticks")["output"].split()[1]) > 20), timeout = 60)

def mark(value):
    for m in ["web", "db"]:
        guest_exec(e, m, "echo %s > /root/mark; sync" % value)
mark("before")

t_before = float(sh("date +%s.%N")["output"].strip())
op = env_snapshot_save(e, "s1", wait = False)
# On a pool whose snapshots are instant the pause lasts well under a second, which polling can miss: the
# states are only looked at here, and what proves the pause is the writers' gaps below.
seen = []
def watch():
    seen.append([status(e, m)["state"] for m in ["web", "db"]])
    assert_ne(op_get(op["id"])["status"], "running", "still saving")
retry(watch, timeout = 120, every = 0.02)
r = op_wait(op["id"], timeout = 300)
t_after = float(sh("date +%s.%N")["output"].strip())
log("states seen while saving: %s" % seen)
assert_contains("\n".join(r["steps"]), "Pausing 2 running machine(s)")
for m in ["web", "db"]:
    assert_eq(status(e, m)["state"], "running", m + " runs again")
    assert_eq(incus_snapshots(inst[m]), ["s1"], m)
assert_eq(leftovers(), [])

# Each machine's freeze, from its writer (its longest gap between ticks), against when Incus made the snapshots.
def epoch(timestamp):
    return float(sh("date -d '%s' +%%s.%%N" % timestamp)["output"].strip())
made = []
frozen = {}
for m in ["web", "db"]:
    made += [epoch(x["created_at"]) for x in incus_query("/1.0/instances/%s/snapshots?recursion=1" % inst[m])]
    g = guest_exec(e, m, "awk '!/^boot/{if (n>0 && $1-p>mx) {mx=$1-p; s=p; f=$1} p=$1; n++} END{print s, f}' /var/lib/e2e/ticks")["output"].split()
    frozen[m] = (float(g[0]), float(g[1]))
first, last = min(made), max(made)
def ts(x):
    ms = str(int((x - int(x)) * 1000))
    return "%d.%s" % (int(x), ("00" + ms)[-3:])
log("snapshots made between %s and %s; frozen: web %s-%s, db %s-%s" % (ts(first), ts(last), ts(frozen["web"][0]), ts(frozen["web"][1]), ts(frozen["db"][0]), ts(frozen["db"][1])))
for m in ["web", "db"]:
    assert_true(frozen[m][0] < first + 0.25, m + " was still running when the first snapshot was taken (last tick before the freeze %s, snapshot %s)" % (ts(frozen[m][0]), ts(first)))
    assert_true(frozen[m][1] > last - 0.25, m + " was running again before the last snapshot was taken (first tick after the freeze %s, snapshot %s)" % (ts(frozen[m][1]), ts(last)))

mark("after")
write_file(proj + "/shared.txt", "after\n")
env_snapshot_restore(e, "s1", provision = "never")
for m in ["web", "db"]:
    assert_eq(status(e, m)["state"], "running", m + " is started by the restore")
    retry(lambda: assert_eq(guest_exec(e, m, "cat /root/mark")["output"].strip(), "before"), timeout = 120)
assert_eq(read_file(proj + "/shared.txt"), "after\n", "the synced folder is on the host and is not rolled back")

# The same moment: the last ticks of the two disks.
retry(lambda: tick_before_boot(e, "web"), timeout = 60)
web, db = tick_before_boot(e, "web"), tick_before_boot(e, "db")
delta = web[0] - db[0]
apart_ms = int((delta if delta > 0 else -delta) * 1000)
log("last ticks: web %s db %s, apart by %d ms; the operation took %d ms" % (web, db, apart_ms, int((t_after - t_before) * 1000)))
for t in [web, db]:
    assert_true(t[0] > t_before - 1 and t[0] < t_after + 1, "a snapshot shows a time outside the operation")
assert_true(apart_ms < 1000, "the snapshots are %d ms apart; they should show one moment (bound 1000 ms)" % apart_ms)

# The machines are whole again.
retry(lambda: assert_contains(http_get("http://127.0.0.1:%d/" % port, retries = 0)["body"], "hello-from-web"), timeout = 120)
assert_contains(guest_http_get(e, "web", DB_IP, 5432), "hello-from-db", "web reaches db")
assert_contains(guest_http_get(e, "db", WEB_IP, 8080), "hello-from-web", "db reaches web")
assert_eq(guest_exec(e, "web", "cat /vagrant/shared.txt")["output"], "after\n", "the folder is mounted again in the VM")
assert_true(status(e, "web")["agent"]["current"])

env_snapshot_delete(e, "s1")
for m in ["web", "db"]:
    assert_eq(incus_snapshots(inst[m]), [])
assert_eq(leftovers(), [])
