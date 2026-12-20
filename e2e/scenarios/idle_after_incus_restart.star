describe("After incusd restarts, the daemon reopens its event stream, reads the instance list once, then stays idle: few requests and no CPU, and a change made in Incus still shows up within seconds, through an event.")
targets("podman", "host")
requires("incus", "daemon-control")

load("lib/spec.star", "machine")
load("lib/idle.star", "assert_idle")

env = env_put([machine("m")])
e = env["name"]
up(e)
inst = status(e, "m")["instance"]
before = daemon_pid()

res = sh("systemctl restart incus </dev/null", timeout = 180)
log("systemctl restart incus: " + res["output"].strip())
retry(lambda: incus("info")["output"], timeout = 120, every = 2)
wait_ready(timeout = 120)
assert_eq(daemon_pid(), before, "the daemon itself was not restarted")
retry(lambda: assert_eq(status(e, "m")["state"], "running"), timeout = 60)

# Give the daemon its reconnect (a few seconds), then it must be quiet.
sleep(10)
assert_idle("after incusd restarted")

# A change made in Incus shows up at once: the stream is open again. The daemon's own timer is 30 s, so a
# change seen sooner than that came through an event.
t0 = now()
incus("stop", inst, "--force")
wait_state(e, "m", "poweroff", timeout = 12)
seen = now() - t0
log("a stop made in Incus was seen after %d ms" % int(seen * 1000))
assert_true(seen < 12, "the change took %d ms: the event stream is not working" % int(seen * 1000))
incus("start", inst)
wait_state(e, "m", "running", timeout = 12)
assert_idle("after the change")
