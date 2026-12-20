describe("Through incusd, a client without a trusted certificate, or with an unknown one, is refused and sees nothing.")
targets("podman", "host")
requires("incus", "osapi")   # the host target needs the API on already; podman resets to switch it on

load("lib/https.star", "trusted_client", "ADDR")

trusted_client("trusted")
other = client_cert("stranger")
api_client("stranger", ADDR, cert = other)
api_client("anonymous", ADDR)

server(client = "stranger", expect_fail = True)
server(client = "anonymous", expect_fail = True)
envs(client = "stranger", expect_fail = True)
assert_true(server(client = "trusted")["host"]["incus_ready"], "while the trusted one is served")
