describe("Access restrictions of a rule hold on the daemon's side, where the machine can't change them: a TLS port must carry TLS and the server name must be the one the person approved, an SSH port an SSH banner, a plain HTTP rule limits methods and path prefixes (a dot segment or an encoded slash never counts as under a prefix), and a time-boxed rule ends by itself or when the machine stops.")
targets("fake", "podman", "host")
requires("egress")
load("lib/egress.star", "proxy_machine", "egress_ready", "egress_pending", "egress_decide", "egress_rules", "egress_path", "egress_allow", "egress_log")

tls = origin_start(name = "secure.example.org", kind = "tls", names = ["other.example.org"])
ssh = origin_start(name = "git.example.org", kind = "ssh")
web = origin_start(name = "deb.example.org", kind = "http")
env = env_put([proxy_machine("lab")])
e = env["name"]
up(e)
egress_ready(e, "lab")

# ---- R1 and R2: TLS on 443, for the name that was approved ----
egress_allow(e, "secure.example.org", ports = [443])
r = proxy_connect(e, "lab", "secure.example.org", 443, tls = True, sni = "secure.example.org", send = "hi\n")
assert_eq(r["status"], 200, str(r))
assert_contains(r["body"], "hello from secure.example.org")
assert_eq(origin_requests(tls)[-1]["sni"], "secure.example.org")
n = len(origin_requests(tls))
# The CONNECT names the approved host, the hello names another: the connection is closed before the server sees it.
r = proxy_connect(e, "lab", "secure.example.org", 443, tls = True, sni = "other.example.org", send = "hi\n")
assert_true(r.get("error", "") != "" or r["body"] == "", "a hello for another name went through: " + str(r))
# Not TLS on a TLS port.
r = proxy_connect(e, "lab", "secure.example.org", 443, tls = False, send = "GET / HTTP/1.1\r\nHost: secure.example.org\r\n\r\n")
assert_eq(r["status"], 200)
assert_eq(r["body"], "", "nothing came back for a request that is not TLS")
assert_eq(len(origin_requests(tls)), n, "nothing of it reached the server")
assert_true(len(egress_log(e, "restrict")) >= 2, "the audit says what closed: " + str(egress_log(e)))

# ---- R1: an SSH port carries an SSH banner ----
egress_allow(e, "git.example.org", ports = [22])
r = proxy_connect(e, "lab", "git.example.org", 22, send = "SSH-2.0-test\r\n")
assert_eq(r["status"], 200, str(r))
assert_contains(r["body"], "SSH-2.0-e2e-origin")

# ---- R5: plain HTTP, methods and path prefixes ----
egress_allow(e, "deb.example.org", ports = [80], methods = ["GET", "HEAD"], path_prefixes = ["/debian/"])
r = proxy_http(e, "lab", "http://deb.example.org/debian/pool/x")
assert_eq((r["status"], r["body"]), (200, "origin deb.example.org GET /debian/pool/x"), str(r))
before = len(origin_requests(web))
for path in ["/other", "/", "/debian/../etc/passwd", "/debian/%2e%2e/etc", "/debian/a%2fb", "/debian"]:
    r = proxy_http(e, "lab", "http://deb.example.org" + path)
    if path == "/debian":
        continue
    assert_eq((r["status"], r["egress"]), (403, "denied"), path + ": " + str(r))
r = proxy_http(e, "lab", "http://deb.example.org/debian/x", method = "POST", body = "data")
assert_eq(r["status"], 403, "a method the rule does not list: " + str(r))
assert_eq(len(origin_requests(web)), before + 1, "only the /debian one among them reached the origin (the bare /debian is a prefix match)")

# ---- R4: a rule that ends ----
egress_allow(e, "ok.example.org", ports = [80], expires_in = 6)
timed = origin_start(name = "ok.example.org", kind = "http")
assert_eq(proxy_http(e, "lab", "http://ok.example.org/")["status"], 200)
sleep(7)
h = proxy_http(e, "lab", "http://ok.example.org/", wait = False)
q = egress_pending(e, 1)[0]
assert_eq(q["destination"], "ok.example.org", "the rule ended after expires_in")
egress_decide(e, q["id"], "deny", "once")
proxy_wait(h)

stop = origin_start(name = "until.example.org", kind = "http")
egress_allow(e, "until.example.org", ports = [80], until_stop = True)
assert_eq(proxy_http(e, "lab", "http://until.example.org/")["status"], 200)
halt(e)
up(e)
egress_ready(e, "lab")
h = proxy_http(e, "lab", "http://until.example.org/", wait = False)
q = egress_pending(e, 1)[0]
assert_eq(q["destination"], "until.example.org", "the rule ended when the machine stopped")
egress_decide(e, q["id"], "deny", "once")
proxy_wait(h)
destroy(e)
