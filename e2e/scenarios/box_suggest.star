describe("A box suggests plugins and turns nothing on: they are chosen when the box is added (or changed later), listed with the box, each refusal names /suggested_plugins/N (a plugin nobody ships, a name listed twice, too many), a person's change replaces the list and an empty one says none, a box added again with force and no list keeps the list it had, removing the box forgets it, and a launch from a box that suggests a plugin is unchanged by it: it turns on only what the launch request itself carries, with the manifest hash that was read.")
targets("fake")
load("lib/plugin.star", "ppath")

NAME = "team/suggests"
r = api_request("GET", "/plugins/shipped")
assert_eq(r["status"], 200, str(r))
shipped = {x["name"]: x for x in r["json"]["metadata"]}
assert_contains(shipped.keys(), "probe")
hash = shipped["probe"]["manifest"]["hash"]

def listed():
    for b in boxes():
        if b["name"] == NAME:
            return b
    return None

# ---- refusals name the field, and a refused add makes nothing ----
def refused(body, pointer):
    r = api_request("POST", "/boxes", body = dict(body, name = NAME))
    assert_eq(r["status"], 400, str(r))
    assert_contains(str(r), pointer, "the refusal names the field")
    assert_eq(listed(), None, "a refused add made a box")

refused({"suggested_plugins": ["probe", "nothing"]}, "/suggested_plugins/1")
refused({"suggested_plugins": ["probe", "probe"]}, "/suggested_plugins/1")
refused({"suggested_plugins": ["Not A Plugin"]}, "/suggested_plugins/0")
refused({"suggested_plugins": ["a", "b", "c", "d", "e", "f", "g", "h", "i"]}, "/suggested_plugins")

# ---- added with a suggestion ----
box_add(NAME, suggested_plugins = ["probe"])
b = listed()
assert_eq(b["suggested_plugins"], ["probe"], str(b))

# ---- a launch from it turns nothing on: only what the launch carries ----
r = box_launch(b["id"])
e = r["environment"]
assert_eq(r["status"], "succeeded", str(r))
p = api_request("GET", ppath(e, "probe"))
assert_eq(p["status"], 200, str(p))
assert_eq(p["json"]["metadata"]["enabled"], False, "a suggestion turned a plugin on")
destroy(e)
r = box_launch(b["id"], plugins = [{"name": "probe", "accept": hash}])
assert_eq(r["status"], "succeeded", str(r))
assert_eq(api_request("GET", ppath(r["environment"], "probe"))["json"]["metadata"]["enabled"], True)
e2 = r["environment"]
destroy(e2)
env_delete(e2)

# ---- a person changes it ----
r = api_request("PUT", "/boxes/" + b["id"] + "/suggested-plugins", body = {"suggested_plugins": ["probe", "probe"]})
assert_eq(r["status"], 400, str(r))
assert_contains(str(r), "/suggested_plugins/1")
r = api_request("PUT", "/boxes/" + b["id"] + "/suggested-plugins", body = {"suggested_plugins": []})
assert_eq(r["status"], 200, str(r))
assert_eq(listed().get("suggested_plugins", []), [], "an empty list says none")
r = api_request("PUT", "/boxes/" + b["id"] + "/suggested-plugins", body = {"suggested_plugins": ["probe"]})
assert_eq(r["json"]["metadata"]["suggested_plugins"], ["probe"], str(r))
assert_eq(api_request("PUT", "/boxes/0123456789ab/suggested-plugins", body = {"suggested_plugins": []})["status"], 404)

# ---- added again with force and no list: the list stays ----
box_add(NAME, force = True)
assert_eq(listed()["suggested_plugins"], ["probe"], "a force add with no list lost the suggestions")

# ---- removing the box forgets what it suggested ----
box_remove(listed()["id"])
box_add(NAME)
assert_eq(listed().get("suggested_plugins", []), [], "the removed box's suggestions came back")
