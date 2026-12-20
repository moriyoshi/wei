describe("With incusos_api on, incusd forwards /os/* to the daemon: the IncusOS-compatible subset answers truthfully, other IncusOS routes say 501, others 404, and `incus network list` works.")
targets("podman", "host")
requires("incus", "osapi")   # the host target needs the API on already; podman resets to switch it on

load("lib/bootstrap.star", "INCUSOS_API_ONLY")

osapi_environment(daemon_config = INCUSOS_API_ONLY)
wait_ready()
assert_true("wei" in os_api("/1.0")["environment"], "the root says it is not a real IncusOS")
assert_true(len(os_api("/1.0/system/resources")) > 0)
assert_true("config" in os_api("/1.0/system/network"), "system/network always answers: `incus network list` depends on it")
assert_contains(incus("network", "list")["output"], "incusbr0")

sec = os_api("/1.0/system/security")
assert_eq(sec["state"]["system_state_is_trusted"], False, "security is truthful: nothing here is trusted")
assert_eq(sec["state"]["secure_boot_enabled"], False)

os_api("/1.0/system/storage/:wipe-drive", method = "POST", data = {}, expect_fail = "not implemented")   # IncusOS has it, this host does not
os_api("/1.0/nothing-like-this", expect_fail = "not found")
os_api("/1.0/applications/incus/:stop", method = "POST", data = {}, expect_fail = True)   # 400 without a fallback listener, as IncusOS
