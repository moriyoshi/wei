describe("The catalog of ready-made boxes: it lists base, a build is a box_create operation with stages, a second build says it has nothing to do, an up of a machine whose box is wei/base builds it once, and the names the catalog owns are refused where they would clash.")
targets("fake")

load("lib/spec.star", "machine")

# --- The list ---------------------------------------------------------------
entries = catalog_list()
base = [x for x in entries if x["name"] == "base"][0]
assert_eq(base["box"], "wei/base")
assert_eq(base["origin"], "built-in")
assert_true(base["supported"])
assert_true(len(base["versions"]) >= 1)
assert_eq(base["egress"], ["deb.debian.org:80,443"])
for b in base["boxes"]:
    assert_true(not b["built"], "nothing is built yet: " + str(b))
    assert_true(len(b["recipe_hash"]) >= 12)
assert_true(not [b for b in boxes() if b["name"] == "wei/base"])

# --- A build ----------------------------------------------------------------
op = catalog_build("base")
assert_eq(op["action"], "box_create")
stages = [s for s in op["steps"] if s.startswith("Stage: ")]
assert_eq(stages, ["Stage: resolve", "Stage: launch", "Stage: isolate", "Stage: build", "Stage: stop", "Stage: publish", "Stage: cleanup"])
built = [b for b in boxes() if b["name"] == "wei/base"]
assert_eq(len(built), 1)
assert_eq(built[0]["catalog"]["entry"], "base")
assert_eq(built[0]["catalog"]["recipe_hash"], base["boxes"][0]["recipe_hash"])
base = [x for x in catalog_list(check_base = True) if x["name"] == "base"][0]
assert_true(base["boxes"][0]["built"])
assert_true(not base["boxes"][0]["outdated"])

# A second build has nothing to do, and says so.
again = catalog_build("base")
assert_eq([s for s in again["steps"] if s.startswith("Stage: ")], ["Stage: resolve"])
assert_true([s for s in again["steps"] if "nothing to do" in s], "it says it has nothing to do: " + str(again["steps"]))
assert_eq(len([b for b in boxes() if b["name"] == "wei/base"]), 1)

# --force builds it again.
forced = catalog_build("base", force = True)
assert_true("Stage: build" in forced["steps"])
assert_eq(len([b for b in boxes() if b["name"] == "wei/base"]), 1)

# --- Refusals name the field --------------------------------------------------
r = api_request("POST", "/boxes/:create", body = {"catalog": {"name": "nosuch"}})
assert_eq(r["status"], 400)
assert_contains(str(r["json"]), "/catalog/name")
assert_contains(str(r["json"]), "wei/base")
r = api_request("POST", "/boxes/:create", body = {"catalog": {"name": "base", "version": "0"}})
assert_eq(r["status"], 400)
assert_contains(str(r["json"]), "/catalog/version")
r = api_request("POST", "/boxes/:create", body = {"catalog": {"name": "base"}, "upload": "x"})
assert_eq(r["status"], 400)
r = api_request("POST", "/boxes", body = {"name": "wei/mine"})
assert_eq(r["status"], 400)
assert_contains(str(r["json"]), "/name")
assert_contains(str(r["json"]), "wei/")

# --- up builds what is missing, once ------------------------------------------
for b in boxes():
    if b["name"] == "wei/base":
        box_remove(b["id"])
env = env_put([machine("web", box = "wei/base")])
e = env["name"]
first = up(e)
assert_true("Stage: build" in first["steps"], "the up built the box: " + str(first["steps"]))
assert_eq(len([b for b in boxes() if b["name"] == "wei/base"]), 1)
destroy(e)
second_env = env_put([machine("web", box = "wei/base")])
second = up(second_env["name"])
assert_true("Stage: build" not in second["steps"], "the second up did not build it again: " + str(second["steps"]))
destroy(second_env["name"])

# An unknown wei/ name is refused, naming the field and the names there are.
bad = env_put([machine("web", box = "wei/nosuch")], expect_fail = 400)
assert_contains(str(bad), "/machines/0/box")
assert_contains(str(bad), "wei/base")
