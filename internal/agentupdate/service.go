package agentupdate

import (
	"context"
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"net/netip"
	"sort"
	"strconv"
	"sync"
	"time"

	iapi "github.com/lxc/incus/v7/shared/api"

	"github.com/moriyoshi/wei/api"
	"github.com/moriyoshi/wei/internal/agent/update"
	"github.com/moriyoshi/wei/internal/legacy"
	"github.com/moriyoshi/wei/internal/machine"
)

func decode(b []byte) (*update.Manifest, error) {
	var m update.Manifest
	if err := json.Unmarshal(b, &m); err != nil {
		return nil, err
	}
	return &m, m.Validate()
}

// bootstrapBridgeKey marks the bridge that bootstrap made (internal/bootstrap).
const bootstrapBridgeKey = "user.wei.bootstrap"

// Bridge is an Incus bridge this daemon made, with the address it has itself (the guests' gateway).
type Bridge struct {
	Name    string
	Gateway netip.Addr
}

// OurBridges picks, from the networks of Incus, the bridges this daemon made: the private networks it makes for machines
// (machine.IsOurBridge) and the bridge that bootstrap made. A network of anybody else is not picked, whatever its name.
func OurBridges(nets []iapi.Network) []Bridge {
	var out []Bridge
	for _, n := range nets {
		if !n.Managed || n.Type != "bridge" || n.Status == "Pending" || n.Status == "Errored" {
			continue
		}
		if !machine.IsOurBridge(n.Config, n.Name) && n.Config[bootstrapBridgeKey] != "true" && n.Config[legacy.BootstrapKey] != "true" {
			continue
		}
		p, err := netip.ParsePrefix(n.Config["ipv4.address"])
		if err != nil || !p.Addr().Is4() {
			continue
		}
		out = append(out, Bridge{Name: n.Name, Gateway: p.Addr()})
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out
}

// Service keeps the endpoint listening on the gateway of each bridge of ours, and says how it stands.
type Service struct {
	src  Source
	port int
	log  func(msg string, args ...any)

	mu      sync.Mutex
	enabled bool
	srvs    map[string]*listener // gateway address -> listener
	reason  string
	closed  bool
}

type listener struct {
	bridge string
	ln     net.Listener
	srv    *http.Server
}

// New makes a service. port 0 is update.DefaultPort. enabled false (agent.update_over_network: false) keeps it silent.
func New(src Source, port int, enabled bool, log func(string, ...any)) *Service {
	if port == 0 {
		port = update.DefaultPort
	}
	if log == nil {
		log = func(string, ...any) {}
	}
	return &Service{src: src, port: port, enabled: enabled, log: log, srvs: map[string]*listener{}}
}

// Sync makes the listeners the bridges of ours that there are now: one is added for a new bridge, one is closed for a bridge
// that is gone or whose address changed.
func (s *Service) Sync(nets []iapi.Network) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed {
		return
	}
	if !s.enabled {
		s.closeAllLocked()
		s.reason = "off: agent.update_over_network is false"
		return
	}
	if _, _, err := s.src.Manifest(); err != nil {
		s.closeAllLocked()
		s.reason = "off: this daemon has no signed manifest of its agents (" + err.Error() + ")"
		return
	}
	want := map[string]Bridge{}
	for _, b := range OurBridges(nets) {
		want[b.Gateway.String()] = b
	}
	for addr, l := range s.srvs {
		if b, ok := want[addr]; !ok || b.Name != l.bridge {
			_ = l.srv.Close()
			delete(s.srvs, addr)
		}
	}
	var failed []string
	for addr, b := range want {
		if _, ok := s.srvs[addr]; ok {
			continue
		}
		ln, err := net.Listen("tcp", net.JoinHostPort(addr, strconv.Itoa(s.port)))
		if err != nil {
			failed = append(failed, fmt.Sprintf("%s (%s): %v", b.Name, addr, err))
			continue
		}
		srv := &http.Server{Handler: Handler(s.src), ReadHeaderTimeout: 10 * time.Second, WriteTimeout: 10 * time.Minute, MaxHeaderBytes: 8 << 10}
		go func() { _ = srv.Serve(ln) }()
		s.srvs[addr] = &listener{bridge: b.Name, ln: ln, srv: srv}
		s.log("serving the guest agent for updates over the network", "bridge", b.Name, "address", addr, "port", s.port)
	}
	switch {
	case len(want) == 0:
		s.reason = "off: this daemon has made no bridge (guests on a bridge made by someone else are not served)"
	case len(failed) > 0 && len(s.srvs) == 0:
		s.reason = "could not listen: " + failed[0]
	case len(failed) > 0:
		s.reason = "some bridges could not be listened on: " + failed[0]
	default:
		s.reason = ""
	}
}

func (s *Service) closeAllLocked() {
	for addr, l := range s.srvs {
		_ = l.srv.Close()
		delete(s.srvs, addr)
	}
}

// Close stops listening.
func (s *Service) Close() {
	s.mu.Lock()
	s.closed = true
	s.closeAllLocked()
	s.mu.Unlock()
}

// Run syncs now and every interval until ctx ends.
func (s *Service) Run(ctx context.Context, list func(context.Context) ([]iapi.Network, error), every time.Duration) {
	for {
		if nets, err := list(ctx); err == nil {
			s.Sync(nets)
		}
		select {
		case <-ctx.Done():
			s.Close()
			return
		case <-time.After(every):
		}
	}
}

// Status is what GET /server says of it.
func (s *Service) Status() *api.ServerAgentUpdates {
	s.mu.Lock()
	defer s.mu.Unlock()
	st := &api.ServerAgentUpdates{Port: s.port, Reason: s.reason}
	for addr := range s.srvs {
		st.Listen = append(st.Listen, net.JoinHostPort(addr, strconv.Itoa(s.port)))
	}
	sort.Strings(st.Listen)
	switch {
	case !s.enabled:
		st.State = "off"
	case len(st.Listen) > 0:
		st.State = "on"
	default:
		st.State = "idle"
	}
	return st
}
