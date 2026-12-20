package vagrantcli

import (
	"bufio"
	"context"
	"fmt"
	"strings"

	"github.com/moriyoshi/wei/api"
)

// provisionSwitch is --[no-]provision.
type provisionSwitch struct {
	Provision *bool `negatable:"" help:"Enable or disable provisioning."`
}

// provisionOnly is --provision-with.
type provisionOnly struct {
	ProvisionWith []string `name:"provision-with" sep:"," placeholder:"x,y,z" help:"Run only these provisioners, named by name or type."`
}

// parallelSwitch is --[no-]parallel.
type parallelSwitch struct {
	Parallel *bool `negatable:"" help:"Work on machines at the same time (the default)."`
}

func (f parallelSwitch) on() bool { return f.Parallel == nil || *f.Parallel }

// machineArgs are the names or IDs of the machines a command acts on.
type machineArgs struct {
	Machines []string `arg:"" optional:"" name:"name|id" help:"Machine names or IDs; all machines of the project when none is given."`
}

// provisionFlags reads --provision, --no-provision and --provision-with.
func provisionFlags(provision *bool, with []string, def api.ProvisionMode) (provRequest, error) {
	r := provRequest{mode: def, only: cleanList(with)}
	if provision != nil {
		if *provision {
			r.mode = api.ProvisionAlways
		} else {
			r.mode = api.ProvisionNever
		}
	}
	if len(r.only) > 0 && provision != nil && !*provision {
		return r, usagef("--no-provision and --provision-with can't be used together")
	}
	return r, nil
}

func (s *session) machineTriggers(ts *targetSet, m *mapped, name string) []trigger {
	if m != nil {
		if pl := m.plan(name); pl != nil {
			return pl.Triggers
		}
	}
	return s.triggersFor(ts.Proj, ts.Cfg, name)
}

// fireFor runs the triggers of an action for each machine.
func (s *session) fireFor(ts *targetSet, m *mapped, when, action string, names []string) error {
	for _, n := range names {
		if err := s.fire(s.ctx, s.machineTriggers(ts, m, n), when, action, ts, n); err != nil {
			return err
		}
	}
	return nil
}

func apiNames(names []string) []api.Name {
	out := make([]api.Name, len(names))
	for i, n := range names {
		out[i] = api.Name(n)
	}
	return out
}

// --- up -------------------------------------------------------------------

// UpCmd is `up`.
type UpCmd struct {
	provisionSwitch
	provisionOnly
	parallelSwitch
	machineArgs
	DestroyOnError  *bool  `name:"destroy-on-error" negatable:"" help:"Destroy a machine made by this command if it fails to start (the default)."`
	Provider        string `hidden:"" placeholder:"PROVIDER" help:"Only \"incus\" exists."`
	InstallProvider *bool  `name:"install-provider" negatable:"" hidden:"" help:"Accepted; nothing is installed."`
}

func (c *UpCmd) Run(s *session) error {
	if c.Provider != "" && c.Provider != "incus" {
		return &exitError{Code: 1, Msg: fmt.Sprintf("the provider %q isn't available; the only provider is \"incus\"", c.Provider)}
	}
	return s.up(c)
}

func (s *session) up(p *UpCmd) error {
	req, err := provisionFlags(p.Provision, p.ProvisionWith, api.ProvisionAuto)
	if err != nil {
		return err
	}
	ts, err := s.targets(targetSpec{mode: autostartMachines, sendsSpec: true, creates: true, needsIncus: true}, p.Machines)
	if err != nil {
		return err
	}
	if len(ts.Selected) == 0 {
		s.ui.Say("No machine starts by itself: all have autostart: false. Name the machine to start it.")
		return nil
	}
	m, err := s.stage(ts)
	if err != nil {
		return err
	}
	if m != nil {
		defer m.cleanup()
	}
	names := ts.names()
	if err := s.fireFor(ts, m, "before", "up", names); err != nil {
		return err
	}
	if m != nil {
		if err := s.checkBoxes(s.ctx, ts, m, names); err != nil {
			return err
		}
		if err := s.send(s.ctx, ts, m); err != nil {
			return err
		}
	}
	created := map[string]bool{}
	for _, mi := range ts.Selected {
		created[mi.Name] = mi.created()
		s.ui.Say(fmt.Sprintf("Bringing machine '%s' up with 'incus' provider...", mi.Name))
	}
	parallel := p.on()
	segmented := needsSegments(m, names) && req.mode != api.ProvisionNever
	daemonReq := api.ProvisioningRequest{Machines: apiNames(names), Provision: req.mode, Only: req.only, Parallel: parallel}
	if segmented {
		daemonReq.Provision, daemonReq.Only = api.ProvisionNever, nil
	}
	var keep map[string]bool
	if m != nil {
		keep = m.KeepColor
	}
	_, err = s.runOp(func() (*clientOp, error) { return s.cl.Up(s.ctx, ts.Env, &daemonReq) }, newRenderer(s.ui, keep))
	if err == nil && segmented {
		err = s.provisionSegments(s.ctx, ts, m, names, req, parallel)
	}
	if err != nil {
		if p.DestroyOnError == nil || *p.DestroyOnError {
			s.destroyFailed(ts, names, created)
		}
		return err
	}
	for _, n := range names {
		if m != nil {
			if pl := m.plan(n); pl != nil && pl.Cfg.PostUpMessage != "" {
				s.ui.Info(n, "Post-up message:")
				s.ui.Say(pl.Cfg.PostUpMessage)
			}
		}
	}
	return s.fireFor(ts, m, "after", "up", names)
}

// stage maps the Vagrantfile of a command that sends it. A machine reached by
// ID has no Vagrantfile here: the daemon's stored spec is used as it is.
func (s *session) stage(ts *targetSet) (*mapped, error) {
	if ts.ByID {
		s.ui.WarnOnce("by-id", "", "A machine ID was given, so the daemon's stored configuration is used and the Vagrantfile isn't read; triggers and Ansible on the host are skipped. Run the command in the project's folder to include them.")
		return nil, nil
	}
	return s.prepare(ts, false)
}

// destroyFailed removes machines that this `up` created and that didn't come
// up. A machine that is running but whose provisioner failed stays: its
// output and its state are what the user needs to fix it.
func (s *session) destroyFailed(ts *targetSet, names []string, created map[string]bool) {
	if s.ctx.Err() != nil {
		return
	}
	ctx := context.WithoutCancel(s.ctx)
	var doomed []string
	for _, n := range names {
		if created[n] {
			continue
		}
		cur, err := s.cl.GetMachine(ctx, ts.Env, n)
		if err != nil || cur.State == api.StateNotCreated || cur.State == api.StateRunning {
			continue
		}
		doomed = append(doomed, n)
	}
	if len(doomed) == 0 {
		return
	}
	s.ui.Info("", fmt.Sprintf("Destroying %s, which this command created and which didn't start (--no-destroy-on-error keeps it).", joinNames(doomed)))
	op, err := s.cl.Destroy(ctx, ts.Env, &api.StoppingRequest{Machines: apiNames(doomed), Force: true, Parallel: true})
	if err == nil {
		_, err = s.wait(op, nil)
	}
	if err != nil {
		s.ui.Warn("", "Couldn't destroy it: "+s.explain(err))
	}
}

// --- reload, provision, resume --------------------------------------------

// ReloadCmd is `reload`.
type ReloadCmd struct {
	provisionSwitch
	provisionOnly
	machineArgs
}

func (c *ReloadCmd) Run(s *session) error {
	return s.restart(c.Provision, c.ProvisionWith, c.Machines, "reload", true)
}

// ResumeCmd is `resume`.
type ResumeCmd struct {
	provisionSwitch
	provisionOnly
	machineArgs
}

func (c *ResumeCmd) Run(s *session) error {
	return s.restart(c.Provision, c.ProvisionWith, c.Machines, "resume", false)
}

// restart is reload and resume: reload applies the Vagrantfile first.
func (s *session) restart(provision *bool, with, machines []string, action string, sends bool) error {
	req, err := provisionFlags(provision, with, api.ProvisionAuto)
	if err != nil {
		return err
	}
	ts, err := s.targets(targetSpec{mode: allMachines, sendsSpec: sends, needsIncus: true}, machines)
	if err != nil {
		return err
	}
	var m *mapped
	names := ts.names()
	if sends {
		// A machine that doesn't exist is named and left alone, as for halt.
		if names = s.createdNames(ts); len(names) == 0 {
			return nil
		}
		if m, err = s.stage(ts); err != nil {
			return err
		}
		if m != nil {
			defer m.cleanup()
		}
	}
	if !sends {
		// resume: only suspended machines; the rest are named and left alone
		var todo []string
		for _, mi := range ts.Selected {
			switch {
			case !mi.created():
				s.ui.Info(mi.Name, "The machine isn't created. Moving on...")
			case mi.State == api.StateSaved:
				todo = append(todo, mi.Name)
			default:
				s.ui.Info(mi.Name, "The machine isn't suspended. Moving on...")
			}
		}
		if names = todo; len(names) == 0 {
			return nil
		}
	}
	if err := s.fireFor(ts, m, "before", action, names); err != nil {
		return err
	}
	if sends && m != nil {
		if err := s.send(s.ctx, ts, m); err != nil {
			return err
		}
	}
	parallel := true
	segmented := needsSegments(m, names) && req.mode != api.ProvisionNever
	var keep map[string]bool
	if m != nil {
		keep = m.KeepColor
	}
	rend := newRenderer(s.ui, keep)
	if sends {
		r := api.ProvisioningRequest{Machines: apiNames(names), Provision: req.mode, Only: req.only, Parallel: parallel}
		if segmented {
			r.Provision, r.Only = api.ProvisionNever, nil
		}
		_, err = s.runOp(func() (*clientOp, error) { return s.cl.Reload(s.ctx, ts.Env, &r) }, rend)
	} else {
		_, err = s.runOp(func() (*clientOp, error) { return s.cl.Resume(s.ctx, ts.Env, names...) }, rend)
	}
	if err == nil && segmented {
		err = s.provisionSegments(s.ctx, ts, m, names, req, parallel)
	}
	if err == nil && !sends && (req.mode == api.ProvisionAlways || len(req.only) > 0) {
		// The daemon's resume doesn't provision; --provision asks for it.
		_, err = s.runOp(func() (*clientOp, error) {
			return s.cl.Provision(s.ctx, ts.Env, &api.ProvisionRequest{Machines: apiNames(names), Only: req.only, Parallel: parallel})
		}, rend)
	}
	if err != nil {
		return err
	}
	return s.fireFor(ts, m, "after", action, names)
}

// ProvisionCmd is `provision`.
type ProvisionCmd struct {
	provisionOnly
	machineArgs
}

func (c *ProvisionCmd) Run(s *session) error {
	req, err := provisionFlags(nil, c.ProvisionWith, api.ProvisionAlways)
	if err != nil {
		return err
	}
	ts, err := s.targets(targetSpec{mode: allMachines, sendsSpec: true, needsIncus: true}, c.Machines)
	if err != nil {
		return err
	}
	created := s.createdNames(ts)
	if len(created) == 0 {
		return nil
	}
	var notRunning []string
	for _, mi := range ts.Selected {
		if mi.created() && mi.State != api.StateRunning {
			notRunning = append(notRunning, mi.Name)
		}
	}
	if len(notRunning) > 0 {
		return failf("%s: the machine isn't running. Run `%s up` first.", joinNames(notRunning), s.a.Prog)
	}
	m, err := s.stage(ts)
	if err != nil {
		return err
	}
	if m != nil {
		defer m.cleanup()
	}
	names := created
	if err := s.fireFor(ts, m, "before", "provision", names); err != nil {
		return err
	}
	if m != nil {
		if err := s.send(s.ctx, ts, m); err != nil {
			return err
		}
	}
	parallel := true
	if needsSegments(m, names) {
		err = s.provisionSegments(s.ctx, ts, m, names, req, parallel)
	} else {
		var keep map[string]bool
		if m != nil {
			keep = m.KeepColor
		}
		_, err = s.runOp(func() (*clientOp, error) {
			return s.cl.Provision(s.ctx, ts.Env, &api.ProvisionRequest{Machines: apiNames(names), Only: req.only, Parallel: parallel})
		}, newRenderer(s.ui, keep))
	}
	if err != nil {
		return err
	}
	return s.fireFor(ts, m, "after", "provision", names)
}

// --- halt, suspend, destroy -----------------------------------------------

// createdNames splits the selection into machines that exist and the rest.
func (s *session) createdNames(ts *targetSet) []string {
	var out []string
	for _, mi := range ts.Selected {
		if mi.created() {
			out = append(out, mi.Name)
		} else {
			s.ui.Info(mi.Name, "The machine isn't created. Moving on...")
		}
	}
	return out
}

// HaltCmd is `halt`.
type HaltCmd struct {
	machineArgs
	Force bool `short:"f" help:"Cut the power instead of shutting down cleanly."`
}

func (p *HaltCmd) Run(s *session) error {
	ts, err := s.targets(targetSpec{mode: allMachines, needsIncus: true}, p.Machines)
	if err != nil {
		return err
	}
	names := s.createdNames(ts)
	if len(names) == 0 {
		return nil
	}
	if err := s.fireFor(ts, nil, "before", "halt", names); err != nil {
		return err
	}
	req := api.StoppingRequest{Machines: apiNames(names), Force: p.Force, Parallel: true}
	if _, err := s.runOp(func() (*clientOp, error) { return s.cl.Halt(s.ctx, ts.Env, &req) }, nil); err != nil {
		return err
	}
	return s.fireFor(ts, nil, "after", "halt", names)
}

// SuspendCmd is `suspend`.
type SuspendCmd struct {
	machineArgs
	AllGlobal bool `name:"all-global" short:"a" help:"Suspend every running machine of every project."`
}

func (p *SuspendCmd) Run(s *session) error {
	if p.AllGlobal {
		return s.suspendAll()
	}
	ts, err := s.targets(targetSpec{mode: allMachines, needsIncus: true}, p.Machines)
	if err != nil {
		return err
	}
	var names []string
	for _, mi := range ts.Selected {
		switch {
		case !mi.created():
			s.ui.Info(mi.Name, "The machine isn't created. Moving on...")
		case mi.State == api.StateRunning:
			names = append(names, mi.Name)
		default:
			s.ui.Info(mi.Name, "The machine isn't running. Moving on...")
		}
	}
	if len(names) == 0 {
		return nil
	}
	if err := s.fireFor(ts, nil, "before", "suspend", names); err != nil {
		return err
	}
	if _, err := s.runOp(func() (*clientOp, error) { return s.cl.Suspend(s.ctx, ts.Env, names...) }, nil); err != nil {
		return err
	}
	return s.fireFor(ts, nil, "after", "suspend", names)
}

// suspendAll is `suspend --all-global`.
func (s *session) suspendAll() error {
	if err := s.daemon(true); err != nil {
		return err
	}
	idx, err := s.globalIndex(s.ctx)
	if err != nil {
		return err
	}
	byEnv := map[string][]string{}
	for _, g := range idx {
		if g.Machine.State == api.StateRunning {
			byEnv[string(g.Env.Name)] = append(byEnv[string(g.Env.Name)], string(g.Machine.Name))
		}
	}
	if len(byEnv) == 0 {
		s.ui.Say("No machine is running.")
		return nil
	}
	var failed bool
	for _, env := range sortedKeys(byEnv) {
		names := byEnv[env]
		if _, err := s.runOp(func() (*clientOp, error) { return s.cl.Suspend(s.ctx, env, names...) }, nil); err != nil {
			s.ui.Error(s.explain(err))
			failed = true
		}
	}
	if failed {
		return &exitError{Code: 1}
	}
	return nil
}

// DestroyCmd is `destroy`.
type DestroyCmd struct {
	machineArgs
	parallelSwitch
	Force    bool `short:"f" help:"Destroy without asking."`
	Graceful bool `short:"g" help:"Shut the machine down cleanly before destroying it."`
}

func (p *DestroyCmd) Run(s *session) error {
	ts, err := s.targets(targetSpec{mode: allMachines, needsIncus: true}, p.Machines)
	if err != nil {
		return err
	}
	var names []string
	for _, mi := range ts.Selected {
		if !mi.created() {
			s.ui.Info(mi.Name, "The machine isn't created. Moving on...")
			continue
		}
		names = append(names, mi.Name)
	}
	if len(names) == 0 {
		return nil
	}
	if !p.Force {
		if !s.interactive() {
			return failf("Destroying needs a confirmation, and there is no terminal to ask on. Use -f (--force) to destroy without asking.")
		}
		var yes []string
		in := bufio.NewReader(s.a.Stdin)
		for _, n := range names {
			ok, err := s.confirm(in, fmt.Sprintf("    %s: Are you sure you want to destroy the '%s' machine%s? [y/N] ", n, n, s.logsNote(ts.Env, n)))
			if err != nil {
				return err
			}
			if ok {
				yes = append(yes, n)
			} else {
				s.ui.Info(n, "The machine will not be destroyed, since the confirmation was declined.")
			}
		}
		if len(yes) == 0 {
			return &exitError{Code: 1}
		}
		names = yes
	}
	if err := s.fireFor(ts, nil, "before", "destroy", names); err != nil {
		return err
	}
	req := api.StoppingRequest{Machines: apiNames(names), Force: !p.Graceful, Parallel: p.on()}
	if _, err := s.runOp(func() (*clientOp, error) { return s.cl.Destroy(s.ctx, ts.Env, &req) }, nil); err != nil {
		return err
	}
	return s.fireFor(ts, nil, "after", "destroy", names)
}

// confirm asks a yes or no question on the terminal; yes needs y or yes.
func (s *session) confirm(in *bufio.Reader, question string) (bool, error) {
	s.ui.Prompt(question)
	line, err := in.ReadString('\n')
	if err != nil && line == "" {
		s.ui.Prompt("\n")
		return false, nil
	}
	switch strings.ToLower(strings.TrimSpace(line)) {
	case "y", "yes":
		return true, nil
	}
	return false, nil
}
