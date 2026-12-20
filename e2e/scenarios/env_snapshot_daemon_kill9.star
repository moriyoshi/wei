describe("kill -9 of the daemon while machines are paused for a snapshot: after the restart the machines run again, no temporary snapshot or pause mark is left, and the operation ends as failed with an error that says the daemon stopped.")
targets("podman", "host")
requires("incus", "daemon-control")

load("lib/paused.star", "paused_save", "all_running", "settled")

# 800 MB on each machine on a directory pool: the copy takes seconds, so the kill lands in the middle of it.
e, inst, op = paused_save()
before = daemon_pid()
daemon_kill()
assert_ne(daemon_pid(), before, "the daemon was killed and started again")

all_running(e, inst)

r = op_wait(op["id"], want = "failed")
assert_contains(r["error"], "daemon stopped", "the operation says why it failed")
assert_contains(r["error"], "Run it again", "and what to do")
# Incus goes on copying after the daemon died; what it finishes is removed once the daemon notices.
settled(e, inst, False)

# And the same request works afterwards.
env_snapshot_save(e, "s1")
settled(e, inst, True)
