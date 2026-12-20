package isolate

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"net/netip"
	"slices"
)

// The server's side of routed peers: which bridges have them, the table that says what may go between their machines, and the bridge's
// forwarding switch that lets the host route at all.

// doRouted sets the routed peers of a bridge (or takes them away). The order is the one that never leaves a moment where the host routes
// and nothing says what: the rules go in before the switch is turned on, and the switch is turned off before the rules go.
func (s *Server) doRouted(ctx context.Context, r Request) Response {
	fail := func(err error) Response { return Response{Error: err.Error()} }
	if !slices.Contains(s.bridges, r.Bridge) {
		return fail(fmt.Errorf("%s is not an isolated network of the program's (add it first)", r.Bridge))
	}
	if r.Routed == nil {
		return s.unrouteLocked(ctx, r.Bridge)
	}
	if s.Forwarding == nil {
		return fail(errors.New("this program can't switch the forwarding of a bridge, so it holds no routed peers"))
	}
	if err := r.Routed.Validate(); err != nil {
		return fail(err)
	}
	if r.Routed.Closed() && s.Conntrack == nil {
		return fail(errors.New("this program can't cut the tracked connections of a bridge, so it holds no restricted routed peers and no deny rules"))
	}
	want := *r.Routed
	want.Rules = slices.Clone(want.Rules)
	cur, had := s.routed[r.Bridge]
	if !had || !routedEqual(cur, want) {
		rt := maps.Clone(s.routed)
		if rt == nil {
			rt = map[string]Routed{}
		}
		rt[r.Bridge] = want
		// The table is made again only when what it is made of is not what it was (a rule that names a machine that has no port yet is no
		// rule); the setting is kept in any case, so that the rule is in force when the machine has its port.
		if !had || !planOf(cur, s.ports[r.Bridge]).equal(planOf(want, s.ports[r.Bridge])) {
			if err := s.NFT.Apply(ctx, s.scriptFor(s.bridges, s.tr, rt, s.ports)); err != nil {
				return fail(err)
			}
			if want.Closed() {
				s.markCutLocked(r.Bridge)
			}
		}
		s.routed = rt
		if err := s.persistLocked(); err != nil {
			return fail(fmt.Errorf("the rules are in force but the list could not be kept: %w", err))
		}
	}
	// What the new rules no longer let through is cut now, and again by the heal when this fails (the rules hold for new connections either way).
	s.cutLocked(ctx, r.Bridge)
	// The switch last. A bridge whose interface does not exist is a network that is not made yet: the answer says so, and the rules stay (they
	// route nothing without the switch).
	if err := s.setForwardingLocked(r.Bridge, true); err != nil {
		return fail(err)
	}
	return s.checkLocked(ctx, r.Bridge)
}

// routedEqual says whether two settings are the same: the same restriction and the same rules in the same order.
func routedEqual(a, b Routed) bool {
	return a.Only == b.Only && slices.EqualFunc(a.Rules, b.Rules, func(x, y PeerRule) bool {
		return x.ID == y.ID && x.Action == y.Action && x.From == y.From && x.To == y.To && x.Proto == y.Proto && slices.Equal(x.Ports, y.Ports)
	})
}

// markCutLocked records that the connections of the bridge are to be looked at again: its rules changed, or the addresses they stand for did.
func (s *Server) markCutLocked(bridge string) {
	if s.cutOwed == nil {
		s.cutOwed = map[string]bool{}
	}
	s.cutOwed[bridge] = true
}

// bridgePrefix is the subnet of a bridge's machines, from the ports it holds or, when it has none, its transparent way out.
func (s *Server) bridgePrefix(bridge string) (netip.Prefix, bool) {
	for _, p := range s.ports[bridge] {
		if a, err := netip.ParseAddr(p.Address); err == nil {
			return netip.PrefixFrom(a, 24).Masked(), true
		}
	}
	if t, ok := s.tr[bridge]; ok {
		if pre := t.Subnet(); pre.IsValid() {
			return pre, true
		}
	}
	return netip.Prefix{}, false
}

// cutLocked deletes the tracked connections of a bridge that its rules would not let through now, when the bridge's rules changed since it did
// (or when it failed). The connections to the gateway (the host's own addresses on the bridge) are not between machines and are not looked at.
// A failure is kept for the heal to try again: the rules hold for new connections whether or not it worked.
func (s *Server) cutLocked(ctx context.Context, bridge string) {
	if !s.cutOwed[bridge] {
		return
	}
	r, ok := s.routed[bridge]
	if !ok || !r.Closed() || s.Conntrack == nil {
		delete(s.cutOwed, bridge)
		return
	}
	prefix, ok := s.bridgePrefix(bridge)
	if !ok {
		delete(s.cutOwed, bridge) // no machine, nothing that could be open
		return
	}
	plan := planOf(r, s.ports[bridge])
	gw := prefix.Addr().Next()
	n, err := s.Conntrack.Cut(ctx, prefix, func(f Flow) bool { return f.Src == gw || f.Dst == gw || plan.Allows(f) })
	if err != nil {
		s.logger().Warn("cutting the connections that the rules of a routed network no longer let through failed; trying again", "bridge", bridge, "error", err)
		return
	}
	delete(s.cutOwed, bridge)
	if n > 0 {
		s.logger().Info("cut the connections that the rules of a routed network no longer let through", "bridge", bridge, "connections", n)
	}
}

// doStats answers the counters of a bridge's rules.
func (s *Server) doStats(ctx context.Context, r Request) Response {
	if !slices.Contains(s.bridges, r.Bridge) {
		return Response{Error: fmt.Sprintf("%s is not an isolated network of the program's (add it first)", r.Bridge)}
	}
	j, err := s.NFT.List(ctx)
	if err != nil {
		return Response{Error: err.Error()}
	}
	st, err := StatsOf(j, r.Bridge)
	if err != nil {
		return Response{Error: err.Error()}
	}
	st.CutPending = s.cutOwed[r.Bridge]
	return Response{OK: true, Stats: &st}
}

// doDenied answers the lists of what a bridge denied.
func (s *Server) doDenied(ctx context.Context, r Request) Response {
	if !slices.Contains(s.bridges, r.Bridge) {
		return Response{Error: fmt.Sprintf("%s is not an isolated network of the program's (add it first)", r.Bridge)}
	}
	j, err := s.NFT.List(ctx)
	if err != nil {
		return Response{Error: err.Error()}
	}
	d, err := DeniedOf(j, r.Bridge)
	if err != nil {
		return Response{Error: err.Error()}
	}
	return Response{OK: true, Denied: &d}
}

// unrouteLocked takes the routed peers of a bridge away: the switch first, then the rules.
func (s *Server) unrouteLocked(ctx context.Context, bridge string) Response {
	if _, ok := s.routed[bridge]; !ok && !s.forwarded[bridge] {
		return Response{OK: true}
	}
	if s.Forwarding != nil {
		if err := s.setForwardingLocked(bridge, false); err != nil && !errors.Is(err, ErrNoInterface) {
			return Response{Error: err.Error()}
		}
	}
	delete(s.forwarded, bridge)
	delete(s.cutOwed, bridge)
	if _, ok := s.routed[bridge]; ok {
		rt := maps.Clone(s.routed)
		delete(rt, bridge)
		if err := s.NFT.Apply(ctx, s.scriptFor(s.bridges, s.tr, rt, s.ports)); err != nil {
			return Response{Error: err.Error()}
		}
		s.routed = rt
		if err := s.persistLocked(); err != nil {
			return Response{Error: fmt.Sprintf("the rules are gone but the list could not be kept: %v", err)}
		}
	}
	return Response{OK: true}
}

// setForwardingLocked sets the forwarding switch of a bridge of ours that is routed (or that was, for off) and records that this program did.
func (s *Server) setForwardingLocked(bridge string, on bool) error {
	if !ValidBridge(bridge) || !slices.Contains(s.bridges, bridge) {
		return fmt.Errorf("%q is not an isolated network of the program's", bridge)
	}
	if err := s.Forwarding.Set(bridge, on); err != nil {
		if errors.Is(err, ErrNoInterface) {
			return fmt.Errorf("the interface %s does not exist (the network is made before its machines are routed): %w", bridge, err)
		}
		return fmt.Errorf("the forwarding of %s: %w", bridge, err)
	}
	if s.forwarded == nil {
		s.forwarded = map[string]bool{}
	}
	if on {
		s.forwarded[bridge] = true
	} else {
		delete(s.forwarded, bridge)
	}
	return nil
}

// forwardingOffLocked turns the forwarding of a routed bridge off where it is on (a bridge whose interface does not exist has none).
func (s *Server) forwardingOffLocked(bridge string) error {
	if s.Forwarding == nil {
		return nil
	}
	if _, ok := s.routed[bridge]; !ok && !s.forwarded[bridge] {
		return nil
	}
	on, err := s.Forwarding.Get(bridge)
	switch {
	case errors.Is(err, ErrNoInterface):
		return nil
	case err != nil:
		return fmt.Errorf("the forwarding of %s: %w", bridge, err)
	case !on:
		return nil
	}
	s.logger().Warn("turning the forwarding of a routed network off: its table is not what it should be", "bridge", bridge)
	if err := s.setForwardingLocked(bridge, false); err != nil && !errors.Is(err, ErrNoInterface) {
		return err
	}
	return nil
}

// ensureForwardingLocked is for a routed bridge whose interface should be there: its switch is on, or it is turned on now (Incus writes the same
// file when it sets the network up, and again whenever it is set up again), and the interface not being there is an error.
func (s *Server) ensureForwardingLocked(bridge string) error {
	if s.Forwarding == nil {
		return errors.New("this program can't switch the forwarding of a bridge")
	}
	on, err := s.Forwarding.Get(bridge)
	switch {
	case errors.Is(err, ErrNoInterface):
		return fmt.Errorf("the interface %s does not exist", bridge)
	case err != nil:
		return fmt.Errorf("the forwarding of %s: %w", bridge, err)
	case on:
		if s.forwarded == nil {
			s.forwarded = map[string]bool{}
		}
		s.forwarded[bridge] = true
		return nil
	}
	s.logger().Info("the forwarding of a routed network was off (the network was set up again); turning it on", "bridge", bridge)
	return s.setForwardingLocked(bridge, true)
}

// reconcileForwardingLocked makes the switch of every routed bridge whose interface exists what it should be: on when its table is what it should
// be, and off when it is not (a table that another tool removed or changed: nothing then says what may go between the machines, and the host
// does not route them until it does). It turns off that of a bridge that this program turned on and is not routed any more. A bridge that has no
// interface yet is left for the next event: it is a network that is being made or set up again.
func (s *Server) reconcileForwardingLocked(ctx context.Context) error {
	if s.Forwarding == nil {
		return nil
	}
	var errs []error
	listing, lerr := s.NFT.List(ctx)
	for b := range s.routed {
		if !slices.Contains(s.bridges, b) {
			continue
		}
		if lerr != nil || s.enforcedLocked(listing, b) != nil {
			if err := s.forwardingOffLocked(b); err != nil {
				errs = append(errs, err)
			}
			continue
		}
		if err := s.ensureForwardingLocked(b); err != nil && !errors.Is(err, ErrNoInterface) {
			// ensureForwardingLocked names a missing interface in words; a missing interface is not an error of this sweep
			if _, gerr := s.Forwarding.Get(b); !errors.Is(gerr, ErrNoInterface) {
				errs = append(errs, err)
			}
		}
	}
	for b := range s.forwarded {
		if _, ok := s.routed[b]; ok {
			continue
		}
		if err := s.setForwardingLocked(b, false); err != nil && !errors.Is(err, ErrNoInterface) {
			errs = append(errs, err)
		}
		delete(s.forwarded, b)
	}
	return errors.Join(errs...)
}
