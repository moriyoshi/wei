describe("Provisioners run according to their run policy, get their environment, run as the right user, and file provisioners unpack uploads.")
targets("podman", "host")
requires("incus")

load("lib/spec.star", "machine", "shell", "file_prov", "counter_script", "prov")
load("lib/guest.star", "count_runs")

files = upload(files = {"conf/app.conf": "setting=1\n", "README": "uploaded\n"})
env = env_put([machine("m", provisioners = [
    shell("count-once", counter_script("once"), run = "once"),
    shell("count-always", counter_script("always"), run = "always"),
    shell("count-never", counter_script("never"), run = "never"),
    shell("env", "#!/bin/sh\necho \"greeting=$GREETING\"\n", env = {"GREETING": "hello world"}),
    # A file provisioner writes as the SSH user, as Vagrant's does.
    file_prov("files", files["id"], "/home/vagrant/e2e-files"),
])])
e = env["name"]
r = up(e)

assert_eq(count_runs(e, "m", "once"), 1)
assert_eq(count_runs(e, "m", "always"), 1)
assert_eq(count_runs(e, "m", "never"), 0)
assert_contains(op_output(r, machine = "m", provisioner = "env"), "greeting=hello world")
assert_eq(guest_exec(e, "m", "cat /home/vagrant/e2e-files/conf/app.conf /home/vagrant/e2e-files/README")["output"], "setting=1\nuploaded\n")

for name in ["count-once", "count-always", "env", "files"]:
    p = prov(e, "m", name)
    assert_true(p != None, name + " has a record")
    assert_eq(p["status"], "succeeded", name)
    assert_true(len(p["operation"]) > 0, name + " names the operation that ran it")
    if name != "files":
        assert_true(p.get("exit_code") != None, name + " records its exit code")
never = prov(e, "m", "count-never")
assert_true(never == None or never["status"] != "succeeded", "a run:never provisioner never reports success")
