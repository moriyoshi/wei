describe("With a real SSH server in the machine: ssh -c returns the remote status, ssh-config works with plain ssh -F, host keys are right after destroy and up, and ssh runs on a terminal.")
targets("podman", "host")
requires("incus", "internet")

if sh("command -v ssh", check = False)["code"] != 0:
    skip("There is no ssh client here")

dir = temp_dir("sshproj")
write_file(dir + "/Vagrantfile", """
Vagrant.configure("2") do |config|
  config.vm.box = "images:debian/13/cloud"
  config.vm.define "web" do |web|
    web.vm.provision "shell", name: "sshd", inline: <<~SH
      export DEBIAN_FRONTEND=noninteractive
      apt-get update -qq
      apt-get install -y -qq openssh-server
    SH
  end
end
""")

cli("up", cwd = dir)

# ssh -c over the real SSH server: no terminal message, and the remote status comes back
r = cli("ssh", "-c", "echo over-ssh; exit 7", cwd = dir, check = False)
assert_eq(r["code"], 7, "the remote command's status")
assert_contains(r["output"], "over-ssh")
assert_true("API's terminal" not in r["output"], "a machine with sshd does not use the terminal fallback: " + r["output"])
r = cli("ssh", "-c", "echo to-stderr >&2; echo to-stdout", cwd = dir)
assert_contains(r["output"], "to-stdout")
assert_contains(r["output"], "to-stderr")

# the user and the home folder are the ones Vagrant has
assert_contains(cli("ssh", "-c", "id -un; echo $HOME", cwd = dir)["output"], "vagrant")

# ssh-config is what plain ssh needs
cli("ssh-config", cwd = dir, stdout_to = dir + "/ssh.cfg")
cfg = read_file(dir + "/ssh.cfg")
log("ssh-config:\n" + cfg)
assert_contains(cfg, "Host web")
assert_contains(cfg, "HostName")
assert_contains(cfg, "User vagrant")
assert_contains(cfg, "IdentityFile")
plain = sh("ssh -F %s/ssh.cfg web 'echo plain-ssh; exit 5'" % dir, check = False)
assert_eq(plain["code"], 5, "plain ssh -F with the config: " + plain["output"])
assert_contains(plain["output"], "plain-ssh")
assert_true("WARNING" not in plain["output"], "no host key warnings: " + plain["output"])
cli("ssh-config", "--host", "shop", cwd = dir, stdout_to = dir + "/ssh2.cfg")
assert_contains(read_file(dir + "/ssh2.cfg"), "Host shop")
assert_contains(sh("ssh -F %s/ssh2.cfg shop echo named-host" % dir)["output"], "named-host")

# the key is private to us
key_line = [l for l in cfg.split("\n") if "IdentityFile" in l][0]
key = key_line.strip().split(" ", 1)[1].strip('"')
assert_eq(sh("stat -c %%a '%s'" % key)["output"].strip(), "600", "the private key file is 0600")

# a terminal: stdin and stdout are one, the shell is interactive
t = cli_start("ssh", cwd = dir, tty = True, stdin = "tty; echo shell-says-$((6*7)); exit 4\n")
res = cli_wait(t, timeout = 120, check = False)
log("tty session:\n" + res["output"])
assert_eq(res["code"], 4, "the status of the session ends the command: " + res["output"])
assert_contains(res["output"], "shell-says-42")
assert_contains(res["output"], "/dev/pts/")

# destroy and up again: a new machine has new host keys, and nothing complains
old_host_key = [l for l in sh("ssh -F %s/ssh.cfg web 'cat /etc/ssh/ssh_host_ed25519_key.pub'" % dir)["output"].split("\n") if "ssh-ed25519" in l][0]
cli("destroy", "-f", cwd = dir)
assert_contains(cli("status", cwd = dir)["output"], "not created")
cli("up", cwd = dir)
r = cli("ssh", "-c", "cat /etc/ssh/ssh_host_ed25519_key.pub", cwd = dir)
new_host_key = [l for l in r["output"].split("\n") if "ssh-ed25519" in l][0]
assert_ne(new_host_key.split(" ")[1], old_host_key.split(" ")[1], "a new machine has a new host key")
assert_true("WARNING" not in r["output"] and "REMOTE HOST IDENTIFICATION" not in r["output"], "no host key warning: " + r["output"])
cli("ssh-config", cwd = dir, stdout_to = dir + "/ssh.cfg")
again = sh("ssh -F %s/ssh.cfg web 'echo after-recreate'" % dir, check = False)
assert_eq(again["code"], 0, "plain ssh with the new config works: " + again["output"])
assert_true("REMOTE HOST IDENTIFICATION" not in again["output"], again["output"])
