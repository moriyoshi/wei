describe("A terminal cannot be opened on a machine that does not run, and ssh-config is refused for it.")
targets("fake", "host", "podman")

load("lib/spec.star", "machine")

env = env_put([machine("m")])
terminal(env["name"], "m", [("eof",)], expect_fail = 409)
ssh_config(env["name"], "m", expect_fail = 409)
terminal(env["name"], "nosuch", [("eof",)], expect_fail = 404)
