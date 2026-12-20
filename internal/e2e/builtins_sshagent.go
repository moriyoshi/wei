package e2e

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os/exec"
	"regexp"
	"strings"
	"sync"
	"time"

	"go.starlark.net/starlark"

	"github.com/moriyoshi/wei/client"
)

// The ssh-agent scenarios (docs/ssh-agent.md): a machine's programs use an SSH agent through the guest agent and the daemon. The
// agent is a REAL ssh-agent that the scenario starts on the target host with keys it generates (never the person's own agent or
// keys); a program in the machine is python3 speaking the agent protocol to the session socket of a terminal that the scenario opens
// through the daemon, as the web UI would.

// sshAgentCap says whether the ssh-agent scenarios can run here.
func sshAgentCap() Cap {
	for _, p := range []string{"ssh-agent", "ssh-add", "ssh-keygen", "python3"} {
		if _, err := exec.LookPath(p); err != nil {
			return Cap{Reason: p + " is not installed (the scenarios start a real ssh-agent with generated keys, and python3 plays the program in the machine)"}
		}
	}
	return Cap{OK: true}
}

// the program in the machine
const sshAgentClientPy = `
import base64, hashlib, json, socket, struct, sys, time
a = json.loads(sys.argv[1])
out = []
def rd(s, n):
    b = b""
    while len(b) < n:
        d = s.recv(n - len(b))
        if not d: raise EOFError("the agent closed the connection")
        b += d
    return b
def call(s, body):
    s.sendall(struct.pack(">I", len(body)) + body)
    n = struct.unpack(">I", rd(s, 4))[0]
    return rd(s, n)
def u32(b, i): return struct.unpack(">I", b[i:i+4])[0], i + 4
def sstr(b, i):
    n, i = u32(b, i)
    return b[i:i+n], i + n
def pack_s(b): return struct.pack(">I", len(b)) + b
def fp(blob): return "SHA256:" + base64.b64encode(hashlib.sha256(blob).digest()).decode().rstrip("=")
def identities(s):
    r = call(s, bytes([11]))
    if r[0] != 12: return None
    n, i = u32(r, 1)
    keys = []
    for _ in range(n):
        blob, i = sstr(r, i)
        comment, i = sstr(r, i)
        t, _ = sstr(blob, 0)
        keys.append({"fingerprint": fp(blob), "type": t.decode(), "comment": comment.decode("utf-8", "replace"), "blob": blob})
    return keys
for op in a["ops"]:
    res = {"op": op["op"]}
    t0 = time.time()
    try:
        s = socket.socket(socket.AF_UNIX)
        s.settimeout(a["timeout"])
        s.connect(a["sock"])
        if op["op"] == "list":
            ks = identities(s)
            res["ok"] = ks is not None
            res["keys"] = [{k: v for k, v in x.items() if k != "blob"} for x in (ks or [])]
        elif op["op"] == "sign":
            ks = identities(s) or []
            want = op["key"]
            blob = None
            for i, x in enumerate(ks):
                if x["fingerprint"] == want or want == i:
                    blob = x["blob"]
            if blob is None:
                res["ok"] = False; res["error"] = "the agent does not list that key"
            else:
                data = base64.b64decode(op.get("data", ""))
                if op.get("namespace"):
                    # what ssh-keygen -Y sign and git ask an agent to sign: SSHSIG, the namespace and the hash of the message
                    data = b"SSHSIG" + pack_s(op["namespace"].encode()) + pack_s(b"") + pack_s(b"sha512") + pack_s(hashlib.sha512(data).digest())
                r = call(s, bytes([13]) + pack_s(blob) + pack_s(data) + struct.pack(">I", op.get("flags", 0)))
                res["type"] = r[0]
                res["ok"] = r[0] == 14
                if r[0] == 14:
                    sig, _ = sstr(r, 1)
                    res["signature_bytes"] = len(sig)
        elif op["op"] == "raw":
            body = bytes([op["type"]]) + base64.b64decode(op.get("body", ""))
            r = call(s, body)
            res["type"] = r[0]
            res["ok"] = r[0] == 6 or r[0] == 12 or r[0] == 14
        else:
            res["error"] = "unknown op"
        s.close()
    except Exception as e:
        res["ok"] = False
        res["error"] = "%s: %s" % (type(e).__name__, e)
    res["elapsed"] = round(time.time() - t0, 2)
    out.append(res)
print(json.dumps(out))
`

// sshAgentListPy is a small program that prints the fingerprints that the agent behind $SSH_AUTH_SOCK lists, as JSON: short enough to be
// typed as one command into a terminal.
const sshAgentListPy = `
import base64, hashlib, json, os, socket, struct
s = socket.socket(socket.AF_UNIX)
s.settimeout(30)
s.connect(os.environ["SSH_AUTH_SOCK"])
s.sendall(struct.pack(">IB", 1, 11))
def rd(n):
    b = b""
    while len(b) < n: b += s.recv(n - len(b))
    return b
r = rd(struct.unpack(">I", rd(4))[0])
n, i, out = struct.unpack(">I", r[1:5])[0], 5, []
for _ in range(n):
    l = struct.unpack(">I", r[i:i+4])[0]; blob = r[i+4:i+4+l]; i += 4 + l
    l = struct.unpack(">I", r[i:i+4])[0]; i += 4 + l
    out.append("SHA256:" + base64.b64encode(hashlib.sha256(blob).digest()).decode().rstrip("="))
print("KEYS=" + json.dumps(out))
`

type sshAgentJob struct {
	done   chan struct{}
	result starlark.Value
	err    error
}

type sshAgentState struct {
	mu   sync.Mutex
	seq  int
	jobs map[int]*sshAgentJob
}

func (s *Session) sshAgentSt() *sshAgentState {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.sshAgent == nil {
		s.sshAgent = &sshAgentState{jobs: map[int]*sshAgentJob{}}
	}
	return s.sshAgent
}

// sshAgentStart starts a real ssh-agent on the target host with n generated keys.
func (s *Session) sshAgentStart(n int) (starlark.Value, error) {
	if n < 0 || n > 16 {
		return nil, errors.New("keys is between 0 and 16")
	}
	script := `set -e
d=$(mktemp -d /tmp/wei-e2e-agent.XXXXXX)
chmod 700 "$d"
eval "$(ssh-agent -a "$d/agent.sock" -s)" >/dev/null
echo "$SSH_AGENT_PID" > "$d/pid"
for i in $(seq 1 ` + fmt.Sprint(n) + `); do
  ssh-keygen -q -t ed25519 -N '' -C "wei-e2e-key-$i" -f "$d/key$i" >/dev/null
  SSH_AUTH_SOCK="$d/agent.sock" ssh-add -q "$d/key$i" 2>/dev/null
done
echo "DIR=$d"
SSH_AUTH_SOCK="$d/agent.sock" ssh-add -l 2>/dev/null || true
`
	v, err := s.hostCmd(script, true, 60*time.Second)
	if err != nil {
		return nil, err
	}
	out := ""
	if d, ok := v.(*starlark.Dict); ok {
		if o, found, _ := d.Get(starlark.String("output")); found {
			out, _ = starlark.AsString(o)
		}
	}
	var dir string
	var keys []starlark.Value
	for _, l := range strings.Split(out, "\n") {
		l = strings.TrimSpace(l)
		switch {
		case strings.HasPrefix(l, "DIR="):
			dir = strings.TrimPrefix(l, "DIR=")
		case strings.Contains(l, "SHA256:"):
			f := strings.Fields(l)
			if len(f) >= 4 {
				keys = append(keys, dictOf("fingerprint", f[1], "comment", f[2], "type", strings.Trim(f[len(f)-1], "()")))
			}
		}
	}
	if dir == "" {
		return nil, fmt.Errorf("the ssh-agent did not start: %s", clipMiddle(out, 400))
	}
	s.cleanups = append(s.cleanups, cleanup{what: "the ssh-agent of the scenario", do: func(ctx context.Context) error {
		_, err := s.target.RunHost(ctx, `kill "$(cat `+shQuote(dir+"/pid")+`)" 2>/dev/null; rm -rf `+shQuote(dir))
		return err
	}})
	d := dictOf("socket", dir+"/agent.sock", "dir", dir)
	_ = d.SetKey(starlark.String("keys"), starlark.NewList(keys))
	return d, nil
}

var (
	fakeBannerRe = regexp.MustCompile(`SSH_AUTH_SOCK=(\S*)\r?\n`)
	realSockRe   = regexp.MustCompile(`SOCK=\[(/[^\]\r\n]*|)\]`)
)

// sshAgentProbe opens a terminal of the machine, finds its SSH_AUTH_SOCK, plays the program of the machine against it, closes the
// terminal and says whether the socket went away with it.
func (s *Session) sshAgentProbe(env, machine string, ops any, timeout time.Duration, hold time.Duration) (starlark.Value, error) {
	ac, err := s.cl()
	if err != nil {
		return nil, err
	}
	ctx, cancel := context.WithTimeout(s.ctx, timeout+60*time.Second)
	defer cancel()
	term, err := ac.c.OpenTerminal(ctx, env, machine, client.TerminalOptions{Cols: 120, Rows: 30})
	if err != nil {
		return nil, apiErr(err)
	}
	closed := false
	closeTerm := func() {
		if !closed {
			closed = true
			_ = term.Close()
		}
	}
	defer closeTerm()
	out := &termOutput{ch: make(chan struct{}, 1)}
	go func() {
		buf := make([]byte, 4096)
		for {
			n, err := term.Read(buf)
			out.mu.Lock()
			out.buf.Write(buf[:n])
			if err != nil {
				out.done, out.err = true, err
			}
			out.mu.Unlock()
			select {
			case out.ch <- struct{}{}:
			default:
			}
			if err != nil {
				return
			}
		}
	}()
	_, isFake := s.target.(egressPaths)
	re := realSockRe
	if isFake {
		re = fakeBannerRe
	} else if _, err := term.Write([]byte("printf 'SOCK=[%s]\\n' \"$SSH_AUTH_SOCK\"\n")); err != nil {
		return nil, err
	}
	var sock string
	deadline := time.Now().Add(30 * time.Second)
	for {
		if m := re.FindStringSubmatch(out.text()); m != nil {
			sock = m[1]
			break
		}
		if time.Now().After(deadline) {
			return nil, fmt.Errorf("the terminal said nothing about SSH_AUTH_SOCK; it showed %q", clipMiddle(out.text(), 300))
		}
		select {
		case <-out.ch:
		case <-time.After(200 * time.Millisecond):
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	}
	res := dictOf("socket", sock)
	if sock == "" {
		_ = res.SetKey(starlark.String("results"), starlark.NewList(nil))
		return res, nil
	}
	args := map[string]any{"sock": sock, "ops": ops, "timeout": float64(timeout) / float64(time.Second)}
	b, _ := json.Marshal(args)
	var probe, stat string
	inst := ""
	if isFake {
		probe = "python3 -c " + shQuote(sshAgentClientPy) + " " + shQuote(string(b))
		stat = "stat -c '%a %u' " + shQuote(sock)
	} else {
		if inst, err = s.instanceOf(env, machine); err != nil {
			return nil, err
		}
		probe = "incus exec " + shQuote(inst) + " -- python3 -c " + shQuote(sshAgentClientPy) + " " + shQuote(string(b)) + " </dev/null"
		stat = "incus exec " + shQuote(inst) + " -- stat -c '%a %U' " + shQuote(sock) + " </dev/null"
	}
	if r, err := s.target.RunHost(ctx, stat); err == nil && r.Code == 0 {
		f := strings.Fields(strings.TrimSpace(r.Output))
		if len(f) == 2 {
			_ = res.SetKey(starlark.String("mode"), starlark.String(f[0]))
			_ = res.SetKey(starlark.String("owner"), starlark.String(f[1]))
		}
	}
	r, err := s.target.RunHost(ctx, probe)
	if err != nil {
		return nil, err
	}
	line := strings.TrimSpace(r.Output)
	if i := strings.LastIndex(line, "\n"); i >= 0 {
		line = line[i+1:]
	}
	var results []any
	if err := json.Unmarshal([]byte(line), &results); err != nil {
		return nil, fmt.Errorf("the program in the machine said %q (exit %d)", clipMiddle(r.Output, 600), r.Code)
	}
	rv, err := goToStarlark(results)
	if err != nil {
		return nil, err
	}
	_ = res.SetKey(starlark.String("results"), rv)
	if hold > 0 {
		time.Sleep(hold)
	}
	// The terminal ends: its socket goes with it.
	closeTerm()
	gone := false
	for end := time.Now().Add(15 * time.Second); time.Now().Before(end); {
		var cmd string
		if isFake {
			cmd = "test ! -e " + shQuote(sock)
		} else {
			cmd = "! incus exec " + shQuote(inst) + " -- test -e " + shQuote(sock) + " </dev/null"
		}
		if r, err := s.target.RunHost(ctx, cmd); err == nil && r.Code == 0 {
			gone = true
			break
		}
		if err := sleepCtx(ctx, 200*time.Millisecond); err != nil {
			return nil, err
		}
	}
	_ = res.SetKey(starlark.String("gone"), starlark.Bool(gone))
	return res, nil
}

func sshAgentBuiltins() []builtinDef {
	return []builtinDef{
		{Name: "ssh_agent_start", Usage: "ssh_agent_start(keys=2)", Needs: CapSSHAgent, CanFail: true,
			Doc: "Starts a real ssh-agent on the target host (the machine the daemon runs on) with that many freshly generated ed25519 keys, and returns {socket, dir, keys: [{fingerprint, comment, type}]}. The agent and its keys are removed when the scenario ends. Name the socket as the daemon's own agent with daemon_config(\"ssh_agent:\\n  socket: ...\"). It is never the person's agent.",
			Fn: func(s *Session, th *starlark.Thread, args starlark.Tuple, kwargs []starlark.Tuple) (starlark.Value, error) {
				n := 2
				if err := starlark.UnpackArgs("ssh_agent_start", args, kwargs, "keys?", &n); err != nil {
					return nil, err
				}
				return s.sshAgentStart(n)
			}},
		{Name: "b64", Usage: "b64(text)",
			Doc: "The text in base64, as the data of an ssh_agent_probe sign request is given.",
			Fn: func(s *Session, th *starlark.Thread, args starlark.Tuple, kwargs []starlark.Tuple) (starlark.Value, error) {
				var t string
				if err := starlark.UnpackArgs("b64", args, kwargs, "text", &t); err != nil {
					return nil, err
				}
				return starlark.String(b64(t)), nil
			}},
		{Name: "ssh_agent_list_cmd", Usage: "ssh_agent_list_cmd()", Needs: CapSSHAgent, CanFail: true,
			Doc: "A shell command line (one line, to be typed into a terminal or given to `wei ssh -c`) that prints KEYS=[...], the fingerprints that the agent behind the SSH_AUTH_SOCK of the shell it runs in lists.",
			Fn: func(s *Session, th *starlark.Thread, args starlark.Tuple, kwargs []starlark.Tuple) (starlark.Value, error) {
				if err := starlark.UnpackArgs("ssh_agent_list_cmd", args, kwargs); err != nil {
					return nil, err
				}
				return starlark.String(`python3 -c "$(echo ` + b64(sshAgentListPy) + ` | base64 -d)"`), nil
			}},
		{Name: "ssh_agent_probe", Usage: "ssh_agent_probe(env, machine, ops, timeout=40, wait=True, hold=0)", Needs: CapSSHAgent, API: true, CanFail: true,
			Doc: "Opens the machine's terminal through the daemon (what the web UI does) and finds the SSH_AUTH_SOCK of its shell, then plays a program of the machine against that socket: python3, in the machine on a real target, and on this computer on the fake target (where the socket is a file of this computer). `ops` is a list of requests, each on its own connection: {\"op\": \"list\"} gives {ok, keys: [{fingerprint, type, comment}]}; {\"op\": \"sign\", \"key\": <index or fingerprint>, \"data\": <base64>, \"flags\": 0} (with \"namespace\": \"git\" the data is the message to sign, wrapped as ssh-keygen -Y sign and git do: a signed message, not a login) gives {ok, type (14 is a signature, 5 a refusal), signature_bytes}; {\"op\": \"raw\", \"type\": <message type>, \"body\": <base64>} sends any message (17 adds a key, 18 removes one, 22 locks the agent) and gives its answer's type. Each result has `elapsed` (seconds: a signature that waits for a person takes that long). Returns {socket, mode, owner, results, gone}: socket is \"\" when the shell has none; mode and owner are the socket's; gone says whether the socket was removed within 15 seconds of the terminal's end (after `hold` seconds). A signature that waits for a person blocks the call, so a scenario that answers it itself calls it with wait=False, which returns a handle, and collects the result with ssh_agent_wait.",
			Fn: func(s *Session, th *starlark.Thread, args starlark.Tuple, kwargs []starlark.Tuple) (starlark.Value, error) {
				var env, machine string
				var ops starlark.Value
				timeout, hold := number(40), number(0)
				wait := true
				if err := starlark.UnpackArgs("ssh_agent_probe", args, kwargs, "env", &env, "machine", &machine, "ops", &ops, "timeout?", &timeout, "wait?", &wait, "hold?", &hold); err != nil {
					return nil, err
				}
				goOps, err := fromStarlark(ops)
				if err != nil {
					return nil, err
				}
				to := time.Duration(float64(timeout) * float64(time.Second))
				ho := time.Duration(float64(hold) * float64(time.Second))
				if wait {
					return s.sshAgentProbe(env, machine, goOps, to, ho)
				}
				st := s.sshAgentSt()
				st.mu.Lock()
				st.seq++
				id := st.seq
				job := &sshAgentJob{done: make(chan struct{})}
				st.jobs[id] = job
				st.mu.Unlock()
				go func() {
					job.result, job.err = s.sshAgentProbe(env, machine, goOps, to, ho)
					close(job.done)
				}()
				return starlark.MakeInt(id), nil
			}},
		{Name: "ssh_agent_wait", Usage: "ssh_agent_wait(handle, timeout=60)", Needs: CapSSHAgent, CanFail: true,
			Doc: "The result of an ssh_agent_probe that was started with wait=False; waits for it.",
			Fn: func(s *Session, th *starlark.Thread, args starlark.Tuple, kwargs []starlark.Tuple) (starlark.Value, error) {
				var id int
				timeout := number(60)
				if err := starlark.UnpackArgs("ssh_agent_wait", args, kwargs, "handle", &id, "timeout?", &timeout); err != nil {
					return nil, err
				}
				st := s.sshAgentSt()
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
		{Name: "ssh_agent_keys", Usage: "ssh_agent_keys(agent)", Needs: CapSSHAgent, CanFail: true,
			Doc: "The fingerprints that the real agent started by ssh_agent_start holds now (ssh-add -l on its socket), to see that a refused request changed nothing: a list of strings.",
			Fn: func(s *Session, th *starlark.Thread, args starlark.Tuple, kwargs []starlark.Tuple) (starlark.Value, error) {
				var agent *starlark.Dict
				if err := starlark.UnpackArgs("ssh_agent_keys", args, kwargs, "agent", &agent); err != nil {
					return nil, err
				}
				sv, _, _ := agent.Get(starlark.String("socket"))
				sock, _ := starlark.AsString(sv)
				if sock == "" {
					return nil, errors.New("agent is what ssh_agent_start returned")
				}
				r, err := s.target.RunHost(s.ctx, "SSH_AUTH_SOCK="+shQuote(sock)+" ssh-add -l 2>&1; true")
				if err != nil {
					return nil, err
				}
				var out []starlark.Value
				for _, l := range strings.Split(r.Output, "\n") {
					if f := strings.Fields(l); len(f) >= 2 && strings.HasPrefix(f[1], "SHA256:") {
						out = append(out, starlark.String(f[1]))
					}
				}
				return starlark.NewList(out), nil
			}},
	}
}
