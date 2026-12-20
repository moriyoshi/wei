package incuscfg

import (
	"context"
	"errors"
	"sync"
	"testing"

	"github.com/moriyoshi/wei/api"
)

type specs struct {
	mu sync.Mutex
	m  map[string]api.EnvironmentSpec
}

func (s *specs) GetEnvironmentSpec(_ context.Context, env string) (api.EnvironmentSpec, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	sp, ok := s.m[env]
	if !ok {
		return api.EnvironmentSpec{}, errors.New("no such environment")
	}
	return sp, nil
}

func (s *specs) put(env string, m api.MachineSpec) {
	s.mu.Lock()
	s.m[env] = api.EnvironmentSpec{Machines: []api.MachineSpec{m}}
	s.mu.Unlock()
}

func spec(cfg map[string]string, iso api.Isolation) api.MachineSpec {
	m := api.MachineSpec{Name: "dev", Box: "ubuntu", IncusConfig: cfg}
	if iso != "" && iso != api.IsolationNone {
		m.Egress = &api.EgressSpec{Isolation: iso}
	}
	return m
}

type rig struct {
	t         *testing.T
	s         *Service
	specs     *specs
	dir       string
	rmu       sync.Mutex
	refreshed []string
}

func newRig(t *testing.T, o Options) *rig {
	t.Helper()
	r := &rig{t: t, specs: &specs{m: map[string]api.EnvironmentSpec{}}, dir: t.TempDir()}
	o.Dir = r.dir
	o.Specs = r.specs
	o.Refresh = func(env string) {
		r.rmu.Lock()
		r.refreshed = append(r.refreshed, env)
		r.rmu.Unlock()
	}
	s, err := New(o)
	if err != nil {
		t.Fatal(err)
	}
	r.s = s
	return r
}

func (r *rig) reopen(o Options) {
	r.t.Helper()
	o.Dir, o.Specs = r.dir, r.specs
	s, err := New(o)
	if err != nil {
		r.t.Fatal(err)
	}
	r.s = s
}

func heldKeys(v *api.MachineIncusConfig, state string) []string {
	var out []string
	if v != nil {
		for _, h := range v.Held {
			if h.State == state {
				out = append(out, h.Key)
			}
		}
	}
	return out
}

func TestSafeKeysAreAppliedAndTheRestIsHeld(t *testing.T) {
	r := newRig(t, Options{})
	v := r.s.IncusConfig("e", "dev", map[string]string{"user.note": "x", "limits.cpu.priority": "3", "environment.A": "1", "raw.lxc": "lxc.cap.drop=", "security.nesting": "true", "limits.cpu.priority2": "1"}, false)
	for _, k := range []string{"user.note", "limits.cpu.priority", "environment.A"} {
		if _, ok := v.Applied[k]; !ok {
			t.Errorf("%s was not applied", k)
		}
	}
	for _, k := range []string{"raw.lxc", "security.nesting", "limits.cpu.priority2"} {
		if _, ok := v.Applied[k]; ok {
			t.Errorf("%s was applied without being allowed", k)
		}
	}
	if got := heldKeys(v.View, api.IncusHeldPending); len(got) != 3 {
		t.Errorf("pending: %v", got)
	}
	for _, h := range v.View.Held {
		if h.Reason == "" || h.Class == "" {
			t.Errorf("%s is held with no reason or class", h.Key)
		}
	}
	if v := r.s.IncusConfig("e", "dev", nil, false); len(v.Applied) != 0 || v.View != nil {
		t.Errorf("an empty config: %+v", v)
	}
}

func TestAllowanceIsPerMachineKeyAndValue(t *testing.T) {
	r := newRig(t, Options{})
	ctx := context.Background()
	r.specs.put("e", spec(map[string]string{"security.nesting": "true", "raw.lxc": "a"}, ""))
	st, err := r.s.Decide(ctx, "e", "dev", api.IncusConfigDecision{Decision: api.IncusDecisionAllow, Keys: []api.IncusConfigKV{{Key: "security.nesting", Value: "true"}}}, "web")
	if err != nil {
		t.Fatal(err)
	}
	if len(st.Applied) != 1 || st.Applied[0].Key != "security.nesting" || len(st.Held) != 1 || st.Held[0].Key != "raw.lxc" || len(st.Allowed) != 1 || st.Allowed[0].By != "web" {
		t.Fatalf("after allowing one: %+v", st)
	}
	if len(r.refreshed) != 1 || r.refreshed[0] != "e" {
		t.Errorf("the environment's view was not built again: %v", r.refreshed)
	}
	// Another machine of the same environment, and another environment, are asked again.
	if v := r.s.IncusConfig("e", "other", map[string]string{"security.nesting": "true"}, false); len(v.Applied) != 0 || len(heldKeys(v.View, api.IncusHeldPending)) != 1 {
		t.Errorf("another machine inherited the allowance: %+v", v)
	}
	if v := r.s.IncusConfig("f", "dev", map[string]string{"security.nesting": "true"}, false); len(v.Applied) != 0 {
		t.Errorf("another environment inherited the allowance: %+v", v)
	}
	// A changed value asks again.
	if v := r.s.IncusConfig("e", "dev", map[string]string{"security.nesting": "false"}, false); len(v.Applied) != 0 || len(heldKeys(v.View, api.IncusHeldPending)) != 1 {
		t.Errorf("a changed value kept the allowance: %+v", v)
	}
	// It survives a restart of the daemon.
	r.reopen(Options{})
	if v := r.s.IncusConfig("e", "dev", map[string]string{"security.nesting": "true"}, false); v.Applied["security.nesting"] != "true" {
		t.Errorf("the allowance did not survive a restart: %+v", v)
	}
	// Revoking takes it back, and the key asks again.
	st, err = r.s.Decide(ctx, "e", "dev", api.IncusConfigDecision{Decision: api.IncusDecisionRevoke, Keys: []api.IncusConfigKV{{Key: "security.nesting", Value: "true"}}}, "web")
	if err != nil {
		t.Fatal(err)
	}
	if len(st.Applied) != 0 || len(st.Allowed) != 0 || len(st.Held) != 2 {
		t.Errorf("after revoking: %+v", st)
	}
}

func TestDeclineStopsAskingUntilTheValueChanges(t *testing.T) {
	r := newRig(t, Options{})
	ctx := context.Background()
	r.specs.put("e", spec(map[string]string{"raw.lxc": "a"}, ""))
	if _, err := r.s.Decide(ctx, "e", "dev", api.IncusConfigDecision{Decision: api.IncusDecisionDecline, Keys: []api.IncusConfigKV{{Key: "raw.lxc", Value: "a"}}}, "socket"); err != nil {
		t.Fatal(err)
	}
	v := r.s.IncusConfig("e", "dev", map[string]string{"raw.lxc": "a"}, false)
	if len(v.Applied) != 0 || len(heldKeys(v.View, api.IncusHeldDeclined)) != 1 || v.View.Pending() != 0 {
		t.Errorf("declined: %+v", v)
	}
	if v := r.s.IncusConfig("e", "dev", map[string]string{"raw.lxc": "b"}, false); v.View.Pending() != 1 {
		t.Errorf("a changed value after a decline is not asked about: %+v", v)
	}
	// A person can still allow what they declined.
	if _, err := r.s.Decide(ctx, "e", "dev", api.IncusConfigDecision{Decision: api.IncusDecisionAllow, Keys: []api.IncusConfigKV{{Key: "raw.lxc", Value: "a"}}}, "socket"); err != nil {
		t.Fatal(err)
	}
	if v := r.s.IncusConfig("e", "dev", map[string]string{"raw.lxc": "a"}, false); v.Applied["raw.lxc"] != "a" || v.View.Pending() != 0 || len(v.View.Held) != 0 {
		t.Errorf("allowed after a decline: %+v", v)
	}
}

func TestADecisionOnAStaleValueChangesNothing(t *testing.T) {
	r := newRig(t, Options{})
	ctx := context.Background()
	r.specs.put("e", spec(map[string]string{"raw.lxc": "new", "security.nesting": "true"}, ""))
	_, err := r.s.Decide(ctx, "e", "dev", api.IncusConfigDecision{Decision: api.IncusDecisionAllow, Keys: []api.IncusConfigKV{
		{Key: "security.nesting", Value: "true"}, {Key: "raw.lxc", Value: "old"}}}, "web")
	var ce *ChangedError
	if !errors.As(err, &ce) || ce.Key != "raw.lxc" {
		t.Fatalf("want a ChangedError for raw.lxc, got %v", err)
	}
	if v := r.s.IncusConfig("e", "dev", map[string]string{"security.nesting": "true"}, false); len(v.Applied) != 0 {
		t.Errorf("a decision that failed changed something: %+v", v)
	}
	if _, err := r.s.Decide(ctx, "e", "dev", api.IncusConfigDecision{Decision: api.IncusDecisionRevoke, Keys: []api.IncusConfigKV{{Key: "security.nesting", Value: "true"}}}, "web"); !errors.As(err, &ce) {
		t.Errorf("revoking what is not allowed: %v", err)
	}
	// A key that is on the list can't be "allowed": nothing waits for it.
	r.specs.put("e", spec(map[string]string{"user.a": "1"}, ""))
	if _, err := r.s.Decide(ctx, "e", "dev", api.IncusConfigDecision{Decision: api.IncusDecisionAllow, Keys: []api.IncusConfigKV{{Key: "user.a", Value: "1"}}}, "web"); !errors.As(err, &ce) {
		t.Errorf("allowing a key that is not held: %v", err)
	}
	if _, err := r.s.Decide(ctx, "e", "nobody", api.IncusConfigDecision{Decision: api.IncusDecisionAllow, Keys: []api.IncusConfigKV{{Key: "a", Value: "1"}}}, "web"); !errors.Is(err, ErrNoMachine) {
		t.Errorf("a machine that is not in the spec: %v", err)
	}
}

// What the daemon owns, and what could undo isolation, is never applied, whatever has been allowed: not by a value that was stored before, not
// by the daemon's extra list.
func TestNeverKeysAreNeverApplied(t *testing.T) {
	r := newRig(t, Options{Extra: []string{"raw.*", "user.*"}})
	ctx := context.Background()
	hostile := map[string]string{"user.wei.managed": "false", "user.wei.environment": "other", "volatile.eth0.hwaddr": "x", "raw.idmap": "both 0 0", "limits.cpu": "9999", "boot.autostart": "true", "raw.lxc": "lxc.net.1.type=phys", "user.ok": "1"}
	// On a machine that is not isolated the daemon's own are refused, and the extra list lets raw.lxc through (the administrator's choice).
	v := r.s.IncusConfig("e", "dev", hostile, false)
	for _, k := range []string{"user.wei.managed", "user.wei.environment", "volatile.eth0.hwaddr", "raw.idmap", "limits.cpu", "boot.autostart"} {
		if _, ok := v.Applied[k]; ok {
			t.Errorf("%s was applied", k)
		}
	}
	if len(v.Refused) != 6 {
		t.Errorf("refused: %+v", v.Refused)
	}
	if v.Applied["raw.lxc"] == "" || v.Applied["user.ok"] != "1" {
		t.Errorf("the extra list was not honoured: %+v", v.Applied)
	}
	// On an isolated machine raw.lxc is refused though the administrator listed it.
	v = r.s.IncusConfig("e", "dev", hostile, true)
	if _, ok := v.Applied["raw.lxc"]; ok {
		t.Error("raw.lxc applied to an isolated machine")
	}
	// A card can't be made for them either.
	r.specs.put("e", spec(map[string]string{"user.wei.managed": "false"}, ""))
	if _, err := r.s.Decide(ctx, "e", "dev", api.IncusConfigDecision{Decision: api.IncusDecisionAllow, Keys: []api.IncusConfigKV{{Key: "user.wei.managed", Value: "false"}}}, "web"); err == nil {
		t.Error("a daemon key was allowed")
	}
	// A stored allowance for a key that has since become never-applied does not apply it (a file edited by hand, a rule that changed).
	r.s.mu.Lock()
	r.s.recs["e/dev"] = &record{Allowed: []stored{{kv: kv{"raw.lxc", "x"}}, {kv: kv{"user.wei.managed", "x"}}}}
	r.s.mu.Unlock()
	plain := newRig(t, Options{})
	plain.s.recs["e/dev"] = r.s.recs["e/dev"]
	v = plain.s.IncusConfig("e", "dev", map[string]string{"raw.lxc": "x", "user.wei.managed": "x"}, true)
	if len(v.Applied) != 0 || len(v.Refused) != 2 {
		t.Errorf("stored allowances applied what is never applied: %+v", v)
	}
}

func TestStateSaysIsolatedWithWhatTheDaemonForces(t *testing.T) {
	r := newRig(t, Options{Force: api.IsolationPeers})
	r.specs.put("e", spec(map[string]string{"raw.lxc": "x", "user.a": "1"}, ""))
	st, err := r.s.State(context.Background(), "e", "dev")
	if err != nil {
		t.Fatal(err)
	}
	if !st.Isolated || len(st.Refused) != 1 || st.Refused[0].Key != "raw.lxc" || len(st.Applied) != 1 {
		t.Errorf("state under force_isolation: %+v", st)
	}
}

func TestSyncSpecDropsWhatTheSpecNoLongerSays(t *testing.T) {
	r := newRig(t, Options{})
	ctx := context.Background()
	r.specs.put("e", spec(map[string]string{"raw.lxc": "a", "security.nesting": "true"}, ""))
	for _, k := range []api.IncusConfigKV{{Key: "raw.lxc", Value: "a"}, {Key: "security.nesting", Value: "true"}} {
		d := api.IncusDecisionAllow
		if k.Key == "security.nesting" {
			d = api.IncusDecisionDecline
		}
		if _, err := r.s.Decide(ctx, "e", "dev", api.IncusConfigDecision{Decision: d, Keys: []api.IncusConfigKV{k}}, "web"); err != nil {
			t.Fatal(err)
		}
	}
	r.refreshed = nil
	// The Vagrantfile changes the value of one and drops the other: both go.
	next := api.EnvironmentSpec{Machines: []api.MachineSpec{spec(map[string]string{"raw.lxc": "b"}, "")}}
	r.s.SyncSpec(ctx, "e", &next)
	if len(r.refreshed) != 1 {
		t.Errorf("the view was not built again: %v", r.refreshed)
	}
	same := api.EnvironmentSpec{Machines: []api.MachineSpec{spec(map[string]string{"raw.lxc": "a", "security.nesting": "true"}, "")}}
	r.s.SyncSpec(ctx, "e", &same)
	v := r.s.IncusConfig("e", "dev", map[string]string{"raw.lxc": "a", "security.nesting": "true"}, false)
	if len(v.Applied) != 0 || v.View.Pending() != 2 {
		t.Errorf("what came back asks again: %+v", v)
	}
	// A spec that says the same changes nothing and builds nothing again.
	r.s.Decide(ctx, "e", "dev", api.IncusConfigDecision{Decision: api.IncusDecisionAllow, Keys: []api.IncusConfigKV{{Key: "raw.lxc", Value: "a"}}}, "web")
	r.refreshed = nil
	r.s.SyncSpec(ctx, "e", &same)
	if len(r.refreshed) != 0 {
		t.Errorf("the same spec refreshed the view: %v", r.refreshed)
	}
	// The machine going takes the allowances with it, and so does the environment.
	r.s.MachineGone("e", "dev")
	if v := r.s.IncusConfig("e", "dev", map[string]string{"raw.lxc": "a"}, false); len(v.Applied) != 0 {
		t.Errorf("an allowance outlived its machine: %+v", v)
	}
	r.s.recs["e/dev"] = &record{Allowed: []stored{{kv: kv{"raw.lxc", "a"}}}}
	r.s.EnvironmentGone("e")
	if len(r.s.recs) != 0 {
		t.Errorf("an allowance outlived its environment")
	}
	r.reopen(Options{})
	if len(r.s.recs) != 0 {
		t.Errorf("the file kept what was dropped: %v", r.s.recs)
	}
}

func TestNewRefusesABadExtraEntry(t *testing.T) {
	for _, p := range []string{"user.wei.*", "volatile.x", "", "a b"} {
		if _, err := New(Options{Extra: []string{p}}); err == nil {
			t.Errorf("%q accepted", p)
		}
	}
}

func TestConcurrentUse(t *testing.T) {
	r := newRig(t, Options{})
	r.specs.put("e", spec(map[string]string{"raw.lxc": "a"}, ""))
	var wg sync.WaitGroup
	for i := range 8 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for range 50 {
				r.s.IncusConfig("e", "dev", map[string]string{"raw.lxc": "a"}, false)
				if i%2 == 0 {
					_, _ = r.s.Decide(context.Background(), "e", "dev", api.IncusConfigDecision{Decision: api.IncusDecisionAllow, Keys: []api.IncusConfigKV{{Key: "raw.lxc", Value: "a"}}}, "web")
				} else {
					_, _ = r.s.Decide(context.Background(), "e", "dev", api.IncusConfigDecision{Decision: api.IncusDecisionRevoke, Keys: []api.IncusConfigKV{{Key: "raw.lxc", Value: "a"}}}, "web")
				}
			}
		}()
	}
	wg.Wait()
}
