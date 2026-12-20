package tailnetsim

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"tailscale.com/envknob"
	"tailscale.com/logtail"
	"tailscale.com/net/netns"
	"tailscale.com/tailcfg"
	"tailscale.com/tsnet"
	"tailscale.com/tstest/integration"
	"tailscale.com/tstest/integration/testcontrol"
	"tailscale.com/types/key"

	"github.com/moriyoshi/wei/internal/tsprobe"
)

// fakeTB is what Tailscale's test helpers need of a *testing.T, for a program
// that is not a test. Only the methods the helpers call are there.
type fakeTB struct {
	testing.TB
	mu   sync.Mutex
	done []func()
	log  *slog.Logger
}

func (f *fakeTB) Helper()                   {}
func (f *fakeTB) Name() string              { return "tailnetsim" }
func (f *fakeTB) Logf(s string, a ...any)   { f.log.Debug(fmt.Sprintf(s, a...)) }
func (f *fakeTB) Log(a ...any)              { f.log.Debug(fmt.Sprint(a...)) }
func (f *fakeTB) Errorf(s string, a ...any) { f.log.Error(fmt.Sprintf(s, a...)) }
func (f *fakeTB) Error(a ...any)            { f.log.Error(fmt.Sprint(a...)) }
func (f *fakeTB) Fatalf(s string, a ...any) { f.log.Error(fmt.Sprintf(s, a...)); os.Exit(3) }
func (f *fakeTB) Fatal(a ...any)            { f.log.Error(fmt.Sprint(a...)); os.Exit(3) }
func (f *fakeTB) Cleanup(fn func())         { f.mu.Lock(); f.done = append(f.done, fn); f.mu.Unlock() }
func (f *fakeTB) TempDir() string           { d, _ := os.MkdirTemp("", "tailnetsim"); return d }
func (f *fakeTB) Failed() bool              { return false }
func (f *fakeTB) FailNow()                  { os.Exit(3) }
func (f *fakeTB) Fail()                     {}
func (f *fakeTB) Skipped() bool             { return false }
func (f *fakeTB) Setenv(k, v string) {
	if err := os.Setenv(k, v); err != nil {
		f.log.Error(err.Error())
		os.Exit(3)
	}
}
func (f *fakeTB) close() {
	f.mu.Lock()
	d := f.done
	f.done = nil
	f.mu.Unlock()
	for i := len(d) - 1; i >= 0; i-- {
		d[i]()
	}
}

// Options of Run.
type Options struct {
	// Dir holds the socket, the logs and the state of the program and the peers.
	Dir string
	// Program is the host program (wei-tailscale), started with the
	// control server's address; empty: the scenario starts none.
	Program string
	// NarrowSocket is the daemon's narrow socket, given to the program.
	NarrowSocket string
	Suffix       string // MagicDNS suffix of the simulated tailnet
	// KeyFile makes this a run against a REAL tailnet: the path (never the key) of
	// a file that holds an auth key. There is then no control server, no relay
	// and no meter, the peers and the program's devices are ephemeral, and what
	// needs a simulated control server (jail, control, leaks, nodes) answers that
	// it is not available. It is only started by the runner when the person
	// named the file; it must run in the computer's own network (not a namespace
	// without a way out).
	KeyFile string
	// NoHostKey starts the program without a host-wide auth key (a simulated run gives it one otherwise), as a computer that has
	// only keys of environments.
	NoHostKey bool
	// Prefix names the devices of a real run ("e2e-<run>-"), so that they can be told from the user's own.
	Prefix string
}

// Sim is the running simulation.
type Sim struct {
	o       Options
	tb      *fakeTB
	log     *slog.Logger
	ctl     *testcontrol.Server
	httpd   *httptest.Server
	addr    string // the control server's host:port, kept when it goes away
	url     string
	mu      sync.Mutex
	peers   map[string]*peer
	prog    *exec.Cmd
	progMu  sync.Mutex
	meter   *meter
	bait    []string
	tap     lifeTap
	tracked *trackedListener
	key     string // the auth key of a real run: in memory only, never logged or passed on
}

type peer struct {
	name string
	srv  *tsnet.Server
	ip4  netip.Addr
	ip6  netip.Addr
	mu   sync.Mutex
	seen []string
}

// Run starts the simulation and serves it until killed. It must run in a
// network namespace of its own: it makes the namespace's way out a dummy
// interface that the meter watches.
func Run(o Options) error {
	if o.Suffix == "" {
		o.Suffix = "tail-scale.ts.net"
	}
	logf, err := os.OpenFile(filepath.Join(o.Dir, "sim.log"), os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600)
	if err != nil {
		return err
	}
	log := slog.New(slog.NewTextHandler(logf, &slog.HandlerOptions{Level: slog.LevelDebug}))
	logtail.Disable()                            // nothing is uploaded anywhere
	envknob.Setenv("TS_DISABLE_PORTMAPPER", "1") // nothing asks a router for a port, here or in a real run
	if o.KeyFile == "" {
		netns.SetEnabled(false)
	}
	s := &Sim{o: o, log: log, peers: map[string]*peer{}}
	s.tb = &fakeTB{log: log}
	defer s.tb.close()
	if o.KeyFile != "" {
		return s.runReal()
	}
	if err := s.setupNamespace(); err != nil {
		return err
	}
	derp := integration.RunDERPAndSTUN(s.tb, func(f string, a ...any) { log.Debug(fmt.Sprintf(f, a...)) }, "127.0.0.1")
	s.ctl = &testcontrol.Server{
		DERPMap:        derp,
		DNSConfig:      &tailcfg.DNSConfig{Proxied: true},
		MagicDNSDomain: o.Suffix,
		Logf:           func(f string, a ...any) { log.Debug("control: " + fmt.Sprintf(f, a...)) },
	}
	if err := s.startControl(""); err != nil {
		return err
	}
	if err := os.WriteFile(filepath.Join(o.Dir, "control.url"), []byte(s.url), 0o644); err != nil {
		return err
	}
	s.meter, err = startMeter("dummy0", log)
	if err != nil {
		return err
	}
	if o.Program != "" {
		if err := s.startProgram(); err != nil {
			return err
		}
	}
	sock := filepath.Join(o.Dir, "sim.sock")
	_ = os.Remove(sock)
	ln, err := net.Listen("unix", sock)
	if err != nil {
		return err
	}
	defer ln.Close()
	_ = os.WriteFile(filepath.Join(o.Dir, "ready"), []byte("1"), 0o644)
	log.Info("ready", "control", s.url)
	for {
		c, err := ln.Accept()
		if err != nil {
			return err
		}
		go s.serve(c)
	}
}

// runReal serves the same requests against the user's own tailnet.
func (s *Sim) runReal() error {
	st, err := os.Stat(s.o.KeyFile)
	if err != nil {
		return fmt.Errorf("the key file: %w", err)
	}
	if st.Mode().Perm()&0o077 != 0 {
		return fmt.Errorf("the key file %s is readable by others (mode %o); it must be 0600", s.o.KeyFile, st.Mode().Perm())
	}
	b, err := os.ReadFile(s.o.KeyFile)
	if err != nil {
		return fmt.Errorf("the key file: %w", err)
	}
	s.key = strings.TrimSpace(string(b))
	if s.key == "" {
		return errors.New("the key file is empty")
	}
	if s.o.Prefix == "" {
		s.o.Prefix = "e2e-"
	}
	if s.o.Program != "" {
		if err := s.startProgram(); err != nil {
			return err
		}
	}
	sock := filepath.Join(s.o.Dir, "sim.sock")
	_ = os.Remove(sock)
	ln, err := net.Listen("unix", sock)
	if err != nil {
		return err
	}
	defer ln.Close()
	_ = os.WriteFile(filepath.Join(s.o.Dir, "ready"), []byte("1"), 0o644)
	s.log.Info("ready against a real tailnet", "prefix", s.o.Prefix)
	// Ephemeral devices go by themselves when they are offline; closing is what makes that quick.
	sig := make(chan os.Signal, 1)
	signal.Notify(sig, syscall.SIGTERM, syscall.SIGINT)
	go func() {
		<-sig
		s.mu.Lock()
		for _, p := range s.peers {
			_ = p.srv.Close()
		}
		s.mu.Unlock()
		_ = s.stopProgram(syscall.SIGTERM)
		os.Exit(0)
	}()
	for {
		c, err := ln.Accept()
		if err != nil {
			return err
		}
		go s.serve(c)
	}
}

// setupNamespace brings up loopback and the dummy way out.
func (s *Sim) setupNamespace() error {
	for _, c := range [][]string{
		{"ip", "link", "set", "lo", "up"},
		{"ip", "link", "add", "dummy0", "type", "dummy"},
		{"ip", "addr", "add", "10.99.0.2/24", "dev", "dummy0"},
		{"ip", "link", "set", "dummy0", "up"},
		{"ip", "route", "add", "default", "via", "10.99.0.1", "dev", "dummy0"},
		{"ip", "-6", "addr", "add", "fd99::2/64", "dev", "dummy0", "nodad"},
		{"ip", "-6", "route", "add", "default", "via", "fd99::1", "dev", "dummy0"},
	} {
		if out, err := exec.Command(c[0], c[1:]...).CombinedOutput(); err != nil {
			return fmt.Errorf("%s: %v: %s", strings.Join(c, " "), err, strings.TrimSpace(string(out)))
		}
	}
	return nil
}

func (s *Sim) startControl(addr string) error {
	if addr == "" {
		addr = "127.0.0.1:0"
	}
	var ln net.Listener
	var err error
	for i := 0; i < 50; i++ {
		if ln, err = net.Listen("tcp", addr); err == nil {
			break
		}
		time.Sleep(100 * time.Millisecond)
	}
	if err != nil {
		return err
	}
	h := httptest.NewUnstartedServer(http.HandlerFunc(s.ctl.ServeHTTP))
	h.Listener.Close()
	tl := &trackedListener{Listener: ln}
	s.tracked = tl
	h.Listener = tl
	h.Start()
	s.ctl.HTTPTestServer = h
	s.httpd = h
	s.addr = ln.Addr().String()
	s.url = "http://" + s.addr
	return nil
}

func (s *Sim) startProgram() error {
	s.progMu.Lock()
	defer s.progMu.Unlock()
	if s.prog != nil && s.prog.Process != nil && s.prog.ProcessState == nil {
		return errors.New("the program is running")
	}
	logf, err := os.OpenFile(filepath.Join(s.o.Dir, "program.log"), os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600)
	if err != nil {
		return err
	}
	state := filepath.Join(s.o.Dir, "ts-state")
	if err := os.MkdirAll(state, 0o700); err != nil {
		return err
	}
	args := []string{"--socket", s.o.NarrowSocket, "--state", state, "--poll", "1s", "--logout-retry", "2s"}
	env := append(os.Environ(), "TS_LOG_TARGET=")
	if s.o.KeyFile != "" {
		// The path of the key, never the key; the devices of a real run are ephemeral.
		args = append(args, "--authkey-file", s.o.KeyFile, "--ephemeral")
	} else {
		args = append(args, "--control-url", s.url)
		env = append(env, "WEI_TS_TRIAL=1")
		if !s.o.NoHostKey {
			hk := filepath.Join(s.o.Dir, "host.authkey")
			if err := os.WriteFile(hk, []byte("tskey-auth-ksimulatedhost-aaaaaaaaaaaaaaaa\n"), 0o600); err != nil {
				return err
			}
			args = append(args, "--authkey-file", hk)
		}
	}
	cmd := exec.Command(s.o.Program, args...)
	cmd.Env = env
	w := io.MultiWriter(logf, &s.tap)
	cmd.Stdout, cmd.Stderr = w, w
	cmd.SysProcAttr = &syscall.SysProcAttr{Pdeathsig: syscall.SIGKILL}
	if err := cmd.Start(); err != nil {
		return err
	}
	s.prog = cmd
	go func() { _ = cmd.Wait(); logf.Close() }()
	return nil
}

func (s *Sim) stopProgram(sig syscall.Signal) error {
	s.progMu.Lock()
	cmd := s.prog
	s.progMu.Unlock()
	if cmd == nil || cmd.Process == nil {
		return errors.New("the program is not running")
	}
	_ = cmd.Process.Signal(sig)
	for i := 0; i < 100; i++ {
		if cmd.ProcessState != nil {
			return nil
		}
		time.Sleep(100 * time.Millisecond)
	}
	return errors.New("the program did not stop")
}

func (s *Sim) serve(c net.Conn) {
	defer c.Close()
	_ = c.SetDeadline(time.Now().Add(10 * time.Minute))
	var req Request
	if err := json.NewDecoder(bufio.NewReader(io.LimitReader(c, 1<<20))).Decode(&req); err != nil {
		_ = json.NewEncoder(c).Encode(Response{Error: "bad request: " + err.Error()})
		return
	}
	resp := s.handle(req)
	_ = json.NewEncoder(c).Encode(resp)
}

func timeout(r Request) time.Duration {
	if r.Timeout <= 0 {
		return 20 * time.Second
	}
	return time.Duration(r.Timeout * float64(time.Second))
}

func (s *Sim) peer(name string) (*peer, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	p, ok := s.peers[name]
	if !ok {
		return nil, fmt.Errorf("no peer %q (peer_add first)", name)
	}
	return p, nil
}

func (s *Sim) handle(r Request) (resp Response) {
	defer func() {
		if x := recover(); x != nil {
			resp = Response{Error: fmt.Sprint("panic: ", x)}
		}
	}()
	ctx, cancel := context.WithTimeout(context.Background(), timeout(r))
	defer cancel()
	fail := func(f string, a ...any) Response { return Response{Error: fmt.Sprintf(f, a...)} }
	if s.key != "" {
		switch r.Op {
		case "nodes", "jail", "control", "leaks", "bait", "bait_seen":
			return fail("%s needs the simulated tailnet; it is not available against a real one", r.Op)
		}
	}
	switch r.Op {
	case "ping":
		return Response{Text: "pong"}
	case "peer_add":
		p, err := s.addPeer(ctx, r.Peer)
		if err != nil {
			return fail("%v", err)
		}
		return Response{IP4: p.ip4.String(), IP6: p.ip6.String()}
	case "peer_stop":
		p, err := s.peer(r.Peer)
		if err != nil {
			return fail("%v", err)
		}
		_ = p.srv.Close()
		s.mu.Lock()
		delete(s.peers, r.Peer)
		s.mu.Unlock()
		return Response{Text: "stopped"}
	case "peer_ping":
		p, err := s.peer(r.Peer)
		if err != nil {
			return fail("%v", err)
		}
		lc, _ := p.srv.LocalClient()
		ip, err := netip.ParseAddr(r.Target)
		if err != nil {
			return fail("target %q is not an address", r.Target)
		}
		res, err := lc.Ping(ctx, ip, tailcfg.PingICMP)
		if err != nil {
			return fail("ping %s: %v", r.Target, err)
		}
		if res.Err != "" {
			return fail("ping %s: %s", r.Target, res.Err)
		}
		return Response{Number: res.LatencySeconds * 1000, Text: fmt.Sprintf("%.2f ms", res.LatencySeconds*1000)}
	case "peer_sftp": // Go SFTP client over Tailscale SSH: user r.Data, file r.B of r.Bytes binary bytes
		return s.peerSFTP(ctx, r)
	case "peer_scp": // the real scp (r.Dir "scp") or sftp ("sftp") of this computer, through the peer
		return s.peerSCP(ctx, r)
	case "peer_tcp": // echo r.Data through r.Target:r.Port
		p, err := s.peer(r.Peer)
		if err != nil {
			return fail("%v", err)
		}
		c, err := p.srv.Dial(ctx, "tcp", net.JoinHostPort(r.Target, strconv.Itoa(r.Port)))
		if err != nil {
			return fail("tcp %s:%d: %v", r.Target, r.Port, err)
		}
		defer c.Close()
		_ = c.SetDeadline(time.Now().Add(timeout(r)))
		if _, err := c.Write([]byte(r.Data)); err != nil {
			return fail("write: %v", err)
		}
		if cw, ok := c.(interface{ CloseWrite() error }); ok {
			_ = cw.CloseWrite()
		}
		b, err := io.ReadAll(io.LimitReader(c, 1<<20))
		if err != nil && len(b) == 0 {
			return fail("read: %v", err)
		}
		return Response{Text: string(b)}
	case "peer_udp":
		p, err := s.peer(r.Peer)
		if err != nil {
			return fail("%v", err)
		}
		c, err := p.srv.Dial(ctx, "udp", net.JoinHostPort(r.Target, strconv.Itoa(r.Port)))
		if err != nil {
			return fail("udp %s:%d: %v", r.Target, r.Port, err)
		}
		defer c.Close()
		_ = c.SetDeadline(time.Now().Add(timeout(r)))
		for try := 0; try < 3; try++ { // a datagram may be lost on a path that is still opening
			if _, err := c.Write([]byte(r.Data)); err != nil {
				return fail("write: %v", err)
			}
			_ = c.SetReadDeadline(time.Now().Add(timeout(r) / 3))
			buf := make([]byte, 4096)
			if n, err := c.Read(buf); err == nil {
				return Response{Text: string(buf[:n])}
			}
		}
		return fail("udp %s:%d: no answer", r.Target, r.Port)
	case "peer_rate": // r.Dir up|down, r.Bytes, against the probe server of the target
		p, err := s.peer(r.Peer)
		if err != nil {
			return fail("%v", err)
		}
		d := tsprobe.DialFunc(p.srv.Dial)
		addr := net.JoinHostPort(r.Target, strconv.Itoa(r.Port))
		var res tsprobe.Result
		if r.Dir == "down" {
			res, err = tsprobe.TCPDown(ctx, d, addr, r.Bytes)
		} else {
			res, err = tsprobe.TCPUp(ctx, d, addr, r.Bytes)
		}
		if err != nil {
			return fail("%v", err)
		}
		return Response{Number: res.MBps, Text: res.String()}
	case "peer_rtt":
		p, err := s.peer(r.Peer)
		if err != nil {
			return fail("%v", err)
		}
		l, err := tsprobe.TCPRTT(ctx, tsprobe.DialFunc(p.srv.Dial), net.JoinHostPort(r.Target, strconv.Itoa(r.Port)), max(r.Count, 50))
		if err != nil {
			return fail("%v", err)
		}
		return Response{Number: float64(l.Median) / float64(time.Millisecond), Text: l.String()}
	case "peer_serve": // a TCP service on the peer that answers with what it got, and records who came
		p, err := s.peer(r.Peer)
		if err != nil {
			return fail("%v", err)
		}
		if err := s.serveEcho(p, r.Port, r.Proto); err != nil {
			return fail("%v", err)
		}
		return Response{Text: "serving"}
	case "peer_seen":
		p, err := s.peer(r.Peer)
		if err != nil {
			return fail("%v", err)
		}
		p.mu.Lock()
		defer p.mu.Unlock()
		return Response{Names: append([]string(nil), p.seen...)}
	case "peer_resolve":
		p, err := s.peer(r.Peer)
		if err != nil {
			return fail("%v", err)
		}
		// A name of the tailnet is resolved by the peer's own MagicDNS: dial it and see where it went.
		c, err := p.srv.Dial(ctx, "tcp", net.JoinHostPort(r.Target, strconv.Itoa(max(r.Port, 7001))))
		if err != nil {
			return fail("resolve %s: %v", r.Target, err)
		}
		defer c.Close()
		return Response{Text: c.RemoteAddr().String()}
	case "peer_status":
		p, err := s.peer(r.Peer)
		if err != nil {
			return fail("%v", err)
		}
		lc, _ := p.srv.LocalClient()
		st, err := lc.Status(ctx)
		if err != nil {
			return fail("%v", err)
		}
		var lines []string
		for _, ps := range st.Peer {
			ips := make([]string, 0, 2)
			for _, ip := range ps.TailscaleIPs {
				ips = append(ips, ip.String())
			}
			lines = append(lines, fmt.Sprintf("%s %s online=%v relay=%q curaddr=%q tx=%d rx=%d", ps.HostName, strings.Join(ips, ","), ps.Online, ps.Relay, ps.CurAddr, ps.TxBytes, ps.RxBytes))
		}
		return Response{Lines: lines}
	case "nodes": // the nodes the control server knows
		var names []string
		for _, n := range s.ctl.AllNodes() {
			names = append(names, strings.TrimSuffix(strings.SplitN(n.Name, ".", 2)[0], "."))
		}
		return Response{Names: names}
	case "node_online", "node_addrs":
		if s.key != "" {
			// A real tailnet has no control server of ours to ask: the first peer's view of the network tells.
			online, v4, v6, err := s.realNode(ctx, r.Target)
			if err != nil {
				return fail("%v", err)
			}
			if r.Op == "node_addrs" {
				return Response{IP4: v4, IP6: v6}
			}
			if online {
				return Response{Text: "online"}
			}
			return Response{Text: "offline"}
		}
		if r.Op == "node_addrs" {
			return s.nodeAddrs(r.Target)
		}
		n := s.findNode(r.Target)
		if n == nil {
			return Response{Text: "unknown"}
		}
		// The test control server keeps no "online" for a node: its record stays after a logout and the poll it
		// remembers is never forgotten. So the answer is the host program's own: it says when a device is up
		// and when it logged out. A machine that is halted keeps its device (only the link is gone).
		return Response{Text: s.tap.state(strings.TrimSuffix(strings.SplitN(n.Name, ".", 2)[0], "."))}
	case "jail": // a and b (node or peer names) can no longer talk, from a's point of view and from b's
		ka, kb := s.keyOf(r.A), s.keyOf(r.B)
		if ka.IsZero() || kb.IsZero() {
			return fail("jail: unknown node %q or %q", r.A, r.B)
		}
		s.ctl.SetJailed(ka, kb, !r.Down)
		s.ctl.SetJailed(kb, ka, !r.Down)
		return Response{Text: "ok"}
	case "control": // Down: the server is away (its port is closed), not Down: it is back at the same address
		if r.Down {
			s.httpd.CloseClientConnections()
			s.tracked.closeAll() // the Noise sessions are hijacked from the HTTP server and are not closed by it
			s.httpd.Close()
			return Response{Text: "down"}
		}
		if err := s.startControl(s.addr); err != nil {
			return fail("%v", err)
		}
		return Response{Text: "up"}
	case "program": // Target: start, stop (SIGTERM) or kill (SIGKILL)
		var err error
		switch r.Target {
		case "start":
			err = s.startProgram()
		case "stop":
			err = s.stopProgram(syscall.SIGTERM)
		case "kill":
			err = s.stopProgram(syscall.SIGKILL)
		default:
			err = fmt.Errorf("program: unknown action %q", r.Target)
		}
		if err != nil {
			return fail("%v", err)
		}
		return Response{Text: "ok"}
	case "bait": // something that listens on the host's loopback and on all its addresses: nothing a machine sends may reach it
		if err := s.startBait(r.Port); err != nil {
			return fail("%v", err)
		}
		return Response{Text: "listening"}
	case "bait_seen":
		s.mu.Lock()
		defer s.mu.Unlock()
		return Response{Number: float64(len(s.bait)), Names: append([]string(nil), s.bait...)}
	case "program_log": // the last lines of the host program's log (count = how many lines, 40 by default)
		b, _ := os.ReadFile(filepath.Join(s.o.Dir, "program.log"))
		lines := strings.Split(strings.TrimRight(string(b), "\n"), "\n")
		n := r.Count
		if n <= 0 {
			n = 40
		}
		if len(lines) > n {
			lines = lines[len(lines)-n:]
		}
		return Response{Lines: lines}
	case "state_dirs": // the host program's directories of keys, one per device: "name", or "name pending" when kept only to log it out
		ents, _ := os.ReadDir(filepath.Join(s.o.Dir, "ts-state"))
		var lines []string
		for _, e := range ents {
			if !e.IsDir() {
				continue
			}
			l := e.Name()
			if _, err := os.Stat(filepath.Join(s.o.Dir, "ts-state", e.Name(), ".logout-pending")); err == nil {
				l += " pending"
			}
			lines = append(lines, l)
		}
		return Response{Lines: lines, Number: float64(len(lines))}
	case "require_key": // Data: the only auth key that the control server accepts ("" lifts it); kept in memory, never logged
		s.ctl.RequireAuthKey = r.Data
		return Response{Text: "set"}
	case "env_key_files": // the program's folder of environments' keys: "dir <mode>", then "<file> <mode>" for each file
		d := filepath.Join(s.o.Dir, "ts-state", ".env-keys")
		var lines []string
		if st, err := os.Stat(d); err == nil {
			lines = append(lines, fmt.Sprintf("dir %o", st.Mode().Perm()))
		}
		ents, _ := os.ReadDir(d)
		for _, e := range ents {
			if info, err := e.Info(); err == nil && !strings.HasPrefix(e.Name(), ".") {
				lines = append(lines, fmt.Sprintf("%s %o", e.Name(), info.Mode().Perm()))
			}
		}
		return Response{Lines: lines, Number: float64(len(lines))}
	case "key_seen": // Data: a key. How many files of the program's logs, the simulation's logs and the devices' folders hold it (the folder of environments' keys is the one place that should, and is not counted)
		n := 0
		_ = filepath.WalkDir(s.o.Dir, func(path string, e fs.DirEntry, err error) error {
			if err != nil {
				return nil
			}
			if e.IsDir() {
				if e.Name() == ".env-keys" {
					return filepath.SkipDir
				}
				return nil
			}
			if b, err := os.ReadFile(path); err == nil && r.Data != "" && strings.Contains(string(b), r.Data) {
				n++
			}
			return nil
		})
		return Response{Number: float64(n)}
	case "leaks": // what tried to leave the namespace, since the start (or the last reset)
		return Response{Lines: s.meter.lines(), Number: float64(s.meter.count())}
	case "stats": // from the program (SIGUSR1: it logs its counters)
		s.progMu.Lock()
		cmd := s.prog
		s.progMu.Unlock()
		if cmd != nil && cmd.Process != nil {
			_ = cmd.Process.Signal(syscall.SIGUSR1)
		}
		return Response{Text: "asked"}
	default:
		return fail("unknown op %q", r.Op)
	}
}

func (s *Sim) nodeAddrs(name string) Response {
	n := s.findNode(name)
	if n == nil {
		return Response{Error: fmt.Sprintf("no node %q at the control server", name)}
	}
	var v4, v6 string
	for _, p := range n.Addresses {
		if p.Addr().Is4() {
			v4 = p.Addr().String()
		} else {
			v6 = p.Addr().String()
		}
	}
	return Response{IP4: v4, IP6: v6}
}

// realNode finds a device of a real tailnet by name in the view of any peer (the first one).
func (s *Sim) realNode(ctx context.Context, name string) (online bool, v4, v6 string, err error) {
	s.mu.Lock()
	var p *peer
	for _, q := range s.peers {
		p = q
		break
	}
	s.mu.Unlock()
	if p == nil {
		return false, "", "", errors.New("a real tailnet is asked through a peer: call tailnet_peer first")
	}
	lc, err := p.srv.LocalClient()
	if err != nil {
		return false, "", "", err
	}
	st, err := lc.Status(ctx)
	if err != nil {
		return false, "", "", err
	}
	for _, ps := range st.Peer {
		if ps.HostName == name || strings.HasPrefix(ps.DNSName, name+".") {
			for _, ip := range ps.TailscaleIPs {
				if ip.Is4() {
					v4 = ip.String()
				} else {
					v6 = ip.String()
				}
			}
			return ps.Online, v4, v6, nil
		}
	}
	return false, "", "", nil
}

// findNode is the newest node that has the name: the control server keeps the record of a device that logged out,
// and a machine that was enabled again has a new device with the same name (a real control server would call it
// name-1). AllNodes lists the oldest first.
func (s *Sim) findNode(name string) *tailcfg.Node {
	var found *tailcfg.Node
	for _, n := range s.ctl.AllNodes() {
		if strings.HasPrefix(n.Name, name+".") {
			found = n
		}
	}
	return found
}

func (s *Sim) keyOf(name string) key.NodePublic {
	if n := s.findNode(name); n != nil {
		return n.Key
	}
	return key.NodePublic{}
}

func (s *Sim) addPeer(ctx context.Context, name string) (*peer, error) {
	if name == "" {
		return nil, errors.New("a peer needs a name")
	}
	s.mu.Lock()
	if p, ok := s.peers[name]; ok {
		s.mu.Unlock()
		return p, nil
	}
	s.mu.Unlock()
	dir := filepath.Join(s.o.Dir, "peers", name)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, err
	}
	srv := &tsnet.Server{Dir: dir, Hostname: name, ControlURL: s.url, UserLogf: func(string, ...any) {}, Logf: func(string, ...any) {}}
	if s.key != "" {
		srv.Hostname = s.o.Prefix + name
		srv.AuthKey = s.key
		srv.Ephemeral = true
	}
	if _, err := srv.Up(ctx); err != nil {
		_ = srv.Close()
		return nil, fmt.Errorf("peer %s: %w", name, err)
	}
	p := &peer{name: name, srv: srv}
	p.ip4, p.ip6 = srv.TailscaleIPs()
	s.mu.Lock()
	s.peers[name] = p
	s.mu.Unlock()
	// The standard services: probe server on 7000 (TCP and UDP), and "who" on 7001 that tells the caller its own address.
	if ln, err := srv.Listen("tcp", ":7000"); err == nil {
		go func() { _ = tsprobe.ServeTCP(&recordListener{Listener: ln, p: p, port: 7000}) }()
	}
	for _, ip := range []netip.Addr{p.ip4, p.ip6} {
		if pc, err := srv.ListenPacket("udp", net.JoinHostPort(ip.String(), "7000")); err == nil {
			go func() { _ = tsprobe.ServeUDP(pc) }()
		}
	}
	if ln, err := srv.Listen("tcp", ":7001"); err == nil {
		go func() {
			for {
				c, err := ln.Accept()
				if err != nil {
					return
				}
				p.note("tcp", 7001, c.RemoteAddr())
				fmt.Fprintf(c, "%s\n", c.RemoteAddr())
				c.Close()
			}
		}()
	}
	return p, nil
}

func (p *peer) note(proto string, port int, a net.Addr) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if len(p.seen) < 1000 {
		p.seen = append(p.seen, fmt.Sprintf("%s %d %s", proto, port, a))
	}
}

type recordListener struct {
	net.Listener
	p    *peer
	port int
}

func (l *recordListener) Accept() (net.Conn, error) {
	c, err := l.Listener.Accept()
	if err == nil {
		l.p.note("tcp", l.port, c.RemoteAddr())
	}
	return c, err
}

// serveEcho serves a plain echo (TCP: copy back; UDP: send the datagram back) on a port of the peer.
func (s *Sim) serveEcho(p *peer, port int, proto string) error {
	if proto == "udp" {
		pc, err := p.srv.ListenPacket("udp", net.JoinHostPort(p.ip4.String(), strconv.Itoa(port)))
		if err != nil {
			return err
		}
		go func() {
			buf := make([]byte, 65536)
			for {
				n, from, err := pc.ReadFrom(buf)
				if err != nil {
					return
				}
				p.note("udp", port, from)
				_, _ = pc.WriteTo(buf[:n], from)
			}
		}()
		return nil
	}
	ln, err := p.srv.Listen("tcp", ":"+strconv.Itoa(port))
	if err != nil {
		return err
	}
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			p.note("tcp", port, c.RemoteAddr())
			go func() {
				defer c.Close()
				_, _ = io.Copy(c, c)
			}()
		}
	}()
	return nil
}

// startBait listens on a port (TCP and UDP, on 127.0.0.1 and on every address of the namespace) and records who touches it.
func (s *Sim) startBait(port int) error {
	note := func(what string) {
		s.mu.Lock()
		s.bait = append(s.bait, what)
		s.mu.Unlock()
	}
	for _, f := range []struct{ tcp, udp, host string }{{"tcp4", "udp4", "0.0.0.0"}, {"tcp6", "udp6", "[::]"}} {
		addr := net.JoinHostPort(strings.Trim(f.host, "[]"), strconv.Itoa(port))
		ln, err := net.Listen(f.tcp, addr)
		if err != nil {
			return err
		}
		go func() {
			for {
				c, err := ln.Accept()
				if err != nil {
					return
				}
				note("tcp from " + c.RemoteAddr().String() + " to " + addr)
				c.Close()
			}
		}()
		pc, err := net.ListenPacket(f.udp, addr)
		if err != nil {
			return err
		}
		go func() {
			buf := make([]byte, 2048)
			for {
				_, from, err := pc.ReadFrom(buf)
				if err != nil {
					return
				}
				note("udp from " + from.String() + " to " + addr)
			}
		}()
	}
	return nil
}

// lifeTap reads the host program's log for the events that say whether a
// device is on the network ("device is up", "device logged out").
type lifeTap struct {
	mu  sync.Mutex
	buf []byte
	st  map[string]string
}

func (t *lifeTap) Write(p []byte) (int, error) {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.buf = append(t.buf, p...)
	for {
		i := bytes.IndexByte(t.buf, '\n')
		if i < 0 {
			break
		}
		line := string(t.buf[:i])
		t.buf = t.buf[i+1:]
		name := ""
		if j := strings.Index(line, " node="); j >= 0 {
			name = strings.Fields(line[j+len(" node="):])[0]
		}
		if name == "" {
			continue
		}
		if t.st == nil {
			t.st = map[string]string{}
		}
		switch {
		case strings.Contains(line, `msg="device is up"`):
			t.st[name] = "online"
		case strings.Contains(line, `msg="device logged out`):
			t.st[name] = "loggedout"
		}
	}
	if len(t.buf) > 1<<16 {
		t.buf = nil
	}
	return len(p), nil
}

func (t *lifeTap) state(name string) string {
	t.mu.Lock()
	defer t.mu.Unlock()
	if st, ok := t.st[name]; ok {
		return st
	}
	return "unknown"
}

// trackedListener remembers the connections it accepted, so that a control
// server that goes away takes the sessions that were upgraded (hijacked) with it.
type trackedListener struct {
	net.Listener
	mu    sync.Mutex
	conns []net.Conn
}

func (t *trackedListener) Accept() (net.Conn, error) {
	c, err := t.Listener.Accept()
	if err == nil {
		t.mu.Lock()
		t.conns = append(t.conns, c)
		t.mu.Unlock()
	}
	return c, err
}

func (t *trackedListener) closeAll() {
	t.mu.Lock()
	conns := t.conns
	t.conns = nil
	t.mu.Unlock()
	for _, c := range conns {
		_ = c.Close()
	}
}
