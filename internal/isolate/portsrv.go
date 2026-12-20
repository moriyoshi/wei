package isolate

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"net"
	"slices"
	"sort"
	"time"
)

// The server's side of the ports: which chains are in the firewall, kept in step with the interfaces that exist.

// SystemLinks lists the interfaces that exist now with their indexes (a device that is made again with an old one's name has another).
func SystemLinks() map[string]int {
	ifs, err := net.Interfaces()
	if err != nil {
		return nil
	}
	out := make(map[string]int, len(ifs))
	for _, i := range ifs {
		out[i.Name] = i.Index
	}
	return out
}

func (s *Server) links() map[string]int {
	if s.Links != nil {
		return s.Links()
	}
	return SystemLinks()
}

// existingPortsLocked lists the ports of every bridge whose interface exists now, and their interfaces' indexes.
func (s *Server) existingPortsLocked() ([]Port, map[string]int) {
	links := s.links()
	var want []Port
	idx := map[string]int{}
	for _, ps := range s.ports {
		for _, p := range ps {
			if i, ok := links[p.Name]; ok {
				want = append(want, p)
				idx[p.Name] = i
			}
		}
	}
	sort.Slice(want, func(i, j int) bool { return want[i].Name < want[j].Name })
	return want, idx
}

// reconcilePortsLocked makes the table of ports hold a chain for each port whose interface exists, and nothing else. Without force it does
// nothing, and asks the firewall nothing, when the interfaces are the ones it made chains for last time (an event is cheap); with force
// it reads the table and makes it again if it is not what it should be (a firewall tool that reloaded everything removed it).
func (s *Server) reconcilePortsLocked(ctx context.Context, force bool) error {
	chainErr := s.reconcileChainsLocked(ctx, force)
	// The static switch is made whatever the chains' answer was: each is a part of the port's hold on its machine, and a failure of one is
	// not a reason to leave the other undone. checkport asks for both.
	switchErr := s.reconcileSwitchLocked(ctx, force)
	return errors.Join(chainErr, switchErr)
}

func (s *Server) reconcileChainsLocked(ctx context.Context, force bool) error {
	want, idx := s.existingPortsLocked()
	if !force && maps.Equal(idx, s.applied) && (len(want) > 0 || s.appliedOnce) {
		return nil
	}
	j, err := s.NFT.ListPorts(ctx)
	switch {
	case errors.Is(err, ErrNoTable):
		if len(want) == 0 {
			s.applied, s.appliedOnce = idx, true
			return nil
		}
	case err != nil:
		return err
	case EnforcedPorts(j, want) == nil:
		s.applied, s.appliedOnce = idx, true
		return nil
	}
	if err := s.NFT.Apply(ctx, PortsScript(want)); err != nil {
		return err
	}
	s.applied, s.appliedOnce = idx, true
	return nil
}

// doPorts sets the ports of a bridge.
func (s *Server) doPorts(ctx context.Context, r Request) Response {
	if !slices.Contains(s.bridges, r.Bridge) {
		return Response{Error: fmt.Sprintf("%s is not an isolated network of the program's (add it first)", r.Bridge)}
	}
	if err := ValidatePorts(r.Ports); err != nil {
		return Response{Error: err.Error()}
	}
	for other, ps := range s.ports {
		if other == r.Bridge {
			continue
		}
		for _, p := range ps {
			for _, q := range r.Ports {
				if p.Name == q.Name || p.MAC == q.MAC {
					return Response{Error: fmt.Sprintf("the port %s (or its MAC) is already a port of the network %s", q.Name, other)}
				}
			}
		}
	}
	old := s.ports
	next := maps.Clone(s.ports)
	if next == nil {
		next = map[string][]Port{}
	}
	if len(r.Ports) == 0 {
		delete(next, r.Bridge)
	} else {
		ps := slices.Clone(r.Ports)
		sort.Slice(ps, func(i, j int) bool { return ps[i].Name < ps[j].Name })
		next[r.Bridge] = ps
	}
	s.ports = next
	// A bridge that has routed peers has a set of its machines' addresses in the table: when they change, the table is made again.
	if rt, ok := s.routed[r.Bridge]; ok && !planOf(rt, old[r.Bridge]).equal(planOf(rt, next[r.Bridge])) {
		if err := s.NFT.Apply(ctx, s.script()); err != nil {
			s.ports = old
			return Response{Error: err.Error()}
		}
		// The rules are by the name of a port, and the address a name stands for may have changed: what they no longer let through is cut.
		if rt.Closed() {
			s.markCutLocked(r.Bridge)
		}
	}
	// Forced: "set" means "in force", whatever the last look said.
	if err := s.reconcilePortsLocked(ctx, true); err != nil {
		s.ports = old
		return Response{Error: err.Error()}
	}
	if err := s.persistLocked(); err != nil {
		return Response{Error: fmt.Sprintf("the chains are in force but the list could not be kept: %v", err)}
	}
	s.cutLocked(ctx, r.Bridge)
	return Response{OK: true}
}

// checkPort waits for a port's interface to appear (a machine that has just been started has its port a few milliseconds later), and says
// whether its chain is in force. A port the daemon never sent is an error at once; an interface that does not appear within PortWait is one
// that the machine did not get, which the daemon answers by stopping the machine.
func (s *Server) checkPort(ctx context.Context, r Request) Response {
	if !ValidPort(r.Name) || !ValidBridge(r.Bridge) {
		return Response{Error: fmt.Sprintf("%q on %q is not the name of a port of an isolated network", r.Name, r.Bridge)}
	}
	wait := s.PortWait
	if wait <= 0 {
		wait = 5 * time.Second
	}
	deadline := time.Now().Add(wait)
	for {
		resp, retry := s.checkPortOnce(ctx, r)
		if !retry || time.Now().After(deadline) {
			return resp
		}
		select {
		case <-ctx.Done():
			return Response{Error: ctx.Err().Error()}
		case <-time.After(10 * time.Millisecond):
		}
	}
}

func (s *Server) checkPortOnce(ctx context.Context, r Request) (Response, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	var port *Port
	for i, p := range s.ports[r.Bridge] {
		if p.Name == r.Name {
			port = &s.ports[r.Bridge][i]
		}
	}
	if port == nil {
		return Response{Error: fmt.Sprintf("the port %s is not one of %s's (the ports were not sent, or the machine is not filtered)", r.Name, r.Bridge)}, false
	}
	if _, ok := s.links()[r.Name]; !ok {
		return Response{Error: fmt.Sprintf("the interface %s does not exist", r.Name)}, true
	}
	if err := s.reconcilePortsLocked(ctx, false); err != nil {
		return Response{Error: err.Error()}, false
	}
	if s.Switch != nil {
		// The port is held when the bridge has an entry for it as well: it is a moment after the interface appears that Incus puts it on
		// its bridge, so until then ask again.
		if _, ok := s.switched[r.Name]; !ok {
			return Response{Error: fmt.Sprintf("the port %s is not yet a port of %s: no static entry for it", r.Name, r.Bridge)}, true
		}
		if err := s.Switch.Pinned(ctx, r.Bridge, r.Name, port.MAC); err != nil {
			return Response{Error: err.Error()}, false
		}
	}
	if _, routed := s.routed[r.Bridge]; routed && s.Switch != nil {
		// Routed peers: the port is isolated from the others, which Incus does for the card (security.port_isolation). Without it the machine
		// would reach its peers by the bridge, round the host's rules: it is not held, and the daemon stops it.
		on, err := s.Switch.Isolated(ctx, r.Bridge, r.Name)
		switch {
		case errors.Is(err, ErrNotOnBridge):
			return Response{Error: err.Error()}, true
		case err != nil:
			return Response{Error: err.Error()}, false
		case !on:
			return Response{Error: fmt.Sprintf("the port %s is not isolated from the other ports of %s (the card's security.port_isolation is not in force)", r.Name, r.Bridge)}, false
		}
	}
	j, err := s.NFT.ListPorts(ctx)
	if err == nil {
		want, _ := s.existingPortsLocked()
		err = EnforcedPorts(j, want)
	}
	if err != nil {
		return Response{Error: err.Error()}, false
	}
	return Response{OK: true}, false
}

// watchPorts reconciles the ports whenever an interface comes or goes.
func (s *Server) watchPorts(ctx context.Context, ev <-chan struct{}) {
	for {
		select {
		case <-ctx.Done():
			return
		case _, ok := <-ev:
			if !ok {
				return
			}
			s.mu.Lock()
			err := errors.Join(s.reconcilePortsLocked(ctx, false), s.reconcileForwardingLocked(ctx))
			s.mu.Unlock()
			if err != nil {
				s.logger().Warn("making the chains of the ports failed; the next change or the next look tries again", "error", err)
			}
		}
	}
}

// switchState is what the static switch holds for a port: the device it was made for (a new device of the same name is another), its bridge and
// its MAC.
type switchState struct {
	idx    int
	bridge string
	mac    string
}

// reconcileSwitchLocked makes the bridge's static switch (switch.go) hold an entry for each port whose interface exists, and takes it away
// for a port that is no longer one of ours. A port whose interface is not on its bridge yet is left for the next event or tick; checkport
// waits for it. Without force it asks the kernel nothing about a port it has made the entry for and whose device is the same; with force it
// asks (the heal), and makes it again where it is not as it should be.
func (s *Server) reconcileSwitchLocked(ctx context.Context, force bool) error {
	if s.Switch == nil {
		return nil
	}
	want, idx := s.existingPortsLocked()
	links := s.links()
	bridgeOf := map[string]string{}
	for b, ps := range s.ports {
		for _, p := range ps {
			bridgeOf[p.Name] = b
		}
	}
	if s.switched == nil {
		s.switched = map[string]switchState{}
	}
	var errs []error
	wanted := map[string]bool{}
	for _, p := range want {
		wanted[p.Name] = true
		st := switchState{idx: idx[p.Name], bridge: bridgeOf[p.Name], mac: p.MAC}
		if cur, ok := s.switched[p.Name]; ok {
			switch {
			case cur == st && !force:
				continue
			case cur == st:
				if s.Switch.Pinned(ctx, st.bridge, p.Name, st.mac) == nil {
					continue
				}
			case cur.idx == st.idx:
				// The same device with another MAC or bridge: what was made for the old one is no longer wanted.
				if err := s.Switch.Unpin(ctx, cur.bridge, p.Name, cur.mac); err != nil {
					errs = append(errs, err)
				}
			}
			delete(s.switched, p.Name)
		}
		switch err := s.Switch.Pin(ctx, st.bridge, p.Name, st.mac); {
		case err == nil:
			s.switched[p.Name] = st
		case errors.Is(err, ErrNotOnBridge):
			// not on its bridge yet: the move to the bridge is an event of its own
		default:
			errs = append(errs, fmt.Errorf("the static switch of %s: %w", p.Name, err))
		}
	}
	for name, cur := range s.switched {
		if wanted[name] {
			continue
		}
		if _, ok := links[name]; ok {
			// Still there, and no longer a port of ours: it gets the bridge back as it was.
			if err := s.Switch.Unpin(ctx, cur.bridge, name, cur.mac); err != nil {
				errs = append(errs, err)
			}
		}
		delete(s.switched, name)
	}
	return errors.Join(errs...)
}
