describe("A computer with only keys of environments, and no host-wide key at all: the program runs without one, the machines of an environment that has a key join with it, and the machines of an environment without a key say that there is no key for the environment or the host (they do not wait for a sign-in link and do not contact the network). A key set for that environment afterwards is enough: no restart, no enabling again.")
targets("podman")
requires("incus", "daemon-control", "tailnet")

load("lib/spec.star", "machine")
load("lib/tailnet.star", "tn_no_leaks")

KA = "tskey-auth-kSENTINELa-aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
KB = "tskey-auth-kSENTINELb-bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb"

ea = env_put([machine("app")])["name"]
eb = env_put([machine("db")])["name"]
up(ea)
up(eb)
tailnet_start(host_key = False)
assert_eq(tailnet_overview()["auth_key_set"], False, "there is no host-wide key")

def view(env, name):
    for m in tailnet_overview()["machines"]:
        if m["environment"] == env and m["machine"] == name:
            return m
    fail("%s/%s is not in the overview" % (env, name))

def online(node):
    return tailnet_call("node_online", target = node)["text"] == "online"

# The control server accepts key A only.
tailnet_call("require_key", data = KA)
tailnet_env_key(ea, KA)
na = tailnet_enable(ea, "app")["node"]
retry(lambda: assert_eq(view(ea, "app").get("key"), "environment"), timeout = 30, every = 1)
assert_true(online(na), "the machine of the environment with a key joined, with no host-wide key")

# An environment with no key, and no host key: it says so, and nothing joins.
nb = tailnet_enable(eb, "db", wait = False)["node"]
def says_no_key():
    m = view(eb, "db")
    assert_eq(m["state"], "error", "state: %s" % m)
    assert_true("no key for this environment or host" in m["message"], "the message: %s" % m["message"])
    assert_true(("--env %s" % eb) in m["message"], "and what to do: %s" % m["message"])
retry(says_no_key, timeout = 60, every = 1)
assert_true(not online(nb), "no device was made")
log_text = tailnet_logs()
assert_true("To start this tsnet server" not in log_text, "no sign-in link was asked for")

# A key for that environment: it joins, without enabling it again.
tailnet_call("require_key", data = KB)
tailnet_env_key(eb, KB)
retry(lambda: assert_true(online(nb), "joins once its environment has a key"), timeout = 90, every = 1)
retry(lambda: assert_eq(view(eb, "db").get("key"), "environment"), timeout = 30, every = 1)
assert_eq(tailnet_call("key_seen", data = KA)["number"], 0, "key A is in no log or device folder")
assert_eq(tailnet_call("key_seen", data = KB)["number"], 0, "key B is in no log or device folder")
tn_no_leaks()
