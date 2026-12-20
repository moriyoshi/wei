describe("The catalog's wei/mariadb is built on a real Incus from Debian's packages and nothing else, a machine made from it asks for the user and password the daemon made at its first start, and a second machine that is a member of the credentials volume connects with the url from the projected secret; a client with no password or a wrong one is refused, the password is on no disk of the machine but the volume, and a restart keeps the data.")
targets("podman", "host")
requires("incus", "egress", "internet")

load("lib/spec.star", "DEBIAN")

def meta(r):
    assert_eq(r["status"], 200, str(r))
    return r["json"]["metadata"]

debian = origin_start(name = "deb.debian.org", kind = "forward", port = 80, extra = "deb.debian.org:80")

mdb = [x for x in catalog_list() if x["name"] == "mariadb"][0]
assert_eq(mdb["egress"], ["deb.debian.org:80,443"])
assert_eq([v["version"] for v in mdb["versions"]], ["11.8"])
done = op_wait(catalog_build("mariadb", wait = False), timeout = 1800)
assert_eq(done["status"], "succeeded", "the build: " + str(done.get("error", "")) + "\n" + done["output"][-3000:])
assert_contains(done["output"], "mariadb: done")
assert_true(len(origin_requests(debian)) > 0, "the packages came through the proxy")

dir = temp_dir("lab")
write_file(dir + "/Vagrantfile", """
Vagrant.configure("2") do |config|
  config.vm.box = "%s"
  config.vm.define "db" do |m|
    m.vm.box = "wei/mariadb"
    m.vm.provider :incus do |i|
      i.parameter "database", "shop"
      i.parameter "user", "web"
    end
  end
  config.vm.define "app" do |m|
    m.vm.provider :incus do |i|
      i.volume "db-credentials", kind: :secret, path: "/srv/secrets/db"
    end
  end
end
""" % DEBIAN)
up_out = cli("up", cwd = dir, timeout = 1500)
e = [x for x in meta(api_request("GET", "/environments")) if x["project_path"] == dir][0]["name"]
assert_contains(up_out["output"], "mariadb: ready for web on shop")

def svc():
    return [x for x in env_get(e)["machines"] if x["name"] == "db"][0]["service"]
retry(lambda: assert_eq(svc()["state"], "ready"), timeout = 120)
assert_true(svc()["connection"].startswith("mysql://web@"), svc()["connection"])
assert_true(svc()["connection"].endswith(":3306/shop"), svc()["connection"])
assert_eq(svc()["ports"], [{"name": "mysql", "port": 3306}])
assert_eq(svc()["version"], "11.8")

pw = guest_file(e, "db", "/mnt/volumes/db-credentials/password")
assert_eq((pw["fstype"], pw["mode"]), ("tmpfs", "400"))
secret = pw["content"]
# The machine's own parameters volume is in the machine only: a memory file system, closed, one file for each parameter (the answers, and the defaults).
pp = guest_file(e, "db", "/mnt/volumes/db-parameters/database")
assert_eq((pp["fstype"], pp["mode"], pp["content"]), ("tmpfs", "400", "shop"))
assert_eq(guest_file(e, "db", "/mnt/volumes/db-parameters/user")["content"], "web")
assert_eq(guest_file(e, "app", "/mnt/volumes/db-parameters/database")["exists"], False, "another machine has the parameters")
# The server's own version is the Debian package's 11.8.
ver = guest_exec(e, "db", "mariadb --protocol=socket -u root -N -e 'select version()'")["output"].strip()
assert_true(ver.startswith("11.8."), ver)
# The password is a hash in the server's own table; no file of the machine has it in the clear but the volume.
on_disk = guest_exec(e, "db", "grep -rIl '%s' /etc /var /root /home /opt /usr/local /srv 2>/dev/null | grep -v '^/mnt/volumes' || true" % secret)["output"].strip()
assert_eq(on_disk, "", "the password is in these files: " + on_disk)

# The app machine installs the client and uses the url from the projected secret.
guest_exec(e, "app", "apt-get update -qq && DEBIAN_FRONTEND=noninteractive apt-get install -y -qq mariadb-client", timeout = 600)
host = svc()["connection"].split("@")[1].split(":")[0]
user = guest_file(e, "app", "/srv/secrets/db/user")["content"]
assert_eq(user, "web")
mysql = "MYSQL_PWD=\"$(cat /srv/secrets/db/password)\" mariadb -h %s -u web shop" % host
out = guest_exec(e, "app", mysql + " -N -e 'create table t (a int); insert into t values (42); select a from t'")["output"].split()
assert_eq(out, ["42"])
# The server's own certificate is one it made itself, so these three skip checking it. No password, or a wrong one, is refused; so is the database's administrator from the network.
noauth = guest_exec(e, "app", "mariadb --skip-ssl-verify-server-cert -h %s -u web shop -e 'select 1' 2>&1 || true" % host)["output"]
assert_contains(noauth, "Access denied")
wrong = guest_exec(e, "app", "MYSQL_PWD=wrong-wrong-wrong mariadb --skip-ssl-verify-server-cert -h %s -u web shop -e 'select 1' 2>&1 || true" % host)["output"]
assert_contains(wrong, "Access denied")
root = guest_exec(e, "app", "MYSQL_PWD=\"$(cat /srv/secrets/db/password)\" mariadb --skip-ssl-verify-server-cert -h %s -u root -e 'select 1' 2>&1 || true" % host)["output"]
assert_true("denied" in root or "not allowed" in root, root)
# The user has the one database and no other.
other = guest_exec(e, "app", "MYSQL_PWD=\"$(cat /srv/secrets/db/password)\" mariadb -h %s -u web -N -e 'show databases'" % host)["output"].split()
assert_true("shop" in other and "mysql" not in other, str(other))
# It listens on every interface (the app machine got in over the network).
assert_contains(guest_exec(e, "db", "ss -ltn | grep ':3306 ' | head -2")["output"], "0.0.0.0:3306")

for what, text in [
    ("the CLI's output", up_out["output"]),
    ("the environment", json.encode(env_get(e))),
    ("the operations", json.encode(api_request("GET", "/operations")["json"])),
    ("the change log", json.encode(api_request("GET", "/changes?environment=" + e + "&limit=500")["json"])),
    ("the daemon's log", daemon_log("all")),
    ("the instance's configuration", incus("config", "show", [x for x in env_get(e)["machines"] if x["name"] == "db"][0]["instance"])["output"]),
]:
    assert_not_contains(text, secret, what + " has the password")

# A restart keeps the password and the data (the first boot does not run again).
cli("halt", cwd = dir)
cli("up", cwd = dir, timeout = 600)
retry(lambda: assert_eq(svc()["state"], "ready"), timeout = 120)
assert_eq(guest_file(e, "db", "/mnt/volumes/db-credentials/password")["content"], secret)
assert_eq(guest_exec(e, "app", mysql + " -N -e 'select a from t'")["output"].split(), ["42"])
cli("destroy", "-f", cwd = dir)
