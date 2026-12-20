describe("A debian machine gets the guest agent installed, current, running, and listening on no network port.")
targets("podman", "host")
requires("incus", "internet")

load("lib/agent.star", "check_agent")

check_agent(["images:debian/13/cloud", "images:debian/12/cloud"])
