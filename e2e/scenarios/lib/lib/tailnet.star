# Helpers for the tailnet_* scenarios: peers of the simulated tailnet, and probes that run
# inside a machine (python3 is in every image these scenarios use).

def tn_peer(name):
    """A node of the simulated tailnet with the standard services (7000 probe, 7001 who). Returns {name, ip4, ip6}."""
    r = tailnet_call("peer_add", peer = name)
    return {"name": name, "ip4": r["ip4"], "ip6": r["ip6"]}

def tn_ping(peer, ip):
    """The peer pings an address of the tailnet; returns the round trip in ms."""
    return tailnet_call("peer_ping", peer = peer["name"], target = ip)["number"]

def tn_tcp(peer, ip, port, data = "hello"):
    """The peer connects to ip:port, sends data, half-closes and returns what the service sent back."""
    return tailnet_call("peer_tcp", peer = peer["name"], target = ip, port = port, data = data)["text"]

def tn_udp(peer, ip, port, data = "hello"):
    return tailnet_call("peer_udp", peer = peer["name"], target = ip, port = port, data = data)["text"]

# The service that runs in a machine: TCP and UDP echo on both address families, logging who came.
GUEST_SVC = """
import socket, sys, threading
proto, port = sys.argv[1], int(sys.argv[2])
log = open('/tmp/svc-%s-%d.log' % (proto, port), 'a', buffering=1)
if proto == 'tcp':
    s = socket.socket(socket.AF_INET6, socket.SOCK_STREAM)
    s.setsockopt(socket.IPPROTO_IPV6, socket.IPV6_V6ONLY, 0)
    s.setsockopt(socket.SOL_SOCKET, socket.SO_REUSEADDR, 1)
    s.bind(('::', port)); s.listen(16)
    def one(c, a):
        log.write(a[0] + '\\n')
        while True:
            d = c.recv(65536)
            if not d: break
            c.sendall(d)
        c.close()
    while True:
        c, a = s.accept()
        threading.Thread(target = one, args = (c, a), daemon = True).start()
else:
    s = socket.socket(socket.AF_INET6, socket.SOCK_DGRAM)
    s.setsockopt(socket.IPPROTO_IPV6, socket.IPV6_V6ONLY, 0)
    s.bind(('::', port))
    while True:
        d, a = s.recvfrom(65536)
        log.write(a[0] + '\\n')
        s.sendto(d, a)
"""

def guest_serve(env, machine, proto, port):
    """Starts the echo service in the machine."""
    guest_exec(env, machine, "cat >/tmp/svc.py <<'PY'\n%s\nPY\nsetsid nohup python3 /tmp/svc.py %s %d >/tmp/svc-%s-%d.out 2>&1 </dev/null &\nsleep 0.5; : >/dev/null" % (GUEST_SVC, proto, port, proto, port))

def guest_seen(env, machine, proto, port):
    """The addresses the service in the machine has seen, one per connection."""
    r = guest_exec(env, machine, "cat /tmp/svc-%s-%d.log 2>/dev/null; true" % (proto, port))
    # a dual-stack socket shows an IPv4 peer as ::ffff:a.b.c.d
    return [l.replace("::ffff:", "") for l in r["output"].split("\n") if l.strip()]

def guest_tcp(env, machine, ip, port, data = "hello", check = True):
    """The machine connects to ip:port (a probe server: mode E echoes), sends data and returns what came back."""
    code = "import socket\ns = socket.create_connection((%r, %d), timeout = 10)\ns.sendall(b'E' + bytes(8) + %r.encode())\ns.shutdown(socket.SHUT_WR)\nprint(s.makefile('rb').read().decode(), end = '')" % (ip, port, data)
    return guest_exec(env, machine, "python3 - <<'PY'\n%s\nPY" % code, check = check, timeout = 30)

def guest_udp(env, machine, ip, port, data = "Phello", check = True):
    """One datagram from the machine to ip:port (a probe server: 'P' echoes); returns what came back."""
    code = "import socket\ns = socket.socket(socket.AF_INET6 if ':' in %r else socket.AF_INET, socket.SOCK_DGRAM)\ns.settimeout(4)\nfor i in range(3):\n    s.sendto(%r.encode(), (%r, %d))\n    try:\n        print(s.recv(4096).decode(), end = '')\n        break\n    except Exception:\n        pass" % (ip, data, ip, port)
    return guest_exec(env, machine, "python3 - <<'PY'\n%s\nPY" % code, check = check, timeout = 30)

def guest_link(env, machine):
    """What the machine shows of the link: interface, addresses, routes of the network's ranges."""
    r = guest_exec(env, machine, "ip -br addr show wei0 2>&1; ip route show | grep -E '^100\\.' ; ip -6 route show | grep -E '^fd7a:' ; true", check = False)
    return r["output"]

def guest_link_present(env, machine):
    r = guest_exec(env, machine, "ip link show wei0 >/dev/null 2>&1 && echo yes || echo no", check = False)
    return r["output"].strip() == "yes"

def tn_no_leaks():
    """Fails if anything tried to leave the simulated tailnet's namespace (its only way out is a dummy interface that is watched)."""
    r = tailnet_call("leaks")
    assert_eq(r["number"], 0, "something tried to leave the simulated tailnet's namespace:\n" + "\n".join(r["lines"]))

def guest_lookup(env, machine, name):
    """The addresses the machine's resolver gives for a name (getent hosts), and how long it took in seconds."""
    t0 = now()
    r = guest_exec(env, machine, "getent ahosts %s | awk '{print $1}' | sort -u | tr '\\n' ' '; true" % name, check = False, timeout = 60)
    return {"addrs": r["output"].split(), "seconds": now() - t0}

SUFFIX = "tail-scale.ts.net"

# A machine's root can put any packet it likes into the interface: a raw socket bound to the interface sends
# what it is given, with any source and any destination. This is the attacker's tool of the hostile scenario.
RAW_PY = """
import socket, struct, sys, time
def csum(b):
    if len(b) % 2: b += b'\\0'
    s = sum(struct.unpack('!%dH' % (len(b) // 2), b))
    while s >> 16: s = (s & 0xffff) + (s >> 16)
    return ~s & 0xffff
def packet(proto, src, dst, l4):
    h = struct.pack('!BBHHHBBH4s4s', 0x45, 0, 20 + len(l4), 1, 0, 64, proto, 0, socket.inet_aton(src), socket.inet_aton(dst))
    h = h[:10] + struct.pack('!H', csum(h)) + h[12:]
    return h + l4
def udp(src, dst, sport, dport, data):
    u = struct.pack('!HHHH', sport, dport, 8 + len(data), 0) + data
    ps = struct.pack('!4s4sBBH', socket.inet_aton(src), socket.inet_aton(dst), 0, 17, len(u))
    c = csum(ps + u) or 0xffff
    return packet(17, src, dst, u[:6] + struct.pack('!H', c) + u[8:])
def tcp_syn(src, dst, sport, dport):
    t = struct.pack('!HHIIBBHHH', sport, dport, 1000, 0, 5 << 4, 2, 8192, 0, 0)
    ps = struct.pack('!4s4sBBH', socket.inet_aton(src), socket.inet_aton(dst), 0, 6, len(t))
    t = t[:16] + struct.pack('!H', csum(ps + t)) + t[18:]
    return packet(6, src, dst, t)
s = socket.socket(socket.AF_INET, socket.SOCK_RAW, socket.IPPROTO_RAW)
s.setsockopt(socket.IPPROTO_IP, socket.IP_HDRINCL, 1)
s.setsockopt(socket.SOL_SOCKET, socket.SO_BINDTODEVICE, b'wei0')
def snd(pkt, dst):
    # the kernel may refuse (broadcast, no route): that too is an answer to the attack
    try:
        s.sendto(pkt, (dst, 0))
    except OSError:
        pass
"""

def guest_raw(env, machine, script_tail, check = True, timeout = 60):
    """Runs python in the machine with the attacker's tools (s is a raw socket bound to the interface; packet, udp, tcp_syn build packets)."""
    return guest_exec(env, machine, "python3 - <<'PY'\n%s\n%s\nPY" % (RAW_PY, script_tail), check = check, timeout = timeout)

def guest_bulk(env, machine, ip, port, direction, seconds):
    """Starts a bulk transfer in the machine, in the background, for about `seconds`: direction "up" sends to a probe server (mode S),
    "down" receives from it (mode G). The result, MB/s, is in /tmp/bulk.out when it is done (see guest_bulk_result)."""
    code = """import socket, struct, time
s = socket.create_connection(('%s', %d), timeout = 20)
t0 = time.time(); n = 0
if '%s' == 'up':
    s.sendall(b'S' + bytes(8))
    buf = bytes(65536)
    while time.time() - t0 < %d:
        s.sendall(buf); n += len(buf)
    s.shutdown(socket.SHUT_WR); s.recv(8)
else:
    s.sendall(b'G' + struct.pack('>Q', 4 << 30))
    while time.time() - t0 < %d:
        d = s.recv(1 << 20)
        if not d: break
        n += len(d)
print('%%d' %% (n / (time.time() - t0) / 1e6))
""" % (ip, port, direction, seconds, seconds)
    guest_exec(env, machine, "rm -f /tmp/bulk.out; cat >/tmp/bulk.py <<'PY'\n%s\nPY\n(setsid nohup sh -c 'python3 /tmp/bulk.py >/tmp/bulk.out 2>&1' </dev/null >/dev/null 2>&1 &)" % code)

def guest_bulk_result(env, machine, timeout = 60):
    """Waits for the transfer that guest_bulk started and returns its speed in MB/s."""
    out = []
    def got():
        r = guest_exec(env, machine, "cat /tmp/bulk.out", check = False)["output"].strip()
        assert_true(r != "", "the transfer has not finished")
        out.append(r)
    retry(got, timeout = timeout, every = 1)
    return int(out[0].split()[-1])

def terminal_ms(env, machine):
    """How long a person typing in the machine's terminal waits for the echo of a command, in ms."""
    t0 = now()
    terminal(env, machine, [("send", "echo typed-here\n"), ("expect", "typed-here")])
    return int((now() - t0) * 1000)

def tn_roundtrip(e, machine, m, laptop):
    """Everything a member does with a peer, in both directions: ping, TCP and UDP over IPv4 and IPv6 from the machine, and from the
    peer to services in the machine, which must see the peer's own address (never the host's or a bridge address)."""
    # The machine reaches the peer.
    rtt = guest_exec(e, machine, "ping -c 3 -W 3 %s" % laptop["ip4"], timeout = 30)
    rtt6 = guest_exec(e, machine, "ping -6 -c 3 -W 3 %s" % laptop["ip6"], timeout = 30)
    assert_eq(guest_tcp(e, machine, laptop["ip4"], 7000, "tcp4")["output"], "tcp4")
    assert_eq(guest_tcp(e, machine, laptop["ip6"], 7000, "tcp6")["output"], "tcp6")
    assert_eq(guest_udp(e, machine, laptop["ip4"], 7000, "Pudp4")["output"], "Pudp4")
    assert_eq(guest_udp(e, machine, laptop["ip6"], 7000, "Pudp6")["output"], "Pudp6")

    # The peer reaches the machine, and the service sees the peer's own address.
    guest_serve(e, machine, "tcp", 8080)
    guest_serve(e, machine, "udp", 8081)
    log("peer pings the machine: %s ms" % tn_ping(laptop, m["ip4"]))
    log("peer pings the machine (IPv6): %s ms" % tn_ping(laptop, m["ip6"]))
    assert_eq(tn_tcp(laptop, m["ip4"], 8080, "to-v4"), "to-v4")
    assert_eq(tn_tcp(laptop, m["ip6"], 8080, "to-v6"), "to-v6")
    assert_eq(tn_udp(laptop, m["ip4"], 8081, "u4"), "u4")
    assert_eq(tn_udp(laptop, m["ip6"], 8081, "u6"), "u6")
    seen = guest_seen(e, machine, "tcp", 8080) + guest_seen(e, machine, "udp", 8081)
    for want in [laptop["ip4"], laptop["ip6"]]:
        assert_true(want in seen, "the service in the machine saw the peer's own address %s; it saw %s" % (want, seen))
    for s in seen:
        assert_true(s == laptop["ip4"] or s == laptop["ip6"], "only the peer's address, never the host's or a bridge address: " + s)

