package egress

import (
	"context"
	"sort"
	"time"

	provapi "github.com/moriyoshi/wei/api"
)

// What the host denied between the machines of an environment, and when each rule last matched (.agents/docs/design/peer-rules.md, "How a denied connection
// looks"). The host's firewall lists a tuple of sender, receiver, protocol and port when a new connection is denied, in a list that fills itself, forgets
// after ten minutes and counts how often each was listed; this file reads it every few seconds (the reconcile) and when a person asks, names the two machines
// from the daemon's own table of their cards (never from anything a guest said), and writes a line of the audit for each tuple and minute. The daemon never
// parses a packet.

// DeniedSeen is a tuple the host listed as denied: the machines by name, the protocol and port, how many times the host has listed it (its counter,
// which starts again when the table is made again) and how many seconds are left of its time in the list.
type DeniedSeen struct {
	From, To, Proto string
	Port            int
	Packets         uint64
	Expires         int
}

// DeniedRead is what the host lists as denied for an environment.
type DeniedRead struct {
	Entries []DeniedSeen
	Full    bool
}

// deniedListTimeout is how long the host keeps a tuple in the list after it was last seen (isolate.DeniedTimeout).
const deniedListTimeout = 600

type hitTrack struct {
	hits uint64
	last time.Time
}

type deniedKey struct {
	from, to, proto string
	port            int
}

type deniedEntry struct {
	first, last time.Time
	packets     uint64 // the host's counter when it was last read
	count       uint64 // listed since the daemon first saw it
}

type deniedTrack struct {
	entries map[deniedKey]*deniedEntry
	full    bool
	// sig is what the counters said when the list was last read: a list is read again when they changed.
	sig uint64
	// read says that it was read once.
	read bool
}

// peerObserve notes when each rule's counter last grew: the host says how many packets a rule matched, and the daemon, looking every few seconds, when
// that last changed.
func (s *Service) peerObserve(env string, st PeerStatus) {
	if st.Hits == nil {
		return
	}
	now := s.now()
	s.peerSentMu.Lock()
	defer s.peerSentMu.Unlock()
	m := s.peerHits[env]
	if m == nil {
		m = map[string]*hitTrack{}
		s.peerHits[env] = m
	}
	for id, n := range st.Hits {
		t := m[id]
		switch {
		case t == nil:
			t = &hitTrack{hits: n}
			m[id] = t
			if n > 0 {
				t.last = now
			}
		case n > t.hits:
			t.hits, t.last = n, now
		case n < t.hits:
			t.hits = n // the table was made again: the count started over
		}
	}
	for id := range m {
		if _, ok := st.Hits[id]; !ok {
			delete(m, id)
		}
	}
}

func (s *Service) peerLastHit(env, id string) (time.Time, bool) {
	s.peerSentMu.Lock()
	defer s.peerSentMu.Unlock()
	if t := s.peerHits[env][id]; t != nil && !t.last.IsZero() {
		return t.last, true
	}
	return time.Time{}, false
}

// closedForDenied says whether the host's table for the environment has a list of what it denied at all: it is restricted or has a deny rule.
func (s *Service) closedForDenied(e *PeerEnv) bool {
	if e.restricted() {
		return true
	}
	for _, r := range s.sendOf(e).Rules {
		if r.Action == provapi.PeerActionDeny {
			return true
		}
	}
	return false
}

// denySig is what the counters that move when something is denied add up to: the packets the end of the rules dropped and what each deny rule matched.
func (s *Service) denySig(e *PeerEnv, st PeerStatus) uint64 {
	sig := st.Drops.Packets
	for _, r := range s.sendOf(e).Rules {
		if r.Action == provapi.PeerActionDeny {
			sig += st.Hits[r.ID]
		}
	}
	return sig
}

// readDeniedLocked reads the host's list when it may have changed (the counters moved, or it was never read; force: always) and records it. The caller holds
// peerMu.
func (s *Service) readDeniedLocked(ctx context.Context, env string, e *PeerEnv, st PeerStatus, onlyIfMoved bool) {
	h, ok := s.peerDeniedHost()
	if !ok || !s.closedForDenied(e) || !st.Exists || !st.Enforced {
		return
	}
	sig := s.denySig(e, st)
	s.peerSentMu.Lock()
	tr := s.peerSeen[env]
	skip := onlyIfMoved && tr != nil && tr.read && tr.sig == sig
	s.peerSentMu.Unlock()
	if skip {
		return
	}
	d, err := h.PeerDenied(ctx, env)
	if err != nil {
		return // the next look tries again; what was listed stays where it is
	}
	s.recordDenied(env, d, sig)
}

// recordDenied merges what the host listed into what the daemon has seen: a new tuple starts a count, a counter that grew adds its growth, and the growth
// of the last look is written to the audit as one line for the sender, receiver, protocol, port and minute.
func (s *Service) recordDenied(env string, d DeniedRead, sig uint64) {
	now := s.now()
	s.peerSentMu.Lock()
	tr := s.peerSeen[env]
	if tr == nil {
		tr = &deniedTrack{entries: map[deniedKey]*deniedEntry{}}
		s.peerSeen[env] = tr
	}
	tr.sig, tr.read, tr.full = sig, true, d.Full
	type line struct {
		k deniedKey
		n uint64
	}
	var lines []line
	live := map[deniedKey]bool{}
	for _, e := range d.Entries {
		k := deniedKey{e.From, e.To, e.Proto, e.Port}
		live[k] = true
		last := now.Add(-time.Duration(deniedListTimeout-e.Expires) * time.Second)
		if last.After(now) {
			last = now
		}
		x := tr.entries[k]
		if x == nil {
			x = &deniedEntry{first: last}
			tr.entries[k] = x
		}
		delta := e.Packets
		if e.Packets >= x.packets {
			delta = e.Packets - x.packets
		}
		x.packets, x.last = e.Packets, last
		if delta > 0 {
			x.count += delta
			lines = append(lines, line{k, delta})
		}
	}
	// what the host does not list (it forgot it after the ten minutes, or the table was made again) is not listed here either
	for k := range tr.entries {
		if !live[k] {
			delete(tr.entries, k)
		}
	}
	s.peerSentMu.Unlock()
	for _, l := range lines {
		s.audit.aggregateN(Entry{Kind: LogPeerDeny, Env: env, Machine: l.k.from, Destination: l.k.to, Port: l.k.port, Proto: l.k.proto,
			Detail: "dropped between machines: the host's table says no (" + l.k.proto + ")"}, int(l.n))
	}
}

// PeerDenied is what the host denied between the machines of an environment lately, by the names of the machines.
func (s *Service) PeerDenied(ctx context.Context, env string) provapi.PeerDenied {
	s.peerMu.Lock()
	defer s.peerMu.Unlock()
	out := provapi.PeerDenied{Environment: provapi.Name(env), Entries: []provapi.PeerDeniedEntry{}}
	_, routed, err := s.peerMachines(ctx, env)
	h, ok := s.peerDeniedHost()
	if err != nil || !routed || !ok {
		return out
	}
	cur := s.policy.PeerEnvOf(env)
	st, err := h.PeerStatus(ctx, env)
	if err != nil {
		return out
	}
	s.peerObserve(env, st)
	out.Dropped = st.Drops.Packets
	s.readDeniedLocked(ctx, env, cur, st, false)
	s.peerSentMu.Lock()
	defer s.peerSentMu.Unlock()
	tr := s.peerSeen[env]
	if tr == nil {
		return out
	}
	out.Full = tr.full
	now := s.now()
	for k, x := range tr.entries {
		if now.Sub(x.last) > time.Duration(deniedListTimeout)*time.Second {
			continue
		}
		out.Entries = append(out.Entries, provapi.PeerDeniedEntry{From: k.from, To: k.to, Proto: k.proto, Port: k.port, Count: x.count, First: x.first, Last: x.last})
	}
	sort.Slice(out.Entries, func(i, j int) bool {
		a, b := out.Entries[i], out.Entries[j]
		switch {
		case !a.Last.Equal(b.Last):
			return a.Last.After(b.Last)
		case a.From != b.From:
			return a.From < b.From
		case a.To != b.To:
			return a.To < b.To
		}
		return a.Port < b.Port
	})
	return out
}

func (s *Service) peerDeniedHost() (PeerDeniedHost, bool) {
	if s.o.Host == nil {
		return nil, false
	}
	h, ok := s.o.Host.(PeerDeniedHost)
	return h, ok
}
