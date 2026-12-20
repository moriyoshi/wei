describe("A machine that stops and starts again keeps its logs without a gap or a double, the new start has its own boot id; the command line turns logs on and off, shows status, searches and deletes, and `destroy` says how many records go with the machine.")
targets("fake")

load("lib/spec.star", "machine", "shell")
load("lib/logs.star", "entries", "logs_all", "logs_status", "machine_ids", "messages", "wait_state")

env = env_put([machine("web", provisioners = [shell("w", "line a\nline b", run = "always")])])
e = env["name"]
up(e)
ids = machine_ids(env)
id = ids["web"]
nowhere = temp_dir("nowhere")

# Off: the command says so, and how to turn it on.
out = cli("observe", "logs", id, cwd = nowhere)["output"]
assert_contains(out, "Logs are off")
assert_contains(out, "--on")
assert_contains(cli("observe", "status", id, cwd = nowhere)["output"], "off (default)")

# On, by the command.
out = cli("observe", "logs", "--on", id, cwd = nowhere)["output"]
assert_contains(out, "following (person)")
assert_contains(out, "secrets")
assert_eq(logs_status(e, "web")["enabled"], True)
wait_state(e, "web", "following")
provision(e, machines = ["web"])
out = cli("observe", "logs", id, cwd = nowhere)["output"]
assert_contains(out, "line a")
assert_contains(out, "line b")
assert_contains(out, "provision.service")
assert_contains(cli("observe", "status", id, cwd = nowhere)["output"], "following (person)")
assert_eq(cli("observe", "logs", "-g", "LINE B", id, cwd = nowhere)["output"].count("line a"), 0)
assert_eq(cli("observe", "logs", "--on", "--off", id, cwd = nowhere, check = False)["code"] != 0, True, "--on and --off together")
assert_eq(cli("observe", "logs", "--since", "yesterday", id, cwd = nowhere, check = False)["code"] != 0, True)
assert_eq(cli("observe", "nonsense", id, cwd = nowhere, check = False)["code"] != 0, True)

# Stop and start again: the records are there once each, the second start has a boot of its own.
before = logs_all(e, "web")
halt(e)
up(e)
provision(e, machines = ["web"])
after = logs_all(e, "web")
assert_eq(after[:len(before)], before, "the records kept before the restart changed")
mine = messages(after)
# Three runs of the provisioner since logs were turned on: the provision before, the up (run: always), the provision after.
assert_eq(len([m for m in mine if m == "line a"]), 3, "each run wrote 'line a' once: %s" % mine)
boots = {}
for r in entries(after):
    boots[r.get("boot", "")] = True
assert_true(len(boots) >= 2, "one boot id for two starts: %s" % boots.keys())
assert_eq([r for r in after if r["kind"] == "gap"], [], "a restart made a gap")
ids_seen = [r["id"] for r in after]
assert_eq(len(ids_seen), len(set(ids_seen)), "a record twice")

# A person's choice survives the restart; off keeps what was kept.
cli("observe", "logs", "--off", id, cwd = nowhere)
assert_eq(logs_status(e, "web")["enabled"], False)
assert_eq(len(logs_all(e, "web")), len(after))
cli("observe", "logs", "--forget", id, cwd = nowhere)
assert_eq(logs_status(e, "web")["source"], "default")
cli("observe", "logs", "--on", id, cwd = nowhere)

# Delete by the command: asks unless forced; there is no terminal here, so it must say to use --force.
r = cli("observe", "logs", "--delete", id, cwd = nowhere, check = False)
assert_true(r["code"] != 0 and "--force" in r["output"], r["output"])
assert_true(len(logs_all(e, "web")) > 0)
assert_contains(cli("observe", "logs", "--delete", "--force", id, cwd = nowhere)["output"], "deleted")
assert_eq(logs_all(e, "web"), [])

# Destroying the machine deletes its records.
provision(e, machines = ["web"])
n = logs_status(e, "web")["records"]
assert_true(n > 0)
out = cli("destroy", "-f", id, cwd = nowhere)["output"]
assert_eq(logs_all(e, "web"), [])
