package egress_test

import (
	"context"
	"errors"
	"fmt"
	"net"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	provapi "github.com/moriyoshi/wei/api"
	agentapi "github.com/moriyoshi/wei/internal/agent/api"
	"github.com/moriyoshi/wei/internal/agent/host"
	"github.com/moriyoshi/wei/internal/agent/mux"
	"github.com/moriyoshi/wei/internal/egress"
	"github.com/moriyoshi/wei/internal/egress/egresstest"
)

// rhost is a Host that also keeps resolvers: every machine has an agent that remembers what it was told, and says what a real one says of it.
type rhost struct {
	*egresstest.Host
	mu     sync.Mutex
	ms     []egress.ResolverMachine
	agents map[string]*ragent
	calls  []string
}

type ragent struct {
	cfg     *agentapi.ResolverConfig
	sets    int
	old     bool
	unsup   bool
	outward uint64
	// the agent's counts of displacements and of the PTR questions it answered
	displaced, ptr uint64
	state          string // what the agent says when it has one ("": ok)
	// noAttach is why the control session can't be opened ("": it can); guest is the agent's end of the one that is open.
	noAttach string
	guest    *mux.Session
	attaches int
}

func newRHost(t *testing.T) *rhost {
	return &rhost{Host: egresstest.NewHost(t), agents: map[string]*ragent{}}
}

func (h *rhost) agent(env, name string) *ragent {
	k := env + "/" + name
	if h.agents[k] == nil {
		h.agents[k] = &ragent{}
	}
	return h.agents[k]
}

func (h *rhost) set(ms ...egress.ResolverMachine) {
	h.mu.Lock()
	h.ms = ms
	h.mu.Unlock()
}

func (h *rhost) ResolverMachines(context.Context) ([]egress.ResolverMachine, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	return slices.Clone(h.ms), nil
}

func (h *rhost) status(a *ragent) *agentapi.ResolverStatus {
	if a.cfg == nil {
		return &agentapi.ResolverStatus{State: agentapi.ResolverStateOff}
	}
	st := &agentapi.ResolverStatus{State: agentapi.ResolverStateOK, Verified: true, Listen: "127.0.0.57:53", Mode: a.cfg.Mode, Generation: a.cfg.Generation,
		Records: len(a.cfg.Records), Pointed: agentapi.ResolverPointedFile}
	if a.state != "" {
		st.State = a.state
		st.Problem = "port 53 is taken"
	}
	st.Counters.Outward = a.outward
	st.Counters.Displaced, st.Counters.PTRAnswered = a.displaced, a.ptr
	if a.displaced > 0 {
		st.Warnings = []string{"something else changed /etc/resolv.conf at 10:00:00Z and the agent wrote it again"}
	}
	return st
}

func (h *rhost) ResolverSet(_ context.Context, env, name string, cfg agentapi.ResolverConfig) (*agentapi.ResolverStatus, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	a := h.agent(env, name)
	h.calls = append(h.calls, "set "+env+"/"+name)
	if a.old {
		return nil, fmt.Errorf("%w: no resolver/1", host.ErrAgentTooOld)
	}
	if a.unsup {
		return nil, fmt.Errorf("%w: windows", host.ErrResolverUnsupported)
	}
	if err := cfg.Validate(); err != nil {
		return nil, err
	}
	a.cfg = &cfg
	a.sets++
	return h.status(a), nil
}

func (h *rhost) ResolverStatus(_ context.Context, env, name string) (*agentapi.ResolverStatus, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	a := h.agent(env, name)
	h.calls = append(h.calls, "status "+env+"/"+name)
	if a.old {
		return nil, fmt.Errorf("%w: no resolver/1", host.ErrAgentTooOld)
	}
	return h.status(a), nil
}

func (h *rhost) ResolverRemove(_ context.Context, env, name string) error {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.calls = append(h.calls, "remove "+env+"/"+name)
	h.agent(env, name).cfg = nil
	return nil
}

// ResolverAttach is the control session of the machine's resolver: a pipe whose far end is the agent's (a mux client that the test asks questions on).
func (h *rhost) ResolverAttach(ctx context.Context, env, name string) (*mux.Session, error) {
	h.mu.Lock()
	a := h.agent(env, name)
	h.calls = append(h.calls, "attach "+env+"/"+name)
	if a.noAttach != "" {
		why := a.noAttach
		h.mu.Unlock()
		return nil, errors.New(why)
	}
	if a.old {
		h.mu.Unlock()
		return nil, fmt.Errorf("%w: no resolver/1", host.ErrAgentTooOld)
	}
	h.mu.Unlock()
	c, srv := net.Pipe()
	go func() {
		cli, err := mux.Client(c, c, c, mux.Config{Agent: "test-agent"})
		if err != nil {
			return
		}
		h.mu.Lock()
		a.guest = cli
		a.attaches++
		h.mu.Unlock()
	}()
	return mux.Server(srv, srv, srv, mux.Config{Agent: "wei", MaxStreams: 32})
}

// guestEnd is the agent's end of the control session that is open (nil: none).
func (h *rhost) guestEnd(env, name string) *mux.Session {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.agent(env, name).guest
}

func (h *rhost) cfgOf(env, name string) (agentapi.ResolverConfig, int) {
	h.mu.Lock()
	defer h.mu.Unlock()
	a := h.agent(env, name)
	if a.cfg == nil {
		return agentapi.ResolverConfig{}, a.sets
	}
	return *a.cfg, a.sets
}

func (h *rhost) count(prefix string) int {
	h.mu.Lock()
	defer h.mu.Unlock()
	n := 0
	for _, c := range h.calls {
		if len(c) >= len(prefix) && c[:len(prefix)] == prefix {
			n++
		}
	}
	return n
}

func rm(env, name string, iso provapi.Isolation, via provapi.EgressVia, addr string) egress.ResolverMachine {
	return egress.ResolverMachine{Env: env, Machine: name, ID: env + name + "1", Running: true, Isolation: iso, Via: via, Hostname: name, Address: addr}
}

func newRService(t *testing.T, h *rhost, auth egress.Authority) *egress.Service {
	t.Helper()
	svc, err := egress.New(egress.Options{Config: egress.Config{Enabled: true, Ask: true}, Host: h, Dir: t.TempDir(), ReconcileEvery: 30 * time.Millisecond,
		ResolverEvery: 10 * time.Millisecond, ResolverRefresh: 80 * time.Millisecond, GrantsTTL: 10 * time.Millisecond, Authority: auth})
	if err != nil {
		t.Fatal(err)
	}
	svc.Start(context.Background())
	t.Cleanup(svc.Close)
	return svc
}

func eventually(t *testing.T, what string, ok func() bool) {
	t.Helper()
	for end := time.Now().Add(5 * time.Second); time.Now().Before(end); time.Sleep(10 * time.Millisecond) {
		if ok() {
			return
		}
	}
	t.Fatalf("never: %s", what)
}

func recordOf(cfg agentapi.ResolverConfig, name string) *agentapi.ResolverRecord {
	for i := range cfg.Records {
		if cfg.Records[i].Name == name {
			return &cfg.Records[i]
		}
	}
	return nil
}

// An isolated machine is given the records of its peers, in mode "all" with search, and a machine that is not isolated the records of the machines
// that are not isolated, in mode "zone" (the two networks do not see each other); an alone machine knows only what it is told about itself: nothing.
func TestEveryMachineIsGivenTheRecordsOfThePeersItReaches(t *testing.T) {
	h := newRHost(t)
	h.set(
		rm("e", "web", provapi.IsolationPeers, provapi.EgressNone, "10.7.0.2"),
		rm("e", "db", provapi.IsolationPeers, provapi.EgressProxy, "10.7.0.3"),
		rm("e", "solo", provapi.IsolationAlone, provapi.EgressNone, ""),
		rm("e", "plain", provapi.IsolationNone, "", "10.9.0.5"),
		rm("e", "plain2", "", "", "10.9.0.6"),
		rm("f", "web", provapi.IsolationPeers, provapi.EgressNone, "10.8.0.2"),
	)
	newRService(t, h, nil)
	eventually(t, "every machine set", func() bool {
		for _, n := range [][2]string{{"e", "web"}, {"e", "db"}, {"e", "solo"}, {"e", "plain"}, {"e", "plain2"}, {"f", "web"}} {
			if _, sets := h.cfgOf(n[0], n[1]); sets == 0 {
				return false
			}
		}
		return true
	})
	web, _ := h.cfgOf("e", "web")
	if web.Mode != agentapi.ResolverModeAll || !web.Search || web.Outward != agentapi.ResolverOutwardNone || web.Zone != "e.wei.internal" || web.Listen != agentapi.ResolverListenDefault {
		t.Errorf("web: %+v", web)
	}
	if r := recordOf(web, "db.e.wei.internal"); r == nil || !slices.Equal(r.Addrs, []string{"10.7.0.3"}) || !r.Subtree || !slices.Equal(r.Hosts, []string{"db"}) {
		t.Errorf("web has no good record of db: %+v", web.Records)
	}
	if recordOf(web, "plain.e.wei.internal") != nil || recordOf(web, "solo.e.wei.internal") != nil {
		t.Errorf("an isolated machine was told of machines it can't reach: %+v", web.Records)
	}
	if recordOf(web, "web.e.wei.internal") == nil {
		t.Errorf("a machine is not told its own name: %+v", web.Records)
	}
	db, _ := h.cfgOf("e", "db")
	if db.Outward != agentapi.ResolverOutwardProxy {
		t.Errorf("db's outward: %q", db.Outward)
	}
	plain, _ := h.cfgOf("e", "plain")
	if plain.Mode != agentapi.ResolverModeZone || plain.Search || plain.Outward != "" || recordOf(plain, "plain2.e.wei.internal") == nil || recordOf(plain, "web.e.wei.internal") != nil {
		t.Errorf("plain: %+v", plain)
	}
	if solo, _ := h.cfgOf("e", "solo"); len(solo.Records) != 0 || solo.Mode != agentapi.ResolverModeAll {
		t.Errorf("solo: %+v", solo)
	}
	// Another environment's records stay in it.
	if f, _ := h.cfgOf("f", "web"); len(f.Records) != 1 || f.Records[0].Name != "web.f.wei.internal" {
		t.Errorf("f: %+v", f.Records)
	}
}

// Every question to an agent is a command run in the machine through Incus, so a machine whose resolver is well is asked less often than one
// that is not: 20 idle machines were 1.3 commands a second and 5% of a processor of incusd (idle_metrics_sampler). Fails if both are asked alike.
func TestAResolverThatIsWellIsAskedLessOftenThanOneThatIsNot(t *testing.T) {
	h := newRHost(t)
	h.set(rm("e", "well", provapi.IsolationPeers, provapi.EgressNone, "10.7.0.2"), rm("e", "sick", provapi.IsolationPeers, provapi.EgressNone, "10.7.0.3"))
	h.agent("e", "sick").state = agentapi.ResolverStateDown
	newRService(t, h, nil)
	eventually(t, "both set", func() bool {
		_, a := h.cfgOf("e", "well")
		_, b := h.cfgOf("e", "sick")
		return a > 0 && b > 0
	})
	time.Sleep(1500 * time.Millisecond)
	well, sick := h.count("status e/well"), h.count("status e/sick")
	if sick < 3*well || well == 0 {
		t.Errorf("asked %d times while well and %d while not (refresh 80 ms, 4 times that while well)", well, sick)
	}
}

// What did not change is not sent again; what did is, with a generation that grows; a machine that is not running has nothing sent.
func TestARecordChangeIsPushedOnceAndNothingElseIs(t *testing.T) {
	h := newRHost(t)
	web := rm("e", "web", provapi.IsolationPeers, provapi.EgressNone, "10.7.0.2")
	db := rm("e", "db", provapi.IsolationPeers, provapi.EgressNone, "")
	db.Running = false
	h.set(web, db)
	svc := newRService(t, h, nil)
	eventually(t, "web set", func() bool { _, n := h.cfgOf("e", "web"); return n == 1 })
	time.Sleep(700 * time.Millisecond) // several refreshes (a machine that is well is asked every fourth: 320 ms here)
	if _, n := h.cfgOf("e", "web"); n != 1 {
		t.Errorf("an unchanged configuration was set %d times", n)
	}
	if h.count("status e/web") == 0 {
		t.Errorf("the machine's resolver was never asked how it is")
	}
	if c, n := h.cfgOf("e", "db"); n != 0 || c.Zone != "" {
		t.Errorf("a stopped machine was set: %+v", c)
	}
	if v, ok := svc.MachineEgress("e", "db"); !ok || v.Resolver == nil || v.Resolver.State != provapi.ResolverStopped {
		t.Errorf("db's view: %+v %v", v.Resolver, ok)
	}
	first, _ := h.cfgOf("e", "web")
	// db starts and has an address.
	db.Running, db.Address = true, "10.7.0.3"
	h.set(web, db)
	eventually(t, "web is told of db", func() bool { c, _ := h.cfgOf("e", "web"); return recordOf(c, "db.e.wei.internal") != nil })
	second, n := h.cfgOf("e", "web")
	if n != 2 || second.Generation <= first.Generation {
		t.Errorf("sets %d, generations %d then %d", n, first.Generation, second.Generation)
	}
}

// The agent that lost its resolver (state off, or another generation) is set again; the state shown follows the agent's.
func TestAnAgentThatLostItsResolverIsSetAgain(t *testing.T) {
	h := newRHost(t)
	h.set(rm("e", "web", provapi.IsolationPeers, provapi.EgressNone, "10.7.0.2"))
	svc := newRService(t, h, nil)
	eventually(t, "set", func() bool { _, n := h.cfgOf("e", "web"); return n == 1 })
	eventually(t, "ok", func() bool {
		v, _ := svc.MachineEgress("e", "web")
		return v.Resolver != nil && v.Resolver.State == provapi.ResolverOK
	})
	h.mu.Lock()
	h.agent("e", "web").cfg = nil // the agent was replaced by one that has nothing
	h.mu.Unlock()
	eventually(t, "set again", func() bool { _, n := h.cfgOf("e", "web"); return n == 2 })
	h.mu.Lock()
	h.agent("e", "web").state = agentapi.ResolverStateDown
	h.mu.Unlock()
	eventually(t, "down shown", func() bool {
		v, _ := svc.MachineEgress("e", "web")
		return v.Resolver != nil && v.Resolver.State == provapi.ResolverDown && v.Resolver.Reason == "port 53 is taken"
	})
}

// An old agent, and one that can't (Windows), are not an error to the person: the state says so, and nothing is retried in a tight loop.
func TestAnAgentWithoutAResolverIsShownAsSuch(t *testing.T) {
	h := newRHost(t)
	h.agent("e", "old").old = true
	h.agent("e", "win").unsup = true
	h.set(rm("e", "old", provapi.IsolationPeers, provapi.EgressNone, "10.7.0.2"), rm("e", "win", provapi.IsolationNone, "", "10.9.0.2"))
	svc := newRService(t, h, nil)
	for _, n := range []string{"old", "win"} {
		eventually(t, n, func() bool {
			v, ok := svc.MachineEgress("e", n)
			return ok && v.Resolver != nil && v.Resolver.State == provapi.ResolverUnsupported && v.Resolver.Reason != ""
		})
	}
	time.Sleep(200 * time.Millisecond)
	if n := h.count("set e/old"); n > 5 {
		t.Errorf("an old agent was set %d times in a moment", n)
	}
}

// A machine on the transparent way out has the resolver too (phase 2): mode all, with the outward way "transparent" and the hold time, and it is not
// told to remove it.
func TestAMachineOnTheTransparentWayOutHasTheResolverToo(t *testing.T) {
	h := newRHost(t)
	h.set(rm("e", "web", provapi.IsolationPeers, provapi.EgressTransparent, "10.7.0.2"), rm("e", "db", provapi.IsolationPeers, provapi.EgressProxy, "10.7.0.3"))
	svc := newRService(t, h, nil)
	eventually(t, "set", func() bool { c, _ := h.cfgOf("e", "web"); return c.Zone != "" })
	web, _ := h.cfgOf("e", "web")
	if web.Mode != agentapi.ResolverModeAll || web.Outward != agentapi.ResolverOutwardTransparent || web.Hold <= 0 || web.Hold > agentapi.ResolverMaxHold {
		t.Errorf("web: %+v", web)
	}
	if recordOf(web, "db.e.wei.internal") == nil {
		t.Errorf("a transparent machine is told of its peers by its resolver: %+v", web.Records)
	}
	if db, _ := h.cfgOf("e", "db"); db.Outward != agentapi.ResolverOutwardProxy || db.Hold != web.Hold {
		t.Errorf("db: %+v", db)
	}
	// from transparent to none: the same resolver, with another way out
	h.set(rm("e", "web", provapi.IsolationPeers, provapi.EgressNone, "10.7.0.2"))
	eventually(t, "none", func() bool { c, _ := h.cfgOf("e", "web"); return c.Outward == agentapi.ResolverOutwardNone })
	if n := h.count("remove e/web"); n != 0 {
		t.Errorf("removed %d times", n)
	}
	if v, _ := svc.MachineEgress("e", "web"); v.Resolver == nil || v.Resolver.State != provapi.ResolverOK {
		t.Errorf("view: %+v", v.Resolver)
	}
}

// The control session: the host attaches to every machine whose resolver takes every name; until it has, the machine's state is "away" (the names that
// are not the zone's get SERVFAIL), and it attaches again when the session ends or the agent was not there.
func TestTheHostAttachesTheControlSessionAndAttachesAgain(t *testing.T) {
	h := newRHost(t)
	h.agent("e", "web").noAttach = "the agent is starting"
	h.set(rm("e", "web", provapi.IsolationPeers, provapi.EgressProxy, "10.7.0.2"), rm("e", "plain", "", "", "10.9.0.5"))
	svc := newRService(t, h, nil)
	state := func() (string, string) {
		v, _ := svc.MachineEgress("e", "web")
		if v.Resolver == nil {
			return "", ""
		}
		return string(v.Resolver.State), v.Resolver.Reason
	}
	eventually(t, "away", func() bool { st, why := state(); return st == string(provapi.ResolverAway) && why != "" })
	h.mu.Lock()
	h.agent("e", "web").noAttach = ""
	h.mu.Unlock()
	eventually(t, "attached", func() bool { st, _ := state(); return st == string(provapi.ResolverOK) })
	if g := h.guestEnd("e", "web"); g == nil {
		t.Fatal("no session")
	}
	// A machine that is not isolated has no use for it: only the zone is answered.
	time.Sleep(100 * time.Millisecond)
	if n := h.count("attach e/plain"); n != 0 {
		t.Errorf("attached %d times to a machine with only a zone", n)
	}
	// The session ends (the agent restarted): away, and attached again.
	g := h.guestEnd("e", "web")
	_ = g.Close()
	eventually(t, "attached again", func() bool {
		h.mu.Lock()
		defer h.mu.Unlock()
		return h.agent("e", "web").guest != g && h.agent("e", "web").guest != nil
	})
	eventually(t, "ok again", func() bool { st, _ := state(); return st == string(provapi.ResolverOK) })
	// The machine is gone: the session goes with it.
	h.set()
	eventually(t, "closed", func() bool {
		select {
		case <-h.guestEnd("e", "web").Done():
			return true
		default:
			return false
		}
	})
	// A host that has no way to attach (an older agent) says so, and the names are the agent's SERVFAIL.
	h2 := newRHost(t)
	h2.agent("e", "old").old = true
	h2.set(rm("e", "old", provapi.IsolationPeers, provapi.EgressProxy, "10.7.0.2"))
	svc2 := newRService(t, h2, nil)
	eventually(t, "too old", func() bool {
		v, _ := svc2.MachineEgress("e", "old")
		return v.Resolver != nil && v.Resolver.State == provapi.ResolverUnsupported
	})
}

// A grant's alias is a record of its own (an exact name: a subdomain of an alias is no one's); an alias for a machine that can't be reached is not told to a machine that can't reach it.
func TestGrantsAreRecords(t *testing.T) {
	auth := egresstest.NewAuthority(t, nil)
	if _, _, err := auth.Ensure(context.Background(), "e"); err != nil {
		t.Fatal(err)
	}
	if _, err := auth.SetGrant(context.Background(), "e", "db", []string{"api", "admin.e.wei.internal"}, provapi.CertSourcePerson, "test"); err != nil {
		t.Fatal(err)
	}
	if _, err := auth.SetGrant(context.Background(), "e", "plain", []string{"files"}, provapi.CertSourcePerson, "test"); err != nil {
		t.Fatal(err)
	}
	h := newRHost(t)
	h.set(rm("e", "web", provapi.IsolationPeers, provapi.EgressNone, "10.7.0.2"), rm("e", "db", provapi.IsolationPeers, provapi.EgressNone, "10.7.0.3"),
		rm("e", "plain", "", "", "10.9.0.5"))
	newRService(t, h, auth)
	eventually(t, "alias", func() bool { c, _ := h.cfgOf("e", "web"); return recordOf(c, "api.e.wei.internal") != nil })
	web, _ := h.cfgOf("e", "web")
	if r := recordOf(web, "api.e.wei.internal"); !slices.Equal(r.Addrs, []string{"10.7.0.3"}) || r.Subtree {
		t.Errorf("alias: %+v", r)
	}
	if recordOf(web, "files.e.wei.internal") != nil {
		t.Errorf("web was told of a machine on the other network: %+v", web.Records)
	}
	if r := recordOf(web, "admin.e.wei.internal"); r == nil || !slices.Equal(r.Addrs, []string{"10.7.0.3"}) {
		t.Errorf("a full name: %+v", r)
	}
	eventually(t, "plain's alias", func() bool { c, _ := h.cfgOf("e", "plain"); return recordOf(c, "files.e.wei.internal") != nil })
}

// ResolverConfigFor is a function of what the host knows: it caps what it sends and drops what the agent would refuse.
func TestTheConfigurationNeverHoldsWhatTheAgentWouldRefuse(t *testing.T) {
	var all []egress.ResolverMachine
	self := rm("e", "m0", provapi.IsolationPeers, provapi.EgressNone, "10.7.0.1")
	all = append(all, self)
	for i := 1; i < 1200; i++ {
		all = append(all, rm("e", fmt.Sprintf("m%d", i), provapi.IsolationPeers, provapi.EgressNone, fmt.Sprintf("10.7.%d.%d", i/250, i%250+1)))
	}
	all = append(all, rm("e", "bad", provapi.IsolationPeers, provapi.EgressNone, "127.0.0.1"), rm("e", "Odd_Name", provapi.IsolationPeers, provapi.EgressNone, "10.8.0.1"))
	cfg := egress.ResolverConfigFor("e", self, all, nil)
	if err := cfg.Validate(); err != nil {
		t.Fatal(err)
	}
	if len(cfg.Records) != agentapi.MaxResolverRecords {
		t.Errorf("%d records", len(cfg.Records))
	}
	if recordOf(cfg, "bad.e.wei.internal") != nil {
		t.Errorf("a loopback address became a record")
	}
}

// Something in the machine rewrites the file that points its resolution at the agent: the agent says so in its counters and its warnings, and the
// host writes one line of the audit for what it learned since it last looked (and shows the counters).
func TestADisplacementTheAgentReportsIsOneLineOfTheAuditAndTheCountersShow(t *testing.T) {
	h := newRHost(t)
	h.set(rm("e", "web", provapi.IsolationPeers, provapi.EgressNone, "10.7.0.2"))
	svc := newRService(t, h, nil)
	eventually(t, "ok", func() bool {
		v, _ := svc.MachineEgress("e", "web")
		return v.Resolver != nil && v.Resolver.State == provapi.ResolverOK
	})
	attaches := func() (n int, last provapi.EgressLogEntry) {
		for _, e := range svc.Log("e", time.Time{}, 200) {
			if e.Kind == "attach" && strings.Contains(e.Detail, "wrote it again") {
				n++
				last = e
			}
		}
		return
	}
	if n, _ := attaches(); n != 0 {
		t.Fatalf("no displacement, a line: %d", n)
	}
	h.mu.Lock()
	h.agent("e", "web").displaced, h.agent("e", "web").ptr = 2, 5
	h.mu.Unlock()
	eventually(t, "a line", func() bool { n, _ := attaches(); return n == 1 })
	_, e := attaches()
	if e.Machine != "web" || !strings.Contains(e.Detail, "2 time(s)") || !strings.Contains(e.Detail, "/etc/resolv.conf") {
		t.Fatalf("%+v", e)
	}
	v, _ := svc.MachineEgress("e", "web")
	if c := v.Resolver.Counters; c == nil || c.Displaced != 2 || c.PTRAnswered != 5 {
		t.Fatalf("%+v", c)
	}
	// the same count again is no new line; a higher one is, for the difference
	time.Sleep(300 * time.Millisecond)
	if n, _ := attaches(); n != 1 {
		t.Fatalf("%d lines", n)
	}
	h.mu.Lock()
	h.agent("e", "web").displaced = 3
	h.mu.Unlock()
	eventually(t, "a second line", func() bool { n, _ := attaches(); return n == 2 })
	if _, e := attaches(); !strings.Contains(e.Detail, "1 time(s)") {
		t.Fatalf("%+v", e)
	}
}
