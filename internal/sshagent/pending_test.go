package sshagent

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"testing"
	"time"

	provapi "github.com/moriyoshi/wei/api"
)

type clock struct {
	mu sync.Mutex
	t  time.Time
}

func (c *clock) now() time.Time { c.mu.Lock(); defer c.mu.Unlock(); return c.t }
func (c *clock) add(d time.Duration) {
	c.mu.Lock()
	c.t = c.t.Add(d)
	c.mu.Unlock()
}

func newStore(hold, maxGrant time.Duration) (*Pending, *clock) {
	c := &clock{t: time.Unix(1_700_000_000, 0)}
	return NewPending(c.now, hold, maxGrant, nil, nil), c
}

func qFor(fp string, p Purpose) Question {
	return Question{Key: provapi.SSHAgentKey{Fingerprint: fp, Comment: "c"}, Purpose: p}
}

var loginTo = func(host string) Purpose { return Purpose{Kind: PurposeUserauth, HostFP: host, User: "u"} }

// ask raises a question in the background and returns where its answer will be.
func ask(p *Pending, env, machine string, q Question) <-chan error {
	ch := make(chan error, 1)
	go func() { ch <- p.For(env, machine).Confirm(context.Background(), q) }()
	return ch
}

func waitFor(t *testing.T, p *Pending, env string, n int) []provapi.SSHAgentAsked {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		var w []provapi.SSHAgentAsked
		for _, a := range p.List(env) {
			if a.State == "waiting" {
				w = append(w, a)
			}
		}
		if len(w) == n {
			return w
		}
		time.Sleep(5 * time.Millisecond)
	}
	t.Fatalf("%d questions never waited", n)
	return nil
}

func TestPendingSameQuestionIsOneRequestWithAttempts(t *testing.T) {
	p, _ := newStore(time.Minute, time.Hour)
	a := ask(p, "e", "m", qFor("SHA256:k", loginTo("SHA256:h")))
	waitFor(t, p, "e", 1)
	b := ask(p, "e", "m", qFor("SHA256:k", loginTo("SHA256:h"))) // the program tried again
	time.Sleep(50 * time.Millisecond)
	w := waitFor(t, p, "e", 1)
	if w[0].Attempts != 2 {
		t.Errorf("attempts = %d, want 2", w[0].Attempts)
	}
	if _, err := p.Decide("e", w[0].ID, provapi.SSHAgentDecision{Decision: "allow"}, "test"); err != nil {
		t.Fatal(err)
	}
	for _, c := range []<-chan error{a, b} {
		if err := <-c; err != nil {
			t.Errorf("a waiting caller got %v", err)
		}
	}
}

func TestPendingDenyIsRemembered(t *testing.T) {
	p, clk := newStore(time.Minute, time.Hour)
	a := ask(p, "e", "m", qFor("SHA256:k", loginTo("SHA256:h")))
	w := waitFor(t, p, "e", 1)
	if _, err := p.Decide("e", w[0].ID, provapi.SSHAgentDecision{Decision: "deny"}, "test"); err != nil {
		t.Fatal(err)
	}
	if err := <-a; !errors.Is(err, ErrDenied) {
		t.Fatalf("got %v", err)
	}
	// The same request again, at once, is denied without asking a person again.
	if err := p.For("e", "m").Confirm(context.Background(), qFor("SHA256:k", loginTo("SHA256:h"))); !errors.Is(err, ErrDenied) {
		t.Errorf("the repeated request = %v, want a denial from memory", err)
	}
	if n := len(waitFor(t, p, "e", 0)); n != 0 {
		t.Errorf("a repeat of a denied request raised a question")
	}
	// After the memory runs out it is a question again.
	clk.add(denyMemory + time.Second)
	_ = ask(p, "e", "m", qFor("SHA256:k", loginTo("SHA256:h")))
	waitFor(t, p, "e", 1)
}

func TestPendingDecisionsAreIdempotentOrConflict(t *testing.T) {
	p, _ := newStore(time.Minute, time.Hour)
	a := ask(p, "e", "m", qFor("SHA256:k", loginTo("SHA256:h")))
	w := waitFor(t, p, "e", 1)
	allow := provapi.SSHAgentDecision{Decision: "allow"}
	if _, err := p.Decide("e", w[0].ID, allow, "web"); err != nil {
		t.Fatal(err)
	}
	<-a
	if got, err := p.Decide("e", w[0].ID, allow, "socket"); err != nil || got.State != "allowed" || got.DecidedBy != "web" {
		t.Errorf("the same decision again = %+v, %v: it should be accepted and show the first decider", got, err)
	}
	if got, err := p.Decide("e", w[0].ID, provapi.SSHAgentDecision{Decision: "deny"}, "socket"); !errors.Is(err, ErrAlreadyDecided) || got.State != "allowed" {
		t.Errorf("the opposite decision = %+v, %v", got, err)
	}
	if _, err := p.Decide("e", "sa_nope", allow, "web"); !errors.Is(err, ErrNotFound) {
		t.Errorf("an unknown id = %v", err)
	}
	if _, err := p.Decide("other", w[0].ID, allow, "web"); !errors.Is(err, ErrNotFound) {
		t.Errorf("an id of another environment = %v", err)
	}
}

func TestPendingGrantsAreForTheSameKindOfThing(t *testing.T) {
	p, clk := newStore(time.Minute, 30*time.Minute)
	a := ask(p, "e", "m", qFor("SHA256:k", loginTo("SHA256:h")))
	w := waitFor(t, p, "e", 1)
	if _, err := p.Decide("e", w[0].ID, provapi.SSHAgentDecision{Decision: "allow", Scope: "minutes", Minutes: 600}, "web"); err != nil {
		t.Fatal(err)
	}
	<-a
	conf := func(fp string, pu Purpose, machine string) error {
		return p.For("e", machine).Confirm(t.Context(), qFor(fp, pu))
	}
	if err := conf("SHA256:k", loginTo("SHA256:h"), "m"); err != nil {
		t.Errorf("the same login within the grant = %v", err)
	}
	// Another user of the same host is the same thing: the host is what a person decides on.
	pu := loginTo("SHA256:h")
	pu.User = "root"
	if err := conf("SHA256:k", pu, "m"); err != nil {
		t.Errorf("the same host as another user = %v", err)
	}
	// Not another host, another key, another machine or a message.
	for name, c := range map[string]func() <-chan error{
		"other host":    func() <-chan error { return ask(p, "e", "m", qFor("SHA256:k", loginTo("SHA256:other"))) },
		"other key":     func() <-chan error { return ask(p, "e", "m", qFor("SHA256:k2", loginTo("SHA256:h"))) },
		"other machine": func() <-chan error { return ask(p, "e", "m2", qFor("SHA256:k", loginTo("SHA256:h"))) },
		"a message": func() <-chan error {
			return ask(p, "e", "m", qFor("SHA256:k", Purpose{Kind: PurposeSSHSIG, Namespace: "git"}))
		},
	} {
		ch := c()
		select {
		case err := <-ch:
			t.Errorf("%s: answered %v without a person", name, err)
		case <-time.After(50 * time.Millisecond):
		}
	}
	// The grant is capped by the daemon (30 minutes, though 600 were asked) and ends.
	clk.add(31 * time.Minute)
	ch := ask(p, "e", "m", qFor("SHA256:k", loginTo("SHA256:h")))
	select {
	case err := <-ch:
		t.Errorf("after the grant ended: %v without a person", err)
	case <-time.After(50 * time.Millisecond):
	}
}

func TestPendingOtherPurposeIsNeverGranted(t *testing.T) {
	p, _ := newStore(time.Minute, time.Hour)
	q := qFor("SHA256:k", Purpose{Kind: PurposeOther, Digest: "d1"})
	a := ask(p, "e", "m", q)
	w := waitFor(t, p, "e", 1)
	if _, err := p.Decide("e", w[0].ID, provapi.SSHAgentDecision{Decision: "allow", Scope: "minutes", Minutes: 10}, "web"); err != nil {
		t.Fatal(err)
	}
	<-a
	ch := ask(p, "e", "m", q)
	select {
	case err := <-ch:
		t.Errorf("a grant covered something that is neither a login nor a message: %v", err)
	case <-time.After(50 * time.Millisecond):
	}
}

func TestPendingExpiryAndMute(t *testing.T) {
	p, clk := newStore(20*time.Millisecond, time.Hour)
	for i := 0; i < muteAfter; i++ {
		q := qFor(fmt.Sprintf("SHA256:k%d", i), loginTo("SHA256:h"))
		if err := p.For("e", "m").Confirm(t.Context(), q); !errors.Is(err, ErrExpired) {
			t.Fatalf("question %d: %v, want it to give up", i, err)
		}
	}
	// Now the machine is muted: nothing new is asked, and the answer says so.
	if err := p.For("e", "m").Confirm(t.Context(), qFor("SHA256:new", loginTo("SHA256:h"))); !errors.Is(err, ErrBusy) {
		t.Errorf("a muted machine's question = %v, want ErrBusy", err)
	}
	// Another machine is not muted.
	ch := ask(p, "e", "other", qFor("SHA256:k", loginTo("SHA256:h")))
	waitFor(t, p, "e", 1)
	_ = ch
	clk.add(muteFor + time.Second)
	if err := p.For("e", "m").Confirm(t.Context(), qFor("SHA256:later", loginTo("SHA256:h"))); errors.Is(err, ErrBusy) {
		t.Errorf("the mute did not end")
	}
}

func TestPendingAtMostPerMachineWait(t *testing.T) {
	p, _ := newStore(time.Minute, time.Hour)
	for i := 0; i < PerMachine; i++ {
		ask(p, "e", "m", qFor(fmt.Sprintf("SHA256:k%d", i), loginTo("SHA256:h")))
	}
	waitFor(t, p, "e", PerMachine)
	if err := p.For("e", "m").Confirm(t.Context(), qFor("SHA256:extra", loginTo("SHA256:h"))); !errors.Is(err, ErrBusy) {
		t.Errorf("the question over the limit = %v, want ErrBusy", err)
	}
	// Another machine still can ask.
	ask(p, "e", "m2", qFor("SHA256:k", loginTo("SHA256:h")))
	waitFor(t, p, "e", PerMachine+1)
}

func TestPendingForgetRefusesWaitingQuestions(t *testing.T) {
	p, _ := newStore(time.Minute, time.Hour)
	a := ask(p, "e", "m", qFor("SHA256:k", loginTo("SHA256:h")))
	waitFor(t, p, "e", 1)
	p.Forget("e", "m")
	select {
	case err := <-a:
		if err == nil {
			t.Errorf("a forgotten question was allowed")
		}
	case <-time.After(5 * time.Second):
		t.Fatal("a caller still waits for a machine that was forgotten")
	}
}

// A program that stops waiting takes its question with it: nobody could use the answer, and the machine is not muted for it.
func TestAQuestionNobodyWaitsForIsWithdrawn(t *testing.T) {
	p, _ := newStore(time.Minute, time.Hour)
	for i := 0; i < 8; i++ { // more than muteAfter
		ctx, cancel := context.WithCancel(context.Background())
		res := make(chan error, 1)
		go func() { res <- p.For("e", "m").Confirm(ctx, qFor("SHA256:k", loginTo("h"))) }()
		waitFor(t, p, "e", 1)
		cancel()
		if err := <-res; !errors.Is(err, context.Canceled) {
			t.Fatalf("got %v", err)
		}
		waitFor(t, p, "e", 0)
	}
	// Two programs wait for the same question: it stays until both left.
	c1, cancel1 := context.WithCancel(context.Background())
	c2, cancel2 := context.WithCancel(context.Background())
	r1, r2 := make(chan error, 1), make(chan error, 1)
	go func() { r1 <- p.For("e", "m").Confirm(c1, qFor("SHA256:k", loginTo("h"))) }()
	waitFor(t, p, "e", 1)
	go func() { r2 <- p.For("e", "m").Confirm(c2, qFor("SHA256:k", loginTo("h"))) }()
	deadline := time.Now().Add(5 * time.Second)
	for waitFor(t, p, "e", 1)[0].Attempts < 2 && time.Now().Before(deadline) {
		time.Sleep(5 * time.Millisecond)
	}
	cancel1()
	<-r1
	waitFor(t, p, "e", 1)
	cancel2()
	<-r2
	waitFor(t, p, "e", 0)
	// And the machine can still ask.
	ch := ask(p, "e", "m", qFor("SHA256:k", loginTo("h")))
	q := waitFor(t, p, "e", 1)[0]
	if _, err := p.Decide("e", q.ID, provapi.SSHAgentDecision{Decision: "allow"}, "t"); err != nil {
		t.Fatal(err)
	}
	if err := <-ch; err != nil {
		t.Fatal(err)
	}
}
