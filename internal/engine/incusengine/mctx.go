package incusengine

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"reflect"
	"strings"
	"time"

	iapi "github.com/lxc/incus/v7/shared/api"

	"github.com/moriyoshi/wei/api"
	agentapi "github.com/moriyoshi/wei/internal/agent/api"
	"github.com/moriyoshi/wei/internal/incus"
	"github.com/moriyoshi/wei/internal/machine"
	"github.com/moriyoshi/wei/internal/operation"
)

// mc is one machine inside one operation. Every method reads Incus afresh
// rather than trusting the event cache: an operation must act on what is
// there now, including changes made behind the daemon's back.
type mc struct {
	e    *Engine
	op   *operation.Op
	env  string
	name string
	inst string
	// resumed is true when the operation continues after a daemon restart.
	resumed bool
	// image is what the image of a machine being created says about its VM.
	// Once the instance exists its own configuration says it (traits).
	image machine.ImageTraits
	// restartWhy is the sentence for the restart that setupPass asked for.
	restartWhy string
	// forced: the machine's isolation is what the daemon's configuration made of its spec.
	forced bool
	// held is what the spec's incus_config has that the daemon did not apply (the last spec() said).
	held *api.MachineIncusConfig
	// restartApp: the request asked for the application to be restarted when something waits for it (`up` with restart_app); startedHere: this
	// `up` started the machine, which is the one case where a restart that is needed is made unasked.
	restartApp, startedHere bool
	// prevParams are the answers this `up` replaced, for putting them back when the box refuses the change; pendingNow the names that wait for a
	// restart as the agent said when the hook or the restart of this operation ended (nil: not said).
	prevParams map[string]string
	pendingNow []string
}

// traits is what the machine's image needs: from the instance when there is
// one (Incus copies the image's properties into its configuration), else from
// the image the instance is about to be made from. It is read from Incus's
// record and never from the guest.
func (m *mc) traits(inst *iapi.InstanceFull) machine.ImageTraits {
	if inst != nil {
		return machine.TraitsOfConfig(inst.ExpandedConfig)
	}
	return m.image
}

func (e *Engine) newMC(env, name string, op *operation.Op, resumed bool) *mc {
	return &mc{e: e, op: op, env: env, name: name, inst: machine.InstanceName(env, name), resumed: resumed}
}

func (m *mc) step(format string, args ...any) {
	if m.op != nil { // housekeeping outside an operation has nobody to tell
		m.op.Stepf(m.name, format, args...)
	}
}

// errf prefixes an error with the machine's name, the way operation errors
// name each failing machine.
func (m *mc) errf(err error) error {
	if err == nil {
		return nil
	}
	return fmt.Errorf("%s: %w", m.name, err)
}

func (m *mc) incus() incus.API { return m.e.o.Incus }

// spec returns the machine's spec and the environment owner.
func (m *mc) spec() (api.MachineSpec, api.Owner, error) {
	s, err := m.e.o.Store.GetSpec(m.env)
	if err != nil {
		return api.MachineSpec{}, api.Owner{}, fmt.Errorf("environment %q: %w", m.env, err)
	}
	for _, ms := range s.Spec.Machines {
		if string(ms.Name) == m.name {
			eff, held, forced := m.e.gatedSpec(m.env, ms)
			m.forced = forced
			m.held = held
			return eff, s.Spec.Owner, nil
		}
	}
	return api.MachineSpec{}, s.Spec.Owner, fmt.Errorf("machine %q is not in the environment's spec", m.name)
}

// current reads the instance; nil when it doesn't exist. An instance with our
// name that isn't ours is an error, never touched.
func (m *mc) current(ctx context.Context) (*iapi.InstanceFull, string, error) {
	inst, etag, err := m.incus().GetInstance(ctx, m.inst)
	if err != nil {
		if incus.IsNotFound(err) {
			return nil, "", nil
		}
		return nil, "", wrap(err)
	}
	if !machine.IsManaged(&inst.Instance) {
		return nil, "", fmt.Errorf("an Incus instance named %q exists but wasn't created by wei; "+
			"rename or remove it, or use a different environment or machine name", m.inst)
	}
	m.e.noteStatus(m.inst, inst.StatusCode)
	return inst, etag, nil
}

// transitionTimeout bounds how long a machine may stay in the middle of a
// start, stop or freeze that Incus is carrying out.
const transitionTimeout = 2 * time.Minute

// transitional reports whether Incus is in the middle of changing the
// instance's power state.
func transitional(c iapi.StatusCode) bool {
	switch c {
	case iapi.Starting, iapi.Stopping, iapi.Freezing, iapi.Aborting:
		return true
	}
	return false
}

// settled reads the instance after waiting for a power change Incus has under
// way to end. One is under way when the daemon was stopped in the middle of
// asking for it, or when someone else asked; asking for another change then
// fails as busy, and judging the machine by its half-way state misleads.
func (m *mc) settled(ctx context.Context) (*iapi.InstanceFull, string, error) {
	deadline := time.Now().Add(transitionTimeout)
	said := false
	for {
		inst, etag, err := m.current(ctx)
		reboot := inst != nil && (inst.StatusCode == iapi.Stopped || inst.StatusCode == iapi.Error) && m.e.rebooting(m.inst)
		if err != nil || inst == nil || !transitional(inst.StatusCode) && !reboot {
			return inst, etag, err
		}
		if !said {
			said = true
			if reboot {
				// Stopped, but Incus hasn't said it was stopped: the guest is
				// restarting, and changes to it would be refused as busy.
				m.step("Waiting for the machine to finish restarting")
			} else {
				m.step("Waiting for Incus to finish: the machine is %s", strings.ToLower(inst.Status))
			}
		}
		if time.Now().After(deadline) {
			return nil, "", fmt.Errorf("the machine is still %s after %s", strings.ToLower(inst.Status), transitionTimeout)
		}
		if !m.sleep(ctx, max(m.e.o.PollInterval, 10*time.Millisecond)) {
			return nil, "", context.Cause(ctx)
		}
	}
}

// update changes an instance's config and devices, retrying when someone else
// changed it between the read and the write.
func (m *mc) update(ctx context.Context, change func(put *iapi.InstancePut)) error {
	for attempt := 0; ; attempt++ {
		inst, etag, err := m.current(ctx)
		if err != nil {
			return err
		}
		if inst == nil {
			return errors.New("the instance disappeared")
		}
		if ctx.Err() != nil {
			return context.Cause(ctx)
		}
		put := inst.Writable()
		if put.Config == nil {
			put.Config = map[string]string{}
		}
		before, beforeDev := maps.Clone(put.Config), cloneDevices(put.Devices)
		change(&put)
		if maps.Equal(before, put.Config) && reflect.DeepEqual(beforeDev, nilIfEmpty(put.Devices)) {
			return nil // nothing changed: don't wake every watcher with an update
		}
		err = m.incus().UpdateInstance(ctx, m.inst, put, etag)
		if err != nil && incus.IsConflict(err) && attempt < 4 {
			continue
		}
		if err != nil {
			return wrap(err)
		}
		m.e.refresh(ctx, m.inst)
		return nil
	}
}

// setKeys sets or (with "") removes our config keys.
func (m *mc) setKeys(ctx context.Context, kv map[string]string) error {
	return m.update(ctx, func(p *iapi.InstancePut) {
		for k, v := range kv {
			if v == "" {
				delete(p.Config, k)
			} else {
				p.Config[k] = v
			}
		}
	})
}

// state changes the power state. Clean stops that don't finish within the
// timeout are forced: a guest that ignores the shutdown request must not
// block `halt` forever.
func (m *mc) state(ctx context.Context, put iapi.InstanceStatePut) error {
	// A change is never asked for after the operation was told to stop: Incus
	// would carry it out, with nobody left to follow it.
	if ctx.Err() != nil {
		return context.Cause(ctx)
	}
	if put.Action == "start" {
		if err := m.checkBeforeStart(ctx); err != nil {
			return err
		}
		m.e.noteStart(m.inst)
	}
	if put.Action == "stop" {
		// Before the request: what is read right after it must not look like a
		// guest rebooting (life.go).
		m.e.noteStop(m.inst)
	}
	err := m.incus().SetState(ctx, m.inst, put)
	if err != nil && put.Action == "start" && alreadyRunning(err) {
		// The request waited for a restart Incus was doing (the busy retry),
		// and the machine is running now: that is what was asked for.
		err = nil
	}
	if err != nil && put.Action == "stop" {
		m.e.noteStart(m.inst) // it wasn't stopped: what it reads as running is running
	}
	if err == nil {
		m.e.refresh(ctx, m.inst)
		if put.Action == "start" {
			if verr := m.verifyPort(ctx); verr != nil {
				// The machine is running and the host does not hold its port to its own MAC and address: it can spoof its peers until the
				// chain is there. It is stopped, and the person is told why (the window before the chain is accepted, because nothing in
				// the guest can do more in it than the stop undoes: .agents/docs/design/peers-isolation.md, question 7).
				m.step("The host does not hold this machine's port to its own address (%v); stopping it", verr)
				sctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), time.Minute)
				defer cancel()
				_ = m.stop(sctx, true)
				return fmt.Errorf("egress.peer_network: the machine's port on the isolated network is not filtered on the host (%v); the machine was stopped. Check that the unit wei-isolate runs, that the kernel has the ingress hook of nftables' netdev family and (peer_network routed) that Incus isolated the port (security.port_isolation), or use peer_network open and accept that the machines can spoof each other", verr)
			}
		}
	}
	return wrap(err)
}

func alreadyRunning(err error) bool {
	return err != nil && strings.Contains(err.Error(), "already running")
}

func (m *mc) stop(ctx context.Context, force bool) error {
	if !force {
		secs := int(m.e.o.StopTimeout / time.Second)
		if secs < 1 {
			secs = 1
		}
		err := m.state(ctx, iapi.InstanceStatePut{Action: "stop", Timeout: secs})
		if err == nil || ctx.Err() != nil {
			return err
		}
		if incus.IsUnavailable(err) {
			return err
		}
		m.step("The machine did not shut down cleanly (%v); forcing it off", err)
	}
	return m.state(ctx, iapi.InstanceStatePut{Action: "stop", Force: true})
}

// running reports the live status of the instance.
func (m *mc) status(ctx context.Context) (iapi.StatusCode, *iapi.InstanceFull, error) {
	inst, _, err := m.current(ctx)
	if err != nil || inst == nil {
		return 0, nil, err
	}
	return inst.StatusCode, inst, nil
}

// sleep waits, returning false when ctx ends first.
func (m *mc) sleep(ctx context.Context, d time.Duration) bool {
	select {
	case <-ctx.Done():
		return false
	case <-time.After(d):
		return true
	}
}

// awaitRunning is called when a wait finds the machine not running. It returns
// nil once the machine runs, with waited saying whether it had to wait (the
// guest rebooted), and an error when the machine is stopped for good: Incus
// reported a stop after since, or it has stayed stopped longer than a reboot
// takes (life.go says how a reboot looks and why that is the test).
func (m *mc) awaitRunning(ctx context.Context, since time.Time, what string) (waited bool, err error) {
	var down time.Time
	said := false
	for {
		st, _, serr := m.status(ctx)
		switch {
		case serr != nil:
			return waited, serr
		case st == 0:
			return waited, fmt.Errorf("the machine disappeared while waiting %s", what)
		case st == iapi.Running || st == iapi.Ready:
			return waited, nil
		case st == iapi.Frozen:
			return waited, fmt.Errorf("the machine was paused while waiting %s", what)
		}
		waited = true
		if m.e.stopEventSince(m.inst, since) {
			return waited, fmt.Errorf("the machine was stopped while waiting %s (Incus reported a stop, so it is not a reboot)", what)
		}
		if st == iapi.Starting || down.IsZero() {
			down = time.Now() // a start under way is progress
		}
		if grace := m.e.o.RebootGrace; time.Since(down) >= grace {
			how := "stopped"
			if st == iapi.Error {
				how = "in an error state"
			}
			return waited, fmt.Errorf("the machine stayed %s for %s while waiting %s; a guest that reboots is back sooner, so it was shut down, crashed or couldn't start again", how, grace, what)
		}
		if !said {
			said = true
			m.step("The machine is stopped; waiting in case it is rebooting")
		}
		if !m.sleep(ctx, max(m.e.o.PollInterval, 5*time.Millisecond)) {
			return waited, context.Cause(ctx)
		}
	}
}

// waitAgent makes sure the guest agent runs and answers. A VM's agent takes a
// while to come up after boot, so failures are retried until the boot
// timeout. A machine that is stopped meanwhile may be rebooting (a cloud image
// does that by itself during its first boot), so it is waited for; it fails
// when it stays stopped.
func (m *mc) waitAgent(ctx context.Context, timeout time.Duration) (incus.Agent, error) {
	deadline := time.Now().Add(timeout)
	m.step("Waiting for the agent")
	windows := false
	if inst := m.e.instanceFor(m.env, m.name); inst != nil && m.traits(inst).OS == agentapi.OSWindows {
		windows = true
		m.step("A Windows machine can take several minutes to answer at its first boot, and restarts itself while it sets up")
	}
	if inst := m.e.instanceFor(m.env, m.name); !windows && recordedIsolation(inst) != api.IsolationNone {
		go m.releaseBootWait(ctx) // the boot of a machine with no network would hold the agent's start for two minutes
	}
	since := time.Now()
	for {
		a, res, err := m.e.o.Agents.Ensure(ctx, m.inst)
		if err == nil {
			if res != nil && res.Info != nil && res.Info.ExeSHA256 != "" {
				m.recordAgent(ctx, res.Info.ExeSHA256)
			}
			if res != nil && res.Installed {
				m.e.log.Info("installed the guest agent", "instance", m.inst, "environment", m.env, "machine", m.name)
			}
			return a, nil
		}
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		if !incus.IsTransientAgentError(err) || incus.IsUnavailable(err) {
			// Retrying can't help: the guest refuses the agent, Incus refuses
			// the request, or Incus is away (the operation resumes later).
			return nil, fmt.Errorf("the guest agent can't be installed: %w", err)
		}
		if st, _, serr := m.status(ctx); serr == nil && st != iapi.Running && st != iapi.Ready {
			if _, serr := m.awaitRunning(ctx, since, "for its agent"); serr != nil {
				return nil, fmt.Errorf("%w (the last agent error: %v)", serr, err)
			}
			continue // it rebooted; ask again at once
		}
		if time.Now().After(deadline) {
			if windows {
				return nil, fmt.Errorf("gave up waiting for the guest agent to be installed and answer after %s; the last attempt failed: %w. "+
					"Windows needs Incus's own agent running in the machine first (the image must start it from the agent drive); "+
					"raise boot_timeout_seconds if the machine is only slow", timeout, err)
			}
			return nil, fmt.Errorf("gave up waiting for the guest agent to be installed and answer after %s; the last attempt failed: %w", timeout, err)
		}
		if !m.sleep(ctx, m.e.o.PollInterval) {
			return nil, ctx.Err()
		}
	}
}

func (m *mc) recordAgent(ctx context.Context, sum string) {
	if inst := m.e.instanceFor(m.env, m.name); inst != nil && inst.Config[machine.KeyAgent] == sum {
		return
	}
	if err := m.setKeys(ctx, map[string]string{machine.KeyAgent: sum}); err != nil {
		m.e.log.Debug("couldn't record the agent version", "instance", m.inst, "error", err)
	}
}

// waitReady waits until the guest reports itself booted, with its mounts and
// default route in place.
//
// A machine that hasn't been set up yet may carry the network settings of
// another machine: a box is packaged from a machine whose agent had stored
// them. Its first wait passes configured, which leaves those out (the agent
// would report their interfaces as missing for as long as they are); the wait
// after the machine's own network is configured checks everything.
func (m *mc) waitReady(ctx context.Context, a incus.Agent, mounts []string, route bool, timeout time.Duration, configured bool) error {
	deadline := time.Now().Add(timeout)
	m.step("Waiting for the network")
	var last []string
	since := time.Now()
	for {
		left := time.Until(deadline)
		q := min(max(left, time.Second), 10*time.Second)
		r, err := a.Ready(ctx, agentReadyQuery(q, mounts, route))
		if err == nil && (r.Ready || !configured && readyApartFromNetwork(r)) {
			return nil
		}
		if err == nil {
			last = r.Problems
		}
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if err != nil {
			// The guest may be rebooting (its mounts and network come back
			// with it). If it was, the agent installed just before may not
			// have survived, so it is made sure of again.
			if st, _, serr := m.status(ctx); serr == nil && st != iapi.Running && st != iapi.Ready {
				waited, werr := m.awaitRunning(ctx, since, "to become ready")
				if werr != nil {
					return fmt.Errorf("%w (the last error: %v)", werr, err)
				}
				if waited {
					m.step("The machine rebooted; checking its agent")
					if _, _, eerr := m.e.o.Agents.Ensure(ctx, m.inst); eerr != nil && ctx.Err() == nil {
						m.e.log.Debug("the agent could not be checked after a reboot", "instance", m.inst, "error", eerr)
					}
				}
				continue
			}
		}
		if time.Now().After(deadline) {
			if err != nil {
				return fmt.Errorf("the machine did not become ready within %s: %w", timeout, err)
			}
			if why := m.shareProblems(ctx, a); why != "" {
				return fmt.Errorf("the machine did not become ready within %s: %v (synced folders: %s)", timeout, last, why)
			}
			return fmt.Errorf("the machine did not become ready within %s: %v", timeout, last)
		}
		if !m.sleep(ctx, m.e.o.PollInterval) {
			return ctx.Err()
		}
	}
}

// readyApartFromNetwork is Ready without the agent's judgement of the
// interfaces it was told about: the boot, the mounts and the default route.
func readyApartFromNetwork(r *agentapi.Ready) bool {
	if !r.Boot.Done {
		return false
	}
	for _, mt := range r.Mounts {
		if !mt.Mounted {
			return false
		}
	}
	for _, p := range r.Problems {
		if !strings.HasPrefix(p, "network not ready:") && !strings.HasSuffix(p, "is not mounted") && !strings.HasPrefix(p, "boot not finished") {
			return false // the default route, or something new
		}
	}
	return true
}

func agentReadyQuery(timeout time.Duration, mounts []string, route bool) agentapi.ReadyQuery {
	return agentapi.ReadyQuery{Timeout: timeout, Mounts: mounts, DefaultRoute: route}
}

func cloneDevices(d map[string]map[string]string) map[string]map[string]string {
	if len(d) == 0 {
		return nil
	}
	out := make(map[string]map[string]string, len(d))
	for k, v := range d {
		out[k] = maps.Clone(v)
	}
	return out
}

func nilIfEmpty(d map[string]map[string]string) map[string]map[string]string {
	if len(d) == 0 {
		return nil
	}
	return d
}
