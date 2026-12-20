package vagrantcli

import (
	"bufio"
	"context"
	"fmt"
	"maps"
	"slices"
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
	parameterFlags
	// EnablePlugins are plugins that ship with the daemon, turned on in the environment before its machines start (cmd_up_plugins.go).
	EnablePlugins   []string `name:"enable-plugin" placeholder:"NAME" help:"Turn on a plugin that ships with the daemon (see 'plugin list') in the environment before its machines start (repeatable). Its manifest and permissions are printed and asked for first, before anything is made; --yes accepts them. It never turns on another plugin the plugin needs (gossip needs certs): add that one too."`
	Yes             bool     `name:"yes" short:"y" help:"Accept the permissions of the plugins --enable-plugin names without asking: you have read what this command prints."`
	RestartApp      *bool    `name:"restart-app" negatable:"" help:"Restart the application of a machine whose box needs that for a changed setting, without asking (--no-restart-app: never, and don't ask). By default it asks on a terminal, and does not restart without one."`
	DestroyOnError  *bool    `name:"destroy-on-error" negatable:"" help:"Destroy a machine made by this command if it fails to start (the default)."`
	Provider        string   `hidden:"" placeholder:"PROVIDER" help:"Only \"incus\" exists."`
	InstallProvider *bool    `name:"install-provider" negatable:"" hidden:"" help:"Accepted; nothing is installed."`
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
		if err := s.answerParameters(ts, m, p.parameterFlags); err != nil {
			return err
		}
	} else if len(p.Parameters) > 0 || p.AskAll {
		return usagef("-P and --ask-all give answers to the Vagrantfile's machines, and a machine ID was given, so the Vagrantfile isn't read")
	}
	// The plugins are read and accepted before anything is made, so that a no leaves nothing behind.
	plugins, err := s.planPlugins(ts.Env, p.EnablePlugins, p.Yes)
	if err != nil {
		return err
	}
	names := ts.names()
	if err := s.fireCommand(ts, "before", "up"); err != nil {
		return err
	}
	// The boxes are fetched and the specification is sent once, before the
	// machines' own triggers, which run around each machine's part below.
	if m != nil {
		if err := s.checkBoxes(s.ctx, ts, m, names); err != nil {
			return err
		}
		if err := s.send(s.ctx, ts, m); err != nil {
			return err
		}
	}
	// On the environment's specification and before the first machine starts: the plugin's relays are there from the machine's first boot.
	if err := s.enablePlugins(ts.Env, plugins); err != nil {
		return err
	}
	created := map[string]bool{}
	for _, mi := range ts.Selected {
		created[mi.Name] = mi.created()
		s.ui.Say(fmt.Sprintf("Bringing machine '%s' up with 'incus' provider...", mi.Name))
	}
	parallel := p.on()
	var keep map[string]bool
	if m != nil {
		keep = m.KeepColor
	}
	err = s.aroundEach(ts, m, "up", names, parallel, func(part []string) error {
		segmented := needsSegments(m, part) && req.mode != api.ProvisionNever
		daemonReq := api.ProvisioningRequest{Machines: apiNames(part), Provision: req.mode, Only: req.only, Parallel: parallel, RestartApp: p.RestartApp != nil && *p.RestartApp}
		if segmented {
			daemonReq.Provision, daemonReq.Only = api.ProvisionNever, nil
		}
		if _, err := s.runOp(func() (*clientOp, error) { return s.cl.Up(s.ctx, ts.Env, &daemonReq) }, newRenderer(s.ui, keep)); err != nil {
			return err
		}
		if segmented {
			if err := s.provisionSegments(s.ctx, ts, m, part, req, parallel); err != nil {
				return err
			}
		}
		if err := s.afterUp(ts, part, p.RestartApp); err != nil {
			return err
		}
		for _, n := range part {
			if m != nil {
				if pl := m.plan(n); pl != nil && pl.Cfg.PostUpMessage != "" {
					s.ui.Info(n, "Post-up message:")
					s.ui.Say(pl.Cfg.PostUpMessage)
				}
			}
		}
		return nil
	})
	if err != nil {
		if p.DestroyOnError == nil || *p.DestroyOnError {
			s.destroyFailed(ts, names, created)
		}
		return err
	}
	return s.fireCommand(ts, "after", "up")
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
	if err := s.fireCommand(ts, "before", action); err != nil {
		return err
	}
	if sends && m != nil {
		if err := s.send(s.ctx, ts, m); err != nil {
			return err
		}
	}
	parallel := true
	var keep map[string]bool
	if m != nil {
		keep = m.KeepColor
	}
	err = s.aroundEach(ts, m, action, names, parallel, func(part []string) error {
		segmented := needsSegments(m, part) && req.mode != api.ProvisionNever
		rend := newRenderer(s.ui, keep)
		var err error
		if sends {
			r := api.ProvisioningRequest{Machines: apiNames(part), Provision: req.mode, Only: req.only, Parallel: parallel}
			if segmented {
				r.Provision, r.Only = api.ProvisionNever, nil
			}
			_, err = s.runOp(func() (*clientOp, error) { return s.cl.Reload(s.ctx, ts.Env, &r) }, rend)
		} else {
			_, err = s.runOp(func() (*clientOp, error) { return s.cl.Resume(s.ctx, ts.Env, part...) }, rend)
		}
		if err == nil && segmented {
			err = s.provisionSegments(s.ctx, ts, m, part, req, parallel)
		}
		if err == nil && !sends && (req.mode == api.ProvisionAlways || len(req.only) > 0) {
			// The daemon's resume doesn't provision; --provision asks for it.
			_, err = s.runOp(func() (*clientOp, error) {
				return s.cl.Provision(s.ctx, ts.Env, &api.ProvisionRequest{Machines: apiNames(part), Only: req.only, Parallel: parallel})
			}, rend)
		}
		return err
	})
	if err != nil {
		return err
	}
	return s.fireCommand(ts, "after", action)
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
	if err := s.fireCommand(ts, "before", "provision"); err != nil {
		return err
	}
	if m != nil {
		if err := s.send(s.ctx, ts, m); err != nil {
			return err
		}
	}
	parallel := true
	var keep map[string]bool
	if m != nil {
		keep = m.KeepColor
	}
	err = s.aroundEach(ts, m, "provision", names, parallel, func(part []string) error {
		if needsSegments(m, part) {
			return s.provisionSegments(s.ctx, ts, m, part, req, parallel)
		}
		_, err := s.runOp(func() (*clientOp, error) {
			return s.cl.Provision(s.ctx, ts.Env, &api.ProvisionRequest{Machines: apiNames(part), Only: req.only, Parallel: parallel})
		}, newRenderer(s.ui, keep))
		return err
	})
	if err != nil {
		return err
	}
	return s.fireCommand(ts, "after", "provision")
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
	if err := s.fireCommand(ts, "before", "halt"); err != nil {
		return err
	}
	err = s.aroundEach(ts, nil, "halt", names, true, func(part []string) error {
		req := api.StoppingRequest{Machines: apiNames(part), Force: p.Force, Parallel: true}
		_, err := s.runOp(func() (*clientOp, error) { return s.cl.Halt(s.ctx, ts.Env, &req) }, nil)
		return err
	})
	if err != nil {
		return err
	}
	return s.fireCommand(ts, "after", "halt")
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
	if err := s.fireCommand(ts, "before", "suspend"); err != nil {
		return err
	}
	err = s.aroundEach(ts, nil, "suspend", names, true, func(part []string) error {
		_, err := s.runOp(func() (*clientOp, error) { return s.cl.Suspend(s.ctx, ts.Env, part...) }, nil)
		return err
	})
	if err != nil {
		return err
	}
	return s.fireCommand(ts, "after", "suspend")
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
		s.volumesNote(ts, names)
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
	if err := s.fireCommand(ts, "before", "destroy"); err != nil {
		return err
	}
	err = s.aroundEach(ts, nil, "destroy", names, p.on(), func(part []string) error {
		req := api.StoppingRequest{Machines: apiNames(part), Force: !p.Graceful, Parallel: p.on()}
		_, err := s.runOp(func() (*clientOp, error) { return s.cl.Destroy(s.ctx, ts.Env, &req) }, nil)
		return err
	})
	if err != nil {
		return err
	}
	return s.fireCommand(ts, "after", "destroy")
}

// volumesNote warns, before `destroy` asks, that destroying these machines leaves the environment with none and so deletes its volumes
// (docs/volumes.md): the daemon removes an environment's volumes with its last machine. A plugin's data stays, and a machine's own
// parameters volume goes with its machine whatever else is left, so neither is named. Nothing is said when the volumes can't be listed.
func (s *session) volumesNote(ts *targetSet, names []string) {
	if s.cl == nil || !ts.EnvKnown {
		return
	}
	for _, m := range ts.All {
		if m.created() && !slices.Contains(names, m.Name) {
			return
		}
	}
	vs, err := s.cl.Volumes(s.ctx, ts.Env)
	if err != nil {
		return
	}
	var lost []string
	for _, v := range vs {
		if api.PluginOfSource(v.Source) != "" || (v.Source == api.CatalogVolumeSource && strings.HasSuffix(string(v.Name), "-parameters")) {
			continue
		}
		lost = append(lost, string(v.Name))
	}
	s.staysNote(ts, vs)
	if len(lost) == 0 {
		return
	}
	msg := "No machine of the environment will be left, so its volume %s is deleted too, with the files in it. To keep it, leave at least one machine."
	if len(lost) > 1 {
		msg = "No machine of the environment will be left, so its volumes %s are deleted too, with the files in them. To keep them, leave at least one machine."
	}
	s.ui.Warn("", fmt.Sprintf(msg, joinNames(lost)))
}

// staysNote says, before `destroy` asks, that a launched environment with a plugin on or a plugin's data is not forgotten with its last
// machine: it stays, with the plugin and its data, until `wei env remove`. An ordinary environment always stays, and a launched one
// with no plugin is forgotten, so neither is told anything. Nothing is said when the plugins can't be listed.
func (s *session) staysNote(ts *targetSet, vs []api.Volume) {
	env, err := s.cl.GetEnvironment(s.ctx, ts.Env)
	if err != nil || env.LaunchedFrom == "" {
		return
	}
	names := map[string]bool{}
	for _, v := range vs {
		if p := api.PluginOfSource(v.Source); p != "" {
			names[p] = true
		}
	}
	if ps, err := s.cl.Plugins(s.ctx, ts.Env); err == nil {
		for _, p := range ps {
			if p.Enabled {
				names[string(p.Name)] = true
			}
		}
	}
	if len(names) == 0 {
		return
	}
	list := slices.Sorted(maps.Keys(names))
	s.ui.Warn("", fmt.Sprintf("The environment stays, with the plugin %s and its data, until you remove it with `wei env remove %s`, which stops the plugin and deletes its data.", joinNames(list), ts.Env))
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
