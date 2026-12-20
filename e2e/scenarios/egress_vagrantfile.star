describe("A Vagrantfile says how an isolated machine reaches out (isolation, egress = :proxy, egress_allow and egress_deny, egress_ask): `wei up` brings it up through Ruby and the daemon, the Vagrantfile's allow rules are honoured within the cap and shown as the Vagrantfile's (a person can't delete them), a deny rule always holds, and what the Vagrantfile gets wrong (a transparent way out for a machine with no card, a way out for a machine that is not isolated) is refused naming the setting.")
targets("podman", "host")
requires("incus", "egress")
load("lib/spec.star", "DEBIAN")
load("lib/egress.star", "egress_ready", "egress_path", "egress_rules")

mirror = origin_start(name = "mirror.example.org", kind = "http")
ads = origin_start(name = "ads.example.org", kind = "http")
dir = temp_dir("lab")
write_file(dir + "/Vagrantfile", """
Vagrant.configure("2") do |config|
  config.vm.box = "%s"
  config.vm.define "lab"
  config.vm.provider :incus do |i|
    i.isolation = :alone
    i.egress = :proxy
    i.egress_allow "mirror.example.org", ports: [80], methods: ["GET", "HEAD"]
    i.egress_deny "ads.example.org"
    i.egress_ask = false
  end
end
""" % DEBIAN)
cli("up", cwd = dir)
envs = [x for x in api_request("GET", "/environments")["json"]["metadata"] if x["project_path"] == dir]
assert_eq(len(envs), 1)
e = envs[0]["name"]
egress_ready(e, "lab")

rules = egress_rules(e)
assert_eq(sorted([(x["host"], x["action"], x["source"]) for x in rules]), [("ads.example.org", "deny", "spec"), ("mirror.example.org", "allow", "spec")])

# The allow rule of the Vagrantfile lets the machine through; its methods hold; the deny rule holds.
assert_eq(proxy_http(e, "lab", "http://mirror.example.org/pool/a")["status"], 200)
r = proxy_http(e, "lab", "http://mirror.example.org/pool/a", method = "POST", body = "x")
assert_eq(r["status"], 403, str(r))
r = proxy_http(e, "lab", "http://ads.example.org/")
assert_eq((r["status"], r["egress"]), (403, "denied"), str(r))
assert_eq(origin_requests(ads), [])
# ask is off: a destination nothing says yes to is refused without a question.
r = proxy_http(e, "lab", "http://elsewhere.example.org/")
assert_eq((r["status"], r["egress"]), (403, "denied"), str(r))
assert_eq([p for p in api_request("GET", egress_path(e, "/pending"))["json"]["metadata"] if p["state"] == "waiting"], [])

# The Vagrantfile's rules are changed in the Vagrantfile.
spec_rule = [x for x in rules if x["source"] == "spec"][0]
r = api_request("DELETE", egress_path(e, "/rules/" + spec_rule["id"]))
assert_eq(r["status"], 409, str(r))
assert_eq(r["json"]["metadata"]["code"], "rule_from_vagrantfile")
# The agent wrote the proxy settings in the machine, for apt and for programs that read the environment.
out = guest_exec(e, "lab", "cat /etc/apt/apt.conf.d/99wei-egress; grep https_proxy /etc/environment")["output"]
assert_contains(out, 'Acquire::http::Proxy "http://127.0.0.1:3128";')
assert_contains(out, "https_proxy=http://127.0.0.1:3128")
cli("destroy", "-f", cwd = dir)

# What the Vagrantfile gets wrong is said, with the setting.
bad = temp_dir("bad")
for name, lines, want in [
    ("transparent with alone", "i.isolation = :alone\n    i.egress = :transparent", "/egress/via"),
    ("not isolated", "i.egress = :proxy", "isolation"),
    ("a private address", "i.isolation = :alone\n    i.egress = :proxy\n    i.egress_allow \"10.0.0.0/8\"", "never"),
]:
    write_file(bad + "/Vagrantfile", """
Vagrant.configure("2") do |config|
  config.vm.box = "%s"
  config.vm.provider :incus do |i|
    %s
  end
end
""" % (DEBIAN, lines))
    r = cli("up", cwd = bad, check = False)
    out = r["output"]
    assert_true(r["code"] != 0, name + ": the Vagrantfile was taken: " + out)
    assert_contains(out.lower(), want.lower(), name)
