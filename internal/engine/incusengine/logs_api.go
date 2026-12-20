package incusengine

import (
	"context"
	"errors"
	"strings"
	"time"

	"github.com/moriyoshi/wei/api"
	"github.com/moriyoshi/wei/internal/engine"
	"github.com/moriyoshi/wei/internal/logintake"
	"github.com/moriyoshi/wei/internal/logstore"
	"github.com/moriyoshi/wei/internal/state"
)

// FollowLogs implements engine.Logs.
func (e *Engine) FollowLogs(ctx context.Context, env, name string, f logstore.Filter) (engine.LogFollow, error) {
	k, err := e.logKey(env, name)
	if err != nil {
		return nil, err
	}
	if _, err := e.logs.usage(ctx, env); err != nil && !logstore.Asleep(err) {
		return nil, e.logs.storeErr(err)
	}
	st, err := e.logs.status(ctx, env, name)
	if err != nil {
		return nil, err
	}
	return e.logs.hub.Follow(e.ctx, k, f, st), nil
}

// publishStatus tells the readers that the state changed. Nothing is computed
// when nobody reads.
func (m *logMgr) publishStatus(k logstore.Key) {
	if !m.hub.HasReaders(k) {
		return
	}
	ctx, cancel := context.WithTimeout(m.e.ctx, 5*time.Second)
	defer cancel()
	if st, err := m.status(ctx, k.Env, k.Machine); err == nil {
		m.hub.PublishStatus(k, st)
	}
}

// --- Reads --------------------------------------------------------------------------

func (e *Engine) logKey(env, name string) (logstore.Key, error) {
	if e.logs == nil {
		return logstore.Key{}, logsUnsupportedErr()
	}
	if _, err := e.machineRef(env, name); err != nil {
		return logstore.Key{}, err
	}
	return logstore.Key{Env: env, Machine: name}, nil
}

// QueryLogs implements engine.Logs.
func (e *Engine) QueryLogs(ctx context.Context, env, name string, q logstore.Query) (api.LogPage, error) {
	k, err := e.logKey(env, name)
	if err != nil {
		return api.LogPage{}, err
	}
	if q.Limit <= 0 {
		q.Limit = api.LogDefaultPageSize
	}
	if q.Limit > api.LogMaxPageSize {
		return api.LogPage{}, engine.Invalid(api.FieldErrors{{Pointer: "/limit", Reason: "at most 1000"}}, "limit is at most %d", api.LogMaxPageSize)
	}
	if len(q.Text) > api.LogMaxQuery {
		return api.LogPage{}, engine.Invalid(api.FieldErrors{{Pointer: "/q", Reason: "at most 256 characters"}}, "q is at most %d characters", api.LogMaxQuery)
	}
	if len(q.Unit) > api.LogMaxUnit {
		return api.LogPage{}, engine.Invalid(api.FieldErrors{{Pointer: "/unit", Reason: "at most 256 characters"}}, "unit is at most %d characters", api.LogMaxUnit)
	}
	if !q.Since.IsZero() && !q.Until.IsZero() && !q.Since.Before(q.Until) {
		return api.LogPage{}, engine.Invalid(api.FieldErrors{{Pointer: "/since", Reason: "must be before until"}}, "since must be before until")
	}
	pg, err := e.logs.store.Query(ctx, k, q)
	err = e.logs.storeErr(err)
	switch {
	case errors.Is(err, logstore.ErrBadPage):
		return api.LogPage{}, engine.Invalid(api.FieldErrors{{Pointer: "/page", Reason: "not a page of this query"}}, "page is not the next of an answer to this query")
	case err != nil:
		return api.LogPage{}, err
	}
	out := api.LogPage{Records: pg.Records, Next: pg.Next}
	if pg.Next != "" && !pg.SearchedTo.IsZero() {
		t := pg.SearchedTo
		out.SearchedTo = &t
	}
	if out.Records == nil {
		out.Records = []api.LogRecord{}
	}
	if st, err := e.logs.status(ctx, env, name); err == nil {
		out.Status = &st
	}
	return out, nil
}

// status is a machine's log status.
func (m *logMgr) status(ctx context.Context, env, name string) (api.LogStatus, error) {
	set, err := m.setting(env, name)
	if err != nil {
		return api.LogStatus{}, err
	}
	k := logstore.Key{Env: env, Machine: name}
	st := api.LogStatus{Machine: api.Name(name), Enabled: set.on, Source: set.source, State: api.LogsOff}
	u, uerr := m.store.MachineUsage(ctx, k)
	// A store that is turned on and asleep (no machine of the environment runs) is not down: there is nothing to say of what it keeps.
	storeDown := (errors.Is(uerr, logstore.ErrUnavailable) || errors.Is(uerr, logstore.ErrClosed)) && !logstore.Asleep(uerr)
	if uerr == nil {
		st.Records, st.Bytes = u.Records, u.Bytes
		if !u.Oldest.IsZero() {
			t := u.Oldest
			st.Oldest = &t
		}
	}
	if !set.on {
		return st, nil
	}
	if storeDown {
		// The setting is the daemon's own and is shown as it is; nothing can be said of what is kept.
		st.State, st.Reason = api.LogsFailing, m.downText(uerr)
		return st, nil
	}
	m.mu.Lock()
	run := m.runs[k]
	m.mu.Unlock()
	st.State = api.LogsWaiting
	if run != nil {
		run.mu.Lock()
		st.State, st.Reason, st.Reader, st.BehindSeconds = run.state, run.reason, run.reader, run.behind
		if !run.lastAt.IsZero() {
			t := run.lastAt
			st.LastRecordAt = &t
		}
		if !run.dropped.Zero() {
			d := run.dropped
			st.Dropped = &d
		}
		st.Gaps = run.gaps
		run.mu.Unlock()
	} else {
		st.Reason = "not followed yet"
	}
	return st, nil
}

// MachineLogStatus implements engine.Logs.
func (e *Engine) MachineLogStatus(ctx context.Context, env, name string) (api.LogStatus, error) {
	if _, err := e.logKey(env, name); err != nil {
		return api.LogStatus{}, err
	}
	return e.logs.status(ctx, env, name)
}

// EnvironmentLogStatus implements engine.Logs.
func (e *Engine) EnvironmentLogStatus(ctx context.Context, env string, only []string) (api.EnvironmentLogStatus, error) {
	if e.logs == nil {
		return api.EnvironmentLogStatus{}, logsUnsupportedErr()
	}
	v, ok := e.envView(env)
	if !ok {
		if _, err := e.storedSpec(env); err != nil {
			return api.EnvironmentLogStatus{}, err
		}
	}
	want := map[string]bool{}
	for _, n := range only {
		want[n] = true
	}
	out := api.EnvironmentLogStatus{Machines: []api.LogStatus{}}
	for _, m := range v.Machines {
		n := string(m.Name)
		if len(want) > 0 && !want[n] {
			continue
		}
		st, err := e.logs.status(ctx, env, n)
		if err != nil {
			return out, err
		}
		out.Machines = append(out.Machines, st)
	}
	u, err := e.logs.usage(ctx, env)
	if err != nil && !errors.Is(err, logstore.ErrUnavailable) && !errors.Is(err, logstore.ErrClosed) {
		return out, err
	}
	out.Store = u // zero when the store is not running: the machines say why
	return out, nil
}

// --- Changes ------------------------------------------------------------------------

// SetMachineLogs implements engine.Logs.
func (e *Engine) SetMachineLogs(ctx context.Context, env, name string, s api.LogSettings) (api.LogStatus, error) {
	if _, err := e.logKey(env, name); err != nil {
		return api.LogStatus{}, err
	}
	if s.FromStart && (s.Enabled == nil || !*s.Enabled) {
		return api.LogStatus{}, engine.Invalid(api.FieldErrors{{Pointer: "/from_start", Reason: "only with enabled: true"}}, "from_start is only for turning logs on")
	}
	_, err := e.o.Store.SetChoices(env, name, func(c state.MachineChoices) state.MachineChoices {
		c.Logs, c.LogsFromStart = nil, false
		if s.Enabled == nil {
			return c
		}
		on := *s.Enabled
		c.Logs, c.LogsFromStart = &on, on && s.FromStart
		return c
	})
	if err != nil {
		return api.LogStatus{}, err
	}
	e.logs.poke()
	// It acts at once: the follower of a running machine starts before this
	// answers, so that the status says "waiting" or "following", not "off".
	e.logs.reconcile()
	e.logs.publishStatus(logstore.Key{Env: env, Machine: name})
	return e.logs.status(ctx, env, name)
}

// DeleteMachineLogs implements engine.Logs.
func (e *Engine) DeleteMachineLogs(ctx context.Context, env, name string) (api.LogsDeleted, error) {
	k, err := e.logKey(env, name)
	if err != nil {
		return api.LogsDeleted{}, err
	}
	d, err := e.logs.store.DeleteMachine(ctx, k)
	if err != nil {
		return api.LogsDeleted{}, e.logs.storeErr(err)
	}
	// What a first start would have read from the start is not read again.
	_, _ = e.o.Store.SetChoices(env, name, func(c state.MachineChoices) state.MachineChoices { c.LogsFromStart = false; return c })
	run := e.logs.runOf(k)
	run.mu.Lock()
	run.lastSeen = ""
	run.mu.Unlock()
	return api.LogsDeleted{Records: d.Records, Bytes: d.Bytes}, nil
}

// forgetLogs is the destruction of a machine: what was kept goes with it, and
// nothing follows it.
func (e *Engine) forgetLogs(env, name string) {
	if e.logs == nil {
		return
	}
	k := logstore.Key{Env: env, Machine: name}
	e.forgetTelemetry(env, name)
	e.logs.mu.Lock()
	f := e.logs.fol[k]
	delete(e.logs.fol, k)
	e.logs.mu.Unlock()
	if f != nil {
		// Its last batch is stored before the records go, not after.
		f.cancel()
		select {
		case <-f.done:
		case <-time.After(10 * time.Second):
		}
	}
	e.logs.mu.Lock()
	delete(e.logs.runs, k)
	e.logs.mu.Unlock()
	ctx, cancel := context.WithTimeout(e.ctx, 30*time.Second)
	defer cancel()
	if f, ok := e.logs.store.(logstore.Forgetter); ok {
		// A store that can be asleep forgets the machine when it is awake: the destroy never waits for it, and never fails because of it.
		f.Forget(ctx, k)
	} else if _, err := e.logs.store.DeleteMachine(ctx, k); err != nil && !strings.Contains(err.Error(), "closed") {
		e.log.Warn("could not delete the logs of a destroyed machine", "environment", env, "machine", name, "error", err)
	}
	_, _ = e.o.Store.SetChoices(env, name, func(state.MachineChoices) state.MachineChoices { return state.MachineChoices{} })
}

const logStoreDownText = "the log store is not running: nothing can be kept or read until it is; the machine's journal keeps what it writes"

// usage is what the store holds for an environment (a store that keeps one for each environment is asked for it).
func (m *logMgr) usage(ctx context.Context, env string) (api.LogStoreUsage, error) {
	if eu, ok := m.store.(logstore.EnvUsage); ok {
		return eu.UsageOf(ctx, env)
	}
	return m.store.Usage(ctx)
}

// downText says that the store is not running, and why when the error knows (the environment has none turned on, or the plugin is starting or does
// not answer).
func (m *logMgr) downText(err error) string {
	var ns *logstore.NoStoreError
	if errors.As(err, &ns) && ns.Reason != "" {
		return logintake.Label(ns.Reason, 400) + "; the machine's journal keeps what it writes"
	}
	t := logStoreDownText
	if d, ok := m.store.(logstore.Describer); ok {
		if r := d.Reason(); r != "" {
			t = "the log store is not running (" + logintake.Label(r, 200) + "): nothing can be kept or read until it is; the machine's journal keeps what it writes"
		}
	}
	return t
}

// storeErr turns the store's "not running" into the API's 503 with its code; other errors stay as they are.
func (m *logMgr) storeErr(err error) error {
	if errors.Is(err, logstore.ErrUnavailable) || errors.Is(err, logstore.ErrClosed) {
		t := m.downText(err)
		return &engine.Error{Kind: engine.KindUnavailable, Code: api.CodeLogStoreUnavailable, Message: strings.ToUpper(t[:1]) + t[1:] + "."}
	}
	return err
}
