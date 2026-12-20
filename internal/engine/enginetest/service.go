package enginetest

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"strings"
	"time"

	"github.com/moriyoshi/wei/api"
	agentapi "github.com/moriyoshi/wei/internal/agent/api"
	"github.com/moriyoshi/wei/internal/catalog"
	"github.com/moriyoshi/wei/internal/engine"
	"github.com/moriyoshi/wei/internal/operation"
)

// The fake's services of the catalog: what the real engine does for a machine made from a box that is a service (credentials volume,
// first boot, the state the guest says), with the real catalog package and the real volume service (the daemon gives it with
// SetServiceCredentials); the first boot is a line of output and the state is ready once it has run.

// fakeService is a machine's service.
type fakeService struct {
	entry, version, volume, path, host, connection string
	keys                                           []string
	ports                                          []api.ServicePort
	given                                          bool
	parameters                                     map[string]string // the answers the machine was set up with
	paramsVolume, paramsPath                       string
	paramKeys                                      []string
	bootDone                                       bool
	// The lifecycle of the parameters (lifecycle.go): the answers of the `restart` parameters that the configure step accepted and that the
	// application runs with; the names that wait for the configure step; what the next call of it does.
	configured, launched map[string]string
	pendingConfigure     []string
	loggedPending        []string
	noApply              bool
	refuseNext           string
	restartFail          string
	last                 *api.LifecycleLast
	state, detail        string // set by SetServiceState; "" is ready after the first boot
}

// SetServiceCredentials is how the daemon gives the engine the volume service that keeps the credentials of the services.
func (f *Fake) SetServiceCredentials(c engine.ServiceCredentials) {
	f.mu.Lock()
	f.creds = c
	f.mu.Unlock()
}

// SetServiceState makes a machine's service say it is in a state (ready, starting, failed; "" for what it says by itself).
func (f *Fake) SetServiceState(env, machine, state, detail string) error {
	f.mu.Lock()
	_, fm, err := f.machine(env, machine)
	if err != nil || fm.svc == nil {
		f.mu.Unlock()
		if err == nil {
			err = engine.Conflict("machine %q is not a service of the catalog", machine)
		}
		return err
	}
	fm.svc.state, fm.svc.detail = state, detail
	f.mu.Unlock()
	f.publishEnv(env)
	return nil
}

// missingParameter is what the real engine says when it is about to make a machine and a required parameter has no answer (a machine that
// exists keeps the answers it was set up with).
func missingParameter(en *catalog.Entry, spec api.MachineSpec) error {
	if en == nil {
		return nil
	}
	if miss := en.MissingParameters(spec.Parameters); len(miss) > 0 {
		return fmt.Errorf("parameters/%s: required: no answer is given, and this parameter has no default (%d required parameters have no answer)", miss[0].Name, len(miss))
	}
	return nil
}

// serviceOf is the record of a machine that is about to be made, nil for one that is not a service.
func (f *Fake) serviceOf(env string, spec api.MachineSpec) (*fakeService, *catalog.Entry, error) {
	if !catalog.IsCatalogName(string(spec.Box)) {
		return nil, nil, nil
	}
	ref, err := f.catalogSet().Resolve(string(spec.Box), spec.BoxVersion)
	if err != nil || ref.Entry.Service == nil {
		return nil, nil, nil
	}
	en := ref.Entry
	opts, errs := en.ResolveParameters(spec.Parameters)
	if len(errs) > 0 {
		return nil, nil, fmt.Errorf("parameters/%s: %s", errs[0].Key, errs[0].Reason)
	}

	inst := env + "-" + string(spec.Name)
	host := inst + ".incus"
	if spec.EffectiveIsolation() == api.IsolationPeers {
		host = string(spec.Name)
	}
	vol := en.CredentialsVolumeName(string(spec.Name))
	w := catalog.Where{Machine: string(spec.Name), Environment: env, Host: host, Version: ref.Version}
	svc := &fakeService{entry: en.Key(), version: ref.Version, volume: vol, path: api.DefaultVolumePath(vol), host: host, keys: append(en.CredentialKeys(), en.PublishedKeys()...),
		ports: append([]api.ServicePort{}, en.Service.Ports...), connection: en.Connection(w, opts), given: opts.Password != "", parameters: opts.Values}
	if len(en.Parameters) > 0 {
		pv := catalog.ParametersVolumeName(string(spec.Name))
		if !api.ValidName(pv) {
			return nil, nil, fmt.Errorf("name: the parameters volume %s is not a volume name (a machine name of a box with parameters is at most 52 characters)", pv)
		}
		svc.paramsVolume, svc.paramsPath = pv, api.DefaultVolumePath(pv)
		for _, p := range en.Parameters {
			svc.paramKeys = append(svc.paramKeys, p.Name)
		}
	}
	return svc, en, nil
}

// resolvedParameters is the spec's parameters as the entry reads them (the engine has refused what does not match before).
func resolvedParameters(en *catalog.Entry, spec api.MachineSpec) catalog.Resolved {
	opts, _ := en.ResolveParameters(spec.Parameters)
	return opts
}

// serviceView is the `service` of a machine's view. Caller holds f.mu.
func serviceView(fm *fakeMachine) *api.ServiceStatus {
	s := fm.svc
	if s == nil {
		return nil
	}
	v := &api.ServiceStatus{Entry: s.entry, Version: s.version, State: api.ServiceUnknown, Ports: append([]api.ServicePort{}, s.ports...), Connection: s.connection,
		Credentials: &api.ServiceCredentials{Volume: s.volume, Path: s.path, Keys: append([]string{}, s.keys...)}}
	switch {
	case fm.state != api.StateRunning:
		v.Detail = "the machine is not running"
	case s.state != "":
		v.State, v.Detail, v.Watching = api.ServiceState(s.state), s.detail, true
	case !s.bootDone:
		v.State, v.Detail, v.Watching = api.ServiceStarting, "the first start has not run yet", true
	default:
		v.State, v.Detail, v.Watching = api.ServiceReady, "answers on port "+fmt.Sprint(ports(s)), true
	}
	return v
}

func ports(s *fakeService) any {
	if len(s.ports) == 0 {
		return ""
	}
	return s.ports[0].Port
}

// serviceCredentials makes the machine's credentials volume (before the machine starts, as the real engine does).
func (f *Fake) serviceCredentials(ctx context.Context, op *operation.Op, env, machine string, spec api.MachineSpec, svc *fakeService, en *catalog.Entry) error {
	f.mu.Lock()
	cr := f.creds
	f.mu.Unlock()
	if cr == nil {
		return nil // an engine on its own, with no volume service
	}
	opts := resolvedParameters(en, spec)
	opts.Values = en.Answers(svc.parameters)
	maps.Copy(opts.Values, resolvedParameters(en, spec).Values) // the Vagrantfile's answers over the record's: the files follow them
	if opts.Password != "" && svc.bootDone {
		if have := cr.CredentialValues(env, svc.volume); len(have) == 1 && have[0] != opts.Password {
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
	files, err := en.Credentials(catalog.Where{Machine: machine, Environment: env, Host: svc.host, Version: svc.version}, opts, password)
	if err != nil {
		return err
	}
	req := engine.CredentialsRequest{Environment: env, Machine: machine, Volume: svc.volume, Files: map[string][]byte{}, Replace: opts.Password != "" && !svc.bootDone}
	for k, v := range files {
		req.Files[k] = v
	}
	if _, err := cr.EnsureCredentials(ctx, req); err != nil {
		return fmt.Errorf("the credentials volume %s: %w", svc.volume, err)
	}
	if svc.paramsVolume != "" {
		preq := engine.ParametersRequest{Environment: env, Machine: machine, Volume: svc.paramsVolume, Files: map[string][]byte{}}
		for _, p := range en.Parameters {
			if v, ok := opts.Values[p.Name]; ok {
				preq.Files[p.Name] = []byte(v)
			}
		}
		if len(preq.Files) > 0 {
			if _, err := cr.EnsureParameters(ctx, preq); err != nil {
				return fmt.Errorf("the parameters volume %s: %w", svc.paramsVolume, err)
			}
		}
	}
	return nil
}

// serviceFirstBoot waits for the credentials to be in the machine and runs the first start (a line of output).
func (f *Fake) serviceFirstBoot(ctx context.Context, op *operation.Op, action api.OpAction, env, machine string, svc *fakeService, en *catalog.Entry) error {
	f.mu.Lock()
	cr, done := f.creds, svc.bootDone
	f.mu.Unlock()
	if done || cr == nil {
		return nil
	}
	deadline := time.Now().Add(20 * time.Second)
	for _, v := range [][2]any{{svc.volume, svc.keys}, {svc.paramsVolume, svc.paramKeys}} {
		name, keys := v[0].(string), v[1].([]string)
		if name == "" {
			continue
		}
		for {
			ok, why, _ := cr.CredentialsProjected(ctx, env, machine, name, keys)
			if ok {
				break
			}
			if time.Now().After(deadline) {
				return fmt.Errorf("the volume %s did not reach the machine: %s", name, why)
			}
			select {
			case <-ctx.Done():
				return context.Cause(ctx)
			case <-time.After(50 * time.Millisecond):
			}
		}
	}
	if h, ok := en.Lifecycle.Hook(agentapi.HookConfigure); ok {
		if err := f.step(ctx, op, action, machine, "Configuring the service for its first start ("+svc.entry+" "+svc.version+")"); err != nil {
			return err
		}
		op.Output(machine, "configure", api.StreamStdout, []byte("Hook configure ("+strings.TrimSpace(h.Script)+") for every answer\n"))
		f.mu.Lock()
		svc.last = &api.LifecycleLast{Hook: agentapi.HookConfigure, OK: true, At: time.Now().UTC()}
		f.mu.Unlock()
	}
	if err := f.step(ctx, op, action, machine, "Running the first start of the service ("+svc.entry+" "+svc.version+")"); err != nil {
		return err
	}
	if h, ok := en.Lifecycle.Hook("first_start"); ok {
		op.Output(machine, "first-start", api.StreamStdout, []byte("Hook first_start ("+strings.TrimSpace(h.Script)+")\n"))
	}
	if pub := en.PublishedKeys(); len(pub) > 0 {
		// What the first start makes for the credentials volume: the fake makes a line for each.
		files := map[string][]byte{}
		for _, k := range pub {
			files[k] = []byte("# made by the fake first start: " + k + "\n")
		}
		if err := cr.PublishCredentials(ctx, env, svc.volume, files); err != nil {
			return fmt.Errorf("the first start's files could not be put into the credentials volume %s: %w", svc.volume, err)
		}
	}
	f.setMachine(env, machine, func(e *fakeEnv, m *fakeMachine) {
		if m.svc != nil {
			m.svc.bootDone = true
			m.svc.configured = restartValues(en, m.svc.parameters)
			m.svc.launched = maps.Clone(m.svc.configured)
		}
	})
	return nil
}

// dropParameters is what the volume service does when the real engine tells it that a machine is gone: a machine's parameters volume goes
// with the machine.
func (f *Fake) dropParameters(ctx context.Context, env, machine string) {
	f.mu.Lock()
	cr := f.creds
	f.mu.Unlock()
	if cr != nil {
		cr.DropParameters(context.WithoutCancel(ctx), env, machine)
	}
}
