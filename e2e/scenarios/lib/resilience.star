# Shared by the scenarios that disturb the daemon while a provisioner runs.

load("lib/spec.star", "machine", "shell", "prov")
load("lib/guest.star", "count_runs")

def during_provisioner(disturb, **fields):
    """Runs a 30 second provisioner, calls disturb() after eight lines of its
    output, and checks that the provisioner finished exactly once and that
    every line is available, in order, from the live follower and replayed."""
    env = env_put([machine("m", provisioners = [
        shell("long", "#!/bin/sh\nmkdir -p /var/lib/e2e; echo run >> /var/lib/e2e/long\nfor i in $(seq 1 30); do echo line $i; sleep 1; done\n"),
        shell("count", "#!/bin/sh\necho ran-times=$(wc -l < /var/lib/e2e/long)\n"),
    ], **fields)])
    e = env["name"]
    op = up(e, wait = False)
    w = op_follow(op)
    retry(lambda: assert_contains(follow_events(w)["output"], "line 8\n"), timeout = 600, every = 0.2)

    pid = daemon_pid()
    disturb()
    assert_ne(daemon_pid(), pid, "the daemon was disturbed: its process changed")

    live = follow_wait(w, timeout = 300)
    assert_lines(live, "live output")
    assert_lines(op_wait(live["id"]), "replayed output")
    assert_eq(count_runs(e, "m", "long"), 1, "the guest recorded one run")
    assert_eq(prov(e, "m", "long")["status"], "succeeded")
    assert_eq(prov(e, "m", "count")["status"], "succeeded")
    assert_eq(status(e, "m")["state"], "running")

def assert_lines(op, what):
    lines = [l for l in op_output(op, machine = "m", provisioner = "long").split("\n") if l.startswith("line ")]
    for i in range(len(lines)):
        assert_eq(lines[i], "line %d" % (i + 1), what + ": a gap or a repeat at line " + str(i))
    assert_eq(len(lines), 30, what + ": lines of output")
    assert_contains(op_output(op, machine = "m", provisioner = "count"), "ran-times=1", what + ": the provisioner ran exactly once")
