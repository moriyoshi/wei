package tailnet

import (
	"context"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/moriyoshi/wei/api"
	"github.com/moriyoshi/wei/internal/changelog"
	"github.com/moriyoshi/wei/internal/narrow"
)

// logged opens a service whose change log we can read: the machine shop/web is a member with its device up.
func logged(t *testing.T, req api.TailnetRequest) (*Service, *fakeMachines, *changelog.Log, string, *clock) {
	t.Helper()
	f := newFake()
	dir := t.TempDir()
	c := &clock{t: time.Unix(1_700_000_000, 0)}
	cl, err := changelog.Open(changelog.Options{Now: c.now})
	if err != nil {
		t.Fatal(err)
	}
	s, err := Open(Options{Path: filepath.Join(dir, "tailnet.json"), Engine: f, Now: c.now, Changes: cl})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.Enable(context.Background(), "shop", "web", req); err != nil {
		t.Fatal(err)
	}
	say(s, f, "")
	return s, f, cl, dir, c
}

// funnelLines are the Funnel entries of the change log, oldest first.
func funnelLines(t *testing.T, cl *changelog.Log) []api.ChangeEntry {
	t.Helper()
	l, err := cl.List(changelog.Query{Kinds: []string{api.ChangeFunnel}, Limit: 500})
	if err != nil {
		t.Fatal(err)
	}
	out := l.Entries
	for i, j := 0, len(out)-1; i < j; i, j = i+1, j-1 {
		out[i], out[j] = out[j], out[i]
	}
	return out
}

func wantLine(t *testing.T, e api.ChangeEntry, action, by, class, outcome string, in ...string) {
	t.Helper()
	if e.Kind != api.ChangeFunnel || e.Action != action || e.By != by || e.ByClass != class || e.Outcome != outcome || e.Environment != "shop" ||
		e.Subject != "web" || len(e.Machines) != 1 || e.Machines[0] != "web" {
		t.Fatalf("want funnel %s by %s (%s), %s, of shop/web: %+v", action, by, class, outcome, e)
	}
	for _, w := range in {
		if !strings.Contains(e.Detail, w) {
			t.Fatalf("the detail %q lacks %q", e.Detail, w)
		}
	}
}

// A person's open, close and decline are lines of the change log, by the way they came in, with the ports, the confirmed address and the source.
func TestAPersonsFunnelActsAreInTheChangeLog(t *testing.T) {
	s, _, cl, _, _ := logged(t, api.TailnetRequest{})
	ctx := context.Background()
	// A refused request writes nothing.
	if _, err := s.OpenFunnel(ctx, "shop", "web", 443, api.TailnetFunnelRequest{MachinePort: 8080, ConfirmURL: "nope"}, "web"); err == nil {
		t.Fatal("opened with a wrong address")
	}
	if n := len(funnelLines(t, cl)); n != 0 {
		t.Fatalf("a refused request wrote %d lines", n)
	}
	openRule(t, s, 8443, 3000) // by "socket"
	if _, err := s.OpenFunnel(ctx, "shop", "web", 443, api.TailnetFunnelRequest{MachinePort: 8080, ConfirmURL: webURL}, "web"); err != nil {
		t.Fatal(err)
	}
	if err := s.CloseFunnel(ctx, "shop", "web", 443, "incus"); err != nil {
		t.Fatal(err)
	}
	// Closing what is not open is not an act.
	if err := s.CloseFunnel(ctx, "shop", "web", 10000, "web"); err != nil {
		t.Fatal(err)
	}
	spec := specWith(api.TailnetFunnelSpec{PublicPort: 10000, MachinePort: 9000})
	s.SyncSpec(ctx, "shop", &spec)
	if err := s.DeclineFunnel(ctx, "shop", "web", 10000, "web"); err != nil {
		t.Fatal(err)
	}
	l := funnelLines(t, cl)
	if len(l) != 4 {
		t.Fatalf("%d lines: %+v", len(l), l)
	}
	wantLine(t, l[0], "open", "socket", api.ByPerson, api.OutcomeOK, "public port 8443", "machine port 3000", "https://web-shop.tail1234.ts.net:8443/", "source person")
	wantLine(t, l[1], "open", "web", api.ByPerson, api.OutcomeOK, "public port 443", "machine port 8080", "address "+webURL, "source person")
	wantLine(t, l[2], "close", "incus", api.ByPerson, api.OutcomeOK, "public port 443", "machine port 8080", webURL)
	wantLine(t, l[3], "decline", "web", api.ByPerson, api.OutcomeOK, "public port 10000", "machine port 9000", "source vagrantfile")
	// An open on a Vagrantfile's ask says so.
	if _, err := s.OpenFunnel(ctx, "shop", "web", 10000, api.TailnetFunnelRequest{MachinePort: 9000, ConfirmURL: api.FunnelURL("web-shop", "tail1234.ts.net", 10000)}, "web"); err != nil {
		t.Fatal(err)
	}
	l = funnelLines(t, cl)
	wantLine(t, l[4], "open", "web", api.ByPerson, api.OutcomeOK, "public port 10000", "source vagrantfile")
	// The address in a line is the one the daemon computed, whatever way it was typed.
	if _, err := s.OpenFunnel(ctx, "shop", "web", 443, api.TailnetFunnelRequest{MachinePort: 8080, ConfirmURL: "HTTPS://WEB-SHOP.TAIL1234.TS.NET"}, "web"); err != nil {
		t.Fatal(err)
	}
	if err := s.CloseFunnel(ctx, "shop", "web", 443, "web"); err != nil {
		t.Fatal(err)
	}
	l = funnelLines(t, cl)
	for _, e := range l[5:] {
		if !strings.Contains(e.Detail, "address "+webURL) && e.Action == "open" || !strings.Contains(e.Detail, webURL) || strings.Contains(e.Detail, "WEB-SHOP") {
			t.Fatalf("%q", e.Detail)
		}
	}
	if len(l) != 7 {
		t.Fatalf("%d lines", len(l))
	}
	// Nothing of a visitor is a field of the program's report, so nothing can be in a line; the lines hold only these words.
	for _, e := range l {
		if strings.Contains(e.Detail, "visitor") {
			t.Fatalf("%q", e.Detail)
		}
	}
}

// The endings that nobody chose are lines too, by the daemon, each with its reason.
func TestFunnelEndingsByTheDaemonAreInTheChangeLog(t *testing.T) {
	ctx := context.Background()
	why := func(t *testing.T, cl *changelog.Log, reason string) {
		t.Helper()
		l := funnelLines(t, cl)
		last := l[len(l)-1]
		wantLine(t, last, "close", api.ByDaemon, api.ByDaemon, api.OutcomeOK, "public port 443", "machine port 8080", webURL, "source person", reason)
	}
	t.Run("made again", func(t *testing.T) {
		s, f, cl, _, _ := logged(t, api.TailnetRequest{})
		openRule(t, s, 443, 8080)
		f.id["shop/web"] = "u2"
		s.pruneFunnel(ctx)
		why(t, cl, "made again")
	})
	t.Run("destroyed", func(t *testing.T) {
		s, _, cl, _, _ := logged(t, api.TailnetRequest{})
		openRule(t, s, 443, 8080)
		s.MachineGone("shop", "web")
		why(t, cl, "destroyed")
	})
	t.Run("environment deleted", func(t *testing.T) {
		s, _, cl, _, _ := logged(t, api.TailnetRequest{})
		openRule(t, s, 443, 8080)
		s.EnvironmentGone("shop")
		why(t, cl, "environment was deleted")
	})
	t.Run("membership off", func(t *testing.T) {
		s, _, cl, _, _ := logged(t, api.TailnetRequest{})
		openRule(t, s, 443, 8080)
		if err := s.Disable(ctx, "shop", "web"); err != nil {
			t.Fatal(err)
		}
		why(t, cl, "taken off the tailnet")
	})
	t.Run("feature off", func(t *testing.T) {
		s, _, cl, _, _ := logged(t, api.TailnetRequest{})
		openRule(t, s, 443, 8080)
		s.CloseAllFunnel()
		why(t, cl, "feature was turned off")
	})
	t.Run("feature off at the start", func(t *testing.T) {
		s, _, cl, dir, _ := logged(t, api.TailnetRequest{})
		openRule(t, s, 443, 8080)
		if n, err := ForgetFunnel(filepath.Join(dir, "tailnet.json"), cl); err != nil || n != 1 {
			t.Fatalf("%d %v", n, err)
		}
		why(t, cl, "feature is off")
		if n, _ := ForgetFunnel(filepath.Join(dir, "tailnet.json"), cl); n != 0 || len(funnelLines(t, cl)) != 2 {
			t.Fatal("a second pass wrote a line")
		}
	})
	t.Run("forbid", func(t *testing.T) {
		s, f, cl, dir, c := logged(t, api.TailnetRequest{})
		openRule(t, s, 443, 8080)
		if _, err := Open(Options{Path: filepath.Join(dir, "tailnet.json"), Engine: f, Now: c.now, FunnelForbidden: true, Changes: cl}); err != nil {
			t.Fatal(err)
		}
		why(t, cl, "tailscale.funnel forbids")
	})
	t.Run("the Vagrantfile stops asking", func(t *testing.T) {
		s, _, cl, _, _ := logged(t, api.TailnetRequest{})
		spec := specWith(api.TailnetFunnelSpec{PublicPort: 443, MachinePort: 8080})
		s.SyncSpec(ctx, "shop", &spec)
		openRule(t, s, 443, 8080)
		none := specWith()
		s.SyncSpec(ctx, "shop", &none)
		l := funnelLines(t, cl)
		wantLine(t, l[len(l)-1], "close", api.ByDaemon, api.ByDaemon, api.OutcomeOK, "public port 443", "source vagrantfile", "no longer asks")
	})
}

// The host program giving up on a rule is a failed line by the daemon, once for each time a person opened the rule.
func TestFunnelErrorAfterRetriesIsInTheChangeLogOnce(t *testing.T) {
	s, f, cl, _, _ := logged(t, api.TailnetRequest{})
	openRule(t, s, 443, 8080)
	p, _ := s.Policy()
	rev := p.Machines[0].Funnel[0].Rev
	say(s, f, "", narrow.FunnelStatus{PublicPort: 443, Rev: rev, State: narrow.FunnelStatusUp})
	if n := len(funnelLines(t, cl)); n != 1 {
		t.Fatalf("up wrote a line: %d", n)
	}
	for range 3 {
		say(s, f, "", narrow.FunnelStatus{PublicPort: 443, Rev: rev, State: narrow.FunnelStatusError, Message: "the tailnet does not allow Funnel for this device"})
	}
	l := funnelLines(t, cl)
	if len(l) != 2 {
		t.Fatalf("%d lines: %+v", len(l), l)
	}
	wantLine(t, l[1], "error", api.ByDaemon, api.ByDaemon, api.OutcomeFailed, "public port 443", "machine port 8080", "source person", "the tailnet does not allow Funnel")
	// A status for a revision that is not the rule's is not about it.
	say(s, f, "", narrow.FunnelStatus{PublicPort: 443, Rev: rev - 1, State: narrow.FunnelStatusError, Message: "x"})
	say(s, f, "", narrow.FunnelStatus{PublicPort: 8443, Rev: rev, State: narrow.FunnelStatusError, Message: "x"})
	if n := len(funnelLines(t, cl)); n != 2 {
		t.Fatalf("a status of another rule wrote a line: %d", n)
	}
	// A person opens it again: a new revision, and the next failure is a line of its own.
	openRule(t, s, 443, 8080)
	p, _ = s.Policy()
	say(s, f, "", narrow.FunnelStatus{PublicPort: 443, Rev: p.Machines[0].Funnel[0].Rev, State: narrow.FunnelStatusError, Message: "again"})
	l = funnelLines(t, cl)
	if len(l) != 4 || l[3].Action != "error" || l[2].Action != "open" {
		t.Fatalf("%+v", l)
	}
}
