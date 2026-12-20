describe("A alpine machine gets the guest agent installed, current, running, and listening on no network port.")
targets("podman", "host")
requires("incus", "internet")

load("lib/agent.star", "check_agent")

check_agent(["images:alpine/3.23/cloud", "images:alpine/3.22/cloud"])
