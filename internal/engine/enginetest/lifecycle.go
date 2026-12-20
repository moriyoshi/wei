package enginetest

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"
	"sort"
	"strings"
	"time"

	"github.com/moriyoshi/wei/api"
	agentapi "github.com/moriyoshi/wei/internal/agent/api"
	"github.com/moriyoshi/wei/internal/catalog"
	"github.com/moriyoshi/wei/internal/engine"
	"github.com/moriyoshi/wei/internal/operation"
)

// The fake's lifecycle of a service's parameters (box-lifecycle.md, phase 2): what the real engine and the guest agent do when an answer of
// a box's parameters changes. The fake keeps, per service, the answers the application was last launched with and the ones the box's
// configure step has accepted; what differs, among the parameters declared `restart`, waits for a restart. A configure step is a line of
// output, and the application's restart is as quick as the fake's steps.

// SetLifecycleApply makes the machine's guest agent have (true, the default) or lack lifecycle-apply/1, as an agent that was not updated.
func (f *Fake) SetLifecycleApply(env, machine string, ok bool) error {
	return f.withService(env, machine, func(s *fakeService) { s.noApply = !ok })
}

// RefuseNextConfigure makes the box's next configure step refuse (exit status 3: nothing was changed) with this reason.
func (f *Fake) RefuseNextConfigure(env, machine, reason string) error {
	return f.withService(env, machine, func(s *fakeService) { s.refuseNext = reason })
}

// SimulateAppRestart is somebody restarting the application inside the machine (`systemctl restart`): what was configured is now running.
func (f *Fake) SimulateAppRestart(env, machine string) error {
	err := f.withService(env, machine, func(s *fakeService) { s.launched = maps.Clone(s.configured) })
	return err
}

// FailNextRestart makes the application's next restart end with this error text (the application is not rolled back).
func (f *Fake) FailNextRestart(env, machine, why string) error {
	return f.withService(env, machine, func(s *fakeService) { s.restartFail = why })
}

func (f *Fake) withService(env, machine string, fn func(*fakeService)) error {
	f.mu.Lock()
	_, fm, err := f.machine(env, machine)
	if err != nil || fm.svc == nil {
		f.mu.Unlock()
		if err == nil {
			err = engine.Conflict("machine %q is not a service of the catalog", machine)
		}
		return err
	}
	fn(fm.svc)
	f.mu.Unlock()
	f.publishEnv(env)
	return nil
}

// restartValues are the answers of the parameters the box declares `restart`.
func restartValues(en *catalog.Entry, answers map[string]string) map[string]string {
	out := map[string]string{}
	for _, n := range en.RestartParameters() {
		if v, ok := answers[n]; ok {
			out[n] = v
		}
	}
	return out
}

// pendingOf are the parameters whose configured answer is not the one the application runs with.
func pendingOf(s *fakeService) []string {
	var out []string
	for n, v := range s.configured {
		if s.launched[n] != v {
			out = append(out, n)
		}
	}
	sort.Strings(out)
	return out
}

func (f *Fake) lifecycleLog(env, machine, action, outcome string, names []string) {
	f.usb.changes.Add(api.ChangeEntry{Environment: env, Kind: api.ChangeLifecycle, Action: action, Subject: machine, Machines: []string{machine},
		By: api.ByDaemon, Outcome: outcome, Detail: strings.Join(names, ", ")})
}

// checkParameterChanges is what the real engine refuses before it writes anything: a `refuse` answer that differs, and a change that needs an
// agent that can't apply it. Caller does not hold f.mu.
func (f *Fake) checkParameterChanges(cur *fakeService, en *catalog.Entry, spec api.MachineSpec, running bool) error {
	changes := en.ParametersChanged(cur.parameters, resolvedParameters(en, spec))
	var why []string
	for _, c := range changes {
		switch c.Apply {
		case api.ParameterApplyNone:
		case api.ParameterApplyConfigure, api.ParameterApplyRestart:
			f.mu.Lock()
			no := cur.noApply && running && cur.bootDone
			f.mu.Unlock()
			if no {
				why = append(why, "parameters/"+c.Name+": the guest agent in this machine is older than this change needs (it has no lifecycle-apply/1): update it with `agent update` and run `up` again; nothing was changed")
			}
		default:
			why = append(why, "parameters/"+c.Name+": "+catalog.ParameterChangeReason(c.Before, c.After))
		}
	}
	if len(why) > 0 {
		return errors.New(strings.Join(why, "; "))
	}
	return nil
}

// recordParameterChanges keeps the new answers (before the files follow them). It returns the previous ones.
func (f *Fake) recordParameterChanges(cur *fakeService, en *catalog.Entry, spec api.MachineSpec) (prev map[string]string, changed []string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	changes := en.ParametersChanged(cur.parameters, resolvedParameters(en, spec))
	if len(changes) == 0 {
		return nil, nil
	}
	prev = maps.Clone(cur.parameters)
	vals := maps.Clone(cur.parameters)
	if vals == nil {
		vals = map[string]string{}
	}
	for _, c := range changes {
		vals[c.Name] = c.After
		changed = append(changed, c.Name)
		if cur.bootDone && catalog.NeedsConfigure(c.Apply) && !slices.Contains(cur.pendingConfigure, c.Name) {
			cur.pendingConfigure = append(cur.pendingConfigure, c.Name)
		}
	}
	sort.Strings(cur.pendingConfigure)
	cur.parameters = vals
	return prev, changed
}

// serviceApply is the end of an `up` for a service that was set up before: the box's configure step for the answers that changed, and the
// restart of the application when somebody asked (restart_app) or when this `up` started the machine.
func (f *Fake) serviceApply(ctx context.Context, op *operation.Op, action api.OpAction, env, machine string, svc *fakeService, en *catalog.Entry,
	prev map[string]string, startedHere, restartApp bool) error {
	f.mu.Lock()
	names := slices.Clone(svc.pendingConfigure)
	f.mu.Unlock()
	if len(names) > 0 {
		if err := f.step(ctx, op, action, machine, "Running the configure step of the service for: "+strings.Join(names, ", ")); err != nil {
			return err
		}
		f.mu.Lock()
		refuse := svc.refuseNext
		svc.refuseNext = ""
		f.mu.Unlock()
		if h, ok := en.Lifecycle.Hook(agentapi.HookConfigure); ok {
			op.Output(machine, "configure", api.StreamStdout, []byte("Hook configure ("+strings.TrimSpace(h.Script)+") for: "+strings.Join(names, ", ")+"\n"))
		}
		if refuse != "" {
			f.setMachine(env, machine, func(e *fakeEnv, m *fakeMachine) {
				if m.svc == nil {
					return
				}
				if prev != nil {
					m.svc.parameters = prev
				}
				m.svc.pendingConfigure = nil
				m.svc.last = &api.LifecycleLast{Hook: agentapi.HookConfigure, Refused: true, At: time.Now().UTC()}
			})
			f.lifecycleLog(env, machine, api.ChangeLifecycleConfigure, api.OutcomeRefused, names)
			// The files go back with the answers (the volume service is the real one).
			f.restoreParameterFiles(ctx, env, machine, svc, en)
			return fmt.Errorf("parameters/%s: the box refused the change (the hook configure ended with status 3, which says nothing was changed); the old answers are back: %s", names[0], refuse)
		}
		f.setMachine(env, machine, func(e *fakeEnv, m *fakeMachine) {
			if m.svc == nil {
				return
			}
			m.svc.configured = restartValues(en, m.svc.parameters)
			m.svc.pendingConfigure = nil
			m.svc.last = &api.LifecycleLast{Hook: agentapi.HookConfigure, OK: true, At: time.Now().UTC()}
		})
		f.lifecycleLog(env, machine, api.ChangeLifecycleConfigure, api.OutcomeOK, names)
	} else {
		f.mu.Lock()
		if len(en.RestartParameters()) > 0 {
			svc.configured = restartValues(en, svc.parameters)
		}
		f.mu.Unlock()
	}
	f.mu.Lock()
	pending := pendingOf(svc)
	f.mu.Unlock()
	if len(pending) > 0 {
		_ = f.step(ctx, op, action, machine, "The application needs a restart for: "+strings.Join(pending, ", "))
		f.mu.Lock()
		same := slices.Equal(svc.loggedPending, pending)
		svc.loggedPending = slices.Clone(pending)
		f.mu.Unlock()
		if !same {
			f.lifecycleLog(env, machine, api.ChangeLifecyclePending, api.OutcomeOK, pending)
		}
	}
	if len(pending) > 0 && (restartApp || startedHere) {
		if startedHere && !restartApp {
			_ = f.step(ctx, op, action, machine, "The machine was started with new answers: restarting the application for "+strings.Join(pending, ", "))
		}
		return f.restartApplication(ctx, op, action, env, machine, svc, en)
	}
	return nil
}

// restoreParameterFiles writes the answers the record has back into the machine's parameters volume.
func (f *Fake) restoreParameterFiles(ctx context.Context, env, machine string, svc *fakeService, en *catalog.Entry) {
	f.mu.Lock()
	cr := f.creds
	vals := maps.Clone(svc.parameters)
	f.mu.Unlock()
	if cr == nil || svc.paramsVolume == "" {
		return
	}
	preq := engine.ParametersRequest{Environment: env, Machine: machine, Volume: svc.paramsVolume, Files: map[string][]byte{}}
	for _, p := range en.Parameters {
		if v, ok := vals[p.Name]; ok {
			preq.Files[p.Name] = []byte(v)
		}
	}
	if len(preq.Files) > 0 {
		_, _ = cr.EnsureParameters(ctx, preq)
	}
}

// restartApplication is the restart of the application: what was configured is running afterwards.
func (f *Fake) restartApplication(ctx context.Context, op *operation.Op, action api.OpAction, env, machine string, svc *fakeService, en *catalog.Entry) error {
	if err := f.step(ctx, op, action, machine, "Restarting the application"); err != nil {
		return err
	}
	f.mu.Lock()
	fail := svc.restartFail
	svc.restartFail = ""
	f.mu.Unlock()
	if fail != "" {
		f.lifecycleLog(env, machine, api.ChangeLifecycleRestart, api.OutcomeFailed, nil)
		return fmt.Errorf("the application did not come back: %s (nothing was rolled back: change the answer back and run `up`, or restore a snapshot)", fail)
	}
	f.setMachine(env, machine, func(e *fakeEnv, m *fakeMachine) {
		if m.svc != nil {
			m.svc.launched = maps.Clone(m.svc.configured)
		}
	})
	f.lifecycleLog(env, machine, api.ChangeLifecycleRestart, api.OutcomeOK, nil)
	f.mu.Lock()
	was := svc.loggedPending
	svc.loggedPending = nil
	f.mu.Unlock()
	if len(was) > 0 {
		f.lifecycleLog(env, machine, api.ChangeLifecycleSettled, api.OutcomeOK, was)
	}
	return f.step(ctx, op, action, machine, "The application answers again")
}

// RestartApp implements engine.Engine.
func (f *Fake) RestartApp(ctx context.Context, env, name string, req api.RestartAppRequest) (api.Operation, error) {
	var (
		svc *fakeService
		en  *catalog.Entry
	)
	refuse := func(format string, args ...any) error {
		msg := fmt.Sprintf(format, args...)
		return &engine.Error{Kind: engine.KindConflict, Message: msg, Fields: api.FieldErrors{{Pointer: "/machine/lifecycle/launcher", Reason: msg}}}
	}
	f.mu.Lock()
	_, fm, err := f.machine(env, name)
	if err == nil {
		svc = fm.svc
		switch {
		case svc == nil:
			err = refuse("machine %q has no application that its box launches, so there is nothing to restart", name)
		case fm.state != api.StateRunning:
			err = refuse("machine %q is not running", name)
		case svc.noApply:
			err = refuse("the guest agent in machine %q is older than a restart needs (it has no lifecycle-apply/1): update it with `agent update`", name)
		case !svc.bootDone:
			err = refuse("machine %q has not finished its first start, so its application can't be restarted yet", name)
		default:
			e, ok := f.catalogSet().Get(svc.entry)
			if !ok || e.Lifecycle == nil || e.Lifecycle.Launcher == nil {
				err = refuse("machine %q has no application that its box launches, so there is nothing to restart", name)
			} else {
				en = e
			}
		}
	}
	f.mu.Unlock()
	if err != nil {
		return api.Operation{}, err
	}
	return f.startOne(env, name, api.ActionAppRestart, req, func(ctx context.Context, op *operation.Op) error {
		return f.restartApplication(ctx, op, api.ActionAppRestart, env, name, svc, en)
	})
}

// lifecycleView is `lifecycle` of a machine's view. Caller holds f.mu.
func (f *Fake) lifecycleView(fm *fakeMachine) *api.MachineLifecycle {
	s := fm.svc
	if s == nil {
		return nil
	}
	en, ok := f.catalogSet().Get(s.entry)
	if !ok || en.Lifecycle == nil {
		return nil
	}
	v := &api.MachineLifecycle{Supported: true, Phase: api.LifecyclePhaseIdle}
	if l := en.Lifecycle.Launcher; l != nil {
		state := api.ServiceUnknown
		if sv := serviceView(fm); sv != nil {
			state = sv.State
		}
		timeout := l.RestartTimeout
		if timeout <= 0 {
			timeout = 300
		}
		v.Launcher = &api.MachineLauncher{Kind: "unit", State: state, RestartTimeout: timeout}
	}
	if fm.state != api.StateRunning {
		return v
	}
	if s.noApply {
		v.Supported = false
		return v
	}
	for _, n := range pendingOf(s) {
		if p := en.Param(n); p != nil && p.Apply == api.ParameterApplyRestart {
			v.Pending = append(v.Pending, api.PendingParameter{Name: n, Apply: api.ParameterApplyRestart})
		}
	}
	v.Last = s.last
	return v
}

// parametersView is `parameters` of a machine's view. Caller holds f.mu.
func (f *Fake) parametersView(fm *fakeMachine) []api.MachineParameter {
	s := fm.svc
	if s == nil {
		return nil
	}
	en, ok := f.catalogSet().Get(s.entry)
	if !ok || len(en.Parameters) == 0 {
		return nil
	}
	answers := en.Answers(s.parameters)
	var out []api.MachineParameter
	for _, p := range en.Parameters {
		v, ok := answers[p.Name]
		if !ok {
			continue
		}
		mp := api.MachineParameter{Name: p.Name, Title: p.Title, Value: v, Apply: p.Apply}
		if r := []rune(v); len(r) > api.MaxMachineParameterValue {
			mp.Value, mp.Truncated = string(r[:api.MaxMachineParameterValue]), true
		}
		out = append(out, mp)
	}
	return out
}
