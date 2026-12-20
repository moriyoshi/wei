describe("The catalog's wei/seaweedfs is built on a real Incus from the project's release (a tar file pinned by its SHA-256) and nothing else; a machine made from it serves S3 on port 8333 with the access key it was given and the secret key the daemon made at its first start, and nothing else (the master, the volume server, the filer and the gRPC ports) is on the network; a second machine that is a member of the credentials volume makes a bucket, puts an object and gets it back with SigV4 from the projected files; a wrong secret is refused.")
targets("podman", "host")
requires("incus", "egress", "internet")

load("lib/spec.star", "DEBIAN")

def meta(r):
    assert_eq(r["status"], 200, str(r))
    return r["json"]["metadata"]

github = origin_start(name = "github.com", kind = "forward", port = 443, extra = "github.com:443")
assets = origin_start(name = "release-assets.githubusercontent.com", kind = "forward", port = 443, extra = "release-assets.githubusercontent.com:443")

sw = [x for x in catalog_list() if x["name"] == "seaweedfs"][0]
assert_eq(sw["egress"], ["github.com:443", "release-assets.githubusercontent.com:443"])
done = op_wait(catalog_build("seaweedfs", wait = False), timeout = 2400)
assert_eq(done["status"], "succeeded", "the build: " + str(done.get("error", "")) + "\n" + done["output"][-3000:])
assert_contains(done["output"], "seaweedfs: done")
for name, o in [("github.com", github), ("release-assets.githubusercontent.com", assets)]:
    assert_true(len(origin_requests(o)) > 0, name + " is on the egress list and the build never used it")

dir = temp_dir("lab")
write_file(dir + "/Vagrantfile", """
Vagrant.configure("2") do |config|
  config.vm.box = "%s"
  config.vm.define "store" do |m|
    m.vm.box = "wei/seaweedfs"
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
assert_contains(up_out["output"], "seaweedfs: ready")

def svc():
    return [x for x in env_get(e)["machines"] if x["name"] == "store"][0]["service"]
retry(lambda: assert_eq(svc()["state"], "ready"), timeout = 180)
assert_true(svc()["connection"].startswith("http://"), svc()["connection"])
assert_true(svc()["connection"].endswith(":8333"), svc()["connection"])
assert_eq(svc()["version"], "4.59")
host = svc()["connection"].split("//")[1].split(":")[0]

pw = guest_file(e, "store", "/mnt/volumes/store-credentials/secret_key")
assert_eq((pw["fstype"], pw["mode"]), ("tmpfs", "400"))
secret = pw["content"]
on_disk = guest_exec(e, "store", "grep -rIl '%s' /etc /var /root /home /opt /usr/local /srv 2>/dev/null | grep -v '^/mnt/volumes' || true" % secret)["output"].strip()
assert_eq(on_disk, "/etc/seaweedfs/s3.json", "the secret key is in these files: " + on_disk)
assert_eq(guest_exec(e, "store", "stat -c '%U:%G %a' /etc/seaweedfs/s3.json")["output"].strip(), "root:seaweedfs 640")
assert_eq(guest_exec(e, "store", "ps -o user= -C weed | sort -u")["output"].strip(), "seaweedfs")

# Only the S3 port is on the network: the others (the master, the volume server, the filer, their gRPC ports) answer on the loopback.
listening = guest_exec(e, "store", "ss -ltnH | awk '{print $4}' | sort")["output"].split()
log("listening: " + str(listening))
# (The image's own systemd-resolved listens for LLMNR on 5355 and its own sshd, if any, on 22: not ours.)
public = [a for a in listening if not (a.startswith("127.") or a.startswith("[::1]") or a.endswith(":5355") or a.endswith(":22"))]
assert_true(all([a.endswith(":8333") for a in public]), "on the network besides S3: " + str(public))
assert_true(len([a for a in public if a.endswith(":8333")]) > 0, "S3 is not on the network: " + str(listening))

guest_exec(e, "app", "command -v curl >/dev/null || (apt-get update -qq && DEBIAN_FRONTEND=noninteractive apt-get install -y -qq curl)", timeout = 600)
s3 = "curl -sS -m 30 --aws-sigv4 aws:amz:us-east-1:s3 --user \"$(cat /srv/secrets/store/access_key):$(cat /srv/secrets/store/secret_key)\" http://%s:8333" % host
assert_eq(guest_exec(e, "app", s3 + "/photos -X PUT -o /dev/null -w '%{http_code}'")["output"].strip(), "200")
assert_eq(guest_exec(e, "app", s3 + "/photos/hello.txt -X PUT -d 'hello from the app' -o /dev/null -w '%{http_code}'")["output"].strip(), "200")
assert_eq(guest_exec(e, "app", s3 + "/photos/hello.txt")["output"].strip(), "hello from the app")
assert_eq(guest_file(e, "app", "/srv/secrets/store/endpoint")["content"], "http://%s:8333" % host)
bad = guest_exec(e, "app", "curl -sS -m 30 --aws-sigv4 aws:amz:us-east-1:s3 --user shopkeeper:wrong-wrong-wrong http://%s:8333/photos/hello.txt" % host)["output"]
assert_not_contains(bad, "hello from the app")
assert_true("SignatureDoesNotMatch" in bad or "InvalidAccessKeyId" in bad or "AccessDenied" in bad, bad)
anon = guest_exec(e, "app", "curl -sS -m 30 http://%s:8333/photos/hello.txt" % host)["output"]
assert_not_contains(anon, "hello from the app")
# The master's and the filer's ports are not reachable from the app machine.
for port in ["9333", "8888", "8080", "18333"]:
    r = guest_exec(e, "app", "curl -sS -m 5 -o /dev/null -w '%%{http_code}' http://%s:%s/ 2>&1 || true" % (host, port))["output"]
    assert_true("000" in r or "refused" in r or "Failed" in r, "port %s answers from the network: %s" % (port, r))

for what, text in [
    ("the CLI's output", up_out["output"]),
    ("the environment", json.encode(env_get(e))),
    ("the operations", json.encode(api_request("GET", "/operations")["json"])),
    ("the change log", json.encode(api_request("GET", "/changes?environment=" + e + "&limit=500")["json"])),
    ("the daemon's log", daemon_log("all")),
    ("the instance's configuration", incus("config", "show", [x for x in env_get(e)["machines"] if x["name"] == "store"][0]["instance"])["output"]),
    ("the server's log", guest_exec(e, "store", "journalctl -u seaweedfs --no-pager -o cat")["output"]),
]:
    assert_not_contains(text, secret, what + " has the secret key")

cli("halt", cwd = dir)
cli("up", cwd = dir, timeout = 600)
retry(lambda: assert_eq(svc()["state"], "ready"), timeout = 180)
assert_eq(guest_file(e, "store", "/mnt/volumes/store-credentials/secret_key")["content"], secret)
retry(lambda: assert_eq(guest_exec(e, "app", s3 + "/photos/hello.txt")["output"].strip(), "hello from the app"), timeout = 120)
cli("destroy", "-f", cwd = dir)
