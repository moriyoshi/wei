package egress_test

import (
	"context"
	"testing"
	"time"

	provapi "github.com/moriyoshi/wei/api"
	"github.com/moriyoshi/wei/internal/egress"
)

// What the host lists as denied is read, named by the machines the host's list gave (never by anything a guest said), counted from the host's counter,
// and written to the audit as one line for a sender, receiver, protocol, port and minute.
func TestWhatTheHostDeniedIsListedCountedAndAudited(t *testing.T) {
	r := newPeerRig(t, "", nil)
	ctx := context.Background()
	if _, err := r.svc.SetPeerMode(ctx, "shop", provapi.PeerModeRestricted, "socket"); err != nil {
		t.Fatal(err)
	}
	tuple := egress.DeniedSeen{From: "web", To: "db", Proto: "tcp", Port: 5433, Packets: 3, Expires: 590}
	r.host.setCounters(7, egress.DeniedRead{Entries: []egress.DeniedSeen{tuple}}, nil)
	waitFor(t, "the list is read", func() bool { return len(r.svc.PeerDenied(ctx, "shop").Entries) == 1 })
	d := r.svc.PeerDenied(ctx, "shop")
	e := d.Entries[0]
	if e.From != "web" || e.To != "db" || e.Proto != "tcp" || e.Port != 5433 || e.Count != 3 || d.Dropped != 7 || d.Full || d.Environment != "shop" {
		t.Errorf("%+v", d)
	}
	if !e.Last.After(e.First.Add(-time.Second)) || time.Since(e.Last) > time.Minute {
		t.Errorf("first %v last %v", e.First, e.Last)
	}
	// the host's counter grows: the count follows, and the audit has the growth as one line
	tuple.Packets = 10
	r.host.setCounters(14, egress.DeniedRead{Entries: []egress.DeniedSeen{tuple}, Full: true}, nil)
	waitFor(t, "the count grows", func() bool {
		d := r.svc.PeerDenied(ctx, "shop")
		return len(d.Entries) == 1 && d.Entries[0].Count == 10
	})
	if d := r.svc.PeerDenied(ctx, "shop"); !d.Full {
		t.Errorf("a full list is not said: %+v", d)
	}
	var total int
	for _, l := range r.svc.Log("shop", time.Time{}, 100) {
		if l.Kind != egress.LogPeerDeny {
			continue
		}
		if l.Peer == nil || l.Peer.From != "web" || l.Peer.To != "db" || l.Port != 5433 || l.Proto != "tcp" {
			t.Errorf("%+v", l)
		}
		n := l.Count
		if n == 0 {
			n = 1
		}
		total += n
	}
	if total != 10 {
		t.Errorf("the audit counts %d, the host listed 10", total)
	}
	// a host whose counters started again (the table was made again): the new count, not a negative one
	tuple.Packets = 2
	r.host.setCounters(2, egress.DeniedRead{Entries: []egress.DeniedSeen{tuple}}, nil)
	waitFor(t, "a restarted counter", func() bool {
		d := r.svc.PeerDenied(ctx, "shop")
		return len(d.Entries) == 1 && d.Entries[0].Count == 12
	})
	// what the host forgot is not listed
	r.host.setCounters(2, egress.DeniedRead{}, nil)
	waitFor(t, "forgotten", func() bool { return len(r.svc.PeerDenied(ctx, "shop").Entries) == 0 })
}

// An environment that is open and has no deny rule has no list at all: the host is not asked.
func TestAnOpenEnvironmentHasNoListToRead(t *testing.T) {
	r := newPeerRig(t, "", nil)
	r.host.setCounters(5, egress.DeniedRead{Entries: []egress.DeniedSeen{{From: "web", To: "db", Proto: "tcp", Port: 1, Packets: 1}}}, nil)
	time.Sleep(200 * time.Millisecond)
	if d := r.svc.PeerDenied(context.Background(), "shop"); len(d.Entries) != 0 {
		t.Errorf("%+v", d)
	}
	r.host.mu.Lock()
	n := r.host.reads
	r.host.mu.Unlock()
	if n != 0 {
		t.Errorf("the host was asked %d times", n)
	}
}

// The counter of each rule moves the rule's last use, and nothing else does.
func TestARulesLastUseFollowsItsCounter(t *testing.T) {
	r := newPeerRig(t, "", nil)
	ctx := context.Background()
	rule, err := r.add(allowWebDB(provapi.PeerPortRange{From: 5432}))
	if err != nil {
		t.Fatal(err)
	}
	if got := r.svc.PeerRules(ctx, "shop")[0]; got.LastHit != nil || got.Hits != 0 {
		t.Errorf("%+v", got)
	}
	r.host.setCounters(0, egress.DeniedRead{}, map[string]uint64{rule.ID: 4})
	waitFor(t, "last hit", func() bool { r.svc.PeerPolicyOf(ctx, "shop"); return r.svc.PeerRules(ctx, "shop")[0].LastHit != nil })
	if got := r.svc.PeerRules(ctx, "shop")[0]; got.Hits != 4 {
		t.Errorf("%+v", got)
	}
}
