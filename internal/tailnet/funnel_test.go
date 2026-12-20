package tailnet

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/moriyoshi/wei/api"
	"github.com/moriyoshi/wei/internal/engine"
	"github.com/moriyoshi/wei/internal/narrow"
)

const webURL = "https://web-shop.tail1234.ts.net/"

// member makes shop/web a member whose device is up, with the name the tailnet gave it.
func member(t *testing.T, f *fakeMachines, req api.TailnetRequest) (*Service, *clock, string) {
	t.Helper()
	s, c, dir := open(t, f)
	if _, err := s.Enable(context.Background(), "shop", "web", req); err != nil {
		t.Fatal(err)
	}
	say(s, f, "")
	return s, c, dir
}

// say is what the host program reports: the device is up, with its name, and the state of the rules it was told to serve.
func say(s *Service, f *fakeMachines, id string, fs ...narrow.FunnelStatus) {
	if id == "" {
		id = f.id["shop/web"]
	}
	s.Seen()
	s.Report(narrow.StatusReport{Tailnet: "tail1234.ts.net", Machines: []narrow.MachineStatus{
		{Env: "shop", Machine: "web", ID: id, State: "up", Assigned: "web-shop", Tailnet: "tail1234.ts.net", IP4: "100.64.0.5", Funnel: fs}}})
}

func wantField(t *testing.T, err error, pointer string) {
	t.Helper()
	var ee *engine.Error
	if !errors.As(err, &ee) || ee.Kind != engine.KindInvalid {
		t.Fatalf("want a 400 naming %s, got %v", pointer, err)
	}
	for _, fe := range ee.Fields {
		if fe.Pointer == pointer {
			return
		}
	}
	t.Fatalf("the refusal does not name %s: %+v", pointer, ee.Fields)
}

func wantCode(t *testing.T, err error, code string) {
	t.Helper()
	var ee *engine.Error
	if !errors.As(err, &ee) || ee.Code != code {
		t.Fatalf("want code %s, got %v", code, err)
	}
}

func openRule(t *testing.T, s *Service, public, machinePort int) api.TailnetFunnelRule {
	t.Helper()
	url := api.FunnelURL("web-shop", "tail1234.ts.net", public)
	r, err := s.OpenFunnel(context.Background(), "shop", "web", public, api.TailnetFunnelRequest{MachinePort: machinePort, ConfirmURL: url}, "socket")
	if err != nil {
		t.Fatal(err)
	}
	return r
}

// A rule is opened only with the typed address, only for a member whose device has a name, and every refusal names what is wrong.
func TestFunnelNeedsAMemberTheTypedAddressAndAKnownName(t *testing.T) {
	f := newFake()
	s, _, _ := open(t, f)
	ctx := context.Background()
	req := api.TailnetFunnelRequest{MachinePort: 8080, ConfirmURL: webURL}
	// Not a member.
	_, err := s.OpenFunnel(ctx, "shop", "web", 443, req, "socket")
	wantField(t, err, "/tailnet")
	// A member whose device has not come up: the address is not known.
	if _, err := s.Enable(ctx, "shop", "web", api.TailnetRequest{}); err != nil {
		t.Fatal(err)
	}
	_, err = s.OpenFunnel(ctx, "shop", "web", 443, req, "socket")
	wantCode(t, err, api.CodeFunnelAddressUnknown)
	say(s, f, "")
	// The port that Funnel does not serve, the machine's port, the address.
	_, err = s.OpenFunnel(ctx, "shop", "web", 80, req, "socket")
	wantField(t, err, "/public_port")
	_, err = s.OpenFunnel(ctx, "shop", "web", 443, api.TailnetFunnelRequest{MachinePort: 0, ConfirmURL: webURL}, "socket")
	wantField(t, err, "/machine_port")
	for _, typed := range []string{"", "yes", "web-shop.tail1234.ts.net", "https://web-shop.tail1234.ts.net:8443/", "https://web-shop.tail1234.ts.net/x", "https://other-shop.tail1234.ts.net/"} {
		_, err = s.OpenFunnel(ctx, "shop", "web", 443, api.TailnetFunnelRequest{MachinePort: 8080, ConfirmURL: typed}, "socket")
		wantField(t, err, "/confirm_url")
	}
	if p, _ := s.Policy(); len(p.Machines[0].Funnel) != 0 {
		t.Fatalf("a refused request opened a rule: %+v", p.Machines[0].Funnel)
	}
	// The address is what a person types: case and a missing slash do not matter.
	for _, typed := range []string{"HTTPS://Web-Shop.tail1234.ts.net", " https://web-shop.tail1234.ts.net/ "} {
		if _, err := s.OpenFunnel(ctx, "shop", "web", 443, api.TailnetFunnelRequest{MachinePort: 8080, ConfirmURL: typed}, "socket"); err != nil {
			t.Fatalf("%q: %v", typed, err)
		}
	}
	// The other ports have the port in their address.
	if _, err := s.OpenFunnel(ctx, "shop", "web", 8443, api.TailnetFunnelRequest{MachinePort: 3000, ConfirmURL: webURL}, "web"); err == nil {
		t.Fatal("the address of port 443 opened a rule on 8443")
	}
	r := openRule(t, s, 10000, 9000)
	if r.URL != "https://web-shop.tail1234.ts.net:10000/" || r.State != api.FunnelPending || r.Source != api.FunnelByPerson {
		t.Fatalf("%+v", r)
	}
}

// The rule is the machine's, keyed on its identity: kept across a restart of the daemon, listed in the policy with that identity, and closed
// when the machine is destroyed, made again or copied; follow_recreate never carries it.
func TestFunnelRuleBelongsToTheMachineItWasOpenedFor(t *testing.T) {
	f := newFake()
	s, c, dir := member(t, f, api.TailnetRequest{})
	openRule(t, s, 443, 8080)
	p, _ := s.Policy()
	if g := p.Machines[0].Funnel; len(g) != 1 || g[0].PublicPort != 443 || g[0].MachinePort != 8080 || g[0].Instance != "u1" || g[0].Rev == 0 {
		t.Fatalf("%+v", g)
	}
	// It survives a restart.
	s2, _, _ := reopen(t, f, dir, "", c)
	if p2, _ := s2.Policy(); len(p2.Machines[0].Funnel) != 1 {
		t.Fatalf("the rule was not kept: %+v", p2)
	}
	// Changing the membership's choices does not close it.
	if _, err := s.Enable(context.Background(), "shop", "web", api.TailnetRequest{SSH: true}); err != nil {
		t.Fatal(err)
	}
	if p, _ = s.Policy(); len(p.Machines[0].Funnel) != 1 {
		t.Fatal("changing a choice of the membership closed the rule")
	}
	// Made again under the same name: another identity. The rule is closed (and the narrow socket would not serve it before that: see its tests).
	f.id["shop/web"] = "u2"
	s.pruneFunnel(context.Background())
	if p, _ = s.Policy(); len(p.Machines[0].Funnel) != 0 {
		t.Fatalf("a rule outlived the machine it was opened for: %+v", p.Machines[0].Funnel)
	}
	if m, _ := s.Machine(context.Background(), "shop", "web"); len(m.Funnel) != 0 {
		t.Fatalf("the view still shows it: %+v", m.Funnel)
	}
}

func TestFunnelIsNotCarriedByFollowRecreate(t *testing.T) {
	f := newFake()
	s, _, _ := member(t, f, api.TailnetRequest{FollowRecreate: true})
	openRule(t, s, 443, 8080)
	f.id["shop/web"] = "u2" // made again: the membership follows the name
	say(s, f, "u2")
	if m, _ := s.Machine(context.Background(), "shop", "web"); m.State != api.TailnetUp || len(m.Funnel) != 0 {
		t.Fatalf("the membership follows and the rule does not: %+v", m)
	}
	s.pruneFunnel(context.Background())
	if p, _ := s.Policy(); !p.Machines[0].FollowRecreate || len(p.Machines[0].Funnel) != 0 {
		t.Fatalf("%+v", p.Machines[0])
	}
	// And a person must open a rule on the new machine, with the address typed again.
	r, err := s.OpenFunnel(context.Background(), "shop", "web", 443, api.TailnetFunnelRequest{MachinePort: 8080, ConfirmURL: webURL}, "web")
	if err != nil || r.State != api.FunnelPending {
		t.Fatalf("%+v %v", r, err)
	}
	if p, _ := s.Policy(); p.Machines[0].Funnel[0].Instance != "u2" {
		t.Fatalf("the new rule is for %q", p.Machines[0].Funnel[0].Instance)
	}
}

func TestFunnelEndsWithTheMachineTheMembershipAndTheFeature(t *testing.T) {
	f := newFake()
	s, _, dir := member(t, f, api.TailnetRequest{})
	openRule(t, s, 443, 8080)
	openRule(t, s, 8443, 3000)
	// Destroyed.
	s.MachineGone("shop", "web")
	if p, _ := s.Policy(); len(p.Machines[0].Funnel) != 0 {
		t.Fatal("a destroyed machine keeps a rule")
	}
	// Disabled: the entry goes with its rules.
	openRule(t, s, 443, 8080)
	if err := s.Disable(context.Background(), "shop", "web"); err != nil {
		t.Fatal(err)
	}
	if b, _ := os.ReadFile(filepath.Join(dir, "tailnet.json")); strings.Contains(string(b), "public_port") {
		t.Fatalf("the file still has a rule:\n%s", b)
	}
	// Enabled again: no rule comes back.
	if _, err := s.Enable(context.Background(), "shop", "web", api.TailnetRequest{}); err != nil {
		t.Fatal(err)
	}
	say(s, f, "")
	if m, _ := s.Machine(context.Background(), "shop", "web"); len(m.Funnel) != 0 {
		t.Fatalf("%+v", m.Funnel)
	}
	// The feature turned off: every rule is closed; and a file of a feature that is off is cleaned without the service.
	openRule(t, s, 443, 8080)
	s.CloseAllFunnel()
	if p, _ := s.Policy(); len(p.Machines[0].Funnel) != 0 {
		t.Fatal("turning the feature off left a rule")
	}
	openRule(t, s, 443, 8080)
	n, err := ForgetFunnel(filepath.Join(dir, "tailnet.json"), nil)
	if err != nil || n != 1 {
		t.Fatalf("%d %v", n, err)
	}
	if n, err = ForgetFunnel(filepath.Join(dir, "tailnet.json"), nil); err != nil || n != 0 {
		t.Fatalf("a second time: %d %v", n, err)
	}
	if n, err = ForgetFunnel(filepath.Join(dir, "nothing.json"), nil); err != nil || n != 0 {
		t.Fatalf("no file: %d %v", n, err)
	}
	if _, err := os.Stat(filepath.Join(dir, "nothing.json")); err == nil {
		t.Fatal("a feature that is off wrote its file")
	}
	s3, _, _ := reopen(t, f, dir, "", &clock{t: time.Unix(1_700_000_000, 0)})
	if p, _ := s3.Policy(); len(p.Machines[0].Funnel) != 0 {
		t.Fatalf("the rule came back: %+v", p.Machines[0].Funnel)
	}
}

// What a person is told: pending until the program says up for this revision of the rule, error with its message, halted with the machine.
func TestFunnelStateFollowsTheProgramAndTheMachine(t *testing.T) {
	f := newFake()
	s, _, _ := member(t, f, api.TailnetRequest{})
	ctx := context.Background()
	openRule(t, s, 443, 8080)
	state := func() api.TailnetFunnelRule {
		m, _ := s.Machine(ctx, "shop", "web")
		if len(m.Funnel) != 1 {
			t.Fatalf("%+v", m)
		}
		return m.Funnel[0]
	}
	if g := state(); g.State != api.FunnelPending || g.URL != webURL || g.MachinePort != 8080 {
		t.Fatalf("%+v", g)
	}
	rev := func() int64 { p, _ := s.Policy(); return p.Machines[0].Funnel[0].Rev }
	// A report about an older revision of the rule says nothing about this one.
	say(s, f, "", narrow.FunnelStatus{PublicPort: 443, Rev: rev() - 1, State: "up"})
	if g := state(); g.State != api.FunnelPending {
		t.Fatalf("an old report counted: %+v", g)
	}
	say(s, f, "", narrow.FunnelStatus{PublicPort: 443, Rev: rev(), State: "error", Message: "the tailnet does not allow Funnel for this device"})
	if g := state(); g.State != api.FunnelError || !strings.Contains(g.Message, "does not allow Funnel") {
		t.Fatalf("%+v", g)
	}
	say(s, f, "", narrow.FunnelStatus{PublicPort: 443, Rev: rev(), State: "up"})
	if g := state(); g.State != api.FunnelUp || g.Message != "" {
		t.Fatalf("%+v", g)
	}
	// Opening it again (the person acts) asks the program to try again: a new revision, so the old "up" does not count.
	openRule(t, s, 443, 9090)
	if g := state(); g.State != api.FunnelPending || g.MachinePort != 9090 {
		t.Fatalf("%+v", g)
	}
	say(s, f, "", narrow.FunnelStatus{PublicPort: 443, Rev: rev(), State: "up"})
	f.state["shop/web"] = api.StatePoweroff
	if g := state(); g.State != api.FunnelHalted {
		t.Fatalf("a halted machine serves nothing: %+v", g)
	}
	f.state["shop/web"] = api.StateRunning
	// Incus is not ready: nothing is decided and nothing is closed.
	f.down = true
	s.pruneFunnel(ctx)
	f.down = false
	if p, _ := s.Policy(); len(p.Machines[0].Funnel) != 1 {
		t.Fatal("a rule was closed because Incus could not be asked")
	}
	// Closing is one call and needs no address.
	if err := s.CloseFunnel(ctx, "shop", "web", 443, "socket"); err != nil {
		t.Fatal(err)
	}
	if err := s.CloseFunnel(ctx, "shop", "web", 443, "socket"); err != nil {
		t.Fatalf("closing twice: %v", err)
	}
	if m, _ := s.Machine(ctx, "shop", "web"); len(m.Funnel) != 0 {
		t.Fatal("still open")
	}
}

type specs struct {
	envs map[string]api.EnvironmentSpec
}

func (s specs) ListEnvironments(context.Context) ([]api.Environment, error) {
	var out []api.Environment
	for n := range s.envs {
		out = append(out, api.Environment{Name: api.Name(n)})
	}
	return out, nil
}

func (s specs) GetEnvironmentSpec(_ context.Context, env string) (api.EnvironmentSpec, error) {
	return s.envs[env], nil
}

func specWith(asks ...api.TailnetFunnelSpec) api.EnvironmentSpec {
	m := api.MachineSpec{Name: "web", Box: "debian"}
	if len(asks) > 0 {
		m.Tailnet = &api.TailnetSpec{Funnel: asks}
	}
	return api.EnvironmentSpec{Machines: []api.MachineSpec{m}}
}

// A Vagrantfile may ask. The ask is held: it is not a rule, it is shown, and a person allows it by opening the rule with the address typed; the rule
// then ends when the Vagrantfile stops asking for exactly that.
func TestAVagrantfilesAskIsHeldUntilAPersonAllowsIt(t *testing.T) {
	f := newFake()
	s, _, _ := open(t, f)
	ctx := context.Background()
	spec := specWith(api.TailnetFunnelSpec{PublicPort: 443, MachinePort: 8080})
	s.SyncSpec(ctx, "shop", &spec)
	asks := func() []api.TailnetFunnelAsk { return s.Overview(ctx).FunnelRequests }
	if a := asks(); len(a) != 1 || a[0].State != api.FunnelAskNeedsMember || a[0].MachinePort != 8080 || a[0].PublicPort != 443 {
		t.Fatalf("an ask of a machine that is not a member: %+v", a)
	}
	// Asking does not make a member and opens nothing.
	if p, _ := s.Policy(); len(p.Machines) != 0 {
		t.Fatalf("%+v", p)
	}
	if _, err := s.Enable(ctx, "shop", "web", api.TailnetRequest{}); err != nil {
		t.Fatal(err)
	}
	say(s, f, "")
	if a := asks(); len(a) != 1 || a[0].State != api.FunnelAskPending || a[0].URL != webURL {
		t.Fatalf("%+v", a)
	}
	if p, _ := s.Policy(); len(p.Machines[0].Funnel) != 0 {
		t.Fatal("an ask opened a rule")
	}
	// Allowed with the typed address: a rule, from the Vagrantfile. It is not an ask any more.
	r := openRule(t, s, 443, 8080)
	if r.Source != api.FunnelByVagrantfile {
		t.Fatalf("%+v", r)
	}
	if a := asks(); len(a) != 0 {
		t.Fatalf("an ask that is a rule is shown twice: %+v", a)
	}
	// The Vagrantfile changes the machine port it asks for: the allowance was for the old one, the rule ends, and the new ask waits.
	spec = specWith(api.TailnetFunnelSpec{PublicPort: 443, MachinePort: 9090})
	s.SyncSpec(ctx, "shop", &spec)
	if p, _ := s.Policy(); len(p.Machines[0].Funnel) != 0 {
		t.Fatalf("the rule outlived the ask: %+v", p.Machines[0].Funnel)
	}
	if a := asks(); len(a) != 1 || a[0].MachinePort != 9090 || a[0].State != api.FunnelAskPending {
		t.Fatalf("%+v", a)
	}
	// A rule that a person opened by hand does not depend on the Vagrantfile.
	openRule(t, s, 8443, 3000)
	spec = specWith()
	s.SyncSpec(ctx, "shop", &spec)
	if p, _ := s.Policy(); len(p.Machines[0].Funnel) != 1 || p.Machines[0].Funnel[0].PublicPort != 8443 {
		t.Fatalf("%+v", p.Machines[0].Funnel)
	}
	if a := asks(); len(a) != 0 {
		t.Fatalf("%+v", a)
	}
}

func TestAnAskCanBeDeclinedAndTheAnswerIsKept(t *testing.T) {
	f := newFake()
	s, c, dir := member(t, f, api.TailnetRequest{})
	ctx := context.Background()
	spec := specWith(api.TailnetFunnelSpec{PublicPort: 443, MachinePort: 8080})
	s.SyncSpec(ctx, "shop", &spec)
	if err := s.DeclineFunnel(ctx, "shop", "web", 8443, "web"); err == nil {
		t.Fatal("declined an ask that is not there")
	}
	if err := s.DeclineFunnel(ctx, "shop", "web", 443, "web"); err != nil {
		t.Fatal(err)
	}
	if a := s.Overview(ctx).FunnelRequests; len(a) != 1 || a[0].State != api.FunnelAskDeclined {
		t.Fatalf("%+v", a)
	}
	// Kept across a restart of the daemon; the specs are read again then.
	s2, _, _ := reopen(t, f, dir, "", c)
	s2.SyncAll(ctx, specs{envs: map[string]api.EnvironmentSpec{"shop": spec}})
	say(s2, f, "")
	if a := s2.Overview(ctx).FunnelRequests; len(a) != 1 || a[0].State != api.FunnelAskDeclined {
		t.Fatalf("%+v", a)
	}
	// A person can still allow what was declined.
	if r := openRule(t, s2, 443, 8080); r.Source != api.FunnelByVagrantfile {
		t.Fatalf("%+v", r)
	}
	// The ask going away forgets the decline: when it comes back it asks again.
	other := specWith()
	s2.SyncSpec(ctx, "shop", &other)
	s2.SyncSpec(ctx, "shop", &spec)
	if err := s2.CloseFunnel(ctx, "shop", "web", 443, "web"); err != nil {
		t.Fatal(err)
	}
	if a := s2.Overview(ctx).FunnelRequests; len(a) != 1 || a[0].State != api.FunnelAskPending {
		t.Fatalf("%+v", a)
	}
}

// A daemon that forbids Funnel: nothing is opened, the asks say so, and rules that the file held are closed at the start.
func TestFunnelCanBeForbiddenForTheWholeDaemon(t *testing.T) {
	f := newFake()
	s, c, dir := member(t, f, api.TailnetRequest{})
	openRule(t, s, 443, 8080)
	s2, err := Open(Options{Path: filepath.Join(dir, "tailnet.json"), Engine: f, Now: c.now, FunnelForbidden: true})
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	if p, _ := s2.Policy(); len(p.Machines[0].Funnel) != 0 {
		t.Fatal("a daemon that forbids Funnel starts with a rule")
	}
	say(s2, f, "")
	_, err = s2.OpenFunnel(ctx, "shop", "web", 443, api.TailnetFunnelRequest{MachinePort: 8080, ConfirmURL: webURL}, "socket")
	wantCode(t, err, api.CodeFunnelForbidden)
	spec := specWith(api.TailnetFunnelSpec{PublicPort: 443, MachinePort: 8080})
	s2.SyncSpec(ctx, "shop", &spec)
	o := s2.Overview(ctx)
	if !o.FunnelForbidden || len(o.FunnelRequests) != 1 || o.FunnelRequests[0].State != api.FunnelAskForbidden {
		t.Fatalf("%+v", o)
	}
	if b, _ := os.ReadFile(filepath.Join(dir, "tailnet.json")); strings.Contains(string(b), "public_port") {
		t.Fatalf("the file still has a rule:\n%s", b)
	}
}

func TestFunnelPortSaysTheAddressTheNoticeAndWhatStandsThere(t *testing.T) {
	f := newFake()
	s, _, _ := open(t, f)
	ctx := context.Background()
	if _, err := s.Enable(ctx, "shop", "web", api.TailnetRequest{}); err != nil {
		t.Fatal(err)
	}
	g, err := s.FunnelPort(ctx, "shop", "web", 443)
	if err != nil || g.URL != "" || g.Notice != api.FunnelNotice {
		t.Fatalf("before the device is up: %+v %v", g, err)
	}
	say(s, f, "")
	spec := specWith(api.TailnetFunnelSpec{PublicPort: 8443, MachinePort: 3000})
	s.SyncSpec(ctx, "shop", &spec)
	g, _ = s.FunnelPort(ctx, "shop", "web", 8443)
	if g.URL != "https://web-shop.tail1234.ts.net:8443/" || g.Ask == nil || g.Rule != nil {
		t.Fatalf("%+v", g)
	}
	openRule(t, s, 8443, 3000)
	g, _ = s.FunnelPort(ctx, "shop", "web", 8443)
	if g.Rule == nil || g.Ask != nil || g.Rule.MachinePort != 3000 {
		t.Fatalf("%+v", g)
	}
	if _, err := s.FunnelPort(ctx, "shop", "nope", 443); err == nil {
		t.Fatal("a machine that does not exist")
	}
	if _, err := s.FunnelPort(ctx, "shop", "web", 80); err == nil {
		t.Fatal("a port that Funnel does not serve")
	}
}
