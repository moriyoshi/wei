describe("An environment snapshot rolls back the disks of both machines and not the synced folder; the machines run again, provisioners follow the request, and the forwarded port and the private network work.")
targets("podman", "host")
requires("incus")

load("lib/envsnap.star", "shop", "instances", "incus_snapshots", "WEB_IP", "DB_IP")
load("lib/guest.star", "count_runs", "guest_http_get")

proj = temp_dir("shop")
port = free_port()
env = env_put(shop(proj, port), project = proj)
e = env["name"]
up(e)
inst = instances(e)
assert_eq(count_runs(e, "web", "once"), 1)
assert_eq(count_runs(e, "web", "always"), 1)

def mark(value):
    for m in ["web", "db"]:
        guest_exec(e, m, "echo %s > /root/mark; %s" % (value, "echo extra > /root/extra" if value == "after" else "rm -f /root/extra"))
    write_file(proj + "/shared.txt", value + "\n")

mark("before")
r = env_snapshot_save(e, "s1")
assert_contains(r["output"] + "\n".join(r["steps"]), "Pausing 2 running machine(s)", "the running machines were paused for the save")
snaps = env_snapshots(e)
assert_eq([s["name"] for s in snaps], ["s1"])
assert_true(snaps[0]["complete"], "every machine has it")
assert_eq(sorted([m["name"] for m in snaps[0]["machines"]]), ["db", "web"])
for m in ["web", "db"]:
    assert_eq(incus_snapshots(inst[m]), ["s1"], "Incus holds exactly the snapshot, on " + m)
    assert_eq(status(e, m)["state"], "running", m + " runs again after the save")
assert_eq(env_snapshots(e)[0]["name"], "s1")
assert_eq(leftovers(), [], "no temporary snapshot or pause mark is left")

# Change everything, then roll back, the way the request says.
mark("after")
assert_eq(read_file(proj + "/shared.txt"), "after\n")

# provision=never: nothing is run, so the counters are those of the snapshot.
env_snapshot_restore(e, "s1", provision = "never")
for m in ["web", "db"]:
    assert_eq(status(e, m)["state"], "running", m + " is started by the restore")
    assert_eq(guest_exec(e, m, "cat /root/mark; ls /root/extra 2>&1 || true")["output"].split("\n")[0], "before", "the disk of " + m + " is rolled back")
    assert_contains(guest_exec(e, m, "ls /root/extra 2>&1 || true")["output"], "No such file", "a file made after the snapshot is gone from " + m)
assert_eq(read_file(proj + "/shared.txt"), "after\n", "the synced folder is on the host and is not rolled back")
assert_eq(count_runs(e, "web", "once"), 1)
assert_eq(count_runs(e, "web", "always"), 1, "provision=never ran nothing")

# provision=auto: only the run:always provisioner runs again.
mark("after")
env_snapshot_restore(e, "s1", provision = "auto")
assert_eq(count_runs(e, "web", "always"), 2, "provision=auto runs run:always")
assert_eq(count_runs(e, "web", "once"), 1, "and not run:once")

# provision=always: run:once runs again too.
env_snapshot_restore(e, "s1", provision = "always")
assert_eq(count_runs(e, "web", "once"), 2, "provision=always runs run:once again")
assert_eq(count_runs(e, "web", "always"), 2)

# The machines are whole: the forwarded port, the private network and the folder work.
retry(lambda: assert_contains(http_get("http://127.0.0.1:%d/" % port, retries = 0)["body"], "hello-from-web"), timeout = 60)
assert_contains(guest_http_get(e, "web", DB_IP, 5432), "hello-from-db", "web reaches db over the private network")
assert_contains(guest_http_get(e, "db", WEB_IP, 8080), "hello-from-web", "db reaches web")
retry(lambda: assert_contains(http_get("http://%s:5432/" % DB_IP, retries = 0)["body"], "hello-from-db"), timeout = 60)
assert_eq(guest_exec(e, "web", "cat /vagrant/shared.txt")["output"], "after\n", "the folder is still mounted in the guest")
assert_true(status(e, "web")["agent"]["current"])
assert_eq(env_snapshots(e)[0]["name"], "s1", "the snapshot survives being restored")
assert_eq(leftovers(), [])

# Delete: gone from both machines, and from Incus.
env_snapshot_delete(e, "s1")
assert_eq(env_snapshots(e), [])
for m in ["web", "db"]:
    assert_eq(incus_snapshots(inst[m]), [], "Incus holds nothing on " + m)
env_snapshot_delete(e, "s1", expect_fail = 404)
