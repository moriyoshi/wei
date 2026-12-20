# What a machine from an RPM-based image must do, one line per feature. The checks do not end the scenario when one
# fails: each is an attempt(), the result is a table (image, feature, ok or the first line of what went wrong), and the
# scenario fails once at the end with the table. Features whose machine did not come up say that and are not run.

load("lib/agent.star", "pick_image")
load("lib/spec.star", "folder", "machine", "private_net", "shell")

def _pm(family, dnf, zypper):
    return dnf if family == "dnf" else zypper

def _pad(text, width):
    return text + " " * max(0, width - len(text))

def _oneline(text):
    lines = [l.strip() for l in text.split("\n") if l.strip()]
    return (" | ".join(lines[-3:]) if lines else "")[:300]

def check_rpm_guest(label, candidates, family = "dnf", net = 70, desktop = False):
    """Runs every feature on the first image of `candidates` that exists. `net` is the third byte of the private
    network (192.168.<net>.0/24), different for every image so that two runs do not meet."""
    image = pick_image(candidates)
    log("image " + image)
    rows = []

    def row(feature, fn):
        r = attempt(fn)
        rows.append((feature, r["ok"], _oneline(r["error"])))
        log("%s %s %s" % (_pad(feature, 40), "ok" if r["ok"] else "FAILED", _oneline(r["error"])))
        return r["ok"]

    def not_run(feature, why):
        rows.append((feature, False, "not run: " + why))
        log("%s not run: %s" % (_pad(feature, 40), why))

    install = lambda dnf_pkgs, zypper_pkgs: _pm(family, "dnf -y install " + dnf_pkgs, "zypper --non-interactive install " + zypper_pkgs)

    # --- The plain machine: user, sudo, host name, private network, synced folder ----------------------------------------
    proj = temp_dir("rpm" + label)
    write_file(proj + "/from-host.txt", "hello from the host\n")
    host = ("rpm-" + label)[:30]
    ip = "192.168.%d.10" % net
    env = env_put([machine("plain", box = image, hostname = host, networks = [private_net(ip)],
                           synced_folders = [folder(proj, "/vagrant")])], project = proj)
    e = env["name"]
    if row("up", lambda: up(e)):
        def agent():
            m = status(e, "plain")
            assert_eq(m["state"], "running")
            assert_true(m["agent"]["current"], "the agent in the machine is the daemon's own: %s" % m["agent"])
        row("guest agent current", agent)

        def user_sudo():
            r = guest_exec(e, "plain", "id vagrant && runuser -u vagrant -- sudo -n id -un", check = False)
            assert_true(r["code"] == 0 and "root" in r["output"], "the vagrant user has passwordless sudo: " + r["output"])
        row("vagrant user, sudo", user_sudo)

        row("host name", lambda: assert_eq(guest_exec(e, "plain", "hostname")["output"].strip(), host, "the machine's host name"))

        def net_ip():
            assert_true(ip in status(e, "plain")["addresses"], "the address is not on the machine: %s" % status(e, "plain")["addresses"])
            assert_contains(guest_exec(e, "plain", "cat /proc/net/fib_trie")["output"], ip, "the machine itself has the address")
        row("private network address", net_ip)

        def folder_host_to_guest():
            out = guest_exec(e, "plain", "cat /vagrant/from-host.txt; stat -c %U /vagrant/from-host.txt")["output"]
            assert_contains(out, "hello from the host")
            assert_contains(out, "vagrant", "host files belong to the vagrant user")
        row("synced folder, host to guest", folder_host_to_guest)

        def folder_guest_to_host():
            guest_exec(e, "plain", "runuser -u vagrant -- sh -c 'echo from-guest > /vagrant/from-guest.txt'")
            assert_eq(sh("cat %s/from-guest.txt" % proj)["output"].strip(), "from-guest")
            assert_eq(sh("stat -c %%u:%%g %s/from-guest.txt" % proj)["output"].strip(), "1000:1000", "owned by the folder's owner")
        row("synced folder, guest to host", folder_guest_to_host)
    else:
        for f in ["guest agent current", "vagrant user, sudo", "host name", "private network address", "synced folder, host to guest", "synced folder, guest to host"]:
            not_run(f, "the machine did not come up")

    # --- Provisioners: a package from the shell, ansible_local, a reboot --------------------------------------------------
    playbook = upload(files = {"play.yml": """- hosts: all
  gather_facts: false
  tasks:
    - name: write
      ansible.builtin.copy:
        content: "ansible-ran\\n"
        dest: /tmp/ansible-ran
"""})
    env2 = env_put([
        machine("pkg", box = image, provisioners = [shell("install", "#!/bin/sh\nset -e\n" + install("tree", "tree") + "\n")]),
        machine("ansible", box = image, provisioners = [
            {"type": "ansible_local", "name": "play", "upload": playbook["id"], "provisioning_path": "/tmp/e2e-play", "playbook": "play.yml", "install": True},
        ]),
        machine("reboot", box = image, provisioners = [
            shell("before", "#!/bin/sh\ntouch /run/e2e-before-reboot\n", reboot = True),
            shell("after", "#!/bin/sh\nif test -e /run/e2e-before-reboot; then echo STILL-THE-SAME-BOOT; else echo REBOOTED; fi\n"),
        ]),
    ])
    e2 = env2["name"]

    def pkg_up():
        up(e2, machines = ["pkg"])
        assert_eq(guest_exec(e2, "pkg", "command -v tree")["code"], 0)
    row("shell provisioner installs a package", pkg_up)

    def ansible_up():
        up(e2, machines = ["ansible"])
        assert_eq(guest_exec(e2, "ansible", "cat /tmp/ansible-ran")["output"].strip(), "ansible-ran")
    row("ansible_local with install", ansible_up)

    def reboot_up():
        r = up(e2, machines = ["reboot"])
        assert_contains(op_output(r, machine = "reboot", provisioner = "after"), "REBOOTED", "the provisioner after the reboot ran in a new boot")
        assert_eq(status(e2, "reboot")["state"], "running")
    row("reboot during provisioning", reboot_up)

    # --- ssh: the machine's own sshd, `wei ssh`, and plain ssh ------------------------------------------------
    if sh("command -v ssh", check = False)["code"] != 0:
        not_run("sshd, wei ssh, plain ssh", "there is no ssh client here")
    else:
        dir = temp_dir("rpmssh" + label)
        write_file(dir + "/Vagrantfile", """
Vagrant.configure("2") do |config|
  config.vm.box = "%s"
  config.vm.define "web" do |web|
    web.vm.provision "shell", name: "sshd", inline: <<~SH
      %s
      systemctl enable --now sshd
    SH
  end
end
""" % (image, install("openssh-server", "openssh")))
        if row("sshd installed by a provisioner", lambda: cli("up", cwd = dir)):
            def ssh_c():
                r = cli("ssh", "-c", "echo over-ssh; exit 7", cwd = dir, check = False)
                assert_eq(r["code"], 7, "the remote command's status: " + r["output"])
                assert_contains(r["output"], "over-ssh")
                assert_true("API's terminal" not in r["output"], "the terminal fallback was used, not ssh: " + r["output"])
            row("wei ssh -c", ssh_c)

            def ssh_plain():
                cli("ssh-config", cwd = dir, stdout_to = dir + "/ssh.cfg")
                r = sh("ssh -F %s/ssh.cfg web 'echo plain-ssh; id -un; exit 5'" % dir, check = False)
                assert_eq(r["code"], 5, "plain ssh -F with the config: " + r["output"])
                assert_contains(r["output"], "plain-ssh")
                assert_contains(r["output"], "vagrant")
            row("plain ssh with ssh-config", ssh_plain)
        else:
            not_run("wei ssh -c", "sshd was not installed")
            not_run("plain ssh with ssh-config", "sshd was not installed")

    # --- The desktop (one image) --------------------------------------------------------------------------------------------
    if desktop:
        env4 = env_put([machine("desk", box = image, provisioners = [shell("tools", "#!/bin/sh\nset -e\n" + install("zenity procps-ng", "zenity procps") + "\n")])])
        e4 = env4["name"]
        if row("desktop machine up (zenity installed)", lambda: up(e4)):
            sess = []
            def open_desk():
                s = screen_open(e4, "desk", "desktop", width = 1024, height = 768)
                sess.append(s)
                v = screen_view(s)
                screen_wait_picture(v, timeout = 90, nonblank = False)
                assert_eq(screens(e4, "desk")[1]["enabled"], True)
            row("desktop opens", open_desk)
            def dbus():
                missing = screens(e4, "desk")[1].get("missing", [])
                log("missing before: %s" % missing)
                if "dbus" in missing:
                    op = desktop_install_deps(e4, "desk")
                    assert_eq(op["status"], "succeeded", "installing D-Bus")
                    retry(lambda: assert_eq(screens(e4, "desk")[1].get("missing", []), []), timeout = 90)
                busctl = guest_exec(e4, "desk", "command -v dbus-daemon dbus-broker-launch; rpm -q dbus-broker dbus-daemon 2>&1 || true")["output"]
                log("bus packages: " + busctl.replace("\n", "; "))
                retry(lambda: assert_true(guest_exec(e4, "desk", "runuser -u vagrant -- sh -c 'ls /run/wei-desktop/ >/dev/null && echo ok'", check = False)["code"] == 0), timeout = 30)
            row("D-Bus installed on request", dbus)
            def gtk():
                r = desktop_launch(e4, "desk", command = ["zenity", "--info", "--title=rpm-window", "--text=hello"])
                assert_true(r["outcome"] in ("window", "existing"), "the GTK program has no window: %s" % r)
                titles = [w["title"] for w in desktop_windows(e4, "desk")["windows"]]
                assert_true("rpm-window" in titles, "the desktop's windows: %s" % titles)
            row("GTK program on the desktop", gtk)
        else:
            for f in ["desktop opens", "D-Bus installed on request", "GTK program on the desktop"]:
                not_run(f, "the machine did not come up")

    # --- The table -------------------------------------------------------------------------------------------------------------
    table = "\n".join([_pad(label, 12) + " " + _pad(f, 40) + " " + ("ok    " if ok else "FAILED") + " " + why for (f, ok, why) in rows])
    log("results for " + image + ":\n" + table)
    failed = [f for (f, ok, why) in rows if not ok]
    if failed:
        fail("%d of %d features of %s do not work:\n%s" % (len(failed), len(rows), image, table))
