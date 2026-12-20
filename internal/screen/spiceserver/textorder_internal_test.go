package spiceserver

import (
	"testing"
	"time"
)

func TestKeyCountWait(t *testing.T) {
	var k keyCount
	stop := make(chan struct{})
	if !k.wait(0, time.Second, stop) {
		t.Fatal("zero keys are always there")
	}
	t0 := time.Now()
	if k.wait(1, 30*time.Millisecond, stop) || time.Since(t0) < 25*time.Millisecond {
		t.Fatal("a key that does not come was not waited for")
	}
	go func() { time.Sleep(20 * time.Millisecond); k.add() }()
	if !k.wait(1, time.Second, stop) {
		t.Fatal("the key was not noticed")
	}
	// a reset starts the count again
	k.reset()
	if k.wait(1, 20*time.Millisecond, stop) {
		t.Fatal("the count was not reset")
	}
	// the count wraps: 2^32-1 keys and two more
	k.n = ^uint32(0)
	k.add()
	k.add()
	if !k.wait(^uint32(0), time.Second, stop) || !k.wait(1, time.Second, stop) {
		t.Fatal("the count does not wrap")
	}
	// a count from far ahead is waited for, not taken as reached
	if k.wait(k.n+5, 20*time.Millisecond, stop) {
		t.Fatal("keys ahead were counted as there")
	}
	close(stop)
	t0 = time.Now()
	if k.wait(k.n+1, 5*time.Second, stop) || time.Since(t0) > time.Second {
		t.Fatal("the wait does not end with the session")
	}
}
