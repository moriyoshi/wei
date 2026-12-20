package main

import (
	"context"
	"errors"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	"tailscale.com/ipn"
	"tailscale.com/tailcfg"
	"tailscale.com/tsnet"

	"github.com/moriyoshi/wei/internal/narrow"
	"github.com/moriyoshi/wei/internal/vtun"
)

// node is the member of the tailnet that one machine is.
type node struct {
	s    *supervisor
	dir  string
	name string

	mu       sync.Mutex
	info     narrow.MachineInfo
	srv      *tsnet.Server
	dev      *vtun.Device
	ctx      context.Context
	cancel   context.CancelFunc
	ports    map[int]net.Listener
	up       bool
	closed   bool
	upCalls  sync.WaitGroup // the calls of srv.Up in flight: Close must not meet one (tsnet initializes itself inside Up)
	suffix   string         // the tailnet's MagicDNS domain
	assigned string         // the name the tailnet gave the device

	// What people are told (status).
	upErr    string // the device could not come up
	v4, v6   string
	linkOK   bool   // the machine's link is attached
	linkMsg  string // why it is not, in words
	linkDNS  string // what the agent said about names
	linkWarn string
	sshLn    *sshServer // the SSH server, while the person wants SSH on this machine
	sshErr   string
	funnel   *funnelSet // the Funnel rules of the machine, as the daemon lists them (funnel.go)
}

func newNode(s *supervisor, m narrow.MachineInfo, dir string) *node {
	n := &node{s: s, info: m, dir: dir, name: m.Node, ports: map[int]net.Listener{}}
	n.funnel = newFunnelSet(m.Node, nodeFunnelHost{n}, s.o.Funnel, s.o.Log)
	return n
}

// nodeFunnelHost is the device as a Funnel rule sees it.
type nodeFunnelHost struct{ n *node }

// Listen announces on the device's public port for the internet only: a connection from the tailnet to that port goes to the machine as
// before (the machine's own port 443 is not shadowed).
func (h nodeFunnelHost) Listen(public int) (net.Listener, error) {
	h.n.mu.Lock()
	srv, closed := h.n.srv, h.n.closed
	h.n.mu.Unlock()
	if srv == nil || closed {
		return nil, errors.New("the device is not up")
	}
	return srv.ListenFunnel("tcp", fmt.Sprintf(":%d", public), tsnet.FunnelOnly())
}

func (h nodeFunnelHost) Dial(ctx context.Context, public int) (net.Conn, error) {
	h.n.mu.Lock()
	info := h.n.info
	h.n.mu.Unlock()
	return h.n.s.client.ConnectFunnel(ctx, info.Env, info.Machine, public)
}

func devicePolicy(m narrow.MachineInfo) (vtun.Direction, bool) {
	if m.Link == nil {
		return vtun.IncomingOnly, false
	}
	dir := vtun.Both
	if m.Link.IncomingOnly {
		dir = vtun.IncomingOnly
	}
	return dir, m.Link.DNS
}

func (n *node) start(parent context.Context) {
	n.mu.Lock()
	if n.closed {
		n.mu.Unlock()
		return
	}
	n.ctx, n.cancel = context.WithCancel(parent)
	ctx := n.ctx
	o := n.s.o
	n.mu.Unlock()

	// A device that can't join (its key was refused or has expired, or the environment's key is not here) is tried again after
	// a pause, with whatever key applies then: a person who sets the key again need not enable the machine again.
	var srv *tsnet.Server
	var dev *vtun.Device
	var key, kind string
	fresh := !registered(n.dir) // a device that has its keys joined before: no auth key is used for it, and none is recorded; the failed attempts below do not change that
	var t0 time.Time
	delay := 3 * time.Second
	for ctx.Err() == nil {
		var ok bool
		srv, dev, key, kind, ok = n.build()
		if ok {
			_ = os.Remove(filepath.Join(n.dir, pendingMarker)) // this device is wanted again: it is not to be logged out later
			t0 = time.Now()
			n.mu.Lock()
			if n.closed {
				n.mu.Unlock()
				return
			}
			n.upCalls.Add(1)
			n.mu.Unlock()
			_, err := srv.Up(ctx)
			n.upCalls.Done()
			if err == nil {
				break
			}
			_ = srv.Close() // closes the device with it; the next attempt makes new ones
			if ctx.Err() != nil {
				return
			}
			// Which key was refused is told, never the key: the text is cut of it in case the library quoted it.
			why := scrub(err.Error(), key)
			if fresh {
				n.mu.Lock()
				env := n.info.Env
				n.mu.Unlock()
				switch kind {
				case "environment":
					why = fmt.Sprintf("the auth key of environment %s was not accepted or has expired (%s): make a new one in the tailnet's admin console and set it with `wei tailnet key set --env %s`", env, why, env)
				default:
					why = fmt.Sprintf("the host-wide auth key was not accepted or has expired (%s): make a new one in the tailnet's admin console and set it with `wei tailnet key set`", why)
				}
			}
			o.Log.Error("device did not come up", "node", n.name, "key", kind, "error", why)
			n.mu.Lock()
			n.upErr = "the device did not come up: " + why
			n.mu.Unlock()
		}
		sleepCtx(ctx, delay)
		delay = min(delay*2, 30*time.Second)
	}
	if ctx.Err() != nil {
		return
	}
	n.mu.Lock()
	n.upErr = ""
	n.mu.Unlock()
	if fresh {
		_ = os.WriteFile(filepath.Join(n.dir, keyUsedFile), []byte(kind+"\n"), 0o600)
	}
	o.Log.Info("device is up", "node", n.name, "took", time.Since(t0).Round(time.Millisecond).String())
	if lc, err := srv.LocalClient(); err == nil {
		// Routes that other nodes advertise are not accepted: the machine reaches
		// the tailnet's own addresses and nothing else.
		_, _ = lc.EditPrefs(ctx, &ipn.MaskedPrefs{Prefs: ipn.Prefs{RouteAll: false}, RouteAllSet: true})
		if st, err := lc.StatusWithoutPeers(ctx); err == nil && st.CurrentTailnet != nil {
			n.mu.Lock()
			n.suffix = st.CurrentTailnet.MagicDNSSuffix
			if st.Self != nil {
				n.assigned = assignedName(st.Self.DNSName, st.Self.HostName)
			}
			n.mu.Unlock()
		}
	}
	n.forgetStaleFunnel(ctx, srv)
	n.mu.Lock()
	n.up = true
	info := n.info
	n.mu.Unlock()
	n.update(info) // opens what the person asked for: ports, SSH on port 22 when it is on, and Funnel
	if dev != nil {
		v4, v6 := srv.TailscaleIPs()
		dev.SetAddrs(v4, v6)
		n.mu.Lock()
		if v4.IsValid() {
			n.v4 = v4.String()
		}
		if v6.IsValid() {
			n.v6 = v6.String()
		}
		n.mu.Unlock()
		o.Log.Info("addresses", "node", n.name, "v4", v4.String(), "v6", v6.String())
		go n.linkLoop(ctx, dev)
	}
}

// build makes the tsnet server (and the machine's device) for one attempt to join. ok is false when it can't be made yet: the
// environment has a key that this program does not have.
func (n *node) build() (srv *tsnet.Server, dev *vtun.Device, key, kind string, ok bool) {
	n.mu.Lock()
	defer n.mu.Unlock()
	o := n.s.o
	key, ephemeral, kind, kerr := n.s.keyFor(n.info, registered(n.dir))
	if kerr != nil {
		n.upErr = kerr.Error()
		return nil, nil, "", "", false
	}
	dir, dns := devicePolicy(n.info)
	if n.info.Link != nil {
		dev = vtun.New(vtun.Config{Direction: dir, DNS: dns, Log: o.Log.With("node", n.name)})
	}
	srv = &tsnet.Server{
		Dir: n.dir, Hostname: n.name, ControlURL: o.ControlURL, AuthKey: key, Ephemeral: ephemeral,
		UserLogf: func(f string, a ...any) { o.Log.Info(fmt.Sprintf(f, a...), "node", n.name) },
	}
	if dev != nil {
		srv.Tun = dev
	}
	if deny := os.Getenv("WEI_TS_TRIAL_DENY"); deny != "" {
		srv.SSHAuthCallback = func(_ tailcfg.NodeView, u tailcfg.UserProfile) bool {
			o.Log.Info("ssh peer", "login", u.LoginName, "display", u.DisplayName)
			return u.LoginName == deny
		}
	}
	if o.Debug {
		srv.Logf = func(f string, a ...any) { o.Log.Debug(fmt.Sprintf(f, a...), "node", n.name) }
	}
	n.srv, n.dev = srv, dev
	return srv, dev, key, kind, true
}

// linkLoop keeps the machine's link attached: it asks the daemon to make the
// interface and carry its packets, and does it again, after a pause, whenever
// the connection ends (the daemon restarted, the machine's agent was replaced,
// the machine stopped and started). The device itself stays up meanwhile.
func (n *node) linkLoop(ctx context.Context, dev *vtun.Device) {
	o := n.s.o
	delay := 500 * time.Millisecond
	warned := ""
	for ctx.Err() == nil {
		n.mu.Lock()
		info := n.info
		suffix := n.suffix
		n.mu.Unlock()
		if info.Link == nil {
			sleepCtx(ctx, time.Second)
			continue
		}
		v4, v6 := dev.Addrs()
		req := narrow.LinkRequest{}
		if v4.IsValid() {
			req.Addrs = append(req.Addrs, v4.String())
		}
		if v6.IsValid() {
			req.Addrs = append(req.Addrs, v6.String())
		}
		if suffix != "" {
			req.DNSDomains = []string{"~" + suffix}
		}
		octx, cancel := context.WithTimeout(ctx, 45*time.Second)
		conn, li, err := n.s.client.OpenLinkInfo(octx, info.Env, info.Machine, req)
		cancel()
		if err != nil {
			if msg := err.Error(); msg != warned {
				o.Log.Warn("the link can't be opened", "node", n.name, "reason", msg)
				warned = msg
			}
			n.setLink(false, err.Error(), narrow.LinkInfo{})
			sleepCtx(ctx, delay)
			delay = min(delay*2, 10*time.Second)
			continue
		}
		warned, delay = "", 500*time.Millisecond
		o.Log.Info("link attached", "node", n.name)
		done := dev.Attach(conn)
		n.setLink(true, "", li)
		select {
		case <-done:
			o.Log.Info("link ended", "node", n.name, "dropped", fmt.Sprint(dev.Stats.DroppedAll()))
			n.setLink(false, "the machine's network link ended (the machine stopped or its agent was replaced); it is made again when the machine runs", narrow.LinkInfo{})
		case <-ctx.Done():
			dev.Detach()
			return
		}
		sleepCtx(ctx, delay)
	}
}

func sleepCtx(ctx context.Context, d time.Duration) {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
	case <-t.C:
	}
}

// update opens the listeners of newly enabled ports and closes those of ports
// that are no longer enabled, and applies a change of the link's policy.
func (n *node) update(m narrow.MachineInfo) {
	n.mu.Lock()
	defer n.mu.Unlock()
	old := n.info
	n.info = m
	if n.dev != nil {
		dir, dns := devicePolicy(m)
		if odir, odns := devicePolicy(old); odir != dir || odns != dns {
			n.s.o.Log.Info("link policy changed", "node", n.name, "incoming_only", dir == vtun.IncomingOnly, "dns", dns)
		}
		n.dev.SetPolicy(dir, dns)
	}
	if !n.up || n.closed {
		return
	}
	n.applySSH()
	n.funnel.apply(n.ctx, m.Funnel)
	for p, ln := range n.ports {
		if !slices.Contains(m.Ports, p) {
			ln.Close()
			delete(n.ports, p)
			n.s.o.Log.Info("port is no longer enabled", "node", n.name, "port", p)
		}
	}
	for _, p := range m.Ports {
		if _, ok := n.ports[p]; ok {
			continue
		}
		ln, err := n.srv.Listen("tcp", fmt.Sprintf(":%d", p))
		if err != nil {
			n.s.o.Log.Error("can't listen", "node", n.name, "port", p, "error", err)
			continue
		}
		n.ports[p] = ln
		go n.acceptPort(n.ctx, ln, p)
	}
}

// applySSH opens the SSH listener when the person wants SSH on this machine and
// closes it when they no longer do. n.mu is held.
func (n *node) applySSH() {
	switch {
	case n.info.SSH && n.sshLn == nil:
		ln, err := n.listenSSH()
		if err != nil {
			n.sshErr = "SSH could not be turned on: " + err.Error()
			n.s.o.Log.Error("ssh listener", "node", n.name, "error", err)
			return
		}
		n.sshLn, n.sshErr = ln, ""
		n.s.o.Log.Info("ssh is on", "node", n.name)
	case !n.info.SSH && n.sshLn != nil:
		_ = n.sshLn.Close()
		n.sshLn, n.sshErr = nil, ""
		n.s.o.Log.Info("ssh is off", "node", n.name)
	}
}

// setLink records how the machine's link is, for the status.
func (n *node) setLink(ok bool, msg string, li narrow.LinkInfo) {
	n.mu.Lock()
	n.linkOK, n.linkMsg, n.linkDNS, n.linkWarn = ok, msg, li.DNS, li.Warnings
	n.mu.Unlock()
}

// status is what people are told about the device.
func (n *node) status() narrow.MachineStatus {
	n.mu.Lock()
	defer n.mu.Unlock()
	st := narrow.MachineStatus{Env: n.info.Env, Machine: n.info.Machine, ID: n.info.ID, IP4: n.v4, IP6: n.v6, Assigned: n.assigned, State: narrow.StatusPending,
		Key: keyUsed(n.dir), Tailnet: n.suffix}
	switch {
	case n.upErr != "":
		st.State, st.Message = narrow.StatusError, n.upErr
	case !n.up:
		st.Message = "Joining the tailnet."
	case n.info.Link == nil:
		st.State = narrow.StatusUp
	case n.linkOK:
		st.State, st.DNS, st.Message = narrow.StatusUp, n.linkDNS, n.linkWarn
	case n.linkMsg != "":
		st.State, st.Message = narrow.StatusLinkDown, n.linkMsg
	default:
		st.Message = "The device is on the tailnet; making the machine's network link."
	}
	if n.sshErr != "" {
		st.Message = strings.TrimSpace(st.Message + " " + n.sshErr)
	}
	st.Funnel = n.funnel.status()
	return st
}

// forgetStaleFunnel takes away what an earlier run left in the device's own settings when it did not close its Funnel rules (the program was
// killed): a device starts with no public port allowed, and the daemon's rules open theirs again.
func (n *node) forgetStaleFunnel(ctx context.Context, srv *tsnet.Server) {
	lc, err := srv.LocalClient()
	if err != nil {
		return
	}
	sc, err := lc.GetServeConfig(ctx)
	if err != nil || sc == nil || len(sc.AllowFunnel) == 0 {
		return
	}
	sc.AllowFunnel = nil
	if err := lc.SetServeConfig(ctx, sc); err != nil {
		n.s.o.Log.Warn("a Funnel setting that an earlier run left could not be taken away", "node", n.name, "error", err.Error())
		return
	}
	n.s.o.Log.Info("a Funnel setting that an earlier run left was taken away", "node", n.name)
}

func (n *node) acceptPort(ctx context.Context, ln net.Listener, port int) {
	for {
		c, err := ln.Accept()
		if err != nil {
			return
		}
		go n.forward(ctx, c, port)
	}
}

// forward joins a connection from the network to the machine's port.
func (n *node) forward(ctx context.Context, c net.Conn, port int) {
	n.mu.Lock()
	info := n.info
	n.mu.Unlock()
	dctx, cancel := context.WithTimeout(ctx, 20*time.Second)
	g, err := n.s.client.Connect(dctx, info.Env, info.Machine, port)
	cancel()
	if err != nil {
		n.s.o.Log.Info("connection refused", "node", n.name, "port", port, "reason", err.Error())
		c.Close()
		return
	}
	narrow.Join(ctx, c, c, g)
}

// remove ends the node and its registration, and takes the machine's link away.
func (n *node) identity() string {
	n.mu.Lock()
	defer n.mu.Unlock()
	return n.info.ID
}

// pendingMarker says that a device's keys are kept only until it can be logged out.
const pendingMarker = ".logout-pending"

func (n *node) remove() {
	n.mu.Lock()
	srv, info, hadLink := n.srv, n.info, n.dev != nil
	n.mu.Unlock()
	if hadLink {
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		err := n.s.client.RemoveLink(ctx, info.Env, info.Machine)
		cancel()
		n.s.o.Log.Info("link removed", "node", n.name, "error", fmt.Sprint(err))
	}
	if srv != nil {
		if lc, err := srv.LocalClient(); err == nil {
			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			err := lc.Logout(ctx)
			cancel()
			if err != nil {
				// The control server can't be reached (or refuses): the device stays on the
				// tailnet's list, offline. Its keys are the only way to log it out, so they
				// stay on the host, in this program's own directory, and are tried again every
				// half minute until it works; then they are deleted.
				n.s.o.Log.Warn("device could not be logged out; its keys are kept until it can be", "node", n.name, "error", err.Error())
				_ = os.WriteFile(filepath.Join(n.dir, pendingMarker), nil, 0o600)
				n.close()
				return
			}
			n.s.o.Log.Info("device logged out", "node", n.name, "error", "<nil>")
		}
	}
	n.close()
	_ = os.RemoveAll(n.dir)
}

func (n *node) close() {
	n.mu.Lock()
	if n.closed {
		n.mu.Unlock()
		return
	}
	n.closed = true
	cancel, srv := n.cancel, n.srv
	n.mu.Unlock()
	if cancel != nil {
		cancel()
	}
	n.upCalls.Wait() // Up returns when its context is cancelled
	if srv != nil {
		_ = srv.Close()
	}
	n.funnel.closeAll() // after the device: a rule that is still being made is waiting inside it
}

// assignedName is the name the tailnet gave the device: the first label of its MagicDNS name ("web-1-shop-1" of
// "web-1-shop-1.tail1234.ts.net."), or the host name the network knows it by when it has no MagicDNS name.
func assignedName(dnsName, hostName string) string {
	if l, _, _ := strings.Cut(strings.TrimSuffix(dnsName, "."), "."); l != "" {
		return l
	}
	return hostName
}
