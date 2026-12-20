package vagrantcli

import (
	"context"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/moriyoshi/wei/api"
	"github.com/moriyoshi/wei/internal/egress"
	"github.com/moriyoshi/wei/internal/vagrantfile"
)

// `wei egress log` shows the last entries, and with -f goes on showing the ones that come, each once, until it is interrupted.
func TestEgressLogShowsAndFollows(t *testing.T) {
	t.Parallel()
	r := startRig(t)
	web := machine("web")
	web.Isolation, web.Egress = "alone", "proxy"
	p := r.project(&vagrantfile.Config{Machines: []vagrantfile.Machine{web}})
	p.must("up")
	env := envNameOf(t, p)
	add := func(host string) {
		t.Helper()
		r.d.Egress().NoteTraffic(egress.Entry{Kind: egress.LogDeny, Env: env, Machine: "web", Destination: host, Port: 443, Detail: "no rule"})
	}
	add("one.example.org")
	// a change of the rules is not in the audit of the traffic: it is in the change log
	if _, err := r.cl.AddEgressRule(context.Background(), env, api.EgressRuleRequest{Host: "rule.example.org", Ports: []int{443}}); err != nil {
		t.Fatal(err)
	}

	res := p.must("egress", "log")
	lacks(t, "the log", res.out, "rule.example.org", "rule_add")
	contains(t, "the log", res.out, "deny", "one.example.org:443 no rule")
	lacks(t, "the log", res.out, "two.example.org")

	// Follow: it shows what is there, then what comes, once each, and an interrupt ends it with success.
	sigs := make(chan os.Signal, 4)
	p.tweak = func(a *App) { a.Signals = sigs }
	out := p.watchOut()
	done := make(chan result, 1)
	go func() { done <- p.do("egress", "log", "-f") }()
	out.wait(t, "one.example.org:443") // it has shown what was there
	add("two.example.org")
	out.wait(t, "two.example.org:443") // and what came
	add("three.example.org")
	out.wait(t, "three.example.org:443")
	// A poll that shows a fourth shows nothing twice (an entry shown again would be in the output by then, or with it).
	add("four.example.org")
	out.wait(t, "four.example.org:443")
	sigs <- os.Interrupt
	var got result
	select {
	case got = <-done:
	case <-time.After(10 * time.Second):
		t.Fatal("the follow did not end on an interrupt")
	}
	if got.code != 0 {
		t.Fatalf("exit %d\n%s\n%s", got.code, got.out, got.errOut)
	}
	contains(t, "the followed log", got.out, "one.example.org:443", "two.example.org:443", "three.example.org:443")
	for _, h := range []string{"one", "two", "three", "four"} {
		if n := strings.Count(got.out, h+".example.org:443"); n != 1 {
			t.Errorf("%s was shown %d times:\n%s", h, n, got.out)
		}
	}
	if !(strings.Index(got.out, "one.example") < strings.Index(got.out, "two.example") && strings.Index(got.out, "two.example") < strings.Index(got.out, "three.example")) {
		t.Errorf("not in the order they happened:\n%s", got.out)
	}
}
