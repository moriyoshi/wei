describe("On a real Incus, the guest agent writes a config volume with an atomic swap (a program that reads a file while it is updated again and again never finds it missing, empty or half old and half new), puts a secret on a tmpfs (the machine's disk never has it, and a restart of the machine brings it back), keeps what it wrote across a restart of the daemon, and removes it when the machine is no longer a member.")
targets("podman", "host")
requires("incus", "daemon-control")
load("lib/spec.star", "machine")

def vpath(e, tail = ""):
    return "/environments/" + e + "/volumes" + tail

def meta(r):
    assert_eq(r["status"], 200, str(r))
    return r["json"]["metadata"]

env = env_put([machine("web")])
e = env["name"]
up(e)

LINES = 20000  # a file of about 100 KB, so that a write is not one block

def body(n):
    return "".join(["v%d\n" % n for _ in range(LINES)])

meta(api_request("POST", vpath(e), {"name": "app", "kind": "config", "members": [{"machine": "web", "path": "/srv/app"}],
    "files": [{"key": "big.txt", "content": body(0)}, {"key": "small.txt", "content": "0\n"}]}))
meta(api_request("POST", vpath(e), {"name": "creds", "kind": "secret", "members": [{"machine": "web", "path": "/srv/creds"}],
    "files": [{"key": "token", "content": "s3cr3t-value"}]}))

def attached():
    for vol in ["app", "creds"]:
        got = meta(api_request("GET", vpath(e, "/" + vol)))["attachments"]
        assert_eq([a["state"] for a in got], ["attached"], str(got))
retry(attached, timeout = 90)

# The layout: files are links into ..data, which is a link to a directory of this generation.
f = guest_file(e, "web", "/srv/app/big.txt")
assert_eq((f["exists"], f["link"], f["mode"]), (True, "..data/big.txt", "444"))
d = guest_file(e, "web", "/srv/app/..data")
assert_true(d["link"].startswith(".."), str(d))

# The secret is on a tmpfs, and the machine's disk has no copy of it.
t = guest_file(e, "web", "/srv/creds/..data/token")
assert_eq((t["content"], t["fstype"], t["mode"]), ("s3cr3t-value", "tmpfs", "400"))
assert_eq(guest_exec(e, "web", "grep -rl s3cr3t-value /var /srv /root /etc /opt 2>/dev/null | grep -v '^/srv/creds' || true")["output"].strip(), "")

# A reader that never stops while the file is updated again and again.
guest_exec(e, "web", """cat > /tmp/reader.sh <<'EOS'
end=$(( $(date +%s) + 25 ))
n=0; bad=0
while [ $(date +%s) -lt $end ]; do
  u=$(sort -u /srv/app/big.txt 2>/dev/null | wc -l)
  [ "$u" = 1 ] || bad=$((bad+1))
  n=$((n+1))
done
echo "$n $bad" > /tmp/reader.out
EOS
setsid nohup sh /tmp/reader.sh </dev/null >/dev/null 2>&1 &""")
for i in range(1, 16):
    meta(api_request("PUT", vpath(e, "/app/files/big.txt"), {"content": body(i)}))
    sleep(0.8)
def finished():
    assert_true(guest_file(e, "web", "/tmp/reader.out")["exists"], "the reader has not finished")
retry(finished, timeout = 40)
n, bad = [int(x) for x in guest_file(e, "web", "/tmp/reader.out")["content"].split()]
log("the reader read the file %d times; %d were wrong" % (n, bad))
assert_true(n > 50, "the reader hardly ran: %d" % n)
assert_eq(bad, 0, "the reader found the file missing, empty or torn %d times in %d" % (bad, n))
retry(lambda: assert_eq(guest_file(e, "web", "/srv/app/big.txt")["content"], body(15)), timeout = 30)
# Only the current generation's directory is left.
dirs = guest_exec(e, "web", "ls -A /srv/app | grep '^\\.\\.[0-9]' | wc -l")["output"].strip()
assert_eq(dirs, "1")

# A restart of the daemon changes nothing; a restart of the machine brings the secret back onto a new tmpfs.
daemon_restart()
retry(attached, timeout = 90)
assert_eq(guest_file(e, "web", "/srv/creds/..data/token")["content"], "s3cr3t-value")
halt(e)
up(e)
retry(attached, timeout = 90)
t = guest_file(e, "web", "/srv/creds/..data/token")
assert_eq((t["content"], t["fstype"]), ("s3cr3t-value", "tmpfs"))

# A member that goes takes its files with it, the mount of the tmpfs too.
api_request("DELETE", vpath(e, "/creds/members/web"))
retry(lambda: assert_true(not guest_file(e, "web", "/srv/creds/token")["exists"]), timeout = 30)
assert_eq(guest_exec(e, "web", "grep -c ' /srv/creds ' /proc/mounts || true")["output"].strip(), "0")
