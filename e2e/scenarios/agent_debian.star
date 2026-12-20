describe("A debian machine gets the guest agent installed, current, running, and listening on no network port but its resolver's, on the machine's own loopback address (127.0.0.57:53).")
targets("podman", "host")
requires("incus", "internet")

load("lib/agent.star", "check_agent")

check_agent(["images:debian/13/cloud", "images:debian/12/cloud"])
