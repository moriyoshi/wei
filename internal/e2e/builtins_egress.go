package e2e

import (
	"bytes"
	"context"
	"crypto/sha256"
	"crypto/x509"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"

	"go.starlark.net/starlark"

	"github.com/moriyoshi/wei/client"
)

// The egress scenarios (docs/egress.md): isolated machines whose programs reach the internet only through the proxy of their
// guest agent, with the daemon deciding. The "internet" is a set of origins (origin.go) that the runner starts beside the
// daemon; the daemon of the end-to-end build maps public-looking addresses to them (internal/egress/seam_on.go), after its own
// refusal check, so a scenario exercises the real policy and the real path with no real site in reach.
//
// A program in the machine is played by python3: in the guest through `incus exec` on a real target, and, on the fake target
// (where the guest agent runs in the daemon's process), on the runner's machine with the proxy address the fake engine wrote.

const (
	// egressOriginsEnv and egressOriginsDefault are internal/egress.OriginsFileEnv and OriginsFileDefault (they exist only in
	// the build with the seam, which the runner can't import).
	egressOriginsEnv     = "WEI_EGRESS_TEST_ORIGINS_FILE"
	egressOriginsDefault = "/run/wei/egress-test-origins"
)

// egressPaths is implemented by a target that has its own places for the seam (the fake target).
type egressPaths interface {
	// EgressPaths: the origins file, and the folder in which the fake engine says where each machine's proxy is ("" for a real
	// target, where the program runs in the guest).
	EgressPaths() (origins, proxies string)
}

func (s *Session) egressPlaces() (origins, proxies string) {
	if ep, ok := s.target.(egressPaths); ok {
		return ep.EgressPaths()
	}
	return egressOriginsDefault, ""
}

// egressCap says whether the egress scenarios can run: python3 plays the program, and the daemon must be the build that has
// the seam (the shipped one has none, and the scenarios would have nothing to reach).
func egressCap() Cap {
	if _, err := exec.LookPath("python3"); err != nil {
		return Cap{Reason: "python3 is not installed (it plays the program in the machine)"}
	}
	bin := "/usr/bin/weid"
	if p, err := exec.LookPath("weid"); err == nil {
		bin = p
	}
	b, err := os.ReadFile(bin)
	if err != nil {
		return Cap{Reason: "the daemon's binary can't be read: " + err.Error()}
	}
	if !bytes.Contains(b, []byte(egressOriginsEnv)) {
		return Cap{Reason: bin + " has no test seam for the egress feature (build it with -tags egress_test: make daemon-egress-test, which make e2e-pkg uses)"}
	}
	return Cap{OK: true}
}

// the program in the machine
const egressClientPy = `
import base64, hashlib, http.client, json, socket, ssl, sys, time
a = json.loads(sys.argv[1])
out = {}
def done():
    print(json.dumps(out)); sys.exit(0)
try:
    host, port = a["proxy"].rsplit(":", 1)
    if a["mode"] == "http":
        c = http.client.HTTPConnection(host, int(port), timeout=a["timeout"])
        body = base64.b64decode(a["body"]) if a.get("body") else None
        if a.get("body_size"): body = b"x" * a["body_size"]
        c.request(a["method"], a["url"], body=body, headers=a.get("headers") or {})
        r = c.getresponse()
        data = r.read()
        out["status"] = r.status
        out["headers"] = {k.lower(): v for k, v in r.getheaders()}
        out["length"] = len(data)
        out["sha"] = hashlib.sha256(data).hexdigest()[:16]
        out["body"] = data[:4096].decode("utf-8", "replace")
        out["egress"] = r.getheader("X-Wei-Egress") or ""
    elif a["mode"] == "https":
        # HTTPS through the proxy (CONNECT), the certificate verified as a program does: against the system's store (what the
        # agent's CA installation is for) or against the PEM that was given. Several requests share a connection as long as
        # the server and the host keep it; "tunnels" says how many CONNECTs it took.
        if a.get("ca") == "insecure":
            ctx = ssl.create_default_context(); ctx.check_hostname = False; ctx.verify_mode = ssl.CERT_NONE
        elif a.get("ca"):
            ctx = ssl.create_default_context(cadata=a["ca"])
        else:
            ctx = ssl.create_default_context()
        if a.get("alpn"): ctx.set_alpn_protocols(a["alpn"])
        out["results"] = []
        out["tunnels"] = 0
        conn = None
        def tunnel():
            s = socket.create_connection((host, int(port)), timeout=a["timeout"])
            th = "[%s]" % a["host"] if ":" in a["host"] else a["host"]
            s.sendall(("CONNECT %s:%d HTTP/1.1\r\nHost: %s:%d\r\n\r\n" % (th, a["target_port"], th, a["target_port"])).encode())
            buf = b""
            while b"\r\n\r\n" not in buf:
                d = s.recv(4096)
                if not d: break
                buf += d
            head, _, rest = buf.partition(b"\r\n\r\n")
            lines = head.decode("latin1").split("\r\n")
            st = int(lines[0].split(" ")[1]) if lines and lines[0].startswith("HTTP/") else 0
            out["tunnels"] += 1
            if st != 200:
                hs = {}
                for l in lines[1:]:
                    if ":" in l:
                        k, v = l.split(":", 1); hs[k.strip().lower()] = v.strip()
                return None, {"status": st, "headers": hs, "egress": hs.get("x-wei-egress", ""), "body": rest.decode("utf-8", "replace")[:4096]}
            ts = ctx.wrap_socket(s, server_hostname=a["host"])
            c = http.client.HTTPConnection(a["host"], a["target_port"], timeout=a["timeout"])
            c.sock = ts
            c.auto_open = 0
            return c, None
        for rq in a["requests"]:
            res = {}
            try:
                if conn is None or conn.sock is None:
                    conn, refused = tunnel()
                    if conn is None:
                        res = refused
                        out["results"].append(res)
                        continue
                hdrs = {"Host": a["host"]}
                hdrs.update(rq.get("headers") or {})
                body = base64.b64decode(rq["body"]) if rq.get("body") else None
                conn.request(rq["method"], rq["path"], body=body, headers=hdrs)
                r = conn.getresponse()
                data = r.read()
                res = {"status": r.status, "headers": {k.lower(): v for k, v in r.getheaders()}, "body": data[:4096].decode("utf-8", "replace"), "length": len(data), "egress": r.getheader("X-Wei-Egress") or ""}
                if r.will_close: conn = None
            except Exception as e:
                res = {"status": 0, "error": "%s: %s" % (type(e).__name__, e)}
                conn = None
            out["results"].append(res)
        if out["results"]:
            for k, v in out["results"][0].items(): out[k] = v
    else:
        s = socket.create_connection((host, int(port)), timeout=a["timeout"])
        th = "[%s]" % a["host"] if ":" in a["host"] else a["host"]
        s.sendall(("CONNECT %s:%d HTTP/1.1\r\nHost: %s:%d\r\n\r\n" % (th, a["target_port"], th, a["target_port"])).encode())
        buf = b""
        while b"\r\n\r\n" not in buf:
            d = s.recv(4096)
            if not d: break
            buf += d
        head, _, rest = buf.partition(b"\r\n\r\n")
        lines = head.decode("latin1").split("\r\n")
        out["status"] = int(lines[0].split(" ")[1]) if lines and lines[0].startswith("HTTP/") else 0
        hs = {}
        for l in lines[1:]:
            if ":" in l:
                k, v = l.split(":", 1); hs[k.strip().lower()] = v.strip()
        out["headers"] = hs
        out["egress"] = hs.get("x-wei-egress", "")
        if out["status"] == 200:
            conn = s
            if a.get("tls"):
                ctx = ssl.create_default_context(); ctx.check_hostname = False; ctx.verify_mode = ssl.CERT_NONE
                try:
                    conn = ctx.wrap_socket(s, server_hostname=a.get("sni") or None)
                except Exception as e:
                    out["error"] = "handshake: %s" % e
                    done()
            if a.get("send"):
                conn.sendall(a["send"].encode())
            conn.settimeout(a["timeout"])
            data = rest
            try:
                while True:
                    d = conn.recv(65536)
                    if not d: break
                    data += d
            except Exception as e:
                out["error"] = "read: %s" % e
            out["body"] = data[:4096].decode("utf-8", "replace")
            out["length"] = len(data)
        else:
            out["body"] = rest.decode("utf-8", "replace")
except Exception as e:
    out["error"] = "%s: %s" % (type(e).__name__, e)
done()
`

// the program in the machine that has no proxy settings: the transparent way out (docs/egress.md). It uses the system's resolver
// and the machine's default route, as any program does, or speaks DNS and UDP itself.
const egressDirectPy = `
import ipaddress, json, socket, ssl, struct, sys, time
a = json.loads(sys.argv[1])
out = {}
t0 = time.time()
def done():
    out["elapsed"] = round(time.time() - t0, 2)
    print(json.dumps(out)); sys.exit(0)
def kind(e):
    if isinstance(e, ConnectionResetError): return "reset"
    if isinstance(e, ConnectionRefusedError): return "refused"
    if isinstance(e, (socket.timeout, TimeoutError)): return "timeout"
    if isinstance(e, socket.gaierror): return "resolve"
    if isinstance(e, OSError) and e.errno in (101, 113, 65): return "unreachable"
    return type(e).__name__
def fail(e):
    out["error"] = "%s: %s" % (type(e).__name__, e)
    out["kind"] = kind(e)
    done()
def connect():
    src = (a["bind"], 0) if a.get("bind") else None
    return socket.create_connection((a["host"], a["port"]), timeout=a["timeout"], source_address=src)
def qname(n):
    return b"".join(bytes([len(l)]) + l.encode() for l in n.strip(".").split(".")) + b"\0"
def skipname(m, i):
    while True:
        l = m[i]
        if l == 0: return i + 1
        if l & 0xC0 == 0xC0: return i + 2
        i += 1 + l
def readname(m, i):
    out = []
    while True:
        l = m[i]
        if l == 0: return ".".join(out)
        if l & 0xC0 == 0xC0:
            i = ((l & 0x3F) << 8) | m[i+1]
            continue
        out.append(m[i+1:i+1+l].decode("ascii", "replace")); i += 1 + l
TYPES = {"A": 1, "NS": 2, "CNAME": 5, "SOA": 6, "PTR": 12, "MX": 15, "TXT": 16, "AAAA": 28, "HTTPS": 65, "ANY": 255}
RCODES = {0: "NOERROR", 1: "FORMERR", 2: "SERVFAIL", 3: "NXDOMAIN", 4: "NOTIMP", 5: "REFUSED"}
try:
    m = a["mode"]
    if m == "getaddr":
        try:
            out["addresses"] = sorted({r[4][0] for r in socket.getaddrinfo(a["host"], None, socket.AF_INET)})
        except Exception as e:
            fail(e)
    elif m == "http":
        s = connect()
        if a.get("tls"):
            ctx = ssl.create_default_context(); ctx.check_hostname = False; ctx.verify_mode = ssl.CERT_NONE
            s = ctx.wrap_socket(s, server_hostname=a.get("sni") or a["host"])
        s.settimeout(a["timeout"])
        s.sendall(("GET %s HTTP/1.1\r\nHost: %s\r\nConnection: close\r\n\r\n" % (a["path"], a.get("hostname") or a["host"])).encode())
        buf = b""
        try:
            while True:
                d = s.recv(65536)
                if not d: break
                buf += d
        except Exception as e:
            out["read_error"] = "%s: %s" % (type(e).__name__, e)
            out["kind"] = kind(e)
        head, _, body = buf.partition(b"\r\n\r\n")
        line = head.split(b"\r\n")[0].decode("latin1")
        out["status"] = int(line.split(" ")[1]) if line.startswith("HTTP/") else 0
        out["body"] = body[:4096].decode("utf-8", "replace")
        out["length"] = len(body)
        if not buf: out["error"] = out.get("read_error", "closed with no answer")
    elif m == "tcp":
        s = connect()
        out["connected"] = True
        s.settimeout(a["timeout"])
        if a.get("send"): s.sendall(a["send"].encode())
        try:
            d = s.recv(4096)
            out["data"] = d.decode("utf-8", "replace")
            out["closed"] = (d == b"")
        except Exception as e:
            out["error"] = "%s: %s" % (type(e).__name__, e)
            out["kind"] = kind(e)
    elif m == "udp":
        s = socket.socket(socket.AF_INET, socket.SOCK_DGRAM); s.settimeout(a["timeout"])
        if a.get("bind"): s.bind((a["bind"], 0))
        s.sendto(a["send"].encode(), (a["host"], a["port"]))
        out["sent"] = True
        try:
            d, _ = s.recvfrom(4096)
            out["reply"] = True; out["data"] = d.decode("utf-8", "replace")
        except Exception as e:
            out["reply"] = False; out["kind"] = kind(e)
    elif m == "dns":
        server = a.get("server")
        if not server:
            for l in open("/etc/resolv.conf"):
                if l.startswith("nameserver"):
                    server = l.split()[1]; break
        port = a.get("port") or 53
        out["server"] = server
        edns = bool(a.get("edns"))
        msg = struct.pack(">HHHHHH", 0x4321, 0x0100, 1, 0, 0, 1 if edns else 0) + qname(a["name"]) + struct.pack(">HH", TYPES[a["qtype"]], 1)
        if edns:
            msg += b"\0" + struct.pack(">HHIH", 41, 1232, 0, 0)
        if a.get("tcp"):
            s = socket.create_connection((server, port), timeout=a["timeout"], source_address=((a["bind"], 0) if a.get("bind") else None))
            s.sendall(struct.pack(">H", len(msg)) + msg)
            n = struct.unpack(">H", s.recv(2))[0]
            r = b""
            while len(r) < n: r += s.recv(n - len(r))
        else:
            s = socket.socket(socket.AF_INET, socket.SOCK_DGRAM); s.settimeout(a["timeout"])
            if a.get("bind"): s.bind((a["bind"], 0))
            s.sendto(msg, (server, port))
            r = s.recv(4096)
        out["rcode"] = RCODES.get(r[3] & 15, str(r[3] & 15))
        out["truncated"] = bool(r[2] & 2)
        out["authoritative"] = bool(r[2] & 4)
        out["size"] = len(r)
        qd, an, ns, ar = struct.unpack(">HHHH", r[4:12])
        i = 12
        for _ in range(qd): i = skipname(r, i) + 4
        answers = []
        ttls = []
        for _ in range(an):
            i = skipname(r, i)
            t, c, ttl, l = struct.unpack(">HHIH", r[i:i+10]); i += 10
            if t == 1: answers.append(str(ipaddress.IPv4Address(r[i:i+4]))); ttls.append(ttl)
            elif t == 28: answers.append(str(ipaddress.IPv6Address(r[i:i+16]))); ttls.append(ttl)
            elif t == 12: answers.append(readname(r, i)); ttls.append(ttl)
            elif t == 6:
                j = skipname(r, i); j = skipname(r, j)
                out["serial"] = struct.unpack(">I", r[j:j+4])[0]
                ttls.append(ttl)
            i += l
        out["answers"] = answers
        out["ttls"] = ttls
        out["authority"] = ns
        for _ in range(ns):
            i = skipname(r, i)
            t, c, ttl, l = struct.unpack(">HHIH", r[i:i+10]); i += 10 + l
        ede = []
        for _ in range(ar):
            i = skipname(r, i)
            t, c, ttl, l = struct.unpack(">HHIH", r[i:i+10]); i += 10
            if t == 41:
                j = i
                while j + 4 <= i + l:
                    code, ol = struct.unpack(">HH", r[j:j+4])
                    if code == 15 and ol >= 2: ede.append({"code": struct.unpack(">H", r[j+4:j+6])[0], "text": r[j+6:j+4+ol].decode("utf-8", "replace")})
                    j += 4 + ol
            i += l
        out["ede"] = ede
except Exception as e:
    fail(e)
done()
`

type proxyJob struct {
	done   chan struct{}
	result starlark.Value
	err    error
}

type egressState struct {
	mu      sync.Mutex
	origins []*origin
	seq     int
	jobs    map[int]*proxyJob
	hosts   int // for the addresses
}

func (s *Session) egressSt() *egressState {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.egress == nil {
		s.egress = &egressState{jobs: map[int]*proxyJob{}}
		origins, _ := s.egressPlaces()
		s.cleanups = append(s.cleanups, cleanup{what: "the origins of the egress scenario", do: func(ctx context.Context) error {
			st := s.egress
			st.mu.Lock()
			for _, o := range st.origins {
				o.ln.Close()
				if o.gitRoot != "" {
					_ = os.RemoveAll(o.gitRoot)
				}
			}
			st.origins = nil
			st.mu.Unlock()
			_, err := s.target.RunHost(ctx, "rm -f "+shQuote(origins))
			return err
		}})
	}
	return s.egress
}

// writeOrigins puts the mapping where the daemon's seam reads it.
func (s *Session) writeOrigins(st *egressState) error {
	origins, _ := s.egressPlaces()
	return s.writeHostFile(origins, strings.TrimRight(originTable(st.origins), "\n"), "644")
}

// proxyAddress is where the machine's program finds its proxy.
func (s *Session) proxyAddress(env, machine string, port int) (string, error) {
	_, proxies := s.egressPlaces()
	if proxies == "" {
		if port == 0 {
			port = 3128
		}
		return "127.0.0.1:" + strconv.Itoa(port), nil
	}
	file := proxies + "/" + env + "." + machine
	deadline := time.Now().Add(20 * time.Second)
	for {
		b, err := os.ReadFile(file)
		if err == nil && strings.TrimSpace(string(b)) != "" {
			return strings.TrimSpace(string(b)), nil
		}
		if time.Now().After(deadline) {
			return "", fmt.Errorf("the fake engine has no proxy for %s/%s (%s): is the machine running, isolated and via proxy, and has the daemon attached?", env, machine, file)
		}
		if err := sleepCtx(s.ctx, 100*time.Millisecond); err != nil {
			return "", err
		}
	}
}

func (s *Session) runScript(script, env, machine string, args map[string]any, timeout time.Duration) (starlark.Value, error) {
	_, proxies := s.egressPlaces()
	b, _ := json.Marshal(args)
	cmd := "python3 -c " + shQuote(script) + " " + shQuote(string(b))
	if proxies == "" {
		inst, err := s.instanceOf(env, machine)
		if err != nil {
			return nil, err
		}
		cmd = "incus exec " + shQuote(inst) + " -- " + cmd + " </dev/null"
	}
	ctx, cancel := ctxTimeout(s.ctx, timeout+20*time.Second)
	defer cancel()
	res, err := s.target.RunHost(ctx, cmd)
	if err != nil {
		return nil, err
	}
	line := strings.TrimSpace(res.Output)
	if i := strings.LastIndex(line, "\n"); i >= 0 {
		line = line[i+1:]
	}
	var out map[string]any
	if err := json.Unmarshal([]byte(line), &out); err != nil {
		return nil, fmt.Errorf("the program in the machine said %q (exit %d)", clipMiddle(res.Output, 600), res.Code)
	}
	if _, has := out["status"]; !has {
		out["status"] = 0
	}
	return goToStarlark(out)
}

func (s *Session) startProgram(env, machine string, args map[string]any, timeout time.Duration, wait bool) (starlark.Value, error) {
	return s.startScript(egressClientPy, env, machine, args, timeout, wait)
}

// startScript runs a program of the machine now (wait) or in the background, returning a handle for proxy_wait.
func (s *Session) startScript(script, env, machine string, args map[string]any, timeout time.Duration, wait bool) (starlark.Value, error) {
	if _, proxies := s.egressPlaces(); script == egressDirectPy && proxies != "" {
		return nil, errors.New("a program with no proxy settings needs a machine with a network of its own: the fake target has none (use the podman or host target)")
	}
	if !wait {
		st := s.egressSt()
		st.mu.Lock()
		st.seq++
		id := st.seq
		job := &proxyJob{done: make(chan struct{})}
		st.jobs[id] = job
		st.mu.Unlock()
		go func() {
			job.result, job.err = s.runScript(script, env, machine, args, timeout)
			close(job.done)
		}()
		return starlark.MakeInt(id), nil
	}
	return s.runScript(script, env, machine, args, timeout)
}

// startScriptAny is startScript for a program that does not need the machine to have a network of its own (it asks the agent's resolver, which the
// fake target has too).
func (s *Session) startScriptAny(script, env, machine string, args map[string]any, timeout time.Duration, wait bool) (starlark.Value, error) {
	if wait {
		return s.runScript(script, env, machine, args, timeout)
	}
	st := s.egressSt()
	st.mu.Lock()
	st.seq++
	id := st.seq
	job := &proxyJob{done: make(chan struct{})}
	st.jobs[id] = job
	st.mu.Unlock()
	go func() {
		job.result, job.err = s.runScript(script, env, machine, args, timeout)
		close(job.done)
	}()
	return starlark.MakeInt(id), nil
}

func (s *Session) proxyArgs(env, machine string, port int, extra map[string]any) (map[string]any, error) {
	addr, err := s.proxyAddress(env, machine, port)
	if err != nil {
		return nil, err
	}
	extra["proxy"] = addr
	return extra, nil
}

// terminalEcho opens the machine's terminal, runs `cat` there (the kernel's tty echoes each typed byte at once, so the delay is
// the way out and back through the agent and the daemon), and times count keystrokes, gap apart.
func terminalEcho(s *Session, th *starlark.Thread, args starlark.Tuple, kwargs []starlark.Tuple) (starlark.Value, error) {
	var env, machine string
	count, gap := 40, number(50)
	timeout := number(120)
	if err := starlark.UnpackArgs("terminal_echo", args, kwargs, "env", &env, "machine", &machine, "count?", &count, "gap_ms?", &gap, "timeout?", &timeout); err != nil {
		return nil, err
	}
	ac, err := s.cl()
	if err != nil {
		return nil, err
	}
	ctx, cancel := context.WithTimeout(s.ctx, time.Duration(float64(timeout)*float64(time.Second)))
	defer cancel()
	term, err := ac.c.OpenTerminal(ctx, env, machine, client.TerminalOptions{Cols: 80, Rows: 24})
	if err != nil {
		return nil, apiErr(err)
	}
	defer func() { _ = term.Close() }()
	chunks := make(chan []byte, 256)
	go func() {
		buf := make([]byte, 4096)
		for {
			n, err := term.Read(buf)
			if n > 0 {
				chunks <- append([]byte(nil), buf[:n]...)
			}
			if err != nil {
				close(chunks)
				return
			}
		}
	}()
	waitFor := func(text string, limit time.Duration) (time.Duration, error) {
		start := time.Now()
		var seen []byte
		t := time.NewTimer(limit)
		defer t.Stop()
		for {
			select {
			case c, ok := <-chunks:
				if !ok {
					return 0, errors.New("the terminal ended")
				}
				seen = append(seen, c...)
				if bytes.Contains(seen, []byte(text)) {
					return time.Since(start), nil
				}
			case <-t.C:
				return 0, fmt.Errorf("no %q within %v; got %q", text, limit, seen)
			case <-ctx.Done():
				return 0, ctx.Err()
			}
		}
	}
	if _, err := term.Write([]byte("echo READY-$((20+22)); cat >/dev/null\n")); err != nil {
		return nil, err
	}
	if _, err := waitFor("READY-42", 30*time.Second); err != nil {
		return nil, err
	}
	time.Sleep(300 * time.Millisecond)
	out := make([]starlark.Value, 0, count)
	for i := 0; i < count; i++ {
		for len(chunks) > 0 {
			<-chunks
		}
		ch := string(rune('a' + i%26))
		start := time.Now()
		if _, err := term.Write([]byte(ch)); err != nil {
			return nil, err
		}
		if _, err := waitFor(ch, 10*time.Second); err != nil {
			return nil, err
		}
		out = append(out, starlark.Float(float64(time.Since(start))/float64(time.Millisecond)))
		time.Sleep(time.Duration(float64(gap) * float64(time.Millisecond)))
	}
	return starlark.NewList(out), nil
}

func egressBuiltins() []builtinDef {
	return []builtinDef{
		{Name: "terminal_echo", Usage: `terminal_echo(env, machine, count=40, gap_ms=50, timeout=120)`, API: true, CanFail: true,
			Doc: "Types count characters, gap_ms apart, into a `cat` in the machine's terminal and returns how long each took to come back, in milliseconds (a list of numbers): the delay a person feels. Used to see what a big transfer over the same guest agent does to it.",
			Fn:  terminalEcho},
		{Name: "origin_start", Usage: `origin_start(name="", kind="http", port=0, addr="", names=[], extra="", trusted=True, client_auth="")`, Needs: CapEgress, CanFail: true,
			Doc: "Starts a server that stands for the internet, and tells the daemon's egress seam (the build for tests) where it is: a public-looking address that the daemon's policy treats as any other public address, and, with name, a DNS name that resolves to it. kind is git (an https origin that serves one git repository, `/org/repo.git`, with git's smart-HTTP backend and asks for the token in extra, as a bearer or a basic password: origin_git_commit and origin_git_delete change it, origin_requests shows what each request carried), http (answers `origin <Host> <METHOD> <path>` and the extra text; /bulk/N sends N bytes; /slow/N answers after N seconds; /echo sends the body back), https (the same over TLS 1.2+ with HTTP/1.1, with a certificate for name and names that the daemon's seam trusts, so that a rule that inspects can verify it; origin_requests then also has `auth` and every `headers` of each request that reached it), tls (a self-signed certificate for name and names; answers `hello from <SNI> ...`) ssh (sends an SSH banner) or forward (passes every connection to a real server named by extra, `host:port`, and records one `forward` request for each; it is how a scenario lets a build reach a real package mirror and nothing else, and it needs the `internet` capability to be of use). addr reuses an address (another port, another name) of an earlier origin; without it a new one is taken. port defaults to 80 for http, 443 for https and tls, 22 for ssh and 80 for forward. trusted=False (https only) leaves the certificate out of what the daemon trusts, so that the host cannot verify the server: it is how a scenario makes an upstream whose authority the host does not know. client_auth (https only) makes the server ask its clients for a certificate: `request` goes on without one, `require` refuses a client that has none, or one that the origin's own client authority did not issue (origin_client_cert makes them; origin_requests then has the `client` common name of what a request's connection presented). Returns {id, name, addr, port, kind}, and for https and tls also `certificate` (PEM) and `spki_sha256` (hex SHA-256 of the key, what a pin names). Everything is removed when the scenario ends. Nothing of the real internet is contacted, except by a forward origin: the build for tests reaches only what the origins file lists.",
			Fn: func(s *Session, th *starlark.Thread, args starlark.Tuple, kwargs []starlark.Tuple) (starlark.Value, error) {
				var name, kind, addr, extra, clientAuth string
				var port int
				var names *starlark.List
				kind = "http"
				trusted := true
				if err := starlark.UnpackArgs("origin_start", args, kwargs, "name?", &name, "kind?", &kind, "port?", &port, "addr?", &addr, "names?", &names, "extra?", &extra, "trusted?", &trusted, "client_auth?", &clientAuth); err != nil {
					return nil, err
				}
				if clientAuth != "" && clientAuth != "request" && clientAuth != "require" {
					return nil, fmt.Errorf("client_auth is request or require, not %q", clientAuth)
				}
				if clientAuth != "" && kind != "https" {
					return nil, errors.New("client_auth is for kind https")
				}
				if port == 0 {
					port = map[string]int{"http": 80, "https": 443, "tls": 443, "ssh": 22, "forward": 80, "git": 443}[kind]
				}
				st := s.egressSt()
				st.mu.Lock()
				defer st.mu.Unlock()
				if addr == "" {
					st.hosts++
					addr = fmt.Sprintf("8.8.%d.%d", 4+st.hosts/200, 10+st.hosts%200)
				}
				o := &origin{id: len(st.origins) + 1, name: name, addr: addr, port: port, kind: kind, extra: extra, untrusted: !trusted, clientAuth: clientAuth}
				if clientAuth != "" {
					var err error
					if o.clientCA, err = newOriginCA("wei e2e client CA " + name); err != nil {
						return nil, err
					}
					if o.rogueCA, err = newOriginCA("wei e2e rogue CA"); err != nil {
						return nil, err
					}
				}
				cn := []string{}
				if name != "" {
					cn = append(cn, name)
				}
				if names != nil {
					for i := 0; i < names.Len(); i++ {
						if str, ok := starlark.AsString(names.Index(i)); ok {
							cn = append(cn, str)
						}
					}
				}
				if kind == "tls" || kind == "https" || kind == "git" {
					c, err := selfSigned(cn)
					if err != nil {
						return nil, err
					}
					o.cert = c
				}
				if err := startOrigin(o); err != nil {
					return nil, err
				}
				st.origins = append(st.origins, o)
				if err := s.writeOrigins(st); err != nil {
					return nil, err
				}
				if o.cert != nil {
					leaf, err := x509.ParseCertificate(o.cert.Certificate[0])
					if err != nil {
						return nil, err
					}
					sum := sha256.Sum256(leaf.RawSubjectPublicKeyInfo)
					return dictOf("id", o.id, "name", name, "addr", addr, "port", port, "kind", kind,
						"certificate", string(pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: leaf.Raw})), "spki_sha256", hex.EncodeToString(sum[:])), nil
				}
				return dictOf("id", o.id, "name", name, "addr", addr, "port", port, "kind", kind), nil
			}},
		{Name: "origin_client_cert", Usage: `origin_client_cert(origin, name="wei-client", days=30, key="ecdsa", rogue=False)`, Needs: CapEgress, CanFail: true,
			Doc: "Makes a client certificate for a person to import (the daemon holds it and presents it to a server that asks): an origin started with client_auth has an authority of its own that issues them, and accepts only what it issued. days says how long it is valid (a negative number: it ended long ago), key is ecdsa, rsa or ed25519, and rogue=True signs it with another authority that the origin does not know, so that the origin refuses it. Returns {certificate, key} (PEM; the key is PKCS#8 and not encrypted) and `subject`.",
			Fn: func(s *Session, th *starlark.Thread, args starlark.Tuple, kwargs []starlark.Tuple) (starlark.Value, error) {
				var d *starlark.Dict
				name, key := "wei-client", "ecdsa"
				days := 30
				rogue := false
				if err := starlark.UnpackArgs("origin_client_cert", args, kwargs, "origin", &d, "name?", &name, "days?", &days, "key?", &key, "rogue?", &rogue); err != nil {
					return nil, err
				}
				id := 0
				if v, ok, _ := d.Get(starlark.String("id")); ok {
					id, _ = starlark.AsInt32(v)
				}
				st := s.egressSt()
				st.mu.Lock()
				defer st.mu.Unlock()
				for _, o := range st.origins {
					if o.id != id {
						continue
					}
					if o.clientCA == nil {
						return nil, errors.New("this origin has no client authority: start it with client_auth")
					}
					ca := o.clientCA
					if rogue {
						ca = o.rogueCA
					}
					c, k, err := ca.issue(name, days, key)
					if err != nil {
						return nil, err
					}
					return dictOf("certificate", c, "key", k, "subject", name), nil
				}
				return nil, errors.New("no such origin")
			}},
		{Name: "origin_file", Usage: `origin_file(origin, path, body="", status=200, location="")`, Needs: CapEgress, CanFail: true,
			Doc: "Makes an http or https origin answer one path with bytes (body: for a third-party package, plugin_pack's or plugin_sign's `body`) and a status, or, with location, with a redirect to it (status 302 unless it is given). It is how a scenario stands for a place a package is published, for the daemon's own fetch (POST /plugin-packages/:fetch). The answer carries Content-Length and no content encoding.",
			Fn: func(s *Session, th *starlark.Thread, args starlark.Tuple, kwargs []starlark.Tuple) (starlark.Value, error) {
				var d *starlark.Dict
				var path, body, location string
				status := 0
				if err := starlark.UnpackArgs("origin_file", args, kwargs, "origin", &d, "path", &path, "body?", &body, "status?", &status, "location?", &location); err != nil {
					return nil, err
				}
				if !strings.HasPrefix(path, "/") {
					return nil, errors.New("origin_file: path starts with /")
				}
				if status == 0 {
					status = 200
					if location != "" {
						status = 302
					}
				}
				id := 0
				if v, ok, _ := d.Get(starlark.String("id")); ok {
					id, _ = starlark.AsInt32(v)
				}
				st := s.egressSt()
				st.mu.Lock()
				defer st.mu.Unlock()
				for _, o := range st.origins {
					if o.id == id {
						if o.kind != "http" && o.kind != "https" {
							return nil, errors.New("origin_file: the origin is not http or https")
						}
						o.setFile(path, originFile{status: status, body: []byte(body), location: location})
						return starlark.None, nil
					}
				}
				return nil, errors.New("no such origin")
			}},
		{Name: "origin_requests", Usage: "origin_requests(origin)", Needs: CapEgress, CanFail: true,
			Doc: "What an origin has seen so far: a list of {kind, host, method, path, sni, bytes}, in order (for an https origin also `auth`, `headers` and, when its client_auth had the connection present a certificate, `client`). An empty list is how a scenario shows that nothing reached the origin.",
			Fn: func(s *Session, th *starlark.Thread, args starlark.Tuple, kwargs []starlark.Tuple) (starlark.Value, error) {
				var d *starlark.Dict
				if err := starlark.UnpackArgs("origin_requests", args, kwargs, "origin", &d); err != nil {
					return nil, err
				}
				id := 0
				if v, ok, _ := d.Get(starlark.String("id")); ok {
					id, _ = starlark.AsInt32(v)
				}
				st := s.egressSt()
				st.mu.Lock()
				defer st.mu.Unlock()
				for _, o := range st.origins {
					if o.id == id {
						return goToStarlark(o.requests())
					}
				}
				return nil, errors.New("no such origin")
			}},
		{Name: "fake_old_agent", Usage: `fake_old_agent(env, machine, old=True)`, Needs: CapEgress, CanFail: true,
			Doc: "Makes the guest agent of a machine of the fake target one of an older build that has no `egress-ca/1` (it can't put a CA in a trust store), or, with old=False, a current one again. The machine's real agent can't be made old, so this runs on the fake target only (it is an error on the others). The marker is removed when the scenario ends.",
			Fn: func(s *Session, th *starlark.Thread, args starlark.Tuple, kwargs []starlark.Tuple) (starlark.Value, error) {
				var env, machine string
				old := true
				if err := starlark.UnpackArgs("fake_old_agent", args, kwargs, "env", &env, "machine", &machine, "old?", &old); err != nil {
					return nil, err
				}
				_, proxies := s.egressPlaces()
				if proxies == "" {
					return nil, errors.New("only the fake target can have a machine with an older agent")
				}
				file := proxies + "/" + env + "." + machine + ".no-ca"
				if old {
					s.mu.Lock()
					s.cleanups = append(s.cleanups, cleanup{what: "the older agent of " + machine, do: func(ctx context.Context) error {
						_, err := s.target.RunHost(ctx, "rm -f "+shQuote(file))
						return err
					}})
					s.mu.Unlock()
					return starlark.None, s.writeHostFile(file, "", "644")
				}
				_, err := s.target.RunHost(s.ctx, "rm -f "+shQuote(file))
				return starlark.None, err
			}},
		{Name: "fake_catalog", Usage: `fake_catalog(offline=False, flaw="")`, Needs: CapEgress, CanFail: true,
			Doc: "Two things the fake target's catalogue and plugin images do on request, for the scenarios of the image of a plugin made from a box (plugin_box_image): offline=True makes every build of a catalogue box fail as on a host with no network (the build machine can't reach its package mirror); flaw names what is wrong with the box the plugins look at next, so that the checks of the image run against an image that is not a good one: vm (a virtual machine), arch (another architecture), unmarked (not marked as the plugin's image); profile, nic, device, raw-lxc (what the container made from it has); no-git, old-git, no-account, init-starting, nics, no-loopback (what the program finds inside). flaw=\"\" and offline=False take both away. The target's own fake only: it is an error on the others, whose boxes are real. The markers are removed when the scenario ends.",
			Fn: func(s *Session, th *starlark.Thread, args starlark.Tuple, kwargs []starlark.Tuple) (starlark.Value, error) {
				var flaw string
				var offline bool
				if err := starlark.UnpackArgs("fake_catalog", args, kwargs, "offline?", &offline, "flaw?", &flaw); err != nil {
					return nil, err
				}
				_, proxies := s.egressPlaces()
				if proxies == "" {
					return nil, errors.New("only the fake target has a catalogue and plugin images that can be made to misbehave")
				}
				for _, m := range []struct {
					file string
					on   bool
					text string
				}{{"catalog-offline", offline, ""}, {"plugin-box-flaw", flaw != "", flaw}} {
					file := proxies + "/" + m.file
					if m.on {
						s.mu.Lock()
						s.cleanups = append(s.cleanups, cleanup{what: "the marker " + m.file, do: func(ctx context.Context) error {
							_, err := s.target.RunHost(ctx, "rm -f "+shQuote(file))
							return err
						}})
						s.mu.Unlock()
						if err := s.writeHostFile(file, m.text, "644"); err != nil {
							return nil, err
						}
						continue
					}
					if _, err := s.target.RunHost(s.ctx, "rm -f "+shQuote(file)); err != nil {
						return nil, err
					}
				}
				return starlark.None, nil
			}},
		{Name: "origin_stop", Usage: "origin_stop(origin)", Needs: CapEgress, CanFail: true,
			Doc: "Stops an origin: its address stays mapped, and nothing listens there, so a connect fails as to a host that is down.",
			Fn: func(s *Session, th *starlark.Thread, args starlark.Tuple, kwargs []starlark.Tuple) (starlark.Value, error) {
				var d *starlark.Dict
				if err := starlark.UnpackArgs("origin_stop", args, kwargs, "origin", &d); err != nil {
					return nil, err
				}
				id := 0
				if v, ok, _ := d.Get(starlark.String("id")); ok {
					id, _ = starlark.AsInt32(v)
				}
				st := s.egressSt()
				st.mu.Lock()
				defer st.mu.Unlock()
				for _, o := range st.origins {
					if o.id == id {
						return starlark.None, o.ln.Close()
					}
				}
				return nil, errors.New("no such origin")
			}},
		{Name: "proxy_http", Usage: `proxy_http(env, machine, url, method="GET", body="", body_size=0, headers=None, proxy_port=0, timeout=40, wait=True)`, Needs: CapEgress, CanFail: true,
			Doc: "A program in the machine makes a plain HTTP request through the machine's proxy (a request with the whole address, as a program that has http_proxy set sends it). body_size sends that many bytes of \"x\" instead of body (a body that does not fit a command line). Returns {status, headers, body (the first 4 KiB), length, sha, egress (the X-Wei-Egress of a refusal), error}. A first reach waits for a person, so a scenario that needs to answer the question itself calls it with wait=False, which returns a handle, and collects the result with proxy_wait. proxy_port is the machine's egress.proxy_port (default 3128; the fake target ignores it).",
			Fn: func(s *Session, th *starlark.Thread, args starlark.Tuple, kwargs []starlark.Tuple) (starlark.Value, error) {
				var env, machine, url, method, body string
				var headers *starlark.Dict
				var pport, bodySize int
				timeout := number(40)
				wait := true
				method = "GET"
				if err := starlark.UnpackArgs("proxy_http", args, kwargs, "env", &env, "machine", &machine, "url", &url, "method?", &method, "body?", &body, "body_size?", &bodySize, "headers?", &headers, "proxy_port?", &pport, "timeout?", &timeout, "wait?", &wait); err != nil {
					return nil, err
				}
				hs := map[string]any{}
				if headers != nil {
					v, err := fromStarlark(headers)
					if err != nil {
						return nil, err
					}
					hs, _ = v.(map[string]any)
				}
				a, err := s.proxyArgs(env, machine, pport, map[string]any{"mode": "http", "url": url, "method": method, "body": b64(body), "body_size": bodySize, "headers": hs, "timeout": float64(timeout)})
				if err != nil {
					return nil, err
				}
				return s.startProgram(env, machine, a, time.Duration(float64(timeout)*float64(time.Second)), wait)
			}},
		{Name: "proxy_connect", Usage: `proxy_connect(env, machine, host, port, tls=False, sni="", send="", proxy_port=0, timeout=40, wait=True)`, Needs: CapEgress, CanFail: true,
			Doc: "A program in the machine asks the proxy for CONNECT host:port. status is the proxy's answer (200, or a refusal with egress set to the X-Wei-Egress word). After a 200 the program, with tls, makes a TLS handshake with the server name sni (not checking the certificate), sends `send`, and reads until the server closes: body is the first 4 KiB of what came back, and error says what stopped it (a handshake the host closed, for example). Without tls the bytes are sent as they are. wait=False returns a handle for proxy_wait.",
			Fn: func(s *Session, th *starlark.Thread, args starlark.Tuple, kwargs []starlark.Tuple) (starlark.Value, error) {
				var env, machine, host, sni, send string
				var tport, pport int
				var useTLS bool
				timeout := number(40)
				wait := true
				if err := starlark.UnpackArgs("proxy_connect", args, kwargs, "env", &env, "machine", &machine, "host", &host, "port", &tport, "tls?", &useTLS, "sni?", &sni, "send?", &send, "proxy_port?", &pport, "timeout?", &timeout, "wait?", &wait); err != nil {
					return nil, err
				}
				a, err := s.proxyArgs(env, machine, pport, map[string]any{"mode": "connect", "host": host, "target_port": tport, "tls": useTLS, "sni": sni, "send": send, "timeout": float64(timeout)})
				if err != nil {
					return nil, err
				}
				return s.startProgram(env, machine, a, time.Duration(float64(timeout)*float64(time.Second)), wait)
			}},
		{Name: "proxy_https", Usage: `proxy_https(env, machine, host, path="/", method="GET", headers=None, requests=None, port=443, ca="", alpn=None, proxy_port=0, timeout=40, wait=True)`, Needs: CapEgress, CanFail: true,
			Doc: "A program in the machine makes HTTPS requests to host:port through the machine's proxy (CONNECT), verifying the server's certificate as a program does. ca says against what: empty is the system's trust store of the machine (a machine of a real target has the CA of the environment in it when a rule inspects, which is what this proves; on the fake target, whose program runs on the computer of the scenario, the environment's CA certificate is fetched from the daemon and trusted), `insecure` verifies nothing, any other text is a PEM certificate to trust. The requests are `requests` (a list of {method, path, headers, body}) or the one that path, method and headers make; they share a connection while the server and the host keep it, and `tunnels` says how many CONNECTs it took. alpn lists the protocols the program offers (a program that needs h2 offers [\"h2\"]). Returns the result of the first request ({status, headers, body (the first 4 KiB), length, egress (the X-Wei-Egress of a refusal), error}), `results` (all of them) and `tunnels`. A refusal of the CONNECT itself is status 403 with egress; a TLS handshake that fails is error. wait=False returns a handle for proxy_wait.",
			Fn: func(s *Session, th *starlark.Thread, args starlark.Tuple, kwargs []starlark.Tuple) (starlark.Value, error) {
				var env, machine, host, path, method, ca string
				var headers *starlark.Dict
				var reqs, alpn *starlark.List
				port, pport := 443, 0
				timeout := number(40)
				wait := true
				path, method = "/", "GET"
				if err := starlark.UnpackArgs("proxy_https", args, kwargs, "env", &env, "machine", &machine, "host", &host, "path?", &path, "method?", &method, "headers?", &headers, "requests?", &reqs, "port?", &port, "ca?", &ca, "alpn?", &alpn, "proxy_port?", &pport, "timeout?", &timeout, "wait?", &wait); err != nil {
					return nil, err
				}
				list := []any{}
				if reqs != nil {
					v, err := fromStarlark(reqs)
					if err != nil {
						return nil, err
					}
					for _, it := range v.([]any) {
						if m, ok := it.(map[string]any); ok {
							if m["method"] == nil {
								m["method"] = "GET"
							}
							if m["path"] == nil {
								m["path"] = "/"
							}
							if b, ok := m["body"].(string); ok {
								m["body"] = b64(b)
							}
						}
						list = append(list, it)
					}
				} else {
					hs := map[string]any{}
					if headers != nil {
						v, err := fromStarlark(headers)
						if err != nil {
							return nil, err
						}
						hs, _ = v.(map[string]any)
					}
					list = append(list, map[string]any{"method": method, "path": path, "headers": hs})
				}
				var protos []any
				if alpn != nil {
					v, err := fromStarlark(alpn)
					if err != nil {
						return nil, err
					}
					protos, _ = v.([]any)
				}
				if _, proxies := s.egressPlaces(); ca == "" && proxies != "" {
					// The fake target's program is on the computer of the scenario, which does not have the CA in its store: it trusts
					// the environment's CA, which the daemon shows to anyone.
					ac, err := s.cl()
					if err != nil {
						return nil, err
					}
					got, err := ac.c.EgressCA(s.ctx, env)
					if err != nil {
						return nil, apiErr(err)
					}
					if !got.Present {
						return nil, errors.New("the environment has no CA yet: make a rule that inspects first")
					}
					ca = got.Certificate
				}
				a, err := s.proxyArgs(env, machine, pport, map[string]any{"mode": "https", "host": host, "target_port": port, "requests": list, "ca": ca, "alpn": protos, "timeout": float64(timeout)})
				if err != nil {
					return nil, err
				}
				return s.startProgram(env, machine, a, time.Duration(float64(timeout)*float64(time.Second)), wait)
			}},
		{Name: "direct_http", Usage: `direct_http(env, machine, host, port=80, path="/", hostname="", tls=False, sni="", bind="", timeout=40, wait=True)`, Needs: CapEgress, CanFail: true,
			Doc: "A program in the machine with no proxy settings makes a plain HTTP request (or, with tls, an HTTPS one, not checking the certificate) to host:port, the way any program does: host is looked up with the machine's resolver and the connection goes by its default route. On the machines with the transparent way out that is the host's resolver and its redirect. hostname is the Host header (default host); bind is a source address to use. Returns {status, body (the first 4 KiB), length, error, kind (reset, refused, timeout, resolve, unreachable), elapsed}: a connection that the host denies is reset, so error and kind say so. wait=False returns a handle for proxy_wait. Runs in the machine of a real target only.",
			Fn: func(s *Session, th *starlark.Thread, args starlark.Tuple, kwargs []starlark.Tuple) (starlark.Value, error) {
				var env, machine, host, path, hostname, sni, bind string
				port := 80
				var useTLS bool
				timeout := number(40)
				wait := true
				path = "/"
				if err := starlark.UnpackArgs("direct_http", args, kwargs, "env", &env, "machine", &machine, "host", &host, "port?", &port, "path?", &path, "hostname?", &hostname, "tls?", &useTLS, "sni?", &sni, "bind?", &bind, "timeout?", &timeout, "wait?", &wait); err != nil {
					return nil, err
				}
				return s.startScript(egressDirectPy, env, machine, map[string]any{"mode": "http", "host": host, "port": port, "path": path, "hostname": hostname, "tls": useTLS, "sni": sni, "bind": bind, "timeout": float64(timeout)}, time.Duration(float64(timeout)*float64(time.Second)), wait)
			}},
		{Name: "direct_tcp", Usage: `direct_tcp(env, machine, host, port, send="", bind="", timeout=10, wait=True)`, Needs: CapEgress, CanFail: true,
			Doc: "A program in the machine with no proxy settings opens a TCP connection to host:port, sends `send` if given, and reads once. Returns {connected, data, closed, error, kind, elapsed}: connected is true when the handshake finished (with the transparent way out the host accepts and holds a connection that waits for a person, so connected does not mean allowed; a read that fails with kind reset means it was denied). Runs in the machine of a real target only.",
			Fn: func(s *Session, th *starlark.Thread, args starlark.Tuple, kwargs []starlark.Tuple) (starlark.Value, error) {
				var env, machine, host, send, bind string
				var port int
				timeout := number(10)
				wait := true
				if err := starlark.UnpackArgs("direct_tcp", args, kwargs, "env", &env, "machine", &machine, "host", &host, "port", &port, "send?", &send, "bind?", &bind, "timeout?", &timeout, "wait?", &wait); err != nil {
					return nil, err
				}
				return s.startScript(egressDirectPy, env, machine, map[string]any{"mode": "tcp", "host": host, "port": port, "send": send, "bind": bind, "timeout": float64(timeout)}, time.Duration(float64(timeout)*float64(time.Second)), wait)
			}},
		{Name: "direct_udp", Usage: `direct_udp(env, machine, host, port, send="x", bind="", timeout=4)`, Needs: CapEgress, CanFail: true,
			Doc: "A program in the machine sends one UDP datagram to host:port and waits for a reply. Returns {sent, reply, data, kind}. Nothing but DNS leaves an isolated machine over UDP, so a reply from a public address means the way out leaks. Runs in the machine of a real target only.",
			Fn: func(s *Session, th *starlark.Thread, args starlark.Tuple, kwargs []starlark.Tuple) (starlark.Value, error) {
				var env, machine, host, send, bind string
				var port int
				timeout := number(4)
				send = "x"
				if err := starlark.UnpackArgs("direct_udp", args, kwargs, "env", &env, "machine", &machine, "host", &host, "port", &port, "send?", &send, "bind?", &bind, "timeout?", &timeout); err != nil {
					return nil, err
				}
				return s.startScript(egressDirectPy, env, machine, map[string]any{"mode": "udp", "host": host, "port": port, "send": send, "bind": bind, "timeout": float64(timeout)}, time.Duration(float64(timeout)*float64(time.Second)), true)
			}},
		{Name: "direct_dns", Usage: `direct_dns(env, machine, name, qtype="A", server="", tcp=False, bind="", timeout=40, wait=True)`, Needs: CapEgress, CanFail: true,
			Doc: "A program in the machine asks a DNS server for a name by itself (A, AAAA, TXT, MX, CNAME, HTTPS, PTR, NS or ANY), from the source address bind if given. server is the address to ask (default: the machine's own resolver, first line of /etc/resolv.conf); asking any other address makes no difference with the transparent way out, because the host redirects every DNS request to its resolver. Returns {rcode (NOERROR, NXDOMAIN, REFUSED, SERVFAIL...), answers, truncated, server, error, kind, elapsed}. An unknown name waits for a person, so wait=False returns a handle for proxy_wait. Runs in the machine of a real target only.",
			Fn: func(s *Session, th *starlark.Thread, args starlark.Tuple, kwargs []starlark.Tuple) (starlark.Value, error) {
				var env, machine, name, qtype, server, bind string
				var useTCP bool
				timeout := number(40)
				wait := true
				qtype = "A"
				if err := starlark.UnpackArgs("direct_dns", args, kwargs, "env", &env, "machine", &machine, "name", &name, "qtype?", &qtype, "server?", &server, "tcp?", &useTCP, "bind?", &bind, "timeout?", &timeout, "wait?", &wait); err != nil {
					return nil, err
				}
				return s.startScript(egressDirectPy, env, machine, map[string]any{"mode": "dns", "name": name, "qtype": qtype, "server": server, "tcp": useTCP, "bind": bind, "timeout": float64(timeout)}, time.Duration(float64(timeout)*float64(time.Second)), wait)
			}},
		{Name: "resolver_dns", Usage: `resolver_dns(env, machine, name, qtype="A", tcp=False, edns=False, timeout=10, wait=True)`, Needs: CapEgress, CanFail: true,
			Doc: "A program in the machine asks the machine's own resolver (the agent's, on 127.0.0.57:53) for a name by itself, by UDP or TCP, with an EDNS0 OPT if edns; with wait=False it returns a handle for proxy_wait (a name that waits for a person holds the answer). On a real target it runs in the machine and asks the agent's resolver itself, on 127.0.0.57:53, and not the first nameserver of /etc/resolv.conf: on a machine whose resolution goes through systemd-resolved's stub (127.0.0.53; the agent chooses that or a file of its own by whether the network link is routable at its first look, and both are covered) the answer would be the stub's, which never marks one authoritative and drops the extended errors; what the system path does is for `direct_resolve` and `resolver_ready` (its probe). On the fake target the machine is a guest agent in the daemon's process, and the program asks the address its resolver listens on. Returns {rcode, answers (addresses; for PTR the names, without a final dot), ttls, truncated, authoritative, size, serial (of a SOA answer), authority, ede ([{code, text}]), server, error, kind, elapsed}.",
			Fn: func(s *Session, th *starlark.Thread, args starlark.Tuple, kwargs []starlark.Tuple) (starlark.Value, error) {
				var env, machine, name, qtype string
				var useTCP, edns bool
				timeout := number(10)
				qtype = "A"
				wait := true
				if err := starlark.UnpackArgs("resolver_dns", args, kwargs, "env", &env, "machine", &machine, "name", &name, "qtype?", &qtype, "tcp?", &useTCP, "edns?", &edns, "timeout?", &timeout, "wait?", &wait); err != nil {
					return nil, err
				}
				a := map[string]any{"mode": "dns", "name": name, "qtype": qtype, "tcp": useTCP, "edns": edns, "timeout": float64(timeout)}
				if _, proxies := s.egressPlaces(); proxies != "" {
					b, err := os.ReadFile(filepath.Join(proxies, env+"."+machine+".resolver"))
					if err != nil {
						return nil, fmt.Errorf("the machine's resolver has not said where it listens (is it set up? resolver_ready waits for it): %v", err)
					}
					host, port, err := net.SplitHostPort(strings.TrimSpace(string(b)))
					if err != nil {
						return nil, err
					}
					p, _ := strconv.Atoi(port)
					a["server"], a["port"] = host, p
				} else {
					a["server"], a["port"] = "127.0.0.57", 53
				}
				return s.startScriptAny(egressDirectPy, env, machine, a, time.Duration(float64(timeout)*float64(time.Second)), wait)
			}},
		{Name: "direct_resolve", Usage: `direct_resolve(env, machine, name, timeout=40)`, Needs: CapEgress, CanFail: true,
			Doc: "A program in the machine looks a name up with the system's resolver (getaddrinfo, as every program does). Returns {addresses, error, kind}: kind resolve is a name that did not resolve. Runs in the machine of a real target only.",
			Fn: func(s *Session, th *starlark.Thread, args starlark.Tuple, kwargs []starlark.Tuple) (starlark.Value, error) {
				var env, machine, name string
				timeout := number(40)
				if err := starlark.UnpackArgs("direct_resolve", args, kwargs, "env", &env, "machine", &machine, "name", &name, "timeout?", &timeout); err != nil {
					return nil, err
				}
				return s.startScript(egressDirectPy, env, machine, map[string]any{"mode": "getaddr", "host": name, "timeout": float64(timeout)}, time.Duration(float64(timeout)*float64(time.Second)), true)
			}},
		{Name: "proxy_wait", Usage: "proxy_wait(handle, timeout=60)", Needs: CapEgress, CanFail: true,
			Doc: "The result of a proxy_http, proxy_connect, direct_http, direct_tcp or direct_dns that was started with wait=False; waits for it.",
			Fn: func(s *Session, th *starlark.Thread, args starlark.Tuple, kwargs []starlark.Tuple) (starlark.Value, error) {
				var id int
				timeout := number(60)
				if err := starlark.UnpackArgs("proxy_wait", args, kwargs, "handle", &id, "timeout?", &timeout); err != nil {
					return nil, err
				}
				st := s.egressSt()
				st.mu.Lock()
				job := st.jobs[id]
				st.mu.Unlock()
				if job == nil {
					return nil, errors.New("no such handle")
				}
				select {
				case <-job.done:
					return job.result, job.err
				case <-time.After(time.Duration(float64(timeout) * float64(time.Second))):
					return nil, errors.New("the program in the machine did not finish in time")
				case <-s.ctx.Done():
					return nil, s.ctx.Err()
				}
			}},
		{Name: "proxy_address", Usage: "proxy_address(env, machine)", Needs: CapEgress, CanFail: true,
			Doc: "The host:port the machine's programs use for the proxy. On a real target it is 127.0.0.1 and the machine's proxy port (inside the machine); on the fake target it is a port of the daemon's own computer.",
			Fn: func(s *Session, th *starlark.Thread, args starlark.Tuple, kwargs []starlark.Tuple) (starlark.Value, error) {
				var env, machine string
				var port int
				if err := starlark.UnpackArgs("proxy_address", args, kwargs, "env", &env, "machine", &machine, "proxy_port?", &port); err != nil {
					return nil, err
				}
				a, err := s.proxyAddress(env, machine, port)
				return starlark.String(a), err
			}},
	}
}

func b64(s string) string { return base64.StdEncoding.EncodeToString([]byte(s)) }
