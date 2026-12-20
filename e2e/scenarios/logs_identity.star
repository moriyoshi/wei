describe("Against a real Incus: the id the daemon gives a machine's logs is Incus's volatile.uuid; a snapshot restore keeps it (the generation id is what changes), the records stay and the restore is marked; a machine destroyed and made again under the same name gets another id and starts empty.")
targets("podman", "host")
requires("incus", "daemon-config")

load("lib/spec.star", "machine")
load("lib/logs_store.star", "logs_store_on")
load("lib/logs.star", "entries", "logs_all", "logs_set", "messages", "wait_records", "wait_state")

logs_store_on()
env = env_put([machine("web")])
e = env["name"]
up(e)

def say(text):
    guest_exec(e, "web", "logger -t e2e -- %s" % text)

def ids():
    cfg = incus_query("/1.0/instances/%s" % status(e, "web")["instance"])["config"]
    return (cfg.get("volatile.uuid", ""), cfg.get("volatile.uuid.generation", ""))

id1, gen1 = ids()
assert_true(id1 != "", "Incus gave the instance no volatile.uuid")
logs_set(e, "web", True)
wait_state(e, "web", "following")
say("before the snapshot")
wait_records(e, "web", "before the snapshot")
snapshot_save(e, "web", "s1")
# Nothing but a restore changes the generation id: not a stop and a start, not a snapshot being taken.
assert_eq(ids(), (id1, gen1), "taking a snapshot changed the ids")
halt(e)
up(e, provision = "never")
assert_eq(ids(), (id1, gen1), "a stop and a start changed the ids")
wait_state(e, "web", "following")
say("after the snapshot")
wait_records(e, "web", "after the snapshot")

# The restore: the same instance, so the same id; the generation id is what Incus changes.
snapshot_restore(e, "web", "s1")
wait_state(e, "web", "following", timeout = 120)
id2, gen2 = ids()
assert_eq(id2, id1, "a restore changed volatile.uuid")
assert_true(gen2 != gen1, "a restore did not change volatile.uuid.generation: %s" % gen1)
say("after the restore")
recs = wait_records(e, "web", "after the restore", timeout = 90)
mine = messages(recs)
assert_true("before the snapshot" in mine and "after the snapshot" in mine, "the records kept before the restore are gone: %s" % mine)
restored = [r for r in recs if r["kind"] == "restored"]
assert_true(len(restored) >= 1, "no record says the machine was restored: %s" % [r["kind"] for r in recs])
assert_eq(len([m for m in mine if m == "before the snapshot"]), 1)
assert_eq(len(restored), 1, "the restore is marked once: %s" % restored)

# Said once: another stop and start doesn't say it again.
halt(e)
up(e, provision = "never")
wait_state(e, "web", "following")
say("after the second start")
recs = wait_records(e, "web", "after the second start", timeout = 90)
assert_eq(len([r for r in recs if r["kind"] == "restored"]), 1, "the restore is marked again after a restart")

# Destroyed and made again under the same name: another instance, so another id, and nothing of the old one.
destroy(e, machines = ["web"])
up(e)
id3, _ = ids()
assert_true(id3 != "" and id3 != id1, "a machine made anew has the id of the one before: %s" % id3)
logs_set(e, "web", True)
wait_state(e, "web", "following")
assert_eq([m for m in messages(logs_all(e, "web")) if m in ("before the snapshot", "after the snapshot", "after the restore")], [])
