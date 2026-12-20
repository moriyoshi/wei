package client_test

import (
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/moriyoshi/wei/internal/screen/client"
	"github.com/moriyoshi/wei/internal/screen/scriptspice"
	"github.com/moriyoshi/wei/internal/screen/spice"
)

func orderRig(t *testing.T, so scriptspice.Options) *rig {
	t.Helper()
	so.Width, so.Height, so.TextInput = 320, 240, true
	r := newRig(t, so, client.Options{TextInput: true})
	r.run()
	r.waitSize(320, 240)
	waitFor(t, "text input", func() bool { return r.cl.TextInputSupported() })
	waitFor(t, "inputs", func() bool { return r.cl.InputReady() })
	// the capability list the guest announces is read from the agent's answer: give it a moment to arrive
	waitFor(t, "client caps", func() bool { return r.clientHasCap(spice.AgentCapTextOrder) })
	return r
}

// kinds is the order of what the guest saw, text and keys, as one word each.
func kinds(r *rig) []string {
	var out []string
	for _, e := range r.srv.Events() {
		switch {
		case strings.HasPrefix(e, "agent commit"):
			out = append(out, "commit")
		case strings.HasPrefix(e, "agent preedit"):
			out = append(out, "preedit")
		case strings.HasPrefix(e, "key "):
			out = append(out, e)
		}
	}
	return out
}

func waitKinds(t *testing.T, r *rig, want ...string) {
	t.Helper()
	waitFor(t, "events", func() bool { return len(kinds(r)) >= len(want) })
	if got := kinds(r); !slices.Equal(got, want) {
		t.Fatalf("the guest saw %v, want %v", got, want)
	}
}

// An Enter typed right after a commit must not get to the guest before the text, although the keys travel on
// another connection that is faster here.
func TestKeyWaitsForTheCommitBeforeIt(t *testing.T) {
	r := orderRig(t, scriptspice.Options{TextDelay: 150 * time.Millisecond})
	if err := r.cl.TextCommit("日本語"); err != nil {
		t.Fatal(err)
	}
	if err := r.cl.Key("Enter", true); err != nil {
		t.Fatal(err)
	}
	if err := r.cl.Key("Enter", false); err != nil {
		t.Fatal(err)
	}
	waitKinds(t, r, "commit", "key down 0x1c", "key up 0x9c")
}

// And the other way round: text typed right after a key waits for it in the guest.
func TestTextWaitsForTheKeysBeforeIt(t *testing.T) {
	r := orderRig(t, scriptspice.Options{KeyDelay: 80 * time.Millisecond})
	if err := r.cl.Key("KeyA", true); err != nil {
		t.Fatal(err)
	}
	if err := r.cl.Key("KeyA", false); err != nil {
		t.Fatal(err)
	}
	if err := r.cl.TextCommit("あ"); err != nil {
		t.Fatal(err)
	}
	waitKinds(t, r, "key down 0x1e", "key up 0x9e", "commit")
}

// A burst of both, the way an input method and a typist do it, comes out in the order it went in.
func TestBurstKeepsItsOrder(t *testing.T) {
	r := orderRig(t, scriptspice.Options{TextDelay: 8 * time.Millisecond, KeyDelay: 3 * time.Millisecond, TextAckDelay: 4 * time.Millisecond})
	var want []string
	for i := 0; i < 5; i++ {
		_ = r.cl.TextPreedit(3, 3, "ご")
		_ = r.cl.TextCommit("語")
		_ = r.cl.Key("KeyA", true)
		_ = r.cl.Key("KeyA", false)
		want = append(want, "preedit", "commit", "key down 0x1e", "key up 0x9e")
	}
	_ = r.cl.Key("Enter", true)
	want = append(want, "key down 0x1c")
	waitKinds(t, r, want...)
}

func TestNothingWaitsWhenNothingIsPending(t *testing.T) {
	r := orderRig(t, scriptspice.Options{NoTextAck: true})
	// a preedit is shown, not committed: keys don't wait for an acknowledgement of it
	_ = r.cl.TextPreedit(3, 3, "ご")
	start := time.Now()
	_ = r.cl.Key("KeyA", true)
	r.event("key down 0x1e", 0)
	if d := time.Since(start); d > 100*time.Millisecond {
		t.Fatalf("a key waited %v with no commit pending", d)
	}
}

func TestAGuestThatNeverAcknowledgesHoldsKeysOnlyBriefly(t *testing.T) {
	r := orderRig(t, scriptspice.Options{NoTextAck: true})
	_ = r.cl.TextCommit("あ")
	start := time.Now()
	_ = r.cl.Key("KeyA", true)
	r.event("key down 0x1e", 0)
	d := time.Since(start)
	if d < spice.TextOrderWait-50*time.Millisecond || d > 2*time.Second {
		t.Fatalf("the key was held for %v, want about %v", d, spice.TextOrderWait)
	}
}

func TestWithoutTheCapabilityNothingIsHeldOrCounted(t *testing.T) {
	r := orderRig2(t, scriptspice.Options{NoTextOrder: true, TextDelay: 150 * time.Millisecond})
	_ = r.cl.TextCommit("あ")
	_ = r.cl.Key("KeyA", true)
	// the old behaviour: the key is not held back, and the commit is a bare text
	waitKinds(t, r, "key down 0x1e", "commit")
	if r.clientHasCap(spice.AgentCapTextOrder) != true { // the client still announces it; the guest didn't
		t.Fatal("the client stopped announcing the capability")
	}
	for _, e := range r.srv.Events() {
		if strings.HasPrefix(e, "agent commit") && e != `agent commit "あ" err=false` {
			t.Fatalf("a commit without the capability is not plain text: %s", e)
		}
	}
}

// orderRig2 is orderRig for a guest that doesn't announce bit 49.
func orderRig2(t *testing.T, so scriptspice.Options) *rig {
	t.Helper()
	so.Width, so.Height, so.TextInput = 320, 240, true
	r := newRig(t, so, client.Options{TextInput: true})
	r.run()
	r.waitSize(320, 240)
	waitFor(t, "text input", func() bool { return r.cl.TextInputSupported() })
	waitFor(t, "inputs", func() bool { return r.cl.InputReady() })
	return r
}

// A burst that takes longer than spice.TextOrderWait as a whole, from a guest that answers every commit well
// within it, must keep its order: the time limit is for an acknowledgement that does not come, counted from
// the commit it is for, not from the first key that was held. Here the guest takes 80 ms for each text
// message, so a commit is sent about 160 ms before it is acknowledged and the burst lasts about 650 ms; the
// first key was held at the start, so a limit counted from it ended at 250 ms, while the second commit was
// still unanswered, and let the second key press pass it. (It failed in every run before.)
func TestALongBurstFromAnAnsweringGuestKeepsItsOrder(t *testing.T) {
	r := orderRig(t, scriptspice.Options{TextDelay: 80 * time.Millisecond, KeyDelay: 3 * time.Millisecond, TextAckDelay: 4 * time.Millisecond})
	var want []string
	start := time.Now()
	for i := 0; i < 4; i++ {
		_ = r.cl.TextPreedit(3, 3, "ご")
		_ = r.cl.TextCommit("語")
		_ = r.cl.Key("KeyA", true)
		_ = r.cl.Key("KeyA", false)
		want = append(want, "preedit", "commit", "key down 0x1e", "key up 0x9e")
	}
	waitKinds(t, r, want...)
	if d := time.Since(start); d < spice.TextOrderWait {
		t.Fatalf("the burst took only %v: it must outlast the time limit (%v) to show anything", d, spice.TextOrderWait)
	}
}
