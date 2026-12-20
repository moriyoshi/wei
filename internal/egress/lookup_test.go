package egress

import (
	"net"
	"testing"

	"github.com/moriyoshi/wei/internal/egress/dest"
)

func lookupQ(name string) Query {
	return Query{Env: "e", Machine: "web", Target: dest.Target{Name: name}, Proto: "tcp", Ask: true, Lookup: true}
}

// The policy of a name that a machine looks up (R3): the name alone is judged, not a port.
func TestLookupIsJudgedByTheNameAlone(t *testing.T) {
	p, _ := testPolicy(t, Config{Enabled: true, Ask: true})
	add(t, p, Rule{Action: Allow, Host: "api.example.org", Ports: []int{443}})
	add(t, p, Rule{Action: Allow, Host: "*.cdn.example.org", Proto: "udp", Ports: []int{9}})
	add(t, p, Rule{Action: Deny, Host: "blocked.example.org", Ports: []int{25}})
	add(t, p, Rule{Action: Deny, Host: "banned.example.org"})
	add(t, p, Rule{Action: Allow, Host: "banned.example.org", Ports: []int{443}})

	if v := p.Evaluate(lookupQ("api.example.org")); v.Outcome != Allowed {
		t.Errorf("a rule with a port allows the name: %+v", v)
	}
	if v := p.Evaluate(lookupQ("x.cdn.example.org")); v.Outcome != Allowed {
		t.Errorf("a rule of another protocol: %+v", v)
	}
	if v := p.Evaluate(lookupQ("other.example.org")); v.Outcome != Asked {
		t.Errorf("no rule: %+v", v)
	}
	// A deny of one port does not stop the machine from learning the name; a deny of the name does, and beats an allow.
	if v := p.Evaluate(lookupQ("blocked.example.org")); v.Outcome != Asked {
		t.Errorf("a deny of port 25 is no deny of the name: %+v", v)
	}
	if v := p.Evaluate(lookupQ("banned.example.org")); v.Outcome != Denied {
		t.Errorf("%+v", v)
	}
	// What is never reachable is never looked up either.
	if v := p.Evaluate(lookupQ("printer.local")); v.Outcome != Refused {
		t.Errorf("%+v", v)
	}
	// The same name asked about as a connection is not the same question.
	if pkey(lookupQ("api.example.org")) == pkey(Query{Env: "e", Machine: "web", Target: dest.Target{Name: "api.example.org"}, Proto: "tcp"}) {
		t.Error("a lookup and a connection share a question")
	}
}

func TestLookupIgnoresTheCapsPorts(t *testing.T) {
	p, _ := testPolicy(t, Config{Enabled: true, Ask: true, Cap: Cap{Ports: []int{443}, Deny: []string{"evil.test"}}})
	add(t, p, Rule{Action: Allow, Host: "api.example.org", Ports: []int{443}})
	if v := p.Evaluate(lookupQ("api.example.org")); v.Outcome != Allowed {
		t.Errorf("%+v", v)
	}
	if v := p.Evaluate(lookupQ("evil.test")); v.Outcome != Denied {
		t.Errorf("a name the cap denies is not looked up: %+v", v)
	}
}

// A connection that was not redirected has no original destination: the kernel says so, and the answer is an error, not a zero.
func TestOriginalDstOfAConnectionThatWasNotRedirected(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	acc := make(chan net.Conn, 1)
	go func() { c, _ := ln.Accept(); acc <- c }()
	c, err := net.Dial("tcp", ln.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	s := <-acc
	defer s.Close()
	// Without connection tracking the kernel has no answer (ENOENT); with it, the answer is the connection's own destination.
	if ap, err := originalDst(s.(*net.TCPConn)); err == nil && ap != s.LocalAddr().(*net.TCPAddr).AddrPort() {
		t.Errorf("an original destination %v for a connection that was not redirected", ap)
	}
}
