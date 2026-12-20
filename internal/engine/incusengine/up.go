package incusengine

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	iapi "github.com/lxc/incus/v7/shared/api"

	"github.com/moriyoshi/wei/api"
	agentapi "github.com/moriyoshi/wei/internal/agent/api"
	"github.com/moriyoshi/wei/internal/box"
	"github.com/moriyoshi/wei/internal/catalog"
	"github.com/moriyoshi/wei/internal/incus"
	"github.com/moriyoshi/wei/internal/machine"
	"github.com/moriyoshi/wei/internal/state"
)

func bootTimeout(spec api.MachineSpec) time.Duration {
	s := spec.BootTimeoutSeconds
	if s <= 0 {
		s = api.DefaultBootTimeoutSeconds
	}
	return time.Duration(s) * time.Second
}

// WindowsBootTimeout is the boot timeout of a Windows machine whose spec leaves
// it at the default. A first boot runs the system's own set-up (drivers, a
// generalised image's specialize and OOBE passes) and restarts the guest more
// than once; five minutes is too short for that on a modest host.
const WindowsBootTimeout = 15 * time.Minute

// bootLimit is how long to wait for the guest of the machine: the spec's
// boot timeout, with a longer default for Windows (a value the spec has set to
// anything but the default is the user's and kept).
func (m *mc) bootLimit(spec api.MachineSpec, inst *iapi.InstanceFull) time.Duration {
	if inst == nil {
		inst = m.e.instanceFor(m.env, m.name)
	}
	t := bootTimeout(spec)
	if inst != nil && m.traits(inst).OS == agentapi.OSWindows && t == time.Duration(api.DefaultBootTimeoutSeconds)*time.Second {
		return WindowsBootTimeout
	}
	return t
}

// up brings a machine to running, set up and provisioned, continuing from
// whatever exists. Every step checks before it acts, so running `up` again
// after a failure, a cancel or a daemon restart picks up where things stopped.
func (m *mc) up(ctx context.Context, action api.OpAction, mode api.ProvisionMode, only []string) error {
	spec, owner, err := m.spec()
	if err != nil {
		return m.errf(err)
	}
	defer m.e.releaseClaims(m.inst)
	if err := m.e.requireReady(); err != nil {
		return m.errf(err)
	}
	m.applyLogsSetting(spec)
	m.applyTelemetrySetting(spec)
	inst, _, err := m.settled(ctx)
	if err != nil {
		return m.errf(err)
	}
	if inst != nil && inst.Config[machine.KeyCreating] != "" {
		// A create that the daemon's stop cut short: what Incus holds may be
		// incomplete, so it is made again.
		if err := m.discardUnfinished(ctx); err != nil {
			return m.errf(err)
		}
		inst = nil
	}
	if inst == nil {
		if inst, err = m.create(ctx, spec, owner); err != nil {
			return m.errf(err)
		}
	}
	// The host's USB devices that the Vagrantfile wishes (when the daemon honors them), before the machine starts.
	m.usbSyncSpec(ctx, spec)
	// A service of the catalog has its credentials before it starts: the guest's first boot reads them from the projected volume.
	svc := serviceRecordOf(inst)
	if svc != nil {
		if err := m.ensureServiceCredentials(ctx, spec, svc); err != nil {
			return m.errf(err)
		}
	}
	switch inst.StatusCode {
	case iapi.Running:
		m.step("Machine is already running")
		if inst.Config[machine.KeySuspend] == "true" {
			// Started from its saved state, but the daemon stopped before it
			// wrote that down.
			if err := m.setKeys(ctx, map[string]string{machine.KeySuspend: ""}); err != nil {
				return m.errf(err)
			}
		}
	case iapi.Frozen:
		m.step("Resuming machine")
		if err := m.state(ctx, iapi.InstanceStatePut{Action: "unfreeze"}); err != nil {
			return m.errf(err)
		}
	default:
		if err := m.startFromStopped(ctx, spec, owner); err != nil {
			return m.errf(err)
		}
		m.startedHere = true
	}
	a, err := m.settle(ctx, spec, owner)
	if err != nil {
		return m.errf(err)
	}
	if spec.EffectiveIsolation() == api.IsolationPeers {
		m.e.syncPeers(ctx, m.env, m.inst)
	}
	if svc != nil {
		if err := m.serviceFirstBoot(ctx, svc); err != nil {
			return m.errf(err)
		}
		// A machine that was set up takes its changed answers now (the box's configure step), and restarts its application when somebody asked.
		if err := m.serviceConfigure(ctx, svc); err != nil {
			return m.errf(err)
		}
		if err := m.serviceRestartAfterApply(ctx, svc); err != nil {
			return m.errf(err)
		}
	}
	return m.errf(m.provisionAll(ctx, a, spec, owner, action, mode, only))
}

// create makes the instance, stopped.
func (m *mc) create(ctx context.Context, spec api.MachineSpec, owner api.Owner) (*iapi.InstanceFull, error) {
	if spec.Type == api.MachineVM && !m.e.vmCapable() {
		return nil, errors.New("this host can't run virtual machines (no KVM or no QEMU in Incus); use type container or enable virtualisation")
	}
	// The image first: what it says (Windows, an agent disk, no secure boot)
	// goes into the instance's first configuration.
	ref, launched, err := m.e.launchedImage(ctx, m.env, spec)
	if err == nil && !launched && catalog.IsCatalogName(string(spec.Box)) {
		// A box of the catalog is built when it isn't here: a stage of this `up`.
		err = m.e.ensureCatalogBox(ctx, m.op, spec)
	}
	if err == nil && !launched {
		ref, err = m.e.resolveImage(ctx, spec)
	}
	if err != nil {
		return nil, err
	}
	m.image = m.e.imageTraits(ctx, ref)
	pl, err := m.planMachine(ctx, spec, owner, nil)
	if err != nil {
		return nil, err
	}
	release, err := m.e.holdNetworks(ctx, pl.nics)
	if err != nil {
		return nil, err
	}
	defer release(false)
	req := iapi.InstancesPost{Name: m.inst, Type: machine.InstanceType(spec.Type)}
	req.Config, req.Devices = pl.built.Config, pl.built.Devices
	req.Config[machine.KeySSH] = machine.Encode(pl.ssh)
	svc, err := m.e.serviceRecordFor(spec, m.env, m.inst)
	if err != nil {
		return nil, err
	}
	if svc != nil {
		req.Config[machine.KeyService] = machine.Encode(svc)
	}
	req.Config[machine.KeyCreating] = m.op.ID()
	req.Description = "wei " + m.env + "/" + m.name
	m.step("Creating machine from %s", spec.Box)
	err = m.incus().CreateInstance(ctx, req, ref, func(msg string, pct int) {
		if pct >= 0 {
			m.op.Progress(m.name, msg, pct)
		}
	})
	if err != nil && !incus.IsConflict(err) {
		m.discardPartial()
		release(true)
		return nil, wrap(fmt.Errorf("create the instance: %w", err))
	}
	// Short and not interruptible: left undone, the next start would throw the
	// finished instance away. One minute, not fifteen seconds: an Incus that makes
	// four instances at once on a loaded host took longer for this one write
	// (`privileged_synced_folder_ids` failed "Incus is not available: context deadline
	// exceeded" with the host busy; PROPOSED, the bound is a guess about a loaded Incus).
	cctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), time.Minute)
	defer cancel()
	if err := m.setKeys(cctx, map[string]string{machine.KeyCreating: ""}); err != nil {
		return nil, err
	}
	inst, _, err := m.current(cctx)
	if err != nil || inst == nil {
		return nil, fmt.Errorf("the instance was not created: %v", err)
	}
	m.e.refresh(ctx, m.inst)
	return inst, nil
}

// imageTraits reads what a local image says about its VM. A remote image can't
// be read without downloading it: the instance made from it is read once it
// exists, and the start that follows applies the traits then.
func (e *Engine) imageTraits(ctx context.Context, ref incus.ImageRef) machine.ImageTraits {
	if ref.Server != "" || ref.Fingerprint == "" {
		return machine.ImageTraits{}
	}
	img, err := e.o.Incus.GetImage(ctx, ref.Fingerprint)
	if err != nil || img == nil {
		return machine.ImageTraits{}
	}
	return machine.TraitsOfProps(img.Properties)
}

// discardUnfinished removes an instance whose create never completed. Incus
// may still be working on it, so the removal is retried until it lets go.
func (m *mc) discardUnfinished(ctx context.Context) error {
	m.step("Removing a machine whose creation was interrupted")
	deadline := time.Now().Add(transitionTimeout)
	for {
		err := m.incus().DeleteInstance(ctx, m.inst)
		if err == nil || incus.IsNotFound(err) {
			m.e.refresh(ctx, m.inst)
			return nil
		}
		if incus.IsUnavailable(err) || time.Now().After(deadline) {
			return wrap(fmt.Errorf("remove the machine whose creation was interrupted: %w", err))
		}
		if !m.sleep(ctx, max(m.e.o.PollInterval, 10*time.Millisecond)) {
			return context.Cause(ctx)
		}
	}
}

// discardPartial removes an instance a failed or cancelled create may have
// left behind, so the next `up` starts clean instead of finishing something
// Incus never completed. It only touches an instance that is ours, stopped and
// never set up; the create was this operation's, so nothing else is using it.
func (m *mc) discardPartial() {
	wait := 30 * time.Second
	if m.e.shutdown.Load() {
		wait = 5 * time.Second // the daemon is leaving; the next start finishes the job
	}
	ctx, cancel := context.WithTimeout(context.Background(), wait)
	defer cancel()
	inst, _, err := m.incus().GetInstance(ctx, m.inst)
	if err != nil || inst == nil {
		return
	}
	if _, _, ok := machine.Identity(inst.Config, m.inst); !ok || inst.StatusCode != iapi.Stopped || inst.Config[machine.KeySetup] != "" {
		return
	}
	if err := m.incus().DeleteInstance(ctx, m.inst); err != nil && !incus.IsNotFound(err) {
		m.e.log.Warn("couldn't remove an instance left by a failed create", "instance", m.inst, "error", err)
		return
	}
	m.e.refresh(ctx, m.inst)
}

func (e *Engine) vmCapable() bool {
	e.mu.Lock()
	defer e.mu.Unlock()
	return e.info.VMCapable
}

// resolveImage finds the image a box names: an image server's alias, or an
// image added earlier.
func (e *Engine) resolveImage(ctx context.Context, spec api.MachineSpec) (incus.ImageRef, error) {
	typ := box.ImageType(spec.Type)
	name := string(spec.Box)
	if err := box.CheckName(name); err != nil {
		return incus.ImageRef{}, err
	}
	if r, _, alias, ok := box.SplitRemote(name); ok {
		return incus.ImageRef{Server: r.URL, Protocol: r.Protocol, Alias: alias, Type: typ}, nil
	}
	alias := box.LocalAlias(name, spec.BoxVersion, spec.Type)
	if catalog.IsCatalogName(name) {
		cref, err := e.catalogRef(spec)
		if err != nil {
			return incus.ImageRef{}, err
		}
		name = cref.Entry.BoxName()
		alias = box.LocalAlias(name, cref.Version, spec.Type)
	}
	img, err := e.o.Incus.FindImage(ctx, alias, typ)
	if err != nil {
		if incus.IsNotFound(err) {
			v := ""
			if spec.BoxVersion != "" {
				v = " version " + spec.BoxVersion
			}
			return incus.ImageRef{}, fmt.Errorf("box %q%s (%s) has not been added; add it with `box add`, or use an image server name such as images:debian/13", name, v, spec.Type)
		}
		return incus.ImageRef{}, wrap(err)
	}
	return incus.ImageRef{Alias: alias, Fingerprint: img.Fingerprint, Type: typ}, nil
}

// startFromStopped applies the spec to a stopped instance and starts it.
// Configuration changes take effect here, as with Vagrant's reload.
func (m *mc) startFromStopped(ctx context.Context, spec api.MachineSpec, owner api.Owner) error {
	inst, _, err := m.current(ctx)
	if err != nil {
		return err
	}
	if inst == nil {
		return errors.New("the instance disappeared")
	}
	pl, err := m.planMachine(ctx, spec, owner, inst)
	if err != nil {
		return err
	}
	release, err := m.e.holdNetworks(ctx, pl.nics)
	if err != nil {
		return err
	}
	defer release(false)
	var oldBridges []string
	machine.Decode(inst.Config, machine.KeyBridges, &oldBridges)
	if err := m.apply(ctx, pl); err != nil {
		release(true)
		return err
	}
	var newBridges []string
	machine.Decode(pl.built.Config, machine.KeyBridges, &newBridges)
	var stale []string
	for _, b := range oldBridges {
		if !slices.Contains(newBridges, b) {
			stale = append(stale, b)
		}
	}

	put := iapi.InstanceStatePut{Action: "start"}
	if inst.Config[machine.KeySuspend] == "true" {
		m.step("Restoring the saved state")
		put.Stateful = true
	} else {
		m.step("Starting machine")
	}
	if err := retrySharedVolumeIdmap(ctx, func() { m.step("Waiting for another machine to let go of a volume they share") }, func() error { return m.state(ctx, put) }); err != nil {
		if inst.Config[machine.KeySuspend] == "true" && ctx.Err() == nil {
			// The saved state can't be restored (for example it was taken with
			// another configuration): start fresh rather than stay stuck.
			m.step("The saved state couldn't be restored (%v); booting normally", err)
			put.Stateful = false
			err = retrySharedVolumeIdmap(ctx, func() {}, func() error { return m.state(ctx, put) })
		}
		if err != nil {
			return fmt.Errorf("start the machine: %w", err)
		}
	}
	if err := m.setKeys(ctx, map[string]string{machine.KeySuspend: ""}); err != nil {
		return err
	}
	m.e.cleanupNetworks(ctx, stale)
	return nil
}

// apply writes the planned configuration to the stopped instance, leaving
// config and devices that aren't ours alone.
func (m *mc) apply(ctx context.Context, pl *plan) error {
	return m.update(ctx, func(put *iapi.InstancePut) {
		cfg, dev := machine.Merge(put.Config, put.Devices, pl.built)
		var rec machine.SSHRecord
		machine.Decode(put.Config, machine.KeySSH, &rec)
		rec.HostPort, rec.GuestPort = pl.ssh.HostPort, pl.ssh.GuestPort
		cfg[machine.KeySSH] = machine.Encode(rec)
		delete(cfg, machine.KeySetup) // a boot invalidates the guest set-up
		put.Config, put.Devices = cfg, dev
	})
}

// settle waits for the guest and sets up its network, user and folders. A
// container's folders need its user's uid, so the first pass may end with a
// restart to attach them.
func (m *mc) settle(ctx context.Context, spec api.MachineSpec, owner api.Owner) (incus.Agent, error) {
	for pass := 0; ; pass++ {
		a, restart, err := m.setupPass(ctx, spec, owner)
		if err != nil {
			return nil, err
		}
		if !restart {
			return a, nil
		}
		if pass >= 2 {
			return nil, errors.New("the machine needed to restart again after two restarts")
		}
		m.step("%s", m.restartWhy)
		if err := m.stop(ctx, false); err != nil {
			return nil, err
		}
		if err := m.startFromStopped(ctx, spec, owner); err != nil {
			return nil, err
		}
	}
}

func nicsOf(name string, spec api.MachineSpec) ([]machine.NICPlan, error) {
	var reqs []machine.PrivateRequest
	for _, n := range spec.Networks {
		if p := n.Private; p != nil {
			reqs = append(reqs, machine.PrivateRequest{IP: p.IP, Prefix: p.PrefixLength, AutoConfig: p.AutoConfig})
		}
	}
	return machine.PlanNICs(name, reqs)
}

// setupPass runs the guest-side set-up once.
func (m *mc) setupPass(ctx context.Context, spec api.MachineSpec, owner api.Owner) (a incus.Agent, restart bool, err error) {
	timeout := m.bootLimit(spec, nil)
	isVM := spec.Type == api.MachineVM
	inst, _, err := m.current(ctx)
	if err != nil || inst == nil {
		return nil, false, errors.Join(errors.New("the instance disappeared"), err)
	}
	var guest machine.GuestRecord
	haveGuest := machine.Decode(inst.Config, machine.KeyGuest, &guest)
	folders, err := machine.PlanFoldersFor(spec, m.traits(inst).OS)
	if err != nil {
		return nil, false, err
	}
	if m.traits(inst).OS == agentapi.OSWindows {
		// The shared volumes the machine is a member of are mounted by our agent like its folders; they are never needed to boot.
		vf, err := m.volumeFolders(ctx)
		if err != nil {
			return nil, false, err
		}
		folders = append(folders, vf...)
	}
	var mounts []string
	var optional []machine.FolderPlan // the machine can go on without these
	if isVM || haveGuest {
		for _, f := range folders {
			if f.Optional {
				optional = append(optional, f)
				continue
			}
			mounts = append(mounts, f.MountPoint())
		}
	}
	hash := machine.SpecHash(spec, owner)
	done := inst.Config[machine.KeySetup] == hash

	if a, err = m.waitAgent(ctx, timeout); err != nil {
		return nil, false, err
	}
	if m.traits(inst).OS == agentapi.OSWindows {
		// Our agent mounts the host's folders (Incus's mounts nothing there), so
		// it is told which, before the wait for the mounts below.
		if err := m.setShares(ctx, a, folders, owner); err != nil {
			return nil, false, err
		}
	}
	// An isolated machine has no network to wait for, and its boot would wait for one for two minutes: the agent is told
	// first, so that it stops that wait.
	var caps []string
	if spec.EffectiveIsolation() != api.IsolationNone {
		caps = agentCaps(ctx, a)
		cfg, err := m.guestNetwork(spec, inst, caps)
		if err != nil {
			return nil, false, err
		}
		m.step("Configuring the isolated network")
		if _, err := a.SetNetwork(ctx, cfg); err != nil {
			return nil, false, fmt.Errorf("configure the guest network: %w", err)
		}
	}
	if err := m.waitReady(ctx, a, mounts, hasHostNIC(inst), timeout, done); err != nil {
		return nil, false, err
	}
	notes, err := m.optionalFolders(ctx, a, optional)
	if err != nil {
		return nil, false, err
	}
	if err := m.setKeys(ctx, map[string]string{machine.KeyNotes: encodeNotes(notes)}); err != nil {
		return nil, false, err
	}
	if done {
		restart, err := m.signInStep(ctx, a, spec, inst)
		if restart {
			m.restartWhy = signInRestartWhy
		}
		return a, restart, err
	}

	cfg, err := m.guestNetwork(spec, inst, caps)
	if err != nil {
		return nil, false, err
	}
	m.step("Configuring the network")
	if _, err := a.SetNetwork(ctx, cfg); err != nil {
		return nil, false, fmt.Errorf("configure the guest network: %w", err)
	}
	if err := m.waitReady(ctx, a, mounts, hasHostNIC(inst), timeout, true); err != nil {
		return nil, false, err
	}

	windows := m.traits(inst).OS == agentapi.OSWindows
	var pub string
	if !windows { // the agent is the way in; no key is placed on a Windows machine
		if pub, err = m.e.ensureKey(m.inst); err != nil {
			return nil, false, fmt.Errorf("create the SSH key: %w", err)
		}
	}
	user := spec.SSH.User
	if user == "" {
		user = api.DefaultSSHUser
	}
	m.step("Creating user %s", user)
	claim := len(folders) > 0 && machine.IDsUnmapped(spec.Type, inst.ExpandedConfig)
	st, err := m.setUser(ctx, a, spec, owner, user, pub, haveGuest, guest, claim)
	if err != nil {
		return nil, false, fmt.Errorf("create the guest user: %w", err)
	}
	newGuest := machine.GuestRecord{Name: st.Name, UID: st.UID, GID: st.GID, Home: st.Home, Shell: st.Shell}
	ssh := sshRecord(inst, st)
	if windows {
		ssh = windowsSSHRecord(inst)
	}
	if err := m.recordGuest(ctx, spec, newGuest, ssh); err != nil {
		return nil, false, err
	}
	if !isVM && len(folders) > 0 && !haveGuest {
		m.restartWhy = "Restarting to attach synced folders"
		return nil, true, nil
	}
	if err := m.setKeys(ctx, map[string]string{machine.KeySetup: hash}); err != nil {
		return nil, false, err
	}
	restart, err = m.signInStep(ctx, a, spec, inst)
	if err != nil {
		return nil, false, err
	}
	if restart {
		m.restartWhy = signInRestartWhy
	}
	return a, restart, nil
}

// hasHostNIC reports whether the instance has a network card besides ours,
// which is where the default route comes from.
func hasHostNIC(inst *iapi.InstanceFull) bool {
	for n, d := range inst.ExpandedDevices {
		if d["type"] == "nic" && !strings.HasPrefix(n, machine.DevicePrefix) {
			return true
		}
	}
	return false
}

// setUser creates the SSH user. claim is set where the host's ids reach the
// guest as they are (a VM, a privileged container) and there are synced
// folders: the files then belong to the SSH user only if it has the owner's
// ids, so the agent is asked to give it those, moving the image's own account
// out of the way where it has them. A container whose ids are mapped needs no
// such thing: raw.idmap shows the owner as whatever id the user got.
//
// Only at the set-up that creates the user. One that exists keeps its ids
// (a machine set up before is never reshuffled), and if they are not the
// owner's the output says so.
func (m *mc) setUser(ctx context.Context, a incus.Agent, spec api.MachineSpec, owner api.Owner, user, pub string, have bool, g machine.GuestRecord, claim bool) (*agentUserStatus, error) {
	keys := append([]string{pub}, spec.SSH.AuthorizedKeys...)
	req := agentUserRequest{Name: user, Sudo: true, AuthorizedKeys: keys, SSH: true}
	if pub == "" {
		// A Windows machine: an account without a stored password, a member
		// of Administrators (what sudo means there). No ids, keys or SSH.
		return a.SetUser(ctx, agentUserRequest{Name: user, Sudo: true})
	}
	switch {
	case have:
		req.UID, req.GID = &g.UID, &g.GID
		if claim && (g.UID != owner.UID || g.GID != owner.GID) {
			m.step("Warning: user %s was set up with ids %d:%d, not the synced folders' owner's %d:%d, and set-up never changes an existing user's ids, so it may not be able to write to the folders. Destroy the machine and run `up` again to give it the owner's ids", user, g.UID, g.GID, owner.UID, owner.GID)
		}
	case claim:
		// Root's ids are never asked for: the SSH user must not become root,
		// or share root's group.
		req.TakeIDs = true
		if owner.UID > 0 {
			uid := owner.UID
			req.UID = &uid
		}
		if owner.GID > 0 {
			gid := owner.GID
			req.GID = &gid
		}
	}
	st, err := a.SetUser(ctx, req)
	if err != nil && !have && req.TakeIDs {
		m.step("The owner's ids couldn't be given to %s (%v); using other ids", user, err)
		req.UID, req.GID, req.TakeIDs = nil, nil, false
		st, err = a.SetUser(ctx, req)
		if err == nil {
			st.Notes = nil
		}
	}
	if err == nil && claim && !have {
		m.reportIDs(st, owner, user)
	}
	return st, err
}

// reportIDs says what became of the owner's ids: what the agent did to get
// them, and, if the user doesn't have them, that the synced folders are not
// its to write.
func (m *mc) reportIDs(st *agentUserStatus, owner api.Owner, user string) {
	for _, n := range st.Notes {
		m.step("%s", capital(n))
	}
	switch {
	case owner.UID == 0:
		m.step("Warning: the synced folders belong to root on the host, so they do in the machine; %s (uid %d) never takes root's ids and may not be able to write to them", user, st.UID)
	case st.UID != owner.UID:
		m.step("Warning: the synced folders' files belong to uid %d in the machine, but %s is uid %d, so it may not be able to write to them (see above for why)", owner.UID, user, st.UID)
	case owner.GID == 0 || st.GID != owner.GID:
		m.step("The synced folders' files belong to group %d in the machine, not %s's group %d; %s owns them, so it can write where the owner can, but not where only the group may", owner.GID, user, st.GID, user)
	}
}

func capital(s string) string {
	if s == "" {
		return s
	}
	return strings.ToUpper(s[:1]) + s[1:]
}

// windowsSSHRecord is the SSH record of a Windows machine: there is no SSH
// server of ours, and the machine says why instead of showing a failure.
func windowsSSHRecord(inst *iapi.InstanceFull) machine.SSHRecord {
	var rec machine.SSHRecord
	machine.Decode(inst.Config, machine.KeySSH, &rec)
	rec.Server, rec.GuestPort = false, 0
	rec.HostKeys = nil
	rec.Detail = "a Windows machine has no SSH server of ours; use `wei ssh` (a terminal through the agent), run, and file transfers"
	return rec
}

func sshRecord(inst *iapi.InstanceFull, st *agentUserStatus) machine.SSHRecord {
	return sshRecordOf(inst, st.SSH)
}

// sshRecordOf is the SSH record the instance gets from what the guest agent says of its SSH server (at the set-up, at a
// provision, or from the agent's watch). The host port is the one the record had; Detail says what the guest has, and what
// to do when there is no server (sshWhy adds how the machine finds one that appears).
func sshRecordOf(inst *iapi.InstanceFull, s agentapi.SSHState) machine.SSHRecord {
	var rec machine.SSHRecord
	machine.Decode(inst.Config, machine.KeySSH, &rec)
	rec.HostKeys = s.HostKeys
	rec.GuestPort = s.Port
	if rec.GuestPort == 0 {
		rec.GuestPort = 22
	}
	rec.Installed = s.Available
	switch {
	case s.Running:
		rec.Server, rec.Detail = true, "SSH server running"
	case s.Available:
		rec.Server, rec.Detail = false, "the guest's SSH server is installed but isn't running"
		if s.Detail != "" {
			rec.Detail += " (" + s.Detail + ")"
		}
	default:
		rec.Server = false
		rec.Detail = "the guest has no SSH server (sshd is not installed). Install one in the machine, for example " +
			"`apt-get install -y openssh-server` in a shell provisioner"
	}
	return rec
}

// sameSSHRecord says that two records tell the same: what the daemon forwards and what a person is told.
func sameSSHRecord(a, b machine.SSHRecord) bool {
	return a.HostPort == b.HostPort && a.GuestPort == b.GuestPort && a.Server == b.Server && a.Installed == b.Installed &&
		a.Detail == b.Detail && slices.Equal(a.HostKeys, b.HostKeys)
}

// recordGuest stores the user and SSH details on the instance and keeps the
// container's SSH proxy device in step.
func (m *mc) recordGuest(ctx context.Context, spec api.MachineSpec, g machine.GuestRecord, ssh machine.SSHRecord) error {
	return m.update(ctx, func(put *iapi.InstancePut) {
		put.Config[machine.KeyGuest] = machine.Encode(g)
		put.Config[machine.KeySSH] = machine.Encode(ssh)
		if spec.Type == api.MachineVM {
			return
		}
		if put.Devices == nil {
			put.Devices = map[string]map[string]string{}
		}
		if ssh.Server && ssh.HostPort > 0 {
			put.Devices[machine.DevSSH] = machine.ProxyDevice(sshListenIP, ssh.HostPort, "tcp", ssh.GuestPort)
		} else {
			delete(put.Devices, machine.DevSSH)
		}
	})
}

// openPorts are the guest ports of the forwarded ports, for the firewall of a
// Windows machine to let through. A VM forwards only TCP.
func openPorts(ports []machine.PortRecord) []agentapi.PortRule {
	var out []agentapi.PortRule
	for _, p := range ports {
		if p.Protocol != "tcp" && p.Protocol != "" {
			continue
		}
		r := agentapi.PortRule{Port: p.Guest, Protocol: "tcp"}
		if p.Guest > 0 && p.Guest <= 65535 && !slices.Contains(out, r) {
			out = append(out, r)
		}
	}
	return out
}

// setShares tells the agent of a Windows machine which folders of the host to
// mount, by the tags Incus gave the devices. The mounts come later: waitReady,
// asked for the mount points, waits for them.
func (m *mc) setShares(ctx context.Context, a incus.Agent, folders []machine.FolderPlan, owner api.Owner) error {
	sa, ok := a.(incus.ShareAgent)
	if !ok {
		for _, f := range folders {
			if f.Volume == "" {
				return errors.New("synced folders: the agent of this machine can't mount folders")
			}
		}
		return nil // only volumes: they are optional, and the notes say why they are not mounted
	}
	cfg := agentapi.ShareConfig{Shares: []agentapi.Share{}}
	for _, f := range folders {
		cfg.Shares = append(cfg.Shares, agentapi.Share{Tag: f.Tag(), MountPoint: f.Mount, UID: owner.UID, GID: owner.GID})
	}
	m.step("Mounting the synced folders and volumes")
	if _, err := sa.SetShares(ctx, cfg); err != nil {
		return fmt.Errorf("synced folders and volumes: %w", err)
	}
	return nil
}

// shareProblems says why shares are not mounted, in the agent's words, for the
// message of a machine that did not become ready.
func (m *mc) shareProblems(ctx context.Context, a incus.Agent) string {
	sa, ok := a.(incus.ShareAgent)
	if !ok {
		return ""
	}
	st, err := sa.Shares(ctx)
	if err != nil || st == nil {
		return ""
	}
	var parts []string
	for _, s := range st.Shares {
		if !s.Mounted && s.Error != "" {
			parts = append(parts, s.MountPoint+": "+s.Error)
		}
	}
	return strings.Join(parts, "; ")
}

// optionalFolderWait is how long a folder that the machine can go without is
// waited for. It is not the boot timeout: a missing driver is known at once,
// and a slow mount is not worth a quarter of an hour of `up`.
var optionalFolderWait = 60 * time.Second

func encodeNotes(notes []string) string {
	if len(notes) == 0 {
		return ""
	}
	return machine.Encode(notes)
}

// optionalFolders waits for the folders that don't have to be there, and says
// in a note, for each that could not be mounted, why. `up` goes on without it.
// The agent that can't mount folders at all is a note too.
func (m *mc) optionalFolders(ctx context.Context, a incus.Agent, optional []machine.FolderPlan) ([]string, error) {
	if len(optional) == 0 {
		return nil, nil
	}
	sa, ok := a.(incus.ShareAgent)
	if !ok {
		return m.noteOptional(optional, "the agent of this machine can't mount folders"), nil
	}
	deadline := time.Now().Add(optionalFolderWait)
	for {
		st, err := sa.Shares(ctx)
		var missing []machine.FolderPlan
		why := map[string]string{}
		if err != nil {
			missing = optional
			for _, f := range optional {
				why[f.Tag()] = err.Error()
			}
		} else {
			state := map[string]agentapi.ShareState{}
			for _, s := range st.Shares {
				state[s.Tag] = s
			}
			for _, f := range optional {
				if s := state[f.Tag()]; !s.Mounted {
					missing = append(missing, f)
					why[f.Tag()] = s.Error
				}
			}
		}
		if len(missing) == 0 {
			return nil, nil
		}
		if !time.Now().Before(deadline) {
			var notes []string
			for _, f := range missing {
				notes = append(notes, m.noteOptional([]machine.FolderPlan{f}, why[f.Tag()])...)
			}
			return notes, nil
		}
		if !m.sleep(ctx, m.e.o.PollInterval) {
			return nil, ctx.Err()
		}
	}
}

func (m *mc) noteOptional(folders []machine.FolderPlan, why string) []string {
	var notes []string
	for _, f := range folders {
		if why == "" {
			why = "the guest says nothing more"
		}
		n := fmt.Sprintf("%s is not mounted, and the machine goes on without it: %s", f.Describe(), why)
		m.step("Warning: %s", n)
		notes = append(notes, n)
	}
	return notes
}

// applyLogsSetting makes the spec's `logs` the value in force when it says one:
// a person's choice made since is forgotten. A spec that says nothing leaves what
// a person chose.
func (m *mc) applyLogsSetting(spec api.MachineSpec) {
	if spec.Logs == nil {
		return
	}
	cleared := false
	_, err := m.e.o.Store.SetChoices(m.env, m.name, func(c state.MachineChoices) state.MachineChoices {
		if c.Logs != nil {
			cleared = true
			c.Logs, c.LogsFromStart = nil, false
		}
		return c
	})
	if err != nil {
		m.e.log.Warn("could not apply the logs setting of the spec", "environment", m.env, "machine", m.name, "error", err)
		return
	}
	if cleared && m.e.logs != nil {
		m.step("Logs are %s, as the Vagrantfile says", map[bool]string{true: "on", false: "off"}[*spec.Logs])
		m.e.logs.poke()
	}
}

// idmapConflictFor and idmapConflictEvery bound how long a start waits for another machine to let go of a volume the two share.
var (
	idmapConflictFor   = 2 * time.Minute
	idmapConflictEvery = 2 * time.Second
)

// isIdmapConflict says whether err is Incus refusing to mount a volume for a container whose id map is not the one another running container has
// it mounted with.
func isIdmapConflict(err error) bool {
	return err != nil && strings.Contains(err.Error(), "Idmaps of container") && strings.Contains(err.Error(), "are not identical")
}

// retrySharedVolumeIdmap runs start, and runs it again while Incus says that a volume the machine shares is mounted by a running container with another
// id map. Found on a real Incus (`volumes_vagrantfile`): machines that share a volume restart one after the other to attach their synced folders, whose
// raw.idmap changes the map; the first to restart finds the other still running with the old one. The other stops for its own restart in a moment, and
// then the start goes through. waiting is called once, at the first conflict.
func retrySharedVolumeIdmap(ctx context.Context, waiting func(), start func() error) error {
	deadline := time.Now().Add(idmapConflictFor)
	told := false
	for {
		err := start()
		if !isIdmapConflict(err) || ctx.Err() != nil || time.Now().After(deadline) {
			return err
		}
		if !told {
			told = true
			waiting()
		}
		select {
		case <-ctx.Done():
			return err
		case <-time.After(idmapConflictEvery):
		}
	}
}
