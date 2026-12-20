describe("A suspended container is frozen or stopped by Incus, resumes with its address and forwarded port, and stays reachable.")
targets("podman", "host")
requires("incus")

load("lib/spec.star", "machine", "shell", "forward", "http_server_script")

port = free_port()
env = env_put([machine("web", networks = [forward(8080, port, auto_correct = True)], provisioners = [
    shell("serve", http_server_script(8080, "hello-from-web")),
])])
e = env["name"]
up(e)
inst = status(e, "web")["instance"]

suspend(e, machines = ["web"])
assert_eq(status(e, "web")["state"], "saved")
assert_true(incus_query("/1.0/instances/" + inst)["status"] in ["Frozen", "Stopped"], "Incus holds the suspended container as frozen or stopped")

resume(e, machines = ["web"])
assert_eq(status(e, "web")["state"], "running")
guest_exec(e, "web", "true")
retry(lambda: http_get("http://127.0.0.1:%d/" % port, retries = 0), timeout = 60)
