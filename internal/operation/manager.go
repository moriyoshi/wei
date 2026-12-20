// Package operation runs the daemon's long tasks. It owns per-machine locks,
// cancellation, the ordered event log of each operation, and recovery after a
// crash.
//
// Events are the source of truth for followers: an operation appends to its
// log file and subscribers read the file from their own position. That is why
// a slow subscriber costs the operation nothing (there is no per-subscriber
// queue to fill), can't lose events, and can start from any Last-Event-ID,
// including long after the operation finished or the daemon restarted.
package operation

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"runtime/debug"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/google/uuid"

	"github.com/moriyoshi/wei/api"
	"github.com/moriyoshi/wei/internal/state"
)

var (
	// ErrNotFound means there is no such operation.
	ErrNotFound = errors.New("operation not found")
	// ErrNotRunning means the operation has already finished.
	ErrNotRunning = errors.New("operation is not running")
	// ErrShuttingDown is returned by Start once Shutdown has begun.
	ErrShuttingDown = errors.New("daemon is shutting down")

	errCancelled = errors.New("operation cancelled")
	errShutdown  = errors.New("daemon shutting down")
	// errInterrupt ends an operation the next start continues. Unlike
	// errShutdown it also tells the Incus client not to cancel the Incus
	// operation it is waiting for: that keeps running, and the resumed
	// operation finds its result.
	errInterrupt error = interruptCause{}
)

// interruptCause is the cancel cause of an operation interrupted by a
// shutdown to be resumed. It satisfies errors.Is(err, errShutdown).
type interruptCause struct{}

func (interruptCause) Error() string {
	return "daemon shutting down; the operation resumes at the next start"
}
func (interruptCause) Unwrap() error { return errShutdown }

// Detach is read by the Incus client (it can't import this package).
func (interruptCause) Detach() bool { return true }

// Stopping reports whether ctx ended because the daemon is shutting down, as
// opposed to someone cancelling the operation.
func Stopping(ctx context.Context) bool { return errors.Is(context.Cause(ctx), errShutdown) }

// BusyError reports a machine that another operation holds.
type BusyError struct {
	Environment, Machine string
	// Holder is the ID of the operation that holds the machine.
	Holder string
}

func (e *BusyError) Error() string {
	return fmt.Sprintf("machine %s/%s is busy: operation %s is running", e.Environment, e.Machine, e.Holder)
}

// Func is an operation's work. It must stop soon after ctx is cancelled.
type Func func(ctx context.Context, op *Op) error

// Spec describes an operation to start.
type Spec struct {
	Action      api.OpAction
	Environment string
	// Machines are locked for the operation's lifetime, all or none. An
	// operation that touches no machine leaves it empty.
	Machines []string
	// Params is stored with the operation (as JSON) so a resume hook can
	// rebuild the work after a restart.
	Params any
	// Resumable says the next start can continue the operation from wherever
	// it was cut off. Shutdown then interrupts it at once and leaves it
	// running on disk, instead of waiting for it. An operation that can't be
	// continued is given a bounded time to finish.
	Resumable bool
	Run       Func
}

// Interrupted is an operation that was running when the daemon stopped.
type Interrupted struct {
	Operation api.Operation
	Params    json.RawMessage
	// Committed is whether the operation had passed its commit point (see
	// Op.Commit) when it was cut off. Being resumable doesn't imply it.
	Committed bool
}

// ResumeHook decides whether an interrupted operation continues. Return a nil
// Func (or an error) to decline; the operation is then marked failed.
type ResumeHook func(Interrupted) (Func, error)

// Options configures a Manager.
type Options struct {
	Store *state.Store
	// KeepFinished bounds retained history. Default 200.
	KeepFinished int
	// MaxLogBytes bounds one operation's event log; output beyond it is
	// dropped. Default 64 MiB.
	MaxLogBytes int64
	Now         func() time.Time
	Logger      *slog.Logger
}

// Manager runs operations.
type Manager struct {
	opts       Options
	store      *state.Store
	log        *slog.Logger
	now        func() time.Time
	rootCtx    context.Context
	rootCancel context.CancelCauseFunc

	// forceGrace is how long Shutdown waits for operations that were told to
	// stop. A field so tests can shorten it.
	forceGrace time.Duration

	wg sync.WaitGroup

	mu        sync.Mutex
	ops       map[string]*opState
	locks     map[string]string // "env/machine" -> operation ID
	observers []func(api.Operation)
	resume    ResumeHook
	closing   bool
	pending   []string // interrupted operations awaiting Recover
}

type opState struct {
	id string

	mu        sync.Mutex // guards everything below
	op        api.Operation
	params    json.RawMessage
	log       *state.EventLog
	seq       int64
	changed   chan struct{} // closed and replaced on every append
	ended     bool          // no more events will be appended
	logBytes  int64
	truncated bool

	cancel          context.CancelCauseFunc
	cancelRequested bool
	// resumable: shutdown interrupts the operation at once (it is left
	// running on disk). committed: it has passed its commit point; only
	// Op.Commit sets it, and it is the only one of the two that is stored.
	resumable bool
	committed bool
}

// rec is the record to store for the operation. Caller holds st.mu.
func (st *opState) rec() state.OpRecord {
	return state.OpRecord{Operation: st.op, Params: st.params, CancelRequested: st.cancelRequested, Committed: st.committed}
}

// Open creates a manager and loads the operation history from the store.
// Operations that were running are not touched until Recover.
func Open(opts Options) (*Manager, error) {
	if opts.Store == nil {
		return nil, errors.New("operation: no store")
	}
	if opts.KeepFinished <= 0 {
		opts.KeepFinished = 200
	}
	if opts.MaxLogBytes <= 0 {
		opts.MaxLogBytes = 64 << 20
	}
	if opts.Now == nil {
		opts.Now = time.Now
	}
	if opts.Logger == nil {
		opts.Logger = slog.New(slog.NewTextHandler(io.Discard, nil))
	}
	m := &Manager{
		opts: opts, store: opts.Store, log: opts.Logger, now: opts.Now,
		forceGrace: 5 * time.Second,
		ops:        map[string]*opState{},
		locks:      map[string]string{},
	}
	m.rootCtx, m.rootCancel = context.WithCancelCause(context.Background())

	recs, err := m.store.LoadOperations()
	if err != nil {
		m.log.Warn("some operation records could not be loaded", "error", err)
	}
	for _, rec := range recs {
		st := &opState{id: rec.Operation.ID, op: rec.Operation, params: rec.Params, changed: make(chan struct{}), ended: true,
			cancelRequested: rec.CancelRequested, committed: rec.Committed}
		lg, err := m.store.OpenEventLogReadOnly(rec.Operation.ID)
		if err != nil {
			// A record without a log still lists; its stream is just empty.
			m.log.Warn("operation has no event log", "operation", rec.Operation.ID, "error", err)
		}
		st.log = lg
		m.ops[st.id] = st
		if rec.Operation.Status == api.OpRunning {
			m.pending = append(m.pending, st.id)
		}
	}
	return m, nil
}

// SetResumeHook installs the hook Recover consults.
func (m *Manager) SetResumeHook(h ResumeHook) {
	m.mu.Lock()
	m.resume = h
	m.mu.Unlock()
}

// Observe registers a function called whenever an operation starts or
// finishes. It runs on the goroutine that caused the change, so it must be
// quick and must not call back into the Manager.
func (m *Manager) Observe(f func(api.Operation)) {
	m.mu.Lock()
	m.observers = append(m.observers, f)
	m.mu.Unlock()
}

func (m *Manager) notify(op api.Operation) {
	m.mu.Lock()
	obs := append([]func(api.Operation){}, m.observers...)
	m.mu.Unlock()
	for _, f := range obs {
		f(op)
	}
}

func lockKey(env, machine string) string { return env + "/" + machine }

func lockKeys(env string, machines []string) []string {
	seen := map[string]bool{}
	var keys []string
	for _, mc := range machines {
		k := lockKey(env, mc)
		if !seen[k] {
			seen[k] = true
			keys = append(keys, k)
		}
	}
	sort.Strings(keys)
	return keys
}

func toNames(s []string) []api.Name {
	if len(s) == 0 {
		return nil
	}
	out := make([]api.Name, len(s))
	for i, v := range s {
		out[i] = api.Name(v)
	}
	return out
}

func cloneOp(o api.Operation) api.Operation {
	o.Machines = append([]api.Name(nil), o.Machines...)
	if o.Machines != nil && len(o.Machines) == 0 {
		o.Machines = nil
	}
	if o.FinishedAt != nil {
		t := *o.FinishedAt
		o.FinishedAt = &t
	}
	return o
}

// Start begins an operation. It fails with *BusyError, naming the holder,
// when any of the machines is locked; then none of them is.
func (m *Manager) Start(spec Spec) (api.Operation, error) {
	if spec.Run == nil {
		return api.Operation{}, errors.New("operation: no Run function")
	}
	params, err := json.Marshal(spec.Params)
	if err != nil {
		return api.Operation{}, fmt.Errorf("operation: params: %w", err)
	}
	keys := lockKeys(spec.Environment, spec.Machines)

	// Housekeeping (the daemon recording what a guest said about its SSH server, say) holds a machine for a moment. A person's request that
	// arrives in that moment waits for it, a few seconds at most, instead of being refused as busy (an operation that holds the machine is not
	// waited for: the person is told which).
	deadline := time.Now().Add(housekeepingStartWait)
	m.mu.Lock()
	for {
		if m.closing {
			m.mu.Unlock()
			return api.Operation{}, ErrShuttingDown
		}
		var wait bool
		for _, k := range keys {
			if holder, busy := m.locks[k]; busy {
				if holder != housekeeper || !time.Now().Before(deadline) {
					m.mu.Unlock()
					return api.Operation{}, &BusyError{Environment: spec.Environment, Machine: strings.TrimPrefix(k, spec.Environment+"/"), Holder: holder}
				}
				wait = true
			}
		}
		if !wait {
			break
		}
		m.mu.Unlock()
		time.Sleep(10 * time.Millisecond)
		m.mu.Lock()
	}
	id := uuid.NewString()
	st := &opState{
		id: id, changed: make(chan struct{}), params: params, resumable: spec.Resumable,
		op: api.Operation{
			ID: id, Action: spec.Action, Status: api.OpRunning, Environment: api.Name(spec.Environment),
			Machines: toNames(spec.Machines), CreatedAt: m.now().UTC(),
		},
	}
	if st.log, err = m.store.OpenEventLog(id); err != nil {
		m.mu.Unlock()
		return api.Operation{}, fmt.Errorf("operation: %w", err)
	}
	if err := m.store.SaveOperation(st.rec()); err != nil {
		m.mu.Unlock()
		_ = st.log.Close()
		_ = m.store.DeleteOperation(id)
		return api.Operation{}, fmt.Errorf("operation: %w", err)
	}
	for _, k := range keys {
		m.locks[k] = id
	}
	m.ops[id] = st
	ctx, cancel := context.WithCancelCause(m.rootCtx)
	st.cancel = cancel
	m.wg.Add(1)
	m.mu.Unlock()

	snapshot := cloneOp(st.op)
	// The journal says what the daemon did and for whom. Params stay out of
	// it (they can hold what a user typed), and so does everything an
	// operation prints.
	m.log.Info("operation started", "operation", id, "action", spec.Action, "environment", spec.Environment, "machines", spec.Machines)
	go m.run(ctx, st, spec.Run, keys)
	m.notify(snapshot)
	return snapshot, nil
}

func (m *Manager) run(ctx context.Context, st *opState, fn Func, keys []string) {
	defer m.wg.Done()
	var err error
	func() {
		defer func() {
			if r := recover(); r != nil {
				m.log.Error("operation panicked", "operation", st.id, "panic", r, "stack", string(debug.Stack()))
				err = fmt.Errorf("internal error: %v", r)
			}
		}()
		err = fn(ctx, &Op{m: m, st: st})
	}()
	m.finish(ctx, st, err, keys)
}

func (m *Manager) finish(ctx context.Context, st *opState, runErr error, keys []string) {
	// A shutdown that cut the operation short is not a result. Leave it
	// "running" on disk so the next start offers it to the resume hook.
	if runErr != nil && errors.Is(context.Cause(ctx), errShutdown) {
		m.log.Info("operation interrupted by the daemon stopping; it resumes at the next start", "operation", st.id, "action", st.op.Action)
		st.mu.Lock()
		st.ended = true
		_ = st.log.Close()
		m.wake(st)
		st.mu.Unlock()
		m.releaseLocks(keys)
		return
	}

	// Release the machines before anyone can see the result: a client that
	// reads `done` and immediately starts the next operation must not get a
	// 409 for the one that just finished.
	m.releaseLocks(keys)

	st.mu.Lock()
	now := m.now().UTC()
	switch {
	case runErr == nil:
		st.op.Status = api.OpSucceeded
	case st.cancelRequested:
		st.op.Status = api.OpCancelled
	default:
		st.op.Status = api.OpFailed
		st.op.Error = runErr.Error()
	}
	st.op.FinishedAt = &now
	final := cloneOp(st.op)
	m.logFinished(final)
	st.appendLocked(m, api.OperationEvent{Kind: api.EventDone, Time: now, Operation: &final})
	if err := m.store.SaveOperation(st.rec()); err != nil {
		m.log.Error("could not save operation", "operation", st.id, "error", err)
	}
	if err := st.log.Close(); err != nil {
		m.log.Error("could not close event log", "operation", st.id, "error", err)
	}
	st.ended = true
	m.wake(st)
	st.cancel(nil)
	st.mu.Unlock()

	m.notify(final)
	m.prune()
}

// logFinished writes the end of an operation to the journal: a warning when it
// failed, with the error text (secrets never get into an operation's error:
// the runner masks them).
func (m *Manager) logFinished(op api.Operation) {
	attrs := []any{"operation", op.ID, "action", op.Action, "environment", op.Environment, "machines", op.Machines,
		"status", op.Status, "duration", op.FinishedAt.Sub(op.CreatedAt).Round(time.Millisecond)}
	switch op.Status {
	case api.OpFailed:
		m.log.Warn("operation failed", append(attrs, "error", oneLine(op.Error, 400))...)
	default:
		m.log.Info("operation finished", attrs...)
	}
}

// oneLine shortens s and puts it on one line so a log entry stays one entry.
func oneLine(s string, max int) string {
	s = strings.Join(strings.Fields(s), " ")
	if len(s) > max {
		s = s[:max] + "..."
	}
	return s
}

func (m *Manager) releaseLocks(keys []string) {
	m.mu.Lock()
	for _, k := range keys {
		delete(m.locks, k)
	}
	m.mu.Unlock()
}

// wake releases everyone waiting for events. Caller holds st.mu.
func (m *Manager) wake(st *opState) {
	close(st.changed)
	st.changed = make(chan struct{})
}

// prune deletes the oldest finished operations beyond the retention bound.
func (m *Manager) prune() {
	m.mu.Lock()
	var finished []*opState
	for _, st := range m.ops {
		st.mu.Lock()
		if st.op.Status != api.OpRunning {
			finished = append(finished, st)
		}
		st.mu.Unlock()
	}
	var drop []string
	if len(finished) > m.opts.KeepFinished {
		sort.Slice(finished, func(i, j int) bool { return finished[i].op.CreatedAt.Before(finished[j].op.CreatedAt) })
		for _, st := range finished[:len(finished)-m.opts.KeepFinished] {
			delete(m.ops, st.id)
			drop = append(drop, st.id)
		}
	}
	m.mu.Unlock()
	for _, id := range drop {
		if err := m.store.DeleteOperation(id); err != nil {
			m.log.Warn("could not delete old operation", "operation", id, "error", err)
		}
	}
}

// Get returns one operation.
func (m *Manager) Get(id string) (api.Operation, error) {
	m.mu.Lock()
	st, ok := m.ops[id]
	m.mu.Unlock()
	if !ok {
		return api.Operation{}, ErrNotFound
	}
	st.mu.Lock()
	defer st.mu.Unlock()
	return cloneOp(st.op), nil
}

// List returns operations, newest first. An empty environment matches all; a
// limit of 0 means no limit.
func (m *Manager) List(environment string, limit int) []api.Operation {
	return m.ListMachine(environment, "", limit)
}

// ListMachine is List for the operations that covered one machine too (machine "": every operation). The machine is
// filtered before the limit, so an old operation of a machine is found however many newer ones other machines have.
func (m *Manager) ListMachine(environment, machine string, limit int) []api.Operation {
	m.mu.Lock()
	all := make([]*opState, 0, len(m.ops))
	for _, st := range m.ops {
		all = append(all, st)
	}
	m.mu.Unlock()
	var out []api.Operation
	for _, st := range all {
		st.mu.Lock()
		if (environment == "" || string(st.op.Environment) == environment) && (machine == "" || slices.Contains(st.op.Machines, api.Name(machine))) {
			out = append(out, cloneOp(st.op))
		}
		st.mu.Unlock()
	}
	sort.Slice(out, func(i, j int) bool {
		if !out[i].CreatedAt.Equal(out[j].CreatedAt) {
			return out[i].CreatedAt.After(out[j].CreatedAt)
		}
		return out[i].ID > out[j].ID
	})
	if limit > 0 && len(out) > limit {
		out = out[:limit]
	}
	return out
}

// Running returns the operations in progress, oldest first.
func (m *Manager) Running() []api.Operation {
	all := m.List("", 0)
	var out []api.Operation
	for i := len(all) - 1; i >= 0; i-- {
		if all[i].Status == api.OpRunning {
			out = append(out, all[i])
		}
	}
	return out
}

// Records returns what is known of the retained operations of an environment,
// with the parameters and the resumable flag the engine needs to judge what an
// operation left behind. An empty environment matches all.
func (m *Manager) Records(environment string) []Interrupted {
	m.mu.Lock()
	all := make([]*opState, 0, len(m.ops))
	for _, st := range m.ops {
		all = append(all, st)
	}
	m.mu.Unlock()
	var out []Interrupted
	for _, st := range all {
		st.mu.Lock()
		if environment == "" || string(st.op.Environment) == environment {
			out = append(out, Interrupted{Operation: cloneOp(st.op), Params: st.params, Committed: st.committed})
		}
		st.mu.Unlock()
	}
	return out
}

// housekeeper stands for the holder of a machine that is locked for something
// that isn't an operation.
const housekeeper = "housekeeping"

// housekeepingWait is how long a resumed operation waits for housekeeping to let go of its machines.
const housekeepingWait = 30 * time.Second

// housekeepingStartWait is how long a new operation waits for housekeeping to let go of its machines before it is refused as busy.
const housekeepingStartWait = 5 * time.Second

// Hold locks machines for a short piece of housekeeping, as an operation
// would, so that nothing starts on them meanwhile. It fails with *BusyError if
// an operation holds any, and with ErrShuttingDown during a shutdown.
func (m *Manager) Hold(env string, machines []string) (release func(), err error) {
	keys := lockKeys(env, machines)
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.closing {
		return nil, ErrShuttingDown
	}
	for _, k := range keys {
		if holder, busy := m.locks[k]; busy {
			return nil, &BusyError{Environment: env, Machine: strings.TrimPrefix(k, env+"/"), Holder: holder}
		}
	}
	for _, k := range keys {
		m.locks[k] = housekeeper
	}
	var once sync.Once
	return func() { once.Do(func() { m.releaseLocks(keys) }) }, nil
}

// Holder returns the ID of the operation holding a machine, or "".
func (m *Manager) Holder(env, machine string) string {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.locks[lockKey(env, machine)]
}

// Cancel asks a running operation to stop. It returns at once; the operation
// ends as cancelled when its function returns.
func (m *Manager) Cancel(id string) (api.Operation, error) {
	m.mu.Lock()
	st, ok := m.ops[id]
	m.mu.Unlock()
	if !ok {
		return api.Operation{}, ErrNotFound
	}
	st.mu.Lock()
	defer st.mu.Unlock()
	if st.op.Status != api.OpRunning || st.cancel == nil || st.ended {
		return cloneOp(st.op), ErrNotRunning
	}
	st.cancelRequested = true
	// Written before the operation is told, so the request survives a crash
	// at any later point.
	if err := m.store.SaveOperation(st.rec()); err != nil {
		m.log.Error("could not save the cancel request", "operation", st.id, "error", err)
	}
	st.cancel(errCancelled)
	return cloneOp(st.op), nil
}

// Recover handles operations that were running when the daemon last stopped:
// each goes to the resume hook, and is marked failed if there is no hook or it
// declines. Call it once, after SetResumeHook.
func (m *Manager) Recover() {
	m.mu.Lock()
	pending := m.pending
	m.pending = nil
	hook := m.resume
	m.mu.Unlock()

	for _, id := range pending {
		m.mu.Lock()
		st := m.ops[id]
		m.mu.Unlock()
		if st == nil {
			continue
		}
		st.mu.Lock()
		in := Interrupted{Operation: cloneOp(st.op), Params: st.params, Committed: st.committed}
		cancelled := st.cancelRequested
		st.mu.Unlock()
		if cancelled {
			// Someone cancelled it before the daemon stopped: don't start the
			// work again.
			m.log.Info("operation was cancelled before the daemon stopped; not resuming it", "operation", st.id)
			m.finishInterrupted(st, api.OpCancelled, "")
			continue
		}

		var fn Func
		reason := "the daemon stopped while this operation was running, and it can't be resumed"
		if hook != nil {
			var err error
			if fn, err = hook(in); err != nil {
				fn, reason = nil, "the daemon stopped while this operation was running, and resuming it failed: "+err.Error()
			}
		}
		if fn == nil {
			m.failInterrupted(st, reason)
			continue
		}
		if err := m.resumeOp(st, fn); err != nil {
			m.failInterrupted(st, "the daemon stopped while this operation was running, and resuming it failed: "+err.Error())
		}
	}
}

func (m *Manager) resumeOp(st *opState, fn Func) error {
	st.mu.Lock()
	op := st.op
	st.mu.Unlock()
	keys := lockKeys(string(op.Environment), namesToStrings(op.Machines))

	// Housekeeping (the engine's pass over what a stop left behind) starts with the daemon, at the same time as the resuming, and
	// holds a machine only for a moment: it is waited for. Failing the resume for it would fail an operation that the next start
	// can carry through. An operation that holds the machine is not waited for.
	deadline := time.Now().Add(housekeepingWait)
	m.mu.Lock()
	for {
		if m.closing {
			m.mu.Unlock()
			return ErrShuttingDown
		}
		var wait bool
		for _, k := range keys {
			if holder, busy := m.locks[k]; busy {
				if holder != housekeeper || !time.Now().Before(deadline) {
					m.mu.Unlock()
					return fmt.Errorf("machine %s is held by operation %s", k, holder)
				}
				wait = true
			}
		}
		if !wait {
			break
		}
		m.mu.Unlock()
		time.Sleep(10 * time.Millisecond)
		m.mu.Lock()
	}
	lg, err := m.store.OpenEventLog(st.id)
	if err != nil {
		m.mu.Unlock()
		return err
	}
	last, err := lastEventID(lg)
	if err != nil {
		m.mu.Unlock()
		_ = lg.Close()
		return err
	}
	for _, k := range keys {
		m.locks[k] = st.id
	}
	ctx, cancel := context.WithCancelCause(m.rootCtx)
	m.wg.Add(1)
	m.mu.Unlock()

	st.mu.Lock()
	st.log, st.seq, st.ended, st.cancel = lg, last, false, cancel
	st.resumable = true // the hook took it, so the next start may interrupt it again; committed stays as recorded
	st.appendLocked(m, api.OperationEvent{Kind: api.EventStep, Time: m.now().UTC(), Message: "Resuming after the daemon restarted"})
	m.wake(st)
	snapshot := cloneOp(st.op)
	st.mu.Unlock()

	m.log.Info("operation resumed after the daemon restarted", "operation", st.id, "action", op.Action,
		"environment", op.Environment, "machines", op.Machines, "started", op.CreatedAt)
	go m.run(ctx, st, fn, keys)
	m.notify(snapshot)
	return nil
}

func namesToStrings(n []api.Name) []string {
	out := make([]string, len(n))
	for i, v := range n {
		out[i] = string(v)
	}
	return out
}

func lastEventID(l *state.EventLog) (int64, error) {
	rec, err := l.LastRecord()
	if err != nil || rec == nil {
		return 0, err
	}
	id, _, _, err := parseRecord(rec)
	return id, err
}

func (m *Manager) failInterrupted(st *opState, reason string) {
	m.log.Warn("interrupted operation marked failed", "operation", st.id, "reason", reason)
	m.finishInterrupted(st, api.OpFailed, reason)
}

// finishInterrupted ends an operation the daemon won't resume.
func (m *Manager) finishInterrupted(st *opState, status api.OpStatus, reason string) {
	lg, err := m.store.OpenEventLog(st.id)
	st.mu.Lock()
	if err == nil {
		st.log = lg
		if last, err := lastEventID(lg); err == nil {
			st.seq = last
		}
	} else {
		st.log = nil
	}
	now := m.now().UTC()
	st.op.Status = status
	st.op.Error = reason
	st.op.FinishedAt = &now
	final := cloneOp(st.op)
	if st.log != nil {
		st.appendLocked(m, api.OperationEvent{Kind: api.EventDone, Time: now, Operation: &final})
	}
	if err := m.store.SaveOperation(state.OpRecord{Operation: st.op, Params: st.params}); err != nil {
		m.log.Error("could not save operation", "operation", st.id, "error", err)
	}
	if st.log != nil {
		_ = st.log.Close()
	}
	st.ended = true
	m.wake(st)
	st.mu.Unlock()
	m.notify(final)
	m.prune()
}

// BeginShutdown stops accepting operations and interrupts at once the ones
// that the next start can continue, leaving them "running" on disk. Operations
// that can't be continued keep going until Shutdown gives up on them.
func (m *Manager) BeginShutdown() {
	m.mu.Lock()
	m.closing = true
	var cancels []context.CancelCauseFunc
	for _, st := range m.ops {
		st.mu.Lock()
		if st.resumable && st.cancel != nil && !st.ended && st.op.Status == api.OpRunning {
			cancels = append(cancels, st.cancel)
		}
		st.mu.Unlock()
	}
	m.mu.Unlock()
	for _, c := range cancels {
		c(errInterrupt)
	}
}

// Commit records that the operation has passed its commit point: from here a
// restart carries the work through instead of undoing it (a snapshot restore
// can't be repeated once Incus has done it; a save is complete once the copy
// is done). Only the operation knows, so nothing infers it; resuming an
// operation doesn't commit it. It also makes the operation interruptible at
// shutdown, since the next start can continue it. It is recorded on disk first.
// During a shutdown the operation is interrupted straight away.
func (o *Op) Commit() {
	st := o.st
	st.mu.Lock()
	if st.committed {
		st.mu.Unlock()
		return
	}
	st.committed = true
	st.resumable = true
	if err := o.m.store.SaveOperation(st.rec()); err != nil {
		o.m.log.Error("could not save the operation", "operation", st.id, "error", err)
	}
	cancel := st.cancel
	st.mu.Unlock()

	o.m.mu.Lock()
	closing := o.m.closing
	o.m.mu.Unlock()
	if closing && cancel != nil {
		cancel(errInterrupt)
	}
}

// Shutdown stops accepting operations, interrupts the ones the next start can
// continue (BeginShutdown), and waits until ctx ends for the others. Those still
// running then are told to stop and are left "running" on disk too; the next
// start marks them failed. It returns ctx's error if it had to do that.
func (m *Manager) Shutdown(ctx context.Context) error {
	m.BeginShutdown()

	done := make(chan struct{})
	go func() { m.wg.Wait(); close(done) }()
	select {
	case <-done:
		m.rootCancel(errShutdown)
		return nil
	case <-ctx.Done():
	}
	m.rootCancel(errShutdown)
	select {
	case <-done:
		return ctx.Err()
	case <-time.After(m.forceGrace):
		return fmt.Errorf("operations did not stop after being cancelled: %w", ctx.Err())
	}
}

// --- Events ---------------------------------------------------------------

// maxOutputChunk bounds one output event so no event nears the record limit.
const maxOutputChunk = 32 << 10

// Op is what a running operation uses to report progress.
type Op struct {
	m  *Manager
	st *opState
}

// ID returns the operation's ID.
func (o *Op) ID() string { return o.st.id }

// CreatedAt is when the operation was first started, which for a resumed
// operation is before the daemon restart.
func (o *Op) CreatedAt() time.Time {
	o.st.mu.Lock()
	defer o.st.mu.Unlock()
	return o.st.op.CreatedAt
}

// Step announces a stage of the work.
func (o *Op) Step(machine, message string) {
	o.emit(api.OperationEvent{Kind: api.EventStep, Machine: api.Name(machine), Message: message})
}

// Stepf is Step with formatting.
func (o *Op) Stepf(machine, format string, args ...any) {
	o.Step(machine, fmt.Sprintf(format, args...))
}

// Progress reports a percentage (0 to 100); a negative value omits it.
func (o *Op) Progress(machine, message string, percent int) {
	ev := api.OperationEvent{Kind: api.EventProgress, Machine: api.Name(machine), Message: message}
	if percent >= 0 {
		p := min(percent, 100)
		ev.Percent = &p
	}
	o.emit(ev)
}

// Output records bytes a provisioner wrote. Large writes are split.
func (o *Op) Output(machine, provisioner string, stream api.OutputStream, data []byte) {
	for len(data) > 0 {
		n := min(len(data), maxOutputChunk)
		o.emit(api.OperationEvent{Kind: api.EventOutput, Machine: api.Name(machine),
			Provisioner: api.ProvisionerName(provisioner), Stream: stream, Data: append([]byte(nil), data[:n]...)})
		data = data[n:]
	}
}

func (o *Op) emit(ev api.OperationEvent) {
	ev.Time = o.m.now().UTC()
	o.st.mu.Lock()
	defer o.st.mu.Unlock()
	if o.st.ended || o.st.log == nil {
		return
	}
	o.st.appendLocked(o.m, ev)
	o.m.wake(o.st)
}

// appendLocked writes one event. Caller holds st.mu.
func (st *opState) appendLocked(m *Manager, ev api.OperationEvent) {
	if st.log == nil {
		return
	}
	if ev.Kind == api.EventOutput && st.logBytes >= m.opts.MaxLogBytes {
		if !st.truncated {
			st.truncated = true
			st.writeLocked(m, api.OperationEvent{Kind: api.EventStep, Time: ev.Time,
				Message: "Output limit reached; further output is dropped"})
		}
		return
	}
	st.writeLocked(m, ev)
}

func (st *opState) writeLocked(m *Manager, ev api.OperationEvent) {
	body, err := json.Marshal(ev)
	if err != nil {
		m.log.Error("could not encode event", "operation", st.id, "error", err)
		return
	}
	rec := strconv.AppendInt(nil, st.seq+1, 10)
	rec = append(append(rec, '\t'), body...)
	if err := st.log.Append(rec); err != nil {
		m.log.Error("could not append event", "operation", st.id, "error", err)
		return
	}
	st.seq++
	st.logBytes += int64(len(rec))
}

func parseRecord(rec []byte) (id int64, kind string, data []byte, err error) {
	tab := strings.IndexByte(string(rec[:min(len(rec), 24)]), '\t')
	if tab < 0 {
		return 0, "", nil, errors.New("operation: malformed event record")
	}
	if id, err = strconv.ParseInt(string(rec[:tab]), 10, 64); err != nil {
		return 0, "", nil, errors.New("operation: malformed event id")
	}
	data = rec[tab+1:]
	var head struct {
		Kind string `json:"kind"`
	}
	if err := json.Unmarshal(data, &head); err != nil {
		return 0, "", nil, errors.New("operation: malformed event")
	}
	return id, head.Kind, data, nil
}

// Event is one event as stored: its JSON is an api.OperationEvent.
type Event struct {
	ID   int64
	Kind string
	Data []byte
}

// Stream follows an operation's events.
type Stream struct {
	st     *opState
	reader *state.LogReader
	after  int64
	done   bool
}

// Stream returns the operation's events with IDs greater than after
// (Last-Event-ID), replaying saved ones and then following live ones. The
// stream ends with io.EOF after the `done` event. Close it when finished.
func (m *Manager) Stream(id string, after int64) (*Stream, error) {
	m.mu.Lock()
	st, ok := m.ops[id]
	m.mu.Unlock()
	if !ok {
		return nil, ErrNotFound
	}
	st.mu.Lock()
	lg := st.log
	st.mu.Unlock()
	if lg == nil {
		return nil, ErrNotFound
	}
	r, err := lg.NewReader()
	if err != nil {
		return nil, err
	}
	return &Stream{st: st, reader: r, after: after}, nil
}

// Next blocks for the next event. It returns io.EOF at the end of the
// operation, or ctx's error if ctx ends first.
func (s *Stream) Next(ctx context.Context) (Event, error) {
	for {
		if s.done {
			return Event{}, io.EOF
		}
		// Capture the wake-up channel and the ended flag before reading, so
		// anything appended after this point wakes us rather than being missed.
		s.st.mu.Lock()
		wake, ended := s.st.changed, s.st.ended
		s.st.mu.Unlock()

		rec, err := s.reader.Next()
		switch {
		case err == nil:
			id, kind, data, perr := parseRecord(rec)
			if perr != nil {
				return Event{}, perr
			}
			if id <= s.after {
				continue
			}
			if kind == string(api.EventDone) {
				s.done = true
			}
			return Event{ID: id, Kind: kind, Data: data}, nil
		case !errors.Is(err, io.EOF):
			return Event{}, err
		case ended:
			return Event{}, io.EOF
		}
		select {
		case <-wake:
		case <-ctx.Done():
			return Event{}, ctx.Err()
		}
	}
}

// Close releases the stream's file handle.
func (s *Stream) Close() error { return s.reader.Close() }
