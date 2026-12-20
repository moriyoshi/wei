package spiceserver_test

import (
	"fmt"
	"math/rand"
	"reflect"
	"testing"
	"time"
)

// Keys of a viewer reach the program whole and in order, whatever repeats in
// them (a key pressed again shortly after it was released) and while the
// program's text field is switched on and off around them (what GTK does).
// Thousands of random lines, compared with what the program received.
func TestKeysArriveWhole(t *testing.T) {
	r := newOrderRig(t, orderCaps(), 0)
	letters := []string{"KeyS", "KeyE", "KeyT", "Minus", "KeyG", "KeyU", "Digit1"}
	codes := map[string]string{"KeyS": "31", "KeyE": "18", "KeyT": "20", "Minus": "12", "KeyG": "34", "KeyU": "22", "Digit1": "2"}
	rng := rand.New(rand.NewSource(7))
	stop := make(chan struct{})
	done := make(chan struct{})
	prng := rand.New(rand.NewSource(11))
	go func() { // the program turns its text field off and on, as toolkits do around keys
		defer close(done)
		for {
			select {
			case <-stop:
				return
			case <-time.After(time.Duration(prng.Intn(3)) * time.Millisecond):
			}
			r.ti.Disable()
			r.ti.Enable()
		}
	}()
	var want []string
	rounds := 40
	for i := 0; i < rounds; i++ {
		for n := 0; n < 14; n++ {
			k := letters[rng.Intn(len(letters))]
			r.v.Key(k, true)
			want = append(want, fmt.Sprintf("key %s down", codes[k]))
			if g := rng.Intn(3); g > 0 {
				time.Sleep(time.Duration(g) * time.Millisecond)
			}
			r.v.Key(k, false)
			want = append(want, fmt.Sprintf("key %s up", codes[k]))
		}
	}
	close(stop)
	<-done
	got := r.waitOrder(t, len(want))
	var keys []string
	for _, g := range got {
		if len(g) > 3 && g[:3] == "key" {
			keys = append(keys, g)
		}
	}
	if !reflect.DeepEqual(keys, want) {
		n := 0
		for n < len(keys) && n < len(want) && keys[n] == want[n] {
			n++
		}
		t.Fatalf("keys differ at %d of %d (got %d): want %q, got %q", n, len(want), len(keys), want[max(0, n-2):min(len(want), n+4)], keys[max(0, n-2):min(len(keys), n+4)])
	}
}
