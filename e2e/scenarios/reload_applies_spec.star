describe("A changed spec is pending until reload, which applies cpu and memory limits to the instance and keeps the machine and its forwarded port working.")
targets("podman", "host")
requires("incus")

load("lib/spec.star", "machine", "shell", "forward", "http_server_script")

port = free_port()
web = machine("web", networks = [forward(8080, port, auto_correct = True)], provisioners = [
    shell("serve", http_server_script(8080, "hello-from-web")),
])
env = env_put([web])
e = env["name"]
up(e)

web["cpus"] = 2
web["memory_mib"] = 768
env_put([web], update = env)    # the same environment, a new spec
assert_true(status(e, "web")["spec_pending"], "spec_pending after changing cpus and memory")

reload(e, machines = ["web"])
m = status(e, "web")
assert_eq(m["state"], "running")
assert_eq(m["spec_pending"], False)
assert_eq(incus("config", "get", m["instance"], "limits.cpu")["output"].strip(), "2")
assert_eq(incus("config", "get", m["instance"], "limits.memory")["output"].strip(), "768MiB")
retry(lambda: assert_contains(http_get("http://127.0.0.1:%d/" % port, retries = 0)["body"], "hello-from-web"), timeout = 60)
