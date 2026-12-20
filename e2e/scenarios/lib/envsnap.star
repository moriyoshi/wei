# Helpers for the environment snapshot scenarios: two machines to snapshot together.

load("lib/spec.star", "machine", "shell", "private_net", "forward", "folder", "http_server_script", "counter_script")

WEB_IP, DB_IP = "192.168.67.10", "192.168.67.11"

# A writer that appends "<epoch seconds.nanos> <counter>" ten times a second, from a systemd unit so that it
# survives the provisioner that starts it and goes on after a restore. Containers share the host's clock, so the
# timestamps of two machines can be compared.
WRITER = """#!/bin/bash
set -eu
mkdir -p /var/lib/e2e
cat > /usr/local/bin/e2e-writer <<'SCRIPT'
#!/bin/bash
n=0
while true; do
  n=$((n+1))
  echo "$(date +%s.%N) $n" >> /var/lib/e2e/ticks
  sleep 0.1
done
SCRIPT
chmod +x /usr/local/bin/e2e-writer
cat > /etc/systemd/system/e2e-writer.service <<'UNIT'
[Unit]
Description=wei e2e writer
[Service]
ExecStart=/usr/local/bin/e2e-writer
Restart=always
[Install]
WantedBy=multi-user.target
UNIT
systemctl daemon-reload
systemctl enable --now e2e-writer.service
"""

def writer(marks = False, sync = False):
    """The ticking writer. marks: it writes a "boot <time>" line each time it starts, so that the last tick
    before a restore can be found afterwards (see tick_before_boot). sync: every tick is flushed to the disk,
    which a snapshot of a VM's disk needs to see it (a container's snapshot sees the page cache)."""
    script = WRITER
    if marks:
        script = script.replace("n=0\n", "echo \"boot $(date +%s.%N)\" >> /var/lib/e2e/ticks\nn=0\n")
    if sync:
        script = script.replace("  sleep 0.1\n", "  sync /var/lib/e2e/ticks\n  sleep 0.1\n")
    return shell("writer", script)

def tick_before_boot(e, m):
    """(timestamp, counter) of the last tick before the writer's latest start: what a machine restored from a
    snapshot had written when the snapshot was taken. The writer must have been made with marks=True."""
    out = guest_exec(e, m, "awk '/^boot/{p=last} !/^boot/{last=$0} END{print p}' /var/lib/e2e/ticks")["output"].strip().split(" ")
    return (float(out[0]), int(out[1]))

def blob(megabytes, dir = "/var/lib/e2e"):
    """Data that makes a snapshot on a directory pool a copy that takes seconds."""
    return shell("blob", "#!/bin/sh\nmkdir -p %s && head -c %dM /dev/urandom > %s/blob && sync\n" % (dir, megabytes, dir))

def pair(provisioners = [], **web_fields):
    """web and db, both with `provisioners` after their own."""
    return [
        machine("web", provisioners = list(provisioners), **web_fields),
        machine("db", provisioners = list(provisioners)),
    ]

def shop(proj, port):
    """web and db as a shop: private network, a forwarded port, a synced folder and
    provisioners that count their runs."""
    return [
        machine("web", networks = [private_net(WEB_IP), forward(8080, port, auto_correct = True)],
                synced_folders = [folder(proj, "/vagrant")], provisioners = [
            shell("serve", http_server_script(8080, "hello-from-web")),
            shell("count-once", counter_script("once")),
            shell("count-always", counter_script("always"), run = "always"),
        ]),
        machine("db", networks = [private_net(DB_IP)], provisioners = [
            shell("db-listen", http_server_script(5432, "hello-from-db")),
        ]),
    ]

def instances(e):
    """{machine name: Incus instance name} of the environment."""
    return {m: status(e, m)["instance"] for m in ["web", "db"]}

def incus_snapshots(inst):
    """Short names of an instance's snapshots, as Incus holds them."""
    return sorted([s["name"].split("/")[-1] for s in incus_query("/1.0/instances/%s/snapshots?recursion=1" % inst)])

def last_tick(inst):
    """(timestamp, counter) of the last line of /var/lib/e2e/ticks of a STOPPED
    instance, read through Incus."""
    out = incus("file", "pull", inst + "/var/lib/e2e/ticks", "-")["output"].strip().split("\n")
    f = out[-1].split(" ")
    return (float(f[0]), int(f[1]))
