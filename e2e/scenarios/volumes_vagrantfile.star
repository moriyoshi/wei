describe("A Vagrantfile declares the volumes its machines are members of (i.volume \"data\", size:, path:, access:, mount:): `wei up` makes them, the machines that name one make one volume, a person can't change what the Vagrantfile says, a volume it stops declaring stays as the person's, and what it gets wrong (contents, secret-like keys, disagreeing sizes) is refused naming the setting.")
targets("fake", "podman", "host")
requires()
load("lib/spec.star", "DEBIAN")

def vf(body):
    return """
Vagrant.configure("2") do |config|
  config.vm.box = "%s"
  config.vm.define "web" do |m|
    m.vm.provider :incus do |i|
      %s
    end
  end
  config.vm.define "db" do |m|
    m.vm.provider :incus do |i|
      i.volume "shared", size: "64MiB", access: :ro
    end
  end
end
""" % (DEBIAN, body)

dir = temp_dir("lab")
write_file(dir + "/Vagrantfile", vf('i.volume "shared", size: "64MiB", path: "/srv/shared"\n      i.volume "cache", size: "32MiB", mount: :on_demand'))
cli("up", cwd = dir)
envs = [x for x in api_request("GET", "/environments")["json"]["metadata"] if x["project_path"] == dir]
assert_eq(len(envs), 1)
e = envs[0]["name"]

vs = {v["name"]: v for v in api_request("GET", "/environments/%s/volumes" % e)["json"]["metadata"]}
assert_eq(sorted(vs.keys()), ["cache", "shared"])
assert_eq(vs["shared"]["source"], "vagrantfile")
assert_eq(sorted([(m["machine"], m["access"], m["path"]) for m in vs["shared"]["members"]]), [("db", "ro", "/mnt/volumes/shared"), ("web", "rw", "/srv/shared")])
assert_eq([(m["machine"], m["mount"]) for m in vs["cache"]["members"]], [("web", "on_demand")])

# A person can't change what the Vagrantfile says.
r = api_request("DELETE", "/environments/%s/volumes/shared/members/web" % e)
assert_eq(r["status"], 409, str(r))
assert_eq(r["json"]["metadata"]["code"], "member_from_vagrantfile")

# The Vagrantfile stops declaring `cache`: it stays, as the person's.
write_file(dir + "/Vagrantfile", vf('i.volume "shared", size: "64MiB", path: "/srv/shared"'))
cli("up", cwd = dir)
v = api_request("GET", "/environments/%s/volumes/cache" % e)["json"]["metadata"]
assert_eq(v["source"], "person")
assert_eq(v["members"], [])
cli("destroy", "-f", cwd = dir)

# What the Vagrantfile gets wrong is said, with the setting.
bad = temp_dir("bad")
for name, lines, want in [
    ("a value", 'i.volume "tok", value: "hunter2"', "volume tok value"),
    ("a password", 'i.volume "tok", password: "hunter2"', "volume tok password"),
    ("a size", 'i.volume "shared", size: "2MiB"', "size"),
    ("an option", 'i.volume "shared", colour: "red"', "colour"),
    ("a path", 'i.volume "shared", path: "/etc/shared"', "path"),
]:
    write_file(bad + "/Vagrantfile", vf(lines))
    r = cli("up", cwd = bad, check = False)
    out = r["output"]
    assert_true(r["code"] != 0, name + ": the Vagrantfile was taken: " + out)
    assert_contains(out, want, name)
    assert_not_contains(out, "hunter2", name + ": a secret was printed")
