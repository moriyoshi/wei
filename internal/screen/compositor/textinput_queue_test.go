package compositor

import (
	"fmt"
	"math/rand"
	"strings"
	"testing"
	"time"

	"github.com/moriyoshi/wei/internal/screen/compositor/wltest"
)

// imeRig is a compositor, a window and a text input that behaves like a
// toolkit's.
type imeTestRig struct {
	c  *Compositor
	cl *wltest.Client
	ti *wltest.TextInput
}

func newIMETestRig(t *testing.T, latency time.Duration, dropStale bool) *imeTestRig {
	t.Helper()
	c, path, stop := startCompositor(t)
	t.Cleanup(stop)
	cl, err := wltest.Dial(path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(cl.Close)
	if err := cl.Keyboard(); err != nil {
		t.Fatal(err)
	}
	if _, err := cl.OpenWindow("T", "t.app", 300, 200, 0x336699); err != nil {
		t.Fatal(err)
	}
	ti, err := cl.OpenTextInput()
	if err != nil {
		t.Fatal(err)
	}
	ti.Latency, ti.DropStale = latency, dropStale
	if err := ti.Enable(); err != nil {
		t.Fatal(err)
	}
	for end := time.Now().Add(2 * time.Second); !c.IMEActive() && time.Now().Before(end); time.Sleep(5 * time.Millisecond) {
	}
	if !c.IMEActive() {
		t.Fatal("text input is not active")
	}
	return &imeTestRig{c: c, cl: cl, ti: ti}
}

func (r *imeTestRig) waitText(t *testing.T, want string, within time.Duration) string {
	t.Helper()
	var got string
	for end := time.Now().Add(within); time.Now().Before(end); time.Sleep(2 * time.Millisecond) {
		if got, _ = r.ti.Text(); got == want {
			return got
		}
	}
	return got
}

func burstOps(c *Compositor, gap time.Duration) {
	step := func() {
		if gap > 0 {
			time.Sleep(gap)
		}
	}
	c.IMEPreedit("にほん", 0, 9)
	step()
	c.IMECommit("日本")
	step()
	c.IMEPreedit("ご", 0, 3)
	step()
	c.IMECommit("語")
}

// A client that ignores a commit string when its done event is stale (it has
// sent a commit that the done does not count) loses nothing, however fast the
// steps come and however late the client answers.
func TestIMEBurstStrictClient(t *testing.T) {
	for _, lat := range []time.Duration{0, time.Millisecond, 5 * time.Millisecond, 20 * time.Millisecond} {
		for _, gap := range []time.Duration{0, 500 * time.Microsecond, 2 * time.Millisecond, 7 * time.Millisecond, 30 * time.Millisecond} {
			t.Run(fmt.Sprintf("answers after %v, steps %v apart", lat, gap), func(t *testing.T) {
				r := newIMETestRig(t, lat, true)
				for i := 0; i < 5; i++ {
					want := strings.Repeat("日本語", i+1)
					burstOps(r.c, gap)
					if got := r.waitText(t, want, 2*time.Second); got != want {
						dones, stale, dropped := r.ti.Stats()
						t.Fatalf("burst %d: %q, want %q (%d dones, %d stale, %d dropped)\n%v", i, got, want, dones, stale, dropped, r.cl.Order())
					}
				}
				if _, stale, dropped := r.ti.Stats(); dropped != 0 {
					t.Fatalf("%d commit strings dropped (%d stale dones)", dropped, stale)
				}
			})
		}
	}
}

// A client that never answers is not waited for more than once, and still
// gets everything, in order.
func TestIMEBurstSilentClient(t *testing.T) {
	r := newIMETestRig(t, -1, true)
	start := time.Now()
	for i := 0; i < 20; i++ {
		burstOps(r.c, 0)
	}
	want := strings.Repeat("日本語", 20)
	if got := r.waitText(t, want, 3*time.Second); got != want {
		t.Fatalf("%q", got)
	}
	if d := time.Since(start); d > 4*imeAnswerWait {
		t.Fatalf("took %v: a client that never answers was waited for again and again", d)
	}
	if _, _, dropped := r.ti.Stats(); dropped != 0 {
		t.Fatalf("%d dropped", dropped)
	}
}

// Whatever the mix of steps and however slow the client, the text is the
// commits, in order, none lost, none twice.
func TestIMEOrderAndMerging(t *testing.T) {
	for _, lat := range []time.Duration{0, 3 * time.Millisecond, 15 * time.Millisecond} {
		t.Run(fmt.Sprint(lat), func(t *testing.T) {
			r := newIMETestRig(t, lat, true)
			rng := rand.New(rand.NewSource(int64(lat) + 7))
			var want strings.Builder
			for i := 0; i < 60; i++ {
				if rng.Intn(3) == 0 {
					r.c.IMEPreedit(fmt.Sprintf("p%d", i), 0, 1)
				} else {
					s := fmt.Sprintf("[%d]", i)
					want.WriteString(s)
					r.c.IMECommit(s)
				}
				if g := rng.Intn(4); g > 0 {
					time.Sleep(time.Duration(g) * time.Millisecond)
				}
			}
			if got := r.waitText(t, want.String(), 5*time.Second); got != want.String() {
				t.Fatalf("%q\nwant %q", got, want.String())
			}
			if _, _, dropped := r.ti.Stats(); dropped != 0 {
				t.Fatalf("%d dropped", dropped)
			}
		})
	}
}

// Enter right after the text does not get to the client before the text.
func TestIMEKeysWaitForText(t *testing.T) {
	r := newIMETestRig(t, 15*time.Millisecond, true)
	r.c.IMEPreedit("に", 0, 3)
	r.c.IMECommit("日本")
	r.c.IMEPreedit("ご", 0, 3)
	r.c.IMECommit("語")
	r.c.Key(28, true)
	r.c.Key(28, false)
	r.c.Key(30, true) // a
	r.c.Key(30, false)
	r.c.IMECommit("!")
	var order []string
	for end := time.Now().Add(3 * time.Second); time.Now().Before(end); time.Sleep(5 * time.Millisecond) {
		if order = r.cl.Order(); len(order) > 0 && order[len(order)-1] == "commit \"!\"" {
			break
		}
	}
	got := strings.Join(order, "; ")
	i := func(s string) int { return strings.Index(got, s) }
	// the preedit of "に" may have been replaced, the rest is in order:
	// 日本, 語, Enter down and up, a, and the "!" that came after the keys
	if !(i(`commit "日本"`) >= 0 && i(`commit "日本"`) < i(`commit "語"`) && i(`commit "語"`) < i("key 28 down") &&
		i("key 28 down") < i("key 28 up") && i("key 28 up") < i("key 30 down") && i("key 30 up") < i(`commit "!"`)) {
		t.Fatalf("order: %s", got)
	}
	// and with nothing waiting, keys are not held back
	start := time.Now()
	r.c.Key(31, true)
	r.c.Key(31, false)
	for end := time.Now().Add(time.Second); time.Now().Before(end); time.Sleep(time.Millisecond) {
		if strings.Contains(strings.Join(r.cl.Order(), ";"), "key 31 up") {
			break
		}
	}
	if d := time.Since(start); d > 40*time.Millisecond {
		t.Fatalf("a key took %v with no text waiting", d)
	}
}

// A text field that goes away with steps waiting: they are dropped, and the
// keys that waited go through.
func TestIMEFieldGoesAway(t *testing.T) {
	r := newIMETestRig(t, 200*time.Millisecond, true)
	r.c.IMECommit("a")
	r.c.IMECommit("b")
	r.c.IMECommit("c")
	r.c.Key(28, true)
	r.c.Key(28, false)
	time.Sleep(20 * time.Millisecond)
	if err := r.ti.Disable(); err != nil {
		t.Fatal(err)
	}
	for end := time.Now().Add(2 * time.Second); time.Now().Before(end); time.Sleep(5 * time.Millisecond) {
		if strings.Contains(strings.Join(r.cl.Order(), ";"), "key 28 up") {
			break
		}
	}
	order := strings.Join(r.cl.Order(), "; ")
	if !strings.Contains(order, "key 28 down; key 28 up") {
		t.Fatalf("the key never came: %s", order)
	}
	if strings.Contains(order, `commit "b"`) || strings.Contains(order, `commit "c"`) {
		t.Fatalf("steps of a field that is gone were sent: %s", order)
	}
	// nothing is stuck: a later key is not held
	r.c.Key(30, true)
	r.c.Key(30, false)
	for end := time.Now().Add(time.Second); time.Now().Before(end); time.Sleep(5 * time.Millisecond) {
		if strings.Contains(strings.Join(r.cl.Order(), ";"), "key 30 up") {
			return
		}
	}
	t.Fatalf("a later key never came: %v", r.cl.Order())
}
