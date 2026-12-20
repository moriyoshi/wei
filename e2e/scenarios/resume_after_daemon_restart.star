describe("A machine suspended before a daemon restart is still saved after it, and resumes; a running machine's forwarded port still works.")
targets("podman", "host")
requires("incus", "daemon-control")

load("lib/spec.star", "machine", "shell", "forward", "http_server_script")

port = free_port()
env = env_put([machine("web", networks = [forward(8080, port, auto_correct = True)], provisioners = [
    shell("serve", http_server_script(8080, "hello-from-web")),
])])
e = env["name"]
up(e)
suspend(e, machines = ["web"])

before = daemon_pid()
daemon_restart()
assert_ne(daemon_pid(), before, "the daemon was restarted")
assert_eq(status(e, "web")["state"], "saved", "the suspended machine is still saved")

resume(e, machines = ["web"])
assert_eq(status(e, "web")["state"], "running")
guest_exec(e, "web", "true")
assert_contains(http_get("http://127.0.0.1:%d/" % port)["body"], "hello-from-web", "the forwarded port works after the restart")
