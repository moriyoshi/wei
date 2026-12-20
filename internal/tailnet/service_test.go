package tailnet

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/moriyoshi/wei/api"
	"github.com/moriyoshi/wei/internal/engine"
	"github.com/moriyoshi/wei/internal/narrow"
)

type fakeMachines struct {
	id    map[string]string // "env/machine" -> identity; missing: no such machine
	state map[string]api.MachineState
	down  bool // Incus is not ready
}

func (f *fakeMachines) GetMachine(_ context.Context, env, machine string) (api.Machine, error) {
	k := env + "/" + machine
	if _, ok := f.state[k]; !ok {
		return api.Machine{}, engine.NotFound("no machine %q", machine)
	}
	return api.Machine{Name: api.Name(machine), State: f.state[k]}, nil
}

func (f *fakeMachines) MachineID(_ context.Context, env, machine string) (string, error) {
	if f.down {
		return "", engine.Unavailable("Incus is not ready")
	}
	if id, ok := f.id[env+"/"+machine]; ok {
		return id, nil
	}
	return "", engine.NotFound("no machine %q", machine)
}

func (f *fakeMachines) GetEnvironment(_ context.Context, env string) (api.Environment, error) {
	e := api.Environment{Name: api.Name(env), Machines: []api.Machine{}}
	for k, st := range f.state {
		if strings.HasPrefix(k, env+"/") {
			e.Machines = append(e.Machines, api.Machine{Name: api.Name(strings.TrimPrefix(k, env+"/")), State: st})
		}
	}
	if len(e.Machines) == 0 {
		return api.Environment{}, engine.NotFound("no environment %q", env)
	}
	slices.SortFunc(e.Machines, func(a, b api.Machine) int { return strings.Compare(string(a.Name), string(b.Name)) })
	return e, nil
}

func newFake() *fakeMachines {
	return &fakeMachines{
		id:    map[string]string{"shop/web": "u1"},
		state: map[string]api.MachineState{"shop/web": api.StateRunning, "shop/db": api.StateNotCreated},
	}
}

type clock struct{ t time.Time }

func (c *clock) now() time.Time { return c.t }

func open(t *testing.T, f *fakeMachines) (*Service, *clock, string) {
	t.Helper()
	dir := t.TempDir()
	key := filepath.Join(dir, "key")
	if err := os.WriteFile(key, []byte("tskey"), 0o600); err != nil {
		t.Fatal(err)
	}
	return reopen(t, f, dir, key, &clock{t: time.Unix(1_700_000_000, 0)})
}

func reopen(t *testing.T, f *fakeMachines, dir, key string, c *clock) (*Service, *clock, string) {
	t.Helper()
	s, err := Open(Options{Path: filepath.Join(dir, "tailnet.json"), Engine: f, AuthKeyFile: key, Now: c.now})
	if err != nil {
		t.Fatal(err)
	}
	return s, c, dir
}

func TestEnableKeepsTheChoicesAndTheIdentity(t *testing.T) {
	f := newFake()
	s, c, dir := open(t, f)
	ctx := context.Background()
	no := false
	m, err := s.Enable(ctx, "shop", "web", api.TailnetRequest{IncomingOnly: true, DNS: &no, SSH: true})
	if err != nil {
		t.Fatal(err)
	}
	if !m.Enabled || !m.IncomingOnly || m.DNS || !m.SSH || m.FollowRecreate || m.Node != "web-shop" {
		t.Fatalf("the choices are not what was asked: %+v", m)
	}
	p, _ := s.Policy()
	if len(p.Machines) != 1 {
		t.Fatalf("policy: %+v", p)
	}
	r := p.Machines[0]
	if r.Instance != "u1" || !r.SSH || r.FollowRecreate || r.Link == nil || !r.Link.IncomingOnly || r.Link.DNS {
		t.Fatalf("the rule does not say what the person chose: %+v", r)
	}
	// It survives a restart of the daemon, and the file is private.
	s2, _, _ := reopen(t, f, dir, "", c)
	if p2, _ := s2.Policy(); len(p2.Machines) != 1 || p2.Machines[0].Instance != "u1" || !p2.Machines[0].SSH || !p2.Machines[0].Link.IncomingOnly {
		t.Fatalf("after reopening: %+v", p2)
	}
	st, err := os.Stat(filepath.Join(dir, "tailnet.json"))
	if err != nil || st.Mode().Perm() != 0o600 {
		t.Fatalf("the file: %v %v", st, err)
	}
	// Defaults: both ways, names on, no SSH, bound to the machine.
	m, err = s.Enable(ctx, "shop", "web", api.TailnetRequest{})
	if err != nil || m.IncomingOnly || !m.DNS || m.SSH || m.FollowRecreate {
		t.Fatalf("defaults: %+v %v", m, err)
	}
}

func TestEnableRefusesWhatCannotJoin(t *testing.T) {
	s, _, _ := open(t, newFake())
	ctx := context.Background()
	_, err := s.Enable(ctx, "shop", "db", api.TailnetRequest{})
	var ee *engine.Error
	if !errors.As(err, &ee) || ee.Kind != engine.KindConflict || ee.Code != api.CodeMachineNotCreated {
		t.Fatalf("a machine that is not made: %v", err)
	}
	_, err = s.Enable(ctx, "shop", "nope", api.TailnetRequest{})
	if !errors.As(err, &ee) || ee.Kind != engine.KindNotFound {
		t.Fatalf("a machine that does not exist: %v", err)
	}
	if p, _ := s.Policy(); len(p.Machines) != 0 {
		t.Fatalf("a refused request left a rule: %+v", p)
	}
}

func TestDisableIsIdempotent(t *testing.T) {
	s, _, dir := open(t, newFake())
	ctx := context.Background()
	if err := s.Disable(ctx, "shop", "web"); err != nil {
		t.Fatalf("disabling what was never enabled: %v", err)
	}
	if _, err := s.Enable(ctx, "shop", "web", api.TailnetRequest{}); err != nil {
		t.Fatal(err)
	}
	if err := s.Disable(ctx, "shop", "web"); err != nil {
		t.Fatal(err)
	}
	if p, _ := s.Policy(); len(p.Machines) != 0 {
		t.Fatalf("still enabled: %+v", p)
	}
	if l, _ := load(filepath.Join(dir, "tailnet.json")); len(l) != 0 {
		t.Fatalf("still in the file: %+v", l)
	}
}

func TestStatesAreWorkedOutFromWhatIsKnown(t *testing.T) {
	f := newFake()
	s, c, _ := open(t, f)
	ctx := context.Background()
	if _, err := s.Enable(ctx, "shop", "web", api.TailnetRequest{}); err != nil {
		t.Fatal(err)
	}
	state := func() api.TailnetMachine {
		m, err := s.Machine(ctx, "shop", "web")
		if err != nil {
			t.Fatal(err)
		}
		return m
	}
	want := func(st api.TailnetState, in string) api.TailnetMachine {
		t.Helper()
		m := state()
		if m.State != st {
			t.Fatalf("state %q (%s), want %q", m.State, m.Message, st)
		}
		if in != "" && !strings.Contains(m.Message, in) {
			t.Fatalf("message %q does not say %q", m.Message, in)
		}
		return m
	}
	want(api.TailnetProgramAway, "not running")
	s.Seen()
	want(api.TailnetPending, "Waiting")

	s.Report(narrow.StatusReport{Tailnet: "x.ts.net", Machines: []narrow.MachineStatus{{Env: "shop", Machine: "web", ID: "other", State: "up", IP4: "100.64.0.1"}}})
	want(api.TailnetPending, "Waiting") // a report about another machine than this one is not this one's
	s.Report(narrow.StatusReport{Tailnet: "x.ts.net", Machines: []narrow.MachineStatus{{Env: "shop", Machine: "web", ID: "u1", State: "up", IP4: "100.64.0.1", IP6: "fd7a:115c:a1e0::1", DNS: "systemd-resolved", Assigned: "web-shop-1"}}})
	m := want(api.TailnetUp, "")
	if m.IP4 != "100.64.0.1" || m.IP6 != "fd7a:115c:a1e0::1" || m.DNSStatus != "systemd-resolved" || m.Node != "web-shop" || m.Assigned != "web-shop-1" {
		t.Fatalf("the device's details: %+v", m)
	}
	if o := s.Overview(ctx); o.Tailnet != "x.ts.net" || !o.Program.Connected || len(o.Problems) != 0 || len(o.Machines) != 1 {
		t.Fatalf("overview: %+v", o)
	}

	f.state["shop/web"] = api.StatePoweroff
	want(api.TailnetHalted, "not running")
	f.state["shop/web"] = api.StateRunning

	c.t = c.t.Add(ProgramTimeout + time.Second)
	want(api.TailnetProgramAway, "not running")
	s.Seen()
	want(api.TailnetUp, "")

	f.id["shop/web"] = "u2" // made again under the same name
	want(api.TailnetReplaced, "not the one")
	delete(f.id, "shop/web") // destroyed
	want(api.TailnetMissing, "does not exist")
	f.down = true // Incus is not ready: that is not "gone"
	want(api.TailnetPending, "not ready")
}

func TestFollowRecreateGoesByTheName(t *testing.T) {
	f := newFake()
	s, _, _ := open(t, f)
	ctx := context.Background()
	if _, err := s.Enable(ctx, "shop", "web", api.TailnetRequest{FollowRecreate: true}); err != nil {
		t.Fatal(err)
	}
	s.Seen()
	f.id["shop/web"] = "u2"
	m, _ := s.Machine(ctx, "shop", "web")
	if m.State == api.TailnetReplaced {
		t.Fatalf("a rule that follows the name called the new machine another: %+v", m)
	}
	if !m.FollowRecreate {
		t.Fatal("follow_recreate is not shown")
	}
}

func TestSubscribersHearChangesNotRepeats(t *testing.T) {
	f := newFake()
	s, _, _ := open(t, f)
	ch, cancel := s.Subscribe()
	defer cancel()
	got := func() bool {
		select {
		case <-ch:
			return true
		default:
			return false
		}
	}
	if _, err := s.Enable(context.Background(), "shop", "web", api.TailnetRequest{}); err != nil {
		t.Fatal(err)
	}
	if !got() {
		t.Fatal("enabling was not announced")
	}
	s.Seen()
	if !got() {
		t.Fatal("the program coming was not announced")
	}
	s.Seen()
	rep := narrow.StatusReport{Machines: []narrow.MachineStatus{{Env: "shop", Machine: "web", ID: "u1", State: "pending"}}}
	s.Report(rep)
	got()
	s.Report(rep)
	if got() {
		t.Fatal("the same report was announced again")
	}
}

func TestOverviewSaysWhatIsMissing(t *testing.T) {
	s, _, dir := open(t, newFake())
	ctx := context.Background()
	o := s.Overview(ctx)
	if len(o.Problems) != 1 || !strings.Contains(o.Problems[0], "host program") {
		t.Fatalf("problems: %v", o.Problems)
	}
	s.Seen()
	if err := os.Chmod(filepath.Join(dir, "key"), 0o644); err != nil {
		t.Fatal(err)
	}
	if o := s.Overview(ctx); len(o.Problems) != 1 || !strings.Contains(o.Problems[0], "read by other users") {
		t.Fatalf("a key that others can read: %v", o.Problems)
	}
	_ = os.Remove(filepath.Join(dir, "key"))
	if o := s.Overview(ctx); len(o.Problems) != 1 || !strings.Contains(o.Problems[0], "no auth key") && !strings.Contains(o.Problems[0], "There is no auth key") {
		t.Fatalf("a missing key: %v", o.Problems)
	}
}

func TestAFileOfAnotherVersionIsRefused(t *testing.T) {
	dir := t.TempDir()
	p := filepath.Join(dir, "tailnet.json")
	if err := os.WriteFile(p, []byte(`{"version":99,"machines":[]}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := Open(Options{Path: p}); err == nil || !strings.Contains(err.Error(), "version 99") {
		t.Fatalf("got %v", err)
	}
}

func TestAReportAboutAMachineThatIsNotEnabledIsNotKept(t *testing.T) {
	s, _, _ := open(t, newFake())
	s.Report(narrow.StatusReport{Machines: []narrow.MachineStatus{{Env: "shop", Machine: "db", ID: "x", State: "up"}}})
	s.mu.Lock()
	// The narrow socket filters these; the service keeps what it is given, but a machine that is
	// not on the list is never shown.
	n := len(s.list)
	s.mu.Unlock()
	if n != 0 {
		t.Fatal("a report enabled a machine")
	}
	if o := s.Overview(context.Background()); len(o.Machines) != 0 {
		t.Fatalf("a report put a machine on the list: %+v", o.Machines)
	}
}

// Machines whose names make the same label: the one enabled first keeps the plain label for as long as it is enabled,
// the others get the hash, and nothing is renamed when others come and go or after a restart.
func TestLabelsDoNotCollideAndStayPut(t *testing.T) {
	f := newFake()
	for _, m := range []string{"web_1", "web.1", "Web_1"} {
		f.id["shop/"+m] = "u-" + m
		f.state["shop/"+m] = api.StateRunning
	}
	s, c, dir := open(t, f)
	ctx := context.Background()
	enable := func(s *Service, m string) string {
		v, err := s.Enable(ctx, "shop", m, api.TailnetRequest{})
		if err != nil {
			t.Fatal(err)
		}
		return v.Node
	}
	a := enable(s, "web.1")
	b := enable(s, "web_1")
	d := enable(s, "Web_1")
	if a != "web-1-shop" {
		t.Fatalf("the first has the plain label: %q", a)
	}
	if b == a || d == a || b == d || !strings.HasPrefix(b, "web-1-shop-") || !strings.HasPrefix(d, "web-1-shop-") {
		t.Fatalf("labels: %q %q %q", a, b, d)
	}
	if b != narrow.DeviceLabelHashed("shop", "web_1") {
		t.Fatalf("the hash is of the original names: %q", b)
	}
	// Changing the choices of the first does not rename it; the policy carries the labels.
	if got := enable(s, "web.1"); got != a {
		t.Fatalf("renamed: %q", got)
	}
	p, _ := s.Policy()
	labels := map[string]string{}
	for _, r := range p.Machines {
		labels[r.Machine] = r.Node
	}
	if labels["web.1"] != a || labels["web_1"] != b || labels["Web_1"] != d {
		t.Fatalf("policy: %v", labels)
	}
	// The first goes off: the others keep what they have. A new one that makes the same label is told apart still.
	if err := s.Disable(ctx, "shop", "web.1"); err != nil {
		t.Fatal(err)
	}
	if got, _ := s.Machine(ctx, "shop", "web_1"); got.Node != b {
		t.Fatalf("a device was renamed when another left: %q", got.Node)
	}
	// A restart keeps the labels (they are in the file), also in another order of enabling.
	s2, _, _ := reopen(t, f, dir, filepath.Join(dir, "key"), c)
	for m, want := range map[string]string{"web_1": b, "Web_1": d} {
		if got, err := s2.Machine(ctx, "shop", m); err != nil || got.Node != want {
			t.Fatalf("%s after a restart: %q %v (want %q)", m, got.Node, err, want)
		}
	}
	// The one that left comes back: the plain label is free again.
	if got := enable(s2, "web.1"); got != a {
		t.Fatalf("plain label again: %q", got)
	}
}

// A list that was written before labels existed is labelled in the order of the list, and the labels are stable.
func TestAListWithoutLabelsGetsThem(t *testing.T) {
	list := []Entry{{Env: "shop", Machine: "Web_1"}, {Env: "shop", Machine: "web.1"}, {Env: "shop", Machine: "db"}}
	labelAll(list)
	if list[0].Label != "web-1-shop" || list[1].Label != narrow.DeviceLabelHashed("shop", "web.1") || list[2].Label != "db-shop" {
		t.Fatalf("%+v", list)
	}
	again := append([]Entry(nil), list...)
	labelAll(again)
	for i := range list {
		if again[i].Label != list[i].Label {
			t.Fatal("not stable")
		}
	}
}
