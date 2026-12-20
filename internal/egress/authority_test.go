package egress_test

import (
	"bufio"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	provapi "github.com/moriyoshi/wei/api"
	"github.com/moriyoshi/wei/internal/certauth"
	"github.com/moriyoshi/wei/internal/egress"
)

// HTTPS inspection with the environment's certificate manager (the certs plugin) as the authority: the daemon keeps no CA of its own.

// connectRefusal opens a connection through the machine's proxy to the server and returns what the proxy answers to the CONNECT.
func (r *irig) connect() (int, http.Header, string) { return r.connectTo("api.example.org") }

func (r *irig) connectTo(host string) (int, http.Header, string) {
	r.t.Helper()
	c, err := net.Dial("tcp", r.guest.ProxyAddr())
	if err != nil {
		r.t.Fatal(err)
	}
	defer c.Close()
	_ = c.SetDeadline(time.Now().Add(30 * time.Second))
	fmt.Fprintf(c, "CONNECT %s:443 HTTP/1.1\r\nHost: %s:443\r\n\r\n", host, host)
	resp, err := http.ReadResponse(bufio.NewReader(c), nil)
	if err != nil {
		r.t.Fatal(err)
	}
	b, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
	return resp.StatusCode, resp.Header, string(b)
}

func TestARuleThatInspectsIsRefusedWhereTheCertsPluginIsNotOn(t *testing.T) {
	r := newIRig(t, true)
	r.auth.Disable("e")
	_, err := r.svc.AddRule("e", provapi.EgressRuleRequest{Host: "api.example.org", Ports: []int{443}, Inspect: true}, "test")
	var ref *egress.RefusedError
	if err == nil || !errorsAs(err, &ref) || ref.Field != "inspect" || ref.Code != "plugin_off" || !strings.Contains(ref.Why, "certs") {
		t.Fatalf("%v", err)
	}
	// A rule that does not inspect is not the plugin's business.
	if _, err := r.svc.AddRule("e", provapi.EgressRuleRequest{Host: "api.example.org", Ports: []int{443}}, "test"); err != nil {
		t.Fatal(err)
	}
	// The spec's rules are refused the same way (the Vagrantfile is validated with the option, and a rule that gets past is not kept).
	if why := r.svc.InspectUnavailable("e"); !strings.Contains(why, "certs") {
		t.Fatalf("%q", why)
	}
	probs := r.svc.SyncSpec("e", map[string][]provapi.EgressRuleSpec{"web": {{Host: "other.example.org", Ports: []int{443}, Inspect: true}}}, nil)
	if len(probs) != 1 || !strings.Contains(probs[0].Error(), "certs") {
		t.Fatalf("%v", probs)
	}
	for _, rule := range r.svc.Rules("e") {
		if rule.Inspect {
			t.Fatalf("a rule that inspects was kept: %+v", rule)
		}
	}
	// Turned on, the same rule is made.
	r.auth.Enable("e")
	if _, err := r.svc.AddRule("e", provapi.EgressRuleRequest{Host: "api.example.org", Ports: []int{8443}, Inspect: true}, "test"); err != nil {
		t.Fatal(err)
	}
}

func TestInspectionFailsClosedWhileTheCertificateManagerIsDown(t *testing.T) {
	r := newIRig(t, true)
	r.inspectRule(provapi.EgressRuleRequest{})
	c := r.client()
	if st, body, _ := read(t, c, "GET", "https://api.example.org/a", nil); st != 200 || !strings.Contains(body, "origin") {
		t.Fatalf("%d %q", st, body)
	}
	r.waitInspection("ok")
	if got := r.auth.Asked("api.example.org"); got != 1 {
		t.Fatalf("asked %d times", got)
	}

	// An environment that opted out (outage_test.go has the default, which serves what is cached): the plugin has failed, so no connection that a
	// rule inspects is carried, the one with the leaf in the cache included, and the machine is told the word and the reason; the server is never
	// reached.
	if _, err := r.svc.SetInspectionSettings("e", false, "test"); err != nil {
		t.Fatal(err)
	}
	dialed := len(r.net.Dialed)
	r.auth.SetState("e", provapi.PluginError)
	st, h, body := r.connect()
	if st != 503 || h.Get("X-Wei-Egress") != "inspection_down" || !strings.Contains(body, "certs") {
		t.Fatalf("%d %v %q", st, h, body)
	}
	if len(r.net.Dialed) != dialed {
		t.Fatalf("the host connected to %v", r.net.Dialed[dialed:])
	}
	m, _ := r.svc.MachineEgress("e", "web")
	if m.Inspection == nil || m.Inspection.State != provapi.InspectionDown || !strings.Contains(m.Inspection.Reason, "certs") {
		t.Fatalf("%+v", m.Inspection)
	}
	env := r.svc.Environment("e")
	if env.Authority == nil || env.Authority.Ready || env.Authority.State != provapi.PluginError {
		t.Fatalf("%+v", env.Authority)
	}
	ov := r.svc.Overview()
	if len(ov.Authorities) != 1 || ov.Authorities[0].Environment != "e" || ov.Authorities[0].Ready {
		t.Fatalf("%+v", ov.Authorities)
	}
	var logged bool
	for _, e := range r.svc.Log("e", time.Time{}, 100) {
		if strings.Contains(e.Detail, "certificate manager") {
			logged = true
		}
	}
	if !logged {
		t.Fatalf("the log says nothing: %+v", r.svc.Log("e", time.Time{}, 100))
	}

	// A connection to a destination that no rule inspects is not touched by any of it.
	if _, err := r.svc.AddRule("e", provapi.EgressRuleRequest{Host: "plain.example.org", Ports: []int{80}, Protocol: "http"}, "test"); err != nil {
		t.Fatal(err)
	}

	// It runs again: the cached leaf is used (the plugin is not asked again), and the machine is told it is fine.
	r.auth.SetState("e", provapi.PluginRunning)
	if st, body, _ := read(t, c, "GET", "https://api.example.org/b", nil); st != 200 || !strings.Contains(body, "origin") {
		t.Fatalf("%d %q", st, body)
	}
	if got := r.auth.Asked("api.example.org"); got != 1 {
		t.Fatalf("the leaf was asked for %d times: the cache did not hold", got)
	}
	r.waitInspection("ok")
}

func TestInspectionWaitsForAPluginThatIsStartingAndRefusesOneThatIsOff(t *testing.T) {
	r := newIRig(t, true)
	r.inspectRule(provapi.EgressRuleRequest{})
	r.waitInspection("ok")
	r.auth.SetState("e", provapi.PluginStarting)
	go func() { time.Sleep(600 * time.Millisecond); r.auth.SetState("e", provapi.PluginRunning) }()
	start := time.Now()
	if st, _, _ := read(t, r.client(), "GET", "https://api.example.org/a", nil); st != 200 {
		t.Fatalf("%d", st)
	}
	if time.Since(start) < 500*time.Millisecond {
		t.Fatal("did not wait for the plugin")
	}
	// Turned off after the rule was made: refused at once, saying how to turn it on.
	r.auth.Disable("e")
	start = time.Now()
	st, h, body := r.connect()
	if st != 503 || h.Get("X-Wei-Egress") != "inspection_down" || !strings.Contains(body, "not turned on") || time.Since(start) > 5*time.Second {
		t.Fatalf("%d %v %q (%v)", st, h, body, time.Since(start))
	}
	// The machine that has the root is told to take it out.
	waitFor(t, "the root out of the machine", func() bool { return caFile(r.guest) == "" })
}

func TestLeavesAreCachedSurviveARestartOfThePluginAndGoWithARotation(t *testing.T) {
	r := newIRig(t, true)
	r.inspectRule(provapi.EgressRuleRequest{})
	for i := 0; i < 3; i++ {
		c := r.client()
		c.Transport.(*http.Transport).DisableKeepAlives = true
		if st, _, _ := read(t, c, "GET", "https://api.example.org/a", nil); st != 200 {
			t.Fatalf("%d", st)
		}
	}
	if got := r.auth.Asked("api.example.org"); got != 1 {
		t.Fatalf("3 connections asked for %d leaves", got)
	}
	// The plugin's container is made again: what is in its volume stays, and the proxy's cache is still good.
	r.auth.Restart()
	if st, _, _ := read(t, r.client(), "GET", "https://api.example.org/b", nil); st != 200 {
		t.Fatalf("%d", st)
	}
	if got := r.auth.Asked("api.example.org"); got != 1 {
		t.Fatalf("a restart of the plugin made the proxy ask again: %d", got)
	}
	old := r.svc.CA("e")
	rot, err := r.svc.RotateCA("e", "test")
	if err != nil || rot.Fingerprint == old.Fingerprint {
		t.Fatalf("%+v %v", rot, err)
	}
	// The cache of the old root is gone: the new leaf chains to the new root, and the old root does not verify it.
	waitFor(t, "the new root in the machine", func() bool { return caFile(r.guest) == rot.Certificate })
	if st, _, _ := read(t, r.client(), "GET", "https://api.example.org/c", nil); st != 200 {
		t.Fatalf("%d", st)
	}
	if got := r.auth.Asked("api.example.org"); got != 2 {
		t.Fatalf("after a rotation the leaf was asked for %d times", got)
	}
	pool := x509.NewCertPool()
	pool.AppendCertsFromPEM([]byte(old.Certificate))
	conn, err := net.Dial("tcp", r.guest.ProxyAddr())
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	fmt.Fprintf(conn, "CONNECT api.example.org:443 HTTP/1.1\r\nHost: api.example.org:443\r\n\r\n")
	br := bufio.NewReader(conn)
	if resp, err := http.ReadResponse(br, nil); err != nil || resp.StatusCode != 200 {
		t.Fatalf("%v %v", resp, err)
	}
	tc := tls.Client(&bufferedConn{Conn: conn, r: br}, &tls.Config{ServerName: "api.example.org", RootCAs: pool})
	if err := tc.Handshake(); err == nil {
		t.Fatal("the old root verifies a leaf of the new one")
	}
}

type bufferedConn struct {
	net.Conn
	r *bufio.Reader
}

func (b *bufferedConn) Read(p []byte) (int, error) { return b.r.Read(p) }

func TestTheLeafIsForTheNameAndTheDaemonsKeyAndIsLoggedWithoutAnyKey(t *testing.T) {
	r := newIRig(t, true)
	r.inspectRule(provapi.EgressRuleRequest{})
	st, _, _ := read(t, r.client(), "GET", "https://api.example.org/a", nil)
	if st != 200 {
		t.Fatal(st)
	}
	var found *provapi.CertIssued
	for _, e := range r.auth.Log("e") {
		if e.Kind == provapi.CertKindInspection && e.Name == "api.example.org" {
			found = &e
		}
	}
	if found == nil || found.Machine != "web" || found.Serial == "" || found.NotAfter == nil {
		t.Fatalf("%+v", r.auth.Log("e"))
	}
	b, _ := json.Marshal(r.auth.Log("e"))
	if strings.Contains(string(b), "PRIVATE") || strings.Contains(string(b), "BEGIN") {
		t.Fatalf("the log has more than facts: %s", b)
	}
}

// The daemon's own CA of earlier builds (egress-ca.json, which held a key) is gone at the first start, and the machines that trusted it are
// given the root of the plugin's authority (under the same label, so the agent replaces it) or, when no rule inspects, have it taken out.
func TestTheDaemonsOwnCAOfEarlierBuildsIsRemovedAndItsMachinesAreTold(t *testing.T) {
	legacy := `{"version":1,"cas":{"e":{"cert":"x","key":"-----BEGIN PRIVATE KEY-----","installed":["web"]}}}`
	var dir string
	r := newIRig(t, true, func(o *egress.Options) {
		dir = o.Dir
		if err := os.WriteFile(filepath.Join(dir, "egress-ca.json"), []byte(legacy), 0o600); err != nil {
			t.Fatal(err)
		}
	})
	if _, err := os.Stat(filepath.Join(dir, "egress-ca.json")); err == nil {
		t.Fatal("the old CA file is still there")
	}
	waitFor(t, "the machine that trusted the old CA told to take it out (no rule inspects)", func() bool { return len(r.host.CARemoved()) > 0 })
	r.svc.Close()
	entries, _ := os.ReadDir(dir)
	for _, e := range entries {
		if b, _ := os.ReadFile(filepath.Join(dir, e.Name())); strings.Contains(string(b), "PRIVATE KEY") {
			t.Fatalf("a key in %s", e.Name())
		}
	}
}

func TestAServerWithAnAuthorityTheHostDoesNotKnowMakesACardAPersonAnswers(t *testing.T) {
	r := newIRig(t, false)
	r.inspectRule(provapi.EgressRuleRequest{})
	c := r.client()
	for i := 0; i < 2; i++ {
		if st, _, h := read(t, c, "GET", "https://api.example.org/a", nil); st != 502 || h.Get("X-Wei-Egress") == "" {
			t.Fatalf("%d %v", st, h)
		}
	}
	cards := r.svc.UpstreamRequests("e")
	if len(cards) != 1 {
		t.Fatalf("%+v", cards)
	}
	card := cards[0]
	if card.Host != "api.example.org" || card.Port != 443 || card.Attempts != 2 || !card.Selfsigned || card.Fingerprint != certauth.Fingerprint(r.server) ||
		len(card.Machines) != 1 || card.Machines[0] != "web" || !strings.Contains(card.Certificate, "BEGIN CERTIFICATE") || strings.Contains(card.Certificate, "PRIVATE") {
		t.Fatalf("%+v", card)
	}
	if got := r.svc.Environment("e").UpstreamRequests; len(got) != 1 || got[0].ID != card.ID {
		t.Fatalf("%+v", got)
	}
	if got := r.svc.Overview().UpstreamRequests; len(got) != 1 {
		t.Fatalf("%+v", got)
	}
	// Nothing was sent to the server meanwhile.
	if n := len(r.origin.all()); n != 0 {
		t.Fatalf("%d", n)
	}
	// Dismissed: gone (and made again by the next failure).
	if err := r.svc.DecideUpstream(r.t.Context(), "e", card.ID, provapi.CertUpstreamDecision{Decision: provapi.CertDecisionDismiss}, "web"); err != nil {
		t.Fatal(err)
	}
	if len(r.svc.UpstreamRequests("e")) != 0 {
		t.Fatal("the card is still there")
	}
	read(t, c, "GET", "https://api.example.org/a", nil)
	cards = r.svc.UpstreamRequests("e")
	if len(cards) != 1 {
		t.Fatal("no new card")
	}
	// Trusted: an anchor for the name, kept by the plugin; the next connection verifies, and the card is gone.
	if err := r.svc.DecideUpstream(r.t.Context(), "e", cards[0].ID, provapi.CertUpstreamDecision{Decision: provapi.CertDecisionTrust}, "web"); err != nil {
		t.Fatal(err)
	}
	if len(r.svc.UpstreamRequests("e")) != 0 {
		t.Fatal("the card is still there")
	}
	tr, _ := r.auth.Trust(r.t.Context(), "e")
	if len(tr.Anchors) != 1 || len(tr.Anchors[0].Hosts) != 1 || tr.Anchors[0].Hosts[0] != "api.example.org" || tr.Anchors[0].By != "web" {
		t.Fatalf("%+v", tr)
	}
	if st, body, _ := read(t, c, "GET", "https://api.example.org/a", nil); st != 200 || !strings.Contains(body, "origin") {
		t.Fatalf("%d %q", st, body)
	}
	// And only for that name.
	if err := r.svc.DecideUpstream(r.t.Context(), "e", "nope", provapi.CertUpstreamDecision{Decision: provapi.CertDecisionDismiss}, "web"); err != egress.ErrNoUpstreamRequest {
		t.Fatalf("%v", err)
	}
}

func TestAPinOnTheServersKeyHoldsAndAWrongOneRefusesTheConnection(t *testing.T) {
	r := newIRig(t, true)
	r.inspectRule(provapi.EgressRuleRequest{})
	c := r.client()
	bad := strings.Repeat("ab", 32)
	// A pin for another name changes nothing here.
	if _, err := r.auth.AddPin(t.Context(), "e", provapi.CertPinRequest{Host: "other.example.org", SPKISHA256: bad}, "web"); err != nil {
		t.Fatal(err)
	}
	r.svc.TrustChanged("e")
	if st, _, _ := read(t, c, "GET", "https://api.example.org/a", nil); st != 200 {
		t.Fatalf("a pin for another name changed this one: %d", st)
	}
	// A right pin, and a wrong one beside it: any of the name's pins is enough (that is how a key is replaced).
	if _, err := r.auth.AddPin(t.Context(), "e", provapi.CertPinRequest{Host: "api.example.org", SPKISHA256: certauth.SPKIHash(r.server)}, "web"); err != nil {
		t.Fatal(err)
	}
	if _, err := r.auth.AddPin(t.Context(), "e", provapi.CertPinRequest{Host: "api.example.org", SPKISHA256: bad}, "web"); err != nil {
		t.Fatal(err)
	}
	r.svc.TrustChanged("e")
	if st, _, _ := read(t, r.client(), "GET", "https://api.example.org/b", nil); st != 200 {
		t.Fatalf("a right pin: %d", st)
	}

	// The only pin of the name is another key: the host refuses before it sends anything, and no card is made (trusting an authority would
	// not mend it).
	r2 := newIRig(t, true)
	r2.inspectRule(provapi.EgressRuleRequest{})
	if _, err := r2.auth.AddPin(t.Context(), "e", provapi.CertPinRequest{Host: "api.example.org", SPKISHA256: bad}, "web"); err != nil {
		t.Fatal(err)
	}
	r2.svc.TrustChanged("e")
	st, body, h := read(t, r2.client(), "GET", "https://api.example.org/a", nil)
	if st != 502 || h.Get("X-Wei-Egress") == "" || !strings.Contains(body, "pin") {
		t.Fatalf("%d %q %v", st, body, h)
	}
	if len(r2.origin.all()) != 0 {
		t.Fatalf("the server saw %d request(s)", len(r2.origin.all()))
	}
	if len(r2.svc.UpstreamRequests("e")) != 0 {
		t.Fatal("a pin that does not match made a card")
	}
}

func errorsAs(err error, target any) bool { return errors.As(err, target) }
