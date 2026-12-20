describe("A client with a trusted Incus certificate drives the provisioning API through incusd's /os/wei/1.0: lifecycle, live events and a terminal.")
targets("podman", "host")
requires("incus", "osapi")   # the host target needs the API on already; podman resets to switch it on

load("lib/spec.star", "machine", "shell")
load("lib/https.star", "trusted_client")

remote = trusted_client("remote")
assert_true(server(client = remote)["host"]["incus_ready"], "the daemon answers through incusd")

env = env_put([machine("m", provisioners = [
    shell("slow", "#!/bin/sh\necho first\nsleep 4\necho second\nsleep 4\necho third\n"),
])], client = remote)
e = env["name"]
r = up(e, client = remote)

# Events reach the client while the operation runs, not all at the end: the proxy must not buffer them.
at = {}
for ev in r["events"]:
    if ev["kind"] == "output":
        for word in ["first", "second", "third"]:
            if word in ev["text"] and word not in at:
                at[word] = ev["at_ms"]
done_at = [ev["at_ms"] for ev in r["events"] if ev["kind"] == "done"][0]
assert_true(done_at - at["first"] >= 6000, "the first line arrived %dms before the end, not together with it" % (done_at - at["first"]))
assert_true(at["second"] - at["first"] >= 3000, "lines arrive when they are written")

t = terminal(e, "m", [("send", "echo VIA-PROXY-$((6*7))\n"), ("expect", "VIA-PROXY-42"), ("send", "exit 0\n"), ("eof",)], client = remote)
assert_eq(t["exit_code"], 0)
assert_eq(status(e, "m", client = remote)["state"], "running")
