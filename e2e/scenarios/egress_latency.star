describe("A big download through the proxy shares the guest agent's one session with the terminal: what a person types in the machine's terminal still comes back at once while the download runs (numbers in the log).")
targets("podman", "host")
requires("incus", "egress")
load("lib/egress.star", "proxy_machine", "egress_ready")

mirror = origin_start(name = "mirror.example.org", kind = "http")
env = env_put([proxy_machine("lab", allow = [{"host": "mirror.example.org", "ports": [80]}])])
e = env["name"]
up(e)
egress_ready(e, "lab")

def stats(xs):
    s = sorted(xs)
    return {"n": len(s), "p50": s[len(s) // 2], "p90": s[int(len(s) * 0.9)], "max": s[-1]}

idle = stats(terminal_echo(e, "lab", count = 60, gap_ms = 30))
log("idle:", idle)

size = 1024 * 1024 * 1024
jobs = [proxy_http(e, "lab", "http://mirror.example.org/bulk/%d" % size, timeout = 300, wait = False) for _ in range(3)]
sleep(1)
busy = stats(terminal_echo(e, "lab", count = 100, gap_ms = 30))
log("with three 1 GiB downloads through the proxy:", busy)
for j in jobs:
    r = proxy_wait(j)
    assert_eq(r["status"], 200, str(r))

# A person typing must not feel the download: the echo stays well under what the eye notices as a delay.
assert_true(busy["p90"] < 150, "echo during the download: " + str(busy))
assert_true(busy["max"] < 1000, "echo during the download: " + str(busy))
destroy(e)
