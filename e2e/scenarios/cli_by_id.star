describe("The command line reaches machines that the daemon already knows by the IDs of global-status, with no Vagrantfile and no Ruby: up, halt, snapshots, destroy.")
targets("fake", "host")

load("lib/spec.star", "machine", "shell")

env = env_put([
    machine("web", provisioners = [shell("hello", "echo hello-from-cli-scenario")]),
    machine("db"),
])
e = env["name"]
up(e)  # global-status lists machines that exist
halt(e, machines = ["web"])
nowhere = temp_dir("nowhere")  # a folder without a Vagrantfile

def ids():
    """Machine name -> ID of this environment's machines, from the machine-readable global-status."""
    ident, name, home = {}, {}, {}
    for line in cli("global-status", "--machine-readable", cwd = nowhere)["output"].split("\n"):
        f = line.split(",")
        if len(f) < 5 or f[2] != "metadata":
            continue
        for key, into in (("machine-id-", ident), ("machine-name-", name), ("machine-home-", home)):
            if f[3].startswith(key):
                into[f[3][len(key):]] = f[4]
    return {name[n]: ident[n] for n in ident if home.get(n) == env["project"]}

by_name = ids()
assert_eq(sorted(by_name.keys()), ["db", "web"], "global-status lists both machines of the environment")

assert_eq(status(e, "web")["state"], "poweroff")
out = cli("up", by_name["web"], cwd = nowhere)["output"]
assert_contains(out, "==> web:")
assert_eq(status(e, "web")["state"], "running")
assert_eq(status(e, "db")["state"], "running", "only the named machine was touched")

assert_contains(cli("global-status", cwd = nowhere)["output"], "running")
assert_eq(cli("status", by_name["web"], cwd = nowhere)["code"], 0)

cli("halt", by_name["web"], cwd = nowhere)
assert_eq(status(e, "web")["state"], "poweroff")
assert_eq(status(e, "db")["state"], "running", "halt of one machine left the other alone")
# the provisioner ran once at the first up, and a plain up does not run it again
again = cli("up", by_name["web"], cwd = nowhere)["output"]
assert_true("hello-from-cli-scenario" not in again, "run: once did not run again")
assert_eq(status(e, "web")["state"], "running")
# provision --provision-with runs it on demand
forced = cli("provision", "--provision-with", "hello", by_name["web"], cwd = nowhere)["output"]
assert_contains(forced, "hello-from-cli-scenario")

cli("snapshot", "save", by_name["web"], "first", cwd = nowhere)
assert_contains(cli("snapshot", "list", by_name["web"], cwd = nowhere)["output"], "first")
cli("snapshot", "restore", by_name["web"], "first", cwd = nowhere)
cli("snapshot", "delete", by_name["web"], "first", cwd = nowhere)

# destroy asks, and without a terminal it refuses unless forced
r = cli("destroy", by_name["web"], cwd = nowhere, check = False)
assert_eq(r["code"], 1)
assert_contains(r["output"], "-f")
assert_eq(status(e, "web")["state"], "running", "a refused destroy changed nothing")
cli("destroy", "-f", by_name["web"], cwd = nowhere)
assert_eq(status(e, "web")["state"], "not_created")

# a mistake in the command line is a message and exit status 1, not a crash
bad = cli("up", "zzzzzzz", cwd = nowhere, check = False)
assert_eq(bad["code"], 1)
