package plugin

import (
	"context"
	"testing"
	"time"

	"github.com/moriyoshi/wei/api"
)

// clock is a clock that only moves when the test says so.
type clock struct{ t time.Time }

func (c *clock) now() time.Time          { return c.t }
func (c *clock) advance(d time.Duration) { c.t = c.t.Add(d) }

func newRestartRig(t *testing.T, o Options) (*Service, *rt, *clock) {
	t.Helper()
	reg, err := NewRegistry()
	if err != nil {
		t.Fatal(err)
	}
	c := &clock{t: time.Date(2026, 12, 26, 12, 0, 0, 0, time.UTC)}
	o.Registry, o.Now = reg, c.now
	s, err := New(o)
	if err != nil {
		t.Fatal(err)
	}
	return s, &rt{env: "shop", m: Manifest{Name: "certs"}, state: api.PluginStarting}, c
}

// fail simulates one start that ran for the given time and ended.
func fail(s *Service, r *rt, c *clock, ran time.Duration) {
	r.jobStart = c.now()
	c.advance(ran)
	s.failStart(context.Background(), r, "it ended", true)
}

func TestTheWaitDoublesUpToTheLongestAndTheBreakerTrips(t *testing.T) {
	s, r, c := newRestartRig(t, Options{Backoff: 2 * time.Second, BackoffMax: 20 * time.Second, MaxFastFailures: 6, FastFailure: 10 * time.Second})
	for i, want := range []time.Duration{2, 4, 8, 16, 20} {
		fail(s, r, c, time.Second)
		if got := r.nextTry.Sub(c.now()); got != want*time.Second {
			t.Fatalf("failure %d: waits %v, want %v", i+1, got, want*time.Second)
		}
		if r.state != api.PluginStarting {
			t.Fatalf("failure %d: state %s", i+1, r.state)
		}
	}
	fail(s, r, c, time.Second)
	if r.state != api.PluginError {
		t.Fatalf("the sixth fast failure left the state %q", r.state)
	}
}

func TestAStartThatLastedLongerThanTheWindowIsNotAFastFailure(t *testing.T) {
	s, r, c := newRestartRig(t, Options{Backoff: time.Second, MaxFastFailures: 3, FastFailure: 10 * time.Second})
	fail(s, r, c, time.Second)
	fail(s, r, c, time.Second)
	// It ran for 11 s before it ended: the count begins again, so it waits the first wait, and does not trip.
	fail(s, r, c, 11*time.Second)
	if r.state == api.PluginError || r.fast != 1 || r.nextTry.Sub(c.now()) != time.Second {
		t.Fatalf("state %s, fast %d, waits %v", r.state, r.fast, r.nextTry.Sub(c.now()))
	}
	// The count is 1 now: two more fast failures make three.
	fail(s, r, c, time.Second)
	fail(s, r, c, time.Second)
	if r.state != api.PluginError {
		t.Fatalf("three fast failures in a row did not trip: %s", r.state)
	}
}

func TestDefaultsAreTheOldNumbers(t *testing.T) {
	s, r, c := newRestartRig(t, Options{})
	var waits []time.Duration
	for i := 0; i < 4; i++ {
		fail(s, r, c, time.Second)
		waits = append(waits, r.nextTry.Sub(c.now()))
	}
	if waits[0] != time.Second || waits[3] != 8*time.Second {
		t.Fatalf("%v", waits)
	}
	fail(s, r, c, time.Second)
	if r.state != api.PluginError {
		t.Fatalf("the fifth fast failure did not trip: %s", r.state)
	}
	if got := (&Options{Backoff: time.Second, BackoffMax: 30 * time.Second}).wait(40); got != 30*time.Second {
		t.Fatalf("the longest wait is %v", got)
	}
}

// A longest wait below the first one is made the first one, not a shorter wait.
func TestTheLongestWaitIsNeverBelowTheFirst(t *testing.T) {
	o := Options{Backoff: 90 * time.Second, BackoffMax: 5 * time.Second}
	o.defaults()
	if o.wait(1) != 90*time.Second || o.wait(3) != 90*time.Second {
		t.Fatalf("%v %v", o.wait(1), o.wait(3))
	}
}
