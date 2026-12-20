package egress_test

import (
	"crypto/tls"
	"fmt"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"

	provapi "github.com/moriyoshi/wei/api"
	"github.com/moriyoshi/wei/internal/egress"
	"github.com/moriyoshi/wei/internal/testtls"
)

// A machine that connects to an address nothing looked up: the question names what its hello says, as the machine's word, and
// the answer still binds to the address and the port.
func TestAQuestionForAnUnnamedAddressSaysWhatTheHelloClaims(t *testing.T) {
	r := newTrig(t, egress.Config{HoldSeconds: 30})
	cert := testtls.Cert(t, "claimed.example.org")
	r.net.HTTPS("8.8.8.8", 443, cert, http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		fmt.Fprintf(w, "origin %s %s", req.Host, req.URL.Path)
	}))
	type res struct {
		body string
		err  error
	}
	ch := make(chan res, 1)
	go func() {
		r.to("127.0.0.2", "8.8.8.8:443")
		c, err := r.dial("127.0.0.2")
		if err != nil {
			ch <- res{err: err}
			return
		}
		defer c.Close()
		_ = c.SetDeadline(time.Now().Add(20 * time.Second))
		tc := tls.Client(c, &tls.Config{ServerName: "claimed.example.org", InsecureSkipVerify: true})
		if err := tc.Handshake(); err != nil {
			ch <- res{err: err}
			return
		}
		fmt.Fprintf(tc, "GET /p HTTP/1.1\r\nHost: claimed.example.org\r\nConnection: close\r\n\r\n")
		b, err := io.ReadAll(tc)
		ch <- res{string(b), err}
	}()
	p := r.waitPending(1)[0]
	if p.Address != "8.8.8.8" || p.Port != 443 || p.ClaimedName != "claimed.example.org" || len(p.Names) != 0 {
		t.Fatalf("the question: %+v", p)
	}
	// What a person can answer binds to the address: no suggestion is for the claimed name, which the machine may have made up.
	for _, s := range p.Suggestions {
		if strings.Contains(s.Host, "claimed") {
			t.Errorf("a suggestion for the machine's own word: %+v", s)
		}
	}
	// A rule for the claimed name does not cover the address: it did not resolve to it for this machine.
	if _, err := r.svc.AddRule("e", provapi.EgressRuleRequest{Host: "claimed.example.org", Ports: []int{443}}, "t"); err != nil {
		t.Fatal(err)
	}
	time.Sleep(200 * time.Millisecond)
	if w := r.svc.PendingOf("e"); len(w) != 1 || w[0].State != "waiting" {
		t.Fatalf("a name rule answered a question about the address: %+v", w)
	}
	if _, err := r.svc.Decide("e", p.ID, provapi.EgressDecision{Decision: "allow", Scope: "machine"}, "me"); err != nil {
		t.Fatal(err)
	}
	x := <-ch
	// The hello the host read ahead went on to the server whole: the handshake completed and the request was answered.
	if x.err != nil || !strings.Contains(x.body, "origin claimed.example.org /p") {
		t.Fatalf("%+v", x)
	}
	rules := r.svc.Rules("e")
	found := false
	for _, ru := range rules {
		if ru.Host == "8.8.8.8" && ru.Source == "person" {
			found = true
		}
		if ru.Source == "person" && strings.Contains(ru.Host, "claimed") && ru.CreatedBy == "me" {
			t.Errorf("the answer made a rule for the machine's word: %+v", ru)
		}
	}
	if !found {
		t.Errorf("the answer is not a rule for the address: %+v", rules)
	}
}

// A name that was looked up is what names an address; the machine's own word is not looked for then, and shown nowhere.
func TestAQuestionForALookedUpAddressHasNoClaim(t *testing.T) {
	r := newTrig(t, egress.Config{HoldSeconds: 30, DNSGate: egress.GateConnect})
	r.net.Name("seen.example.org", "8.8.4.4")
	r.net.HTTP("8.8.4.4", 80, helloHandler("origin"))
	if rc, _, ok := r.query("127.0.0.2", "seen.example.org", 1, false); !ok || rc != 0 {
		t.Fatalf("the lookup: %v %v", ok, rc)
	}
	go func() { _, _, _ = r.get("127.0.0.2", "8.8.4.4:80", "other.example.org", "/") }()
	p := r.waitPending(1)[0]
	if len(p.Names) != 1 || p.Names[0] != "seen.example.org" || p.ClaimedName != "" {
		t.Fatalf("%+v", p)
	}
	_, _ = r.svc.Decide("e", p.ID, provapi.EgressDecision{Decision: "deny", Scope: "once"}, "me")
}

// A connection that says nothing (a server speaks first, as SSH does) is asked about by its address, after the short wait.
func TestAQuestionForAnAddressWhoseMachineSaysNothingHasNoClaim(t *testing.T) {
	r := newTrig(t, egress.Config{HoldSeconds: 30})
	go func() {
		r.to("127.0.0.2", "8.8.8.8:22")
		if c, err := r.dial("127.0.0.2"); err == nil {
			time.Sleep(4 * time.Second)
			c.Close()
		}
	}()
	p := r.waitPending(1)[0]
	if p.ClaimedName != "" || p.Address != "8.8.8.8" || p.Port != 22 {
		t.Fatalf("%+v", p)
	}
	_, _ = r.svc.Decide("e", p.ID, provapi.EgressDecision{Decision: "deny", Scope: "once"}, "me")
}
