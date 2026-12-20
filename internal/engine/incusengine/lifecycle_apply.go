package incusengine

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"
	"sort"
	"strings"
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

// What happens to a machine's application when an answer of its box's parameters changes, and the restart (box-lifecycle.md, phase 2):
//
//   - `up` writes the new answers into the machine's parameters volume and its record, and remembers the names that need the box's configure
//     hook (rec.PendingConfigure); once the machine runs and the volume is in it, the hook runs once for all of them ($WEI_CHANGED), and the
//     agent says which parameters now wait for a restart. The application is never restarted unasked: `restart_app` asks, and so does a
//     person with POST :restart-app. The one exception is a machine that was halted and that this `up` started.
//   - What waits for a restart is decided by the agent, from the parameter files and the launcher's start; the daemon keeps the names (a
//     name the box did not declare as `restart` is dropped) and shows them in Machine.lifecycle.

// applyUnavailable says why a change that needs the guest agent (a `configure` or `restart` parameter) can't be applied to the machine now,
// "" when it can or when that can't be known yet (the machine does not run: its agent is brought up to date when it starts).
func (m *mc) applyUnavailable(ctx context.Context) string {
	inst := m.e.instanceFor(m.env, m.name)
	if inst == nil {
		return ""
	}
	if agentapi.GuestOSOfConfig(inst.ExpandedConfig) == agentapi.OSWindows {
		return "a Windows machine has no hooks, so an answer whose `apply` is configure or restart can't be applied to it: destroy the machine and make it again"
	}
	if inst.StatusCode != iapi.Running {
		return ""
	}
	tooOld := "the guest agent in this machine is older than this change needs (it has no lifecycle-apply/1): update it with `agent update` and run `up` again; nothing was changed"
	sa, ok := m.e.o.Agents.Client(m.inst).(incus.LifecycleAgent)
	if !ok {
		return tooOld
	}
	cctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	have, err := sa.LifecycleApply(cctx)
	if err == nil {
		m.e.svcw.setApplyOK(m.inst, have) // what the watch found when it opened may be old: an agent can be replaced
	}
	switch {
	case errors.Is(err, host.ErrLifecycleUnsupported):
		return tooOld
	case err != nil:
		return "the machine's guest agent did not answer (" + err.Error() + "), so the change can't be applied now; nothing was changed"
	case !have:
		return tooOld
	}
	return ""
}

// checkChanges refuses a change that the box does not allow, before anything is written: a `refuse` parameter that differs (naming it and both
// values: they are not secrets), and a `configure` or `restart` one that the machine's agent can't apply. All of them are named at once.
func (m *mc) checkChanges(ctx context.Context, rec *machine.ServiceRecord, changes []catalog.ParameterChange) error {
	var why []string
	var needAgent []string
	for _, c := range changes {
		switch c.Apply {
		case api.ParameterApplyNone:
		case api.ParameterApplyConfigure, api.ParameterApplyRestart:
			needAgent = append(needAgent, c.Name)
		default:
			why = append(why, "parameters/"+c.Name+": "+catalog.ParameterChangeReason(c.Before, c.After))
		}
	}
	// A machine whose first start has not finished takes its answers at the first start, so no agent is asked now.
	if len(needAgent) > 0 && rec.FirstBoot {
		if reason := m.applyUnavailable(ctx); reason != "" {
			for _, n := range needAgent {
				why = append(why, "parameters/"+n+": "+reason)
			}
		}
	}
	if len(why) > 0 {
		return errors.New(strings.Join(why, "; "))
	}
	return nil
}

// recordChanges keeps the new answers in the machine's record and the names that need the box's configure hook. The hook runs after the machine
// is up (serviceConfigure); until it has, the names stay in the record, so that a hook that failed or a halted machine is not forgotten.
func (m *mc) recordChanges(ctx context.Context, rec *machine.ServiceRecord, values map[string]string, changes []catalog.ParameterChange) error {
	if len(changes) == 0 {
		return nil
	}
	m.prevParams = maps.Clone(rec.Parameters)
	if m.prevParams == nil {
		m.prevParams = map[string]string{}
	}
	r := *rec
	r.Parameters = maps.Clone(values)
	delete(r.Parameters, api.ParameterPassword)
	var names []string
	for _, c := range changes {
		names = append(names, c.Name)
		if rec.FirstBoot && catalog.NeedsConfigure(c.Apply) && !slices.Contains(r.PendingConfigure, c.Name) {
			r.PendingConfigure = append(slices.Clone(r.PendingConfigure), c.Name)
		}
	}
	sort.Strings(r.PendingConfigure)
	if err := m.setKeys(ctx, map[string]string{machine.KeyService: machine.Encode(r)}); err != nil {
		return err
	}
	*rec = r
	m.step("The answers of %s changed (the files in the machine's parameters volume follow them)", strings.Join(names, ", "))
	return nil
}

// waitProjected waits until the machine holds the files of its credentials and parameters volumes, and returns where they are in it.
func (m *mc) waitProjected(ctx context.Context, rec *machine.ServiceRecord, action string) (path, paramsPath string, err error) {
	cr := m.e.o.Credentials
	if cr == nil {
		return "", "", errors.New("this daemon has no volume service, which a service of the catalog keeps its credentials in")
	}
	m.step("Waiting for the credentials and parameters to reach the machine")
	deadline := time.Now().Add(svcCredentialsWait)
	path, paramsPath = rec.Path, rec.ParametersPath
	for _, v := range []struct {
		name string
		keys []string
		at   *string
		what string
	}{{rec.Volume, rec.Keys, &path, "credentials"}, {rec.ParametersVolume, rec.ParameterKeys, &paramsPath, "parameters"}} {
		if v.name == "" {
			continue
		}
		for {
			okp, why, p := cr.CredentialsProjected(ctx, m.env, m.name, v.name, v.keys)
			if p != "" {
				*v.at = p
			}
			if okp {
				break
			}
			if time.Now().After(deadline) {
				m.noteService(action, api.OutcomeFailed, "the "+v.what+" did not reach the machine")
				return "", "", fmt.Errorf("the %s volume %s did not reach the machine in %s: %s", v.what, v.name, svcCredentialsWait, why)
			}
			if !m.sleep(ctx, svcCredentialsPoll) {
				return "", "", context.Cause(ctx)
			}
		}
	}
	return path, paramsPath, nil
}

// hookRequest is the request for a hook of the entry: names and numbers, never a script or a value.
func (m *mc) hookRequest(en *catalog.Entry, rec *machine.ServiceRecord, hook catalog.Hook, path, paramsPath string, changed []string) agentapi.LifecycleHook {
	h := agentapi.LifecycleHook{Name: hook.Name, Script: hook.Script, CredentialsDir: path, Keys: rec.Keys, ParametersDir: paramsPath, ParameterKeys: rec.ParameterKeys,
		WaitSeconds: firstBootWait, SecretKeys: en.SecretCredentialKeys(), TimeoutSeconds: hook.HookTimeout(), Changed: changed, Version: rec.Version,
		Unit: rec.Unit, Restart: en.RestartParameters()}
	if hook.Name == agentapi.HookFirstStart {
		h.Publish = en.PublishedKeys()
	}
	if paramsPath == "" {
		h.Restart = nil
	}
	return h
}

// runConfigure runs the entry's configure hook once for these names and returns how it ended. The output is the operation's.
func (m *mc) runConfigure(ctx context.Context, sa incus.LifecycleAgent, en *catalog.Entry, rec *machine.ServiceRecord, hook catalog.Hook, path, paramsPath string, changed []string) (agentapi.LifecycleDone, error) {
	clean := m.credentialCleaner(ctx, rec)
	return sa.RunHook(ctx, m.hookRequest(en, rec, hook, path, paramsPath, changed), func(line string) {
		if m.op != nil {
			m.op.Output(m.name, "configure", api.StreamStdout, []byte(clean(line)+"\n"))
		}
	})
}

// serviceConfigure applies the answers that changed on a machine that was set up: it waits for the new files to be in the machine, runs the box's
// configure hook (or, when the box has none, tells the agent the files are in place), and keeps the names that now wait for a restart. A hook
// that refuses (exit status 3: nothing was changed) puts the old answers back; one that fails leaves the new ones, and says so.
func (m *mc) serviceConfigure(ctx context.Context, rec *machine.ServiceRecord) error {
	if !rec.FirstBoot || len(rec.PendingConfigure) == 0 {
		return nil
	}
	en, ok := m.e.catalogSet().Get(rec.Entry)
	if !ok || en.Service == nil {
		return fmt.Errorf("the catalog has no service %q any more (the machine was made from it)", rec.Entry)
	}
	names := slices.Clone(rec.PendingConfigure)
	hook, hasHook := en.Lifecycle.Hook(agentapi.HookConfigure)
	restart := en.RestartParameters()
	if !hasHook && len(restart) == 0 {
		return m.clearPendingConfigure(ctx, rec)
	}
	sa, ok := m.e.o.Agents.Client(m.inst).(incus.LifecycleAgent)
	if !ok {
		return m.serviceTooOld(host.ErrLifecycleUnsupported)
	}
	path, paramsPath, err := m.waitProjected(ctx, rec, api.ChangeLifecycleConfigure)
	if err != nil {
		return err
	}
	m.e.svcw.setPhase(m.inst, api.LifecyclePhaseConfiguring)
	defer m.e.svcw.setPhase(m.inst, api.LifecyclePhaseIdle)
	var done agentapi.LifecycleDone
	if hasHook {
		m.step("Running the configure step of the service for: %s", strings.Join(names, ", "))
		done, err = m.runConfigure(ctx, sa, en, rec, hook, path, paramsPath, names)
	} else {
		m.step("The parameters are in place for the next start of the application: %s", strings.Join(names, ", "))
		done, err = sa.RecordParameters(ctx, agentapi.LifecycleRestart{Unit: rec.Unit, Restart: restart, ParametersDir: paramsPath})
	}
	clean := m.credentialCleaner(ctx, rec)
	if err != nil {
		if errors.Is(err, host.ErrLifecycleUnsupported) {
			return m.serviceTooOld(err)
		}
		m.noteLifecycle(api.ChangeLifecycleConfigure, api.OutcomeFailed, names)
		m.e.svcw.setLast(m.inst, hook.Name, false, false, nil)
		return fmt.Errorf("the answers of %s are saved and the application is not configured (%s): run `up` again, or change the answer: %w", strings.Join(names, ", "), "the configure step could not run", err)
	}
	switch {
	case done.Refused:
		m.noteLifecycle(api.ChangeLifecycleConfigure, api.OutcomeRefused, names)
		m.e.svcw.setLast(m.inst, hook.Name, false, true, done.Exit)
		reverted := m.revertParameters(ctx, en, rec, names)
		return fmt.Errorf("parameters/%s: the box refused the change (the hook %s ended with status %d, which says nothing was changed)%s: %s",
			names[0], hook.Name, agentapi.HookRefused, reverted, clean(done.Error))
	case !done.OK:
		m.noteLifecycle(api.ChangeLifecycleConfigure, api.OutcomeFailed, names)
		m.e.svcw.setLast(m.inst, hook.Name, false, false, done.Exit)
		return fmt.Errorf("the answers of %s are saved and the application is not configured: the configure step failed (%s): run `up` again, or change the answer", strings.Join(names, ", "), clean(done.Error))
	}
	m.noteLifecycle(api.ChangeLifecycleConfigure, api.OutcomeOK, names)
	m.e.svcw.setLast(m.inst, hook.Name, true, false, done.Exit)
	m.prevParams = nil
	pending := m.e.svcw.setPending(m.inst, en, done.Pending, "daemon")
	m.pendingNow = pending
	if len(pending) > 0 {
		m.step("The application needs a restart for: %s", strings.Join(pending, ", "))
	}
	return m.clearPendingConfigure(ctx, rec)
}

func (m *mc) clearPendingConfigure(ctx context.Context, rec *machine.ServiceRecord) error {
	r := *rec
	r.PendingConfigure = nil
	if err := m.setKeys(ctx, map[string]string{machine.KeyService: machine.Encode(r)}); err != nil {
		return err
	}
	*rec = r
	return nil
}

// revertParameters puts the answers this `up` replaced back, after a refusal by the box: the record, and the files of the parameters volume. It
// says in a few words what it did, for the error. Nothing is reverted for names that an earlier `up` changed (the old answers are not kept).
func (m *mc) revertParameters(ctx context.Context, en *catalog.Entry, rec *machine.ServiceRecord, names []string) string {
	if m.prevParams == nil {
		return "; the old answers are not known, so the new ones stay in the files"
	}
	r := *rec
	r.Parameters = maps.Clone(m.prevParams)
	r.PendingConfigure = nil
	if err := m.setKeys(ctx, map[string]string{machine.KeyService: machine.Encode(r)}); err != nil {
		return "; the old answers could not be put back (" + err.Error() + ")"
	}
	*rec = r
	if err := m.ensureParameters(ctx, en, rec, en.Answers(rec.Parameters)); err != nil {
		return "; the old answers are in the record and could not be put back into the files (" + err.Error() + ")"
	}
	m.prevParams = nil
	return "; the old answers are back"
}

// serviceRestartAfterApply restarts the application when something waits for it and somebody asked: `restart_app`, or a machine that this `up`
// started (the person's act is the `up`; the application has been running for seconds). Nothing else ever restarts it.
func (m *mc) serviceRestartAfterApply(ctx context.Context, rec *machine.ServiceRecord) error {
	if !rec.FirstBoot || (!m.restartApp && !m.startedHere) {
		return nil
	}
	pending := m.pendingNow
	if m.pendingNow == nil {
		if st := m.e.svcw.get(m.inst); st != nil {
			pending = st.pending
		}
	}
	if len(pending) == 0 {
		return nil
	}
	en, ok := m.e.catalogSet().Get(rec.Entry)
	if !ok || en.Service == nil {
		return nil
	}
	if m.startedHere && !m.restartApp {
		m.step("The machine was started with new answers: restarting the application for %s", strings.Join(pending, ", "))
	}
	return m.restartApplication(ctx, en, rec)
}

// restartApplication restarts the launcher in the machine and waits until the application answers, as the operation `app_restart` and the end of
// an `up` with restart_app do. A restart that fails is not rolled back: the application may be down, the answers stay, and the error says so.
func (m *mc) restartApplication(ctx context.Context, en *catalog.Entry, rec *machine.ServiceRecord) error {
	if rec.Unit == "" {
		return errors.New("this machine's box does not say how its application is launched, so it can't be restarted")
	}
	sa, ok := m.e.o.Agents.Client(m.inst).(incus.LifecycleAgent)
	if !ok {
		return m.serviceTooOld(host.ErrLifecycleUnsupported)
	}
	timeout := rec.RestartTimeout
	if timeout <= 0 {
		timeout = 300
	}
	m.e.svcw.setPhase(m.inst, api.LifecyclePhaseRestarting)
	defer m.e.svcw.setPhase(m.inst, api.LifecyclePhaseIdle)
	m.step("Restarting the application (%s); it may be unavailable for up to %d seconds", rec.Unit, timeout)
	clean := m.credentialCleaner(ctx, rec)
	req := agentapi.LifecycleRestart{Unit: rec.Unit, TimeoutSeconds: timeout,
		Ready: agentapi.LifecycleReady{TCP: rec.TCP, Exec: rec.Exec, Unit: rec.Unit, CredentialsDir: rec.Path}}
	if rec.ParametersPath != "" {
		req.Restart, req.ParametersDir = en.RestartParameters(), rec.ParametersPath
	}
	done, err := sa.RestartApp(ctx, req, func(line string) {
		if m.op != nil {
			m.op.Output(m.name, "restart", api.StreamStdout, []byte(clean(line)+"\n"))
		}
	})
	if err != nil {
		if errors.Is(err, host.ErrLifecycleUnsupported) {
			return m.serviceTooOld(err)
		}
		m.noteLifecycle(api.ChangeLifecycleRestart, api.OutcomeFailed, nil)
		return fmt.Errorf("the restart of the application did not finish: %w", err)
	}
	if !done.OK {
		m.noteLifecycle(api.ChangeLifecycleRestart, api.OutcomeFailed, nil)
		m.e.svcw.setPending(m.inst, en, done.Pending, "daemon")
		return fmt.Errorf("the application did not come back: %s (nothing was rolled back: change the answer back and run `up`, or restore a snapshot)", clean(done.Error))
	}
	m.noteLifecycle(api.ChangeLifecycleRestart, api.OutcomeOK, nil)
	m.e.svcw.setPending(m.inst, en, done.Pending, "daemon")
	m.pendingNow = done.Pending
	if m.pendingNow == nil {
		m.pendingNow = []string{}
	}
	m.step("The application answers again")
	return nil
}

// noteLifecycle writes a line of the change log, kind lifecycle: an action, its outcome and the names of the parameters it concerns. Never a
// value and never the text of a hook.
func (m *mc) noteLifecycle(action, outcome string, names []string) {
	if m.e.o.Changes == nil {
		return
	}
	m.e.o.Changes.Add(api.ChangeEntry{Environment: m.env, Kind: api.ChangeLifecycle, Action: action, Subject: m.name, Machines: []string{m.name},
		By: api.ByDaemon, Outcome: outcome, Detail: strings.Join(names, ", "), Operation: m.opID()})
}

// RestartApp implements engine.Engine: POST .../:restart-app.
func (e *Engine) RestartApp(ctx context.Context, env, name string, req api.RestartAppRequest) (api.Operation, error) {
	mv, err := e.machineRef(env, name)
	if err != nil {
		return api.Operation{}, err
	}
	refuse := func(format string, args ...any) error {
		msg := fmt.Sprintf(format, args...)
		return &engine.Error{Kind: engine.KindConflict, Message: msg, Fields: api.FieldErrors{{Pointer: "/machine/lifecycle/launcher", Reason: msg}}}
	}
	inst := e.instanceFor(env, name)
	rec := serviceRecordOf(inst)
	switch {
	case rec == nil || rec.Unit == "":
		return api.Operation{}, refuse("machine %q has no application that its box launches, so there is nothing to restart", name)
	case mv.State != api.StateRunning:
		return api.Operation{}, refuse("machine %q is not running", name)
	case agentapi.GuestOSOfConfig(inst.ExpandedConfig) == agentapi.OSWindows:
		return api.Operation{}, refuse("machine %q is a Windows machine, which has no application launcher of a box", name)
	case !rec.FirstBoot:
		return api.Operation{}, refuse("machine %q has not finished its first start, so its application can't be restarted yet", name)
	}
	if _, ok := e.catalogSet().Get(rec.Entry); !ok {
		return api.Operation{}, refuse("the catalog has no service %q any more (the machine was made from it)", rec.Entry)
	}
	if sa, ok := e.o.Agents.Client(inst.Name).(incus.LifecycleAgent); ok {
		cctx, cancel := context.WithTimeout(ctx, 15*time.Second)
		have, aerr := sa.LifecycleApply(cctx)
		cancel()
		if aerr != nil || !have {
			return api.Operation{}, refuse("the guest agent in machine %q is older than a restart needs (it has no lifecycle-apply/1): update it with `agent update`", name)
		}
	} else {
		return api.Operation{}, refuse("the guest agent in machine %q can't restart an application", name)
	}
	return e.startOne(env, name, api.ActionAppRestart, req, func(ctx context.Context, m *mc) error {
		inst, _, err := m.current(ctx)
		if err != nil {
			return m.errf(err)
		}
		rec := serviceRecordOf(inst)
		if rec == nil {
			return m.errf(errors.New("the machine is not a service of the catalog any more"))
		}
		en, ok := e.catalogSet().Get(rec.Entry)
		if !ok {
			return m.errf(fmt.Errorf("the catalog has no service %q any more", rec.Entry))
		}
		return m.errf(m.restartApplication(ctx, en, rec))
	})
}

// --- What a machine says of its lifecycle -----------------------------------------------------------------------------------------------

// lifecycleView is `lifecycle` of a machine: nil for a machine whose box says nothing of an application.
func (e *Engine) lifecycleView(inst *iapi.InstanceFull) *api.MachineLifecycle {
	rec := serviceRecordOf(inst)
	if rec == nil {
		return nil
	}
	en, ok := e.catalogSet().Get(rec.Entry)
	if !ok || en.Service == nil || en.Lifecycle == nil {
		return nil
	}
	v := &api.MachineLifecycle{Supported: true, Phase: api.LifecyclePhaseIdle}
	if agentapi.GuestOSOfConfig(inst.ExpandedConfig) == agentapi.OSWindows {
		v.Supported = false
		return v
	}
	state := api.ServiceUnknown
	if sv := e.serviceView(inst); sv != nil {
		state = sv.State
	}
	if rec.Unit != "" {
		timeout := rec.RestartTimeout
		if timeout <= 0 {
			timeout = 300
		}
		v.Launcher = &api.MachineLauncher{Kind: "unit", State: state, RestartTimeout: timeout}
	}
	if inst.StatusCode != iapi.Running {
		return v
	}
	st := e.svcw.get(inst.Name)
	if st == nil {
		return v
	}
	if st.watching && !st.applyOK {
		v.Supported = false
	}
	v.Phase = st.phaseOrIdle()
	for _, n := range st.pending {
		if p := en.Param(n); p != nil && p.Apply == api.ParameterApplyRestart {
			v.Pending = append(v.Pending, api.PendingParameter{Name: n, Apply: api.ParameterApplyRestart})
		}
	}
	v.Last = st.last
	return v
}

// parametersView is `parameters` of a machine: the answers it has, in the box's order, with what a change of each needs. The service's own
// password is not one of them.
func (e *Engine) parametersView(inst *iapi.InstanceFull) []api.MachineParameter {
	rec := serviceRecordOf(inst)
	if rec == nil {
		return nil
	}
	en, ok := e.catalogSet().Get(rec.Entry)
	if !ok || len(en.Parameters) == 0 {
		return nil
	}
	answers := en.Answers(rec.Parameters)
	var out []api.MachineParameter
	for _, p := range en.Parameters {
		v, ok := answers[p.Name]
		if !ok {
			continue // a required parameter that nobody answered (a machine from before it was declared)
		}
		mp := api.MachineParameter{Name: p.Name, Title: p.Title, Value: v, Apply: p.Apply}
		if r := []rune(v); len(r) > api.MaxMachineParameterValue {
			mp.Value, mp.Truncated = string(r[:api.MaxMachineParameterValue]), true
		}
		out = append(out, mp)
	}
	return out
}
