package client

import (
	"sync"
	"time"

	"github.com/moriyoshi/wei/internal/screen/spice"
)

// Text goes to the guest over the agent channel and keys over the inputs channel: two connections, which don't
// keep their order between them. When both sides announced spice.AgentCapTextOrder the order is kept by hand:
//
//   - keys after text: while a commit has not been acknowledged by the guest (spice.AgentMsgTextAck), the key
//     events wait here, and go out in order when the acknowledgement comes, or after spice.TextOrderWait.
//   - text after keys: every preedit and commit carries the number of key events sent before it, and the guest
//     waits until it has had that many from the inputs channel (also at most spice.TextOrderWait).
//
// Nothing waits when no commit is outstanding. Without the capability nothing is held and nothing is counted on
// the wire.
type textOrder struct {
	mu      sync.Mutex
	keys    uint32 // key events sent on the inputs channel
	texts   uint32 // preedits and commits sent
	acked   uint32 // what the guest said it has dealt with
	mark    uint32 // texts as it was after the latest commit
	pending bool   // a commit is waiting for its acknowledgement
	q       []held
	timer   *time.Timer
}

type held struct {
	key bool
	do  func() error
}

func (c *Client) textOrderOn() bool {
	return c.opt.TextInput && c.guestHas(spice.AgentCapTextInput) && c.guestHas(spice.AgentCapTextOrder)
}

// sendKeyEvent sends a key down or up on the inputs channel, in order with the text that was committed before it.
func (c *Client) sendKeyEvent(ch *channel, typ uint16, body []byte) error {
	o := &c.ord
	o.mu.Lock()
	defer o.mu.Unlock()
	do := func() error {
		o.keys++
		return ch.send(typ, body)
	}
	if c.textOrderOn() && (o.pending || len(o.q) > 0) {
		o.q = append(o.q, held{key: true, do: do})
		c.armOrder()
		return nil
	}
	return do()
}

// sendText sends a preedit or a commit on the agent channel, in order with the keys sent before it.
func (c *Client) sendText(typ uint32, body []byte) error {
	if !c.textOrderOn() {
		return c.agentSend(typ, body)
	}
	o := &c.ord
	o.mu.Lock()
	defer o.mu.Unlock()
	do := func() error {
		if typ == spice.AgentMsgTextCommit {
			o.pending, o.mark = true, o.texts+1
		}
		o.texts++
		return c.agentSend(typ, spice.EncodeTextOrdered(o.keys, body))
	}
	if len(o.q) > 0 { // keys are held ahead of it
		o.q = append(o.q, held{do: do})
		c.armOrder()
		return nil
	}
	return do()
}

// drainOrder sends what is held, in order, until a key meets a commit that is still unacknowledged. o.mu is held.
func (c *Client) drainOrder() {
	o := &c.ord
	for len(o.q) > 0 {
		h := o.q[0]
		if h.key && o.pending {
			break
		}
		o.q[0] = held{}
		o.q = o.q[1:]
		if err := h.do(); err != nil {
			c.logf("held input: %v", err)
		}
	}
	c.armOrder()
}

// armOrder keeps the time limit of what is held. The limit is for an acknowledgement that does not come: it
// runs while something waits for the acknowledgement of a commit (a commit is pending and input is held), from
// the moment that began, and starts again for the next commit. Counting it from the first key that was held
// would end the wait of a long burst from a guest that answers every commit, and let the keys pass the text.
// o.mu is held.
func (c *Client) armOrder() {
	o := &c.ord
	if !o.pending || len(o.q) == 0 {
		if o.timer != nil {
			o.timer.Stop()
			o.timer = nil
		}
		return
	}
	if o.timer != nil {
		return // already counting for this commit: a new one stops it first (see textAcked)
	}
	var t *time.Timer
	t = time.AfterFunc(spice.TextOrderWait, func() {
		o.mu.Lock()
		defer o.mu.Unlock()
		if o.timer != t {
			return
		}
		o.timer = nil
		if o.pending {
			c.logf("the guest did not acknowledge the text in %v: sending the keys", spice.TextOrderWait)
			o.pending = false
		}
		c.drainOrder()
	})
	o.timer = t
}

// textAcked handles the guest's acknowledgement.
func (c *Client) textAcked(n uint32) {
	o := &c.ord
	o.mu.Lock()
	defer o.mu.Unlock()
	o.acked = n
	if o.pending && int32(o.acked-o.mark) >= 0 {
		o.pending = false
	}
	if o.timer != nil { // the guest answers: whatever is still waited for is counted from now
		o.timer.Stop()
		o.timer = nil
	}
	c.drainOrder()
}

// resetTextOrder forgets the counts of an agent connection that started or ended (the key count belongs to the
// inputs channel and stays).
func (c *Client) resetTextOrder() {
	o := &c.ord
	o.mu.Lock()
	defer o.mu.Unlock()
	o.texts, o.acked, o.mark, o.pending = 0, 0, 0, false
	c.drainOrder()
}
