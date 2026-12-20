# Helpers that build the dicts env_put() takes. They are plain functions: what
# they return is exactly the JSON the API receives, so a scenario can add or
# change any field of it.

DEBIAN = "images:debian/13/cloud"
UBUNTU = "images:ubuntu/24.04/cloud"

def a_box(name = DEBIAN, type = "container"):
    """The box `name` of that type, as boxes() lists it: the one that is there,
    or one added now (which the harness removes when the scenario ends)."""
    for b in boxes():
        if b["name"] == name and b["type"] == type:
            return b
    box_add(name, type = type)
    for b in boxes():
        if b["name"] == name and b["type"] == type:
            return b
    fail("the box %s (%s) was added but is not listed" % (name, type))

def machine(name, box = DEBIAN, **fields):
    """A machine spec; any API field can be given as a keyword."""
    m = {"name": name, "box": box}
    m.update(fields)
    return m

# The fields of a small VM, for helpers that build a machine themselves.
VM = {"type": "vm", "memory_mib": 512, "boot_timeout_seconds": 600}

def vm(name, box = DEBIAN, **fields):
    """A virtual machine with little memory: the host runs at most two at a time."""
    m = machine(name, box = box, **VM)
    m.update(fields)
    return m

def shell(name, script, **fields):
    """A shell provisioner (type shell)."""
    p = {"type": "shell", "name": name, "script": script}
    p.update(fields)
    return p

def file_prov(name, upload, destination, **fields):
    """A file provisioner: unpacks an upload in the guest."""
    p = {"type": "file", "name": name, "upload": upload, "destination": destination}
    p.update(fields)
    return p

def private_net(ip, **fields):
    n = {"type": "private_network", "ip": ip}
    n.update(fields)
    return n

def forward(guest, host, **fields):
    n = {"type": "forwarded_port", "guest": guest, "host": host}
    n.update(fields)
    return n

def folder(host, guest, **fields):
    f = {"host": host, "guest": guest}
    f.update(fields)
    return f

def http_server_script(port, body):
    """A provisioner script that serves `body` on `port` from a systemd unit,
    so that it survives the provisioner and a reboot. Debian and Ubuntu cloud
    images have python3 and systemd."""
    return """#!/bin/bash
set -eu
mkdir -p /srv/e2e-www
printf '%%s\\n' '{body}' > /srv/e2e-www/index.html
cat > /etc/systemd/system/e2e-www-{port}.service <<UNIT
[Unit]
Description=wei e2e listener on {port}
[Service]
ExecStart=/usr/bin/python3 -m http.server {port} --directory /srv/e2e-www
Restart=always
[Install]
WantedBy=multi-user.target
UNIT
systemctl daemon-reload
systemctl enable --now e2e-www-{port}.service
""".format(port = port, body = body).replace("%%", "%")

def http_get_script(host, port):
    """A script that fetches / from inside a guest with bash alone (minimal
    images have no curl), retrying for a minute."""
    return """#!/bin/bash
set -u
for i in $(seq 1 60); do
  if exec 3<>/dev/tcp/{host}/{port}; then
    printf 'GET / HTTP/1.0\\r\\nHost: x\\r\\n\\r\\n' >&3
    cat <&3
    exit 0
  fi
  sleep 1
done
echo "could not connect to {host}:{port}" >&2
exit 1
""".format(host = host, port = port)

def counter_script(name):
    """A script that appends a line to a file in the guest: the number of
    lines is the number of times the provisioner ran (see count_runs)."""
    return "#!/bin/sh\nmkdir -p /var/lib/e2e && echo ran >> /var/lib/e2e/{n} && echo {n}-ran\n".format(n = name)

def prov(env, machine, name):
    """The machine's record of one provisioner, or None."""
    for p in status(env, machine)["provisioners"]:
        if p["name"] == name:
            return p
    return None
