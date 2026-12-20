describe("A forwarded port answers on 127.0.0.1 at the host port asked for, and the machine reports it.")
targets("podman", "host")
requires("incus")

load("lib/spec.star", "machine", "shell", "forward", "http_server_script")

port = free_port()
env = env_put([machine("web", networks = [forward(8080, port, auto_correct = True)], provisioners = [
    shell("serve", http_server_script(8080, "hello-from-web")),
])])
e = env["name"]
up(e)

ports = [p for p in status(e, "web")["ports"] if p["guest"] == 8080]
assert_eq(len(ports), 1, "the 8080 mapping is reported")
assert_eq(ports[0]["host_ip"], "127.0.0.1")
assert_eq(ports[0]["host"], port, "the port that was free is used as it is")
assert_eq(ports[0]["corrected"], False)
assert_contains(http_get("http://127.0.0.1:%d/" % port)["body"], "hello-from-web")
