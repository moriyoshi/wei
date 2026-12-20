package journal

import (
	"context"
	"errors"
	"fmt"
	"io"
	"strings"
	"time"

	"github.com/moriyoshi/wei/api"
	agentapi "github.com/moriyoshi/wei/internal/agent/api"
)

// Args says what journalctl is asked for.
type Args struct {
	// After is a cursor: the entries after it.
	After string
	// Lines is "all" (from the start of what is selected) or "0" (only what
	// comes from now on).
	Lines string
	// CurrentBoot: only the machine's current start.
	CurrentBoot bool
}

// Proc is a journalctl that runs: its output, and a way to end it.
type Proc interface {
	io.Reader
	// Wait returns when it has ended, with the start of what it said on stderr.
	Wait() (stderr string, err error)
	// Close kills it and waits for it.
	Close()
}

// Runner starts journalctl.
type Runner interface {
	// Unavailable says why there is no journal to follow ("" when there is).
	Unavailable() string
	// Follow starts journalctl following, with the arguments.
	Follow(ctx context.Context, a Args) (Proc, error)
	// Tail is the last entry of the journal, nil when it has none.
	Tail(ctx context.Context) (*Entry, error)
	// BootID is the machine's current boot id.
	BootID() string
}

// Config of a Follower.
type Config struct {
	Runner Runner
	Limits Limits
	// Now is the guest's clock.
	Now func() time.Time
	// Rate limits (zero: the contract's).
	RatePerSecond, Burst       int
	BytesPerSecond, BytesBurst int
	// PosEvery is how often a position is sent when nothing else is (the
	// keep-alive); BackoffMin and BackoffMax bound the wait to restart a
	// journalctl that ended.
	PosEvery               time.Duration
	BackoffMin, BackoffMax time.Duration
}

func (c *Config) defaults() {
	if c.Now == nil {
		c.Now = time.Now
	}
	if c.Limits.MaxMessage == 0 {
		c.Limits = DefaultLimits()
	}
	if c.RatePerSecond <= 0 {
		c.RatePerSecond = api.LogRatePerSecond
	}
	if c.Burst <= 0 {
		c.Burst = api.LogRateBurst
	}
	if c.BytesPerSecond <= 0 {
		c.BytesPerSecond = api.LogBytesPerSecond
	}
	if c.BytesBurst <= 0 {
		c.BytesBurst = api.LogBytesBurst
	}
	if c.PosEvery <= 0 {
		c.PosEvery = 15 * time.Second
	}
	if c.BackoffMin <= 0 {
		c.BackoffMin = time.Second
	}
	if c.BackoffMax <= 0 {
		c.BackoffMax = 30 * time.Second
	}
}

// Follower follows the journal for one host stream.
type Follower struct {
	c Config
}

// New makes a follower.
func New(c Config) *Follower {
	c.defaults()
	return &Follower{c: c}
}

// bucket is a token bucket over the guest's clock.
type bucket struct {
	rate, burst float64
	tokens      float64
	at          time.Time
}

func newBucket(rate, burst int, now time.Time) *bucket {
	return &bucket{rate: float64(rate), burst: float64(burst), tokens: float64(burst), at: now}
}

func (b *bucket) take(n float64, now time.Time) bool {
	if d := now.Sub(b.at); d > 0 {
		b.tokens = min(b.burst, b.tokens+d.Seconds()*b.rate)
	}
	b.at = now
	if b.tokens < n {
		return false
	}
	b.tokens -= n
	return true
}

// run state of one stream.
type run struct {
	f    *Follower
	open agentapi.LogsOpen
	send func(agentapi.LogsMsg) error

	// where the last item is
	lastC      string
	series     string
	seq        uint64
	lastTime   int64 // microseconds of the last entry
	checkFirst bool  // the next entry must be the one after the cursor
	// When the cursor is no use and the current boot is read from its beginning, what of that boot the host
	// already holds is not sent again: the entries of skipBoot up to skipMono (its monotonic clock, microseconds)
	// are skipped. The wall clock is not used: it can be set back, and entries would be lost.
	skipBoot string
	skipMono int64

	items, bytes *bucket
	dropped      api.LogDropped
	dropC        string
	dropAt       time.Time

	lastEntryAt time.Time
	lastPos     time.Time
	posUp       bool
	posBehind   int
	posC        string
	delivered   bool // an entry reached the host since the last start of journalctl
}

// errGone: the first entry shows that the cursor is not of this journal.
var errGone = errors.New("the cursor is not of this journal")

// Run follows the journal for as long as ctx lives, sending messages to send
// (which may block: the host's acknowledgements pace it). It returns when ctx
// ends, when send fails, or when the journal can't be followed (a state message
// was sent first).
func (f *Follower) Run(ctx context.Context, open agentapi.LogsOpen, send func(agentapi.LogsMsg) error) error {
	r := f.c.Runner
	if why := r.Unavailable(); why != "" {
		return send(agentapi.LogsMsg{T: agentapi.LogsState, State: string(api.LogsNoJournal), Reason: why})
	}
	st := &run{f: f, open: open, send: send, lastC: open.Cursor}
	now := f.c.Now()
	st.items = newBucket(f.rate(open.RatePerSecond, f.c.RatePerSecond), f.rate(open.Burst, f.c.Burst), now)
	st.bytes = newBucket(f.c.BytesPerSecond, f.c.BytesBurst, now)
	if err := send(agentapi.LogsMsg{T: agentapi.LogsHello, Reader: "systemd journal", Boot: r.BootID()}); err != nil {
		return err
	}
	args, err := st.plan(ctx)
	if err != nil {
		return err
	}
	backoff := f.c.BackoffMin
	fails := 0
	for ctx.Err() == nil {
		st.delivered = false
		err := st.once(ctx, args)
		if ctx.Err() != nil {
			return ctx.Err()
		}
		switch {
		case errors.Is(err, errGone):
			if args, err = st.gone(ctx, "the journal is not the one the position belongs to"); err != nil {
				return err
			}
			continue
		}
		var se *sendErr
		if errors.As(err, &se) {
			return se.err
		}
		if args.CurrentBoot && !st.delivered && err != nil {
			// No entry of this boot (a journal in memory that was cleared, a
			// clock that was set): the oldest there is, which the gap record said.
			args.CurrentBoot = false
			continue
		}
		if st.delivered {
			backoff, fails = f.c.BackoffMin, 0
		}
		fails++
		if fails > 8 {
			reason := "journalctl keeps ending"
			if err != nil {
				reason += ": " + err.Error()
			}
			_ = send(agentapi.LogsMsg{T: agentapi.LogsState, State: string(api.LogsFailing), Reason: reason})
			return fmt.Errorf("%s", reason)
		}
		if !sleep(ctx, backoff) {
			return ctx.Err()
		}
		backoff = min(backoff*2, f.c.BackoffMax)
		// From the last cursor, which the host has: what came while journalctl
		// was away is read now.
		if st.lastC != "" {
			args = Args{After: st.lastC, Lines: "all"}
			st.checkFirst = st.series != ""
		}
	}
	return ctx.Err()
}

func (f *Follower) rate(asked, max int) int {
	if asked > 0 && asked < max {
		return asked
	}
	return max
}

// sendErr is a failure to send to the host: the stream is over.
type sendErr struct{ err error }

func (e *sendErr) Error() string { return e.err.Error() }
func (e *sendErr) Unwrap() error { return e.err }

func sleep(ctx context.Context, d time.Duration) bool {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return false
	case <-t.C:
		return true
	}
}

// plan decides where to start reading from the open request, saying what is
// missing when the cursor can't be used.
func (st *run) plan(ctx context.Context) (Args, error) {
	if st.open.Cursor == "" {
		if st.open.FromStart {
			return Args{Lines: "all"}, nil
		}
		return Args{Lines: "0"}, nil
	}
	if st.open.Boot != "" && st.open.Mono > 0 {
		st.skipBoot, st.skipMono = strings.ToLower(st.open.Boot), st.open.Mono
	}
	c, ok := ParseCursor(st.open.Cursor)
	tail, err := st.f.c.Runner.Tail(ctx)
	if err != nil {
		if ctx.Err() != nil {
			return Args{}, ctx.Err()
		}
		// Can't look at the journal's end now: let the follower's own
		// restarts try again, from the cursor.
		tail = nil
		if ok {
			st.series, st.seq = c.Series, c.Seq
			st.checkFirst = true
			return Args{After: st.open.Cursor, Lines: "all"}, nil
		}
	}
	if !ok {
		return st.gone(ctx, "the position the host had is not a journal cursor")
	}
	if tail != nil && tail.SeqID == "" && tail.Seq == 0 {
		// journalctl of systemd before 254 gives no sequence numbers, so the cursor can't be judged against the
		// end of the journal. It is a position by boot and time as well, which journalctl finds on its own (the
		// entry after it, or the first one after the place it was if the entry is gone). What the host holds of the
		// boot is not sent again (skipMono), and a stretch lost to a rotation can't be seen: no record for it.
		return Args{After: st.open.Cursor, Lines: "all"}, nil
	}
	switch Classify(c, tail) {
	case Resume:
		st.series, st.seq, st.checkFirst = c.Series, c.Seq, true
		return Args{After: st.open.Cursor, Lines: "all"}, nil
	case Behind:
		// The machine was restored to an earlier state. The host says so itself (it sees Incus change the
		// instance's generation), so there is no record from here, only where to read from: the current boot,
		// from its beginning (the journal has no other place to start from that the guest does not decide).
		// A restore that keeps the boot (one with memory) makes the host read again what it has of that boot.
		st.series, st.seq, st.checkFirst, st.lastC = "", 0, false, ""
		return Args{Lines: "all", CurrentBoot: true}, nil
	default:
		why := "the journal is not the one the position belongs to (it was cleared, kept in memory across a restart, or the machine was made again)"
		if tail == nil {
			why = "the journal is empty"
		}
		return st.gone(ctx, why)
	}
}

func (st *run) gone(ctx context.Context, why string) (Args, error) {
	return st.goneKind(ctx, "gap", why+": entries between the last one kept and the start of the current boot may be missing")
}

// goneKind sends the gap and returns the arguments that read the current boot
// from its beginning (the journal has no other place to start from that the
// guest does not decide).
func (st *run) goneKind(ctx context.Context, kind, why string) (Args, error) {
	m := agentapi.LogsMsg{T: agentapi.LogsGap, Kind: kind, Reason: why, From: st.open.Time, To: st.f.c.Now().UnixMicro()}
	if st.lastTime > 0 {
		m.From = st.lastTime
	}
	st.series, st.seq, st.checkFirst, st.lastC = "", 0, false, ""
	if err := st.send(m); err != nil {
		return Args{}, err
	}
	return Args{Lines: "all", CurrentBoot: true}, nil
}

type item struct {
	e   *Entry
	err error
}

// once runs journalctl with args until it ends, handing entries to the host.
func (st *run) once(ctx context.Context, a Args) error {
	f := st.f
	pctx, cancel := context.WithCancel(ctx)
	defer cancel()
	p, err := f.c.Runner.Follow(pctx, a)
	if err != nil {
		return err
	}
	defer p.Close()
	ch := make(chan item)
	go func() {
		rd := NewReader(p, f.c.Limits)
		for {
			e, err := rd.Next()
			select {
			case ch <- item{e, err}:
			case <-pctx.Done():
				return
			}
			if err != nil {
				return
			}
		}
	}()
	tick := time.NewTicker(time.Second)
	defer tick.Stop()
	for {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-tick.C:
			if err := st.idle(); err != nil {
				return &sendErr{err}
			}
		case it := <-ch:
			if it.err != nil {
				_, werr := p.Wait()
				if it.err == io.EOF || errors.Is(it.err, io.ErrUnexpectedEOF) {
					if werr != nil {
						return werr
					}
					return errors.New("journalctl ended")
				}
				return it.err
			}
			if err := st.entry(it.e); err != nil {
				if errors.Is(err, errGone) {
					return err
				}
				return &sendErr{err}
			}
		}
	}
}

// entry deals with one entry that journalctl gave.
func (st *run) entry(e *Entry) error {
	f := st.f
	now := f.c.Now()
	if st.skipMono > 0 && e.Mono > 0 && e.Mono <= st.skipMono && strings.EqualFold(e.Boot, st.skipBoot) && st.series == "" {
		return nil // of the same boot, and the host has it (the position it had is gone, the boot is not)
	}
	if st.series != "" && e.SeqID != "" && strings.EqualFold(e.SeqID, st.series) && e.Seq <= st.seq {
		return nil // journalctl gave the entry of the cursor or one before it again
	}
	if st.checkFirst {
		st.checkFirst = false
		if st.series != "" {
			if e.SeqID != "" && !strings.EqualFold(e.SeqID, st.series) {
				return errGone
			}
			if e.SeqID != "" && e.Seq > st.seq+1 {
				m := agentapi.LogsMsg{T: agentapi.LogsGap, Kind: "gap", C: st.lastC, From: st.lastTime, To: e.Realtime, Entries: int64(e.Seq - st.seq - 1),
					Reason: fmt.Sprintf("the journal no longer had %d entries after the last one kept (it was vacuumed or rotated before they were read)", e.Seq-st.seq-1)}
				if m.From == 0 {
					m.From = st.open.Time
				}
				if err := st.send(m); err != nil {
					return err
				}
			}
		}
	}
	if e.SeqID != "" {
		st.series, st.seq = strings.ToLower(e.SeqID), e.Seq
	}
	st.lastTime = e.Realtime
	st.lastEntryAt = now

	cost := float64(len(e.Message) + 100)
	if !st.items.take(1, now) || !st.bytes.take(cost, now) {
		st.dropped.Rate++
		st.dropC = e.Cursor
		st.lastC = e.Cursor
		return st.flushDrop(now, false)
	}
	if err := st.flushDrop(now, true); err != nil {
		return err
	}
	m := agentapi.LogsMsg{T: agentapi.LogsEntry, C: e.Cursor, TS: e.Realtime, Mono: e.Mono, Boot: e.Boot, Unit: e.Unit, Ident: e.Ident, PID: e.PID,
		Msg: e.Message, Trunc: e.Truncated, Ctl: e.Control, Bin: e.Binary, Over: e.Oversize, More: e.More, F: e.Fields}
	if e.Priority >= 0 {
		p := e.Priority
		m.Pri = &p
	}
	if err := st.send(m); err != nil {
		return err
	}
	st.delivered = true
	st.lastC = e.Cursor
	st.lastPos = now
	st.posUp = false
	return nil
}

// flushDrop sends the count of what the rate limit left out: at once before
// the next entry that is sent (force), else once a second.
func (st *run) flushDrop(now time.Time, force bool) error {
	if st.dropped.Zero() {
		return nil
	}
	if !force && now.Sub(st.dropAt) < time.Second && !st.dropAt.IsZero() {
		return nil
	}
	d := st.dropped
	st.dropped = api.LogDropped{}
	st.dropAt = now
	return st.send(agentapi.LogsMsg{T: agentapi.LogsDrop, C: st.dropC, D: &d})
}

// idle runs every second: it says that the end of the journal was reached, how
// far behind it is, and keeps the stream alive.
func (st *run) idle() error {
	now := st.f.c.Now()
	if err := st.flushDrop(now, false); err != nil {
		return err
	}
	up := !st.lastEntryAt.IsZero() && now.Sub(st.lastEntryAt) > time.Second || st.lastEntryAt.IsZero()
	behind := 0
	if !up && st.lastTime > 0 {
		if lag := now.Sub(time.UnixMicro(st.lastTime)); lag > 10*time.Second {
			behind = int(lag / time.Second)
		}
	}
	if up == st.posUp && behind == st.posBehind && st.lastC == st.posC && now.Sub(st.lastPos) < st.f.c.PosEvery {
		return nil
	}
	st.posUp, st.posBehind, st.posC, st.lastPos = up, behind, st.lastC, now
	return st.send(agentapi.LogsMsg{T: agentapi.LogsPos, C: st.lastC, Up: up, Behind: behind})
}
