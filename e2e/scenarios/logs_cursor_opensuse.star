describe("When the journal no longer has the position the daemon remembers (vacuumed while the agent was away), opensuse's own journalctl and the daemon together give a gap record, keep what was kept, repeat nothing, and follow on.")
targets("podman", "host")
requires("incus", "internet", "daemon-config")

load("lib/logs_cursor.star", "check_cursor")

check_cursor(["images:opensuse/tumbleweed/cloud"])
