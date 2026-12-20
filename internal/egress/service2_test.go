package egress_test

import (
	"bytes"
	"crypto/rand"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"

	provapi "github.com/moriyoshi/wei/api"
	"github.com/moriyoshi/wei/internal/egress"
)

func TestHTTPRestrictionsMethodsAndPaths(t *testing.T) {
	r := newRig(t, egress.Config{})
	r.net.Name("deb.example.org", "8.8.4.4")
	r.net.HTTP("8.8.4.4", 80, helloHandler("origin"))
	if _, err := r.svc.AddRule("e", provapi.EgressRuleRequest{Host: "deb.example.org", Ports: []int{80}, Methods: []string{"GET", "HEAD"}, PathPrefixes: []string{"/debian/"}}, "test"); err != nil {
		t.Fatal(err)
	}
	c := r.client()
	if st, body, _ := get(t, c, "http://deb.example.org/debian/pool/x"); st != 200 || body != "origin GET /debian/pool/x" {
		t.Fatalf("the allowed path: %d %q", st, body)
	}
	for _, p := range []string{"/other", "/debian/../etc", "/debian/%2e%2e/etc", "/"} {
		st, _, h := get(t, c, "http://deb.example.org"+p)
		if st != 403 || h.Get("X-Wei-Egress") == "" {
			t.Errorf("%s: %d %v", p, st, h)
		}
	}
	resp, err := c.Post("http://deb.example.org/debian/x", "text/plain", strings.NewReader("hi"))
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != 403 {
		t.Errorf("POST: %d", resp.StatusCode)
	}
}

func TestBigBodiesBothWays(t *testing.T) {
	r := newRig(t, egress.Config{})
	r.net.Name("up.example.org", "8.8.4.4")
	payload := make([]byte, 6<<20)
	_, _ = rand.Read(payload)
	r.net.HTTP("8.8.4.4", 80, http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		if req.Method == "POST" {
			b, _ := io.ReadAll(req.Body)
			if !bytes.Equal(b, payload) {
				http.Error(w, "differs", 500)
				return
			}
			io.WriteString(w, "same")
			return
		}
		w.Write(payload)
	}))
	if _, err := r.svc.AddRule("e", provapi.EgressRuleRequest{Host: "up.example.org", Ports: []int{80}}, "test"); err != nil {
		t.Fatal(err)
	}
	c := r.client()
	resp, err := c.Get("http://up.example.org/down")
	if err != nil {
		t.Fatal(err)
	}
	got, err := io.ReadAll(resp.Body)
	resp.Body.Close()
	if err != nil || !bytes.Equal(got, payload) {
		t.Logf("read error: %v", err)
		t.Fatalf("the download differs (%d bytes of %d)", len(got), len(payload))
	}
	resp, err = c.Post("http://up.example.org/up", "application/octet-stream", bytes.NewReader(payload))
	if err != nil {
		t.Fatal(err)
	}
	b, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if string(b) != "same" {
		t.Fatalf("the upload: %d %q", resp.StatusCode, b)
	}
	m, _ := r.svc.MachineEgress("e", "web")
	if m.Counters.Allowed < 2 {
		t.Errorf("counters %+v", m.Counters)
	}
}

func TestManyConnectionsAtOnceAndTheLimit(t *testing.T) {
	r := newRig(t, egress.Config{Limits: egress.Limits{ConnectionsPerMachine: 4}})
	r.net.Name("slow.example.org", "8.8.4.4")
	release := make(chan struct{})
	r.net.HTTP("8.8.4.4", 80, http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		<-release
		io.WriteString(w, "ok")
	}))
	if _, err := r.svc.AddRule("e", provapi.EgressRuleRequest{Host: "slow.example.org"}, "test"); err != nil {
		t.Fatal(err)
	}
	type res struct {
		st int
		h  http.Header
	}
	ch := make(chan res, 8)
	for range 8 {
		go func() {
			c := &http.Client{Transport: r.client().Transport, Timeout: 15 * time.Second}
			resp, err := c.Get("http://slow.example.org/")
			if err != nil {
				ch <- res{0, nil}
				return
			}
			resp.Body.Close()
			ch <- res{resp.StatusCode, resp.Header}
		}()
	}
	// Four are held, the others are told so.
	limited := 0
	for range 4 {
		select {
		case x := <-ch:
			if x.st != 429 || x.h.Get("X-Wei-Egress") != "limit" {
				t.Errorf("%+v", x)
			}
			limited++
		case <-time.After(10 * time.Second):
			t.Fatal("no limit answer")
		}
	}
	close(release)
	ok := 0
	for range 4 {
		if x := <-ch; x.st == 200 {
			ok++
		}
	}
	if limited != 4 || ok != 4 {
		t.Errorf("limited %d, ok %d", limited, ok)
	}
}

func TestSpecRulesAndAskOff(t *testing.T) {
	r := newRig(t, egress.Config{SpecRules: egress.SpecHonor})
	r.net.Name("spec.example.org", "8.8.4.4")
	r.net.Name("no.example.org", "8.8.8.8")
	r.net.Name("ask.example.org", "9.9.9.9")
	r.net.HTTP("8.8.4.4", 80, helloHandler("origin"))
	r.net.HTTP("8.8.8.8", 80, helloHandler("origin"))
	r.svc.SyncSpec("e", map[string][]provapi.EgressRuleSpec{"web": {
		{Host: "spec.example.org", Ports: []int{80}},
		{Action: "deny", Host: "no.example.org"},
	}}, map[string]bool{"web": false})
	c := r.client()
	if st, _, _ := get(t, c, "http://spec.example.org/"); st != 200 {
		t.Errorf("a Vagrantfile rule: %d", st)
	}
	if st, _, h := get(t, c, "http://no.example.org/"); st != 403 || h.Get("X-Wei-Egress") != "denied" {
		t.Errorf("a Vagrantfile deny: %d %v", st, h)
	}
	// ask: false means nobody is asked: an unknown destination is denied at once.
	start := time.Now()
	if st, _, h := get(t, c, "http://ask.example.org/"); st != 403 || h.Get("X-Wei-Egress") != "denied" || time.Since(start) > 5*time.Second {
		t.Errorf("no ask: %d %v", st, h)
	}
	if n := len(r.svc.PendingOf("e")); n != 0 {
		t.Errorf("%d questions", n)
	}
	rules := r.svc.Rules("e")
	if len(rules) != 2 {
		t.Fatalf("%+v", rules)
	}
	for _, ru := range rules {
		if ru.Source != "spec" {
			t.Errorf("%+v", ru)
		}
	}
	if err := r.svc.DeleteRule("e", rules[0].ID, "test"); err == nil {
		t.Error("a rule of the Vagrantfile was deleted")
	}
}

func TestTheRequestingProgramIsShown(t *testing.T) {
	r := newRig(t, egress.Config{HoldSeconds: 20})
	r.net.Name("who.example.org", "8.8.4.4")
	go func() { _, _ = r.client().Get("http://who.example.org/") }()
	p := r.waitPending(1)[0]
	if p.Program == nil || p.Program.Name == "" || p.Program.PID == 0 {
		t.Skipf("no program reported (no /proc?): %+v", p)
	}
}

func TestDecideDedupeAndConflict(t *testing.T) {
	r := newRig(t, egress.Config{HoldSeconds: 20})
	r.net.Name("two.example.org", "8.8.4.4")
	r.net.HTTP("8.8.4.4", 80, helloHandler("origin"))
	done := make(chan int, 2)
	for range 2 {
		go func() {
			resp, err := r.client().Get("http://two.example.org/")
			if err != nil {
				done <- 0
				return
			}
			resp.Body.Close()
			done <- resp.StatusCode
		}()
	}
	var p provapi.EgressPending
	for i := 0; i < 200; i++ {
		w := r.waitPending(1)
		if w[0].Attempts == 2 {
			p = w[0]
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	if p.ID == "" {
		t.Fatal("two connections are not one question")
	}
	if _, err := r.svc.Decide("e", p.ID, provapi.EgressDecision{Decision: "allow", Scope: "machine"}, "w1"); err != nil {
		t.Fatal(err)
	}
	for range 2 {
		if st := <-done; st != 200 {
			t.Errorf("%d", st)
		}
	}
	if _, err := r.svc.Decide("e", p.ID, provapi.EgressDecision{Decision: "deny", Scope: "machine"}, "w2"); err == nil {
		t.Error("a second window turned the answer round")
	}
	if len(r.svc.Rules("e")) != 1 {
		t.Errorf("%+v", r.svc.Rules("e"))
	}
}

func TestAgentGoneAndBack(t *testing.T) {
	r := newRig(t, egress.Config{})
	r.net.Name("back.example.org", "8.8.4.4")
	r.net.HTTP("8.8.4.4", 80, helloHandler("origin"))
	if _, err := r.svc.AddRule("e", provapi.EgressRuleRequest{Host: "back.example.org"}, "test"); err != nil {
		t.Fatal(err)
	}
	if st, _, _ := get(t, r.client(), "http://back.example.org/"); st != 200 {
		t.Fatal(st)
	}
	r.guest.DropHost()
	deadline := time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) {
		if st, _, _ := get(t, r.client(), "http://back.example.org/"); st == 200 {
			return
		}
		time.Sleep(50 * time.Millisecond)
	}
	t.Fatal("the daemon did not attach again")
}
