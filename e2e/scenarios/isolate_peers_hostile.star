describe("On filtered peers (the default of isolation peers) a hostile machine that sends frames of its own making, with another's IP address, another's MAC address, another's address in an ARP request (a peer's and the gateway's), a DHCP server's reply (to one, to all), an IPv6 router advertisement and thousands of broadcasts, is heard by its peers only as itself, a DHCP client and a talker within the limit; its peers reach it and each other by address, by name and through the zone's names as before; the host holds one chain per port, which comes back with the machine and the program, goes with the machine, and without which the machine is not started.")
targets("podman")
requires("incus")
requires("egress")

load("lib/peers.star", "peers_env", "card", "attack", "check_attack", "check_services")
load("lib/egress.star", "zone_of")

envp = peers_env()   # peer_network says nothing: filtered is the default
e = envp["name"]
up(e)

# --- the host holds one chain per port, by the name of the interface ---------------------------------------------
cards = {n: card(e, n) for n in ["a", "b", "c"]}
for n, c in cards.items():
    assert_eq(c["level"], "filtered", n)
    assert_matches(c["port"], "^wp[0-9a-f]{10}$", n + ": the card has a name of its own for the host's end")
    assert_eq(c["port_name"], c["port"], n + ": the interface of the machine is the one that was named")
ports = sh("nft list table netdev wei_ports")["output"]
for c in cards.values():
    assert_contains(ports, "chain " + c["port"], "a chain for the port")
    assert_contains(ports, "ether saddr != ", "pins the MAC")
assert_true(sh("nft list ruleset | grep -c 'table netdev wei_ports'")["output"].strip() == "1", "one table of ours")

# --- the attack, the services ----------------------------------------------------------------------------------
check_attack(attack(e), filtered = True)
check_services(e)
zone = zone_of(e)
for who, target in [("a", "b"), ("a", "c"), ("c", "b")]:
    r = resolver_dns(e, who, target + "." + zone)
    assert_eq((r["rcode"], r["answers"]), ("NOERROR", [cards[target]["address"]]), "%s resolves %s through the agent: %s" % (who, target, str(r)))

# --- the chain comes back with the machine, goes with it, and the program makes it again -------------------------
halt(e, machines = ["a"])
retry(lambda: assert_true("chain " + cards["a"]["port"] not in sh("nft list table netdev wei_ports")["output"], "a stopped machine has no interface, and so no chain"), timeout = 30)
assert_contains(sh("nft list table netdev wei_ports")["output"], "chain " + cards["b"]["port"], "the others keep theirs")
up(e, machines = ["a"])
assert_contains(sh("nft list table netdev wei_ports")["output"], "chain " + cards["a"]["port"], "back with the machine")
check_attack(attack(e), filtered = True)

sh("systemctl restart wei-isolate")
retry(lambda: assert_contains(sh("nft list table netdev wei_ports")["output"], "chain " + cards["c"]["port"]), timeout = 30)
# A table taken away (by a person, by something else) is made again by the program, from the list the daemon sent.
sh("nft delete table netdev wei_ports")
retry(lambda: assert_contains(sh("nft list table netdev wei_ports")["output"], "chain " + cards["b"]["port"]), timeout = 40, every = 2)

# --- no machine is started on a port that the host does not hold -------------------------------------------------
halt(e, machines = ["a"])
sh("systemctl stop wei-isolate; nft delete table netdev wei_ports; nft delete table inet wei_isolate")
r = op_wait(up(e, machines = ["a"], wait = False), want = "failed")
assert_contains(r["error"], "wei-isolate", "the refusal says what to look at")
assert_eq(status(e, "a")["state"], "poweroff", "the machine was not started")
sh("systemctl start wei-isolate")
retry(lambda: assert_contains(sh("nft list table netdev wei_ports")["output"], "chain " + cards["b"]["port"]), timeout = 40, every = 2)
up(e, machines = ["a"])
assert_eq(status(e, "a")["state"], "running")
check_attack(attack(e), filtered = True)

# --- destroy takes the chain away -----------------------------------------------------------------------------
destroy(e, machines = ["a"])
retry(lambda: assert_true("chain " + cards["a"]["port"] not in sh("nft list table netdev wei_ports")["output"]), timeout = 30)
destroy(e)
retry(lambda: assert_true("chain wp" not in sh("nft list ruleset")["output"], "nothing of the environment is left in the host's tables"), timeout = 30)
