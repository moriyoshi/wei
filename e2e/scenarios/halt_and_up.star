describe("Halt stops the machines and closes their forwarded ports; up starts them again with provisioners not rerun and ports back.")
targets("podman", "host")
requires("incus")

load("lib/spec.star", "machine", "shell", "forward", "http_server_script", "counter_script")
load("lib/guest.star", "count_runs")

port = free_port()
env = env_put([machine("web", networks = [forward(8080, port, auto_correct = True)], provisioners = [
    shell("serve", http_server_script(8080, "hello-from-web")),
    shell("count-once", counter_script("once")),
])])
e = env["name"]
up(e)
inst = status(e, "web")["instance"]

halt(e)
assert_eq(status(e, "web")["state"], "poweroff")
assert_eq(incus_query("/1.0/instances/" + inst)["status"], "Stopped")
assert_eq(port_listening(port), False, "the forwarded port is closed on a halted machine")

up(e)
assert_eq(status(e, "web")["state"], "running")
assert_eq(count_runs(e, "web", "once"), 1, "run:once did not run again")
retry(lambda: assert_contains(http_get("http://127.0.0.1:%d/" % port, retries = 0)["body"], "hello-from-web"), timeout = 60)
