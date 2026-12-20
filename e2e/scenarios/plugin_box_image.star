describe("A plugin whose image is a box of the built-in catalogue (the test plugin probebox, from the entry probe-image): with no box built and no way to the network the plugin is in the state error with the code image_unavailable, and starts when a person turns it on again with the network; the daemon builds the box, checks it against the requirements, trusts the first box it built (the fingerprint is pinned), makes the container with no profile and no network card, pushes its own program into it and has the program say what it finds (git, the account, the init) before the plugin is on; a plugin that is killed comes back with the program pushed again; a box that was built again is a box nobody accepted: the plugin shows needs_review, does not start on it, and starts when a person accepts the new fingerprint; on the fake target a box that fails each requirement (a profile, a network card, raw.lxc, no git, an old git, no account, an init that is not ready, an interface) is refused with the requirement named, and the image's own health check is in the plugin's health.")
targets("fake", "podman", "host")
requires("egress")
load("lib/spec.star", "machine")
load("lib/plugin.star", "ppath", "pget", "penable", "pdisable", "pwait", "pcall", "pcode", "pprobe", "phealth")

NAME = "probebox"
ENTRY = "probe-image"

if CAPS["incus"] and not CAPS["internet"]:
    skip("the box is built from Debian's packages: the host has no way to the network")

def refused(e, why, code = "image_invalid"):
    """Turns the plugin on and waits until it is in the state error for the image, and says the reason."""
    penable(e, NAME, wait = False)
    def check():
        p = pget(e, NAME)
        assert_eq(p["state"], "error", "the plugin is " + p["state"] + " (" + p.get("reason", "") + ")")
        return p
    p = retry(check, timeout = 600, every = 1)
    assert_contains(p["reason"], code)
    assert_contains(p["reason"], why)
    assert_eq(p["image"]["state"], code)
    pdisable(e, NAME)

# The harness notes the boxes there are now: the box that the daemon builds for the plugin is the scenario's, and is removed with it.
catalog_list()
assert_true(not [b for b in boxes() if b["name"] == "wei/" + ENTRY], "the box is built already")

env = env_put([machine("web")])
e = env["name"]
up(e)

mirror = None

# ---- no box and no network: image_unavailable ----
p = pget(e, NAME)
assert_eq(p["manifest"]["image"]["kind"], "box")
assert_eq(p["manifest"]["image"]["entry"], ENTRY)
assert_eq(p["manifest"]["image"]["needs_programs"], ["git>=2.30"])
assert_true(p["manifest"]["image"]["recipe_hash"] != "", str(p["manifest"]["image"]))
if TARGET == "fake":
    fake_catalog(offline = True)  # (a real Incus has no origin to reach: the build has no way out, which is the same)
refused(e, "building one failed", code = "image_unavailable")
assert_true(not [b for b in boxes() if b["name"] == "wei/" + ENTRY], "a failed build left a box")
if TARGET == "fake":
    fake_catalog(offline = False)

# ---- with the network: built, checked, pinned, made, pushed to, checked from inside ----
# The package mirror of the recipe's egress list: the one origin the build may reach. Without it (above) the build has no way out.
if CAPS["incus"]:
    mirror = origin_start(name = "deb.debian.org", kind = "forward", port = 80, extra = "deb.debian.org:80")
p = penable(e, NAME, timeout = 1800)
assert_eq(p["image"]["state"], "ready", str(p["image"]))
fp = p["image"]["fingerprint"]
assert_true(fp != "")
assert_eq(p["image"]["accepted_fingerprint"], fp, "the first box built is the one that is trusted")
assert_true(not p.get("needs_review", False), "no review is due")
built = [b for b in boxes() if b["name"] == "wei/" + ENTRY and b["type"] == "container"]
assert_eq(len(built), 1, str(boxes()))
assert_eq(built[0]["catalog"]["entry"], ENTRY)

h = pprobe(e, NAME)["health"]
checks = {c["name"]: c for c in h["checks"]}
assert_true("image" in checks, str(h["checks"]))
assert_eq(checks["image"]["state"], "ok", str(checks["image"]))
assert_contains(checks["image"]["detail"], "git")
assert_eq(pcall(e, "GET", "/v1/status", name = NAME)["status"], 200)

# ---- killed: it comes back, the program pushed again ----
assert_eq(pcall(e, "PUT", "/v1/data", name = NAME, body = "kept")["status"], 200)
r = pcall(e, "POST", "/v1/crash", name = NAME)
assert_eq(r["status"], 202, str(r))
def back():
    p = pget(e, NAME)
    assert_eq((p["state"], p["restarts"]), ("running", 1), str(p))
    return p
retry(back, timeout = 300)
assert_eq(pcall(e, "GET", "/v1/data", name = NAME)["body"], "kept")
assert_eq(pget(e, NAME)["image"]["state"], "ready")

# ---- on the fake: a box that fails each requirement is refused, naming it ----
if TARGET == "fake":
    pdisable(e, NAME)
    for flaw, why in [
        ("vm", "container"),
        ("arch", "architecture"),
        ("unmarked", "marked"),
        ("profile", "no-profile"),
        ("nic", "no-network"),
        ("device", "no-network"),
        ("raw-lxc", "no-raw-lxc"),
        ("no-git", "programs"),
        ("old-git", "programs"),
        ("no-account", "account"),
        ("init-starting", "init"),
        ("nics", "no-network"),
        ("no-loopback", "loopback"),
    ]:
        fake_catalog(flaw = flaw)
        refused(e, why)
    fake_catalog(flaw = "")
    p = penable(e, NAME)
    assert_eq(p["image"]["state"], "ready")

# ---- a box built again is not the box that was accepted ----
done = op_wait(catalog_build(ENTRY, force = True, wait = False), timeout = 1800)
assert_eq(done["status"], "succeeded", str(done.get("error", "")) + "\n" + done["output"][-3000:])
p = pprobe(e, NAME)
assert_eq(p["image"]["state"], "needs_review", str(p["image"]))
assert_true(p["needs_review"], "a box nobody accepted needs a person")
new = p["image"]["fingerprint"]
assert_true(new != p["image"]["accepted_fingerprint"], str(p["image"]))
assert_eq(p["image"]["accepted_fingerprint"], fp)
assert_eq(p["state"], "running", "what runs goes on running")
phealth(e, "degraded", NAME)  # (a probe is made at most once a second: the first answer may be the old one)

# It does not start again on that box.
pcall(e, "POST", "/v1/crash", name = NAME)
def stopped():
    p = pget(e, NAME)
    assert_eq(p["state"], "error", "the plugin is " + p["state"] + " (" + p.get("reason", "") + ")")
    return p
p = retry(stopped, timeout = 300, every = 0.5)
assert_contains(p["reason"], "needs_review")
assert_eq(pcode(pcall(e, "GET", "/v1/status", name = NAME, expect = 503)), "plugin_down")

# A person accepts it by its fingerprint (one that is not the box's is refused, naming the field).
r = api_request("PUT", ppath(e, NAME), body = {"enabled": True, "accept": p["manifest"]["hash"], "accept_image": "0" * 64})
assert_eq(r["status"], 400, str(r))
assert_contains(str(r["json"]), "/accept_image")
r = api_request("PUT", ppath(e, NAME), body = {"enabled": True, "accept": p["manifest"]["hash"], "accept_image": new})
assert_eq(r["status"], 200, str(r))
p = pwait(e, NAME, "running", timeout = 300)
assert_eq(p["image"]["state"], "ready", str(p["image"]))
assert_eq(p["image"]["accepted_fingerprint"], new)
assert_true(not p.get("needs_review", False), "no review is due")
assert_eq(pcall(e, "GET", "/v1/status", name = NAME)["status"], 200)
# ---- off, and nothing is left ----
pdisable(e, NAME)
destroy(e)
env_delete(e, volumes = "delete")
