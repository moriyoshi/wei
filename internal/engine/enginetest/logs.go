package enginetest

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"time"

	"github.com/moriyoshi/wei/api"
	agentapi "github.com/moriyoshi/wei/internal/agent/api"
	"github.com/moriyoshi/wei/internal/engine"
	"github.com/moriyoshi/wei/internal/logintake"
	"github.com/moriyoshi/wei/internal/logstore"
)

var _ engine.Logs = (*Fake)(nil)

// The fake's logs are a model of the machine's journal and of the daemon taking it
// in: lines the fake machine writes (it starts, it stops, what a shell
// provisioner prints, and WriteJournal for a test) are in a journal that only
// a machine with logs on is read from, from the end when they were turned on,
// through the same checks and limits (package logintake) as the real engine's,
// into a store. What it can't say is what the guest agent does with a real
// journal: gaps, restores, a journal that rotates. The scenarios for those run
// against Incus.

type fakeJournalLine struct {
	pri   int
	unit  string
	ident string
	msg   string
	at    time.Time
	boot  string
}

type fakeLog struct {
	mu      sync.Mutex
	journal []fakeJournalLine
	pos     int // lines [0:pos) were dealt with
	boots   int
	rate    *logintake.Bucket
	bytes   *logintake.Bucket
	dropped api.LogDropped
	gaps    int64
	// choice is a person's: nil is "none".
	choice    *bool
	fromStart bool
	// following: logs were on at the last look; lastAt the last record kept.
	following bool
	lastAt    time.Time
	started   bool // the "started" record was made
}

func (f *Fake) logsOf(env, machine string) *fakeLog {
	f.lmu.Lock()
	defer f.lmu.Unlock()
	k := env + "/" + machine
	l := f.lg[k]
	if l == nil {
		l = &fakeLog{boots: 1}
		f.lg[k] = l
	}
	return l
}

func (f *Fake) logsFor(env, machine string) (*fakeLog, error) {
	f.mu.Lock()
	_, _, err := f.machine(env, machine)
	f.mu.Unlock()
	if err != nil {
		return nil, err
	}
	return f.logsOf(env, machine), nil
}

// effective is the value in force: a person's choice, else the spec's, else off.
func (f *Fake) effective(env, machine string, l *fakeLog) (on bool, src api.LogSource) {
	l.mu.Lock()
	c := l.choice
	l.mu.Unlock()
	if c != nil {
		return *c, api.LogSourcePerson
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if e := f.envs[env]; e != nil {
		if ms, ok := machineSpec(e, machine); ok && ms.Logs != nil {
			return *ms.Logs, api.LogSourceProject
		}
	}
	return false, api.LogSourceDefault
}

func (f *Fake) machineRunning(env, machine string) bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	if e := f.envs[env]; e != nil {
		if m := e.machines[machine]; m != nil {
			return m.state == api.StateRunning
		}
	}
	return false
}

// WriteJournal puts a line in the machine's journal, as a program in it would
// (severity 0 to 7).
func (f *Fake) WriteJournal(env, machine string, pri int, unit, ident, msg string) {
	f.journalLine(env, machine, pri, unit, ident, msg)
}

func (f *Fake) journalLine(env, machine string, pri int, unit, ident, msg string) {
	l := f.logsOf(env, machine)
	l.mu.Lock()
	l.journal = append(l.journal, fakeJournalLine{pri: pri, unit: unit, ident: ident, msg: msg, at: f.now().UTC(), boot: fakeBoot(env, machine, l.boots)})
	l.mu.Unlock()
	f.pumpLogs(env, machine)
}

func fakeBoot(env, machine string, n int) string {
	return fmt.Sprintf("%016x%016x", len(env)*7919+len(machine)*104729, n)
}

// machineBooted marks a start of the machine: a new boot, with its first lines.
func (f *Fake) machineBooted(env, machine string) {
	l := f.logsOf(env, machine)
	l.mu.Lock()
	if len(l.journal) > 0 {
		l.boots++
	}
	l.mu.Unlock()
	f.journalLine(env, machine, 6, "init.scope", "systemd", "Started the machine "+machine)
}

// pumpLogs takes the lines the machine wrote that logs on read, if any.
func (f *Fake) pumpLogs(env, machine string) {
	if f.lstore == nil {
		return
	}
	l := f.logsOf(env, machine)
	on, _ := f.effective(env, machine, l)
	running := f.machineRunning(env, machine)
	k := logstore.Key{Env: env, Machine: machine}
	l.mu.Lock()
	if !on || !running {
		if !on {
			l.following = false
			l.pos = len(l.journal) // not read: what is written while off is not kept
		}
		l.mu.Unlock()
		return
	}
	now := f.now().UTC()
	if !l.following {
		l.following = true
		l.rate = logintake.NewBucket(api.LogRatePerSecond, api.LogRateBurst, now)
		l.bytes = logintake.NewBucket(api.LogBytesPerSecond, api.LogBytesBurst, now)
		if l.fromStart {
			l.pos = 0
			l.fromStart = false
		}
	}
	var recs []api.LogRecord
	if !l.started {
		l.started = true
		text := "following the journal from its end: what was written before is not read"
		if l.pos == 0 && len(l.journal) > 0 {
			text = "following the journal from its start: what it holds is read first"
		}
		recs = append(recs, api.LogRecord{Kind: api.LogKindStarted, Time: now, ReceivedAt: now, Message: text})
	}
	var rate int64
	var seen api.LogDropped
	for ; l.pos < len(l.journal); l.pos++ {
		ln := l.journal[l.pos]
		if !l.rate.Take(1, now) || !l.bytes.Take(float64(len(ln.msg)+64), now) {
			rate++
			continue
		}
		pri := ln.pri
		recs = append(recs, logintake.EntryRecord(agentapi.LogsMsg{T: agentapi.LogsEntry, TS: ln.at.UnixMicro(), Pri: &pri, Unit: ln.unit, Ident: ln.ident, Msg: ln.msg, Boot: ln.boot}, now, true, &seen))
	}
	if rate > 0 {
		d := api.LogDropped{Rate: rate}
		seen.Rate += rate
		recs = append(recs, api.LogRecord{Kind: api.LogKindDropped, Time: now, ReceivedAt: now, Dropped: &d,
			Message: fmt.Sprintf("the machine wrote more than the limit of %d records a second: %d were not taken", api.LogRatePerSecond, rate)})
	}
	l.dropped.Add(seen)
	l.mu.Unlock()
	if len(recs) == 0 {
		return
	}
	kept, notKept, err := f.lstore.Append(context.Background(), k, recs, nil)
	if err != nil {
		return
	}
	l.mu.Lock()
	l.dropped.Store += int64(notKept)
	for i := len(kept) - 1; i >= 0; i-- {
		if kept[i].Kind == api.LogKindEntry {
			l.lastAt = kept[i].ReceivedAt
			break
		}
	}
	l.mu.Unlock()
	f.lhub.Publish(k, kept)
}

func (f *Fake) logStatus(ctx context.Context, env, machine string, l *fakeLog) api.LogStatus {
	on, src := f.effective(env, machine, l)
	st := api.LogStatus{Machine: api.Name(machine), Enabled: on, Source: src, State: api.LogsOff}
	u, uerr := f.lstore.MachineUsage(ctx, logstore.Key{Env: env, Machine: machine})
	if uerr == nil {
		st.Records, st.Bytes = u.Records, u.Bytes
		if !u.Oldest.IsZero() {
			t := u.Oldest
			st.Oldest = &t
		}
	}
	if !on {
		return st
	}
	if errors.Is(uerr, logstore.ErrUnavailable) && !logstore.Asleep(uerr) {
		// As the real engine's: the setting is shown as it is, and nothing can be said of what is kept.
		st.State, st.Reason = api.LogsFailing, storeText(uerr)
		return st
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	st.State, st.Reader = api.LogsFollowing, "systemd journal"
	if !f.machineRunning(env, machine) {
		st.State, st.Reason, st.Reader = api.LogsWaiting, "the machine is not running", ""
	}
	if !l.lastAt.IsZero() {
		t := l.lastAt
		st.LastRecordAt = &t
	}
	if !l.dropped.Zero() {
		d := l.dropped
		st.Dropped = &d
	}
	st.Gaps = l.gaps
	return st
}

// QueryLogs implements engine.Logs.
func (f *Fake) QueryLogs(ctx context.Context, env, machine string, q logstore.Query) (api.LogPage, error) {
	l, err := f.logsFor(env, machine)
	if err != nil {
		return api.LogPage{}, err
	}
	if q.Limit <= 0 {
		q.Limit = api.LogDefaultPageSize
	}
	if !q.Since.IsZero() && !q.Until.IsZero() && !q.Since.Before(q.Until) {
		return api.LogPage{}, engine.Invalid(api.FieldErrors{{Pointer: "/since", Reason: "must be before until"}}, "since must be before until")
	}
	pg, err := f.lstore.Query(ctx, logstore.Key{Env: env, Machine: machine}, q)
	switch {
	case errors.Is(err, logstore.ErrBadPage):
		return api.LogPage{}, engine.Invalid(api.FieldErrors{{Pointer: "/page", Reason: "not a page of this query"}}, "page is not the next of an answer to this query")
	case err != nil:
		return api.LogPage{}, storeErr(err)
	}
	out := api.LogPage{Records: pg.Records, Next: pg.Next}
	if pg.Next != "" && !pg.SearchedTo.IsZero() {
		t := pg.SearchedTo
		out.SearchedTo = &t
	}
	if out.Records == nil {
		out.Records = []api.LogRecord{}
	}
	st := f.logStatus(ctx, env, machine, l)
	out.Status = &st
	return out, nil
}

// FollowLogs implements engine.Logs.
func (f *Fake) FollowLogs(ctx context.Context, env, machine string, flt logstore.Filter) (engine.LogFollow, error) {
	l, err := f.logsFor(env, machine)
	if err != nil {
		return nil, err
	}
	return f.lhub.Follow(ctx, logstore.Key{Env: env, Machine: machine}, flt, f.logStatus(ctx, env, machine, l)), nil
}

// MachineLogStatus implements engine.Logs.
func (f *Fake) MachineLogStatus(ctx context.Context, env, machine string) (api.LogStatus, error) {
	l, err := f.logsFor(env, machine)
	if err != nil {
		return api.LogStatus{}, err
	}
	return f.logStatus(ctx, env, machine, l), nil
}

// EnvironmentLogStatus implements engine.Logs.
func (f *Fake) EnvironmentLogStatus(ctx context.Context, env string, only []string) (api.EnvironmentLogStatus, error) {
	f.mu.Lock()
	e, err := f.env(env)
	var names []string
	if err == nil {
		names = append(names, e.order...)
	}
	f.mu.Unlock()
	if err != nil {
		return api.EnvironmentLogStatus{}, err
	}
	want := map[string]bool{}
	for _, n := range only {
		want[n] = true
	}
	out := api.EnvironmentLogStatus{Machines: []api.LogStatus{}}
	for _, n := range names {
		if len(want) > 0 && !want[n] {
			continue
		}
		out.Machines = append(out.Machines, f.logStatus(ctx, env, n, f.logsOf(env, n)))
	}
	var u api.LogStoreUsage
	if eu, ok := f.lstore.(logstore.EnvUsage); ok {
		u, err = eu.UsageOf(ctx, env)
	} else {
		u, err = f.lstore.Usage(ctx)
	}
	if err != nil && !errors.Is(err, logstore.ErrUnavailable) {
		return out, err
	}
	out.Store = u
	return out, nil
}

// SetMachineLogs implements engine.Logs.
func (f *Fake) SetMachineLogs(ctx context.Context, env, machine string, s api.LogSettings) (api.LogStatus, error) {
	l, err := f.logsFor(env, machine)
	if err != nil {
		return api.LogStatus{}, err
	}
	if s.FromStart && (s.Enabled == nil || !*s.Enabled) {
		return api.LogStatus{}, engine.Invalid(api.FieldErrors{{Pointer: "/from_start", Reason: "only with enabled: true"}}, "from_start is only for turning logs on")
	}
	l.mu.Lock()
	if s.Enabled == nil {
		l.choice, l.fromStart = nil, false
	} else {
		on := *s.Enabled
		l.choice, l.fromStart = &on, on && s.FromStart
	}
	l.mu.Unlock()
	f.pumpLogs(env, machine)
	st := f.logStatus(ctx, env, machine, l)
	f.lhub.PublishStatus(logstore.Key{Env: env, Machine: machine}, st)
	return st, nil
}

// DeleteMachineLogs implements engine.Logs.
func (f *Fake) DeleteMachineLogs(ctx context.Context, env, machine string) (api.LogsDeleted, error) {
	l, err := f.logsFor(env, machine)
	if err != nil {
		return api.LogsDeleted{}, err
	}
	d, err := f.lstore.DeleteMachine(ctx, logstore.Key{Env: env, Machine: machine})
	if err != nil {
		return api.LogsDeleted{}, storeErr(err)
	}
	l.mu.Lock()
	l.fromStart = false
	l.mu.Unlock()
	return api.LogsDeleted{Records: d.Records, Bytes: d.Bytes}, nil
}

// forgetLogs is the destruction of a machine.
func (f *Fake) forgetLogs(env, machine string) {
	f.lmu.Lock()
	delete(f.lg, env+"/"+machine)
	f.lmu.Unlock()
	k := logstore.Key{Env: env, Machine: machine}
	switch st := f.lstore.(type) {
	case nil:
	case logstore.Forgetter:
		st.Forget(context.Background(), k) // a store that can be asleep forgets when it is awake
	default:
		_, _ = f.lstore.DeleteMachine(context.Background(), k)
	}
}

// storeText is what the log store being unavailable is told as, the words of the real engine's.
func storeText(err error) string {
	var ns *logstore.NoStoreError
	if errors.As(err, &ns) && ns.Reason != "" {
		return ns.Reason + "; the machine's journal keeps what it writes"
	}
	return "the log store is not running: nothing can be kept or read until it is; the machine's journal keeps what it writes"
}

// storeErr is the answer to a call when the store is not there (503 log_store_unavailable), as the real engine gives it.
func storeErr(err error) error {
	if errors.Is(err, logstore.ErrUnavailable) || errors.Is(err, logstore.ErrClosed) {
		t := storeText(err)
		return &engine.Error{Kind: engine.KindUnavailable, Code: api.CodeLogStoreUnavailable, Message: strings.ToUpper(t[:1]) + t[1:] + "."}
	}
	return err
}

// applyLogsSpec makes the spec's value the one in force at an `up`, forgetting a
// person's choice, when the spec says one.
func (f *Fake) applyLogsSpec(env, machine string, spec api.MachineSpec) {
	if spec.Logs == nil {
		return
	}
	l := f.logsOf(env, machine)
	l.mu.Lock()
	l.choice, l.fromStart = nil, false
	l.mu.Unlock()
}
