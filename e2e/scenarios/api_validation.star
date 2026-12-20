describe("The API refuses bad requests with a status and the JSON pointer of each fault, and never half-applies them.")
targets("fake", "host", "podman")

NAME = "e2e-" + RUN_ID + "-validation"
GOOD = {"project_path": "/tmp", "owner": {"uid": 1000, "gid": 1000}}

def put(body = None, raw = ""):
    return api_request("PUT", "/environments/" + NAME, body = body, raw_body = raw)

# An unknown field is an error, not something silently ignored.
r = put(dict(GOOD, machines = [{"name": "a", "box": "images:debian/13/cloud", "bogus": 1}]))
assert_eq(r["status"], 400)
assert_eq(r["json"]["metadata"]["fields"][0]["pointer"], "/machines/0/bogus")

# Every fault is reported at once.
r = put({"project_path": "relative", "owner": {"uid": 1000, "gid": 1000}, "machines": [{"name": "a"}]})
assert_eq(r["status"], 400)
pointers = sorted([f["pointer"] for f in r["json"]["metadata"]["fields"]])
assert_eq(pointers, ["/machines/0/box", "/project_path"])

# Not JSON at all.
r = put(raw = "{not json")
assert_eq(r["status"], 400)

# None of the above stored anything.
assert_eq(api_request("GET", "/environments/" + NAME)["status"], 404)

# Unknown things are 404 with the Incus error envelope; wrong methods are 405 and say which are allowed.
r = api_request("GET", "/environments/" + NAME)
assert_eq(r["json"]["type"], "error")
assert_eq(r["json"]["error_code"], 404)
r = api_request("PATCH", "/environments/" + NAME)
assert_eq(r["status"], 405)
assert_contains(r["headers"]["allow"], "PUT")
assert_eq(api_request("GET", "/no-such-path")["status"], 404)
assert_eq(api_request("DELETE", "/operations/no-such-operation")["status"], 404)

# The same through the typed builtins: failure is a value under expect_fail.
f = up(NAME, expect_fail = 404)
assert_eq(f["failed"], True)
