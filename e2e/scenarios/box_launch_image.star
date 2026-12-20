describe("A machine launched from a box is made from the image that box has (its id is the start of the instance's base image), also for a box named after an image server; if the box is gone when a failed first start is repeated, up says which box is missing instead of using another image.")
targets("host", "podman")
requires("incus")

load("lib/spec.star", "DEBIAN", "a_box", "forward")

ours = [b for b in boxes() if b["name"] == DEBIAN and b["type"] == "container"] == []
box = a_box()

def base_image(e):
    return incus_query("/1.0/instances/" + status(e, e)["instance"])["config"]["volatile.base_image"]

r = box_launch(box["id"], label = "image")
e = r["environment"]
assert_true(base_image(e).startswith(box["id"]), "the instance was made from the image of box %s, not %s" % (box["id"], base_image(e)))
assert_eq(status(e, e)["box"], box["name"], "the machine still names the box, not an image")
destroy(e)

if not ours:
    log("the box %s was there before the scenario, so it is not removed here: the missing-box part is skipped" % DEBIAN)
else:
    # A launch whose first start fails keeps its environment (the port is taken by another machine).
    port = free_port()
    holder = box_launch(box["id"], label = "holder", forwarded_ports = [forward(8080, port)])["environment"]
    failed = box_launch(box["id"], label = "blocked", forwarded_ports = [forward(8080, port)], expect_fail = True)
    e = failed["environment"]
    assert_eq(status(e, e)["state"], "not_created", "the machine was never made")
    destroy(holder)

    # The box goes; repeating up names it.
    box_remove(box["id"])
    again = up(e, expect_fail = True)
    assert_contains(again["error"], box["name"], "the error names the box")
    assert_contains(again["error"], "removed")
    assert_eq(status(e, e)["state"], "not_created", "no machine was made from some other image")

    # The box added again is the same image, with the same id: up goes through.
    back = box_add(DEBIAN)
    box = a_box()
    up(e)
    assert_true(base_image(e).startswith(box["id"]))
    destroy(e)
    env_get(e, expect_fail = 404)
