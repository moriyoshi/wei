describe("A service of the catalog (wei/postgres): `up` makes the machine's credentials volume (a secret volume of the environment, with a password the daemon made) before the machine starts, runs the entry's first boot once and shows its output in the operation, and the machine says what its service is (ports, a connection string without the password, where the credentials are) and that it is ready. Parameters are checked naming the parameter, a fixed password is allowed and never shown, a machine joins the credentials volume through the environment's volumes, and nothing shows the password.")
targets("fake")
requires()

load("lib/spec.star", "machine")

PW = "fixed-Passw0rd-for-dev"

def meta(r):
    assert_eq(r["status"], 200, str(r))
    return r["json"]["metadata"]

# --- The catalog says what a service is ------------------------------------------------------------------------------------------
pg = [x for x in catalog_list() if x["name"] == "postgres"][0]
assert_eq(pg["box"], "wei/postgres")
assert_eq(pg["service"]["ports"], [{"name": "postgres", "port": 5432}])
assert_eq([o["name"] for o in pg["parameters"]], ["password", "database", "user"])
assert_true(pg["parameters"][0]["secret"])
assert_true("options" not in pg["service"], "the service still has options")
assert_eq(pg["service"]["credentials_volume"], "{{machine}}-credentials")
assert_not_contains(json.encode(pg), "{{password}}", "the catalog shows the shape of the url, with the password in it")

# --- Parameters are refused naming the parameter -----------------------------------------------------------------------------------------
def put(m, expect = 400):
    return env_put([m], expect_fail = expect)

bad = put(machine("db", box = "wei/postgres", parameters = {"colour": "red"}))
assert_contains(str(bad), "/machines/0/parameters/colour")
bad = put(machine("db", box = "wei/postgres", parameters = {"database": "Shop; drop"}))
assert_contains(str(bad), "/machines/0/parameters/database")
bad = put(machine("db", box = "wei/postgres", parameters = {"password": "short"}))
assert_contains(str(bad), "/machines/0/parameters/password")
assert_not_contains(str(bad), "short\"", "the refusal repeats the password")
bad = put(machine("db", box = "images:debian/13/cloud", parameters = {"database": "x"}))
assert_contains(str(bad), "/machines/0/parameters")
bad = put(machine("db", box = "wei/base", parameters = {"database": "x"}))
assert_contains(str(bad), "not a service")

# --- The first up, from a Vagrantfile: the app machine joins the credentials volume by naming it ---------------------------------------------
def vf(db_lines, extra = ""):
    return """
Vagrant.configure("2") do |config|
  config.vm.box = "images:debian/13/cloud"
  config.vm.define "db" do |m|
    m.vm.box = "wei/postgres"
    m.vm.provider :incus do |i|
      %s
    end
  end
  config.vm.define "app" do |m|
    m.vm.provider :incus do |i|
      i.volume "db-credentials", kind: :secret, path: "/srv/secrets/db"
    end
  end
%s
end
""" % (db_lines, extra)

def env_of(dir):
    envs = [x for x in meta(api_request("GET", "/environments")) if x["project_path"] == dir]
    assert_eq(len(envs), 1)
    return envs[0]["name"]

dir = temp_dir("lab")
write_file(dir + "/Vagrantfile", vf('i.parameter "database", "shop"\n      i.parameter "user", "web"'))
first = cli("up", cwd = dir)
e = env_of(dir)
assert_contains(first["output"], "Hook first_start (first-start.sh)")

m = [x for x in env_get(e)["machines"] if x["name"] == "db"][0]
s = m["service"]
assert_eq((s["entry"], s["version"]), ("postgres", "17"))
assert_eq(s["ports"], [{"name": "postgres", "port": 5432}])
assert_eq(s["credentials"]["volume"], "db-credentials")
assert_eq(s["credentials"]["path"], "/mnt/volumes/db-credentials")
assert_true(s["connection"].startswith("postgres://web@"), s["connection"])
assert_true(s["connection"].endswith(":5432/shop"), s["connection"])
retry(lambda: assert_eq([x for x in env_get(e)["machines"] if x["name"] == "db"][0]["service"]["state"], "ready"), timeout = 30)
assert_true([x for x in env_get(e)["machines"] if x["name"] == "app"][0].get("service") == None)

# The credentials volume: a secret volume of the environment, the machine and the machine that the environment names are members.
vols = {v["name"]: v for v in meta(api_request("GET", "/environments/%s/volumes" % e))}
v = vols["db-credentials"]
assert_eq(v["kind"], "secret")
assert_eq(sorted([x["machine"] for x in v["members"]]), ["app", "db"])
# The machine's own parameters volume: a secret volume that only the machine is a member of, with one file for each parameter (the answers and the
# defaults), and WEI_PARAMETERS_DIR for the first boot's scripts.
pv = vols["db-parameters"]
assert_eq(pv["kind"], "secret")
assert_eq([x["machine"] for x in pv["members"]], ["db"])
assert_eq(sorted([f["key"] for f in meta(api_request("GET", "/environments/%s/volumes/db-parameters/files" % e))["files"]]), ["database", "user"])
files = meta(api_request("GET", "/environments/%s/volumes/db-credentials/files" % e))["files"]
assert_eq(sorted([f["key"] for f in files]), ["database", "host", "password", "port", "url", "user"])
for f in files:
    assert_true(f.get("content") == None, "a secret's contents are shown: " + f["key"])

# The machine has the files; the password was made by the daemon.
def creds(machine_name, path):
    return guest_file(e, machine_name, path)
retry(lambda: assert_true(creds("db", "/mnt/volumes/db-credentials/password")["exists"]), timeout = 60)
retry(lambda: assert_true(creds("app", "/srv/secrets/db/password")["exists"]), timeout = 60)
pw = creds("db", "/mnt/volumes/db-credentials/password")["content"]
assert_true(len(pw) >= 24, "the made password is short")
assert_eq(creds("app", "/srv/secrets/db/password")["content"], pw)
url = creds("app", "/srv/secrets/db/url")["content"]
assert_contains(url, "postgres://web:" + pw + "@")
assert_eq(creds("db", "/mnt/volumes/db-credentials/user")["content"], "web")
assert_eq(creds("db", "/mnt/volumes/db-credentials/database")["content"], "shop")

# --- Nothing shows the password ---------------------------------------------------------------------------------------------------
def nothing_shows(secret):
    for what, text in [
        ("the environment", json.encode(env_get(e))),
        ("the spec", json.encode(env_spec(e))),
        ("the volume", json.encode(api_request("GET", "/environments/%s/volumes/db-credentials" % e)["json"])),
        ("the volumes", json.encode(api_request("GET", "/environments/%s/volumes" % e)["json"])),
        ("the first up", first["output"]),
        ("the operations", json.encode(api_request("GET", "/operations")["json"])),
        ("the change log", json.encode(api_request("GET", "/changes?environment=" + e + "&limit=500")["json"])),
        ("the catalog", json.encode(catalog_list())),
        ("the daemon's log", daemon_log("all")),
    ]:
        assert_not_contains(text, secret, what + " has the password")
nothing_shows(pw)

# The change log has the credentials volume's making, and no value.
log = meta(api_request("GET", "/changes?environment=" + e + "&kind=volume&limit=500"))["entries"]
assert_true([x for x in log if x["subject"] == "db-credentials" and x["action"] == "create"], "no line for the making of the volume: " + str(log))
assert_true([x for x in log if x["subject"] == "db-credentials" and x["action"] == "files"], "no line for the files: " + str(log))

# --- A second up makes nothing again ------------------------------------------------------------------------------------------------
second = cli("up", cwd = dir)
assert_not_contains(second["output"], "Hook first_start")
assert_eq(creds("db", "/mnt/volumes/db-credentials/password")["content"], pw)

# --- The service says it is not ready when it is not ---------------------------------------------------------------------------------
cli("halt", cwd = dir)
s = [x for x in env_get(e)["machines"] if x["name"] == "db"][0]["service"]
assert_eq(s["state"], "unknown")
assert_true(s["connection"] != "")
cli("destroy", "-f", cwd = dir)
assert_eq([x["state"] for x in env_get(e)["machines"]], ["not_created", "not_created"])
# The credentials volume lives as long as the environment's machines: it went with the last of them.
# (The fake has no destroy hook: the volume service notices on its next pass, as its comment in the daemon says.)
retry(lambda: assert_eq(meta(api_request("GET", "/environments/%s/volumes" % e)), [], "the credentials volume or a parameters volume outlived the machines"), timeout = 20)
assert_true([x for x in meta(api_request("GET", "/changes?environment=" + e + "&kind=volume&limit=50"))["entries"] if x["action"] == "delete" and x["subject"] == "db-credentials"], "no line for the removal")

# --- A fixed password: in the Vagrantfile, which is the project's, and in the volume; shown nowhere ---------------------------------------------------
dir2 = temp_dir("fixed")
write_file(dir2 + "/Vagrantfile", vf('i.parameter "password", "%s"' % PW))
fixed = cli("up", cwd = dir2)
e = env_of(dir2)
retry(lambda: assert_true(guest_file(e, "db", "/mnt/volumes/db-credentials/password")["exists"]), timeout = 60)
assert_eq(guest_file(e, "db", "/mnt/volumes/db-credentials/password")["content"], PW)
assert_contains(guest_file(e, "db", "/mnt/volumes/db-credentials/url")["content"], ":" + PW + "@")
retry(lambda: assert_eq([x for x in env_get(e)["machines"] if x["name"] == "db"][0]["service"]["state"], "ready"), timeout = 30)
for what, text in [
    ("the CLI's output", fixed["output"]),
    ("the environment", json.encode(env_get(e))),
    ("the spec", json.encode(env_spec(e))),
    ("the operations", json.encode(api_request("GET", "/operations")["json"])),
    ("the change log", json.encode(api_request("GET", "/changes?environment=" + e + "&limit=500")["json"])),
    ("the daemon's log", daemon_log("all")),
]:
    assert_not_contains(text, PW, what + " has the fixed password")
assert_contains(json.encode(env_spec(e)), "***")
cli("destroy", "-f", cwd = dir2)

# --- What the Vagrantfile gets wrong is said with the setting -------------------------------------------------------------------------------
bad = temp_dir("bad")
for lines, want in [
    ('i.parameter "colour", "red"', 'i.parameter "colour"'),
    ('i.parameter "database", "Shop; drop"', 'i.parameter "database"'),
    ('i.parameter "database"', "needs a value"),
    ('i.service_option "database", "shop"', "service_option"),
    ('i.parameter "user", "a"\n      i.parameter "user", "b"', "user"),
]:
    write_file(bad + "/Vagrantfile", vf(lines))
    r = cli("up", cwd = bad, check = False)
    assert_true(r["code"] != 0, "up took: " + lines)
    assert_contains(r["output"], want)
