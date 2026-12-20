describe("Parameters of a catalog service (phase 1 of box parameters): the entry declares them, the catalog says so, a required one with no answer refuses `up` and a launch before anything is made (every missing one named, with the Vagrantfile line to add), `-P MACHINE.NAME=VALUE` answers it, the answers are checked against the declaration without being repeated, each machine gets its own parameters volume (one file for each parameter, defaults too) that is deleted with the machine, a machine that exists keeps its answers and a changed one is refused naming the parameter, and a launch from a box takes `parameters`.")
targets("fake")
requires("daemon-control")

nowhere = temp_dir("nowhere")

ENTRY = """
name: needs
title: Needs
description: A service that asks for an answer.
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
  ready:
    tcp: 5432
  data: /var/lib/demo
  hooks:
    first_start: { script: first-start.sh }
service:
  ports:
    - { guest: 5432, name: demo }
  credentials:
    files:
      password: "{{password}}"
      zone: "{{zone}}"
  connection: "demo://{{host}}:{{port}}/{{zone}}"
parameters:
  - name: zone
    title: Zone
    description: Where it runs.
    required: true
    pattern: "^[a-z]{2,8}$"
  - name: size
    default: small
    pattern: "^[a-z]+$"
  - name: note
    default: ""
    pattern: "^(?s:.*)$"
    max_length: 400
    multiline: true
"""
catalog_team_put({
    # A folder entry: the first start is a script of the folder, which the build puts in the image.
    "needs/entry.yaml": ENTRY,
    "needs/first-start.sh": "#!/bin/sh\necho \"zone is $(cat \"$WEI_PARAMETERS_DIR/zone\")\"\n",
})
daemon_restart()

# --- The catalog says what the entry asks for ----------------------------------------------------------------------------------------
entry = [x for x in catalog_list() if x["box"] == "catalog/needs"][0]
assert_eq([p["name"] for p in entry["parameters"]], ["password", "zone", "size", "note"])
zone = entry["parameters"][1]
assert_true(zone["required"] and zone["title"] == "Zone" and zone["when"] == "machine" and zone["apply"] == "refuse", str(zone))
assert_true(entry["parameters"][3]["multiline"])
assert_true("options" not in entry["service"])
# The lifecycle the entry declares: the launcher, the health check, where the data is, and the hooks by name (never the text of a script).
lc = entry["lifecycle"]
assert_eq(lc["launcher"]["unit"], "demo.service")
assert_eq(lc["ready"]["tcp"], 5432)
assert_eq(lc["data"], "/var/lib/demo")
assert_eq(lc["hooks"], {"first_start": {"script": "first-start.sh"}})
shown = cli("box", "catalog", "show", "catalog/needs", cwd = nowhere)["output"]
assert_contains(shown, "i.parameter")
assert_contains(shown, "zone")
assert_contains(shown, "required")

def vf(lines):
    return """
Vagrant.configure("2") do |config|
  config.vm.box = "images:debian/13/cloud"
  config.vm.define "db" do |m|
    m.vm.box = "catalog/needs"
    m.vm.provider :incus do |i|
      %s
    end
  end
end
""" % lines

def env_of(dir):
    envs_ = [x for x in envs() if x.get("project_path") == dir]
    assert_eq(len(envs_), 1)
    return envs_[0]["name"]

# --- No terminal: `up` is refused, naming the parameter and the line to add; nothing is made --------------------------------------------------
dir = temp_dir("lab")
write_file(dir + "/Vagrantfile", vf("i.cpus = 1"))
r = cli("up", cwd = dir, check = False)
assert_true(r["code"] != 0, "up took a machine without its required parameter")
assert_contains(r["output"], 'machine "db" (catalog/needs): 1 required parameter has no answer')
assert_contains(r["output"], 'i.parameter "zone", "VALUE"')
assert_contains(r["output"], "up -P db.zone=VALUE")
e = [x for x in envs() if x.get("project_path") == dir]
assert_true(len(e) == 0 or [m["state"] for m in env_get(e[0]["name"])["machines"]] == ["not_created"], "something was made")

# --- The answer comes from -P; the daemon checks it against the declaration and never repeats it ------------------------------------------------
bad = cli("up", "-P", "db.zone=EAST-1", cwd = dir, check = False)
assert_true(bad["code"] != 0)
assert_contains(bad["output"], "zone")
assert_not_contains(bad["output"], "EAST-1")
bad = cli("up", "-P", "db.zone=east", "-P", "db.colour=red", cwd = dir, check = False)
assert_true(bad["code"] != 0)
assert_contains(bad["output"], "colour")
assert_contains(cli("up", "-P", "zone=east", "-P", "db.zone=east", "-P", "db.zone=west", cwd = dir, check = False)["output"], "given twice")

first = cli("up", "-P", "db.zone=east", cwd = dir)
assert_contains(first["output"], "Hook first_start (first-start.sh)")
e = env_of(dir)

# --- The machine's own parameters volume: all the parameters, one file each, only the machine is a member ---------------------------------------
vols = {v["name"]: v for v in api_request("GET", "/environments/%s/volumes" % e)["json"]["metadata"]}
pv = vols["db-parameters"]
assert_eq(pv["kind"], "secret")
assert_eq([x["machine"] for x in pv["members"]], ["db"])
files = api_request("GET", "/environments/%s/volumes/db-parameters/files" % e)["json"]["metadata"]["files"]
assert_eq(sorted([f["key"] for f in files]), ["note", "size", "zone"])
retry(lambda: assert_eq(guest_file(e, "db", "/mnt/volumes/db-parameters/zone")["content"], "east"), timeout = 60)
assert_eq(guest_file(e, "db", "/mnt/volumes/db-parameters/size")["content"], "small", "a default is a file too")

# --- A machine that exists keeps its answers; a changed one is refused naming the parameter -------------------------------------------------------
again = cli("up", cwd = dir)
assert_not_contains(again["output"], "no answer")
write_file(dir + "/Vagrantfile", vf('i.parameter "zone", "west"'))
changed = cli("up", cwd = dir, check = False)
assert_true(changed["code"] != 0, "a changed answer was taken")
assert_contains(changed["output"], "parameters/zone")
assert_contains(changed["output"], '"east"')
assert_contains(changed["output"], '"west"')
assert_eq(guest_file(e, "db", "/mnt/volumes/db-parameters/zone")["content"], "east")

# --- The volume goes with its machine ------------------------------------------------------------------------------------------------
cli("destroy", "-f", cwd = dir)
retry(lambda: assert_eq([v["name"] for v in api_request("GET", "/environments/%s/volumes" % e)["json"]["metadata"]], [], "a volume outlived its machine"), timeout = 20)

# --- A launch from the box takes `parameters` and refuses a missing required one, naming it -------------------------------------------------------
cli("box", "catalog", "build", "catalog/needs", cwd = nowhere)
box = [b for b in boxes() if b["name"] == "catalog/needs"][0]
miss = box_launch(box["id"], env = "np", expect_fail = 400)
assert_contains(str(miss), "/parameters/zone")
badl = box_launch(box["id"], env = "np", parameters = {"zone": "EAST"}, expect_fail = 400)
assert_contains(str(badl), "/parameters/zone")
assert_not_contains(str(badl), "EAST")
ok = box_launch(box["id"], env = "np", parameters = {"zone": "east", "note": "one\ntwo"})
le = ok["environment"]
retry(lambda: assert_eq(guest_file(le, le, "/mnt/volumes/%s-parameters/note" % le)["content"], "one\ntwo"), timeout = 60)
assert_contains(json.encode(env_spec(le)), '"zone":"east"')
cli("destroy", "-f", cwd = dir)

# --- From the environment and from a file: read by the command line when it runs; `ENV["NAME"]` is `from_env: "NAME"` --------------------------------
dir3 = temp_dir("env")
write_file(dir3 + "/note.txt", "one\ntwo\n")
write_file(dir3 + "/Vagrantfile", vf('i.parameter "zone", ENV["NEEDS_ZONE"]\n      i.parameter "note", from_file: "note.txt"'))
unset = cli("up", cwd = dir3, check = False)
assert_true(unset["code"] != 0, "an unset variable was taken")
assert_contains(unset["output"], "needs a value")  # ENV[] of a variable that is not set is nil
cli("up", cwd = dir3, env = {"NEEDS_ZONE": "north"})
e3 = env_of(dir3)
assert_eq(env_spec(e3)["machines"][0]["parameters"], {"zone": "north", "note": "one\ntwo"})
write_file(dir3 + "/big.txt", "x" * 5000)
write_file(dir3 + "/Vagrantfile", vf('i.parameter "zone", "north"\n      i.parameter "note", from_file: "big.txt"'))
big = cli("up", cwd = dir3, check = False)
assert_true(big["code"] != 0)
assert_contains(big["output"], "from_file")
assert_contains(big["output"], "4096")
cli("destroy", "-f", cwd = dir3)
