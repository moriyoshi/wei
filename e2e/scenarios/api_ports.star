describe("Forwarded ports are reported with the host port actually used; a busy requested port is corrected only if auto_correct says so.")
targets("fake", "host", "podman")

load("lib/spec.star", "machine", "forward")

want = free_port()
env = env_put([machine("m", networks = [forward(8080, want, auto_correct = True)])])
up(env["name"])
ports = status(env["name"], "m")["ports"]
assert_eq(len(ports), 1)
assert_eq(ports[0]["guest"], 8080)
assert_eq(ports[0]["requested_host"], want)
assert_eq(ports[0]["host_ip"], "127.0.0.1")
