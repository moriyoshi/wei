describe("An ansible provisioner runs on the host with a real ansible-playbook against the machine's SSH server, in the order of the Vagrantfile among the shell provisioners, and run: once holds.")
targets("podman", "host")
requires("incus", "internet")

if sh("command -v ansible-playbook", check = False)["code"] != 0:
    skip("ansible-playbook is not installed here (the podman test image has ansible-core)")

dir = temp_dir("ansproj")
write_file(dir + "/playbook.yml", """
- hosts: all
  gather_facts: false
  tasks:
    - name: second
      ansible.builtin.shell: echo 2-{{ greeting }}-$(whoami) >> ~/order
""")
write_file(dir + "/Vagrantfile", """
Vagrant.configure("2") do |config|
  config.vm.box = "images:debian/13/cloud"
  config.vm.define "web" do |web|
    web.vm.provision "shell", name: "sshd", privileged: true, inline: <<~SH
      export DEBIAN_FRONTEND=noninteractive
      apt-get update -qq
      apt-get install -y -qq openssh-server
    SH
    web.vm.provision "shell", name: "first", privileged: false, inline: "echo 1-first >> ~/order"
    web.vm.provision "ansible", name: "play", run: "once" do |a|
      a.playbook = "playbook.yml"
      a.extra_vars = { greeting: "hello-from-ansible" }
    end
    web.vm.provision "shell", name: "third", privileged: false, inline: "echo 3-third >> ~/order"
  end
end
""")

up = cli("up", cwd = dir)["output"]
log("up:\n" + up)
assert_contains(up, "ansible")
order = cli("ssh", "-c", "cat ~/order", cwd = dir)["output"]
lines = [l for l in order.split("\n") if l[:2] in ("1-", "2-", "3-")]
assert_eq(lines, ["1-first", "2-hello-from-ansible-vagrant", "3-third"], "the provisioners ran in the Vagrantfile's order: " + order)

# run: once: the second up does not run it again; --provision-with does
second = cli("up", cwd = dir)["output"]
order = cli("ssh", "-c", "cat ~/order", cwd = dir)["output"]
assert_eq(len([l for l in order.split("\n") if l.startswith("2-")]), 1, "the once-provisioner did not run again: " + order)
cli("provision", "--provision-with", "play", cwd = dir)
order = cli("ssh", "-c", "cat ~/order", cwd = dir)["output"]
assert_eq(len([l for l in order.split("\n") if l.startswith("2-")]), 2, "forced by name: " + order)
