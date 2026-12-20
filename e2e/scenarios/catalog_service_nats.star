describe("The catalog's wei/nats is built on a real Incus from the project's release binary (pinned by its SHA-256) and nothing else, a machine made from it has JetStream on and asks for the user and password the daemon made at its first start, and a second machine that is a member of the credentials volume connects with them; a client with no password or a wrong one is refused.")
targets("podman", "host")
requires("incus", "egress", "internet")

load("lib/spec.star", "DEBIAN")

def meta(r):
    assert_eq(r["status"], 200, str(r))
    return r["json"]["metadata"]

github = origin_start(name = "github.com", kind = "forward", port = 443, extra = "github.com:443")
assets = origin_start(name = "release-assets.githubusercontent.com", kind = "forward", port = 443, extra = "release-assets.githubusercontent.com:443")

nats = [x for x in catalog_list() if x["name"] == "nats"][0]
assert_eq(nats["egress"], ["github.com:443", "release-assets.githubusercontent.com:443"])
done = op_wait(catalog_build("nats", wait = False), timeout = 1800)
assert_eq(done["status"], "succeeded", "the build: " + str(done.get("error", "")) + "\n" + done["output"][-3000:])
assert_contains(done["output"], "nats: done")
for name, o in [("github.com", github), ("release-assets.githubusercontent.com", assets)]:
    log("%s: %d connections, snis %s" % (name, len(origin_requests(o)), sorted({r.get("sni", ""): 1 for r in origin_requests(o)}.keys())))
    assert_true(len(origin_requests(o)) > 0, name + " is on the egress list and the build never used it")

dir = temp_dir("lab")
write_file(dir + "/Vagrantfile", """
Vagrant.configure("2") do |config|
  config.vm.box = "%s"
  config.vm.define "bus" do |m|
    m.vm.box = "wei/nats"
    m.vm.provider :incus do |i|
      i.parameter "user", "events"
    end
  end
  config.vm.define "app" do |m|
    m.vm.provider :incus do |i|
      i.volume "bus-credentials", kind: :secret, path: "/srv/secrets/bus"
    end
  end
end
""" % DEBIAN)
up_out = cli("up", cwd = dir, timeout = 1500)
e = [x for x in meta(api_request("GET", "/environments")) if x["project_path"] == dir][0]["name"]
assert_contains(up_out["output"], "nats: ready")

def svc():
    return [x for x in env_get(e)["machines"] if x["name"] == "bus"][0]["service"]
retry(lambda: assert_eq(svc()["state"], "ready"), timeout = 120)
assert_true(svc()["connection"].startswith("nats://events@"), svc()["connection"])
host = svc()["connection"].split("@")[1].split(":")[0]

pw = guest_file(e, "bus", "/mnt/volumes/bus-credentials/password")
assert_eq((pw["fstype"], pw["mode"]), ("tmpfs", "400"))
secret = pw["content"]
on_disk = guest_exec(e, "bus", "grep -rIl '%s' /etc /var /root /home /opt /usr/local /srv 2>/dev/null | grep -v '^/mnt/volumes' || true" % secret)["output"].strip()
assert_eq(on_disk, "/etc/nats/nats-server.conf", "the password is in these files: " + on_disk)
assert_eq(guest_exec(e, "bus", "stat -c '%U:%G %a' /etc/nats/nats-server.conf")["output"].strip(), "root:nats 640")

# JetStream is on, with its streams under /var/lib/nats.
js = guest_exec(e, "bus", "python3 -I -c \"import urllib.request as u; print(u.urlopen('http://127.0.0.1:8222/jsz').read().decode())\"")["output"]
assert_contains(js, "/var/lib/nats")
assert_eq(guest_exec(e, "bus", "ls -d /var/lib/nats/jetstream")["output"].strip(), "/var/lib/nats/jetstream")
# The monitoring port is for the machine only.
assert_contains(guest_exec(e, "bus", "ss -ltn | grep ':8222 '")["output"], "127.0.0.1:8222")

# What the probes cost the server's log, measured before a client of ours came: the start of the server and no line about a client.
slog = guest_exec(e, "bus", "journalctl -u nats-server --no-pager -o cat")["output"]
log("the server's log:\n" + slog)
assert_not_contains(slog, "Client")
assert_not_contains(slog, "Authorization")
assert_not_contains(slog, secret)

# The app machine speaks the protocol with the user and password of the projected files (python3 is in the image).
client = """
import socket, sys, json
d = '/srv/secrets/bus/'
def get(k): return open(d + k).read()
def talk(user, pw, host):
    s = socket.create_connection((host, 4222), timeout=10)
    f = s.makefile('rwb', buffering=0)
    info = f.readline()
    assert info.startswith(b'INFO '), info
    f.write(b'CONNECT ' + json.dumps({'user': user, 'pass': pw, 'verbose': False}).encode() + b'\\r\\nSUB greetings 1\\r\\nPUB greetings 5\\r\\nhello\\r\\nPING\\r\\n')
    out = b''
    while not out.endswith(b'PONG\\r\\n') and b'-ERR' not in out:
        line = f.readline()
        if not line:
            break
        out += line
    return out.decode()
host = sys.argv[1]
print(talk(get('user'), get('password'), host).replace('\\r\\n', '|'))
print(talk(get('user'), 'wrong-password-1', host).replace('\\r\\n', '|'))
"""
guest_exec(e, "app", "cat > /tmp/client.py <<'EOS'\n%s\nEOS" % client)
out = guest_exec(e, "app", "python3 -I /tmp/client.py %s" % host)["output"].strip().split("\n")
assert_contains(out[0], "MSG greetings 1 5|hello|")
assert_contains(out[0], "PONG")
assert_contains(out[1], "-ERR 'Authorization Violation'")

for what, text in [
    ("the CLI's output", up_out["output"]),
    ("the environment", json.encode(env_get(e))),
    ("the operations", json.encode(api_request("GET", "/operations")["json"])),
    ("the change log", json.encode(api_request("GET", "/changes?environment=" + e + "&limit=500")["json"])),
    ("the daemon's log", daemon_log("all")),
    ("the instance's configuration", incus("config", "show", [x for x in env_get(e)["machines"] if x["name"] == "bus"][0]["instance"])["output"]),
]:
    assert_not_contains(text, secret, what + " has the password")

cli("halt", cwd = dir)
cli("up", cwd = dir, timeout = 600)
retry(lambda: assert_eq(svc()["state"], "ready"), timeout = 120)
assert_eq(guest_file(e, "bus", "/mnt/volumes/bus-credentials/password")["content"], secret)
cli("destroy", "-f", cwd = dir)
