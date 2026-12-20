describe("The catalog's wei/valkey is built on a real Incus from Debian's packages and nothing else, a machine made from it asks for the password the daemon made at its first start, and a second machine that is a member of the credentials volume sets and reads a key with the url from the projected secret; the server refuses a client with no password, and what the agent's probes cost the server's log is measured.")
targets("podman", "host")
requires("incus", "egress", "internet")

load("lib/spec.star", "DEBIAN")

def meta(r):
    assert_eq(r["status"], 200, str(r))
    return r["json"]["metadata"]

debian = origin_start(name = "deb.debian.org", kind = "forward", port = 80, extra = "deb.debian.org:80")

vk = [x for x in catalog_list() if x["name"] == "valkey"][0]
assert_eq(vk["egress"], ["deb.debian.org:80,443"])
done = op_wait(catalog_build("valkey", wait = False), timeout = 1800)
assert_eq(done["status"], "succeeded", "the build: " + str(done.get("error", "")) + "\n" + done["output"][-3000:])
assert_contains(done["output"], "valkey: done")
assert_true(len(origin_requests(debian)) > 0, "the packages came through the proxy")

dir = temp_dir("lab")
write_file(dir + "/Vagrantfile", """
Vagrant.configure("2") do |config|
  config.vm.box = "%s"
  config.vm.define "cache" do |m|
    m.vm.box = "wei/valkey"
  end
  config.vm.define "app" do |m|
    m.vm.provider :incus do |i|
      i.volume "cache-credentials", kind: :secret, path: "/srv/secrets/cache"
    end
  end
end
""" % DEBIAN)
up_out = cli("up", cwd = dir, timeout = 1500)
e = [x for x in meta(api_request("GET", "/environments")) if x["project_path"] == dir][0]["name"]
assert_contains(up_out["output"], "valkey: ready")

def svc():
    return [x for x in env_get(e)["machines"] if x["name"] == "cache"][0]["service"]
retry(lambda: assert_eq(svc()["state"], "ready"), timeout = 120)
assert_true(svc()["connection"].startswith("redis://"), svc()["connection"])
assert_eq(svc()["ports"], [{"name": "valkey", "port": 6379}])

pw = guest_file(e, "cache", "/mnt/volumes/cache-credentials/password")
assert_eq((pw["fstype"], pw["mode"]), ("tmpfs", "400"))
secret = pw["content"]
on_disk = guest_exec(e, "cache", "grep -rIl '%s' /etc /var /root /home /opt /usr/local /srv 2>/dev/null | grep -v '^/mnt/volumes' || true" % secret)["output"].strip()
# The settings file has it, readable by root and the valkey group only; nothing else.
assert_eq(on_disk, "/etc/valkey/wei.conf", "the password is in these files: " + on_disk)
assert_eq(guest_exec(e, "cache", "stat -c '%U:%G %a' /etc/valkey/wei.conf")["output"].strip(), "root:valkey 640")

# What the probes cost the server's log, measured before any client of ours came: the log has the start of the server and no line about a client.
slog = guest_exec(e, "cache", "cat /var/log/valkey/valkey-server.log 2>/dev/null; journalctl -u valkey-server --no-pager -o cat")["output"]
log("the server's log:\n" + slog)
assert_not_contains(slog, "Accepted")
assert_not_contains(slog, "Client")
assert_not_contains(slog, secret)

# The app machine installs the client and uses the url from the projected secret.
guest_exec(e, "app", "apt-get update -qq && DEBIAN_FRONTEND=noninteractive apt-get install -y -qq valkey-tools", timeout = 600)
cli_url = guest_exec(e, "app", "valkey-cli --no-auth-warning -u \"$(cat /srv/secrets/cache/url)\" set greeting hello && valkey-cli --no-auth-warning -u \"$(cat /srv/secrets/cache/url)\" get greeting")["output"].split()
assert_eq(cli_url, ["OK", "hello"])
# With no password the server refuses.
host = svc()["connection"].split("//")[1].split(":")[0]
noauth = guest_exec(e, "app", "valkey-cli -h %s ping 2>&1 || true" % host)["output"]
assert_contains(noauth, "NOAUTH")
# It listens on every interface (the app machine got in over the network).
assert_contains(guest_exec(e, "cache", "ss -ltn | grep ':6379 ' | head -2")["output"], "0.0.0.0:6379")

for what, text in [
    ("the CLI's output", up_out["output"]),
    ("the environment", json.encode(env_get(e))),
    ("the operations", json.encode(api_request("GET", "/operations")["json"])),
    ("the change log", json.encode(api_request("GET", "/changes?environment=" + e + "&limit=500")["json"])),
    ("the daemon's log", daemon_log("all")),
    ("the instance's configuration", incus("config", "show", [x for x in env_get(e)["machines"] if x["name"] == "cache"][0]["instance"])["output"]),
]:
    assert_not_contains(text, secret, what + " has the password")

# A restart keeps the password and the data (the first boot does not run again).
cli("halt", cwd = dir)
cli("up", cwd = dir, timeout = 600)
retry(lambda: assert_eq(svc()["state"], "ready"), timeout = 120)
assert_eq(guest_file(e, "cache", "/mnt/volumes/cache-credentials/password")["content"], secret)
assert_eq(guest_exec(e, "app", "valkey-cli --no-auth-warning -u \"$(cat /srv/secrets/cache/url)\" ping")["output"].strip(), "PONG")
cli("destroy", "-f", cwd = dir)
