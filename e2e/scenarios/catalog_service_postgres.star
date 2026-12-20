describe("The catalog's wei/postgres (17, the default, with every check; then 18, 16, 15 and 19 with the build, the first boot, the version and a client's query) is built on a real Incus (the build reaches the packages of Debian, the PostgreSQL repository and its key, and nothing else), a machine made from it makes its cluster at its first start with a password the daemon made, and a second machine that is a member of the credentials volume installs psql and reads a row with the url from the projected secret. The password is on the machines' tmpfs and in no log, answer or record.")
targets("podman", "host")
requires("incus", "egress", "internet")

load("lib/spec.star", "DEBIAN")

def meta(r):
    assert_eq(r["status"], 200, str(r))
    return r["json"]["metadata"]

# The three origins of the recipe's egress list, each a seam that passes the bytes to the real server and records that it was used.
debian = origin_start(name = "deb.debian.org", kind = "forward", port = 80, extra = "deb.debian.org:80")
pgdg = origin_start(name = "apt.postgresql.org", kind = "forward", port = 443, extra = "apt.postgresql.org:443")
key = origin_start(name = "www.postgresql.org", kind = "forward", port = 443, extra = "www.postgresql.org:443")

pg = [x for x in catalog_list() if x["name"] == "postgres"][0]
assert_true(not [b for b in pg["boxes"] if b["built"]])
assert_eq(pg["egress"], ["deb.debian.org:80,443", "apt.postgresql.org:443", "www.postgresql.org:443"])
# Newest first; 17 stays the default (the version that Debian 13 ships as "postgresql"). These are the versions that upstream supports
# (https://www.postgresql.org/support/versioning/, 2026-12-25) and that PGDG has for Debian 13 on both architectures.
assert_eq([v["version"] for v in pg["versions"]], ["19", "18", "17", "16", "15"])
assert_eq([v["version"] for v in pg["versions"] if v["default"]], ["17"])

# The build of a version (wei/postgres is the default, 17; wei/postgres-18 is 18) is started and not waited for: see the loop at the end.
def start_build(ver):
    return catalog_build("postgres", wait = False, version = ver)

# What the finished build `op` of version "ver" says. Only the first build checks that the builds used every destination of the egress list
# (the origins keep counting across builds, so this is asked before the next build starts).
def built(op, ver, first):
    done = op_wait(op, timeout = 1800)
    assert_eq(done["status"], "succeeded", "the build of " + ver + ": " + str(done.get("error", "")) + "\n" + done["output"][-3000:])
    assert_contains(done["output"], "The key has the fingerprint B97B0AFCAA1A47F044F244A07FCC7D46ACCC4CF8")
    assert_contains(done["output"], "Installing postgresql-" + ver)
    assert_contains(done["output"], "postgres: done")
    if first:
        # Everything on the list was used, and nothing else could be (the build would have failed).
        for name, o in [("deb.debian.org", debian), ("apt.postgresql.org", pgdg), ("www.postgresql.org", key)]:
            assert_true(len(origin_requests(o)) > 0, name + " is on the egress list and the build never used it")
            log("%s: %d connections, snis %s" % (name, len(origin_requests(o)), sorted({r.get("sni", ""): 1 for r in origin_requests(o)}.keys())))

# One pass of the checks for the box "box" of version "ver", which is built.
def exercise(ver, box, full):
    # The environment is made the way a Vagrantfile does: the app machine names the credentials volume.
    dir = temp_dir("lab" + ver)
    write_file(dir + "/Vagrantfile", """
Vagrant.configure("2") do |config|
  config.vm.box = "%s"
  config.vm.define "db" do |m|
    m.vm.box = "%s"
    m.vm.provider :incus do |i|
      i.parameter "database", "shop"
    end
  end
  config.vm.define "app" do |m|
    m.vm.provider :incus do |i|
      i.volume "db-credentials", kind: :secret, path: "/srv/secrets/db"
    end
  end
end
""" % (DEBIAN, box))
    up_out = cli("up", cwd = dir, timeout = 1500)
    e = [x for x in meta(api_request("GET", "/environments")) if x["project_path"] == dir][0]["name"]
    assert_contains(up_out["output"], "Making the cluster " + ver + "/main")
    assert_contains(up_out["output"], "postgres: ready for app on shop")

    def db():
        return [x for x in env_get(e)["machines"] if x["name"] == "db"][0]
    unit = "postgresql@%s-main" % ver
    retry(lambda: assert_eq(db()["service"]["state"], "ready"), timeout = 120)
    s = db()["service"]
    assert_true(s["connection"].startswith("postgres://app@"), s["connection"])
    assert_true(s["connection"].endswith(":5432/shop"), s["connection"])
    host = s["connection"].split("@")[1].split(":")[0]

    # The server is the version that was asked for, and its folders and unit have its number.
    sv = guest_exec(e, "db", "cd / && runuser -u postgres -- psql -Atc 'show server_version'")["output"].strip()
    assert_true(sv.startswith(ver + "."), "server_version of " + ver + " is: " + sv)
    assert_contains(guest_exec(e, "db", "ls -d /etc/postgresql/%s/main /var/lib/postgresql/%s/main" % (ver, ver))["output"], "/var/lib/postgresql/%s/main" % ver)
    assert_eq(guest_exec(e, "db", "systemctl is-active " + unit)["output"].strip(), "active")
    log("PostgreSQL %s: data_checksums %s" % (ver, guest_exec(e, "db", "cd / && runuser -u postgres -- psql -Atc 'show data_checksums'")["output"].strip()))

    pw = guest_file(e, "db", "/mnt/volumes/db-credentials/password")
    assert_eq((pw["fstype"], pw["mode"]), ("tmpfs", "400"))
    secret = pw["content"]
    assert_true(len(secret) >= 24)
    assert_eq(guest_file(e, "app", "/srv/secrets/db/password")["content"], secret)
    if full:
        # The disk has no copy of the password (the volume is a tmpfs in both machines).
        on_disk = guest_exec(e, "db", "grep -rIl '%s' /etc /var /root /home /opt /usr/local /srv 2>/dev/null | grep -v '^/mnt/volumes' || true" % secret)["output"].strip()
        assert_eq(on_disk, "", "the password is in files of the machine's disk: " + on_disk)
        # The server: listens on every interface, wants a password from the network (scram-sha-256), the cluster has the right locale.
        out = guest_exec(e, "db", "cd / && runuser -u postgres -- psql -Atc 'show listen_addresses; show password_encryption; show server_encoding'")["output"].split()
        assert_eq(out, ["*", "scram-sha-256", "UTF8"])
        assert_contains(guest_exec(e, "db", "grep -c 'samenet scram-sha-256' /etc/postgresql/%s/main/pg_hba.conf" % ver)["output"], "1")

    # The app machine installs psql (its own network is open) and reads a row with the url from the projected secret.
    guest_exec(e, "app", "apt-get update -qq && DEBIAN_FRONTEND=noninteractive apt-get install -y -qq postgresql-client", timeout = 600)
    row = guest_exec(e, "app", "psql \"$(cat /srv/secrets/db/url)\" -Atc \"select 'hello ' || current_user || ' on ' || current_database()\"")
    assert_eq(row["output"].strip(), "hello app on shop")
    if not full:
        cli("destroy", "-f", cwd = dir)
        return

    # What the agent's readiness probes cost the server's log (measured here, and said in docs/catalog.md): nothing. The server has been up
    # for a while, and the agent has asked pg_isready at least once; the log has the start and no other line.
    slog = guest_exec(e, "db", "journalctl -u %s --no-pager -o cat" % unit)["output"]
    log("the server's log (%s):\n%s" % (ver, slog))
    assert_not_contains(slog, "FATAL")
    assert_not_contains(slog, "connection")
    assert_not_contains(slog, secret)
    # Without the password the server refuses, and the refusal says why.
    bad = guest_exec(e, "app", "PGPASSWORD=wrong psql -h %s -U app shop -Atc 'select 1' 2>&1 || true" % host)["output"]
    assert_contains(bad, "password authentication failed")

    # Nothing shows the password; the first boot's output is in the operation.
    for what, text in [
        ("the CLI's output", up_out["output"]),
        ("the environment", json.encode(env_get(e))),
        ("the volume", json.encode(api_request("GET", "/environments/%s/volumes/db-credentials" % e)["json"])),
        ("the operations", json.encode(api_request("GET", "/operations")["json"])),
        ("the change log", json.encode(api_request("GET", "/changes?environment=" + e + "&limit=500")["json"])),
        ("the daemon's log", daemon_log("all")),
        ("the instance's configuration", incus("config", "show", db()["instance"])["output"]),
    ]:
        assert_not_contains(text, secret, what + " has the password")

    # The first boot runs once: a restart of the machine keeps the data and the password, and the service is ready again.
    guest_exec(e, "app", "psql \"$(cat /srv/secrets/db/url)\" -qc 'create table kept (n int); insert into kept values (7)'")
    cli("halt", cwd = dir)
    cli("up", cwd = dir, timeout = 600)
    retry(lambda: assert_eq(db()["service"]["state"], "ready"), timeout = 120)
    assert_eq(guest_file(e, "db", "/mnt/volumes/db-credentials/password")["content"], secret)
    assert_eq(guest_exec(e, "app", "psql \"$(cat /srv/secrets/db/url)\" -Atc 'select n from kept'")["output"].strip(), "7")

    # The service stops: the machine says so, and says it is ready when it is back; the change log has the two changes and no text of the guest's.
    guest_exec(e, "db", "systemctl stop " + unit)
    retry(lambda: assert_ne(db()["service"]["state"], "ready"), timeout = 60)
    guest_exec(e, "db", "systemctl start " + unit)
    retry(lambda: assert_eq(db()["service"]["state"], "ready"), timeout = 120)
    log_entries = meta(api_request("GET", "/changes?environment=" + e + "&kind=service&limit=50"))["entries"]
    assert_true([x for x in log_entries if x["action"] == "ready"], str(log_entries))
    assert_true([x for x in log_entries if x["action"] == "not_ready"], str(log_entries))
    cli("destroy", "-f", cwd = dir)

# The builds run one at a time, and the machines of a pass need only their own box, so the build of the next version runs while the machines
# of this one are made and tested (that takes about as long as a build). The default version is first, with every check; then the other
# versions upstream supports: the build, the first boot (a cluster of that version, data checksums on from 18), the version the server
# says, and a client's query with the projected url.
versions = [("17", "wei/postgres"), ("19", "wei/postgres-19"), ("15", "wei/postgres-15"), ("18", "wei/postgres-18"), ("16", "wei/postgres-16")]
build = start_build(versions[0][0])
for i, v in enumerate(versions):
    built(build, v[0], i == 0)
    if i + 1 < len(versions):
        build = start_build(versions[i + 1][0])
    exercise(v[0], v[1], i == 0)
