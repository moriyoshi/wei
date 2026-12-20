package egress_test

import (
	"crypto/tls"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	provapi "github.com/moriyoshi/wei/api"
	"github.com/moriyoshi/wei/internal/egress"
)

// What inspected connections do while the environment's certificate manager (the certs plugin) is not running: the leaves the daemon holds, still
// valid, are served (the default), an environment can opt out, nothing is renewed meanwhile and nothing is shown past its validity.

// shifted is a clock that a test moves forward.
type shifted struct{ by atomic.Int64 }

func (c *shifted) now() time.Time      { return time.Now().Add(time.Duration(c.by.Load())) }
func (c *shifted) add(d time.Duration) { c.by.Add(int64(d)) }

func TestCachedLeavesAreServedWhileThePluginIsDownAndOtherNamesAreRefused(t *testing.T) {
	// No wait (a name with no leaf is refused at once for a plugin that is stopped too: the wait has its own test).
	none := 0
	r := newIRig(t, true, func(o *egress.Options) { o.Config.InspectWaitSeconds = &none })
	r.inspectRule(provapi.EgressRuleRequest{})
	r.inspectRule(provapi.EgressRuleRequest{Host: "unvisited.example.org"})
	c := r.client()
	if st, _, _ := read(t, c, "GET", "https://api.example.org/before", nil); st != 200 {
		t.Fatalf("%d", st)
	}
	r.waitInspection("ok")
	if got := r.auth.Asked("api.example.org"); got != 1 {
		t.Fatalf("asked %d times", got)
	}

	for _, state := range []string{provapi.PluginError, provapi.PluginStopped} {
		r.auth.SetState("e", state)
		// A name that was visited keeps working, with the leaf it had, and the plugin is not asked.
		dialed := len(r.net.Dialed)
		c2 := r.client()
		c2.Transport.(*http.Transport).DisableKeepAlives = true
		if st, body, _ := read(t, c2, "GET", "https://api.example.org/during-"+state, nil); st != 200 || !strings.Contains(body, "during-"+state) {
			t.Fatalf("%s: %d %q", state, st, body)
		}
		if len(r.net.Dialed) == dialed {
			t.Fatalf("%s: the connection did not reach the server", state)
		}
		if got := r.auth.Asked("api.example.org"); got != 1 {
			t.Fatalf("%s: the plugin was asked for a leaf while it was down: %d", state, got)
		}
		// A name the daemon holds no leaf for is refused as it always was: the word, the reason, and the server is never reached.
		dialed = len(r.net.Dialed)
		st, h, body := r.connectTo("unvisited.example.org")
		if st != 503 || h.Get("X-Wei-Egress") != "inspection_down" || !strings.Contains(body, "certs") || !strings.Contains(body, "unvisited.example.org") {
			t.Fatalf("%s: %d %v %q", state, st, h, body)
		}
		if len(r.net.Dialed) != dialed {
			t.Fatalf("%s: the host connected to %v", state, r.net.Dialed[dialed:])
		}
	}

	// What a person sees says that the cache is serving.
	if a := r.svc.AuthorityOf("e"); a == nil || a.Ready || !a.ServingCached {
		t.Fatalf("%+v", a)
	}
	if ov := r.svc.Overview(); len(ov.Authorities) != 1 || !ov.Authorities[0].ServingCached {
		t.Fatalf("%+v", ov.Authorities)
	}
	m, _ := r.svc.MachineEgress("e", "web")
	if m.Inspection == nil || m.Inspection.State != provapi.InspectionDown || !strings.Contains(m.Inspection.Reason, "still carried") {
		t.Fatalf("%+v", m.Inspection)
	}
	// The line is written by the service's sync, which runs on its own: wait for it.
	waitFor(t, "the log says that the cache is serving", func() bool {
		for _, e := range r.svc.Log("e", time.Time{}, 100) {
			if strings.Contains(e.Detail, "certificate manager") && strings.Contains(e.Detail, "still carried") {
				return true
			}
		}
		return false
	})

	// It runs again: a name that was refused is made a leaf, and the plugin is asked for exactly that one.
	r.auth.SetState("e", provapi.PluginRunning)
	if a := r.svc.AuthorityOf("e"); !a.Ready || a.ServingCached {
		t.Fatalf("%+v", a)
	}
	if got := r.auth.Asked("api.example.org"); got != 1 {
		t.Fatalf("%d", got)
	}
}

func TestAnEnvironmentThatOptedOutRefusesEveryInspectedConnectionWhileThePluginIsDown(t *testing.T) {
	r := newIRig(t, true)
	r.inspectRule(provapi.EgressRuleRequest{})
	if st, _, _ := read(t, r.client(), "GET", "https://api.example.org/a", nil); st != 200 {
		t.Fatalf("%d", st)
	}
	if got := r.svc.InspectionSettings("e"); !got.ServeCachedLeaves {
		t.Fatalf("the default is to serve the cache: %+v", got)
	}
	if got, err := r.svc.SetInspectionSettings("e", false, "test"); err != nil || got.ServeCachedLeaves {
		t.Fatalf("%+v %v", got, err)
	}
	if env := r.svc.Environment("e"); env.Inspection.ServeCachedLeaves {
		t.Fatalf("%+v", env.Inspection)
	}
	// The change is in the change log of the environment, and the setting survives a restart of the daemon (it is kept with the rules).
	r.auth.SetState("e", provapi.PluginError)
	dialed := len(r.net.Dialed)
	st, h, body := r.connect()
	if st != 503 || h.Get("X-Wei-Egress") != "inspection_down" || !strings.Contains(body, "certs") {
		t.Fatalf("%d %v %q", st, h, body)
	}
	if len(r.net.Dialed) != dialed {
		t.Fatalf("the host connected to %v", r.net.Dialed[dialed:])
	}
	if a := r.svc.AuthorityOf("e"); a == nil || a.ServingCached {
		t.Fatalf("%+v", a)
	}
	m, _ := r.svc.MachineEgress("e", "web")
	if m.Inspection == nil || strings.Contains(m.Inspection.Reason, "still carried") || !strings.Contains(m.Inspection.Reason, "opted out") {
		t.Fatalf("%+v", m.Inspection)
	}
	// Opting back in serves the cache again.
	if _, err := r.svc.SetInspectionSettings("e", true, "test"); err != nil {
		t.Fatal(err)
	}
	if st, _, _ := read(t, r.client(), "GET", "https://api.example.org/b", nil); st != 200 {
		t.Fatalf("%d", st)
	}
	// Removing the environment removes the choice.
	if _, err := r.svc.SetInspectionSettings("e", false, "test"); err != nil {
		t.Fatal(err)
	}
	r.svc.ForgetEnvironment("e")
	if got := r.svc.InspectionSettings("e"); !got.ServeCachedLeaves {
		t.Fatalf("the choice outlived the environment: %+v", got)
	}
}

func TestTheOptOutIsKeptWithTheRules(t *testing.T) {
	dir := t.TempDir()
	open := func() *egress.Policy {
		p, err := egress.OpenPolicy(dir+"/egress.json", egress.Config{Enabled: true, Ask: true}, egress.NewRefuserWith(func() []netipPrefix { return nil }), nil)
		if err != nil {
			t.Fatal(err)
		}
		return p
	}
	p := open()
	if p.StrictInspection("e") {
		t.Fatal("strict by default")
	}
	if ch, err := p.SetStrictInspection("e", true); err != nil || !ch {
		t.Fatal(ch, err)
	}
	if ch, err := p.SetStrictInspection("e", true); err != nil || ch {
		t.Fatal("nothing changed, and it said so", ch, err)
	}
	if q := open(); !q.StrictInspection("e") || q.StrictInspection("other") {
		t.Fatal("not kept")
	}
	p.Forget("e")
	if q := open(); q.StrictInspection("e") {
		t.Fatal("kept after the environment was forgotten")
	}
}

func TestACachedLeafIsNotRenewedNorShownPastItsValidityWhilePluginIsDown(t *testing.T) {
	clk := &shifted{}
	r := newIRig(t, true, func(o *egress.Options) { o.Now = clk.now })
	r.inspectRule(provapi.EgressRuleRequest{})
	if st, _, _ := read(t, r.client(), "GET", "https://api.example.org/a", nil); st != 200 {
		t.Fatalf("%d", st)
	}
	r.auth.SetState("e", provapi.PluginError)

	// Past half of its life (when the daemon would renew it), with the plugin down: the leaf is served as it is, and nobody asks for another.
	clk.add(14 * time.Hour)
	c := r.client()
	c.Transport.(*http.Transport).DisableKeepAlives = true
	if st, _, _ := read(t, c, "GET", "https://api.example.org/old", nil); st != 200 {
		t.Fatalf("a leaf with 10 hours to go: %d", st)
	}
	if got := r.auth.Asked("api.example.org"); got != 1 {
		t.Fatalf("it was renewed while the plugin was down: %d", got)
	}

	// A minute from its end: not shown (the client would see it end), and not renewed.
	clk.add(9*time.Hour + 59*time.Minute)
	dialed := len(r.net.Dialed)
	st, h, body := r.connect()
	if st != 503 || h.Get("X-Wei-Egress") != "inspection_down" || !strings.Contains(body, "still valid") {
		t.Fatalf("%d %v %q", st, h, body)
	}
	if len(r.net.Dialed) != dialed || r.auth.Asked("api.example.org") != 1 {
		t.Fatalf("it went on: %v asked %d", r.net.Dialed[dialed:], r.auth.Asked("api.example.org"))
	}

	// Past its end: refused too, and when the plugin runs again it is made anew.
	clk.add(2 * time.Hour)
	if st, _, _ := r.connect(); st != 503 {
		t.Fatalf("an expired leaf was shown: %d", st)
	}
	r.auth.SetState("e", provapi.PluginRunning)
	if st, _, _ := read(t, r.client(), "GET", "https://api.example.org/new", nil); st != 200 {
		t.Fatalf("%d", st)
	}
	if got := r.auth.Asked("api.example.org"); got != 2 {
		t.Fatalf("asked %d times", got)
	}
}

func TestAPluginThatIsTurnedOffServesNothingFromTheCache(t *testing.T) {
	r := newIRig(t, true)
	r.inspectRule(provapi.EgressRuleRequest{})
	if st, _, _ := read(t, r.client(), "GET", "https://api.example.org/a", nil); st != 200 {
		t.Fatalf("%d", st)
	}
	r.auth.Disable("e")
	st, h, body := r.connect()
	if st != 503 || h.Get("X-Wei-Egress") != "inspection_down" || !strings.Contains(body, "wei plugin enable certs") {
		t.Fatalf("%d %v %q", st, h, body)
	}
	// Turned on again, the cache of before is gone: the plugin may have made another root meanwhile.
	r.auth.Enable("e")
	waitFor(t, "the cache to be forgotten", func() bool {
		c := r.client()
		c.Transport.(*http.Transport).DisableKeepAlives = true
		st, _, _ := read(t, c, "GET", "https://api.example.org/b", nil)
		return st == 200 && r.auth.Asked("api.example.org") == 2
	})
}

func TestTheWaitForAPluginThatIsStartingIsASettingAndZeroRefusesAtOnce(t *testing.T) {
	zero, two := 0, 2
	for _, c := range []struct {
		name string
		wait *int
		min  time.Duration
		max  time.Duration
	}{{"zero", &zero, 0, 1500 * time.Millisecond}, {"two seconds", &two, 1900 * time.Millisecond, 8 * time.Second}} {
		t.Run(c.name, func(t *testing.T) {
			r := newIRig(t, true, func(o *egress.Options) { o.Config.InspectWaitSeconds = c.wait })
			r.inspectRule(provapi.EgressRuleRequest{})
			r.waitInspection("ok")
			r.auth.SetState("e", provapi.PluginStarting)
			start := time.Now()
			st, h, _ := r.connect()
			took := time.Since(start)
			if st != 503 || h.Get("X-Wei-Egress") != "inspection_down" || took < c.min || took > c.max {
				t.Fatalf("%d %v after %v", st, h, took)
			}
			if got := r.svc.Overview().Settings.InspectWaitSeconds; got != *c.wait {
				t.Fatalf("the overview says %d", got)
			}
		})
	}
	// Nothing said: 30 seconds, and the overview says so.
	r := newIRig(t, true)
	if got := r.svc.Overview().Settings.InspectWaitSeconds; got != 30 {
		t.Fatalf("%d", got)
	}
}

func TestACachedNameIsNotWaitedForWhileThePluginIsStarting(t *testing.T) {
	r := newIRig(t, true)
	r.inspectRule(provapi.EgressRuleRequest{})
	if st, _, _ := read(t, r.client(), "GET", "https://api.example.org/a", nil); st != 200 {
		t.Fatalf("%d", st)
	}
	r.auth.SetState("e", provapi.PluginStarting)
	start := time.Now()
	c := r.client()
	c.Transport.(*http.Transport).DisableKeepAlives = true
	if st, _, _ := read(t, c, "GET", "https://api.example.org/b", nil); st != 200 || time.Since(start) > 5*time.Second {
		t.Fatalf("%d after %v", st, time.Since(start))
	}
}

// Turning certs on is a decision about the plugin and nothing else: no rule that inspects is made or proposed because of it (the offer at the
// refusal of an inspect rule only turns the plugin on; the person adds the rule again).
func TestTurningCertsOnNeverMakesOrProposesARuleThatInspects(t *testing.T) {
	r := newIRig(t, true)
	r.auth.Disable("e")
	if _, err := r.svc.AddRule("e", provapi.EgressRuleRequest{Host: "plain.example.org", Ports: []int{80}, Protocol: "http"}, "test"); err != nil {
		t.Fatal(err)
	}
	// A Vagrantfile that wants inspection is refused while certs is off, and that leaves nothing behind either.
	_ = r.svc.SyncSpec("e", map[string][]provapi.EgressRuleSpec{"web": {{Host: "api.example.org", Ports: []int{443}, Inspect: true}}}, nil)
	before := r.svc.Rules("e")
	r.auth.Enable("e")
	time.Sleep(600 * time.Millisecond) // several looks at the machines
	after := r.svc.Rules("e")
	if len(after) != len(before) {
		t.Fatalf("rules before %d, after %d", len(before), len(after))
	}
	for _, rule := range after {
		if rule.Inspect {
			t.Fatalf("a rule that inspects appeared: %+v", rule)
		}
	}
	if p := r.svc.PendingOf("e"); len(p) != 0 {
		t.Fatalf("a question appeared: %+v", p)
	}
	if env := r.svc.Environment("e"); env.Authority != nil {
		t.Fatalf("no rule inspects, so there is no authority to speak of: %+v", env.Authority)
	}
}

// While the plugin is down a connection is either inspected with the cached leaf, or refused: it is never passed through unopened. What shows it: the
// program that trusts only the real server's certificate can't complete a handshake (the host's own leaf is what answers), the rule's method limit and
// the header the host adds still apply, and an uncached name is refused before the server is dialled.
func TestNothingPassesThroughUnopenedWhileThePluginIsDown(t *testing.T) {
	none := 0
	r := newIRig(t, true, func(o *egress.Options) { o.Config.InspectWaitSeconds = &none })
	r.inspectRule(provapi.EgressRuleRequest{Methods: []string{"GET"}, Credentials: []provapi.EgressCredentialRequest{{Header: "Authorization", Value: hostSecret}}})
	r.inspectRule(provapi.EgressRuleRequest{Host: "unvisited.example.org"})
	if st, _, _ := read(t, r.client(), "GET", "https://api.example.org/before", nil); st != 200 {
		t.Fatalf("%d", st)
	}
	for _, state := range []string{provapi.PluginError, provapi.PluginStopped, provapi.PluginStarting} {
		r.auth.SetState("e", state)
		// The program that trusts what the real server shows (and not the environment's CA) is not let through: the host answers with its own leaf.
		strangers := &http.Client{Timeout: 10 * time.Second, Transport: &http.Transport{
			Proxy:           r.client().Transport.(*http.Transport).Proxy,
			TLSClientConfig: &tls.Config{RootCAs: r.roots}, DisableKeepAlives: true,
		}}
		if _, err := strangers.Get("https://api.example.org/direct"); err == nil {
			t.Fatalf("%s: a program that trusts the server's own certificate got through: the connection was not inspected", state)
		}
		// The program that trusts the environment's CA is inspected: the rule's limits and the host's header hold.
		c := r.client()
		c.Transport.(*http.Transport).DisableKeepAlives = true
		st, body, _ := read(t, c, "GET", "https://api.example.org/in-"+state, nil)
		if st != 200 || !strings.HasSuffix(body, "auth="+hostSecret) {
			t.Fatalf("%s: %d %q: the header the host adds is missing, so the request was not inspected", state, st, body)
		}
		if st, _, _ := read(t, c, "POST", "https://api.example.org/in-"+state, nil); st != 403 {
			t.Fatalf("%s: the rule's method limit did not hold: %d", state, st)
		}
		// A name with no leaf is refused before the server is dialled, at once (nothing to wait for).
		dialed := len(r.net.Dialed)
		start := time.Now()
		if st, h, _ := r.connectTo("unvisited.example.org"); st != 503 || h.Get("X-Wei-Egress") != "inspection_down" || time.Since(start) > 3*time.Second {
			t.Fatalf("%s: %d %v after %v", state, st, h, time.Since(start))
		}
		if len(r.net.Dialed) != dialed {
			t.Fatalf("%s: the host connected to %v", state, r.net.Dialed[dialed:])
		}
	}
	for _, rq := range r.origin.all() {
		if rq.Method == "POST" || rq.Path == "/direct" {
			t.Fatalf("the server saw %+v", rq)
		}
	}
}
