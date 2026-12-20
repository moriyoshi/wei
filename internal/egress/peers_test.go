package egress_test

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	provapi "github.com/moriyoshi/wei/api"
	"github.com/moriyoshi/wei/internal/changelog"
	"github.com/moriyoshi/wei/internal/egress"
	"github.com/moriyoshi/wei/internal/egress/egresstest"
)

// peerHost is the engine's side of the rules between machines: it keeps what it was told, and fails when told to.
type peerHost struct {
	*egresstest.Host
	mu      sync.Mutex
	held    map[string]egress.PeerSend
	applied int
	fail    error
	marked  map[string]bool
	noNet   bool
	// what the "host" says of its counters and its list of what it denied (the tests of peers_denied_test.go set them)
	hits   map[string]uint64
	drops  uint64
	denied egress.DeniedRead
	reads  int
}

func newPeerHost(t *testing.T) *peerHost {
	return &peerHost{Host: egresstest.NewHost(t), held: map[string]egress.PeerSend{}, marked: map[string]bool{}}
}

func (h *peerHost) PeerApply(_ context.Context, env string, p egress.PeerSend) error {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.fail != nil {
		return h.fail
	}
	h.applied++
	h.held[env] = p
	h.marked[env] = p.Restricted
	return nil
}

func (h *peerHost) PeerStatus(_ context.Context, env string) (egress.PeerStatus, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	hits := map[string]uint64{"pr_hit": 1}
	for k, v := range h.hits {
		hits[k] = v
	}
	return egress.PeerStatus{Exists: !h.noNet, Marked: h.marked[env], Enforced: true, Hits: hits, Drops: provapi.PeerDrops{Packets: h.drops}}, nil
}

func (h *peerHost) PeerDenied(context.Context, string) (egress.DeniedRead, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.reads++
	return h.denied, nil
}

func (h *peerHost) setCounters(drops uint64, denied egress.DeniedRead, hits map[string]uint64) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.drops, h.denied, h.hits = drops, denied, hits
}

func (h *peerHost) heldOf(env string) egress.PeerSend {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.held[env]
}

type peerRig struct {
	t    *testing.T
	svc  *egress.Service
	host *peerHost
	cl   *changelog.Log
	dir  string
}

func newPeerRig(t *testing.T, dir string, host *peerHost) *peerRig {
	t.Helper()
	if dir == "" {
		dir = t.TempDir()
	}
	cl, err := changelog.Open(changelog.Options{Dir: dir})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(cl.Close)
	if host == nil {
		host = newPeerHost(t)
		host.AddRouted("shop", "web")
		host.AddRouted("shop", "db")
		host.AddRouted("shop", "cache")
	}
	svc, err := egress.New(egress.Options{Config: egress.Config{Enabled: true, Ask: true, PeerMaxRules: 3}, Host: host, Dir: dir, Changes: cl, ReconcileEvery: 20 * time.Millisecond,
		Authority: egresstest.NewAuthority(t, nil)})
	if err != nil {
		t.Fatal(err)
	}
	svc.Start(context.Background())
	t.Cleanup(svc.Close)
	return &peerRig{t: t, svc: svc, host: host, cl: cl, dir: dir}
}

func (r *peerRig) add(req provapi.PeerRuleRequest) (provapi.PeerRule, error) {
	return r.svc.AddPeerRule(context.Background(), "shop", req, "socket")
}

func allowWebDB(ports ...provapi.PeerPortRange) provapi.PeerRuleRequest {
	return provapi.PeerRuleRequest{From: "web", To: "db", Ports: ports}
}

func peerField(t *testing.T, err error) string {
	t.Helper()
	var fe *egress.FieldError
	if !errors.As(err, &fe) {
		t.Fatalf("not a field error: %v", err)
	}
	return fe.Field
}

func TestAPeerRuleIsSentToTheHostFirstAndKeptSecond(t *testing.T) {
	r := newPeerRig(t, "", nil)
	rule, err := r.add(allowWebDB(provapi.PeerPortRange{From: 5432}))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(rule.ID, "pr_") || len(rule.ID) != 11 || rule.Action != "allow" || rule.Proto != "tcp" || rule.Source != "person" || rule.By != "socket" || !rule.Inert {
		t.Errorf("%+v", rule)
	}
	held := r.host.heldOf("shop")
	if len(held.Rules) != 1 || held.Rules[0].ID != rule.ID || held.Restricted {
		t.Errorf("the host holds %+v", held)
	}
	// The same rule again is the rule that is there.
	again, err := r.add(allowWebDB(provapi.PeerPortRange{From: 5432}))
	if err != nil || again.ID != rule.ID || len(r.svc.PeerRules(context.Background(), "shop")) != 1 {
		t.Errorf("%+v %v", again, err)
	}
	// A host that refuses leaves no rule: not in the list, not in the file.
	r.host.fail = errors.New("nft: Operation not supported")
	_, err = r.add(provapi.PeerRuleRequest{From: "web", To: "cache"})
	var pe *egress.PeerApplyError
	if !errors.As(err, &pe) || !strings.Contains(err.Error(), "Operation not supported") {
		t.Fatalf("%v", err)
	}
	r.host.fail = nil
	if n := len(r.svc.PeerRules(context.Background(), "shop")); n != 1 {
		t.Errorf("a rule that the host refused is kept: %d rules", n)
	}
	b, _ := os.ReadFile(filepath.Join(r.dir, "egress.json"))
	if strings.Contains(string(b), "cache") {
		t.Errorf("the file has the rule that was refused: %s", b)
	}
	// Deleting: the host first, a rule that is gone is no error.
	r.host.fail = errors.New("no")
	if err := r.svc.DeletePeerRule(context.Background(), "shop", rule.ID, "socket"); err == nil {
		t.Error("deleted while the host refused")
	}
	r.host.fail = nil
	if len(r.svc.PeerRules(context.Background(), "shop")) != 1 {
		t.Error("the rule went although the host refused")
	}
	if err := r.svc.DeletePeerRule(context.Background(), "shop", rule.ID, "web"); err != nil {
		t.Fatal(err)
	}
	if err := r.svc.DeletePeerRule(context.Background(), "shop", rule.ID, "web"); err != nil {
		t.Errorf("a rule that is gone: %v", err)
	}
	if len(r.host.heldOf("shop").Rules) != 0 {
		t.Errorf("the host still holds %+v", r.host.heldOf("shop"))
	}
}

func TestAPeerRuleIsRefusedNamingTheFieldThatIsWrong(t *testing.T) {
	r := newPeerRig(t, "", nil)
	for name, tc := range map[string]struct {
		req   provapi.PeerRuleRequest
		field string
	}{
		"an unknown source":      {provapi.PeerRuleRequest{From: "nobody", To: "db"}, "from"},
		"an unknown destination": {provapi.PeerRuleRequest{From: "web", To: "10.0.0.1"}, "to"},
		"an address":             {provapi.PeerRuleRequest{From: "web", To: "db.shop.wei.internal"}, "to"},
		"the same machine":       {provapi.PeerRuleRequest{From: "web", To: "web"}, "to"},
		"ports of icmp":          {provapi.PeerRuleRequest{From: "web", To: "db", Proto: "icmp", Ports: []provapi.PeerPortRange{{From: 1}}}, "ports"},
		"ports of any":           {provapi.PeerRuleRequest{From: "web", To: "db", Proto: "any", Ports: []provapi.PeerPortRange{{From: 1}}}, "ports"},
		"too many ports":         {provapi.PeerRuleRequest{From: "web", To: "db", Ports: make([]provapi.PeerPortRange, 17)}, "ports"},
		"port 0":                 {provapi.PeerRuleRequest{From: "web", To: "db", Ports: []provapi.PeerPortRange{{From: 0}}}, "ports"},
		"a backwards range":      {provapi.PeerRuleRequest{From: "web", To: "db", Ports: []provapi.PeerPortRange{{From: 20, To: 10}}}, "ports"},
		"a protocol":             {provapi.PeerRuleRequest{From: "web", To: "db", Proto: "sctp"}, "proto"},
	} {
		_, err := r.add(tc.req)
		if err == nil || peerField(t, err) != tc.field {
			t.Errorf("%s: %v (wanted %q)", name, err, tc.field)
		}
	}
	// (the service tells the host the open policy of the environment once, by itself: what must not reach it is a rule)
	if got := r.host.heldOf("shop"); len(got.Rules) != 0 {
		t.Errorf("the host was told of a rule that was refused: %+v", got)
	}
	// * on both sides is a rule; * on one side too.
	for _, q := range []provapi.PeerRuleRequest{{From: "*", To: "*", Proto: "icmp"}, {From: "web", To: "*", Action: "deny"}} {
		if _, err := r.add(q); err != nil {
			t.Errorf("%+v: %v", q, err)
		}
	}
	// The cap.
	if _, err := r.add(provapi.PeerRuleRequest{From: "db", To: "*"}); err != nil {
		t.Fatal(err)
	}
	_, err := r.add(provapi.PeerRuleRequest{From: "cache", To: "*"})
	var re *egress.RefusedError
	if !errors.As(err, &re) || re.Code != "too_many_rules" {
		t.Errorf("the fourth rule: %v", err)
	}
}

func TestPeerRulesAreRefusedWhereThePeersAreNotRouted(t *testing.T) {
	h := newPeerHost(t)
	h.Add("alone", "m")
	h.AddTransparent("filtered", "m", "127.0.0.1", "127.0.0.2")
	r := newPeerRig(t, "", h)
	for _, env := range []string{"alone", "filtered", "nobody"} {
		_, err := r.svc.AddPeerRule(context.Background(), env, provapi.PeerRuleRequest{From: "*", To: "*"}, "socket")
		var re *egress.RefusedError
		if !errors.As(err, &re) || re.Code != provapi.CodePeerNetworkNotRouted || re.Field != "egress/peer_network" {
			t.Errorf("%s: %v", env, err)
		}
		if _, err := r.svc.SetPeerMode(context.Background(), env, "restricted", "socket"); !errors.As(err, &re) {
			t.Errorf("%s mode: %v", env, err)
		}
	}
	if st := r.svc.PeerPolicyOf(context.Background(), "filtered"); st.State != "not_routed" || len(st.Rules) != 0 || st.Mode != "open" {
		t.Errorf("%+v", st)
	}
}

func TestTheModeIsASwitchOfItsOwnAndAnAllowRuleIsInertUntilItIsRestricted(t *testing.T) {
	r := newPeerRig(t, "", nil)
	ctx := context.Background()
	rule, _ := r.add(allowWebDB(provapi.PeerPortRange{From: 5432}))
	if pol := r.svc.PeerPolicyOf(ctx, "shop"); pol.Mode != "open" || pol.ModeSource != "default" || pol.State != "enforced" || !pol.Rules[0].Inert {
		t.Errorf("%+v", pol)
	}
	pol, err := r.svc.SetPeerMode(ctx, "shop", "restricted", "web")
	if err != nil {
		t.Fatal(err)
	}
	if pol.Mode != "restricted" || pol.ModeSource != "person" || pol.Rules[0].Inert || pol.Rules[0].ID != rule.ID {
		t.Errorf("%+v", pol)
	}
	if h := r.host.heldOf("shop"); !h.Restricted || len(h.Rules) != 1 {
		t.Errorf("the host holds %+v", h)
	}
	// A host that refuses leaves the mode as it was.
	r.host.fail = errors.New("no")
	if _, err := r.svc.SetPeerMode(ctx, "shop", "open", "web"); err == nil {
		t.Error("opened while the host refused")
	}
	r.host.fail = nil
	if r.svc.PeerPolicyOf(ctx, "shop").Mode != "restricted" {
		t.Error("the mode changed although the host refused")
	}
	if _, err := r.svc.SetPeerMode(ctx, "shop", "sideways", "web"); peerField(t, err) != "mode" {
		t.Errorf("%v", err)
	}
	if _, err := r.svc.SetPeerMode(ctx, "shop", "open", "web"); err != nil {
		t.Fatal(err)
	}
	if r.host.heldOf("shop").Restricted {
		t.Error("the host is still restricted")
	}
}

func TestChangesToThePeerRulesAreInTheChangeLog(t *testing.T) {
	r := newPeerRig(t, "", nil)
	ctx := context.Background()
	rule, _ := r.add(provapi.PeerRuleRequest{From: "web", To: "db", Proto: "udp", Ports: []provapi.PeerPortRange{{From: 5432}, {From: 6000, To: 6010}}})
	r.svc.SetPeerMode(ctx, "shop", "restricted", "web")
	r.svc.DeletePeerRule(ctx, "shop", rule.ID, "socket")
	l, err := r.cl.List(changelog.Query{Environment: "shop", Kinds: []string{provapi.ChangePeerRule}, Limit: 50})
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	for i := len(l.Entries) - 1; i >= 0; i-- {
		e := l.Entries[i]
		got = append(got, e.Action+" "+e.By+" "+e.Subject)
	}
	want := []string{"add socket web -> udp://db:5432,6000-6010", "mode web restricted", "delete socket web -> udp://db:5432,6000-6010"}
	if strings.Join(got, "\n") != strings.Join(want, "\n") {
		t.Errorf("got\n%s\nwanted\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
}

func TestThePolicyIsSentAgainWhenTheDaemonStartsAndSurvivesARestart(t *testing.T) {
	r := newPeerRig(t, "", nil)
	ctx := context.Background()
	r.add(allowWebDB(provapi.PeerPortRange{From: 5432}))
	r.svc.SetPeerMode(ctx, "shop", "restricted", "web")
	r.svc.Close()
	// A new daemon over the same files, and a host that has lost what it held (a firewall program that lost its state): the service tells it again.
	h := newPeerHost(t)
	h.AddRouted("shop", "web")
	h.AddRouted("shop", "db")
	r2 := newPeerRig(t, r.dir, h)
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) && len(h.heldOf("shop").Rules) == 0 {
		time.Sleep(10 * time.Millisecond)
	}
	if got := h.heldOf("shop"); !got.Restricted || len(got.Rules) != 1 || got.Rules[0].From != "web" {
		t.Fatalf("after the restart the host holds %+v", got)
	}
	// The host that is behind is sent to again, and one that is in step is not told every few milliseconds.
	h.mu.Lock()
	n := h.applied
	h.mu.Unlock()
	time.Sleep(150 * time.Millisecond)
	h.mu.Lock()
	m := h.applied
	h.mu.Unlock()
	if m != n {
		t.Errorf("the host was told %d more times with nothing changed", m-n)
	}
	if p := r2.svc.PeerPolicyFor("shop"); !p.Restricted || len(p.Rules) != 1 {
		t.Errorf("%+v", p)
	}
}

func TestALostStoreComesBackRestrictedFromTheMarkOfTheNetwork(t *testing.T) {
	r := newPeerRig(t, "", nil)
	ctx := context.Background()
	r.add(allowWebDB(provapi.PeerPortRange{From: 5432}))
	r.svc.SetPeerMode(ctx, "shop", "restricted", "web")
	r.svc.Close()
	// The file is gone; the network's mark is not.
	if err := os.Remove(filepath.Join(r.dir, "egress.json")); err != nil {
		t.Fatal(err)
	}
	h := newPeerHost(t)
	h.AddRouted("shop", "web")
	h.AddRouted("shop", "db")
	h.marked["shop"] = true
	r2 := newPeerRig(t, r.dir, h)
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) && !h.heldOf("shop").Restricted {
		time.Sleep(10 * time.Millisecond)
	}
	pol := r2.svc.PeerPolicyOf(ctx, "shop")
	if pol.Mode != "restricted" || pol.ModeSource != "network_mark" || len(pol.Rules) != 0 {
		t.Errorf("a lost store did not come back restricted with nothing allowed: %+v", pol)
	}
	if !h.heldOf("shop").Restricted {
		t.Error("the host was told to open the environment")
	}
	// An environment with no mark and no store is open (the default).
	h.Host.AddRouted("other", "a")
	if pol := r2.svc.PeerPolicyOf(ctx, "other"); pol.Mode != "open" {
		t.Errorf("%+v", pol)
	}
}

func TestAnEnvironmentThatIsForgottenTakesItsPeerRulesWithIt(t *testing.T) {
	r := newPeerRig(t, "", nil)
	r.add(allowWebDB())
	r.svc.ForgetEnvironment("shop")
	if n := len(r.svc.PeerRules(context.Background(), "shop")); n != 0 {
		t.Errorf("%d rules after the environment went", n)
	}
	b, _ := os.ReadFile(filepath.Join(r.dir, "egress.json"))
	if strings.Contains(string(b), "pr_") {
		t.Errorf("the file keeps them: %s", b)
	}
}

func TestAFileThatHoldsARuleThatIsNotOneIsReadWithoutIt(t *testing.T) {
	dir := t.TempDir()
	bad := `{"version":1,"rules":[],"peers":{"shop":{"mode":"restricted","rules":[` +
		`{"id":"pr_00000001","action":"allow","from":"web","to":"db","proto":"tcp"},` +
		`{"id":"pr_0000000g","action":"allow","from":"web","to":"db","proto":"tcp"},` +
		`{"id":"pr_00000002","action":"allow","from":"web","to":"db\" counter accept #","proto":"tcp"},` +
		`{"id":"pr_00000003","action":"allow","from":"web","to":"db","proto":"tcp","ports":[{"from":70000}]}]}}}`
	if err := os.WriteFile(filepath.Join(dir, "egress.json"), []byte(bad), 0o600); err != nil {
		t.Fatal(err)
	}
	r := newPeerRig(t, dir, nil)
	pol := r.svc.PeerPolicyOf(context.Background(), "shop")
	if len(pol.Rules) != 1 || pol.Rules[0].ID != "pr_00000001" || pol.Mode != "restricted" {
		t.Errorf("%+v", pol)
	}
}

func TestAMachineThatIsGoneLeavesItsRulesWaiting(t *testing.T) {
	h := newPeerHost(t)
	h.AddRouted("shop", "web")
	h.AddRouted("shop", "db")
	r := newPeerRig(t, "", h)
	r.add(allowWebDB())
	// the machine db is destroyed: a new host that has only web
	r.svc.Close()
	h2 := newPeerHost(t)
	h2.AddRouted("shop", "web")
	r2 := newPeerRig(t, r.dir, h2)
	pol := r2.svc.PeerPolicyOf(context.Background(), "shop")
	if len(pol.Rules) != 1 || pol.Rules[0].Waiting != "db" {
		t.Errorf("%+v", pol.Rules)
	}
}

func TestThePolicyNoteSaysWhatOnlyRoutedPeersHold(t *testing.T) {
	r := newPeerRig(t, "", nil)
	if n := r.svc.PeerPolicyNote("shop"); n != "" {
		t.Errorf("%q", n)
	}
	r.add(allowWebDB())
	r.svc.SetPeerMode(context.Background(), "shop", "restricted", "web")
	if n := r.svc.PeerPolicyNote("shop"); !strings.Contains(n, "1 rule") || !strings.Contains(n, "restricted") {
		t.Errorf("%q", n)
	}
}
