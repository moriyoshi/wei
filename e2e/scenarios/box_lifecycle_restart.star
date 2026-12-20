describe("Box lifecycle, phase 2, on a real Incus with a real systemd: the catalog's wei/valkey has a `restart` parameter (databases, which the server reads only when it starts) and a configure step. The configure step runs before the first start and reads the answer from $WEI_PARAMETERS_DIR (the default too); a changed answer is written into the server's settings by the configure step and the running server keeps the old value: `up` without a terminal exits 0 saying `Restart pending`, the machine's lifecycle names the parameter, and a restart by hand (`systemctl restart`, by anyone) clears it and applies the value; `wei app restart` and `up --restart-app` restart the server and wait until it answers; a halted machine is configured and restarted by its next `up`; a restart that is refused names /machine/lifecycle/launcher; the password and the values are in no request, log or operation.")
targets("podman", "host")
requires("incus", "egress", "internet")

load("lib/spec.star", "DEBIAN")

def meta(r):
    assert_eq(r["status"], 200, str(r))
    return r["json"]["metadata"]

debian = origin_start(name = "deb.debian.org", kind = "forward", port = 80, extra = "deb.debian.org:80")

vk = [x for x in catalog_list() if x["name"] == "valkey"][0]
assert_eq([p["name"] for p in vk["parameters"]], ["password", "databases"])
assert_eq(vk["parameters"][1]["apply"], "restart")
assert_eq(vk["lifecycle"]["hooks"], {"first_start": {"script": "first-start.sh"}, "configure": {"script": "configure.sh"}})
done = op_wait(catalog_build("valkey", wait = False), timeout = 1800)
assert_eq(done["status"], "succeeded", "the build: " + str(done.get("error", "")) + "\n" + done["output"][-3000:])
assert_true(len(origin_requests(debian)) > 0, "the packages came through the proxy")

def vf(databases):
    return """
Vagrant.configure("2") do |config|
  config.vm.box = "%s"
  config.vm.define "cache" do |m|
    m.vm.box = "wei/valkey"
    %s
  end
  config.vm.define "plain" do |m|
  end
end
""" % (DEBIAN, ("" if databases == None else """m.vm.provider :incus do |i|
      i.parameter "databases", "%s"
    end""" % databases))

dir = temp_dir("lab")
# The first start with no answer: the default (16) reaches the configure step as a file of the parameters volume.
write_file(dir + "/Vagrantfile", vf(None))
up_out = cli("up", cwd = dir, timeout = 1800)
e = [x for x in meta(api_request("GET", "/environments")) if x["project_path"] == dir][0]["name"]
assert_contains(up_out["output"], "valkey: configured")
assert_contains(up_out["output"], "valkey: ready")
assert_true(up_out["output"].find("valkey: configured") < up_out["output"].find("valkey: ready"), "the configure step did not run before the first start")

def machine(n):
    return [x for x in env_get(e)["machines"] if x["name"] == n][0]
def pend():
    return [p["name"] for p in (machine("cache").get("lifecycle") or {}).get("pending", [])]
def running_value():
    return guest_exec(e, "cache", "REDISCLI_AUTH=$(cat /mnt/volumes/cache-credentials/password) valkey-cli --no-auth-warning config get databases")["output"].split()[-1]
def file_value():
    return guest_exec(e, "cache", "grep '^databases ' /etc/valkey/wei-settings.conf")["output"].split()[-1]

retry(lambda: assert_eq(machine("cache")["service"]["state"], "ready"), timeout = 120)
assert_eq(running_value(), "16")
assert_eq(file_value(), "16")
assert_eq(guest_file(e, "cache", "/mnt/volumes/cache-parameters/databases")["content"], "16")
assert_eq(guest_exec(e, "cache", "stat -c '%U:%G %a' /etc/valkey/wei-settings.conf")["output"].strip(), "root:valkey 640")
lc = machine("cache")["lifecycle"]
assert_true(lc["supported"], str(lc))
assert_eq(lc["launcher"]["kind"], "unit")
assert_eq(pend(), [])
assert_eq([(p["name"], p["value"], p["apply"]) for p in machine("cache")["parameters"]], [("databases", "16", "restart")])
secret = guest_file(e, "cache", "/mnt/volumes/cache-credentials/password")["content"]

# --- A changed answer: written, configured, pending; the server keeps running with the old value, and `up` exits 0 ----------------------------
write_file(dir + "/Vagrantfile", vf("24"))
up = cli("up", cwd = dir, timeout = 600)
assert_contains(up["output"], "Hook configure (configure.sh)")
assert_contains(up["output"], "Restart pending")
assert_not_contains(up["output"], "Restart the application on")
assert_eq(file_value(), "24")
assert_eq(running_value(), "16", "the server was restarted by an `up` that did not ask")
retry(lambda: assert_eq(pend(), ["databases"]), timeout = 60)
assert_contains(cli("status", cwd = dir)["output"], "restart pending")
assert_contains(cli("app", "status", cwd = dir)["output"], "restart pending for databases")
# The same Vagrantfile again changes nothing and the server is still old.
again = cli("up", cwd = dir, timeout = 600)
assert_contains(again["output"], "Restart pending")
assert_not_contains(again["output"], "Hook configure")
assert_eq(running_value(), "16")

# --- Somebody restarts the server by hand: what the files say is what runs, and nothing is pending ---------------------------------------------
guest_exec(e, "cache", "systemctl restart valkey-server.service")
retry(lambda: assert_eq(pend(), []), timeout = 90)
retry(lambda: assert_eq(running_value(), "24"), timeout = 60)
assert_contains(cli("app", "status", cwd = dir)["output"], "up to date")

# --- `wei app restart` ----------------------------------------------------------------------------------------------------------------------
write_file(dir + "/Vagrantfile", vf("32"))
cli("up", cwd = dir, timeout = 600)
retry(lambda: assert_eq(pend(), ["databases"]), timeout = 60)
assert_eq(running_value(), "24")
r = cli("app", "restart", "cache", cwd = dir, timeout = 600)
assert_contains(r["output"], "Restarting the application")
assert_eq(running_value(), "32")
retry(lambda: assert_eq(pend(), []), timeout = 60)
retry(lambda: assert_eq(machine("cache")["service"]["state"], "ready"), timeout = 120)

# --- `up --restart-app` ---------------------------------------------------------------------------------------------------------------------
write_file(dir + "/Vagrantfile", vf("40"))
up = cli("up", "--restart-app", cwd = dir, timeout = 900)
assert_not_contains(up["output"], "Restart pending")
assert_eq(running_value(), "40")
assert_eq(pend(), [])

# --- A halted machine is configured and restarted by its next `up` ------------------------------------------------------------------------
cli("halt", cwd = dir)
write_file(dir + "/Vagrantfile", vf("48"))
up = cli("up", cwd = dir, timeout = 900)
assert_contains(up["output"], "Restarting the application")
assert_not_contains(up["output"], "Restart pending")
retry(lambda: assert_eq(running_value(), "48"), timeout = 120)
retry(lambda: assert_eq(pend(), []), timeout = 60)

# --- A reboot of the machine is a launch that reads the files: nothing is pending afterwards --------------------------------------------------
write_file(dir + "/Vagrantfile", vf("4093"))
cli("up", cwd = dir, timeout = 600)
retry(lambda: assert_eq(pend(), ["databases"]), timeout = 60)
cli("halt", cwd = dir)
cli("up", cwd = dir, timeout = 900)
retry(lambda: assert_eq(running_value(), "4093"), timeout = 120)
retry(lambda: assert_eq(pend(), []), timeout = 60)

# --- Refusals: a restart is refused naming the field; reload does not take restart_app -----------------------------------------------------
base = "/environments/%s/machines/" % e
nope = api_request("POST", base + "plain/:restart-app")
assert_eq(nope["status"], 409)
assert_contains(json.encode(nope["json"]), "/machine/lifecycle/launcher")
rl = api_request("POST", "/environments/%s/:reload" % e, {"restart_app": True})
assert_eq(rl["status"], 400)
assert_contains(json.encode(rl["json"]), "/restart_app")
op = op_wait(api_request("POST", base + "cache/:restart-app")["json"]["metadata"]["id"], timeout = 600)
assert_eq(op["status"], "succeeded", str(op))
assert_eq(op["action"], "app_restart")

# --- The password and the values are in no request, log or operation -----------------------------------------------------------------------
log_ = meta(api_request("GET", "/changes?environment=%s&kind=lifecycle&limit=200" % e))["entries"]
assert_true(len([x for x in log_ if x["action"] == "configure"]) >= 5, str(log_))
assert_true(len([x for x in log_ if x["action"] == "pending"]) >= 3, str(log_))
assert_true(len([x for x in log_ if x["action"] == "restart"]) >= 3, str(log_))
for what, text in [
    ("the CLI's output", up_out["output"] + up["output"]),
    ("the environment", json.encode(env_get(e))),
    ("the operations", json.encode(api_request("GET", "/operations")["json"])),
    ("the change log", json.encode(api_request("GET", "/changes?environment=" + e + "&limit=500")["json"])),
    ("the daemon's log", daemon_log("all")),
]:
    assert_not_contains(text, secret, what + " has the password")
assert_not_contains(json.encode(log_), '"4093"')
cli("destroy", "-f", cwd = dir)
