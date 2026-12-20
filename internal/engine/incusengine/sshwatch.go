package incusengine

import (
	"context"
	"errors"
	"sync"
	"time"

	iapi "github.com/lxc/incus/v7/shared/api"

	"github.com/moriyoshi/wei/api"
	agentapi "github.com/moriyoshi/wei/internal/agent/api"
	"github.com/moriyoshi/wei/internal/agent/host"
	"github.com/moriyoshi/wei/internal/engine"
	"github.com/moriyoshi/wei/internal/incus"
	"github.com/moriyoshi/wei/internal/machine"
	"github.com/moriyoshi/wei/internal/operation"
)

// The SSH server of a machine, watched (.agents/docs/design/ssh-watch.md). A machine whose box has no SSH server at `up` gets no
// SSH forward, and an `sshd` that is installed or started later used to be found only by a `provision`. For each machine that runs,
// is set up and is not a Windows one, one follower holds a stream to the guest agent (host.Client.OpenSSHWatch) that says the
// state of the server when it changed. What it says is checked by the host package (a guest is not trusted), and then acted on
// here, and only here:
//
//   - a server that runs where the record says there is none: the SSH record is written (server, port, host keys) and the proxy
//     device of a container is added. Nothing else is done: no provisioner runs and the guest is not touched;
//   - a server that is gone or stopped: the record says so, after it has stayed gone for sshGoneAfter (a restart, or the boot of
//     a machine whose agent is up before its server, is not a change). The proxy device and the host port stay: they cost nothing
//     with no server behind them, the port a client was given stays valid, and a flapping guest does not make the daemon churn the
//     Incus devices. The VM forwarder, which is the daemon's own, follows the record;
//   - the same state again: nothing, which is what makes a repeated line, a refresh and a `provision` that found it first harmless.
//
// A guest that says things over and over is applied at a limited pace (sshApplyGap between two changes of a machine, and a stream
// that sends more than sshFlapMax lines in sshFlapWindow is dropped and left alone for sshFlapPause). The machine's lock is taken
// as housekeeping does: while an operation holds the machine the change waits, and `up` and `provision` look at the server
// themselves.
//
// A machine whose agent is older than this (no ssh-watch/1) is not followed: `provision` finds the server as before, and the
// machine's `ssh.watching` says false.

// The waits (variables, so that the tests shorten them).
var (
	sshReconcileEvery   = 3 * time.Second
	sshBackoffMin       = time.Second
	sshBackoffMax       = 30 * time.Second
	sshRetryUnsupported = 60 * time.Second
	sshApplyGap         = 10 * time.Second
	sshGoneAfter        = 45 * time.Second
	sshBusyRetry        = 3 * time.Second
	sshFlapWindow       = time.Minute
	sshFlapMax          = 30
	sshFlapPause        = 2 * time.Minute
)

var errSSHFlapping = errors.New("the guest sent its SSH state too often")

type sshFollower struct {
	cancel context.CancelFunc
	done   chan struct{}
}

type sshWatchMgr struct {
	e        *Engine
	mu       sync.Mutex
	fol      map[string]*sshFollower // by instance name
	watching map[string]bool
	applied  map[string]time.Time // instance -> when its record was last changed by a watch
}

func newSSHWatchMgr(e *Engine) *sshWatchMgr {
	return &sshWatchMgr{e: e, fol: map[string]*sshFollower{}, watching: map[string]bool{}, applied: map[string]time.Time{}}
}

func (m *sshWatchMgr) loop() {
	t := time.NewTicker(sshReconcileEvery)
	defer t.Stop()
	for {
		m.reconcile()
		select {
		case <-m.e.ctx.Done():
			m.stopAll()
			return
		case <-t.C:
		}
	}
}

func (m *sshWatchMgr) stopAll() {
	m.mu.Lock()
	fs := make([]*sshFollower, 0, len(m.fol))
	for _, f := range m.fol {
		fs = append(fs, f)
	}
	m.fol = map[string]*sshFollower{}
	m.mu.Unlock()
	for _, f := range fs {
		f.cancel()
	}
	for _, f := range fs {
		<-f.done
	}
}

// candidates are the instances to follow: running, set up (their guest and SSH records exist) and not Windows.
func (m *sshWatchMgr) candidates() map[string]bool {
	e := m.e
	e.mu.Lock()
	defer e.mu.Unlock()
	out := map[string]bool{}
	for name, inst := range e.cache {
		if _, _, ok := machine.Identity(inst.Config, name); !ok || inst.Config[machine.KeyCreating] != "" || inst.StatusCode != iapi.Running {
			continue
		}
		if agentapi.GuestOSOfConfig(inst.ExpandedConfig) == agentapi.OSWindows {
			continue
		}
		var g machine.GuestRecord
		var r machine.SSHRecord
		if machine.Decode(inst.Config, machine.KeyGuest, &g) && machine.Decode(inst.Config, machine.KeySSH, &r) {
			out[name] = true
		}
	}
	return out
}

func (m *sshWatchMgr) reconcile() {
	want := m.candidates()
	var gone []string
	m.mu.Lock()
	for name, f := range m.fol {
		if !want[name] {
			f.cancel()
			delete(m.fol, name)
			gone = append(gone, name)
		}
	}
	for name := range m.applied {
		if !want[name] {
			delete(m.applied, name)
		}
	}
	for name := range want {
		if _, have := m.fol[name]; have {
			continue
		}
		ctx, cancel := context.WithCancel(m.e.ctx)
		f := &sshFollower{cancel: cancel, done: make(chan struct{})}
		m.fol[name] = f
		m.e.wg.Add(1)
		go func() {
			defer m.e.wg.Done()
			defer close(f.done)
			m.follow(ctx, name)
		}()
	}
	m.mu.Unlock()
	for _, name := range gone {
		m.setWatching(name, false)
	}
}

// isWatching says whether the agent of the instance is telling the daemon of its SSH server now.
func (m *sshWatchMgr) isWatching(inst string) bool {
	if m == nil {
		return false
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.watching[inst]
}

// setWatching records it and tells the watchers of the page when it changed.
func (m *sshWatchMgr) setWatching(inst string, v bool) {
	m.mu.Lock()
	old := m.watching[inst]
	if v {
		m.watching[inst] = true
	} else {
		delete(m.watching, inst)
	}
	m.mu.Unlock()
	if old != v {
		m.e.publishInstance(inst)
	}
}

func (m *sshWatchMgr) follow(ctx context.Context, inst string) {
	defer m.setWatching(inst, false)
	backoff := sshBackoffMin
	for ctx.Err() == nil {
		wait, err := m.session(ctx, inst)
		if ctx.Err() != nil {
			return
		}
		if err != nil {
			m.e.log.Debug("watching a machine's SSH server", "instance", inst, "error", err)
		}
		if wait > 0 {
			backoff = sshBackoffMin
		} else {
			wait = backoff
			backoff = min(backoff*2, sshBackoffMax)
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(wait):
		}
	}
}

// session holds one stream until it ends. It returns how long to wait before the next one (0: the backoff).
func (m *sshWatchMgr) session(ctx context.Context, inst string) (time.Duration, error) {
	e := m.e
	env, name, ok := e.identityOf(inst)
	if !ok {
		return time.Second, nil
	}
	if lv := e.Leaving(env, name); lv != engine.NotLeaving {
		m.setWatching(inst, false)
		return time.Second, nil
	}
	wa, ok := e.o.Agents.Client(inst).(incus.SSHWatchAgent)
	if !ok {
		m.setWatching(inst, false)
		return sshRetryUnsupported, nil
	}
	s, err := wa.OpenSSHWatch(ctx)
	if err != nil {
		m.setWatching(inst, false)
		if errors.Is(err, host.ErrSSHWatchUnsupported) {
			return sshRetryUnsupported, err
		}
		return 0, err
	}
	defer func() { _ = s.Close() }()
	stop := context.AfterFunc(ctx, func() { _ = s.Close() })
	defer stop()
	return m.pump(ctx, inst, s)
}

type sshLine struct {
	st  agentapi.SSHState
	err error
}

// pump reads what the agent says and acts on it at the pace the limits allow.
func (m *sshWatchMgr) pump(ctx context.Context, inst string, s host.SSHWatchStream) (time.Duration, error) {
	lines := make(chan sshLine, 1)
	go func() {
		for {
			st, err := s.Next()
			select {
			case lines <- sshLine{st, err}:
			case <-ctx.Done():
				return
			}
			if err != nil {
				return
			}
		}
	}()
	var (
		want     *agentapi.SSHState
		goneFrom time.Time // since when the state wanted has been "no server" while the record says there is one
		timer    = time.NewTimer(time.Hour)
		window   []time.Time
		retryAt  time.Time // not before: the machine was held when the change was tried
	)
	timer.Stop()
	defer timer.Stop()
	// settle works out when the change that is wanted is due, and arms the timer; it clears the wish when there is nothing to do.
	settle := func() {
		if want == nil {
			return
		}
		cur, ok := m.record(inst)
		if !ok {
			return // not set up (any more): the reconciler ends this follower
		}
		inst0 := m.instance(inst)
		if inst0 == nil || sameSSHRecord(cur, sshRecordOf(inst0, *want)) {
			want, goneFrom = nil, time.Time{}
			timer.Stop()
			return
		}
		now := time.Now()
		due := laterOf(now, retryAt)
		if last, ok := m.lastApplied(inst); ok {
			due = laterOf(due, last.Add(sshApplyGap))
		}
		if cur.Server && !want.Running {
			if goneFrom.IsZero() {
				goneFrom = now
			}
			due = laterOf(due, goneFrom.Add(sshGoneAfter))
		} else {
			goneFrom = time.Time{}
		}
		timer.Reset(max(due.Sub(now), 0))
	}
	for {
		select {
		case <-ctx.Done():
			return 0, nil
		case l := <-lines:
			if l.err != nil {
				m.setWatching(inst, false)
				if ctx.Err() != nil {
					return 0, nil
				}
				if errors.Is(l.err, host.ErrSSHWatchUnsupported) {
					return sshRetryUnsupported, l.err
				}
				return 0, l.err
			}
			now := time.Now()
			window = append(window, now)
			for len(window) > 0 && now.Sub(window[0]) > sshFlapWindow {
				window = window[1:]
			}
			if len(window) > sshFlapMax {
				m.e.log.Warn("a machine says the state of its SSH server too often; not listening for a while", "instance", inst, "lines", len(window))
				m.setWatching(inst, false)
				return sshFlapPause, errSSHFlapping
			}
			m.setWatching(inst, true)
			st := l.st
			want = &st
			settle()
		case <-timer.C:
			if want == nil {
				continue
			}
			// "No server" is applied only after it has been said for the hold-down, whatever the record was when that began: an
			// operation that held the machine may have found the server meanwhile (a provisioner that installed sshd), and the word
			// of the agent from before it is not news.
			held := !goneFrom.IsZero() && time.Since(goneFrom) >= sshGoneAfter
			if m.apply(ctx, inst, *want, held) {
				want, goneFrom, retryAt = nil, time.Time{}, time.Time{}
			} else {
				retryAt = time.Now().Add(sshBusyRetry)
				settle()
			}
		}
	}
}

func laterOf(a, b time.Time) time.Time {
	if b.After(a) {
		return b
	}
	return a
}

func (m *sshWatchMgr) lastApplied(inst string) (time.Time, bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	t, ok := m.applied[inst]
	return t, ok
}

// instance is the cached instance, nil when it is gone.
func (m *sshWatchMgr) instance(inst string) *iapi.InstanceFull {
	m.e.mu.Lock()
	defer m.e.mu.Unlock()
	return m.e.cache[inst]
}

// record is the SSH record the cache has for the instance.
func (m *sshWatchMgr) record(inst string) (machine.SSHRecord, bool) {
	i := m.instance(inst)
	var rec machine.SSHRecord
	if i == nil || !machine.Decode(i.Config, machine.KeySSH, &rec) {
		return rec, false
	}
	return rec, true
}

// apply makes the record say what the agent said. It returns false when the machine is held by an operation (try again), and
// true when it is done or there is nothing to do. A server that the record has and the agent no longer shows is applied only when
// goneLongEnough (the hold-down has passed): otherwise it is "not yet", and the caller starts the hold-down.
func (m *sshWatchMgr) apply(ctx context.Context, inst string, st agentapi.SSHState, goneLongEnough bool) bool {
	e := m.e
	env, name, ok := e.identityOf(inst)
	if !ok {
		return true
	}
	release, err := e.o.Ops.Hold(env, []string{name})
	if err != nil {
		var busy *operation.BusyError
		return !errors.As(err, &busy) // shutting down: nothing more to do
	}
	defer release()
	actx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	mc := &mc{e: e, env: env, name: name, inst: inst}
	cur, _, err := mc.current(actx)
	if err != nil || cur == nil || cur.StatusCode != iapi.Running || agentapi.GuestOSOfConfig(cur.ExpandedConfig) == agentapi.OSWindows {
		return true
	}
	var guest machine.GuestRecord
	var old machine.SSHRecord
	if !machine.Decode(cur.Config, machine.KeyGuest, &guest) || !machine.Decode(cur.Config, machine.KeySSH, &old) || old.HostPort == 0 {
		return true
	}
	rec := sshRecordOf(cur, st)
	if sameSSHRecord(rec, old) {
		return true
	}
	if old.Server && !rec.Server && !goneLongEnough {
		return false
	}
	if err := mc.recordSSH(actx, rec, cur.Type == string(iapi.InstanceTypeVM)); err != nil {
		e.log.Warn("couldn't record the SSH server of a machine", "instance", inst, "error", err)
		return ctx.Err() != nil // tried again at the next line, or the next refresh of the agent
	}
	m.mu.Lock()
	m.applied[inst] = time.Now()
	m.mu.Unlock()
	m.note(env, name, old, rec)
	switch {
	case rec.Server && !old.Server:
		mc.step("Found an SSH server in the guest")
		e.log.Info("found an SSH server in a machine", "instance", inst, "port", rec.GuestPort)
	case !rec.Server && old.Server:
		e.log.Info("the SSH server of a machine is gone", "instance", inst, "detail", rec.Detail)
	default:
		e.log.Info("the SSH server of a machine changed", "instance", inst, "server", rec.Server, "installed", rec.Installed, "port", rec.GuestPort)
	}
	return true
}

// sshStateWord is the state of a machine's SSH server that a record says: running, stopped (installed, not running) or absent.
func sshStateWord(r machine.SSHRecord) string {
	switch {
	case r.Server:
		return "running"
	case r.Installed:
		return "stopped"
	}
	return "absent"
}

// note writes the change log's line for a change of the server's state: found, found_again, stopped or absent. Only a change of the
// state is a line (a new port or other host keys of a server that runs is not), and the record is written only when it differs, so
// the guest's repeats and the agent's slow refresh write nothing. By is the machine: what the guest says is what the record follows.
// The detail is the state alone; none of the guest's own text goes in.
func (m *sshWatchMgr) note(env, name string, old, rec machine.SSHRecord) {
	was, now := sshStateWord(old), sshStateWord(rec)
	if was == now {
		return
	}
	action := now
	if now == "running" {
		action = api.ChangeSSHFound
		if was == "stopped" {
			action = api.ChangeSSHFoundAgain
		}
	}
	m.e.o.Changes.Add(api.ChangeEntry{
		Environment: env, Kind: api.ChangeSSHServer, Action: action, Subject: name, Machines: []string{name},
		By: "machine:" + name, Outcome: api.OutcomeOK, Detail: now,
	})
}

// recordSSH stores the SSH record and, for a container, makes the proxy device match a running server. A server that is gone
// leaves the device where it is (see the top of this file).
func (m *mc) recordSSH(ctx context.Context, rec machine.SSHRecord, isVM bool) error {
	return m.update(ctx, func(put *iapi.InstancePut) {
		put.Config[machine.KeySSH] = machine.Encode(rec)
		if isVM || !rec.Server || rec.HostPort <= 0 {
			return
		}
		if put.Devices == nil {
			put.Devices = map[string]map[string]string{}
		}
		put.Devices[machine.DevSSH] = machine.ProxyDevice(sshListenIP, rec.HostPort, "tcp", rec.GuestPort)
	})
}

// identityOf is the environment and machine of a cached instance.
func (e *Engine) identityOf(inst string) (env, name string, ok bool) {
	e.mu.Lock()
	i := e.cache[inst]
	e.mu.Unlock()
	if i == nil {
		return "", "", false
	}
	return machine.Identity(i.Config, inst)
}

// sshView is `ssh` of a running machine: what the record says, and whether the agent watches.
func (e *Engine) sshView(inst *iapi.InstanceFull) *api.SSHStatus {
	if agentapi.GuestOSOfConfig(inst.ExpandedConfig) == agentapi.OSWindows {
		var rec machine.SSHRecord
		machine.Decode(inst.Config, machine.KeySSH, &rec)
		return &api.SSHStatus{State: api.SSHUnsupported, Detail: rec.Detail}
	}
	var rec machine.SSHRecord
	if !machine.Decode(inst.Config, machine.KeySSH, &rec) {
		return &api.SSHStatus{State: api.SSHUnknown, Detail: "the machine's set-up has not looked for an SSH server yet"}
	}
	v := &api.SSHStatus{Server: rec.Server, Watching: e.sshw.isWatching(inst.Name), Detail: rec.Detail}
	switch {
	case rec.Server:
		v.State = api.SSHRunning
	case rec.Installed:
		v.State = api.SSHStopped
	default:
		v.State = api.SSHAbsent
	}
	if !rec.Server {
		v.Detail = e.sshWhy(inst, rec)
	}
	return v
}

// sshWhy is the sentence for a machine that has no SSH server that answers: the record's, and how the machine finds one.
func (e *Engine) sshWhy(inst *iapi.InstanceFull, rec machine.SSHRecord) string {
	if agentapi.GuestOSOfConfig(inst.ExpandedConfig) == agentapi.OSWindows {
		return rec.Detail // it says what to use instead
	}
	if e.sshw.isWatching(inst.Name) {
		return rec.Detail + "; wei finds it by itself once it runs"
	}
	return rec.Detail + "; run `up --provision` or `provision` again to look for it"
}
