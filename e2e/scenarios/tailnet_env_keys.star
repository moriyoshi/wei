describe("An environment can have an auth key of its own. Its machines join with it; the machines of an environment without one join with the host-wide key. The control server accepts one key at a time, so each environment shows that its own key is the one used. A refused key is reported as the environment's or the host's, never as the key. The key is kept by the host program in a 0600 file, is never in a log, an overview or an error, and goes with the environment.")
targets("podman")
requires("incus", "daemon-control", "tailnet")

load("lib/spec.star", "machine")
load("lib/tailnet.star", "tn_no_leaks")

# Sentinels: they must be found nowhere but the program's key folder.
KA = "tskey-auth-kSENTINELa-aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
KB = "tskey-auth-kSENTINELb-bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb"

ea = env_put([machine("app")])["name"]
eb = env_put([machine("db")])["name"]
ec = env_put([machine("plain")])["name"]
up(ea)
up(eb)
up(ec)
tailnet_start()

def view(env, name):
    for m in tailnet_overview()["machines"]:
        if m["environment"] == env and m["machine"] == name:
            return m
    fail("%s/%s is not in the overview" % (env, name))

def online(node):
    return tailnet_call("node_online", target = node)["text"] == "online"

# 1. Environment A has key A, and the control server wants key A.
tailnet_call("require_key", data = KA)
k = tailnet_env_key(ea, KA)
assert_true(k["auth_key_set"] and k["held"], "the host program holds it: %s" % k)
a = tailnet_enable(ea, "app")
# The program reports on its next poll.
retry(lambda: assert_eq(view(ea, "app").get("key"), "environment", "the machine says which key it used: %s" % view(ea, "app")), timeout = 30, every = 1)
assert_true(view(ea, "app").get("tailnet", "") != "", "and which tailnet it is on")

# 2. Environment B has key B: the control server does not accept it yet, and the status says whose key was refused.
tailnet_env_key(eb, KB, ephemeral = True)
nb = tailnet_enable(eb, "db", wait = False)["node"]
def refused():
    m = view(eb, "db")
    assert_eq(m["state"], "error", "state: %s" % m)
    assert_true(("environment %s" % eb) in m["message"], "names the environment: %s" % m["message"])
    assert_true(KB not in m["message"], "never the key")
retry(refused, timeout = 60, every = 1)
# The control server accepts key B: the same device joins without being enabled again.
tailnet_call("require_key", data = KB)
retry(lambda: assert_true(online(nb), "joins once its key is accepted"), timeout = 90, every = 1)
retry(lambda: assert_eq(view(eb, "db").get("key"), "environment"), timeout = 30, every = 1)
assert_true([x for x in tailnet_overview()["environment_keys"] if x["environment"] == eb][0].get("ephemeral"), "ephemeral follows the key")

# 3. Environment C has no key: the host-wide key is used, and a refusal names it.
nc = tailnet_enable(ec, "plain", wait = False)["node"]
def host_refused():
    m = view(ec, "plain")
    assert_eq(m["state"], "error", "state: %s" % m)
    assert_true("host-wide" in m["message"], "names the host-wide key: %s" % m["message"])
retry(host_refused, timeout = 60, every = 1)
tailnet_call("require_key", data = "")
retry(lambda: assert_true(online(nc)), timeout = 90, every = 1)
retry(lambda: assert_eq(view(ec, "plain").get("key"), "host"), timeout = 30, every = 1)

# 4. Where the keys are, and where they are not.
files = tailnet_call("env_key_files")["lines"]
assert_eq(files[0], "dir 700", "the folder: %s" % files)
assert_eq(sorted(files[1:]), sorted([f.split(" ")[0] + " 600" for f in files[1:]]), "every file is 0600: %s" % files)
assert_eq(len(files), 3, "one file per environment key: %s" % files)
assert_eq(tailnet_call("key_seen", data = KA)["number"], 0, "key A is in no log or device folder")
assert_eq(tailnet_call("key_seen", data = KB)["number"], 0, "key B is in no log or device folder")
assert_true(KA not in str(tailnet_overview()) and KB not in str(tailnet_overview()), "no key in the overview")
assert_true(KA not in tailnet_logs() and KB not in tailnet_logs(), "no key in the evidence")

# 5. A key goes with its environment (when it is deleted, not when its machines are destroyed), or when it is removed.
destroy(ea)
assert_eq(len(tailnet_call("env_key_files")["lines"]), 3, "destroying the machines keeps the environment, and its key")
env_delete(ea)
retry(lambda: assert_eq(len(tailnet_call("env_key_files")["lines"]), 2, "the key of the destroyed environment is gone: %s" % tailnet_call("env_key_files")["lines"]), timeout = 60, every = 1)
tailnet_env_key_remove(eb)
retry(lambda: assert_eq(tailnet_call("env_key_files")["lines"], ["dir 700"], "no key is kept: %s" % tailnet_call("env_key_files")["lines"]), timeout = 60, every = 1)
assert_eq(len(tailnet_overview()["environment_keys"]), 0)
tn_no_leaks()
