describe("Names of the tailnet resolve in a machine (systemd-resolved, over D-Bus, only for the tailnet's domain), the machine's other lookups are never changed, and neither depends on the host program being there.")
targets("podman")
requires("incus", "daemon-control", "tailnet")

load("lib/spec.star", "machine")
load("lib/tailnet.star", "tn_peer", "guest_lookup", "guest_serve", "tn_no_leaks", "SUFFIX")

env = env_put([machine("web")])
e = env["name"]
up(e)
tailnet_start()
laptop = tn_peer("laptop")

before = guest_exec(e, "web", "cat /etc/resolv.conf; echo ---; resolvectl status 2>&1 | head -30; echo ---; cat /etc/nsswitch.conf | grep hosts", check = False)["output"]
log("the machine's resolver before:\n" + before)
has_resolved = guest_exec(e, "web", "systemctl is-active systemd-resolved", check = False)["output"].strip() == "active"
local_before = guest_lookup(e, "web", "localhost")["addrs"]
self_before = guest_lookup(e, "web", "web")["addrs"]
assert_true(len(local_before) > 0, "the machine resolves localhost")

m = tailnet_enable(e, "web")
fqdn = "laptop." + SUFFIX
st = guest_exec(e, "web", "resolvectl status wei0 2>&1", check = False)["output"]
log("resolvectl status wei0:\n" + st)
if not has_resolved:
    # Anything but systemd-resolved is left as it is, and the link says so.
    assert_true(guest_lookup(e, "web", fqdn)["addrs"] == [], "without systemd-resolved nothing sends names to the network")
    after = guest_exec(e, "web", "cat /etc/resolv.conf", check = False)["output"]
    assert_true(after in before, "/etc/resolv.conf was not touched")
else:
    assert_true("100.100.100.100" in st or "fd7a:115c:a1e0::53" in st, "the link's DNS server is the network's resolver:\n" + st)
    assert_true(SUFFIX in st, "the link's domain is the tailnet's:\n" + st)
    r = guest_lookup(e, "web", fqdn)
    assert_true(laptop["ip4"] in r["addrs"], "the peer's name resolves to its address: %s -> %s" % (fqdn, r["addrs"]))
    log("%s -> %s in %d ms" % (fqdn, r["addrs"], int(r["seconds"] * 1000)))
    # The peer's MagicDNS name to the machine's name, the other way: the peer finds the machine by name.
    guest_serve(e, "web", "tcp", 7001)
    where = tailnet_call("peer_resolve", peer = "laptop", target = "web-%s.%s" % (e, SUFFIX))["text"]
    assert_true(m["ip4"] in where or m["ip6"] in where.replace("[", "").replace("]", ""), "the peer reaches the machine by name: " + where)
    # Other lookups: untouched. (resolved is only asked about the tailnet's own domain on this link.)
    assert_eq(guest_lookup(e, "web", "localhost")["addrs"], local_before)
    assert_eq(guest_lookup(e, "web", "web")["addrs"], self_before)
    if CAPS["internet"]:
        ext = guest_lookup(e, "web", "images.linuxcontainers.org")
        assert_true(len(ext["addrs"]) > 0, "an outside name still resolves")
    # A name under the tailnet's domain that does not exist: an answer, not a hang.
    nx = guest_lookup(e, "web", "nobody." + SUFFIX)
    assert_eq(nx["addrs"], [])
    assert_true(nx["seconds"] < 8, "an unknown name of the tailnet fails in %d ms" % int(nx["seconds"] * 1000))

    # The host program is away: the tailnet's names fail at once, everything else is as it was.
    tailnet_call("program", target = "kill")
    retry(lambda: assert_true(not guest_exec(e, "web", "ping -c 1 -W 1 %s >/dev/null 2>&1 && echo up || echo down" % laptop["ip4"], check = False)["output"].strip() == "up"), timeout = 20, every = 1)
    away = guest_lookup(e, "web", fqdn)
    log("while the program is away: %s -> %s in %d ms" % (fqdn, away["addrs"], int(away["seconds"] * 1000)))
    assert_true(away["seconds"] < 15, "the tailnet's names fail within %d ms (not a long timeout)" % int(away["seconds"] * 1000))
    assert_eq(guest_lookup(e, "web", "localhost")["addrs"], local_before)
    if CAPS["internet"]:
        ext = guest_lookup(e, "web", "images.linuxcontainers.org")
        assert_true(len(ext["addrs"]) > 0 and ext["seconds"] < 5, "an outside name resolves as fast as before while the program is away: %d ms" % int(ext["seconds"] * 1000))
    tailnet_call("program", target = "start")
    retry(lambda: assert_true(laptop["ip4"] in guest_lookup(e, "web", fqdn)["addrs"]), timeout = 60, every = 2)

    # Disabled: the link and its DNS settings are gone, the resolver is as it was.
    tailnet_disable(e, "web")
    gone = guest_exec(e, "web", "resolvectl status wei0 2>&1; true", check = False)["output"]
    assert_true("Unknown interface" in gone or "No such device" in gone or "Failed" in gone or gone.strip() == "", "no resolver settings for a link that is gone: " + gone)
    assert_eq(guest_lookup(e, "web", fqdn)["addrs"], [])
    assert_eq(guest_lookup(e, "web", "localhost")["addrs"], local_before)
tn_no_leaks()
