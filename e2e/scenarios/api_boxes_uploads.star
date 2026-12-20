describe("An upload returns its id and size; the box list is readable; an unknown box is refused.")
targets("fake", "host", "podman")

up_ = upload(files = {"a.txt": "hello\n", "b/c.txt": "world\n"})
assert_eq(len(up_["id"]), 64)
assert_true(up_["size"] > 0)

before = [b["id"] for b in boxes()]
assert_true(type(before) == "list")
box_remove("0123456789ab", expect_fail = 404)
