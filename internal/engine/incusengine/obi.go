package incusengine

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"sort"
	"strconv"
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
	"github.com/moriyoshi/wei/internal/obi"
	"github.com/moriyoshi/wei/internal/obihost"
	"github.com/moriyoshi/wei/internal/obiintake"
	"github.com/moriyoshi/wei/internal/otlprouter"
	"github.com/moriyoshi/wei/internal/state"
)

// eBPF tracing of machines' services with OpenTelemetry eBPF Instrumentation (OBI) (.agents/docs/design/obi.md). The switch is a person's choice beside the
// telemetry's (state.MachineChoices.TelemetryEbpf), else the spec's `telemetry_ebpf`, else off, and it needs telemetry on and a destination for it.
//
//   - A container: the daemon names the wanted set (instance name, the PID of its init process from Incus's own state, a token and the port of its loopback
//     listener) to the helper wei-obi over its socket at every reconcile; the helper runs one OBI inside each container's PID namespace and stops it when the
//     daemon stops asking. What OBI exports comes to the listener (internal/obiintake), which maps the token to the machine and hands the bytes to the router
//     unread, as it does the guest agent's frames.
//   - A virtual machine: a stream `obi` to the guest agent, which runs OBI in the machine, as root there, exporting to its own receiver. The daemon sends
//     the program when the agent has not got it (the agent checks the SHA-256 the daemon states); the stream's life is OBI's life.

var (
	// obiRetryUnsup is how often a machine or a helper that said it can't is asked again.
	obiRetryUnsup = 2 * time.Minute
	obiSyncLease  = obihost.DefaultLease
	// obiLocate finds the program to send to a virtual machine (tests give their own).
	obiLocate = obi.Locate
)

type obiRun struct {
	mu       sync.Mutex
	state    api.TelemetryEbpfState
	reason   string
	mode     api.TelemetryEbpfMode
	restarts int
	since    time.Time
}

func (r *obiRun) set(st api.TelemetryEbpfState, reason string, now time.Time) {
	r.mu.Lock()
	if r.state != st {
		r.since = now
	}
	r.state, r.reason = st, logintake.Label(reason, 400)
	r.mu.Unlock()
}

type obiMgr struct {
	tm     *telMgr
	ctl    obihost.Controller // nil: this daemon has no helper
	intake *obiintake.Intake

	recMu  sync.Mutex // one reconcile at a time: the helper is given whole sets, and two sets in flight would stop and start each other's instances
	mu     sync.Mutex
	runs   map[logstore.Key]*obiRun
	vms    map[logstore.Key]*telFollower
	ids    map[logstore.Key]string
	nextID int
	synced bool // the helper was given a non-empty set, so an empty one must be sent to stop it
}

func newObiMgr(tm *telMgr, ctl obihost.Controller) *obiMgr {
	m := &obiMgr{tm: tm, ctl: ctl, runs: map[logstore.Key]*obiRun{}, vms: map[logstore.Key]*telFollower{}, ids: map[logstore.Key]string{}}
	m.intake = obiintake.New(routerSubmitter{tm})
	return m
}

// routerSubmitter is the router as the listener sees it (nil router: nothing is taken).
type routerSubmitter struct{ tm *telMgr }

func (s routerSubmitter) Submit(env, machine, source string, sig otlprouter.Signal, isJSON bool, body []byte) int {
	s.tm.takeOBI(logstore.Key{Env: env, Machine: machine}, source, sig, isJSON, body)
	return 0
}

func (m *obiMgr) runOf(k logstore.Key) *obiRun {
	m.mu.Lock()
	defer m.mu.Unlock()
	r := m.runs[k]
	if r == nil {
		r = &obiRun{state: api.TelemetryEbpfWaiting, reason: "not followed yet", since: m.tm.now()}
		m.runs[k] = r
	}
	return r
}

// obiNotInstalledHint is what a person is told to do when OBI is not on this computer: it comes in its own package.
const obiNotInstalledHint = "install the wei-obi package (apt install wei-obi)"

// installed says whether what OBI needs for this machine is on this computer, as a Conflict of code api.CodeObiNotInstalled naming the package when it is
// not. It looks at each call, so a package installed while the daemon runs is found. A virtual machine needs the program here (the daemon sends it to the
// guest); a container needs the helper's service, which is in the same package.
func (m *obiMgr) installed(ctx context.Context, env, machine string) error {
	vm := false
	if stored, err := m.tm.e.o.Store.GetSpec(env); err == nil {
		for _, ms := range stored.Spec.Machines {
			if string(ms.Name) == machine {
				vm = ms.Type == api.MachineVM
			}
		}
	}
	if vm {
		if _, err := obiLocate(); errors.Is(err, obi.ErrNoProgram) {
			return engine.ConflictCode(api.CodeObiNotInstalled, "eBPF tracing needs OBI, which is not on this computer: %s", obiNotInstalledHint)
		}
		return nil
	}
	if m.ctl == nil {
		return engine.ConflictCode(api.CodeObiNotInstalled, "eBPF tracing of a container needs the helper wei-obi, which this daemon does not have: %s", obiNotInstalledHint)
	}
	cctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	if _, err := m.ctl.Support(cctx); errors.Is(err, obihost.ErrUnreachable) {
		return engine.ConflictCode(api.CodeObiNotInstalled, "eBPF tracing of a container needs the service wei-obi, which can't be reached: %s, or start it (systemctl start wei-obi)", obiNotInstalledHint)
	}
	return nil
}

// ebpfSettingOf is the value in force for a machine: a person's choice, else the spec's, else off.
func ebpfSettingOf(stored state.StoredSpec, machineName string) telSetting {
	var spec *bool
	for _, ms := range stored.Spec.Machines {
		if string(ms.Name) == machineName {
			spec = ms.TelemetryEbpf
		}
	}
	if c := stored.Choices[machineName]; c.TelemetryEbpf != nil {
		return telSetting{on: *c.TelemetryEbpf, source: api.LogSourcePerson}
	}
	if spec != nil {
		return telSetting{on: *spec, source: api.LogSourceProject}
	}
	return telSetting{source: api.LogSourceDefault}
}

// reconcile makes what runs the machines that want it: the helper's set for the containers, one stream for each virtual machine.
func (m *obiMgr) reconcile(cands []logCand, specs map[string]state.StoredSpec) {
	m.recMu.Lock()
	defer m.recMu.Unlock()
	want := map[logstore.Key]logCand{}
	telOn := map[logstore.Key]bool{}
	for _, c := range cands {
		sp := specs[c.key.Env]
		if sp.Name == "" {
			continue
		}
		if ebpfSettingOf(sp, c.key.Machine).on {
			want[c.key] = c
			telOn[c.key] = m.tm.settingOf(sp, c.key.Machine).on
		}
	}
	now := m.tm.now()
	var contSet []obihost.Instance
	contKeys := map[string]logstore.Key{} // by instance ID
	var contWanted []logstore.Key

	// What no longer wants OBI.
	m.mu.Lock()
	for k, f := range m.vms {
		if c, ok := want[k]; !ok || !c.vm || !c.running || c.windows || !telOn[k] || !m.tm.hasDestination(k) {
			f.cancel()
			delete(m.vms, k)
		}
	}
	for k := range m.runs {
		if _, ok := want[k]; !ok {
			delete(m.runs, k)
			m.intake.Forget(obiintake.Key{Env: k.Env, Machine: k.Machine})
			delete(m.ids, k)
		}
	}
	m.mu.Unlock()

	keys := make([]logstore.Key, 0, len(want))
	for k := range want {
		keys = append(keys, k)
	}
	sort.Slice(keys, func(i, j int) bool { return want[keys[i]].inst < want[keys[j]].inst })
	for _, k := range keys {
		c := want[k]
		run := m.runOf(k)
		run.mu.Lock()
		run.mode = api.TelemetryEbpfContainer
		if c.vm {
			run.mode = api.TelemetryEbpfVM
		}
		run.mu.Unlock()
		switch {
		case c.windows:
			run.set(api.TelemetryEbpfUnsupported, "OBI runs on Linux only", now)
		case !telOn[k]:
			run.set(api.TelemetryEbpfWaiting, "telemetry is off for this machine: turn it on first", now)
		case !m.tm.hasDestination(k):
			run.set(api.TelemetryEbpfNoDestination, "nothing would keep what the machine sends: no OTLP sink plugin of the environment serves the machine", now)
		case !c.running:
			run.set(api.TelemetryEbpfWaiting, "the machine is not running", now)
		case c.vm:
			m.ensureVM(k, c, run)
		case c.pid < 2:
			run.set(api.TelemetryEbpfWaiting, "Incus has not said which process is the container's init yet", now)
		case m.ctl == nil:
			run.set(api.TelemetryEbpfUnsupported, "this daemon has no helper to run OBI for containers: "+obiNotInstalledHint, now)
		default:
			contWanted = append(contWanted, k)
		}
	}
	m.reconcileContainers(want, contWanted, &contSet, contKeys, now)
}

// reconcileContainers sends the helper the set of containers that want OBI (at most obihost.MaxInstances; the others say why not) and reads what it answers.
func (m *obiMgr) reconcileContainers(want map[logstore.Key]logCand, wanted []logstore.Key, set *[]obihost.Instance, byID map[string]logstore.Key, now time.Time) {
	if m.ctl == nil {
		return
	}
	m.mu.Lock()
	active := m.synced
	m.mu.Unlock()
	if len(wanted) == 0 && !active {
		return
	}
	var port int
	if len(wanted) > 0 {
		p, err := m.intake.Port()
		if err != nil {
			for _, k := range wanted {
				m.runOf(k).set(api.TelemetryEbpfFailing, "the daemon can't open its listener for OBI: "+err.Error(), now)
			}
			return
		}
		port = p
	}
	for i, k := range wanted {
		c := want[k]
		run := m.runOf(k)
		if i >= obihost.MaxInstances {
			run.set(api.TelemetryEbpfFailing, fmt.Sprintf("OBI runs for at most %d containers at a time (about 100 MB of memory each): turn it off for another machine", obihost.MaxInstances), now)
			continue
		}
		m.mu.Lock()
		id, ok := m.ids[k]
		if !ok {
			m.nextID++
			id = "o" + strconv.Itoa(m.nextID)
			m.ids[k] = id
		}
		m.mu.Unlock()
		*set = append(*set, obihost.Instance{ID: id, Name: c.inst, Pid: c.pid, Port: port, Token: m.intake.Token(obiintake.Key{Env: k.Env, Machine: k.Machine})})
		byID[id] = k
	}
	ctx, cancel := context.WithTimeout(m.tm.e.ctx, 25*time.Second)
	defer cancel()
	resp, err := m.ctl.Sync(ctx, *set, obiSyncLease)
	m.mu.Lock()
	m.synced = len(*set) > 0 && err == nil && resp.OK
	m.mu.Unlock()
	switch {
	case err != nil:
		st, why := api.TelemetryEbpfFailing, err.Error()
		if errors.Is(err, obihost.ErrUnreachable) {
			st = api.TelemetryEbpfUnsupported
		}
		for _, k := range byID {
			m.runOf(k).set(st, why, now)
		}
		return
	case !resp.OK:
		st := api.TelemetryEbpfFailing
		if resp.Support != "" {
			st = api.TelemetryEbpfUnsupported
		}
		for _, k := range byID {
			m.runOf(k).set(st, resp.Error, now)
		}
		return
	}
	for _, s := range resp.Status {
		k, ok := byID[s.ID]
		if !ok {
			continue
		}
		run := m.runOf(k)
		run.mu.Lock()
		run.restarts = s.Restarts
		run.mu.Unlock()
		switch s.State {
		case obihost.StateRunning:
			run.set(api.TelemetryEbpfTracing, "", now)
		case obihost.StateStarting:
			run.set(api.TelemetryEbpfStarting, s.Reason, now)
		case obihost.StateWaiting:
			run.set(api.TelemetryEbpfWaiting, s.Reason, now)
		default:
			run.set(api.TelemetryEbpfFailing, s.Reason, now)
		}
	}
}

// ensureVM starts the stream to the machine's guest agent when there is none.
func (m *obiMgr) ensureVM(k logstore.Key, c logCand, run *obiRun) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if _, have := m.vms[k]; have {
		return
	}
	ctx, cancel := context.WithCancel(m.tm.e.ctx)
	f := &telFollower{cancel: cancel, done: make(chan struct{})}
	m.vms[k] = f
	run.set(api.TelemetryEbpfStarting, "", m.tm.now())
	m.tm.e.wg.Add(1)
	go func() {
		defer m.tm.e.wg.Done()
		defer close(f.done)
		m.followVM(ctx, c, run)
	}()
}

func (m *obiMgr) followVM(ctx context.Context, c logCand, run *obiRun) {
	backoff := telBackoffMin
	for ctx.Err() == nil {
		wait, err := m.sessionVM(ctx, c, run)
		if ctx.Err() != nil {
			return
		}
		if err != nil {
			m.tm.e.log.Debug("OBI of a machine", "environment", c.key.Env, "machine", c.key.Machine, "error", err)
		}
		if wait > 0 {
			backoff = telBackoffMin
		} else {
			wait = backoff
			backoff = min(backoff*2, telBackoffMax)
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(wait):
		}
	}
}

// sessionVM is one stream to the agent: it ends when OBI can't run there (a wait is returned), when the agent goes, or when ctx ends (which closes the stream
// and so stops OBI in the machine).
func (m *obiMgr) sessionVM(ctx context.Context, c logCand, run *obiRun) (time.Duration, error) {
	now := m.tm.now
	if lv := m.tm.e.Leaving(c.key.Env, c.key.Machine); lv != engine.NotLeaving {
		run.set(api.TelemetryEbpfWaiting, "the machine is stopping, restarting, or its agent is being replaced", now())
		return time.Second, nil
	}
	// OBI exports to the agent's receiver, which listens while the telemetry stream is open: that goes first.
	if !m.tm.listening(c.key) {
		run.set(api.TelemetryEbpfWaiting, "the machine's telemetry is not listening yet", now())
		return time.Second, nil
	}
	oa, ok := m.tm.e.o.Agents.Client(c.inst).(incus.OBIAgent)
	if !ok {
		run.set(api.TelemetryEbpfUnsupported, "this machine's guest agent can't run OBI", now())
		return obiRetryUnsup, nil
	}
	prog, err := obiLocate()
	if err != nil {
		run.set(api.TelemetryEbpfUnsupported, err.Error(), now())
		return obiRetryUnsup, err
	}
	open := agentapi.OBIOpen{Version: obi.Version, SHA256: prog.SHA256, Size: prog.Size, Arch: prog.Arch}
	st, err := oa.OpenOBI(ctx, open, func() (io.ReadCloser, error) { return os.Open(prog.Path) })
	if err != nil {
		var un *host.OBIUnsupportedError
		var fl *host.OBIFailedError
		switch {
		case errors.As(err, &un):
			run.set(api.TelemetryEbpfUnsupported, un.Reason, now())
			return obiRetryUnsup, err
		case errors.As(err, &fl):
			run.set(api.TelemetryEbpfFailing, fl.Reason, now())
			return 0, err
		case errors.Is(err, host.ErrOBIUnsupported):
			run.set(api.TelemetryEbpfUnsupported, err.Error(), now())
			return obiRetryUnsup, err
		}
		run.set(api.TelemetryEbpfWaiting, "the machine's guest agent can't be reached: "+logintake.Label(err.Error(), 300), now())
		return 0, err
	}
	defer func() { _ = st.Close() }()
	stop := context.AfterFunc(ctx, func() { _ = st.Close() })
	defer stop()
	for {
		s, err := st.Next()
		if err != nil {
			if ctx.Err() != nil {
				return 0, nil
			}
			run.set(api.TelemetryEbpfWaiting, "the stream to the guest agent ended: "+logintake.Label(err.Error(), 200), now())
			return time.Second, err
		}
		run.mu.Lock()
		run.restarts = s.Restarts
		run.mu.Unlock()
		switch s.State {
		case agentapi.OBIRunning:
			run.set(api.TelemetryEbpfTracing, "", now())
		case agentapi.OBIStarting:
			run.set(api.TelemetryEbpfStarting, s.Reason, now())
		default:
			run.set(api.TelemetryEbpfFailing, s.Reason, now())
		}
	}
}

// status is the machine's `ebpf` part of the telemetry status.
func (m *obiMgr) status(env string, stored state.StoredSpec, name string) *api.TelemetryEbpf {
	set := ebpfSettingOf(stored, name)
	e := &api.TelemetryEbpf{Enabled: set.on, Source: set.source, State: api.TelemetryEbpfOff, Version: obi.Version}
	if !set.on {
		return e
	}
	telOn := m.tm.settingOf(stored, name).on
	k := logstore.Key{Env: env, Machine: name}
	m.mu.Lock()
	run := m.runs[k]
	m.mu.Unlock()
	e.State, e.Reason = api.TelemetryEbpfWaiting, "not followed yet"
	if !telOn {
		e.Reason = "telemetry is off for this machine: turn it on first"
	}
	if run == nil {
		return e
	}
	run.mu.Lock()
	defer run.mu.Unlock()
	e.State, e.Reason, e.Mode, e.Restarts = run.state, run.reason, run.mode, run.restarts
	if run.state == api.TelemetryEbpfTracing || run.state == api.TelemetryEbpfStarting {
		t := run.since
		e.Since = &t
	}
	return e
}

func (m *obiMgr) forget(k logstore.Key) {
	m.mu.Lock()
	f := m.vms[k]
	delete(m.vms, k)
	delete(m.runs, k)
	delete(m.ids, k)
	m.mu.Unlock()
	m.intake.Forget(obiintake.Key{Env: k.Env, Machine: k.Machine})
	if f != nil {
		f.cancel()
		select {
		case <-f.done:
		case <-time.After(10 * time.Second):
		}
	}
}

// stopAll ends every OBI the daemon started: the streams to the agents (which stop OBI in the machines), the helper's set, the listener.
func (m *obiMgr) stopAll() {
	m.mu.Lock()
	fs := make([]*telFollower, 0, len(m.vms))
	for _, f := range m.vms {
		fs = append(fs, f)
	}
	m.vms = map[logstore.Key]*telFollower{}
	active := m.synced
	m.synced = false
	m.mu.Unlock()
	for _, f := range fs {
		f.cancel()
	}
	for _, f := range fs {
		<-f.done
	}
	if m.ctl != nil && active {
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		_ = m.ctl.Stop(ctx)
		cancel()
	}
	_ = m.intake.Close()
}

// instance reads what the engine needs of an Incus instance for OBI: whether it is a virtual machine, and the PID of its init process.
func instanceOBIFacts(inst *iapi.InstanceFull) (vm bool, pid int64) {
	vm = inst.Type == string(iapi.InstanceTypeVM)
	if inst.State != nil && inst.StatusCode == iapi.Running {
		pid = inst.State.Pid
	}
	return vm, pid
}
