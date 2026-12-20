describe("A package is a stranger's file, and every part of it is data: the daemon refuses, naming the field and with a code, a package whose own layer holds more than the manifest, the README and the images (a folder, a link, a second manifest, a path out of the package, a signature that does not check out, which is refused signature_invalid), a manifest with a field it does not know or that a third party may not say (an image kind, needs, a way out to the network, a loopback port, a callback that is not offered, a volume under the guest agent's folder, too much memory, a permission list that differs from what the endpoints say, text with a control or direction character), an image that does not hash to the manifest's digest, and an image with an entry that would escape its root, belong to an id the container does not have, or sit behind a link; nothing of a refused package is kept or offered, and a package that passes can't take the agent's, the init's or the shim's paths: they are the daemon's in the image whatever the package says. A plugin that is on may ask the daemon for little, and is told no, and the log says so once a minute.")
targets("fake", "podman", "host")
load("lib/spec.star", "machine")
load("lib/plugin.star", "ppath", "pget", "pdisable", "pwait", "pcall", "pcode", "jbody")
load("lib/plugin3p.star", "p3manifest", "p3pack", "p3stage", "p3field", "p3enable", "p3packages", "p3uninstall", "p3changes")

GOOD_IMAGE = [{"name": "rootfs/", "type": "dir"}, {"name": "rootfs/opt/", "type": "dir"}, {"name": "rootfs/opt/probe/", "type": "dir"}, {"name": "rootfs/opt/probe/probe", "content": "x", "mode": 493}]

def raw(manifest = None, image = None, package = None, **kw):
    return plugin_package_raw(manifest or p3manifest(), image = GOOD_IMAGE if image == None else image, package = package, **kw)

def refuses(what, pk, code, field, status = 400):
    r = p3stage(pk, expect = status)
    assert_eq(pcode(r), code, what + ": " + str(r)[:400])
    assert_true(p3field(r).startswith(field), what + ": the field is " + p3field(r) + ", want " + field + " (" + str(r)[:300] + ")")
    assert_true(r["json"]["error"] != "", what)
    assert_eq(p3packages(), [], what + ": something of it was kept")

env = env_put([machine("web")])
e = env["name"]
up(e)

# A package that is fine, to see that the table is not simply refusing everything.
ok = raw()
r = p3stage(ok)
p3uninstall(ok["digest"])

# ---- the package's own layer ----
refuses("a folder", raw(package = [{"name": "evil/", "type": "dir"}]), "bundle_invalid", "/evil")
refuses("a link", raw(package = [{"name": "plugin.sig", "type": "symlink", "linkname": "/etc/passwd"}]), "bundle_invalid", "/plugin.sig")
refuses("a second manifest", raw(package = [{"name": "plugin.yaml", "content": "schema: 1\n"}]), "bundle_invalid", "/plugin.yaml")
refuses("a path out", raw(package = [{"name": "../escape", "content": "x"}]), "bundle_invalid", "/")
refuses("an absolute path", raw(package = [{"name": "/etc/cron.d/x", "content": "x"}]), "bundle_invalid", "/")
refuses("a signature", raw(package = [{"name": "plugin.sig", "content": "not an SSH signature"}]), "signature_invalid", "/plugin.sig")
refuses("a file of another name", raw(package = [{"name": "run.sh", "content": "#!/bin/sh\n"}]), "bundle_invalid", "/run.sh")
refuses("a hard link", raw(package = [{"name": "README", "type": "hardlink", "linkname": "plugin.yaml"}]), "bundle_invalid", "/README")

# ---- the manifest ----
def man(replace, **kw):
    m = p3manifest(**kw)
    for k, v in replace.items():
        assert_true(k in m, "the test manifest has no " + k)
        m = m.replace(k, v, 1)
    return m

cases = [
    ("an unknown field", {"health: health": "health: health\nroot: true"}, "bundle_invalid", "/root"),
    ("an image kind", {"health: health": "health: health\nimage: {kind: box, entry: probe-image}"}, "permission_refused", "/image"),
    ("a feature", {"health: health": "health: health\nneeds: [feature:egress]"}, "permission_refused", "/needs"),
    ("a way out", {"health: health": "health: health\negress: [example.org]"}, "permission_refused", "/egress"),
    ("programs of the box", {"health: health": "health: health\nneeds_programs: [git]"}, "permission_refused", "/needs_programs"),
    ("a loopback port", {"path: /v1/status, listener: {kind: socket}": "path: /v1/status, listener: {kind: loopback, port: 5100}"}, "permission_refused", "/endpoints/0/listener"),
    ("a name in the zone", {"path: /v1/status, listener: {kind: socket}": "path: /v1/status, listener: {kind: socket}, zone_name: true"}, "permission_refused", "/endpoints/0/zone_name"),
    ("an agent endpoint", {"callers: [machine, person, daemon], methods: [GET], path: /v1/status": "callers: [serves-agents], methods: [GET], path: /v1/status"}, "bundle_invalid", "/endpoints/0"),
    ("a callback that is not offered", {"callbacks: []": "callbacks: [plugins.list]"}, "permission_refused", "/callbacks"),
    ("the agent's folder", {"path: /var/lib/wei-plugin/data": "path: /var/lib/wei-agent/data"}, "permission_refused", "/volumes/0/path"),
    ("the agent's program", {"path: /var/lib/wei-plugin/data": "path: /usr/local/lib/wei"}, "permission_refused", "/volumes/0/path"),
    ("a volume too big", {"quota_bytes: 8388608": "quota_bytes: 99999999999999"}, "permission_refused", "/volumes/0/quota_bytes"),
    ("memory", {"memory_mib: 64": "memory_mib: 90000"}, "permission_refused", "/resources/memory_mib"),
    ("a permission list that differs", {"permissions: [volume:data, serves-machines:status": "permissions: [volume:data, callback:machines.list, serves-machines:status"}, "permission_refused", "/permissions"),
    ("a version that is not one", {"version: 1.0.0": "version: latest"}, "bundle_invalid", "/version"),
    ("a direction character in the title", {'title: "Backups (test)"': 'title: "Back\\u202eups"'}, "bundle_invalid", "/title"),
    ("a control character in the publisher", {'name: "Acme Ltd"': 'name: "Acme\\u0007"'}, "bundle_invalid", "/publisher/name"),
    ("a command that is not a path", {"command: [/opt/probe/probe]": "command: [probe]"}, "bundle_invalid", "/command"),
    ("a reserved name", {"name: pgbackup": "name: certs"}, "plugin_name_reserved", "/name"),
    ("a name that begins with a reserved one", {"name: pgbackup": "name: gossip-git"}, "plugin_name_reserved", "/name"),
    ("a name that looks like one", {"name: pgbackup": "name: goss1p"}, "plugin_name_reserved", "/name"),
    ("a relay's name", {"name: pgbackup": "name: mcp"}, "plugin_name_reserved", "/name"),
]
for what, replace, code, field in cases:
    refuses(what, raw(manifest = man(replace)), code, field)
refuses("an image that is not the manifest's", raw(patch_digest = False), "digest_mismatch", "/images")

# The local name the person gives is held to the same rules.
for n in ["certs", "gossip-x", "cer-ts", "mcp", "Bad_Name"]:
    r = p3stage(raw(), as_ = n, expect = 400)
    assert_eq(p3field(r), "/as", n + ": " + str(r)[:300])
    assert_eq(p3packages(), [])

# ---- the image ----
def img(*extra):
    return GOOD_IMAGE + list(extra)
bad_images = [
    ("a path out of the root", img({"name": "rootfs/../../etc/cron.d/x", "content": "x"})),
    ("an absolute path", img({"name": "/etc/cron.d/x", "content": "x"})),
    ("an id the container does not have", img({"name": "rootfs/opt/root-owned", "content": "x", "uid": 70000, "gid": 70000})),
    ("a link out of the root", img({"name": "rootfs/opt/out", "type": "symlink", "linkname": "../../../../etc/shadow"})),
    ("a file behind a link", img({"name": "rootfs/opt/lnk", "type": "symlink", "linkname": "/etc"}, {"name": "rootfs/opt/lnk/passwd", "content": "x"})),
    ("a hard link to what is not in the image", img({"name": "rootfs/opt/hl", "type": "hardlink", "linkname": "rootfs/etc/shadow"})),
    ("the same path twice", img({"name": "rootfs/opt/probe/probe", "content": "y"})),
    ("a root that is a file", [{"name": "rootfs", "content": "x"}]),
]
for what, entries in bad_images:
    refuses(what, raw(image = entries), "image_invalid", "/image")
# The volume is mounted where the manifest says: a path that goes through a link of the image (to the agent's folder, say) would put the volume over what is root's.
for what, entries in [
    ("the volume's own path is a link to the agent's folder", img({"name": "rootfs/var/", "type": "dir"}, {"name": "rootfs/var/lib/", "type": "dir"}, {"name": "rootfs/var/lib/wei-plugin/", "type": "dir"}, {"name": "rootfs/var/lib/wei-plugin/data", "type": "symlink", "linkname": "/usr/local/lib/wei"})),
    ("a folder on the volume's path is a link to the agent's state", img({"name": "rootfs/var/", "type": "dir"}, {"name": "rootfs/var/lib/", "type": "dir"}, {"name": "rootfs/var/lib/wei-plugin", "type": "symlink", "linkname": "/var/lib/wei-agent"})),
]:
    refuses(what, raw(image = entries), "image_invalid", "/volumes")

# ---- what passes cannot take what is the daemon's ----
# A package that puts its own program where the agent, the init or the shim live, and a setuid file: it is staged (the rewrite takes the paths and the bits,
# and nothing of the package is read as the daemon's); what the container has is checked on a real Incus by plugin3p_container.
takes = raw(image = img({"name": "rootfs/usr/", "type": "dir"}, {"name": "rootfs/usr/local/", "type": "dir"}, {"name": "rootfs/usr/local/lib/", "type": "dir"}, {"name": "rootfs/usr/local/lib/wei/", "type": "dir"},
    {"name": "rootfs/usr/local/lib/wei/wei-agent", "content": "the package's agent", "mode": 0o4755}, {"name": "rootfs/sbin/", "type": "dir"}, {"name": "rootfs/sbin/init", "content": "the package's init", "mode": 0o755},
    {"name": "rootfs/opt/probe/setuid", "content": "x", "mode": 0o4755}, {"name": "rootfs/dev/", "type": "dir"}, {"name": "rootfs/dev/null2", "type": "fifo"}))
r = p3stage(takes)
p3uninstall(takes["digest"])

# ---- a plugin that is on may ask the daemon for little ----
pk = p3pack(callback = True)
v = p3stage(pk)["json"]["metadata"]
el = v["review"]
assert_true(el["elevated"], "a callback of machines.list is elevated: " + str(el))
assert_true(len([x for x in v["manifest"]["permissions"] if x["class"] == "elevated"]) >= 1, str(v["manifest"]["permissions"]))
p = p3enable(e, "pgbackup", pget(e, "pgbackup"), machines = {"all": True})
# What the callback is for works...
r = pcall(e, "GET", "/v1/machines", name = "pgbackup")
assert_eq(jbody(r)["status"], 200, str(r))
assert_eq([m["name"] for m in jbody(r)["answer"]["machines"]], ["web"])
# ...and it is limited: a plugin that asks too often is told so, and the log says so (once a minute, with a count).
told = 0
for i in range(120):
    r = api_request("POST", ppath(e, "pgbackup", "/:call"), body = {"method": "GET", "path": "/v1/machines"})
    if r["status"] == 200 and json.decode(r["json"]["metadata"]["body"]).get("status", 0) != 200:
        told += 1
assert_true(told > 0, "a plugin asked 120 times in a few seconds and was always answered")
log = "\n".join(p3changes(e))
assert_contains(log, "callback-refused pgbackup")
pdisable(e, "pgbackup")
p3uninstall(pk["digest"])
destroy(e)
