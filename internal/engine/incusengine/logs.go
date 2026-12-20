package incusengine

import (
	"context"
	"errors"
	"fmt"
	"sort"
	"sync"
	"time"

	iapi "github.com/lxc/incus/v7/shared/api"

	"github.com/moriyoshi/wei/api"
	agentapi "github.com/moriyoshi/wei/internal/agent/api"
	"github.com/moriyoshi/wei/internal/agent/host"
	"github.com/moriyoshi/wei/internal/engine"
	"github.com/moriyoshi/wei/internal/incus"
	"github.com/moriyoshi/wei/internal/logintake"
	"github.com/moriyoshi/wei/internal/logstore"
	"github.com/moriyoshi/wei/internal/machine"
	"github.com/moriyoshi/wei/internal/state"
)

// Logs of machines (.agents/docs/design/observability.md, step 2). For each machine
// whose logs are on and that runs, one follower holds a stream of its own to the
// guest agent (host.Client.OpenLogs), turns what the guest says into records
// with the limits of the API checked again, and keeps them with the position
// of the journal in one step (logstore.Store.Append), then tells the guest it
// may send more. The position is the daemon's: the agent keeps none, so that a
// restart on either side, or a stream lost, neither loses nor doubles an entry.
//
// Whether logs are on: a person's choice (beside the stored spec, not in it), else
// the spec's `logs`, else off. Nothing runs, and nothing is read from a machine,
// for a machine that has it off. Nothing runs either without a store: a daemon
// whose configuration names none answers 501.

// The waits (variables, so that the tests shorten them).
var (
	logReconcileEvery = 3 * time.Second
	logBackoffMin     = time.Second
	logBackoffMax     = 30 * time.Second
	// logRetryUnsupported is the wait before a machine whose agent can't follow
	// the journal (no systemd, an old agent) is asked again.
	logRetryUnsupported = 2 * time.Minute
)

const (
	logBatchRecords = 256
	logBatchBytes   = 1 << 20
	logSubBuffer    = 512
	// logHostSlack is how much more than the guest's own limits the daemon allows,
	// so that an honest agent never meets it.
	logHostSlack = 1.25
	// logLiveBehind is the seconds behind the end of the journal under which a
	// machine is "following".
	logLiveBehind = 10
)

// logsUnsupportedErr is what the engine answers when it has no store.
func logsUnsupportedErr() error {
	return engine.Unsupported("this daemon does not keep logs: logs.store is off in its configuration (set it to plugin, the default, and turn on the plugin logs in the environment: see logs.md)")
}

var _ engine.Logs = (*Engine)(nil)

// logRun is what is known of following one machine; it lives as long as logs are
// on for it.
type logRun struct {
	mu       sync.Mutex
	state    api.LogState
	reason   string
	reader   string
	behind   int
	live     bool // the guest said it is at the end of its journal
	lastAt   time.Time
	dropped  api.LogDropped
	gaps     int64
	lastSeen string // the cursor last stored
	guest    string // the instance's id (logCand.guest); sent with every checkpoint
	gen      string // and its generation id (logCand.gen)
	lastMono int64  // the monotonic time of the last entry taken (agentapi.LogsMsg.Mono), stored with the cursor
}

type logFollower struct {
	cancel context.CancelFunc
	done   chan struct{}
}

type logMgr struct {
	e     *Engine
	store logstore.Store
	now   func() time.Time

	mu   sync.Mutex
	fol  map[logstore.Key]*logFollower
	runs map[logstore.Key]*logRun
	hub  *logintake.Hub
	kick chan struct{}
}

func newLogMgr(e *Engine) *logMgr {
	return &logMgr{e: e, store: e.o.LogStore, now: time.Now, fol: map[logstore.Key]*logFollower{}, runs: map[logstore.Key]*logRun{},
		hub: logintake.NewHub(e.o.LogStore), kick: make(chan struct{}, 1)}
}

func (m *logMgr) poke() {
	select {
	case m.kick <- struct{}{}:
	default:
	}
}

func (m *logMgr) loop() {
	t := time.NewTicker(logReconcileEvery)
	defer t.Stop()
	for {
		m.reconcile()
		select {
		case <-m.e.ctx.Done():
			m.stopAll()
			return
		case <-t.C:
		case <-m.kick:
		}
	}
}

func (m *logMgr) stopAll() {
	m.mu.Lock()
	fs := make([]*logFollower, 0, len(m.fol))
	for _, f := range m.fol {
		fs = append(fs, f)
	}
	m.fol = map[logstore.Key]*logFollower{}
	m.mu.Unlock()
	for _, f := range fs {
		f.cancel()
	}
	for _, f := range fs {
		<-f.done
	}
}

// candidates are the machines the cache says exist, with what the follower needs.
type logCand struct {
	key     logstore.Key
	inst    string
	running bool
	windows bool
	// guest is Incus's own id of the instance (volatile.uuid): the same through stops, starts and
	// restores of snapshots, another for a machine made anew under the same name.
	guest string
	// gen is Incus's generation id of it (volatile.uuid.generation): another one means a snapshot was restored.
	gen string
	// vm says it is a virtual machine; pid is the PID of a running container's init process in the host's PID namespace, as Incus says (0: not known).
	vm  bool
	pid int64
}

func (m *logMgr) candidates() []logCand { return m.e.machineCandidates() }

// machineCandidates are the machines of the cache that have an identity and are not being made (the telemetry follows them without a log store).
func (e *Engine) machineCandidates() []logCand {
	e.mu.Lock()
	defer e.mu.Unlock()
	var out []logCand
	for name, inst := range e.cache {
		env, mach, ok := machine.Identity(inst.Config, name)
		if !ok || inst.Config[machine.KeyCreating] != "" {
			continue
		}
		vm, pid := instanceOBIFacts(inst)
		out = append(out, logCand{key: logstore.Key{Env: env, Machine: mach}, inst: name,
			running: inst.StatusCode == iapi.Running,
			windows: agentapi.GuestOSOfConfig(inst.ExpandedConfig) == agentapi.OSWindows, guest: inst.Config["volatile.uuid"], gen: inst.Config["volatile.uuid.generation"],
			vm: vm, pid: pid})
	}
	sort.Slice(out, func(i, j int) bool { return out[i].inst < out[j].inst })
	return out
}

// setting is the value in force for a machine's logs.
type logSetting struct {
	on        bool
	source    api.LogSource
	fromStart bool
}

// settingOf reads the stored spec and the person's choice.
func (m *logMgr) settingOf(stored state.StoredSpec, machineName string) logSetting {
	var spec *bool
	for _, ms := range stored.Spec.Machines {
		if string(ms.Name) == machineName {
			spec = ms.Logs
		}
	}
	c := stored.Choices[machineName]
	switch {
	case c.Logs != nil:
		return logSetting{on: *c.Logs, source: api.LogSourcePerson, fromStart: *c.Logs && c.LogsFromStart}
	case spec != nil:
		return logSetting{on: *spec, source: api.LogSourceProject}
	}
	return logSetting{source: api.LogSourceDefault}
}

func (m *logMgr) setting(env, machineName string) (logSetting, error) {
	stored, err := m.e.o.Store.GetSpec(env)
	if err != nil {
		return logSetting{}, err
	}
	return m.settingOf(stored, machineName), nil
}

func (m *logMgr) runOf(k logstore.Key) *logRun {
	m.mu.Lock()
	defer m.mu.Unlock()
	r := m.runs[k]
	if r == nil {
		r = &logRun{state: api.LogsWaiting}
		m.runs[k] = r
	}
	return r
}

// reconcile starts the followers that should run and stops the ones that should not.
func (m *logMgr) reconcile() {
	cands := m.candidates()
	specs := map[string]state.StoredSpec{}
	want := map[logstore.Key]logCand{}
	for _, c := range cands {
		sp, ok := specs[c.key.Env]
		if !ok {
			var err error
			if sp, err = m.e.o.Store.GetSpec(c.key.Env); err != nil {
				specs[c.key.Env] = state.StoredSpec{}
				continue
			}
			specs[c.key.Env] = sp
		}
		if sp.Name == "" {
			continue
		}
		if m.settingOf(sp, c.key.Machine).on {
			want[c.key] = c
		}
	}
	var changed []logstore.Key
	m.mu.Lock()
	// Stop what is no longer wanted, or whose machine does not run.
	for k, f := range m.fol {
		if c, ok := want[k]; !ok || !c.running || c.windows {
			f.cancel()
			delete(m.fol, k)
		}
	}
	for k := range m.runs {
		if _, ok := want[k]; !ok {
			delete(m.runs, k)
			changed = append(changed, k)
		}
	}
	m.mu.Unlock()
	for _, k := range changed {
		m.publishStatus(k)
	}
	for k, c := range want {
		run := m.runOf(k)
		switch {
		case c.windows:
			if run.set(api.LogsUnsupported, "the Windows event log is not supported yet; only Linux machines with systemd are followed") {
				m.publishStatus(k)
			}
			continue
		case !c.running:
			if run.set(api.LogsWaiting, "the machine is not running") {
				m.publishStatus(k)
			}
			continue
		}
		m.mu.Lock()
		_, have := m.fol[k]
		if !have {
			ctx, cancel := context.WithCancel(m.e.ctx)
			f := &logFollower{cancel: cancel, done: make(chan struct{})}
			m.fol[k] = f
			m.e.wg.Add(1)
			go func() {
				defer m.e.wg.Done()
				defer close(f.done)
				m.follow(ctx, c, run)
			}()
		}
		m.mu.Unlock()
	}
}

// set changes the state and says whether it differs from before.
func (r *logRun) set(st api.LogState, reason string) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.state == st && r.reason == reason {
		return false
	}
	r.state, r.reason = st, reason
	if st != api.LogsFollowing && st != api.LogsBehind {
		r.live, r.behind = false, 0
	}
	return true
}

// follow runs a machine's follower until the context ends.
func (m *logMgr) follow(ctx context.Context, c logCand, run *logRun) {
	backoff := logBackoffMin
	for ctx.Err() == nil {
		wait, err := m.session(ctx, c, run)
		if ctx.Err() != nil {
			return
		}
		if err != nil {
			m.e.log.Debug("logs of a machine", "environment", c.key.Env, "machine", c.key.Machine, "error", err)
		}
		if wait > 0 {
			backoff = logBackoffMin
		} else {
			wait = backoff
			backoff = min(backoff*2, logBackoffMax)
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(wait):
		}
	}
}

// session opens a stream, pumps it until it ends, and says how long to wait before
// the next (0: the usual backoff, which starts again when a stream carried
// anything).
func (m *logMgr) session(ctx context.Context, c logCand, run *logRun) (time.Duration, error) {
	k := c.key
	if lv := m.e.Leaving(k.Env, k.Machine); lv != engine.NotLeaving {
		if run.set(api.LogsWaiting, "the machine is stopping, restarting, or its agent is being replaced") {
			m.publishStatus(k)
		}
		return time.Second, nil
	}
	la, ok := m.e.o.Agents.Client(c.inst).(incus.LogsAgent)
	if !ok {
		if run.set(api.LogsUnsupported, "this machine's guest agent can't follow logs") {
			m.publishStatus(k)
		}
		return logRetryUnsupported, nil
	}
	cp, haveCP, err := m.store.Checkpoint(ctx, k)
	if err != nil {
		reason := "the log store failed: " + err.Error()
		if errors.Is(err, logstore.ErrUnavailable) {
			reason = m.downText(err)
		}
		if run.set(api.LogsFailing, reason) {
			m.publishStatus(k)
		}
		return 0, err
	}
	// The instance's ids as Incus has them now, not as the cache last saw them: a restore changes the generation id
	// and the cache may not have heard of it when the stream of the restarted machine opens.
	if in, _, err := m.e.o.Incus.GetInstanceLight(ctx, c.inst); err == nil && in != nil {
		c.guest, c.gen = in.Config["volatile.uuid"], in.Config["volatile.uuid.generation"]
	}
	run.mu.Lock()
	run.guest, run.gen = c.guest, c.gen
	run.mu.Unlock()
	if haveCP && cp.Guest != "" && c.guest != "" && cp.Guest != c.guest {
		// The position is of another machine that had this name: the store removes its records with the
		// first checkpoint of this one, and this one starts from its own end.
		haveCP = false
	}
	if haveCP && c.guest != "" && cp.Guest == c.guest && c.gen != "" && cp.Generation != "" && cp.Generation != c.gen {
		// Incus changed the generation id of the same instance: it was restored to a snapshot (by us or by hand,
		// while the daemon ran or not). Said once: the checkpoint that goes with the record has the new id.
		now := m.now()
		rec := api.LogRecord{Kind: api.LogKindRestored, Time: now, ReceivedAt: now, Boot: cp.Boot, Gap: &api.LogGapInfo{
			Reason: "the machine was restored to an earlier state (Incus changed its generation id). What it lived through after that state is lost with it; the records kept before stay."}}
		ncp := cp
		ncp.Generation = c.gen
		if _, _, err := m.store.Append(ctx, k, []api.LogRecord{rec}, &ncp); err != nil {
			if run.set(api.LogsFailing, "the log store failed: "+err.Error()) {
				m.publishStatus(k)
			}
			return 0, err
		}
		cp = ncp
	}
	open := agentapi.LogsOpen{}
	set, _ := m.setting(k.Env, k.Machine)
	switch {
	case haveCP && cp.Cursor != "":
		open.Cursor, open.Boot = cp.Cursor, cp.Boot
		if !cp.Time.IsZero() {
			open.Time = cp.Time.UnixMicro()
		}
		open.Mono = cp.Mono
	default:
		open.FromStart = set.fromStart
	}
	conn, err := la.OpenLogs(ctx, open)
	if err != nil {
		switch {
		case errors.Is(err, host.ErrLogsUnsupported):
			if run.set(api.LogsUnsupported, logintake.Label(err.Error(), 400)) {
				m.publishStatus(k)
			}
			return logRetryUnsupported, err
		default:
			if run.set(api.LogsWaiting, "the machine's guest agent can't be reached: "+logintake.Label(err.Error(), 300)) {
				m.publishStatus(k)
			}
			return 0, err
		}
	}
	defer func() { _ = conn.Close() }()
	// A close of ctx ends a blocked read.
	stop := context.AfterFunc(ctx, func() { _ = conn.Close() })
	defer stop()
	return m.pump(ctx, c, run, conn, open.FromStart && !haveCP, !haveCP || cp.Cursor == "")
}

// pumped is a line from the guest, or the error that ended the stream.
type pumped struct {
	msg agentapi.LogsMsg
	n   int
	err error
}

func (m *logMgr) pump(ctx context.Context, c logCand, run *logRun, conn host.LogsStream, usedFromStart, first bool) (time.Duration, error) {
	k := c.key
	in := make(chan pumped, logBatchRecords)
	go func() {
		defer close(in)
		for {
			msg, n, err := conn.Next()
			select {
			case in <- pumped{msg, n, err}:
			case <-ctx.Done():
				return
			}
			if err != nil {
				return
			}
		}
	}()
	rate := logintake.NewBucket(api.LogRatePerSecond*logHostSlack, api.LogRateBurst*logHostSlack, m.now())
	bytes := logintake.NewBucket(api.LogBytesPerSecond*logHostSlack, api.LogBytesBurst*logHostSlack, m.now())
	carried := false
	var lastC, lastBoot string
	var lastT time.Time
	for {
		var batch []pumped
		select {
		case <-ctx.Done():
			return 0, ctx.Err()
		case p, ok := <-in:
			if !ok {
				return 0, nil
			}
			batch = append(batch, p)
		}
		size := batch[0].n
	more:
		for len(batch) < logBatchRecords && size < logBatchBytes {
			select {
			case p, ok := <-in:
				if !ok {
					break more
				}
				batch = append(batch, p)
				size += p.n
				if p.err != nil {
					break more
				}
			default:
				break more
			}
		}
		now := m.now()
		var recs []api.LogRecord
		var endErr error
		var hostDrop api.LogDropped
		var seen api.LogDropped
		var cur string
		for _, p := range batch {
			if p.err != nil {
				endErr = p.err
				break
			}
			msg := p.msg
			if msg.C != "" && len(msg.C) <= 1024 {
				cur = msg.C
			}
			switch msg.T {
			case agentapi.LogsHello:
				run.mu.Lock()
				run.reader = logintake.Label(msg.Reader, 64)
				run.state, run.reason = api.LogsFollowing, ""
				run.mu.Unlock()
				lastBoot = logintake.Label(msg.Boot, 64)
				if first {
					first = false
					text := "following the journal from its end: what was written before is not read"
					if usedFromStart {
						text = "following the journal from its start: what it holds is read first"
					}
					recs = append(recs, api.LogRecord{Kind: api.LogKindStarted, Time: now, ReceivedAt: now, Message: text, Boot: lastBoot})
				}
			case agentapi.LogsState:
				st := api.LogState(msg.State)
				switch st {
				case api.LogsNoJournal, api.LogsUnsupported, api.LogsFailing:
				default:
					st = api.LogsFailing
				}
				run.set(st, logintake.Label(msg.Reason, 500))
				m.publishStatus(k)
				// The stream ends after this; what was stored stays.
				endErr = fmt.Errorf("the guest says: %s", msg.State)
				if st != api.LogsFailing {
					_ = m.flush(ctx, k, run, recs, seen, lastC, lastBoot, lastT, conn, &carried)
					return logRetryUnsupported, endErr
				}
			case agentapi.LogsEntry:
				if !rate.Take(1, now) || !bytes.Take(float64(len(msg.Msg)+64), now) {
					hostDrop.Rate++
					continue
				}
				r := logintake.EntryRecord(msg, now, run.isLive(), &seen)
				if r.Boot == "" {
					r.Boot = lastBoot
				}
				recs = append(recs, r)
				lastT = r.Time
				if msg.Mono > 0 {
					run.mu.Lock()
					run.lastMono = msg.Mono
					run.mu.Unlock()
				}
				if msg.Boot != "" {
					lastBoot = r.Boot
				}
			case agentapi.LogsGap:
				r := logintake.GapRecord(msg, now)
				if r.Boot == "" {
					r.Boot = lastBoot
				}
				recs = append(recs, r)
				run.mu.Lock()
				run.gaps++
				run.mu.Unlock()
			case agentapi.LogsDrop:
				if msg.D != nil && msg.D.Rate > 0 {
					d := api.LogDropped{Rate: min(msg.D.Rate, 1<<40)}
					recs = append(recs, api.LogRecord{Kind: api.LogKindDropped, Time: now, ReceivedAt: now, Dropped: &d,
						Message: fmt.Sprintf("the machine wrote more than the limit of %d records a second: %d were not taken", api.LogRatePerSecond, d.Rate)})
					seen.Rate += d.Rate
				}
			case agentapi.LogsPos:
				run.mu.Lock()
				run.live = msg.Up
				run.behind = max(msg.Behind, 0)
				st := api.LogsFollowing
				if !msg.Up && msg.Behind > logLiveBehind {
					st = api.LogsBehind
				}
				changed := run.state != st
				run.state, run.reason = st, ""
				run.mu.Unlock()
				if changed {
					m.publishStatus(k)
				}
			default:
				// A type this daemon doesn't know: ignored (a newer agent).
			}
		}
		if hostDrop.Rate > 0 {
			recs = append(recs, api.LogRecord{Kind: api.LogKindDropped, Time: now, ReceivedAt: now, Dropped: &hostDrop,
				Message: fmt.Sprintf("the machine wrote faster than the daemon takes (%d records a second): %d were not taken", api.LogRatePerSecond, hostDrop.Rate)})
			seen.Rate += hostDrop.Rate
		}
		if cur != "" {
			lastC = cur
		}
		if err := m.flush(ctx, k, run, recs, seen, lastC, lastBoot, lastT, conn, &carried); err != nil {
			return 0, err
		}
		if usedFromStart && lastC != "" {
			usedFromStart = false
			_, _ = m.e.o.Store.SetChoices(k.Env, k.Machine, func(c state.MachineChoices) state.MachineChoices {
				c.LogsFromStart = false
				return c
			})
		}
		if endErr != nil {
			if run.set(api.LogsWaiting, "the stream from the machine ended: "+logintake.Label(endErr.Error(), 300)) {
				m.publishStatus(k)
			}
			if carried {
				return logBackoffMin, endErr // it worked: the backoff starts again
			}
			return 0, endErr
		}
	}
}

func (r *logRun) isLive() bool { r.mu.Lock(); defer r.mu.Unlock(); return r.live }

// flush stores the batch with its position and acknowledges it.
func (m *logMgr) flush(ctx context.Context, k logstore.Key, run *logRun, recs []api.LogRecord, seen api.LogDropped,
	cursor, boot string, t time.Time, conn host.LogsStream, carried *bool) error {
	var cp *logstore.Checkpoint
	run.mu.Lock()
	moved := cursor != "" && cursor != run.lastSeen
	guest, gen, mono := run.guest, run.gen, run.lastMono
	run.mu.Unlock()
	if moved {
		cp = &logstore.Checkpoint{Cursor: cursor, Boot: boot, Time: t, Guest: guest, Generation: gen, Mono: mono}
	}
	if len(recs) == 0 && cp == nil {
		return conn.Ack()
	}
	kept, notKept, err := m.store.Append(ctx, k, recs, cp)
	if err != nil {
		reason := "the log store failed: " + logintake.Label(err.Error(), 300)
		if errors.Is(err, logstore.ErrUnavailable) || errors.Is(err, logstore.ErrClosed) {
			reason = m.downText(err)
		}
		if ctx.Err() == nil && run.set(api.LogsFailing, reason) {
			m.publishStatus(k)
		}
		return err
	}
	run.mu.Lock()
	if cp != nil {
		run.lastSeen = cursor
	}
	run.dropped.Add(seen)
	run.dropped.Store += int64(notKept)
	for i := len(kept) - 1; i >= 0; i-- {
		if kept[i].Kind == api.LogKindEntry {
			run.lastAt = kept[i].ReceivedAt
			break
		}
	}
	run.mu.Unlock()
	*carried = true
	m.hub.Publish(k, kept)
	if !seen.Zero() || notKept > 0 {
		m.publishStatus(k)
	}
	return conn.Ack()
}
