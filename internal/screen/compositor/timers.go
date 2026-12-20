package compositor

import "time"

// ctimer is a call that waits for its time on the compositor goroutine.
type ctimer struct {
	at time.Time
	f  func()
}

// after calls f on the compositor goroutine after d. Only the compositor
// goroutine may call it.
func (c *Compositor) after(d time.Duration, f func()) *ctimer {
	t := &ctimer{at: time.Now().Add(d), f: f}
	c.timers = append(c.timers, t)
	c.armTimer()
	return t
}

// cancelTimer drops t, if it has not run.
func (c *Compositor) cancelTimer(t *ctimer) {
	for i, q := range c.timers {
		if q == t {
			c.timers = append(c.timers[:i], c.timers[i+1:]...)
			break
		}
	}
}

func (c *Compositor) armTimer() {
	if !c.timerC.Stop() {
		select {
		case <-c.timerC.C:
		default:
		}
	}
	if len(c.timers) == 0 {
		return
	}
	next := c.timers[0].at
	for _, t := range c.timers {
		if t.at.Before(next) {
			next = t.at
		}
	}
	c.timerC.Reset(max(time.Until(next), 0))
}

func (c *Compositor) runTimers() {
	now := time.Now()
	var due []*ctimer
	rest := c.timers[:0:0]
	for _, t := range c.timers {
		if !t.at.After(now) {
			due = append(due, t)
		} else {
			rest = append(rest, t)
		}
	}
	c.timers = rest
	for _, t := range due {
		t.f()
	}
	c.runLater()
	c.armTimer()
}
