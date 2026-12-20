describe("The control of isolate_peers_hostile: on open peers (peer_network open) the same attacks all reach the victim (a peer's address and MAC taken, its neighbour entries and the gateway's replaced, a DHCP server's reply and a router advertisement heard, the broadcasts unlimited), which is what the warning of `open` says, and the host holds no port filter for the environment; the peers still reach each other by address, name and zone.")
targets("podman")
requires("incus")
requires("egress")

load("lib/peers.star", "peers_env", "card", "attack", "check_attack", "check_services")
load("lib/egress.star", "zone_of")

envp = peers_env("open")
e = envp["name"]
up(e)
cards = {n: card(e, n) for n in ["a", "b", "c"]}
for n, c in cards.items():
    assert_eq(c["level"], "open", n)
    assert_eq(c["port"], "", n + ": an open card is the card it always was")
assert_eq(sh("nft list ruleset | grep -c 'chain wp'; true")["output"].strip(), "0", "the host holds no port filter for open peers (the table may be there, empty, from an earlier environment)")

# Open peers are the bridge as Incus made it: no static entries, no port that stops flooding, the ageing time of every bridge (300 s).
br = cards["a"]["bridge"]
assert_true("sticky" not in sh("bridge -d fdb show br %s" % br)["output"], "an open network has no static entries of ours")
assert_contains(sh("ip -d link show %s" % br)["output"], "ageing_time 30000", "an open network's bridge keeps the ageing time it had")
assert_true("flood off" not in sh("bridge -d link show 2>&1; true")["output"], "no port of an open network has its flooding off")

check_attack(attack(e), filtered = False)
check_services(e)
zone = zone_of(e)
r = resolver_dns(e, "a", "b." + zone)
assert_eq((r["rcode"], r["answers"]), ("NOERROR", [cards["b"]["address"]]), str(r))
destroy(e)
