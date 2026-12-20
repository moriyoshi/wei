describe("Stopping the daemon while a provisioner runs returns within a few seconds, not after a grace period, and the provisioner's work resumes when the daemon is started: no output lost, the provisioner not run twice.")
targets("podman", "host")
requires("incus", "daemon-control")

load("lib/resilience.star", "during_provisioner")

def stop_then_start():
    took = daemon_stop()
    log("systemctl stop took %d ms" % int(took * 1000))
    assert_true(took < 10, "stopping the daemon took %d ms with an operation it can resume running (bound 10 s)" % int(took * 1000))
    server(expect_fail = True)      # nothing answers while it is stopped
    daemon_start()

during_provisioner(stop_then_start)
