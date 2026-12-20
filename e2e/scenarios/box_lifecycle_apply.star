describe("Box lifecycle, phase 2, in the fake: a changed answer of a box's parameter is applied as its `apply` says. `refuse` refuses the whole `up` naming the parameter, `none` only changes the file, `configure` runs the box's configure step, and `restart` leaves the application waiting: `up` without a terminal never restarts it and says `Restart pending`, `wei app status` and `wei status` say so, `wei app restart` and `up --restart-app` restart it, a halted machine is restarted by its next `up`, the machine's view has `lifecycle` and `parameters` (never the password), `:restart-app` refuses a machine that is not running naming /machine/lifecycle/launcher, `:reload` refuses restart_app, and the change log has the kind `lifecycle` with names only.")
targets("fake")
requires("daemon-control")

nowhere = temp_dir("nowhere")

ENTRY = """
name: applies
title: Applies
description: A service whose answers change later.
licence: MIT
upstream: https://example.org/
versions:
  - version: "1"
    default: true
type: container
base: images:debian/13/cloud
arch: [amd64, arm64]
egress:
  - deb.debian.org:80,443
build:
  - name: install
    run: |
      #!/bin/sh
      echo hi
lifecycle:
  launcher:
    unit: demo.service
    restart_timeout: 120
  ready:
    tcp: 5432
  data: /var/lib/demo
  hooks:
    first_start: { script: first-start.sh }
    configure: { script: configure.sh }
service:
  ports:
    - { guest: 5432, name: demo }
  credentials:
    files:
      password: "{{password}}"
  connection: "demo://{{host}}:{{port}}/"
parameters:
  - { name: zone, default: east, pattern: "^[a-z]{2,8}$" }
  - { name: level, default: info, pattern: "^[a-z]{2,8}$", apply: configure }
  - { name: workers, default: "2", pattern: "^[0-9]{1,3}$", apply: restart }
  - { name: note, default: "", pattern: "^[a-z ]{0,30}$", apply: none }
"""
catalog_team_put({
    "applies/entry.yaml": ENTRY,
    "applies/first-start.sh": "#!/bin/sh\necho first start\n",
    "applies/configure.sh": "#!/bin/sh\necho \"changed: $WEI_CHANGED\"\n",
})
daemon_restart()

entry = [x for x in catalog_list() if x["box"] == "catalog/applies"][0]
assert_eq([p["apply"] for p in entry["parameters"]], ["refuse", "refuse", "configure", "restart", "none"])
assert_eq(entry["lifecycle"]["hooks"], {"first_start": {"script": "first-start.sh"}, "configure": {"script": "configure.sh"}})

def vf(**kw):
    lines = "\n      ".join(['i.parameter "%s", "%s"' % (k, v) for k, v in kw.items()])
    return """
Vagrant.configure("2") do |config|
  config.vm.box = "images:debian/13/cloud"
  config.vm.define "db" do |m|
    m.vm.box = "catalog/applies"
    m.vm.provider :incus do |i|
      %s
    end
  end
  config.vm.define "plain" do |m|
  end
end
""" % lines

dir = temp_dir("lab")
write_file(dir + "/Vagrantfile", vf(zone = "east", level = "info", workers = "2", note = "hello"))
first = cli("up", cwd = dir)
# The configure step runs before the first start, once, with every answer.
assert_true(first["output"].find("Hook configure") >= 0 and first["output"].find("Hook configure") < first["output"].find("Hook first_start"), first["output"])
e = [x for x in envs() if x.get("project_path") == dir][0]["name"]

def db():
    return [m for m in env_get(e)["machines"] if m["name"] == "db"][0]
def pend():
    return [p["name"] for p in (db().get("lifecycle") or {}).get("pending", [])]

lc = db()["lifecycle"]
assert_true(lc["supported"], str(lc))
assert_eq(lc["phase"], "idle")
assert_eq(lc["launcher"]["kind"], "unit")
assert_eq(lc["launcher"]["restart_timeout"], 120)
assert_eq(pend(), [])
# The parameters the machine has, in the box's order, with what a change needs; the service's password is not among them.
ps = db()["parameters"]
assert_eq([p["name"] for p in ps], ["zone", "level", "workers", "note"])
assert_eq([p["apply"] for p in ps], ["refuse", "configure", "restart", "none"])
assert_eq([p["value"] for p in ps], ["east", "info", "2", "hello"])
assert_not_contains(json.encode(ps), "password")

# --- refuse: the whole `up` is refused, naming the parameter, and nothing else was applied --------------------------------------------------------
write_file(dir + "/Vagrantfile", vf(zone = "west", level = "debug", workers = "2", note = "hello"))
bad = cli("up", cwd = dir, check = False)
assert_true(bad["code"] != 0, "a refused answer was taken")
assert_contains(bad["output"], "parameters/zone")
assert_not_contains(bad["output"], "parameters/level")
assert_eq([p["value"] for p in db()["parameters"]], ["east", "info", "2", "hello"])

# --- none and configure: the files change, the configure step runs for the configure answer only, nothing is pending -------------------------------
write_file(dir + "/Vagrantfile", vf(zone = "east", level = "debug", workers = "2", note = "bye"))
up = cli("up", cwd = dir)
assert_contains(up["output"], "Hook configure (configure.sh) for: level")
assert_not_contains(up["output"], "Restart pending")
assert_not_contains(up["output"], "Restart the application on")
assert_eq([p["value"] for p in db()["parameters"]], ["east", "debug", "2", "bye"])
retry(lambda: assert_eq(guest_file(e, "db", "/mnt/volumes/db-parameters/level")["content"], "debug"), timeout = 60)
assert_eq(pend(), [])

# --- restart: applied to the files and the configure step, the application is left waiting; no terminal, exit 0 ------------------------------------
write_file(dir + "/Vagrantfile", vf(zone = "east", level = "debug", workers = "8", note = "bye"))
up = cli("up", cwd = dir)
assert_contains(up["output"], "Hook configure (configure.sh) for: workers")
assert_contains(up["output"], "Restart pending")
assert_contains(up["output"], "workers")
assert_not_contains(up["output"], "Restart the application on")
assert_eq(pend(), ["workers"])
assert_contains(cli("status", cwd = dir)["output"], "restart pending")
assert_contains(cli("app", "status", cwd = dir)["output"], "restart pending for workers")
# the same Vagrantfile again: nothing changed, still pending, the same line
again = cli("up", cwd = dir)
assert_contains(again["output"], "Restart pending")
assert_not_contains(again["output"], "Hook configure")

# --- the operation restarts it ---------------------------------------------------------------------------------------------------------------
r = cli("app", "restart", "db", cwd = dir)
assert_contains(r["output"], "Restarting the application")
assert_eq(pend(), [])
assert_contains(cli("app", "status", cwd = dir)["output"], "up to date")

# --- `up --restart-app` restarts what waits, without a question; --no-restart-app leaves it ------------------------------------------------------
write_file(dir + "/Vagrantfile", vf(zone = "east", level = "debug", workers = "9", note = "bye"))
up = cli("up", "--restart-app", cwd = dir)
assert_not_contains(up["output"], "Restart pending")
assert_eq(pend(), [])
write_file(dir + "/Vagrantfile", vf(zone = "east", level = "debug", workers = "10", note = "bye"))
up = cli("up", "--no-restart-app", cwd = dir)
assert_contains(up["output"], "Restart pending")
assert_eq(pend(), ["workers"])

# --- a halted machine is configured and restarted at its next `up`, without a question -----------------------------------------------------------
cli("halt", "db", cwd = dir)
assert_eq(db()["state"], "poweroff")
write_file(dir + "/Vagrantfile", vf(zone = "east", level = "debug", workers = "11", note = "bye"))
up = cli("up", cwd = dir)
assert_contains(up["output"], "Restarting the application")
assert_not_contains(up["output"], "Restart pending")
assert_eq(pend(), [])
assert_eq(db()["parameters"][2]["value"], "11")

# --- the API: a restart is refused for a machine that is not running or has no application; reload refuses restart_app --------------------------
base = "/environments/%s/machines/" % e
nope = api_request("POST", base + "plain/:restart-app")
assert_eq(nope["status"], 409)
assert_contains(json.encode(nope["json"]), "/machine/lifecycle/launcher")
cli("halt", "db", cwd = dir)
stopped = api_request("POST", base + "db/:restart-app")
assert_eq(stopped["status"], 409)
assert_contains(json.encode(stopped["json"]), "not running")
assert_contains(json.encode(stopped["json"]), "/machine/lifecycle/launcher")
rl = api_request("POST", "/environments/%s/:reload" % e, {"restart_app": True})
assert_eq(rl["status"], 400)
assert_contains(json.encode(rl["json"]), "/restart_app")
assert_eq(api_request("POST", "/environments/%s/:up" % e, {"restart_app": "yes"})["status"], 400)
assert_eq(api_request("POST", base + "db/:restart-app", {"unknown": 1})["status"], 400)

# --- the change log: kind `lifecycle`, names only ----------------------------------------------------------------------------------------------
log_ = api_request("GET", "/changes?environment=%s&kind=lifecycle&limit=100" % e)
assert_eq(log_["status"], 200, str(log_))
entries = log_["json"]["metadata"]["entries"]
actions = [x["action"] for x in entries]
for a in ["configure", "pending", "restart"]:
    assert_true(a in actions, "no %s in %s" % (a, actions))
assert_true(all([x["kind"] == "lifecycle" for x in entries]))
text = json.encode(entries)
for value in ["debug", "bye", "hello"]:
    assert_not_contains(text, '"%s"' % value, "a value is in the change log")
assert_eq(api_request("GET", "/changes?kind=nonsense")["status"], 400)
assert_contains(cli("changes", "--kind", "lifecycle", cwd = dir)["output"], "lifecycle")
cli("destroy", "-f", cwd = dir)
