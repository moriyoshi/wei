describe("limits.bytes_per_second: a machine whose spec says `bytes_per_second` is held to that rate through the host, in each direction, by the proxy and by the transparent way out alike, and what a person types in its terminal still comes back at once while its downloads are held back.")
targets("podman", "host")
requires("incus", "egress")
load("lib/egress.star", "proxy_machine", "transparent_machine", "egress_ready", "machine_egress")

mirror = origin_start(name = "mirror.example.org", kind = "http")
allow = [{"host": "mirror.example.org", "ports": [80]}]
MIB = 1024 * 1024
env = env_put([
    proxy_machine("lab", allow = allow, bytes_per_second = MIB),
    transparent_machine("tr", allow = allow, bytes_per_second = MIB),
    proxy_machine("free", allow = allow),
])
e = env["name"]
up(e)
for n in ["lab", "tr", "free"]:
    egress_ready(e, n)

assert_eq(machine_egress(e, "lab")["bytes_per_second"], MIB)
assert_eq(machine_egress(e, "tr")["bytes_per_second"], MIB)
assert_true("bytes_per_second" not in machine_egress(e, "free"), "a machine with no limit says none: " + str(machine_egress(e, "free")))

def secs(x):
    return str(int(x * 10) / 10.0)

def stats(xs):
    s = sorted(xs)
    return {"n": len(s), "p50": s[len(s) // 2], "p90": s[int(len(s) * 0.9)], "max": s[-1]}

# A 6 MiB download at 1 MiB/s: the bucket holds a quarter second, so about 5.75 s, and not the second it takes with no limit.
size = 6 * MIB
t0 = now()
r = proxy_http(e, "lab", "http://mirror.example.org/bulk/%d" % size, timeout = 120)
took = now() - t0
assert_eq((r["status"], r["length"]), (200, size), str(r))
log("the proxy machine took %s s for %d bytes at %d bytes/s" % (secs(took), size, MIB))
assert_true(took > 4.0, "the machine's rate did not hold: %s s" % secs(took))

t0 = now()
r = proxy_http(e, "free", "http://mirror.example.org/bulk/%d" % size, timeout = 120)
free_took = now() - t0
assert_eq((r["status"], r["length"]), (200, size), str(r))
log("the machine with no limit took %s s" % secs(free_took))
assert_true(free_took < took, "a machine with no limit was as slow as one with: %s s against %s s" % (secs(free_took), secs(took)))

# The other direction: an upload is held back the same way.
t0 = now()
r = proxy_http(e, "lab", "http://mirror.example.org/echo", method = "POST", body_size = size, timeout = 120)
up_took = now() - t0
assert_eq(r["status"], 200, str(r))
log("the proxy machine took %s s to send %d bytes" % (secs(up_took), size))
assert_true(up_took > 4.0, "the rate did not hold on the way up: %s s" % secs(up_took))

# The transparent way out: the same rate for a program with no settings.
t0 = now()
r = direct_http(e, "tr", "mirror.example.org", 80, path = "/bulk/%d" % size, timeout = 120)
tr_took = now() - t0
assert_eq((r["status"], r["length"]), (200, size), str(r))
log("the transparent machine took %s s" % secs(tr_took))
assert_true(tr_took > 4.0, "the rate did not hold on the transparent way out: %s s" % secs(tr_took))

# What a person types in the machine's terminal does not feel the held-back transfers: they wait in the host, not in the guest
# agent's session, so the terminal's stream is not in their way.
idle = stats(terminal_echo(e, "lab", count = 60, gap_ms = 30))
log("idle:", idle)
jobs = [proxy_http(e, "lab", "http://mirror.example.org/bulk/%d" % (8 * MIB), timeout = 300, wait = False) for _ in range(3)]
sleep(1)
busy = stats(terminal_echo(e, "lab", count = 100, gap_ms = 30))
log("with three downloads held to the machine's rate:", busy)
assert_true(busy["p90"] < 150, "echo while the downloads were held back: " + str(busy))
assert_true(busy["max"] < 1000, "echo while the downloads were held back: " + str(busy))
for j in jobs:
    r = proxy_wait(j)
    assert_eq(r["status"], 200, str(r))
destroy(e)
