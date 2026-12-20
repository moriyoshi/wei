describe("A fedora machine gets the guest agent installed, current, running, and listening on no network port.")
targets("podman", "host")
requires("incus", "internet")

load("lib/agent.star", "check_agent")

check_agent(["images:fedora/43/cloud", "images:fedora/42/cloud"])
