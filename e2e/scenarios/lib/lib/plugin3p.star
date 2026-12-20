# Helpers of the scenarios of third-party plugins (docs/plugins.md, docs/plugin-authors.md): packages are made with the tool a publisher uses (plugin_pack),
# given to the daemon through its API, reviewed and turned on by a person. The plugin's code is the probe's (the program of the end-to-end build).
load("lib/plugin.star", "ppath", "pget", "pwait")

PROBE_COMMAND = "/opt/probe/probe"

def p3manifest(name = "pgbackup", version = "1.0.0", callback = False, extra = "", publisher = "Acme Ltd", title = "Backups (test)", description = "Takes dumps. Written by the test.", volume_path = "/var/lib/wei-plugin/data", quota = 8388608, processes = 128, memory = 64, attack = False):
    """The text of a third-party manifest for the probe's code: its HTTP endpoints, a volume `data`, health. `extra` is appended as more top-level YAML. attack=True adds the endpoint `attack` that the hostile mode of the probe program answers (a real Incus only)."""
    eps = [
        '{name: status, kind: http, callers: [machine, person, daemon], methods: [GET], path: /v1/status, listener: {kind: socket}}',
        '{name: echo, kind: http, callers: [machine, person], methods: [GET, POST], path: /v1/echo, listener: {kind: socket}, max_request: 4096, max_response: 65536, rate: 120, concurrent: 4}',
        '{name: data, kind: http, callers: [person], methods: [GET, PUT], path: /v1/data, listener: {kind: socket}, max_request: 65536}',
        '{name: big, kind: http, callers: [machine, person], methods: [GET], path: /v1/big, listener: {kind: socket}, max_response: 262144}',
        '{name: headers, kind: http, callers: [machine, person], methods: [GET], path: /v1/headers, listener: {kind: socket}, max_response: 4096}',
        '{name: crash, kind: http, callers: [person], methods: [POST], path: /v1/crash, listener: {kind: socket}}',
        '{name: health, kind: http, callers: [daemon, person], methods: [GET], path: /v1/health, listener: {kind: socket}, max_response: 16384}',
    ]
    if attack:
        eps.append('{name: attack, kind: http, callers: [person], methods: [POST], path: /v1/attack, listener: {kind: socket}, max_request: 4096, max_response: 65536, rate: 600, concurrent: 2}')
    perms = ["volume:data", "serves-machines:status", "serves-machines:echo", "serves-machines:big", "serves-machines:headers"]
    cbs = "[]"
    if callback:
        eps.append('{name: machines, kind: http, callers: [person, machine], methods: [GET], path: /v1/machines, listener: {kind: socket}, rate: 6000, concurrent: 8}')
        perms += ["callback:machines.list", "serves-machines:machines"]
        cbs = "[machines.list]"
    lines = [
        "schema: 1",
        "name: " + name,
        "version: " + version,
        "publisher: {name: " + json.encode(publisher) + ", url: \"https://acme.example\"}",
        "title: " + json.encode(title),
        "description: " + json.encode(description),
        "command: [" + PROBE_COMMAND + "]",
        "port: 9001",
        "resources: {memory_mib: %d, cpus: 1, processes: %d}" % (memory, processes),
        "volumes: [{name: data, path: %s, quota_bytes: %d}]" % (volume_path, quota),
        "endpoints:",
    ] + ["  - " + e for e in eps] + [
        "callbacks: " + cbs,
        "permissions: [" + ", ".join(perms) + "]",
        "health: health",
    ]
    return "\n".join(lines) + "\n" + extra

def p3pack(name = "pgbackup", version = "1.0.0", callback = False, extra = "", readme = "", files = None, **kw):
    """A package of the probe's code: on the fake target the file system is a stand-in (the probe's code runs inside the daemon), on a real Incus it carries the
    static program of the build."""
    return plugin_pack(p3manifest(name = name, version = version, callback = callback, extra = extra, **kw), files = files, readme = readme, program = (TARGET != "fake"))

def _forget(digest):
    # What the scenario staged goes at its end, even after a failure: a package belongs to the daemon, not to an environment, and the next scenario names its own.
    api_request("DELETE", "/plugin-packages/" + digest + "?delete_data=true")

def p3stage(pk, sha = None, as_ = "", expect = 201):
    """Gives the package to the daemon as a person does and returns the API's answer (the review is in json.metadata). sha: the digest the person expects
    (the package's own by default; "" says none)."""
    q = []
    if sha == None:
        sha = pk["digest"]
    if sha != "":
        q.append("sha256=" + sha)
    if as_ != "":
        q.append("as=" + as_)
    r = api_request("POST", "/plugin-packages" + ("?" + "&".join(q) if q else ""), raw_body = pk["body"], headers = {"Content-Type": "application/octet-stream"}, timeout = 120)
    assert_eq(r["status"], expect, str(r)[:600])
    if r["status"] < 300:
        on_cleanup(lambda: _forget(r["json"]["metadata"]["digest"]))
    return r

def p3field(r):
    """The field a refusal names."""
    f = r["json"]["metadata"].get("fields", [])
    return f[0]["pointer"] if f else ""

def p3enable(e, name, pkg, machines = None, wait = True, timeout = 240, expect = 200):
    """Turns a staged package on as a person does after the review: the manifest's hash, the package's digest and the machines it may serve."""
    digest = pkg["source"]["digest"] if "source" in pkg else pkg["digest"]
    body = {"enabled": True, "accept": pkg["manifest"]["hash"], "package": digest}
    if machines != None:
        body["machines"] = machines
    r = api_request("PUT", ppath(e, name), body = body)
    assert_eq(r["status"], expect, str(r)[:600])
    if expect != 200:
        return r
    if wait:
        return pwait(e, name, "running", timeout)
    return r["json"]["metadata"]

def p3packages():
    r = api_request("GET", "/plugin-packages")
    assert_eq(r["status"], 200, str(r))
    return r["json"]["metadata"]

def p3uninstall(digest, delete_data = False, expect = 200):
    r = api_request("DELETE", "/plugin-packages/" + digest + ("?delete_data=true" if delete_data else ""))
    assert_eq(r["status"], expect, str(r)[:600])
    return r

def p3changes(e = ""):
    """The change log's plugin lines as text, newest first."""
    r = api_request("GET", "/changes?kind=plugin&limit=200" + ("&environment=" + e if e else ""))
    assert_eq(r["status"], 200, str(r)[:300])
    return [x["action"] + " " + x.get("subject", "") + " " + x.get("outcome", "") + ": " + x.get("detail", "") for x in r["json"]["metadata"]["entries"]]
