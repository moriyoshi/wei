describe("A Vagrantfile gives the rules between its machines (peer_rules, peer_default in the provider block; `wei up` reads them through Ruby): peer_default :deny makes the environment restricted and the person can't open it (409 mode_from_vagrantfile), the Vagrantfile's allow rule lets one machine reach one port and nothing else, its deny rule holds, the rules are listed as the Vagrantfile's, declared by their machine, and can't be deleted (409 rule_from_vagrantfile), `egress.spec_rules` propose and ignore keep the allow rules out of the host's table (shown as held) while a deny rule and peer_default :deny still hold, `wei egress adopt` makes the allow rules the person's own and they stay when the Vagrantfile drops them, and what a Vagrantfile gets wrong (allow rules without peer_default :deny, peer_rules on peers that are not routed, a machine that is not one, a peer_default that the machines do not share) is refused naming the key. The control: the same connections before the rules are in the host's table (an environment with none) connect.")
targets("podman")
requires("incus")
requires("egress")
requires("daemon-config")

load("lib/spec.star", "DEBIAN", "http_server_script")
load("lib/peers.star", "put_script")

def vagrantfile(machines, extra = ""):
    """A Vagrantfile of machines on one isolated network with no way out; each is (name, port, lines of its provider block)."""
    out = 'Vagrant.configure("2") do |config|\n  config.vm.box = "%s"\n' % DEBIAN
    for name, port, block in machines:
        script = http_server_script(port, "hello-from-" + name)
        out += '  config.vm.define "%s" do |m|\n    m.vm.provision "shell", inline: <<-\'SH\'\n%s\n    SH\n    m.vm.provider :incus do |i|\n      i.isolation = :peers\n      i.peer_network = :routed\n      i.egress = :none\n%s\n    end\n  end\n' % (name, script, block)
    return out + "end\n"

def env_of(dir):
    envs = [x for x in api_request("GET", "/environments")["json"]["metadata"] if x["project_path"] == dir]
    assert_eq(len(envs), 1)
    return envs[0]["name"]

def peers(e):
    r = api_request("GET", "/environments/%s/peers" % e)
    assert_eq(r["status"], 200, str(r["json"]))
    return r["json"]["metadata"]

def addr(e, name):
    return json.decode(incus_query("/1.0/instances/" + instance(e, name))["config"]["user.wei.egress"])["address"]

def tcp(e, who, host, port):
    return guest_exec(e, who, "timeout 4 bash -c 'exec 3<>/dev/tcp/%s/%d' 2>/dev/null && echo open || echo blocked" % (host, port))["output"].strip()

def rules_by(e):
    return {x["id"]: x for x in api_request("GET", "/environments/%s/peers/rules" % e)["json"]["metadata"]}

# ---- the control: the same Vagrantfile with no rules and no default: every pair connects ---------------------------------------------------
dir = temp_dir("plain")
write_file(dir + "/Vagrantfile", vagrantfile([("web", 8080, ""), ("db", 8081, "")]))
cli("up", cwd = dir)
e0 = env_of(dir)
assert_eq((peers(e0)["mode"], peers(e0)["rules"]), ("open", []))
assert_eq(tcp(e0, "web", addr(e0, "db"), 8081), "open", "the control: web reaches db with no rule")
assert_eq(tcp(e0, "db", addr(e0, "web"), 8080), "open", "the control: db reaches web")
cli("destroy", "-f", cwd = dir)

# ---- peer_default :deny with one allow rule and one deny rule (honor, the default) ------------------------------------------------------------
dir = temp_dir("closed")
both = """      i.peer_default = :deny"""
write_file(dir + "/Vagrantfile", vagrantfile([
    ("web", 8080, both + """\n      i.peer_rules = ["web -> db:8081", { from: "web", to: "db", ports: [9999], action: :deny }]"""),
    ("db", 8081, both),
    ("cache", 8082, both),
]))
cli("up", cwd = dir)
e = env_of(dir)
web, db, cache = addr(e, "web"), addr(e, "db"), addr(e, "cache")
pol = peers(e)
assert_eq((pol["mode"], pol["mode_source"], pol["state"]), ("restricted", "vagrantfile", "enforced"), str(pol))
rs = pol["rules"]
assert_eq(sorted([(x["action"], x["from"], x["to"], x["source"], x["declared_by"]) for x in rs]), [("allow", "web", "db", "vagrantfile", "web"), ("deny", "web", "db", "vagrantfile", "web")], str(rs))
assert_true(all([x.get("held", "") == "" for x in rs]), "under honor nothing is held: " + str(rs))
assert_eq(tcp(e, "web", db, 8081), "open", "the Vagrantfile's allow rule: web reaches db:8081")
assert_eq(tcp(e, "db", web, 8080), "blocked", "peer_default :deny: db does not reach web")
assert_eq(tcp(e, "web", cache, 8082), "blocked", "nor web the cache")
assert_eq(tcp(e, "cache", db, 8081), "blocked", "nor cache db")
assert_eq(tcp(e, "web", db, 9999), "blocked", "the deny rule holds")
out = cli("peers", "--env", e)["output"]
assert_contains(out, "Vagrantfile, from web")
assert_contains(out, "peer_default :deny")
# the rules of the Vagrantfile are changed in the Vagrantfile, and a person can't open what it closes
allow = [x for x in rs if x["action"] == "allow"][0]
r = api_request("DELETE", "/environments/%s/peers/rules/%s" % (e, allow["id"]))
assert_eq((r["status"], r["json"]["metadata"]["code"]), (409, "rule_from_vagrantfile"), str(r))
r = api_request("PUT", "/environments/%s/peers/mode" % e, body = {"mode": "open"})
assert_eq((r["status"], r["json"]["metadata"]["code"]), (409, "mode_from_vagrantfile"), str(r))
assert_eq(tcp(e, "db", web, 8080), "blocked", "still closed")
# a person adds a rule beside them
mine = api_request("POST", "/environments/%s/peers/rules" % e, body = {"from": "cache", "to": "db", "ports": [{"from": 8081}]})
assert_eq(mine["status"], 200, str(mine))
assert_eq(mine["json"]["metadata"]["source"], "person")
assert_eq(tcp(e, "cache", db, 8081), "open", "a person's rule beside the Vagrantfile's")
# the Vagrantfile is changed: another allow rule, and the deny rule gone; `up` again replaces the set
write_file(dir + "/Vagrantfile", vagrantfile([
    ("web", 8080, both + """\n      i.peer_rules = ["web -> db:8081", "db -> web:8080"]"""),
    ("db", 8081, both),
    ("cache", 8082, both),
]))
cli("up", cwd = dir)
assert_eq(tcp(e, "db", web, 8080), "open", "the new rule of the Vagrantfile")
assert_eq(tcp(e, "web", db, 9999), "blocked", "9999 was never allowed; the deny rule is gone, the default holds")
assert_eq(sorted([(x["action"], x["to"], x["source"]) for x in peers(e)["rules"] if x["source"] == "vagrantfile"]), [("allow", "db", "vagrantfile"), ("allow", "web", "vagrantfile")])
# the log of changes says who
chg = api_request("GET", "/changes?environment=" + e + "&kind=peer-rule&limit=500")["json"]["metadata"]["entries"]
assert_true(("sync_add", "vagrantfile") in [(x["action"], x["by_class"]) for x in chg], str(chg))
cli("destroy", "-f", cwd = dir)

# ---- egress.spec_rules: propose and ignore keep the allow rules out of the host's table; a deny rule and peer_default :deny hold -----------------------
for mode in ["propose", "ignore"]:
    daemon_config("egress:\n  spec_rules: %s\n" % mode)
    wait_ready()
    dir = temp_dir(mode)
    write_file(dir + "/Vagrantfile", vagrantfile([
        ("web", 8080, both + """\n      i.peer_rules = ["web -> db:8081", { from: "db", to: "cache", action: :deny }]"""),
        ("db", 8081, both),
        ("cache", 8082, both),
    ]))
    cli("up", cwd = dir)
    e = env_of(dir)
    web, db, cache = addr(e, "web"), addr(e, "db"), addr(e, "cache")
    pol = peers(e)
    assert_eq((pol["mode"], pol["mode_source"]), ("restricted", "vagrantfile"), "peer_default :deny always holds: " + str(pol))
    held = {x["action"]: x.get("held", "") for x in pol["rules"]}
    assert_true(held["allow"].startswith("proposed" if mode == "propose" else "ignored"), "the allow rule is held: " + str(held))
    assert_eq(held["deny"], "", "a deny rule is in force")
    assert_eq(tcp(e, "web", db, 8081), "blocked", "the allow rule is not in the host's table under " + mode)
    assert_true('comment "%s"' % [x for x in pol["rules"] if x["action"] == "allow"][0]["id"] not in sh("nft list table inet wei_isolate")["output"], "the host has no such rule")
    if mode == "propose":
        r = api_request("POST", "/environments/%s/egress/adopt" % e)
        assert_eq((r["status"], r["json"]["metadata"]["peer_rules"]), (200, 1), str(r))
        assert_eq(tcp(e, "web", db, 8081), "open", "adopted: the rule is in force")
        mine = [x for x in peers(e)["rules"] if x["action"] == "allow"][0]
        assert_eq((mine["source"], mine.get("declared_by", "")), ("person", ""), str(mine))
        # a Vagrantfile that no longer lists it leaves the person's rule where it is
        write_file(dir + "/Vagrantfile", vagrantfile([("web", 8080, both), ("db", 8081, both), ("cache", 8082, both)]))
        cli("up", cwd = dir)
        assert_eq(tcp(e, "web", db, 8081), "open", "an adopted rule stays when the Vagrantfile drops it")
    cli("destroy", "-f", cwd = dir)
daemon_config("egress:\n  spec_rules: honor\n")
wait_ready()

# ---- what a Vagrantfile gets wrong is refused, naming the key --------------------------------------------------------------------------------------------------
bad = temp_dir("bad")
for name, machines, want in [
    ("allow rules without peer_default :deny", [("web", 8080, '      i.peer_rules = ["web -> db:8081"]'), ("db", 8081, "")], "peer_default"),
    ("a machine that is not one", [("web", 8080, both + '\n      i.peer_rules = ["web -> nobody:8081"]'), ("db", 8081, both)], "nobody"),
    ("a peer_default that the machines do not share", [("web", 8080, both), ("db", 8081, "")], "peer_default"),
    ("a default that is not one", [("web", 8080, "      i.peer_default = :maybe")], "peer_default"),
    ("a rule that is not one", [("web", 8080, both + '\n      i.peer_rules = ["web -> db:http"]'), ("db", 8081, both)], "peer_rules"),
]:
    write_file(bad + "/Vagrantfile", vagrantfile(machines))
    r = cli("up", cwd = bad, check = False)
    assert_true(r["code"] != 0, name + ": the Vagrantfile was taken: " + r["output"])
    assert_contains(r["output"].lower(), want.lower(), name)
# peer_rules on peers that are not routed
write_file(bad + "/Vagrantfile", vagrantfile([("web", 8080, both + '\n      i.peer_rules = ["web -> db:8081"]'), ("db", 8081, both)]).replace("i.peer_network = :routed", "i.peer_network = :filtered"))
r = cli("up", cwd = bad, check = False)
assert_true(r["code"] != 0, "filtered peers took rules: " + r["output"])
assert_contains(r["output"], "peer_rules")
