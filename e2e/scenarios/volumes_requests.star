describe("A machine that is not a member of a volume can ask for it (wei-agent volume mount) when the daemon is set to let it: the request waits as a card that a person answers (allow once, allow as a member, or deny), a refusal is remembered for a short while, an AI client has no way to answer, and volumes.max_total_bytes refuses a shared volume that would take the sizes over it, naming the size.")
targets("fake", "podman", "host")
requires("daemon-config")
load("lib/spec.star", "machine")

def vpath(e, tail = ""):
    return "/environments/" + e + "/volumes" + tail

def meta(r):
    assert_eq(r["status"], 200, str(r))
    return r["json"]["metadata"]

MIB = 1024 * 1024
daemon_config("volumes:\n  ask_nonmembers: true\n  max_total_bytes: %d\n" % (100 * MIB))
wait_ready()

env = env_put([machine("web"), machine("other")])
e = env["name"]
up(e)

for name, kind in [("once", "config"), ("kept", "config"), ("no", "secret")]:
    meta(api_request("POST", vpath(e), {"name": name, "kind": kind, "members": [{"machine": "web", "path": "/srv/" + name}],
        "files": [{"key": "k", "content": "v-" + name}]}))

def waiting(volume):
    got = meta(api_request("GET", "/environments/%s/volume-requests" % e))
    found = [x for x in got if x["volume"] == volume and x["state"] == "waiting"]
    assert_eq(len(found), 1, "no request for %s yet: %s" % (volume, str(got)))
    return found[0]

def decide(volume, body):
    ask = retry(lambda: waiting(volume), timeout = 60)
    assert_eq((ask["machine"], ask["kind"]), ("other", "config" if volume != "no" else "secret"), str(ask))
    return api_request("POST", "/environments/%s/volume-requests/%s" % (e, ask["id"]), body)

# An AI client of the daemon has no tool that answers a request.
m = mcp_connect()
tools = str(m["tools"])
assert_true("volume" not in tools or ("decide" not in tools and "approve" not in tools and "request" not in tools), tools)

# Allow once: the machine gets the volume read-only for as long as it runs; the volume does not list it as a person's member.
job = guest_volume_start(e, "other", "mount", "once")
r = decide("once", {"decision": "allow", "scope": "once", "access": "ro"})
assert_eq(r["status"], 200, str(r))
res = guest_volume_wait(job)
assert_contains(res["output"], "/mnt/volumes/once")
retry(lambda: assert_eq(guest_file(e, "other", "/mnt/volumes/once/k")["content"], "v-once"), timeout = 60)
by = {x["machine"]: x for x in meta(api_request("GET", vpath(e, "/once")))["members"]}
assert_eq(by["other"]["source"], "request", str(by))
assert_eq(by["other"]["access"], "ro")
# A second answer to the same card is told it was answered.
r = api_request("POST", "/environments/%s/volume-requests/%s" % (e, "vr_0000"), {"decision": "deny"})
assert_eq(r["status"], 404, str(r))
log = meta(api_request("GET", "/changes?environment=" + e + "&kind=volume&limit=500"))["entries"]
assert_true([x for x in log if x["action"] == "ask" or x["action"] == "allow"], str(log))

# Deny: the machine is refused, and asking again at once is refused without a card.
job = guest_volume_start(e, "other", "mount", "no")
r = decide("no", {"decision": "deny"})
assert_eq(r["status"], 200, str(r))
res = guest_volume_wait(job, check = False)
assert_true(res["code"] != 0, str(res))
assert_contains(res["output"], "no")
assert_eq(guest_file(e, "other", "/mnt/volumes/no/k")["exists"], False)
again = guest_volume(e, "other", "mount", "no", check = False)
assert_true(again["code"] != 0, str(again))
got = meta(api_request("GET", "/environments/%s/volume-requests" % e))
assert_eq([x for x in got if x["volume"] == "no" and x["state"] == "waiting"], [], str(got))

# A card refuses what it does not offer: read-write for a config volume, and a refusal that carries a scope.
job = guest_volume_start(e, "other", "mount", "kept")
ask = retry(lambda: waiting("kept"), timeout = 60)
path = "/environments/%s/volume-requests/%s" % (e, ask["id"])
r = api_request("POST", path, {"decision": "allow", "scope": "member", "access": "rw"})
assert_eq(r["status"], 400, str(r))
assert_contains(str(r["json"]), "/access")
r = api_request("POST", path, {"decision": "deny", "scope": "once"})
assert_eq(r["status"], 400, str(r))
assert_contains(str(r["json"]), "/scope")

# Allow as a member: it stays after the machine stops, and the machine mounts it again without a card.
r = api_request("POST", path, {"decision": "allow", "scope": "member", "access": "ro"})
assert_eq(r["status"], 200, str(r))
guest_volume_wait(job)
by = {x["machine"]: x for x in meta(api_request("GET", vpath(e, "/kept")))["members"]}
assert_eq((by["other"]["source"], by["other"]["access"]), ("person", "ro"), str(by))
halt(e)
up(e)
retry(lambda: assert_eq(guest_file(e, "other", "/mnt/volumes/kept/k")["content"], "v-kept"), timeout = 90)
# What was allowed once ended with the machine's stop.
by = {x["machine"]: x for x in meta(api_request("GET", vpath(e, "/once")))["members"]}
assert_true("other" not in by, str(by))

# The overview says what the cap is and what is used.
ov = meta(api_request("GET", "/volumes"))
assert_eq(ov["settings"]["ask_nonmembers"], True)
assert_eq(ov["settings"]["max_total_bytes"], 100 * MIB)

# The cap: shared volumes of all environments add up to at most 100 MiB. Other scenarios on the same daemon may have left some
# (a plugin's data volume stays when its machines are destroyed), so the sizes here are counted from what is there already.
base = ov["settings"]["total_bytes"]
assert_true(base <= 4 * MIB, "other scenarios left %d bytes of shared volumes: the cap's steps below need the room" % base)
meta(api_request("POST", vpath(e), {"name": "big", "kind": "shared", "size_bytes": 64 * MIB, "members": [{"machine": "web"}]}))
assert_eq(meta(api_request("GET", "/volumes"))["settings"]["total_bytes"], base + 64 * MIB)
for body in [{"name": "more", "kind": "shared", "size_bytes": 64 * MIB}]:
    r = api_request("POST", vpath(e), body)
    assert_eq(r["status"], 400, str(r))
    assert_contains(str(r["json"]), "/size_bytes")
    assert_contains(str(r["json"]), "volumes.max_total_bytes")
r = api_request("PATCH", vpath(e, "/big"), {"size_bytes": 128 * MIB})
assert_eq(r["status"], 400, str(r))
assert_contains(str(r["json"]), "/size_bytes")
meta(api_request("POST", vpath(e), {"name": "fits", "kind": "shared", "size_bytes": 32 * MIB}))
assert_eq(meta(api_request("GET", "/volumes"))["settings"]["total_bytes"], base + 96 * MIB)
