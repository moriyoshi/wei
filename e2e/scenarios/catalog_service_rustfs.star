describe("The catalog's wei/rustfs is built on a real Incus from the project's release (a zip pinned by its SHA-256) and Debian's unzip, and nothing else; a machine made from it serves S3 with the access key it was given and the secret key the daemon made at its first start; a second machine that is a member of the credentials volume makes a bucket, puts an object and gets it back with SigV4 from the projected files; a wrong secret is refused.")
targets("podman", "host")
requires("incus", "egress", "internet")

load("lib/spec.star", "DEBIAN")

def meta(r):
    assert_eq(r["status"], 200, str(r))
    return r["json"]["metadata"]

debian = origin_start(name = "deb.debian.org", kind = "forward", port = 80, extra = "deb.debian.org:80")
github = origin_start(name = "github.com", kind = "forward", port = 443, extra = "github.com:443")
assets = origin_start(name = "release-assets.githubusercontent.com", kind = "forward", port = 443, extra = "release-assets.githubusercontent.com:443")

rf = [x for x in catalog_list() if x["name"] == "rustfs"][0]
assert_eq(rf["egress"], ["deb.debian.org:80,443", "github.com:443", "release-assets.githubusercontent.com:443"])
assert_true(rf["preview"])
done = op_wait(catalog_build("rustfs", wait = False), timeout = 2400)
assert_eq(done["status"], "succeeded", "the build: " + str(done.get("error", "")) + "\n" + done["output"][-3000:])
assert_contains(done["output"], "rustfs: done")
for name, o in [("deb.debian.org", debian), ("github.com", github), ("release-assets.githubusercontent.com", assets)]:
    assert_true(len(origin_requests(o)) > 0, name + " is on the egress list and the build never used it")

dir = temp_dir("lab")
write_file(dir + "/Vagrantfile", """
Vagrant.configure("2") do |config|
  config.vm.box = "%s"
  config.vm.define "store" do |m|
    m.vm.box = "wei/rustfs"
    m.vm.provider :incus do |i|
      i.parameter "access_key", "shopkeeper"
    end
  end
  config.vm.define "app" do |m|
    m.vm.provider :incus do |i|
      i.volume "store-credentials", kind: :secret, path: "/srv/secrets/store"
    end
  end
end
""" % DEBIAN)
up_out = cli("up", cwd = dir, timeout = 1500)
e = [x for x in meta(api_request("GET", "/environments")) if x["project_path"] == dir][0]["name"]
assert_contains(up_out["output"], "rustfs: ready")

def svc():
    return [x for x in env_get(e)["machines"] if x["name"] == "store"][0]["service"]
retry(lambda: assert_eq(svc()["state"], "ready"), timeout = 180)
assert_true(svc()["connection"].startswith("http://"), svc()["connection"])
assert_true(svc()["connection"].endswith(":9000"), svc()["connection"])
assert_eq([p["port"] for p in svc()["ports"]], [9000, 9001])
assert_eq(svc()["version"], "1.1.0")
host = svc()["connection"].split("//")[1].split(":")[0]

pw = guest_file(e, "store", "/mnt/volumes/store-credentials/secret_key")
assert_eq((pw["fstype"], pw["mode"]), ("tmpfs", "400"))
secret = pw["content"]
assert_eq(guest_file(e, "store", "/mnt/volumes/store-credentials/access_key")["content"], "shopkeeper")
on_disk = guest_exec(e, "store", "grep -rIl '%s' /etc /var /root /home /opt /usr/local /srv 2>/dev/null | grep -v '^/mnt/volumes' || true" % secret)["output"].strip()
assert_eq(on_disk, "/etc/rustfs/rustfs.env", "the secret key is in these files: " + on_disk)
assert_eq(guest_exec(e, "store", "stat -c '%U:%G %a' /etc/rustfs/rustfs.env")["output"].strip(), "root:rustfs 640")
# The server runs as its own user, not as root.
assert_eq(guest_exec(e, "store", "ps -o user= -C rustfs | sort -u")["output"].strip(), "rustfs")
assert_contains(guest_exec(e, "store", "/usr/local/bin/rustfs --version")["output"], "1.1.0")

# The app machine signs requests with curl's own SigV4 from the projected files.
guest_exec(e, "app", "command -v curl >/dev/null || (apt-get update -qq && DEBIAN_FRONTEND=noninteractive apt-get install -y -qq curl)", timeout = 600)
s3 = "curl -sS -m 30 --aws-sigv4 aws:amz:us-east-1:s3 --user \"$(cat /srv/secrets/store/access_key):$(cat /srv/secrets/store/secret_key)\" http://%s:9000" % host
guest_exec(e, "app", s3 + "/photos -X PUT -o /dev/null -w '%{http_code}'")
assert_eq(guest_exec(e, "app", s3 + "/photos/hello.txt -X PUT -d 'hello from the app' -o /dev/null -w '%{http_code}'")["output"].strip(), "200")
assert_eq(guest_exec(e, "app", s3 + "/photos/hello.txt")["output"].strip(), "hello from the app")
# The endpoint file is the one the client would use.
assert_eq(guest_file(e, "app", "/srv/secrets/store/endpoint")["content"], "http://%s:9000" % host)
# A wrong secret, and no signature at all, are refused.
bad = guest_exec(e, "app", "curl -sS -m 30 --aws-sigv4 aws:amz:us-east-1:s3 --user shopkeeper:wrong-wrong-wrong http://%s:9000/photos/hello.txt" % host)["output"]
assert_contains(bad, "SignatureDoesNotMatch")
assert_not_contains(bad, "hello from the app")
anon = guest_exec(e, "app", "curl -sS -m 30 http://%s:9000/photos/hello.txt" % host)["output"]
assert_not_contains(anon, "hello from the app")
# The health route is open (that is what readiness asks), and the data is under /var/lib/rustfs.
assert_contains(guest_exec(e, "app", "curl -sS -m 30 http://%s:9000/health" % host)["output"], "ok")
assert_contains(guest_exec(e, "store", "ls /var/lib/rustfs")["output"], "photos")

for what, text in [
    ("the CLI's output", up_out["output"]),
    ("the environment", json.encode(env_get(e))),
    ("the operations", json.encode(api_request("GET", "/operations")["json"])),
    ("the change log", json.encode(api_request("GET", "/changes?environment=" + e + "&limit=500")["json"])),
    ("the daemon's log", daemon_log("all")),
    ("the instance's configuration", incus("config", "show", [x for x in env_get(e)["machines"] if x["name"] == "store"][0]["instance"])["output"]),
    ("the server's log", guest_exec(e, "store", "journalctl -u rustfs --no-pager -o cat")["output"]),
]:
    assert_not_contains(text, secret, what + " has the secret key")

# A restart keeps the keys and the data (the first boot does not run again).
cli("halt", cwd = dir)
cli("up", cwd = dir, timeout = 600)
retry(lambda: assert_eq(svc()["state"], "ready"), timeout = 180)
assert_eq(guest_file(e, "store", "/mnt/volumes/store-credentials/secret_key")["content"], secret)
assert_eq(guest_exec(e, "app", s3 + "/photos/hello.txt")["output"].strip(), "hello from the app")
cli("destroy", "-f", cwd = dir)
