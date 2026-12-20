package guest

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"sync"
	"time"

	"github.com/moriyoshi/wei/internal/agent/api"
	"github.com/moriyoshi/wei/internal/agent/mux"
)

// The resolver's questions for the host (phase 2, .agents/docs/design/agent-resolver.md, "The protocol on the channel"). A question about a name outside the
// zone becomes a stream of the control session (api.PathResolverControl): one line out (api.ResolverQuestion), one line back (api.ResolverAnswer). The host
// judges the name as it judges every other, asks a person when no rule covers it, resolves it and answers; the agent builds the DNS answer from the line.
//
// What the agent does for itself, and why:
//
//   - It coalesces identical questions in flight (same name and type): one stream, every waiting client gets the answer. A library retries a question
//     every few seconds while a person is asked, and the stream slots (and the person) are spared the repeats.
//   - It limits what it sends (50 a second, a burst of 100, at most 24 streams open and 256 questions waiting): it spares the channel and makes the common
//     failure quick. It is not a boundary (a root process in the machine can speak the session itself): the host's own limits are the ones that count.
//   - It keeps no answer cache. A hit would skip the host's judgement (a rule that was withdrawn would still be obeyed until the TTL), hide repeated lookups
//     from the audit, and age the host's ring of lookups out of step.
//   - When the host is not attached it answers SERVFAIL at once with an extended error that says so, after waiting a second for the session to come back.

const (
	fwdRate        = 50.0 // questions a second sent to the host
	fwdBurst       = 100.0
	fwdWaiting     = 256 // questions that wait for an answer at once (coalesced ones included)
	fwdAwaitHost   = time.Second
	fwdSlack       = 5 * time.Second // what the agent waits for an answer beyond the hold time
	fwdHeldAfter   = time.Second
	fwdAwayText    = "wei: the host is not attached"
	fwdFailPrefix  = "wei: "
	fwdAnswerLimit = api.MaxResolverAnswerLine
)

// outwardResult is what the engine gets for a question: the host's answer (or the agent's own, when the host did not answer), or the order to give none.
type outwardResult struct {
	ans     api.ResolverAnswer
	dropped bool
}

// outwardAsker answers questions about names outside the zone.
type outwardAsker interface {
	ask(name string, qtype uint16) outwardResult
}

type fkey struct {
	name  string
	qtype uint16
}

// flight is one stream's worth of question, with everyone who waits for its answer.
type flight struct {
	done chan struct{}
	res  outwardResult
}

// forwarder holds the control session and the questions in flight.
type forwarder struct {
	ctr  *resCounters
	now  func() time.Time
	hold func() time.Duration
	// awaitHost is how long a question waits for the session to be there (fwdAwaitHost); slack what the agent waits beyond the hold time (fwdSlack);
	// heldAfter the time after which a question counts as held (fwdHeldAfter). Tests make them short.
	awaitHost, slack, heldAfter time.Duration
	muxCfg                      mux.Config

	mu      sync.Mutex
	sess    *mux.Session
	up      chan struct{} // closed while a session is attached
	flights map[fkey]*flight
	waiting int
	tokens  float64
	at      time.Time
	dropped int // questions the bucket dropped since the last stream
}

func newForwarder(ctr *resCounters, hold func() time.Duration) *forwarder {
	return &forwarder{ctr: ctr, now: time.Now, hold: hold, awaitHost: fwdAwaitHost, slack: fwdSlack, heldAfter: fwdHeldAfter, up: make(chan struct{}), flights: map[fkey]*flight{}}
}

// attach runs the control session on conn until it ends. A newer one replaces an older one.
func (f *forwarder) attach(conn net.Conn, br io.Reader, logf func(string, ...any)) {
	cfg := f.muxCfg
	cfg.Agent = "wei-agent"
	sess, err := mux.Client(br, conn, conn, cfg)
	if err != nil {
		if logf != nil {
			logf("resolver: control session: %v", err)
		}
		_ = conn.Close()
		return
	}
	f.setSession(sess)
	<-sess.Done()
	f.clearSession(sess)
}

func (f *forwarder) setSession(sess *mux.Session) {
	f.mu.Lock()
	old := f.sess
	f.sess = sess
	select {
	case <-f.up:
	default:
		close(f.up)
	}
	f.mu.Unlock()
	if old != nil {
		_ = old.Close()
	}
}

func (f *forwarder) clearSession(sess *mux.Session) {
	f.mu.Lock()
	if f.sess == sess {
		f.sess = nil
		f.up = make(chan struct{})
	}
	f.mu.Unlock()
}

// attached says whether a session is there.
func (f *forwarder) attached() bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.sess != nil
}

// close ends the session (the resolver was removed).
func (f *forwarder) close() {
	f.mu.Lock()
	s := f.sess
	f.mu.Unlock()
	if s != nil {
		_ = s.Close()
	}
}

func (f *forwarder) take() bool {
	t := f.now()
	if f.at.IsZero() {
		f.tokens, f.at = fwdBurst, t
	}
	f.tokens = min(fwdBurst, f.tokens+t.Sub(f.at).Seconds()*fwdRate)
	f.at = t
	if f.tokens < 1 {
		return false
	}
	f.tokens--
	return true
}

// ask is outwardAsker.
func (f *forwarder) ask(name string, qtype uint16) outwardResult {
	f.mu.Lock()
	if !f.take() || f.waiting >= fwdWaiting {
		f.dropped++
		f.mu.Unlock()
		f.ctr.dropped.Add(1)
		return outwardResult{dropped: true}
	}
	k := fkey{name, qtype}
	fl := f.flights[k]
	start := false
	if fl == nil {
		if len(f.flights) >= api.ResolverInflight {
			f.dropped++
			f.mu.Unlock()
			f.ctr.dropped.Add(1)
			return outwardResult{dropped: true}
		}
		fl = &flight{done: make(chan struct{})}
		f.flights[k] = fl
		start = true
	} else {
		f.ctr.coalesced.Add(1)
	}
	f.waiting++
	f.mu.Unlock()
	if start {
		go f.run(k, fl)
	}
	<-fl.done
	f.mu.Lock()
	f.waiting--
	f.mu.Unlock()
	return fl.res
}

func failAnswer(why string) api.ResolverAnswer {
	return api.ResolverAnswer{RCode: api.ResolverRCodeServFail, EDE: api.ResolverEDENetwork, Why: why}
}

// session is the one to use, waiting a moment for one to come when there is none.
func (f *forwarder) session() *mux.Session {
	f.mu.Lock()
	s, up := f.sess, f.up
	f.mu.Unlock()
	if s != nil {
		return s
	}
	t := time.NewTimer(f.awaitHost)
	defer t.Stop()
	select {
	case <-up:
	case <-t.C:
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.sess
}

// run is the stream of one flight: it ends with the answer in the flight.
func (f *forwarder) run(k fkey, fl *flight) {
	start := f.now()
	res := f.exchange(k)
	if f.now().Sub(start) > f.heldAfter {
		f.ctr.held.Add(1)
	}
	fl.res = res
	f.mu.Lock()
	delete(f.flights, k)
	f.mu.Unlock()
	close(fl.done)
}

func (f *forwarder) exchange(k fkey) outwardResult {
	sess := f.session()
	if sess == nil {
		f.ctr.away.Add(1)
		return outwardResult{ans: failAnswer(fwdAwayText)}
	}
	hold := f.hold()
	ctx, cancel := context.WithTimeout(context.Background(), hold+f.slack)
	defer cancel()
	st, err := sess.Open(ctx, api.ResolverTargetDNS)
	if err != nil {
		f.ctr.away.Add(1)
		return outwardResult{ans: failAnswer(awayWhy(err))}
	}
	defer func() { _ = st.Close() }()
	f.mu.Lock()
	dropped := min(f.dropped, api.MaxResolverDropped)
	f.dropped = 0
	f.mu.Unlock()
	f.ctr.forwarded.Add(1)
	line, _ := json.Marshal(api.ResolverQuestion{Name: k.name, Type: int(k.qtype), Dropped: dropped})
	deadline, _ := ctx.Deadline()
	_ = st.SetDeadline(deadline)
	if _, err := st.Write(append(line, '\n')); err != nil {
		f.ctr.away.Add(1)
		return outwardResult{ans: failAnswer(awayWhy(err))}
	}
	_ = st.CloseWrite()
	br := bufio.NewReaderSize(st, 512)
	raw, err := api.ReadLine(br, api.MaxResolverAnswerLine)
	if err != nil {
		f.ctr.away.Add(1)
		return outwardResult{ans: failAnswer(awayWhy(err))}
	}
	ans, err := api.ParseResolverAnswer(raw)
	if err != nil {
		f.ctr.away.Add(1)
		return outwardResult{ans: failAnswer(fmt.Sprintf("%sthe host's answer was not understood (%v)", fwdFailPrefix, err))}
	}
	if ans.Drop {
		f.ctr.dropped.Add(1)
		return outwardResult{dropped: true}
	}
	return outwardResult{ans: ans}
}

// awayWhy is the text of an extended error for a stream that failed.
func awayWhy(err error) string {
	if errors.Is(err, context.DeadlineExceeded) || errors.Is(err, os.ErrDeadlineExceeded) {
		return "wei: the host did not answer in time"
	}
	return "wei: the host went away"
}
