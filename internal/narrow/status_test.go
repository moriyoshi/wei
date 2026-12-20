package narrow_test

import (
	"context"
	"net"
	"net/http"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/moriyoshi/wei/api"
	agentapi "github.com/moriyoshi/wei/internal/agent/api"
	"github.com/moriyoshi/wei/internal/narrow"
)

type recorder struct {
	mu     sync.Mutex
	seen   int
	report []narrow.StatusReport
}

func (r *recorder) Seen() { r.mu.Lock(); r.seen++; r.mu.Unlock() }
func (r *recorder) Report(s narrow.StatusReport) {
	r.mu.Lock()
	r.report = append(r.report, s)
	r.mu.Unlock()
}

func setupHooks(t *testing.T, fe *fakeEngine, rules ...narrow.Rule) (*narrow.Client, *recorder) {
	t.Helper()
	rec := &recorder{}
	h := narrow.New(narrow.Options{Engine: fe, Hooks: rec, Policy: func() (narrow.Policy, error) { return narrow.Policy{Machines: rules}, nil }})
	sock := filepath.Join(t.TempDir(), "n.sock")
	ln, err := net.Listen("unix", sock)
	if err != nil {
		t.Fatal(err)
	}
	srv := &http.Server{Handler: h}
	go srv.Serve(ln)
	t.Cleanup(func() { srv.Close() })
	return narrow.NewClient(sock), rec
}

func TestAskingForTheMachinesIsHeard(t *testing.T) {
	fe := &fakeEngine{state: api.StateRunning}
	c, rec := setupHooks(t, fe, linked)
	if _, err := c.List(context.Background()); err != nil {
		t.Fatal(err)
	}
	if rec.seen != 1 {
		t.Fatalf("seen %d times", rec.seen)
	}
}

func TestStatusOfMachinesThatAreNotEnabledIsNotPassedOn(t *testing.T) {
	fe := &fakeEngine{state: api.StateRunning}
	c, rec := setupHooks(t, fe, linked)
	err := c.PutStatus(context.Background(), narrow.StatusReport{Tailnet: "x.ts.net", Machines: []narrow.MachineStatus{
		{Env: "shop", Machine: "web", ID: "i1", State: "up", IP4: "100.64.0.5", DNS: "systemd-resolved"},
		{Env: "shop", Machine: "db", ID: "i9", State: "up"},
	}})
	if err != nil {
		t.Fatal(err)
	}
	if len(rec.report) != 1 || len(rec.report[0].Machines) != 1 || rec.report[0].Machines[0].Machine != "web" || rec.report[0].Tailnet != "x.ts.net" {
		t.Fatalf("passed on: %+v", rec.report)
	}
}

func TestStatusIsCheckedAndCleaned(t *testing.T) {
	fe := &fakeEngine{state: api.StateRunning}
	c, rec := setupHooks(t, fe, linked)
	ctx := context.Background()
	for name, m := range map[string]narrow.MachineStatus{
		"a state that does not exist": {Env: "shop", Machine: "web", State: "halted"},
		"an address outside the net":  {Env: "shop", Machine: "web", State: "up", IP4: "10.0.0.1"},
		"not an address":              {Env: "shop", Machine: "web", State: "up", IP6: "nope"},
	} {
		err := c.PutStatus(ctx, narrow.StatusReport{Machines: []narrow.MachineStatus{m}})
		refusedWith(t, err, http.StatusBadRequest, "machines")
		_ = name
	}
	if len(rec.report) != 0 {
		t.Fatalf("something wrong was passed on: %+v", rec.report)
	}
	long := strings.Repeat("x", 1000)
	err := c.PutStatus(ctx, narrow.StatusReport{Machines: []narrow.MachineStatus{{Env: "shop", Machine: "web", State: "error", Message: "bad\x1b[31m\nline " + long}}})
	if err != nil {
		t.Fatal(err)
	}
	got := rec.report[0].Machines[0].Message
	if strings.ContainsAny(got, "\x1b\n") || len([]rune(got)) > 300 {
		t.Fatalf("message not cleaned: %q", got)
	}
}

func TestSessionsNeedTheSSHChoice(t *testing.T) {
	noSSH := web
	noSSH.SSH = false
	c, _ := setup(t, noSSH)
	_, err := c.OpenSession(context.Background(), "shop", "web", narrow.SessionRequest{Cmd: "id"})
	refusedWith(t, err, http.StatusForbidden, "ssh")
}

func TestListTellsWhetherSSHIsOn(t *testing.T) {
	noSSH := web
	noSSH.SSH = false
	for _, tc := range []struct {
		r    narrow.Rule
		want bool
	}{{web, true}, {noSSH, false}} {
		c, _ := setup(t, tc.r)
		l, err := c.List(context.Background())
		if err != nil || len(l) != 1 || l[0].SSH != tc.want {
			t.Fatalf("%+v %v", l, err)
		}
	}
}

type reportingEngine struct{ *fakeEngine }

func (reportingEngine) LinkStatus(context.Context, string, string) (agentapi.LinkStatus, error) {
	return agentapi.LinkStatus{DNS: "systemd-resolved", Warnings: []string{"one\nthing"}}, nil
}

func TestLinkAnswerCarriesWhatTheAgentSaidAboutNames(t *testing.T) {
	fe := &fakeEngine{state: api.StateRunning}
	h := narrow.New(narrow.Options{Engine: reportingEngine{fe}, Policy: func() (narrow.Policy, error) { return narrow.Policy{Machines: []narrow.Rule{linked}}, nil }})
	sock := filepath.Join(t.TempDir(), "n.sock")
	ln, err := net.Listen("unix", sock)
	if err != nil {
		t.Fatal(err)
	}
	srv := &http.Server{Handler: h}
	go srv.Serve(ln)
	defer srv.Close()
	conn, info, err := narrow.NewClient(sock).OpenLinkInfo(context.Background(), "shop", "web", narrow.LinkRequest{Addrs: []string{"100.64.0.5"}})
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	if info.DNS != "systemd-resolved" || info.Warnings != "one thing" {
		t.Fatalf("%+v", info)
	}
}

// The label that the daemon chose is what the program gets; without one it is the plain label. The name the network
// assigned comes back through the status, cleaned.
func TestTheDeviceLabelIsTheRulesAndTheAssignedNameIsPassedOn(t *testing.T) {
	r := linked
	r.Machine, r.Node = "Web_1", "web-1-shop-ab12cd"
	fe := &fakeEngine{state: api.StateRunning}
	c, rec := setupHooks(t, fe, r)
	l, err := c.List(context.Background())
	if err != nil || len(l) != 1 || l[0].Node != "web-1-shop-ab12cd" {
		t.Fatalf("%+v %v", l, err)
	}
	r.Node = ""
	c2, _ := setupHooks(t, fe, r)
	if l, err = c2.List(context.Background()); err != nil || l[0].Node != "web-1-shop" {
		t.Fatalf("without a label the plain one: %+v %v", l, err)
	}
	if err := c.PutStatus(context.Background(), narrow.StatusReport{Machines: []narrow.MachineStatus{
		{Env: "shop", Machine: "Web_1", ID: "i1", State: "up", Assigned: "web-1-shop-ab12cd-1\n"}}}); err != nil {
		t.Fatal(err)
	}
	if got := rec.report[0].Machines[0].Assigned; got != "web-1-shop-ab12cd-1" {
		t.Fatalf("assigned: %q", got)
	}
}
