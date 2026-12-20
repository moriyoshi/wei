package otlprouter

import (
	"net/http"
	"slices"
	"time"
)

// work is the one goroutine of a sink's queue: it delivers in order, one delivery at a time, so that a slow sink holds back its own queue and
// nobody else's.
func (r *Router) work(q *queue) {
	defer r.wg.Done()
	for {
		r.mu.Lock()
		if r.closed {
			q.running = false
			r.mu.Unlock()
			return
		}
		r.expire(q)
		if len(q.items) == 0 {
			r.mu.Unlock()
			t := time.NewTimer(r.o.IdleExit)
			select {
			case <-q.wake:
				t.Stop()
				continue
			case <-r.ctx.Done():
				t.Stop()
				r.mu.Lock()
				q.running = false
				r.mu.Unlock()
				return
			case <-t.C:
			}
			r.mu.Lock()
			if len(q.items) == 0 && !r.closed {
				q.running = false
				if r.qs[q.key] == q {
					delete(r.qs, q.key)
				}
				r.mu.Unlock()
				return
			}
			r.mu.Unlock()
			continue
		}
		head := q.items[0]
		if wait := head.at.Add(r.o.Linger).Sub(r.o.Now()); r.o.Linger > 0 && wait > 0 && !head.json && !head.solo && q.bytes < int64(r.o.BatchBytes) {
			r.mu.Unlock()
			r.sleep(wait)
			continue
		}
		items := r.takeBatch(q)
		r.mu.Unlock()
		r.deliver(q, items)
	}
}

// sleep waits for d, or for the router to close (false).
func (r *Router) sleep(d time.Duration) bool {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-t.C:
		return true
	case <-r.ctx.Done():
		return false
	}
}

// expire drops the requests that waited longer than MaxAge. r.mu is held.
func (r *Router) expire(q *queue) {
	now := r.o.Now()
	q.items = slices.DeleteFunc(q.items, func(it *item) bool {
		if now.Sub(it.at) <= r.o.MaxAge {
			return false
		}
		r.release(q, it)
		c := r.statOf(q.key.env, it.machine, q.key.plugin, it.sig)
		c.queued--
		c.expired++
		c.lastErr = "a request waited too long for the plugin and was left out"
		return true
	})
}

// takeBatch removes the head of the queue, and the requests after it that can be joined to it by concatenation (same machine, signal and source,
// protobuf), up to the size the batch and the endpoint allow; they become the delivery in flight. r.mu is held.
func (r *Router) takeBatch(q *queue) []*item {
	head := q.items[0]
	limit := int64(r.o.BatchBytes)
	if head.max > 0 && head.max < limit {
		limit = head.max
	}
	batch := []*item{head}
	total := int64(len(head.body))
	rest := q.items[1:]
	if !head.json && !head.solo {
		kept := make([]*item, 0, len(rest))
		for _, it := range rest {
			if head.joinable(it) && total+int64(len(it.body)) <= limit {
				batch = append(batch, it)
				total += int64(len(it.body))
				continue
			}
			kept = append(kept, it)
		}
		rest = kept
	}
	q.items = append(q.items[:0:0], rest...)
	for _, it := range batch {
		r.release(q, it)
	}
	q.inflight, q.inflItem = total, len(batch)
	return batch
}

// join is the body of a delivery: the bodies as they are, one after the other.
func join(items []*item) []byte {
	if len(items) == 1 {
		return items[0].body
	}
	n := 0
	for _, it := range items {
		n += len(it.body)
	}
	out := make([]byte, 0, n)
	for _, it := range items {
		out = append(out, it.body...)
	}
	return out
}

func retryable(res Result) bool {
	if res.Down {
		return true
	}
	switch res.Status {
	case http.StatusTooManyRequests, http.StatusBadGateway, http.StatusServiceUnavailable, http.StatusGatewayTimeout, 0:
		return true
	}
	return false
}

func malformed(status int) bool {
	return status == http.StatusBadRequest || status == http.StatusUnsupportedMediaType || status == http.StatusUnprocessableEntity
}

// deliver makes the delivery until the sink takes it, refuses it, or the requests are too old; it holds the queue's in-flight figures meanwhile.
func (r *Router) deliver(q *queue, items []*item) {
	backoff := r.o.BackoffMin
	done := func() {
		q.inflight, q.inflItem = 0, 0
	}
	for {
		r.mu.Lock()
		if r.closed {
			r.mu.Unlock()
			return
		}
		now := r.o.Now()
		items = slices.DeleteFunc(items, func(it *item) bool {
			if now.Sub(it.at) <= r.o.MaxAge {
				return false
			}
			c := r.statOf(q.key.env, it.machine, q.key.plugin, it.sig)
			c.queued--
			c.expired++
			c.lastErr = "a request waited too long for the plugin and was left out"
			return true
		})
		q.inflight, q.inflItem = 0, len(items)
		for _, it := range items {
			q.inflight += int64(len(it.body))
		}
		if len(items) == 0 {
			done()
			r.mu.Unlock()
			return
		}
		del := r.del
		r.mu.Unlock()

		head := items[0]
		res := del.DeliverOTLP(r.ctx, Delivery{Env: q.key.env, Plugin: q.key.plugin, Machine: head.machine, Source: head.source, Signal: head.sig, JSON: head.json,
			Body: join(items), Requests: len(items)})
		if r.ctx.Err() != nil {
			return
		}

		r.mu.Lock()
		c := r.statOf(q.key.env, head.machine, q.key.plugin, head.sig)
		why := res.Err
		if why == "" {
			why = "the plugin answered " + itoa(res.Status)
		}
		switch {
		case res.Status >= 200 && res.Status < 300 && !res.Down && !res.Gone:
			for _, it := range items {
				c.sent++
				c.queued--
				c.bytes += int64(len(it.body))
			}
			c.lastAt = r.o.Now()
			done()
			r.mu.Unlock()
			return
		case res.Gone:
			c.failed += int64(len(items))
			c.queued -= int64(len(items))
			c.lastErr = why
			done()
			r.mu.Unlock()
			return
		case retryable(res):
			c.retries += int64(len(items))
			c.lastErr = why
			wait := backoff
			if res.RetryAfter > 0 {
				wait = min(res.RetryAfter, r.o.BackoffMax)
			}
			backoff = min(backoff*2, r.o.BackoffMax)
			r.mu.Unlock()
			if !r.sleep(wait) {
				return
			}
		case len(items) > 1 && malformed(res.Status):
			// The sink did not read the joined body: deliver the requests one by one, so that one that is not OTLP does not cost the others.
			for i := len(items) - 1; i >= 0; i-- {
				it := items[i]
				it.solo = true
				q.items = slices.Insert(q.items, 0, it)
				q.bytes += int64(len(it.body))
				q.perMach[it.machine] += int64(len(it.body))
			}
			c.lastErr = why + " to a joined delivery: the requests are sent one by one"
			done()
			r.mu.Unlock()
			return
		default:
			c.failed += int64(len(items))
			c.queued -= int64(len(items))
			c.lastErr = why
			done()
			r.mu.Unlock()
			return
		}
	}
}
