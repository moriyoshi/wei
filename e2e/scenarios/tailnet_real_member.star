describe("Against the person's OWN tailnet (never run by default: it needs WEI_E2E_TAILNET_KEYFILE to name a file with an auth key, mode 0600): a machine becomes a member, ping, TCP and UDP both ways over IPv4 and IPv6, the service sees the peer's own address, and disabling removes it. The devices of the run are ephemeral and named e2e-<run>-..., so that they can be told from the person's own. Funnel and HTTPS are not here: the trial does not build them.")
targets("podman", "host")
requires("incus", "daemon-control", "tailnet", "tailnet-real")

load("lib/spec.star", "machine")
load("lib/tailnet.star", "tn_peer", "guest_link_present", "tn_roundtrip")

env = env_put([machine("web")])
e = env["name"]
up(e)
tailnet_start_real()
laptop = tn_peer("laptop")
m = tailnet_enable(e, "web", timeout = 120)
tn_roundtrip(e, "web", m, laptop)
tailnet_disable(e, "web", wait = False)
retry(lambda: assert_true(not guest_link_present(e, "web")), timeout = 60, every = 2)
