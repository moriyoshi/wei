describe("SFTP over Tailscale SSH, through the machine's own sftp-server: a binary file goes in and comes out intact with a Go SFTP client, with the real scp and with the real sftp program; a machine without sftp-server says so in words; a machine without SSH on gives no SFTP.")
targets("podman")
requires("incus", "daemon-control", "tailnet")

load("lib/spec.star", "machine")
load("lib/tailnet.star", "tn_peer", "tn_no_leaks")

env = env_put([machine("web")])
e = env["name"]
up(e)

# The machine has what SFTP needs (an image that already has it is left as it is).
guest_exec(e, "web", "[ -x /usr/lib/openssh/sftp-server ] || (apt-get update -qq && DEBIAN_FRONTEND=noninteractive apt-get install -y -qq openssh-sftp-server)", timeout = 300)
guest_exec(e, "web", "test -x /usr/lib/openssh/sftp-server")

tailnet_start()
laptop = tn_peer("laptop")
user = "vagrant"
tailnet_enable(e, "web", wait = False)
def is_up():
    s = tailnet_status(e, "web")
    assert_eq(s["state"], "up", "state: %s" % s)
    return s
st = retry(is_up, timeout = 90, every = 1)
ip = st["ip4"]

# SSH is off: nothing answers SFTP on port 22 (the machine runs no sshd of its own here).
off = tailnet_call("peer_sftp", peer = "laptop", target = ip, data = user, bytes = 1000, b = "/tmp/never.bin", expect_fail = True)
assert_true(off["failed"], "no SFTP while SSH is off: %s" % off)

tailnet_enable(e, "web", ssh = True, wait = False)
def sftp_works():
    r = tailnet_call("peer_sftp", peer = "laptop", target = ip, data = user, bytes = 300001, b = "/tmp/sftp-go.bin", timeout = 60)
    return r["text"]
got = retry(sftp_works, timeout = 60, every = 2)
want = guest_exec(e, "web", "sha256sum /tmp/sftp-go.bin | cut -d' ' -f1")["output"].strip()
assert_contains(got, "sha256=" + want, "the file in the machine is what the client wrote")
assert_contains(got, "bytes=300001")

# A bigger file (more than the 64 KiB frames of the session), then the real programs.
big = tailnet_call("peer_sftp", peer = "laptop", target = ip, data = user, bytes = 6000000, b = "/tmp/sftp-big.bin", timeout = 120)
want = guest_exec(e, "web", "sha256sum /tmp/sftp-big.bin | cut -d' ' -f1")["output"].strip()
assert_contains(big["text"], "sha256=" + want)
r = tailnet_call("peer_scp", peer = "laptop", target = ip, data = user, bytes = 2000003, b = "/tmp/scp-real.bin", dir = "scp", timeout = 120)
want = guest_exec(e, "web", "sha256sum /tmp/scp-real.bin | cut -d' ' -f1")["output"].strip()
assert_contains(r["text"], "sha256=" + want, "scp: the machine has the file that was sent")
r = tailnet_call("peer_scp", peer = "laptop", target = ip, data = user, bytes = 1500007, b = "/tmp/sftp-real.bin", dir = "sftp", timeout = 120)
want = guest_exec(e, "web", "sha256sum /tmp/sftp-real.bin | cut -d' ' -f1")["output"].strip()
assert_contains(r["text"], "sha256=" + want, "sftp: the machine has the file that was sent")
# The files belong to the signed-in user, not to root.
assert_eq(guest_exec(e, "web", "stat -c %U /tmp/sftp-real.bin")["output"].strip(), user)

# A machine without an sftp-server: the machine says so, the session ends (the shell's own status 127 is checked in the unit test), nothing hangs.
guest_exec(e, "web", "for p in /usr/lib/openssh/sftp-server /usr/libexec/openssh/sftp-server /usr/lib/ssh/sftp-server /usr/libexec/sftp-server; do [ -e $p ] && mv $p $p.off; done; true")
none = tailnet_call("peer_sftp", peer = "laptop", target = ip, data = user, bytes = 1000, b = "/tmp/never2.bin", expect_fail = "no sftp-server")
assert_contains(none["error"], "apt install openssh-sftp-server", "the message says what to install: %s" % none)
sc = tailnet_call("peer_scp", peer = "laptop", target = ip, data = user, bytes = 1000, b = "/tmp/never3.bin", dir = "scp", expect_fail = True)
assert_true(sc["failed"], "scp fails the same way")
assert_true(sc["error"] != "", "scp says why: %s" % sc)

tn_no_leaks()
