describe("Cancelling an environment snapshot while its machines are paused and being copied: the machines resume promptly, the operation ends as cancelled, no snapshot is listed, and no temporary snapshot is left once Incus has finished.")
targets("podman", "host")
requires("incus")

load("lib/paused.star", "paused_save", "all_running", "settled")

e, inst, op = paused_save()
t0 = now()
cancel(op["id"])
for m in ["web", "db"]:
    wait_state(e, m, "running", timeout = 15)
took = now() - t0
log("the machines were running again %d ms after the cancel" % int(took * 1000))
assert_true(took < 15, "the machines took %d ms to resume after a cancel (bound 15 s)" % int(took * 1000))

r = op_wait(op["id"], want = "cancelled")
assert_eq(env_snapshots(e), [], "a cancelled save leaves no snapshot")
all_running(e, inst)
# Incus finishes the copy it was told to stop; the temporary snapshot it leaves is removed.
settled(e, inst, False)
