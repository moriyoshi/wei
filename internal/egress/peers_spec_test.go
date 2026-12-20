package egress_test

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	provapi "github.com/moriyoshi/wei/api"
	"github.com/moriyoshi/wei/internal/changelog"
	"github.com/moriyoshi/wei/internal/egress"
	"github.com/moriyoshi/wei/internal/egress/egresstest"
)

func specRig(t *testing.T, specRules string) *peerRig {
	t.Helper()
	dir := t.TempDir()
	cl, err := changelog.Open(changelog.Options{Dir: dir})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(cl.Close)
	host := newPeerHost(t)
	host.AddRouted("shop", "web")
	host.AddRouted("shop", "db")
	host.AddRouted("shop", "cache")
	svc, err := egress.New(egress.Options{Config: egress.Config{Enabled: true, Ask: true, PeerMaxRules: 5, SpecRules: specRules}, Host: host, Dir: dir, Changes: cl,
		ReconcileEvery: 20 * time.Millisecond, Authority: egresstest.NewAuthority(t, nil)})
	if err != nil {
		t.Fatal(err)
	}
	svc.Start(context.Background())
	t.Cleanup(svc.Close)
	return &peerRig{t: t, svc: svc, host: host, cl: cl, dir: dir}
}

func spec(deny bool, rules map[string][]provapi.PeerRuleRequest) egress.PeerSpec {
	return egress.PeerSpec{Deny: deny, Machines: []string{"web", "db", "cache"}, Rules: rules}
}

var (
	specAllow = provapi.PeerRuleRequest{From: "web", To: "db", Ports: []provapi.PeerPortRange{{From: 5432}}}
	specDeny  = provapi.PeerRuleRequest{Action: "deny", From: "cache", To: "*"}
)

func TestAVagrantfilesPeerRulesAreInForceWhenSpecRulesHonors(t *testing.T) {
	r := specRig(t, egress.SpecHonor)
	if errs := r.svc.SyncPeerSpec(context.Background(), "shop", spec(true, map[string][]provapi.PeerRuleRequest{"web": {specAllow}, "cache": {specDeny}})); len(errs) != 0 {
		t.Fatal(errs)
	}
	held := r.host.heldOf("shop")
	if !held.Restricted || len(held.Rules) != 2 {
		t.Fatalf("the host holds %+v", held)
	}
	pol := r.svc.PeerPolicyOf(context.Background(), "shop")
	if pol.Mode != provapi.PeerModeRestricted || pol.ModeSource != provapi.PeerModeByVagrantfile {
		t.Errorf("%s from %s", pol.Mode, pol.ModeSource)
	}
	var sawAllow bool
	for _, x := range pol.Rules {
		if x.Source != provapi.PeerSourceVagrantfile || x.DeclaredBy == "" || x.By != "vagrantfile" || x.Held != "" {
			t.Errorf("%+v", x)
		}
		if x.Action == "allow" && x.DeclaredBy == "web" {
			sawAllow = true
		}
	}
	if !sawAllow {
		t.Errorf("%+v", pol.Rules)
	}
	// the same Vagrantfile again: the ids stay, and nothing is sent or written
	before := r.host.applied
	ids := ruleIDs(pol.Rules)
	if errs := r.svc.SyncPeerSpec(context.Background(), "shop", spec(true, map[string][]provapi.PeerRuleRequest{"web": {specAllow}, "cache": {specDeny}})); len(errs) != 0 {
		t.Fatal(errs)
	}
	if got := ruleIDs(r.svc.PeerPolicyOf(context.Background(), "shop").Rules); got != ids {
		t.Errorf("the ids changed: %s then %s", ids, got)
	}
	if r.host.applied != before {
		t.Errorf("the host was told again for a Vagrantfile that did not change")
	}
}

func ruleIDs(rs []provapi.PeerRule) string {
	var ids []string
	for _, r := range rs {
		ids = append(ids, r.ID)
	}
	return strings.Join(ids, ",")
}

func TestUnderProposeTheAllowRulesWaitAndTheDenyRulesAndTheDefaultHold(t *testing.T) {
	for _, mode := range []string{egress.SpecPropose, egress.SpecIgnore} {
		r := specRig(t, mode)
		if errs := r.svc.SyncPeerSpec(context.Background(), "shop", spec(true, map[string][]provapi.PeerRuleRequest{"web": {specAllow}, "cache": {specDeny}})); len(errs) != 0 {
			t.Fatal(errs)
		}
		held := r.host.heldOf("shop")
		if !held.Restricted || len(held.Rules) != 1 || held.Rules[0].Action != provapi.PeerActionDeny {
			t.Fatalf("%s: the host holds %+v", mode, held)
		}
		var note string
		for _, x := range r.svc.PeerPolicyOf(context.Background(), "shop").Rules {
			if x.Action == "allow" {
				note = x.Held
			}
		}
		if !strings.HasPrefix(note, map[string]string{egress.SpecPropose: "proposed", egress.SpecIgnore: "ignored"}[mode]) {
			t.Errorf("%s: held says %q", mode, note)
		}
	}
	// Adopt (propose): the allow rule is the person's, in force, and not the Vagrantfile's any more
	r := specRig(t, egress.SpecPropose)
	r.svc.SyncPeerSpec(context.Background(), "shop", spec(true, map[string][]provapi.PeerRuleRequest{"web": {specAllow}, "cache": {specDeny}}))
	n, err := r.svc.AdoptPeerRules(context.Background(), "shop", "web")
	if err != nil || n != 1 {
		t.Fatalf("%d %v", n, err)
	}
	held := r.host.heldOf("shop")
	if len(held.Rules) != 2 {
		t.Errorf("the host holds %+v", held)
	}
	for _, x := range r.svc.PeerRules(context.Background(), "shop") {
		if x.Action == "allow" && (x.Source != provapi.PeerSourcePerson || x.DeclaredBy != "") {
			t.Errorf("%+v", x)
		}
		if x.Action == "deny" && x.Source != provapi.PeerSourceVagrantfile {
			t.Errorf("the deny rule is still the Vagrantfile's: %+v", x)
		}
	}
	// the Vagrantfile syncs again without the rule: the person's stays
	r.svc.SyncPeerSpec(context.Background(), "shop", spec(true, map[string][]provapi.PeerRuleRequest{"cache": {specDeny}}))
	if got := len(r.host.heldOf("shop").Rules); got != 2 {
		t.Errorf("adopted rule gone with the Vagrantfile: %d", got)
	}
	if n, _ := r.svc.AdoptPeerRules(context.Background(), "shop", "web"); n != 0 {
		t.Errorf("adopted twice: %d", n)
	}
}

func TestARuleOfTheVagrantfileIsNotRemovedAndItsDefaultIsNotOpenedHere(t *testing.T) {
	r := specRig(t, egress.SpecHonor)
	r.svc.SyncPeerSpec(context.Background(), "shop", spec(true, map[string][]provapi.PeerRuleRequest{"web": {specAllow}}))
	id := r.svc.PeerRules(context.Background(), "shop")[0].ID
	var ref *egress.RefusedError
	if err := r.svc.DeletePeerRule(context.Background(), "shop", id, "socket"); !errors.As(err, &ref) || ref.Code != egress.CodeRuleFromSpec {
		t.Errorf("%v", err)
	}
	if _, err := r.svc.SetPeerMode(context.Background(), "shop", provapi.PeerModeOpen, "socket"); !errors.As(err, &ref) || ref.Code != provapi.CodeModeFromVagrantfile {
		t.Errorf("%v", err)
	}
	// the person may restrict (it already is) and may add a rule beside the Vagrantfile's
	if _, err := r.add(provapi.PeerRuleRequest{From: "web", To: "cache"}); err != nil {
		t.Error(err)
	}
	// the Vagrantfile drops peer_default and its rule: the environment is open again and the rule is gone
	r.svc.SyncPeerSpec(context.Background(), "shop", spec(false, nil))
	held := r.host.heldOf("shop")
	if held.Restricted || len(held.Rules) != 1 {
		t.Errorf("the host holds %+v", held)
	}
	// ... and the person who restricted by hand keeps it so
	if _, err := r.svc.SetPeerMode(context.Background(), "shop", provapi.PeerModeRestricted, "socket"); err != nil {
		t.Fatal(err)
	}
	r.svc.SyncPeerSpec(context.Background(), "shop", spec(true, nil))
	r.svc.SyncPeerSpec(context.Background(), "shop", spec(false, nil))
	if !r.host.heldOf("shop").Restricted {
		t.Error("the Vagrantfile opened what a person closed")
	}
}

func TestTheVagrantfilesRulesAreCheckedAndTheBadOnesAreLeftOut(t *testing.T) {
	r := specRig(t, egress.SpecHonor)
	bad := provapi.PeerRuleRequest{From: "web", To: "nobody"}
	errs := r.svc.SyncPeerSpec(context.Background(), "shop", spec(true, map[string][]provapi.PeerRuleRequest{"web": {specAllow, bad}}))
	if len(errs) != 1 || !strings.Contains(errs[0].Error(), "nobody") {
		t.Fatalf("%v", errs)
	}
	if got := len(r.host.heldOf("shop").Rules); got != 1 {
		t.Errorf("the host holds %d rules", got)
	}
	// over the cap: the rest is left out, said
	var many []provapi.PeerRuleRequest
	for i := 1; i <= 7; i++ {
		many = append(many, provapi.PeerRuleRequest{From: "web", To: "db", Ports: []provapi.PeerPortRange{{From: 1000 + i}}})
	}
	errs = r.svc.SyncPeerSpec(context.Background(), "shop", spec(true, map[string][]provapi.PeerRuleRequest{"web": many}))
	if len(errs) == 0 || !strings.Contains(errs[len(errs)-1].Error(), "max_rules") {
		t.Errorf("%v", errs)
	}
}

func TestTheVagrantfilesPeerRulesAreInTheChangeLogAndSurviveARestart(t *testing.T) {
	r := specRig(t, egress.SpecPropose)
	r.svc.SyncPeerSpec(context.Background(), "shop", spec(true, map[string][]provapi.PeerRuleRequest{"web": {specAllow}}))
	l, err := r.cl.List(changelog.Query{Environment: "shop", Kinds: []string{provapi.ChangePeerRule}, Limit: 50})
	if err != nil {
		t.Fatal(err)
	}
	var seen []string
	for _, e := range l.Entries {
		seen = append(seen, e.Action+" "+e.By+" "+e.Subject+" "+e.Detail)
	}
	joined := strings.Join(seen, "\n")
	for _, want := range []string{"sync_add vagrantfile web -> db:5432", "proposed", "mode vagrantfile restricted"} {
		if !strings.Contains(joined, want) {
			t.Errorf("no %q in\n%s", want, joined)
		}
	}
	r2 := newPeerRig(t, r.dir, nil)
	if pol := r2.svc.PeerPolicyOf(context.Background(), "shop"); len(pol.Rules) != 1 || pol.ModeSource != provapi.PeerModeByVagrantfile {
		t.Errorf("after a restart: %+v", pol)
	}
}
