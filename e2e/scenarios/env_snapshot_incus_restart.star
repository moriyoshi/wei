describe("incusd restarted (systemctl restart incus) while machines are paused for a snapshot: the machines end up running and unmarked, with nothing left over, and the snapshot is either whole or absent.")
targets("podman")
requires("incus", "daemon-control", "reset")   # reset: only the throwaway environment may have Incus restarted

load("lib/paused.star", "paused_save", "all_running", "settled")

e, inst, op = paused_save()
res = sh("systemctl restart incus </dev/null")
log("systemctl restart incus: " + res["output"].strip())
retry(lambda: incus("info")["output"], timeout = 120, every = 2)

all_running(e, inst, within = 240)

# The operation ended one way or the other, and what Incus holds agrees with it.
r = op_wait(op["id"], want = "any", timeout = 240)
log("the operation ended as %s: %s" % (r["status"], r.get("error", "")))
assert_true(r["status"] in ["succeeded", "failed"], "the operation ended as " + r["status"])
settled(e, inst, r["status"] == "succeeded")
