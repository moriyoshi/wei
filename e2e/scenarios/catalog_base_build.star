describe("The catalog's base box is built on a real Incus: a temporary machine with no way out but the proxy, limited to the package mirror, installs the SSH server, the box is published and the temporary machine is gone; a machine made from it has sshd running; a second up does not build again and nothing of the build is left behind.")
targets("podman", "host")
requires("incus", "egress", "internet")

load("lib/spec.star", "machine")

# The package mirror of the recipe's egress list, as the one origin the build may reach: it passes the bytes to the real one.
mirror = origin_start(name = "deb.debian.org", kind = "forward", port = 80, extra = "deb.debian.org:80")

# Nothing is built yet.
base = [x for x in catalog_list() if x["name"] == "base"][0]
assert_true(not base["boxes"][0]["built"])
assert_true(not [b for b in boxes() if b["name"] == "wei/base"])

op = catalog_build("base", wait = False)
done = op_wait(op, timeout = 1500)
assert_eq(done["status"], "succeeded", "the build: " + str(done.get("error", "")) + "\n" + done["output"][-3000:])
stages = [s for s in done["steps"] if s.startswith("Stage: ")]
assert_eq(stages, ["Stage: resolve", "Stage: launch", "Stage: isolate", "Stage: build", "Stage: stop", "Stage: publish", "Stage: cleanup"])
assert_contains(done["output"], "base: done")

# The build reached the mirror and nothing else (the seam reaches nothing but the origin).
assert_true(len(origin_requests(mirror)) > 0, "the packages came through the proxy")

built = [b for b in boxes() if b["name"] == "wei/base" and b["type"] == "container"]
assert_eq(len(built), 1)
assert_eq(built[0]["catalog"]["entry"], "base")
base = [x for x in catalog_list(check_base = True) if x["name"] == "base"][0]
assert_true(base["boxes"][0]["built"])
assert_true(not base["boxes"][0]["outdated"], str(base["boxes"][0]))

# The temporary machine is gone (the harness's own leak check at the end also looks), and its rules.
left_over = sh("incus list --format csv -c n | grep -c '^provision-catalog-' || true")["output"].strip()
assert_eq(left_over, "0", "the build machine is still there")
left_over = sh("incus image alias list --format csv | grep -c 'provision-catalog-new' || true")["output"].strip()
assert_eq(left_over, "0", "the temporary alias is still there")

# A machine made from the box has an SSH server, with host keys of its own.
env = env_put([machine("web", box = "wei/base")])
e = env["name"]
first = up(e)
assert_true("Stage: build" not in first["steps"], "the box was built already: " + str(first["steps"]))
out = guest_exec(e, "web", "systemctl is-active ssh; ls /etc/ssh/ssh_host_*_key.pub | wc -l; ss -ltn | grep -c ':22 '")["output"].split()
assert_eq(out[0], "active", str(out))
assert_true(int(out[1]) >= 1, "host keys: " + str(out))
assert_true(int(out[2]) >= 1, "port 22 listens: " + str(out))
# Nothing of the build is left in the box: no proxy settings, no package lists.
left = guest_exec(e, "web", "grep -rl 'wei-egress' /etc 2>/dev/null | wc -l; ls /var/lib/apt/lists | grep -c Packages || true")["output"].split()
assert_eq(left[0], "0", "the build's proxy settings are left in the box: " + str(left))
assert_eq(left[1], "0", "the package lists are left in the box: " + str(left))
destroy(e)

# A second build is a no-op, and an up of a machine whose box is built does not build.
before = len(origin_requests(mirror))
again = catalog_build("base")
assert_eq([s for s in again["steps"] if s.startswith("Stage: ")], ["Stage: resolve"])
e2 = env_put([machine("web2", box = "wei/base")])
second = up(e2["name"])
assert_true("Stage: build" not in second["steps"])
assert_eq(len(origin_requests(mirror)), before, "nothing was downloaded again")
destroy(e2["name"])
