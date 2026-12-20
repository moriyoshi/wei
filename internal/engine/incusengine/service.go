package incusengine

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
	"sync"
	"time"

	iapi "github.com/lxc/incus/v7/shared/api"

	"github.com/moriyoshi/wei/api"
	agentapi "github.com/moriyoshi/wei/internal/agent/api"
	"github.com/moriyoshi/wei/internal/agent/host"
	"github.com/moriyoshi/wei/internal/catalog"
	"github.com/moriyoshi/wei/internal/engine"
	"github.com/moriyoshi/wei/internal/incus"
	"github.com/moriyoshi/wei/internal/machine"
)

// The service of a machine made from a box of the catalog that is one (docs/catalog.md; .agents/docs/design/catalogue-boxes.md):
//
//   - At `up`: the machine's record (machine.ServiceRecord) is made when the instance is created; the credentials volume is made, with
//     the password (the person's `password` option, else one made here from the system's random numbers), before the machine starts;
//     and when the guest is set up, the agent runs the box's `first_start` hook (a script of the box's own file system, which the
//     entry's build put in the image: the request names it and carries no text), whose output is the operation's, once per machine. An
//     agent that can't (no lifecycle/1) refuses the `up`, as the service would be a machine with a service that never starts.
//   - While the machine runs: one follower per machine holds a stream to the agent that says whether the service answers. What it says
//     is checked by the host package (a guest is not trusted) and rate-limited here; a change of state is shown in the machine's
//     `service` and written to the change log (kind `service`).
//
// No password is in the instance's configuration, a log line, the change log, the operation's output (the hook's output is cleaned
// of every value of the credentials, which the daemon holds, and the agent cleans it first), an error or an event.

var (
	svcReconcileEvery   = 3 * time.Second
	svcBackoffMin       = time.Second
	svcBackoffMax       = 30 * time.Second
	svcRetryUnsupported = 60 * time.Second
	svcFlapWindow       = time.Minute
	svcFlapMax          = 30
	svcFlapPause        = 2 * time.Minute
	svcCredentialsWait  = 90 * time.Second
	svcCredentialsPoll  = 300 * time.Millisecond
)

const (
	firstBootProvisioner = "first-start"
	// firstBootWait is how long the agent waits for the credentials to be in the machine.
	firstBootWait = 60
)

// serviceHostOf is the name the other machines of the environment reach a service machine by: its name in the hosts file of an isolated
// `peers` machine's neighbours, else the name Incus's own DNS gives it (<instance>.incus).
func serviceHostOf(spec api.MachineSpec, inst string) string {
	if spec.EffectiveIsolation() == api.IsolationPeers {
		return string(spec.Name)
	}
	return inst + ".incus"
}

// serviceRecordFor is the record of a machine that is about to be made, nil when its box is not a service of the catalog. The options
// have been checked by checkSpec; a refusal here is for a spec that did not come through it.
func (e *Engine) serviceRecordFor(spec api.MachineSpec, env, inst string) (*machine.ServiceRecord, error) {
	if !catalog.IsCatalogName(string(spec.Box)) {
		return nil, nil
	}
	ref, err := e.catalogRef(spec)
	if err != nil {
		return nil, err
	}
	en := ref.Entry
	if en.Service == nil {
		return nil, nil
	}
	opts, oerrs := en.ResolveParameters(spec.Parameters)
	if len(oerrs) > 0 {
		return nil, fmt.Errorf("parameters/%s: %s", oerrs[0].Key, oerrs[0].Reason)
	}
	if miss := en.MissingParameters(spec.Parameters); len(miss) > 0 {
		return nil, fmt.Errorf("parameters/%s: required: no answer is given, and this parameter has no default (%d required parameters have no answer)", miss[0].Name, len(miss))
	}
	host := serviceHostOf(spec, inst)
	w := catalog.Where{Machine: string(spec.Name), Environment: env, Host: host, Version: ref.Version}
	vol := en.CredentialsVolumeName(string(spec.Name))
	rec := &machine.ServiceRecord{
		Entry: en.Key(), Version: ref.Version, Volume: vol, Path: api.DefaultVolumePath(vol), Keys: en.CredentialKeys(), Host: host,
		Ports: append([]api.ServicePort{}, en.Service.Ports...), Connection: en.Connection(w, opts),
		Parameters: opts.Values, GivenPassword: opts.Password != "",
	}
	rec.TCP, rec.Exec, rec.Unit = en.ReadyCheck()
	if en.Lifecycle != nil && en.Lifecycle.Launcher != nil {
		rec.RestartTimeout = en.Lifecycle.Launcher.RestartTimeout
	}
	if len(en.Parameters) > 0 {
		pv := catalog.ParametersVolumeName(string(spec.Name))
		if !api.ValidName(pv) {
			return nil, fmt.Errorf("name: the parameters volume %s is not a volume name (a machine name of a box with parameters is at most 52 characters)", pv)
		}
		rec.ParametersVolume, rec.ParametersPath = pv, api.DefaultVolumePath(pv)
		for _, p := range en.Parameters {
			rec.ParameterKeys = append(rec.ParameterKeys, p.Name)
		}
	}
	return rec, nil
}

func serviceRecordOf(inst *iapi.InstanceFull) *machine.ServiceRecord {
	var r machine.ServiceRecord
	if inst == nil || !machine.Decode(inst.Config, machine.KeyService, &r) || r.Entry == "" {
		return nil
	}
	return &r
}

// ensureServiceCredentials makes the credentials volume of the machine, with the files of the entry. A password that is there is not
// replaced, except by the one the person gave before the machine's first boot.
func (m *mc) ensureServiceCredentials(ctx context.Context, spec api.MachineSpec, rec *machine.ServiceRecord) error {
	cr := m.e.o.Credentials
	if cr == nil {
		return errors.New("this daemon has no volume service, which a service of the catalog keeps its credentials in")
	}
	en, ok := m.e.catalogSet().Get(rec.Entry)
	if !ok || en.Service == nil {
		return fmt.Errorf("the catalog has no service %q any more (the machine was made from it)", rec.Entry)
	}
	opts, errs := en.ResolveParameters(spec.Parameters)
	if len(errs) > 0 {
		return fmt.Errorf("parameters/%s: %s", errs[0].Key, errs[0].Reason)
	}
	// What the Vagrantfile now says differs from what the machine has: a parameter whose `apply` is `refuse` refuses the whole request, naming
	// each of them, before anything is written; the others are applied below (the files follow the answers, the box's configure step runs once
	// the machine is up, and a `restart` parameter leaves the application waiting for a restart).
	changes := en.ParametersChanged(rec.Parameters, opts)
	if err := m.checkChanges(ctx, rec, changes); err != nil {
		return err
	}
	// The files follow the answers: the Vagrantfile's over what the record has (a required parameter that nobody answered keeps the record's).
	values := en.Answers(rec.Parameters)
	maps.Copy(values, opts.Values)
	opts.Values = values
	// A different fixed password for a service that was set up is refused too, not ignored: the volume holds the one it was set up with.
	if opts.Password != "" && rec.FirstBoot {
		if have := cr.CredentialValues(m.env, rec.Volume); len(have) == 1 && have[0] != opts.Password {
			return errors.New("parameters/password: the machine's service was set up with another password; this parameter is fixed when the machine is set up, " +
				"so destroy the machine and make it again (or take the password out of the Vagrantfile)")
		}
	}
	password := opts.Password
	if password == "" {
		var err error
		if password, err = catalog.GeneratePassword(); err != nil {
			return err
		}
	}
	files, err := en.Credentials(catalog.Where{Machine: m.name, Environment: m.env, Host: rec.Host, Version: rec.Version}, opts, password)
	if err != nil {
		return err
	}
	req := engine.CredentialsRequest{Environment: m.env, Machine: m.name, Volume: rec.Volume, Files: map[string][]byte{}}
	for k, v := range files {
		req.Files[k] = v
	}
	req.Replace = opts.Password != "" && !rec.FirstBoot
	changed, err := cr.EnsureCredentials(ctx, req)
	if err != nil {
		return fmt.Errorf("the credentials volume %s: %w", rec.Volume, err)
	}
	switch {
	case changed && rec.FirstBoot:
		m.step("The credentials volume %s was made again with a new password, but the service of this machine was set up with the old one: destroy the machine and make it again to match them", rec.Volume)
	case changed:
		m.step("The credentials of the service are in the volume %s (the password is in the file password, in the machine at %s)", rec.Volume, rec.Path)
	}
	// What the daemon holds of the password is not kept longer than this call needs.
	for k := range req.Files {
		clear(req.Files[k])
	}
	if err := m.ensureParameters(ctx, en, rec, opts.Values); err != nil {
		return err
	}
	return m.recordChanges(ctx, rec, opts.Values, changes)
}

// ensureParameters makes the machine's parameters volume, with one file for each parameter of the entry: the value the machine was set
// up with (the files follow the answers; with `apply: refuse` they are the same at every up). A script reads them from
// $WEI_PARAMETERS_DIR.
func (m *mc) ensureParameters(ctx context.Context, en *catalog.Entry, rec *machine.ServiceRecord, values map[string]string) error {
	if rec.ParametersVolume == "" || len(en.Parameters) == 0 {
		return nil
	}
	req := engine.ParametersRequest{Environment: m.env, Machine: m.name, Volume: rec.ParametersVolume, Files: map[string][]byte{}}
	for _, p := range en.Parameters {
		v, ok := values[p.Name]
		if !ok {
			continue // a required parameter that nobody answered (a machine from before it was declared)
		}
		req.Files[p.Name] = []byte(v)
	}
	if len(req.Files) == 0 {
		return nil
	}
	changed, err := m.e.o.Credentials.EnsureParameters(ctx, req)
	if err != nil {
		return fmt.Errorf("the parameters volume %s: %w", rec.ParametersVolume, err)
	}
	if changed {
		m.step("The parameters are in the volume %s (one file for each, in the machine at %s)", rec.ParametersVolume, rec.ParametersPath)
	}
	return nil
}

// serviceFirstBoot runs the box's configure hook (when it has one) and then its first_start hook in the machine, once, and waits for them. The
// output is the operation's. The configure hook runs first, with every answer as "changed", so that one piece of code puts the parameters into the
// application's files for the first start and for every change after it.
func (m *mc) serviceFirstBoot(ctx context.Context, rec *machine.ServiceRecord) error {
	if rec.FirstBoot {
		return nil
	}
	en, ok := m.e.catalogSet().Get(rec.Entry)
	if !ok || en.Service == nil {
		return fmt.Errorf("the catalog has no service %q any more (the machine was made from it)", rec.Entry)
	}
	hook, hasStart := en.Lifecycle.Hook(agentapi.HookFirstStart)
	cfgHook, hasCfg := en.Lifecycle.Hook(agentapi.HookConfigure)
	if !hasStart && !hasCfg {
		return m.markFirstBoot(ctx, rec)
	}
	sa, ok := m.e.o.Agents.Client(m.inst).(incus.LifecycleAgent)
	if !ok {
		return m.serviceTooOld(host.ErrLifecycleUnsupported)
	}
	cr := m.e.o.Credentials
	if cr == nil {
		return errors.New("this daemon has no volume service, which a service of the catalog keeps its credentials in")
	}
	// The files must be in the machine: the volume service pushes them to the agent as soon as the machine runs.
	path, paramsPath, err := m.waitProjected(ctx, rec, api.ChangeServiceFirstBoot)
	if err != nil {
		return err
	}
	// The names of the parameters, never a value: at the first start every one that has an answer is "changed".
	var changed []string
	for _, k := range rec.ParameterKeys {
		if _, ok := rec.Parameters[k]; ok {
			changed = append(changed, k)
		}
	}
	m.e.svcw.setPhase(m.inst, api.LifecyclePhaseFirstStart)
	defer m.e.svcw.setPhase(m.inst, api.LifecyclePhaseIdle)
	clean := m.credentialCleaner(ctx, rec)
	if hasCfg {
		m.step("Configuring the service for its first start (%s %s)", rec.Entry, rec.Version)
		done, err := m.runConfigure(ctx, sa, en, rec, cfgHook, path, paramsPath, changed)
		switch {
		case err != nil && errors.Is(err, host.ErrLifecycleUnsupported):
			return m.serviceTooOld(err)
		case err != nil:
			m.noteLifecycle(api.ChangeLifecycleConfigure, api.OutcomeFailed, changed)
			m.e.svcw.setLast(m.inst, cfgHook.Name, false, false, nil)
			return fmt.Errorf("the configure step of the service: %w", err)
		case done.Refused:
			m.noteLifecycle(api.ChangeLifecycleConfigure, api.OutcomeRefused, changed)
			m.e.svcw.setLast(m.inst, cfgHook.Name, false, true, done.Exit)
			return fmt.Errorf("the box refused to configure the service (the hook %s ended with status %d, which says nothing was changed): %s", cfgHook.Name, agentapi.HookRefused, clean(done.Error))
		case !done.OK:
			m.noteLifecycle(api.ChangeLifecycleConfigure, api.OutcomeFailed, changed)
			m.e.svcw.setLast(m.inst, cfgHook.Name, false, false, done.Exit)
			return fmt.Errorf("the configure step of the service failed: %s", clean(done.Error))
		}
		m.noteLifecycle(api.ChangeLifecycleConfigure, api.OutcomeOK, changed)
		m.e.svcw.setLast(m.inst, cfgHook.Name, true, false, done.Exit)
	}
	if !hasStart {
		return m.markFirstBoot(ctx, rec)
	}
	m.step("Running the first start of the service (%s %s)", rec.Entry, rec.Version)
	done, err := sa.RunHook(ctx, m.hookRequest(en, rec, hook, path, paramsPath, changed),
		func(line string) {
			if m.op != nil {
				m.op.Output(m.name, firstBootProvisioner, api.StreamStdout, []byte(clean(line)+"\n"))
			}
		})
	if err != nil {
		if errors.Is(err, host.ErrLifecycleUnsupported) {
			return m.serviceTooOld(err)
		}
		m.noteService(api.ChangeServiceFirstBoot, api.OutcomeFailed, "")
		m.e.svcw.setLast(m.inst, hook.Name, false, false, nil)
		return fmt.Errorf("the first start of the service: %w", err)
	}
	if done.Refused {
		m.noteService(api.ChangeServiceFirstBoot, api.OutcomeRefused, "")
		m.e.svcw.setLast(m.inst, hook.Name, false, true, done.Exit)
		return fmt.Errorf("the box refused to set the service up (the hook %s ended with status %d, which says nothing was changed): %s", hook.Name, agentapi.HookRefused, clean(done.Error))
	}
	if !done.OK {
		m.noteService(api.ChangeServiceFirstBoot, api.OutcomeFailed, "")
		m.e.svcw.setLast(m.inst, hook.Name, false, false, done.Exit)
		return fmt.Errorf("the first start of the service failed: %s", clean(done.Error))
	}
	if len(done.Files) > 0 {
		// What the hook made for the credentials volume (the host took only the names that the entry listed).
		files := map[string][]byte{}
		for k, v := range done.Files {
			files[k] = []byte(v)
		}
		if err := cr.PublishCredentials(ctx, m.env, rec.Volume, files); err != nil {
			m.noteService(api.ChangeServiceFirstBoot, api.OutcomeFailed, "")
			return fmt.Errorf("the first start's files could not be put into the credentials volume %s: %w", rec.Volume, err)
		}
		m.step("The first start made %s for the volume %s", strings.Join(en.PublishedKeys(), ", "), rec.Volume)
	}
	if !done.Skipped {
		m.noteService(api.ChangeServiceFirstBoot, api.OutcomeOK, "")
		m.e.svcw.setLast(m.inst, hook.Name, true, false, done.Exit)
	}
	m.pendingNow = m.e.svcw.setPending(m.inst, en, done.Pending, "daemon")
	return m.markFirstBoot(ctx, rec)
}

func (m *mc) markFirstBoot(ctx context.Context, rec *machine.ServiceRecord) error {
	r := *rec
	r.FirstBoot = true
	if err := m.setKeys(ctx, map[string]string{machine.KeyService: machine.Encode(r)}); err != nil {
		return err
	}
	*rec = r
	return nil
}

func (m *mc) serviceTooOld(err error) error {
	return fmt.Errorf("the guest agent in this machine is older than the services of the catalog need (it has no lifecycle/1), so its service can't be set up: "+
		"update it with `agent update` and try `up` again (or turn on agent_auto_update): %w", err)
}

// credentialCleaner returns a function that takes every value of the machine's credentials out of a line of text. The values are
// read from the volume service only through what this call made (the password is never kept by the engine); a line of the first boot's
// output that holds one is cleaned before it is shown.
func (m *mc) credentialCleaner(ctx context.Context, rec *machine.ServiceRecord) func(string) string {
	secrets := m.e.o.Credentials.CredentialValues(m.env, rec.Volume)
	return func(s string) string {
		for _, sec := range secrets {
			if len(sec) >= 8 {
				s = strings.ReplaceAll(s, sec, api.RedactedValue)
			}
		}
		return s
	}
}

func (m *mc) noteService(action, outcome, detail string) {
	if m.e.o.Changes == nil {
		return
	}
	m.e.o.Changes.Add(api.ChangeEntry{Environment: m.env, Kind: api.ChangeService, Action: action, Subject: m.name, Machines: []string{m.name},
		By: api.ByDaemon, Outcome: outcome, Detail: detail, Operation: m.opID()})
}

func (m *mc) opID() string {
	if m.op == nil {
		return ""
	}
	return m.op.ID()
}

// ---------------------------------------------------------------- the follower

type svcFollower struct {
	cancel context.CancelFunc
	done   chan struct{}
}

type svcState struct {
	watching bool
	known    bool
	rep      agentapi.LifecycleReport
	// applyOK: the agent can restart the application and say what is pending (lifecycle-apply/1), as the watch's open found out.
	applyOK bool
	// pending are the parameters (declared as `restart`) that wait for a restart, as the agent last said; phase is what the daemon is doing
	// for the application now; last is the last hook it ran.
	pending []string
	phase   string
	last    *api.LifecycleLast
}

func (s *svcState) phaseOrIdle() string {
	if s.phase == "" {
		return api.LifecyclePhaseIdle
	}
	return s.phase
}

type serviceMgr struct {
	e     *Engine
	mu    sync.Mutex
	fol   map[string]*svcFollower
	state map[string]*svcState
}

func newServiceMgr(e *Engine) *serviceMgr {
	return &serviceMgr{e: e, fol: map[string]*svcFollower{}, state: map[string]*svcState{}}
}

func (s *serviceMgr) loop() {
	t := time.NewTicker(svcReconcileEvery)
	defer t.Stop()
	for {
		s.reconcile()
		select {
		case <-s.e.ctx.Done():
			s.stopAll()
			return
		case <-t.C:
		}
	}
}

func (s *serviceMgr) stopAll() {
	s.mu.Lock()
	fs := make([]*svcFollower, 0, len(s.fol))
	for _, f := range s.fol {
		fs = append(fs, f)
	}
	s.fol = map[string]*svcFollower{}
	s.mu.Unlock()
	for _, f := range fs {
		f.cancel()
	}
	for _, f := range fs {
		<-f.done
	}
}

// candidates are the instances to follow: running, set up, not Windows, with a service record.
func (s *serviceMgr) candidates() map[string]bool {
	e := s.e
	e.mu.Lock()
	defer e.mu.Unlock()
	out := map[string]bool{}
	for name, inst := range e.cache {
		if _, _, ok := machine.Identity(inst.Config, name); !ok || inst.Config[machine.KeyCreating] != "" || inst.StatusCode != iapi.Running {
			continue
		}
		if agentapi.GuestOSOfConfig(inst.ExpandedConfig) == agentapi.OSWindows || inst.Config[machine.KeyService] == "" {
			continue
		}
		var g machine.GuestRecord
		if machine.Decode(inst.Config, machine.KeyGuest, &g) {
			out[name] = true
		}
	}
	return out
}

func (s *serviceMgr) reconcile() {
	want := s.candidates()
	var gone []string
	s.mu.Lock()
	for name, f := range s.fol {
		if !want[name] {
			f.cancel()
			delete(s.fol, name)
			gone = append(gone, name)
		}
	}
	for name := range want {
		if _, have := s.fol[name]; have {
			continue
		}
		ctx, cancel := context.WithCancel(s.e.ctx)
		f := &svcFollower{cancel: cancel, done: make(chan struct{})}
		s.fol[name] = f
		s.e.wg.Add(1)
		go func() {
			defer s.e.wg.Done()
			defer close(f.done)
			s.follow(ctx, name)
		}()
	}
	s.mu.Unlock()
	for _, name := range gone {
		s.forget(name)
	}
}

// forget drops what is known of a machine that does not run (its state is "unknown" until it runs and says).
func (s *serviceMgr) forget(inst string) {
	s.mu.Lock()
	_, had := s.state[inst]
	delete(s.state, inst)
	s.mu.Unlock()
	if had {
		s.e.publishInstance(inst)
	}
}

func (s *serviceMgr) setWatching(inst string, v bool) {
	s.mu.Lock()
	st := s.state[inst]
	if st == nil {
		st = &svcState{}
		s.state[inst] = st
	}
	old := st.watching
	st.watching = v
	s.mu.Unlock()
	if old != v {
		s.e.publishInstance(inst)
	}
}

func (s *serviceMgr) follow(ctx context.Context, inst string) {
	defer s.setWatching(inst, false)
	backoff := svcBackoffMin
	for ctx.Err() == nil {
		wait, err := s.session(ctx, inst)
		if ctx.Err() != nil {
			return
		}
		if err != nil {
			s.e.log.Debug("watching a machine's service", "instance", inst, "error", err)
		}
		if wait > 0 {
			backoff = svcBackoffMin
		} else {
			wait = backoff
			backoff = min(backoff*2, svcBackoffMax)
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(wait):
		}
	}
}

func (s *serviceMgr) session(ctx context.Context, inst string) (time.Duration, error) {
	e := s.e
	env, name, ok := e.identityOf(inst)
	if !ok {
		return time.Second, nil
	}
	if lv := e.Leaving(env, name); lv != engine.NotLeaving {
		s.setWatching(inst, false)
		return time.Second, nil
	}
	i := e.instanceFor(env, name)
	rec := serviceRecordOf(i)
	if rec == nil {
		return time.Second, nil
	}
	sa, ok := e.o.Agents.Client(inst).(incus.LifecycleAgent)
	if !ok {
		s.setWatching(inst, false)
		return svcRetryUnsupported, nil
	}
	ready := agentapi.LifecycleReady{TCP: rec.TCP, Exec: rec.Exec, Unit: rec.Unit, CredentialsDir: rec.Path}
	applyOK, aerr := sa.LifecycleApply(ctx)
	if aerr == nil && applyOK && rec.Unit != "" && rec.ParametersPath != "" {
		if en, ok := e.catalogSet().Get(rec.Entry); ok {
			if names := en.RestartParameters(); len(names) > 0 {
				ready.Restart, ready.ParametersDir = names, rec.ParametersPath
			}
		}
	}
	s.setApplyOK(inst, aerr == nil && applyOK)
	st, err := sa.OpenLifecycleWatch(ctx, ready)
	if err != nil {
		s.setWatching(inst, false)
		if errors.Is(err, host.ErrLifecycleUnsupported) {
			return svcRetryUnsupported, err
		}
		return 0, err
	}
	defer func() { _ = st.Close() }()
	stop := context.AfterFunc(ctx, func() { _ = st.Close() })
	defer stop()
	return s.pump(ctx, inst, env, name, st)
}

func (s *serviceMgr) pump(ctx context.Context, inst, env, name string, st host.LifecycleStream) (time.Duration, error) {
	var window []time.Time
	for {
		rep, err := st.Next()
		if err != nil {
			s.setWatching(inst, false)
			if ctx.Err() != nil {
				return 0, nil
			}
			if errors.Is(err, host.ErrLifecycleUnsupported) {
				return svcRetryUnsupported, err
			}
			return 0, err
		}
		now := time.Now()
		window = append(window, now)
		for len(window) > 0 && now.Sub(window[0]) > svcFlapWindow {
			window = window[1:]
		}
		if len(window) > svcFlapMax {
			s.e.log.Warn("a machine says the state of its service too often; not listening for a while", "instance", inst, "lines", len(window))
			s.setWatching(inst, false)
			return svcFlapPause, errors.New("the guest sent its service state too often")
		}
		s.apply(inst, env, name, rep)
	}
}

// apply takes a state the guest said (already checked) and publishes and logs what changed.
func (s *serviceMgr) apply(inst, env, name string, rep agentapi.LifecycleReport) {
	s.mu.Lock()
	st := s.state[inst]
	if st == nil {
		st = &svcState{}
		s.state[inst] = st
	}
	was, had := st.rep, st.known
	changedView := !st.watching || !had || !was.Same(rep)
	st.watching, st.known, st.rep = true, true, rep
	s.mu.Unlock()
	if rec := serviceRecordOf(s.e.instanceFor(env, name)); rec != nil {
		if en, ok := s.e.catalogSet().Get(rec.Entry); ok {
			s.setPending(inst, en, rep.Pending, "machine:"+name)
		}
	}
	if had && was.State != rep.State && s.e.o.Changes != nil {
		detail := rep.State
		if st := s.get(inst); st != nil && st.phase != "" && st.phase != api.LifecyclePhaseIdle {
			detail = rep.State + " (" + st.phase + ")" // a restart is not a page of incidents
		}
		var action string
		outcome := api.OutcomeOK
		switch {
		case rep.State == agentapi.LifecycleStateReady:
			action = api.ChangeServiceReady
		case rep.State == agentapi.LifecycleStateFailed:
			action, outcome = api.ChangeServiceFailed, api.OutcomeFailed
		case was.State == agentapi.LifecycleStateReady:
			action = api.ChangeServiceNotReady
		}
		if action != "" {
			// The detail is the state alone; none of the guest's own text goes into the log.
			s.e.o.Changes.Add(api.ChangeEntry{Environment: env, Kind: api.ChangeService, Action: action, Subject: name, Machines: []string{name},
				By: "machine:" + name, Outcome: outcome, Detail: detail})
		}
	}
	if changedView {
		s.e.publishInstance(inst)
	}
}

// serviceView is the `service` of a machine made from a box of the catalog that is a service.
func (e *Engine) serviceView(inst *iapi.InstanceFull) *api.ServiceStatus {
	rec := serviceRecordOf(inst)
	if rec == nil {
		return nil
	}
	v := &api.ServiceStatus{Entry: rec.Entry, Version: rec.Version, State: api.ServiceUnknown, Ports: append([]api.ServicePort{}, rec.Ports...),
		Connection: rec.Connection, Credentials: &api.ServiceCredentials{Volume: rec.Volume, Path: rec.Path, Keys: append([]string{}, rec.Keys...)}}
	if en, ok := e.catalogSet().Get(rec.Entry); ok && en.Service != nil {
		v.Credentials.Keys = append(v.Credentials.Keys, en.PublishedKeys()...) // what the first boot made for the volume
	}
	if inst.StatusCode != iapi.Running {
		v.Detail = "the machine is not running"
		return v
	}
	st := e.svcw.get(inst.Name)
	switch {
	case st == nil || !st.watching && !st.known:
		v.Detail = "the agent has not said yet"
		if agentapi.GuestOSOfConfig(inst.ExpandedConfig) == agentapi.OSWindows {
			v.Detail = "a Windows machine has no service of the catalog"
		}
	case !st.watching:
		v.Detail = "the agent stopped telling the daemon; the last state it said is not shown"
	default:
		v.Watching = true
		v.State, v.Detail = api.ServiceState(st.rep.State), st.rep.Detail
	}
	return v
}

func (s *serviceMgr) get(inst string) *svcState {
	if s == nil {
		return nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if st := s.state[inst]; st != nil {
		c := *st
		return &c
	}
	return nil
}

// setApplyOK notes whether the machine's agent has lifecycle-apply/1.
func (s *serviceMgr) setApplyOK(inst string, v bool) {
	s.mu.Lock()
	st := s.state[inst]
	if st == nil {
		st = &svcState{}
		s.state[inst] = st
	}
	old := st.applyOK
	st.applyOK = v
	s.mu.Unlock()
	if old != v {
		s.e.publishInstance(inst)
	}
}

// setPhase says what the daemon is doing for the machine's application; the machine's view and the page follow.
func (s *serviceMgr) setPhase(inst, phase string) {
	if s == nil {
		return
	}
	s.mu.Lock()
	st := s.state[inst]
	if st == nil {
		st = &svcState{}
		s.state[inst] = st
	}
	old := st.phase
	st.phase = phase
	s.mu.Unlock()
	if old != phase {
		s.e.publishInstance(inst)
	}
}

// setLast keeps the result of the last hook the daemon ran for the machine: its name and how it ended, never its text.
func (s *serviceMgr) setLast(inst, hook string, ok, refused bool, exit *int) {
	s.mu.Lock()
	st := s.state[inst]
	if st == nil {
		st = &svcState{}
		s.state[inst] = st
	}
	l := &api.LifecycleLast{Hook: hook, OK: ok, Refused: refused, At: time.Now().UTC()}
	if exit != nil {
		x := *exit
		l.Exit = &x
	}
	st.last = l
	s.mu.Unlock()
	s.e.publishInstance(inst)
}

// setPending takes the names the agent says wait for a restart, keeps the ones the box declared as `restart` (a name it did not declare is the
// guest's invention and is dropped), publishes a change and writes it to the change log. It returns the names kept; never nil, so that a
// caller can tell "none" from "not said".
func (s *serviceMgr) setPending(inst string, en *catalog.Entry, said []string, by string) []string {
	keep := []string{}
	if en != nil {
		for _, n := range said {
			if p := en.Param(n); p != nil && p.Apply == api.ParameterApplyRestart && !slices.Contains(keep, n) {
				keep = append(keep, n)
			}
		}
	}
	s.mu.Lock()
	st := s.state[inst]
	if st == nil {
		st = &svcState{}
		s.state[inst] = st
	}
	old := st.pending
	st.pending = keep
	s.mu.Unlock()
	if slices.Equal(old, keep) {
		return keep
	}
	if env, name, ok := s.e.identityOf(inst); ok && s.e.o.Changes != nil {
		action, detail := api.ChangeLifecyclePending, strings.Join(keep, ", ")
		if len(keep) == 0 {
			action, detail = api.ChangeLifecycleSettled, strings.Join(old, ", ")
		}
		s.e.o.Changes.Add(api.ChangeEntry{Environment: env, Kind: api.ChangeLifecycle, Action: action, Subject: name, Machines: []string{name},
			By: by, Outcome: api.OutcomeOK, Detail: detail})
	}
	s.e.publishInstance(inst)
	return keep
}
