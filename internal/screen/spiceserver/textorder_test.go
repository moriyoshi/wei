package spiceserver_test

import (
	"fmt"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/moriyoshi/wei/internal/screen/compositor"
	"github.com/moriyoshi/wei/internal/screen/compositor/wltest"
	"github.com/moriyoshi/wei/internal/screen/spice"
	"github.com/moriyoshi/wei/internal/screen/spiceserver"
	"github.com/moriyoshi/wei/internal/screen/spiceserver/probe"
)

func orderCaps() []int {
	return []int{spice.AgentCapMonitorsConfig, spice.AgentCapReply, spice.AgentCapTextInput, spice.AgentCapTextOrder}
}

// A guest program with a keyboard and a text field, and a viewer that asked for text and keys to be kept in order.
type orderRig struct {
	comp *compositor.Compositor
	srv  *spiceserver.Server
	wl   *wltest.Client
	ti   *wltest.TextInput
	v    *probe.Client
}

func newOrderRig(t *testing.T, caps []int, latency time.Duration) *orderRig {
	t.Helper()
	comp, srv, dial, stop := start(t)
	t.Cleanup(stop)
	path := filepath.Join(t.TempDir(), "wl")
	if err := comp.Listen(path); err != nil {
		t.Fatal(err)
	}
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
	ti.Latency = latency
	if err := ti.Enable(); err != nil {
		t.Fatal(err)
	}
	waitFor(t, "text input", comp.IMEActive)
	v := agentClient(t, &probe.Client{Dial: dial}, caps)
	return &orderRig{comp: comp, srv: srv, wl: cl, ti: ti, v: v}
}

func (r *orderRig) commit(keys uint32, text string) {
	r.v.SendAgent(spice.AgentMsgTextCommit, spice.EncodeTextOrdered(keys, []byte(text)))
}

func (r *orderRig) preedit(keys uint32, text string) {
	b, _ := spice.EncodeTextPreedit(0, int32(len(text)), text)
	r.v.SendAgent(spice.AgentMsgTextPreedit, spice.EncodeTextOrdered(keys, b))
}

func (r *orderRig) enter() {
	r.v.Key("Enter", true)
	r.v.Key("Enter", false)
}

func (r *orderRig) waitOrder(t *testing.T, n int) []string {
	t.Helper()
	var o []string
	for end := time.Now().Add(3 * time.Second); time.Now().Before(end); time.Sleep(2 * time.Millisecond) {
		if o = r.wl.Order(); len(o) >= n {
			break
		}
	}
	return o
}

func ackOf(t *testing.T, m probe.AgentMsg) uint32 {
	t.Helper()
	n, err := spice.DecodeTextAck(m.Data)
	if err != nil {
		t.Fatal(err)
	}
	return n
}

// Text that gets to the guest before the keys that were sent ahead of it waits for them: an Enter that the viewer
// sent first does not end up behind the text. This is what happens when the two connections are not equally fast.
func TestTextWaitsForTheKeysBeforeIt(t *testing.T) {
	r := newOrderRig(t, orderCaps(), 0)
	r.commit(2, "日本語") // the viewer sent Enter (down, up) first ...
	time.Sleep(60 * time.Millisecond)
	if text, _ := r.ti.Text(); text != "" {
		t.Fatalf("the text went ahead of the keys: %q", text)
	}
	r.enter() // ... and the keys arrive late
	got := r.waitOrder(t, 3)
	want := []string{"key 28 down", "key 28 up", `commit "日本語"`}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("order %q, want %q", got, want)
	}
}

// Without the wait, the text goes first, which is the order of arrival: the test above is not a coincidence.
func TestTextWithoutOrderGoesInArrivalOrder(t *testing.T) {
	r := newOrderRig(t, []int{spice.AgentCapMonitorsConfig, spice.AgentCapReply, spice.AgentCapTextInput}, 0)
	r.v.SendAgent(spice.AgentMsgTextCommit, []byte("日本語"))
	time.Sleep(60 * time.Millisecond)
	r.enter()
	got := r.waitOrder(t, 3)
	want := []string{`commit "日本語"`, "key 28 down", "key 28 up"}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("order %q, want %q", got, want)
	}
	noAgent(t, r.v, spice.AgentMsgTextAck, 100*time.Millisecond)
}

// Keys that are already there are not waited for, and keys that never come are waited for only so long.
func TestTextWaitIsShort(t *testing.T) {
	r := newOrderRig(t, orderCaps(), 0)
	r.enter()
	time.Sleep(50 * time.Millisecond)
	t0 := time.Now()
	r.commit(2, "a")
	if got := r.ti; waitText(got, "a", 2*time.Second) != "a" {
		t.Fatal("no text")
	}
	if d := time.Since(t0); d > spice.TextOrderWait/2 {
		t.Fatalf("waited %v for keys that were there", d)
	}
	t0 = time.Now()
	r.commit(9, "b") // seven keys that never come
	if waitText(r.ti, "ab", 2*time.Second) != "ab" {
		t.Fatal("the text did not come after the wait")
	}
	if d := time.Since(t0); d < spice.TextOrderWait*8/10 || d > spice.TextOrderWait*3 {
		t.Fatalf("waited %v for keys that never come, want about %v", d, spice.TextOrderWait)
	}
}

func waitText(ti *wltest.TextInput, want string, within time.Duration) string {
	var got string
	for end := time.Now().Add(within); time.Now().Before(end); time.Sleep(2 * time.Millisecond) {
		if got, _ = ti.Text(); got == want {
			break
		}
	}
	return got
}

// A viewer that sends its Enter as soon as a commit is acknowledged cannot get it in front of the text, however
// slowly the program takes the text and however many commits are in a row.
func TestKeysAfterAnAcknowledgedCommitComeAfterIt(t *testing.T) {
	r := newOrderRig(t, orderCaps(), 15*time.Millisecond)
	r.preedit(0, "に")
	r.commit(0, "日")
	r.preedit(0, "ほ")
	r.commit(0, "本")
	ack := ackOf(t, nextAgent(t, r.v, spice.AgentMsgTextAck))
	if ack != 2 {
		t.Fatalf("the first acknowledgement is %d, want 2 (a preedit and a commit)", ack)
	}
	if ack = ackOf(t, nextAgent(t, r.v, spice.AgentMsgTextAck)); ack != 4 {
		t.Fatalf("the second acknowledgement is %d, want 4", ack)
	}
	r.v.Key("Enter", true) // the viewer held it until the acknowledgement
	r.v.Key("Enter", false)
	got := r.waitOrder(t, 5)
	i := 0
	for ; i < len(got) && !strings.HasPrefix(got[i], "key"); i++ {
	}
	if i < 2 || got[len(got)-2] != "key 28 down" || got[len(got)-1] != "key 28 up" || strings.Contains(strings.Join(got[:i], ""), "key") {
		t.Fatalf("order %q", got)
	}
	if text, _ := r.ti.Text(); text != "日本" {
		t.Fatalf("text %q", text)
	}
}

// Commits that are dropped are counted and acknowledged too, or the viewer would hold its keys.
func TestDroppedCommitsAreAcknowledged(t *testing.T) {
	r := newOrderRig(t, orderCaps(), 0)
	if err := r.ti.Disable(); err != nil {
		t.Fatal(err)
	}
	waitFor(t, "text input off", func() bool { return !r.comp.IMEActive() })
	r.preedit(0, "に")
	r.commit(0, "日") // nowhere to go
	if n := ackOf(t, nextAgent(t, r.v, spice.AgentMsgTextAck)); n != 2 {
		t.Fatalf("acknowledged %d, want 2", n)
	}
	r.commit(0, "本")
	if n := ackOf(t, nextAgent(t, r.v, spice.AgentMsgTextAck)); n != 3 {
		t.Fatalf("acknowledged %d, want 3", n)
	}
	if text, _ := r.ti.Text(); text != "" {
		t.Fatalf("text %q", text)
	}
}

// The key count starts again with a new inputs channel, and the number of texts with a new agent connection.
func TestTextOrderRestarts(t *testing.T) {
	r := newOrderRig(t, orderCaps(), 0)
	r.enter()
	r.commit(2, "a")
	nextAgent(t, r.v, spice.AgentMsgTextAck)
	r.v.StartAgent()
	nextAgent(t, r.v, spice.AgentMsgAnnounceCapabilities)
	r.commit(0, "b")
	if n := ackOf(t, nextAgent(t, r.v, spice.AgentMsgTextAck)); n != 1 {
		t.Fatalf("the count of an agent connection that started again is %d, want 1", n)
	}
}

// A viewer that announced the order but sends a body that is too short ends its session, as for any bad message.
func TestTextOrderRefusesShortBodies(t *testing.T) {
	for name, typ := range map[string]uint32{"preedit": spice.AgentMsgTextPreedit, "commit": spice.AgentMsgTextCommit} {
		t.Run(name, func(t *testing.T) {
			r := newOrderRig(t, orderCaps(), 0)
			r.v.SendAgent(typ, []byte{1, 2})
			select {
			case <-r.v.Errs:
			case <-time.After(3 * time.Second):
				t.Fatal("the session lives")
			}
		})
	}
}

// The order needs text input: with 49 alone nothing is done and nothing is sent.
func TestTextOrderNeedsTextInput(t *testing.T) {
	r := newOrderRig(t, []int{spice.AgentCapMonitorsConfig, spice.AgentCapReply, spice.AgentCapTextOrder}, 0)
	r.commit(0, "a")
	noAgent(t, r.v, spice.AgentMsgTextAck, 150*time.Millisecond)
	if text, _ := r.ti.Text(); text != "" {
		t.Fatalf("text %q", text)
	}
}

// Many keys and texts, and whatever the order of arrival, the program sees what the viewer sent in the order it
// sent it.
func TestTextAndKeysKeepTheViewersOrder(t *testing.T) {
	r := newOrderRig(t, orderCaps(), 2*time.Millisecond)
	var want []string
	keys := uint32(0)
	for i := 0; i < 12; i++ {
		s := fmt.Sprintf("%c", 'a'+i)
		if i%2 == 0 {
			// a key, then the text behind it, the text arriving first
			r.commit(keys+2, s)
			time.Sleep(3 * time.Millisecond)
			r.enter()
			keys += 2
			nextAgent(t, r.v, spice.AgentMsgTextAck)
			want = append(want, "key 28 down", "key 28 up", fmt.Sprintf("commit %q", s))
		} else {
			// text, then a key that waits for the acknowledgement
			r.commit(keys, s)
			nextAgent(t, r.v, spice.AgentMsgTextAck)
			r.enter()
			keys += 2
			want = append(want, fmt.Sprintf("commit %q", s), "key 28 down", "key 28 up")
		}
	}
	got := r.waitOrder(t, len(want))
	// the program's answers (preedit lines) do not appear: only commits and keys are logged
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("order\n%q\nwant\n%q", got, want)
	}
}
