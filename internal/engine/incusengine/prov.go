package incusengine

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/moriyoshi/wei/api"
	"github.com/moriyoshi/wei/internal/incus"
	"github.com/moriyoshi/wei/internal/machine"
	"github.com/moriyoshi/wei/internal/operation"
	"github.com/moriyoshi/wei/internal/provisioner"
)

// shouldRun applies the contract's `provision` and `only` semantics. last is
// the status the provisioner last ended with.
func shouldRun(p api.ProvisionerSpec, mode api.ProvisionMode, only []string, last api.ProvStatus) bool {
	if len(only) > 0 {
		for _, o := range only {
			if o == string(p.Name()) || o == p.Type() {
				return true
			}
		}
		return false
	}
	if mode == api.ProvisionNever {
		return false
	}
	switch p.RunPolicy() {
	case api.RunNever:
		return false
	case api.RunAlways:
		return true
	}
	return mode == api.ProvisionAlways || last != api.ProvSucceeded
}

// provRecords reads the stored results.
func (m *mc) provRecords(ctx context.Context) (map[string]machine.ProvRecord, error) {
	inst, _, err := m.current(ctx)
	if err != nil || inst == nil {
		return nil, errors.Join(errors.New("the instance disappeared"), err)
	}
	recs := map[string]machine.ProvRecord{}
	machine.Decode(inst.Config, machine.KeyProvs, &recs)
	return recs, nil
}

// putRecord stores one provisioner's result.
func (m *mc) putRecord(ctx context.Context, name string, rec machine.ProvRecord) error {
	inst, _, err := m.current(ctx)
	if err != nil || inst == nil {
		return errors.Join(errors.New("the instance disappeared"), err)
	}
	recs := map[string]machine.ProvRecord{}
	machine.Decode(inst.Config, machine.KeyProvs, &recs)
	recs[name] = rec
	return m.setKeys(ctx, map[string]string{machine.KeyProvs: machine.Encode(recs)})
}

// provisionAll runs the machine's provisioners that are due. A provisioner
// that already ended in this operation is not run again: after a daemon
// restart the operation continues, and its finished work must not repeat.
func (m *mc) provisionAll(ctx context.Context, a incus.Agent, spec api.MachineSpec, owner api.Owner, action api.OpAction, mode api.ProvisionMode, only []string) error {
	recs, err := m.provRecords(ctx)
	if err != nil {
		return err
	}
	user := spec.SSH.User
	if user == "" {
		user = api.DefaultSSHUser
	}
	if hook := m.e.o.Provisioning; hook != nil && len(spec.Provisioners) > 0 {
		hook(m.env, m.name, true)
		defer hook(m.env, m.name, false)
	}
	for _, p := range spec.Provisioners {
		name := string(p.Name())
		rec, have := recs[name]
		if have && rec.Operation == m.op.ID() && rec.Status != string(api.ProvRunning) {
			if rec.Status == string(api.ProvSucceeded) {
				continue
			}
			return fmt.Errorf("provisioner %q failed", name)
		}
		last := api.ProvPending
		if have {
			last = api.ProvStatus(rec.Status)
		}
		reattach := have && rec.Operation == m.op.ID() && rec.Status == string(api.ProvRunning)
		if !reattach && !shouldRun(p, mode, only, last) {
			continue
		}
		next, err := m.runProvisioner(ctx, a, spec, owner, user, p, reattach)
		if err != nil {
			return err
		}
		a = next
	}
	m.recheckSSH(ctx, a, spec, owner, user)
	return nil
}

// recheckSSH looks again for an SSH server in a guest that had none when it
// was set up. Installing one is a provisioner's job, so the answer can change
// once the provisioners have run (or on a later `provision`); without this a
// machine whose provisioner installs sshd would stay without SSH until it was
// rebuilt. It never fails an operation: SSH is an extra.
func (m *mc) recheckSSH(ctx context.Context, a incus.Agent, spec api.MachineSpec, owner api.Owner, user string) {
	inst, _, err := m.current(ctx)
	if err != nil || inst == nil {
		return
	}
	var old machine.SSHRecord
	var guest machine.GuestRecord
	if !machine.Decode(inst.Config, machine.KeySSH, &old) || old.Server || !machine.Decode(inst.Config, machine.KeyGuest, &guest) {
		return
	}
	pub, err := m.e.ensureKey(m.inst)
	if err != nil {
		return
	}
	st, err := m.setUser(ctx, a, spec, owner, user, pub, true, guest, false)
	if err != nil {
		m.e.log.Debug("couldn't look for an SSH server again", "instance", m.inst, "error", err)
		return
	}
	rec := sshRecord(inst, st)
	if sameSSHRecord(rec, old) {
		return
	}
	if rec.Server {
		m.step("Found an SSH server in the guest")
	}
	if err := m.recordGuest(ctx, spec, guest, rec); err != nil {
		m.e.log.Warn("couldn't record the SSH server", "instance", m.inst, "error", err)
	}
}

// opOutput adapts the provisioner's output to the operation log.
type opOutput struct {
	op      *operation.Op
	machine string
}

func (o opOutput) Step(msg string) { o.op.Step(o.machine, msg) }
func (o opOutput) Write(prov string, s api.OutputStream, b []byte) {
	o.op.Output(o.machine, prov, s, b)
}

// runProvisioner runs one provisioner and records the result. It returns the
// agent to use next, which changes when the provisioner rebooted the machine.
func (m *mc) runProvisioner(ctx context.Context, a incus.Agent, spec api.MachineSpec, owner api.Owner, user string, p api.ProvisionerSpec, reattach bool) (incus.Agent, error) {
	name := string(p.Name())
	m.step("Running %s provisioner %q", p.Type(), name)
	if err := m.putRecord(ctx, name, machine.ProvRecord{Type: p.Type(), Status: string(api.ProvRunning), Operation: m.op.ID()}); err != nil {
		return a, err
	}
	task := provisioner.Task{Spec: p, Machine: m.name, Operation: m.op.ID(), User: user}
	if reattach {
		task.Skip = m.emitted(name)
	}
	runner := &provisioner.Runner{Agent: newSSHAgentJobs(m.e, a, m.env, m.name, user), Uploads: uploads{m.e.o.Store}, Shutdown: func() bool { return m.e.shutdown.Load() || operation.Stopping(ctx) }}
	res := runner.Run(ctx, task, opOutput{m.op, m.name})

	if (m.e.shutdown.Load() || operation.Stopping(ctx)) && ctx.Err() != nil {
		// The daemon is stopping: leave the record "running" and the job in the
		// guest, so the operation resumes into the same job.
		return a, ctx.Err()
	}
	// The record is written even if ctx is done (a cancelled operation), so
	// use a context that outlives it.
	rctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 30*time.Second)
	defer cancel()
	now := time.Now().UTC()
	rec := machine.ProvRecord{Type: p.Type(), Status: string(res.Status), ExitCode: res.ExitCode, FinishedAt: &now, Operation: m.op.ID()}
	if err := m.putRecord(rctx, name, rec); err != nil {
		m.e.log.Warn("couldn't record a provisioner result", "instance", m.inst, "provisioner", name, "error", err)
	} else {
		// Only after the result is stored: a crash in between must find the
		// job and not run it again.
		runner.Cleanup(rctx, res.Jobs)
	}
	if res.Err != nil || res.Status != api.ProvSucceeded {
		switch {
		case ctx.Err() != nil:
			return a, ctx.Err()
		case res.Err != nil:
			return a, fmt.Errorf("provisioner %q: %w", name, res.Err)
		case res.ExitCode != nil:
			return a, fmt.Errorf("provisioner %q failed with exit status %d", name, *res.ExitCode)
		}
		return a, fmt.Errorf("provisioner %q failed", name)
	}
	if res.Reboot {
		m.step("Rebooting after provisioner %q", name)
		if err := m.stop(ctx, false); err != nil {
			return a, err
		}
		if err := m.startFromStopped(ctx, spec, owner); err != nil {
			return a, err
		}
		return m.settle(ctx, spec, owner)
	}
	return a, nil
}

// emitted counts the output bytes of a provisioner already in the operation's
// log, per stream, so that replaying its job after a restart doesn't repeat
// them.
func (m *mc) emitted(prov string) map[api.OutputStream]int64 {
	out := map[api.OutputStream]int64{}
	s, err := m.e.o.Ops.Stream(m.op.ID(), 0)
	if err != nil {
		return out
	}
	defer func() { _ = s.Close() }()
	done, cancel := context.WithCancel(context.Background())
	cancel() // read what is there, and stop at the end instead of waiting
	for {
		ev, err := s.Next(done)
		if err != nil {
			return out
		}
		if ev.Kind != string(api.EventOutput) {
			continue
		}
		var oe api.OperationEvent
		if json.Unmarshal(ev.Data, &oe) != nil || string(oe.Machine) != m.name || string(oe.Provisioner) != prov {
			continue
		}
		out[oe.Stream] += int64(len(oe.Data))
	}
}
