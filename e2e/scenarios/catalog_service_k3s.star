describe("The catalog's wei/k3s is built on a real Incus from the project's release files (pinned by their SHA-256) and nothing else, and runs in an UNPRIVILEGED container that the daemon gave security.nesting because the entry asked for it by name (never security.privileged, never a raw setting): the first boot starts k3s with the kubelet's KubeletInUserNamespace gate and the native snapshotter, leaves a kubeconfig in the credentials volume whose server is the machine's name, and pods really run (CoreDNS reaches Ready, and a pod of the add-ons' own busybox image runs a command). The cgroup the machines run in must have the cpuset controller.")
targets("podman", "host")
requires("incus", "egress", "internet", "unprivileged", "cpuset")

load("lib/spec.star", "DEBIAN")

def meta(r):
    assert_eq(r["status"], 200, str(r))
    return r["json"]["metadata"]

github = origin_start(name = "github.com", kind = "forward", port = 443, extra = "github.com:443")
assets = origin_start(name = "release-assets.githubusercontent.com", kind = "forward", port = 443, extra = "release-assets.githubusercontent.com:443")

k = [x for x in catalog_list() if x["name"] == "k3s"][0]
assert_eq(k["egress"], ["github.com:443", "release-assets.githubusercontent.com:443"])
assert_eq(k["grants"], ["nesting"])
assert_eq(k["types"], ["container"])
done = op_wait(catalog_build("k3s", wait = False), timeout = 3000)
assert_eq(done["status"], "succeeded", "the build: " + str(done.get("error", "")) + "\n" + done["output"][-3000:])
assert_contains(done["output"], "k3s: done")
for name, o in [("github.com", github), ("release-assets.githubusercontent.com", assets)]:
    assert_true(len(origin_requests(o)) > 0, name + " is on the egress list and the build never used it")

dir = temp_dir("lab")
write_file(dir + "/Vagrantfile", """
Vagrant.configure("2") do |config|
  config.vm.box = "%s"
  config.vm.define "kube" do |m|
    m.vm.box = "wei/k3s"
    m.vm.provider :incus do |i|
      # k3s's write-kubeconfig-mode and write-kubeconfig-group: the administrator's kubeconfig in the machine is readable by a group (adm is in every Debian image).
      i.parameter "kubeconfig_mode", "0640"
      i.parameter "kubeconfig_group", "adm"
    end
  end
  config.vm.define "app" do |m|
    m.vm.provider :incus do |i|
      i.volume "kube-credentials", kind: :secret, path: "/srv/secrets/kube"
    end
  end
end
""" % DEBIAN)
up_out = cli("up", cwd = dir, timeout = 2400)
e = [x for x in meta(api_request("GET", "/environments")) if x["project_path"] == dir][0]["name"]
assert_contains(up_out["output"], "k3s: ready")

def machine(n):
    return [x for x in env_get(e)["machines"] if x["name"] == n][0]
def svc():
    return machine("kube")["service"]
retry(lambda: assert_eq(svc()["state"], "ready"), timeout = 300)
assert_eq(svc()["version"], "1.37.4")
assert_eq(svc()["ports"], [{"name": "api", "port": 6443}])
assert_true(svc()["connection"].startswith("https://"), svc()["connection"])
host = svc()["connection"].split("//")[1].split(":")[0]
assert_true("kubeconfig" in svc()["credentials"]["keys"], str(svc()["credentials"]))

# The container is unprivileged, with nesting by the grant and no other security setting made for it.
inst = machine("kube")["instance"]
cfg = incus("config", "show", inst)["output"]
assert_contains(cfg, "security.nesting: \"true\"")
assert_not_contains(cfg, "security.privileged")
assert_eq(incus("config", "get", inst, "security.privileged")["output"].strip(), "")
assert_eq(incus("config", "get", inst, "security.nesting")["output"].strip(), "true")
# Root in the container is not root of the machine: its ID map starts well above 0.
idmap = guest_exec(e, "kube", "cat /proc/self/uid_map")["output"].split()
assert_true(int(idmap[1]) > 0, "root inside is root of the host (uid_map %s)" % idmap)

# The kubeconfig is in the volume, with the machine's name for its server, and not the loopback.
kc = guest_file(e, "kube", "/mnt/volumes/kube-credentials/kubeconfig")
assert_eq((kc["fstype"], kc["mode"]), ("tmpfs", "400"))
assert_contains(kc["content"], "server: https://%s:6443" % host)
assert_not_contains(kc["content"], "127.0.0.1")
# What the volume says to the app machine is the same, and the token is the password the daemon made.
assert_eq(guest_file(e, "app", "/srv/secrets/kube/kubeconfig")["content"], kc["content"])
token = guest_file(e, "kube", "/mnt/volumes/kube-credentials/token")["content"]
assert_eq(token, guest_file(e, "kube", "/mnt/volumes/kube-credentials/password")["content"])

# The kubelet runs with the gate and the native snapshotter.
conf = guest_exec(e, "kube", "cat /etc/rancher/k3s/config.yaml")["output"]
assert_contains(conf, "KubeletInUserNamespace=true")
assert_contains(conf, "snapshotter: native")
assert_eq(guest_exec(e, "kube", "stat -c '%U:%G %a' /etc/rancher/k3s/config.yaml")["output"].strip(), "root:root 600")
# The two options of the kubeconfig: k3s wrote the file with that group and mode (k3s's own, when it started), the settings say so, and the volume's
# copy for the other machines keeps its own mode.
assert_contains(conf, 'write-kubeconfig-mode: "0640"')
assert_contains(conf, 'write-kubeconfig-group: "adm"')
assert_eq(guest_exec(e, "kube", "stat -c '%U:%G %a' /etc/rancher/k3s/k3s.yaml")["output"].strip(), "root:adm 640")
# The answers reach the scripts as files of the machine's parameters volume (WEI_PARAMETERS_DIR), no longer as files of the credentials volume.
assert_eq(guest_file(e, "kube", "/mnt/volumes/kube-parameters/kubeconfig_group")["content"], "adm")
assert_eq(guest_file(e, "kube", "/mnt/volumes/kube-parameters/kubeconfig_mode")["content"], "0640")
assert_eq(guest_exec(e, "kube", "test -e /mnt/volumes/kube-credentials/kubeconfig_group && echo yes || echo no")["output"].strip(), "no")
# A member of the group (a user made for the check) runs kubectl with the file; a user who is not, cannot read it.
guest_exec(e, "kube", "useradd -M -s /bin/sh -G adm kadmin && useradd -M -s /bin/sh kother")
assert_contains(guest_exec(e, "kube", "runuser -u kadmin -- k3s kubectl --kubeconfig /etc/rancher/k3s/k3s.yaml get nodes 2>&1 || true")["output"], "Ready")
assert_not_contains(guest_exec(e, "kube", "runuser -u kother -- cat /etc/rancher/k3s/k3s.yaml 2>&1 || true")["output"], "certificate-authority-data")

# Pods really run. kubectl is the machine's own k3s, with the kubeconfig of the volume (the address is the machine's name).
kubectl = "k3s kubectl --kubeconfig /mnt/volumes/kube-credentials/kubeconfig"
retry(lambda: assert_contains(guest_exec(e, "kube", kubectl + " get nodes -o wide")["output"], " Ready"), timeout = 300)
dns = guest_exec(e, "kube", kubectl + " -n kube-system wait --for=condition=Ready pod -l k8s-app=kube-dns --timeout=420s", timeout = 480)["output"]
assert_contains(dns, "condition met")
guest_exec(e, "kube", kubectl + " run hello --image=rancher/mirrored-library-busybox:1.38.0 --restart=Never --command -- sh -c 'echo hello from a pod; sleep 3600'", timeout = 120)
waited = guest_exec(e, "kube", kubectl + " wait --for=condition=Ready pod/hello --timeout=300s", timeout = 360)["output"]
assert_contains(waited, "condition met")
assert_eq(guest_exec(e, "kube", kubectl + " exec hello -- echo from-inside")["output"].strip(), "from-inside")
assert_contains(guest_exec(e, "kube", kubectl + " logs hello")["output"], "hello from a pod")
# The API answers the app machine over the network with the certificate that names the machine.
guest_exec(e, "app", "command -v curl >/dev/null || (apt-get update -qq && DEBIAN_FRONTEND=noninteractive apt-get install -y -qq curl)", timeout = 600)
ver = guest_exec(e, "app", "curl -sS -m 30 --cacert <(grep certificate-authority-data /srv/secrets/kube/kubeconfig | awk '{print $2}' | base64 -d) https://%s:6443/version 2>&1 || true" % host)["output"]
log("the api's answer from the app machine: " + ver[:300])
assert_true("Unauthorized" in ver or "v1.37.4" in ver or "Forbidden" in ver, ver)
assert_not_contains(ver, "certificate")

# The token is in no file of the machine but the settings of k3s, the data of the cluster and the volume.
for what, text in [
    ("the CLI's output", up_out["output"]),
    ("the environment", json.encode(env_get(e))),
    ("the operations", json.encode(api_request("GET", "/operations")["json"])),
    ("the change log", json.encode(api_request("GET", "/changes?environment=" + e + "&limit=500")["json"])),
    ("the daemon's log", daemon_log("all")),
    ("the instance's configuration", cfg),
]:
    assert_not_contains(text, token, what + " has the token")

# A restart keeps the cluster, the kubeconfig and the pod's image (the first boot does not run again); k3s writes its kubeconfig again at the start,
# with the group and the mode of its settings.
cli("halt", cwd = dir)
cli("up", cwd = dir, timeout = 900)
retry(lambda: assert_eq(svc()["state"], "ready"), timeout = 300)
assert_eq(guest_exec(e, "kube", "stat -c '%U:%G %a' /etc/rancher/k3s/k3s.yaml")["output"].strip(), "root:adm 640")
assert_eq(guest_file(e, "kube", "/mnt/volumes/kube-credentials/kubeconfig")["content"], kc["content"])
retry(lambda: assert_contains(guest_exec(e, "kube", kubectl + " get pod hello")["output"], "hello"), timeout = 300)

# The two options are `apply: configure`: a changed mode and group are applied to the running machine by the box's configure step, which rewrites
# the two keys of k3s's settings and sets the file's mode and group itself, without restarting k3s (the same k3s process, no "restart pending").
def main_pid():
    return guest_exec(e, "kube", "systemctl show -p MainPID --value k3s.service")["output"].strip()
pid = main_pid()
assert_true(pid != "" and pid != "0", "k3s has no main process: " + pid)
vf = read_file(dir + "/Vagrantfile")
write_file(dir + "/Vagrantfile", vf.replace('"kubeconfig_mode", "0640"', '"kubeconfig_mode", "0644"').replace('"kubeconfig_group", "adm"', '"kubeconfig_group", "kadmin"'))
changed = cli("up", cwd = dir, timeout = 600)
assert_contains(changed["output"], "Hook configure (configure.sh)")
assert_not_contains(changed["output"], "Restart pending")
assert_not_contains(changed["output"], "Restart the application on")
assert_eq(guest_exec(e, "kube", "stat -c '%U:%G %a' /etc/rancher/k3s/k3s.yaml")["output"].strip(), "root:kadmin 644")
conf2 = guest_exec(e, "kube", "cat /etc/rancher/k3s/config.yaml")["output"]
assert_contains(conf2, 'write-kubeconfig-mode: "0644"')
assert_contains(conf2, 'write-kubeconfig-group: "kadmin"')
assert_contains(conf2, "KubeletInUserNamespace=true")  # the rest of the settings is as it was
assert_eq(guest_exec(e, "kube", "stat -c '%U:%G %a' /etc/rancher/k3s/config.yaml")["output"].strip(), "root:root 600")
assert_eq(main_pid(), pid, "k3s was restarted for a change that needs no restart")
assert_eq(machine("kube")["lifecycle"].get("pending", []), [])
retry(lambda: assert_eq(guest_file(e, "kube", "/mnt/volumes/kube-parameters/kubeconfig_group")["content"], "kadmin"), timeout = 60)
retry(lambda: assert_eq(svc()["state"], "ready"), timeout = 300)
# The change is in the change log by name, with no value; the kubeconfig the volume gives the other machines is the one it was.
lcl = json.encode(api_request("GET", "/changes?environment=" + e + "&kind=lifecycle&limit=100")["json"])
assert_contains(lcl, "kubeconfig_mode")
assert_not_contains(lcl, "kadmin")
assert_eq(guest_file(e, "kube", "/mnt/volumes/kube-credentials/kubeconfig")["content"], kc["content"])

# A group that the machine does not have is refused by the configure step (exit status 3: nothing was changed): the `up` fails naming the
# parameter, the file, the settings and the volume are as they were, and the machine goes on.
write_file(dir + "/Vagrantfile", vf.replace('"kubeconfig_mode", "0640"', '"kubeconfig_mode", "0600"').replace('"kubeconfig_group", "adm"', '"kubeconfig_group", "no-such-group"'))
refused = cli("up", cwd = dir, check = False, timeout = 600)
assert_true(refused["code"] != 0, "a group that does not exist was taken: " + refused["output"])
assert_contains(refused["output"], "parameters/kubeconfig_group")
assert_contains(refused["output"], "no-such-group")
assert_contains(refused["output"], "nothing was changed")
assert_eq(guest_exec(e, "kube", "stat -c '%U:%G %a' /etc/rancher/k3s/k3s.yaml")["output"].strip(), "root:kadmin 644")
assert_eq(guest_exec(e, "kube", "cat /etc/rancher/k3s/config.yaml")["output"], conf2)
assert_eq(guest_file(e, "kube", "/mnt/volumes/kube-parameters/kubeconfig_group")["content"], "kadmin")
assert_eq(guest_file(e, "kube", "/mnt/volumes/kube-parameters/kubeconfig_mode")["content"], "0644")
assert_eq(main_pid(), pid)
retry(lambda: assert_eq(svc()["state"], "ready"), timeout = 300)
cli("destroy", "-f", cwd = dir)

# A group that the machine does not have fails the first boot before anything is written or started, naming the option (k3s would only log it).
bad = temp_dir("lab-nogroup")
write_file(bad + "/Vagrantfile", """
Vagrant.configure("2") do |config|
  config.vm.box = "%s"
  config.vm.define "kube" do |m|
    m.vm.box = "wei/k3s"
    m.vm.provider :incus do |i|
      i.parameter "kubeconfig_group", "no-such-group"
    end
  end
end
""" % DEBIAN)
failed = cli("up", cwd = bad, check = False, timeout = 900)
assert_true(failed["code"] != 0, "a group that does not exist was taken: " + failed["output"])
assert_contains(failed["output"], "parameters/kubeconfig_group")
assert_contains(failed["output"], "no-such-group")
cli("destroy", "-f", cwd = bad)
