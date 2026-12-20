describe("A machine from openSUSE Tumbleweed (an RPM-based image): up with the vagrant user and passwordless sudo, host name, a fixed address on a private network, a synced folder with writes both ways, a shell provisioner that installs a package, ansible_local with install, a reboot during provisioning, sshd with wei ssh and plain ssh. Each feature is reported on its own line; the scenario fails with the table when any does not work.")
targets("podman", "host")
requires("incus", "internet")

load("lib/rpm.star", "check_rpm_guest")

check_rpm_guest("opensuse", ["images:opensuse/tumbleweed/cloud"], family = "zypper", net = 78)
