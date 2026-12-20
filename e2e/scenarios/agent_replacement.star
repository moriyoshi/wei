describe("An agent file in the guest that differs from the daemon's is replaced by the next up, byte for byte, at /usr/local/lib/wei/wei-agent.")
targets("podman", "host")
requires("incus")

load("lib/spec.star", "machine")

AGENT = "/usr/local/lib/wei/wei-agent"

env = env_put([machine("m")])
e = env["name"]
up(e)
assert_true(status(e, "m")["agent"]["current"])
good = guest_exec(e, "m", "sha256sum " + AGENT)["output"].split(" ")[0]
assert_eq(len(good), 64)

# Replace it with something else that is executable.
# The running agent keeps its file busy: replace by renaming, as an upgrade would.
guest_exec(e, "m", "printf '#!/bin/sh\\nexit 0\\n' > " + AGENT + ".new && chmod 755 " + AGENT + ".new && mv " + AGENT + ".new " + AGENT)
assert_ne(guest_exec(e, "m", "sha256sum " + AGENT)["output"].split(" ")[0], good)

up(e)
assert_true(status(e, "m")["agent"]["current"], "the next up put the agent back")
assert_eq(guest_exec(e, "m", "sha256sum " + AGENT)["output"].split(" ")[0], good, "byte for byte the daemon's own")
