package spiceserver

import (
	"sync"
	"time"
)

// Keys travel on the inputs channel and composed text on the main channel's agent connection, two TCP connections
// that nothing orders against each other. When the viewer and the guest both announced spice.AgentCapTextOrder the
// order is kept by hand:
//
//   - Text after keys: a preedit or a commit starts with the number of key events the viewer sent before it. The
//     guest waits until the inputs channel has handed it that many (at most spice.TextOrderWait) and only then
//     passes the text on.
//   - Keys after text: the guest acknowledges each commit (spice.AgentMsgTextAck) once the commit is in the
//     compositor's queue, and the viewer holds its key events until then. The compositor's queue keeps the keys
//     that come after in the order they arrived, so an acknowledged commit can no longer be overtaken. Preedits
//     are counted, and acknowledged with the next commit.

// keyCount counts the key events (down and up) that the inputs channel has handed to the compositor.
type keyCount struct {
	mu      sync.Mutex
	n       uint32
	changed chan struct{} // closed, and replaced, when n changes
}

func (k *keyCount) wake() {
	if k.changed != nil {
		close(k.changed)
	}
	k.changed = make(chan struct{})
}

// add counts one key event, after it was handed on.
func (k *keyCount) add() {
	k.mu.Lock()
	k.n++
	k.wake()
	k.mu.Unlock()
}

// reset starts again at zero: the inputs channel is a new one, and so is the viewer's count.
func (k *keyCount) reset() {
	k.mu.Lock()
	k.n = 0
	k.wake()
	k.mu.Unlock()
}

// wait returns when at least want key events were counted, or after d, or when stop is closed. It reports
// whether the count was reached. The count wraps around at 2^32, so it is compared as a distance.
func (k *keyCount) wait(want uint32, d time.Duration, stop <-chan struct{}) bool {
	var timer *time.Timer
	var expired <-chan time.Time
	for {
		k.mu.Lock()
		if int32(k.n-want) >= 0 {
			k.mu.Unlock()
			if timer != nil {
				timer.Stop()
			}
			return true
		}
		if k.changed == nil {
			k.changed = make(chan struct{})
		}
		ch := k.changed
		k.mu.Unlock()
		if timer == nil {
			timer = time.NewTimer(d)
			expired = timer.C
		}
		select {
		case <-ch:
		case <-expired:
			return false
		case <-stop:
			timer.Stop()
			return false
		}
	}
}
