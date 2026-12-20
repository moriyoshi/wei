package vagrantcli

import (
	"fmt"
	"os"
	"sort"
	"strconv"
	"strings"
	"text/tabwriter"

	"github.com/moriyoshi/wei/api"
	"github.com/moriyoshi/wei/internal/mcpcmd"
	"github.com/moriyoshi/wei/internal/product"
	"github.com/moriyoshi/wei/internal/uicmd"
)

// stateShort and stateLong describe machine states in Vagrant's words.
func stateShort(st api.MachineState) string {
	switch st {
	case api.StateNotCreated:
		return "not created"
	case api.StatePoweroff:
		return "poweroff"
	case api.StateSaved:
		return "saved"
	case api.StateError:
		return "error"
	}
	return string(st)
}

func (s *session) stateLong(st api.MachineState) string {
	p := s.a.Prog
	switch st {
	case api.StateNotCreated:
		return fmt.Sprintf("The machine hasn't been created. Run `%s up` to create and start it.", p)
	case api.StateRunning:
		return fmt.Sprintf("The machine is running. `%s halt` stops it, `%s suspend` pauses it; `%s up` starts it again.", p, p, p)
	case api.StatePoweroff:
		return fmt.Sprintf("The machine is stopped. Run `%s up` to start it again.", p)
	case api.StateSaved:
		return fmt.Sprintf("The machine is suspended. Run `%s resume` to continue it.", p)
	case api.StateError:
		return fmt.Sprintf("The machine is in an error state. `%s status` shows the error; `%s up` retries, `%s destroy` removes it.", p, p, p)
	}
	return ""
}

// StatusCmd is `status`.
type StatusCmd struct{ machineArgs }

func (c *StatusCmd) Run(s *session) error {
	ts, err := s.targets(targetSpec{mode: allMachines}, c.Machines)
	if err != nil {
		return err
	}
	if err := s.fireCommand(ts, "before", "status"); err != nil {
		return err
	}
	if err := c.show(s, ts); err != nil {
		return err
	}
	return s.fireCommand(ts, "after", "status")
}

func (c *StatusCmd) show(s *session, ts *targetSet) error {
	sel := ts.Selected
	if !ts.Explicit {
		sel = ts.All
	}
	s.ui.Record("", "provider-name", "incus")
	s.ui.Say("Current machine states:")
	s.ui.Say("")
	w := 0
	for _, m := range sel {
		w = max(w, len(m.Name))
	}
	var busy, stale, orphans []string
	// Which machines are public on the internet through Tailscale Funnel: said wherever the machine is shown. A daemon with the feature off,
	// or an older one, says nothing.
	ov, ovErr := s.cl.Tailnet(s.ctx)
	public := map[string][]api.TailnetFunnelRule{}
	if ovErr == nil && ov.Configured {
		for _, m := range ov.Machines {
			if string(m.Environment) == ts.Env && len(m.Funnel) > 0 {
				public[string(m.Machine)] = m.Funnel
			}
		}
	}
	for _, m := range sel {
		short := stateShort(m.State)
		if s.ui.mr {
			if ovErr == nil && ov.Configured {
				s.ui.Record(m.Name, "tailnet-public", fmt.Sprint(len(public[m.Name]) > 0))
			}
			s.ui.Record(m.Name, "metadata", "provider", "incus")
			s.ui.Record(m.Name, "state", string(m.State))
			s.ui.Record(m.Name, "state-human-short", short)
			s.ui.Record(m.Name, "state-human-long", s.stateLong(m.State))
		} else {
			note := ""
			if !m.InConfig && ts.Cfg != nil {
				note = "  (no longer in the Vagrantfile)"
				orphans = append(orphans, m.Name)
			}
			s.ui.Say(fmt.Sprintf("%-*s  %s (incus)%s", max(w, 25), m.Name, short, note))
			for _, r := range public[m.Name] {
				s.ui.Say(fmt.Sprintf("%-*s    PUBLIC on the internet: %s (%s)", max(w, 25), "", strings.TrimSuffix(r.URL, "/"), funnelStateWords(r)))
			}
		}
		if m.Server != nil {
			if m.Server.Operation != "" {
				busy = append(busy, fmt.Sprintf("%s (operation %s)", m.Name, m.Server.Operation))
			}
			if m.Server.SpecPending {
				stale = append(stale, m.Name)
			}
			if m.Server.Error != "" && !s.ui.mr {
				s.ui.Say(fmt.Sprintf("%-*s    error: %s", max(w, 25), "", m.Server.Error))
			}
			if m.Server.SSH != nil && s.ui.mr {
				s.ui.Record(m.Name, "ssh-server", string(m.Server.SSH.State))
			}
			if sv := m.Server.Service; sv != nil {
				if s.ui.mr {
					s.ui.Record(m.Name, "service", string(sv.State))
					s.ui.Record(m.Name, "service-connection", sv.Connection)
				} else {
					vol := ""
					if sv.Credentials != nil {
						vol = " (the password is in the volume " + sv.Credentials.Volume + ")"
					}
					s.ui.Say(fmt.Sprintf("%-*s    service: %s %s is %s; connect with %s%s", max(w, 25), "", sv.Entry, sv.Version, sv.State, sv.Connection, vol))
				}
			}
			if lc := m.Server.Lifecycle; lc != nil && len(lc.Pending) > 0 {
				names := pendingNames(lc)
				if s.ui.mr {
					s.ui.Record(m.Name, "restart-pending", names)
				} else {
					s.ui.Say(fmt.Sprintf("%-*s    restart pending: the application runs with the old value of %s (%s app restart %s)", max(w, 25), "", names, s.a.Prog, m.Name))
				}
			}
			if txt := licenseWords(m.Server.WindowsLicense); txt != "" {
				if s.ui.mr {
					s.ui.Record(m.Name, "windows-license", txt)
				} else {
					s.ui.Say(fmt.Sprintf("%-*s    Windows: %s", max(w, 25), "", txt))
				}
			}
		}
	}
	if s.ui.mr {
		return nil
	}
	s.ui.Say("")
	if len(sel) == 0 {
		s.ui.Say("No machine is known: none was started from this folder, and the Vagrantfile didn't give any.")
	}
	if len(sel) == 1 {
		s.ui.Say(s.stateLong(sel[0].State))
	} else if len(sel) > 1 {
		s.ui.Say(fmt.Sprintf("This project has %d machines. The list above shows each one's state; `%s status NAME` explains one.", len(sel), s.a.Prog))
	}
	if ovErr == nil && ov.Configured {
		// A daemon that has the feature off, or is older, says nothing here.
		in := map[string]bool{}
		for _, m := range sel {
			in[m.Name] = true
		}
		for _, m := range ov.Machines {
			if string(m.Environment) == ts.Env && in[string(m.Machine)] {
				addr := m.IP4
				if addr == "" {
					addr = m.Node
					if m.Assigned != "" {
						addr = m.Assigned
					}
				}
				s.ui.Say(fmt.Sprintf("Tailnet: %s is a member as %s (%s).", m.Machine, addr, tailnetStateWords(m.State)))
			}
		}
	}
	if len(busy) > 0 {
		s.ui.Say(fmt.Sprintf("Busy: %s. Watch one with `%s operation ID`.", strings.Join(busy, ", "), s.a.Prog))
	}
	if len(stale) > 0 {
		s.ui.Say(fmt.Sprintf("The Vagrantfile has changed since %s was started; `%s reload` applies the changes.", strings.Join(stale, ", "), s.a.Prog))
	}
	if len(orphans) > 0 {
		s.ui.Say(fmt.Sprintf("%s is no longer in the Vagrantfile but still exists; `%s destroy NAME` removes it.", strings.Join(orphans, ", "), s.a.Prog))
	}
	return nil
}

// licenseWords is what `status` says of a Windows evaluation ("evaluation, 12 days left"), or "" for any other machine.
func licenseWords(l *api.WindowsLicense) string {
	if l == nil || !l.Evaluation {
		return ""
	}
	switch {
	case l.Expired:
		return "evaluation, expired"
	case l.DaysLeft == nil:
		return "evaluation"
	case *l.DaysLeft == 0:
		return "evaluation, less than a day left"
	case *l.DaysLeft == 1:
		return "evaluation, 1 day left"
	}
	return fmt.Sprintf("evaluation, %d days left", *l.DaysLeft)
}

// GlobalStatusCmd is `global-status`.
type GlobalStatusCmd struct {
	Prune bool `help:"Forget projects whose folder is gone and that have no machines."`
}

func (c *GlobalStatusCmd) Run(s *session) error {
	if err := s.daemon(false); err != nil {
		return err
	}
	envs, err := s.cl.ListEnvironments(s.ctx)
	if err != nil {
		return err
	}
	type row struct{ id, name, state, dir string }
	var rows []row
	var stale []api.Environment // no machine left, folder gone
	for _, e := range envs {
		live := false
		for _, m := range e.Machines {
			if m.State == api.StateNotCreated {
				continue
			}
			live = true
			dir := string(e.ProjectPath)
			if dir == "" {
				dir = "launched from " + string(e.LaunchedFrom)
			}
			rows = append(rows, row{machineID(string(e.Name), string(m.Name)), string(m.Name), stateShort(m.State), dir})
		}
		// Only an environment with a project folder that is gone can be stale:
		// one launched from a box has no folder, and must never be forgotten.
		if e.ProjectPath == "" {
			continue
		}
		if _, err := os.Stat(string(e.ProjectPath)); !live && os.IsNotExist(err) {
			stale = append(stale, e)
		}
	}
	sort.SliceStable(rows, func(i, j int) bool { return rows[i].dir < rows[j].dir })
	if s.ui.mr {
		s.ui.Record("", "metadata", "machine-count", strconv.Itoa(len(rows)))
		for i, r := range rows {
			n := strconv.Itoa(i + 1)
			s.ui.Record("", "metadata", "machine-id-"+n, r.id)
			s.ui.Record("", "metadata", "provider-name-"+n, "incus")
			s.ui.Record("", "metadata", "machine-name-"+n, r.name)
			s.ui.Record("", "metadata", "machine-home-"+n, r.dir)
			s.ui.Record("", "metadata", "machine-state-"+n, r.state)
		}
	} else {
		var tw strings.Builder
		w := tabwriter.NewWriter(&tw, 0, 0, 2, ' ', 0)
		fmt.Fprintln(w, "id\tname\tprovider\tstate\tdirectory")
		for _, r := range rows {
			fmt.Fprintf(w, "%s\t%s\t%s\t%s\t%s\n", r.id, r.name, "incus", r.state, r.dir)
		}
		_ = w.Flush()
		lines := strings.Split(strings.TrimRight(tw.String(), "\n"), "\n")
		s.ui.Say(lines[0])
		s.ui.Say(strings.Repeat("-", max(len(lines[0]), 72)))
		for _, l := range lines[1:] {
			s.ui.Say(l)
		}
		s.ui.Say("")
		s.ui.Say("This lists the machines of every project known to the daemon. Use an ID with a command to reach a machine from any folder, for example `" + s.a.Prog + " ssh ID`.")
		if len(stale) > 0 {
			s.ui.Say("")
			s.ui.Say(fmt.Sprintf("%s have no machines and no folder any more; `%s global-status --prune` forgets them.", plural(len(stale), "project", "projects"), s.a.Prog))
		}
	}
	if c.Prune {
		for _, e := range stale {
			// Data is not removed by a clean-up: the volumes of a project that is gone stay, under its name, until a person deletes them.
			// The data of a plugin is not a person's: it is deleted with the environment, and the daemon refuses a keep that has nothing of
			// a person's to keep, so the choice is only sent when there is.
			vs, err := s.cl.Volumes(s.ctx, string(e.Name))
			if err == nil {
				if hasPersonsVolume(vs) {
					err = s.cl.RemoveEnvironment(s.ctx, string(e.Name), "keep")
				} else {
					err = s.cl.DeleteEnvironment(s.ctx, string(e.Name))
				}
			}
			if err != nil {
				s.ui.Warn("", fmt.Sprintf("couldn't forget %s (%s): %s", e.Name, e.ProjectPath, s.explain(err)))
				continue
			}
			if hasPersonsVolume(vs) {
				s.ui.Info("", fmt.Sprintf("Forgot the project %s, whose folder %s is gone. Volumes it had are kept: `%s volume list --env %s`.", e.Name, e.ProjectPath, s.a.Prog, e.Name))
			} else {
				s.ui.Info("", fmt.Sprintf("Forgot the project %s, whose folder %s is gone.", e.Name, e.ProjectPath))
			}
			if n := pluginsOf(vs); len(n) > 0 {
				s.ui.Info("", fmt.Sprintf("The data of the plugin %s was deleted with it.", strings.Join(n, ", ")))
			}
		}
	}
	return nil
}

// PortCmd is `port`.
type PortCmd struct {
	machineArgs
	Guest string `placeholder:"PORT" help:"Print only the host port that forwards this guest port."`
}

func (c *PortCmd) Run(s *session) error {
	ts, err := s.targets(targetSpec{mode: oneMachine}, c.Machines)
	if err != nil {
		return err
	}
	name := ts.Selected[0].Name
	if !ts.Selected[0].created() {
		return failf("%s: the machine isn't created. Run `%s up` first.", name, s.a.Prog)
	}
	m, err := s.cl.GetMachine(s.ctx, ts.Env, name)
	if err != nil {
		return err
	}
	if g := c.Guest; g != "" {
		want, err := strconv.Atoi(g)
		if err != nil {
			return usagef("--guest needs a port number, not %q", g)
		}
		for _, pm := range m.Ports {
			if pm.Guest == want {
				s.ui.Record(name, "forwarded_port", strconv.Itoa(pm.Guest), strconv.Itoa(pm.Host))
				if !s.ui.mr {
					s.ui.Say(strconv.Itoa(pm.Host))
				}
				return nil
			}
		}
		return failf("%s: guest port %d isn't forwarded.", name, want)
	}
	if len(m.Ports) == 0 {
		s.ui.Say("No ports are forwarded for this machine.")
		return nil
	}
	s.ui.Say("The forwarded ports of the machine are listed below. A host port may differ from the Vagrantfile's if it was taken and auto_correct moved it.")
	s.ui.Say("")
	for _, pm := range m.Ports {
		proto := ""
		if pm.Protocol == api.ProtocolUDP {
			proto = "/udp"
		}
		if s.ui.mr {
			s.ui.Record(name, "forwarded_port", strconv.Itoa(pm.Guest), strconv.Itoa(pm.Host))
			continue
		}
		s.ui.Say(fmt.Sprintf("%6d%s (guest) => %d (host)", pm.Guest, proto, pm.Host))
	}
	return nil
}

// VersionCmd is `version`.
type VersionCmd struct{}

func (c *VersionCmd) Run(s *session) error {
	s.ui.Say("Installed Version: " + s.a.Version)
	s.ui.Record("", "version-installed", s.a.Version)
	if s.ui.mr {
		return nil
	}
	if err := s.daemon(false); err == nil {
		s.ui.Say(fmt.Sprintf("Daemon: %s %s (API %s, Incus %s)", product.DaemonName, s.server.Version, s.server.APIVersion, s.server.Host.IncusVersion))
		s.ui.Record("", "version-daemon", s.server.Version)
	}
	return nil
}

// UICmd is `ui`: the daemon's own ui command, which parses its own options.
type UICmd struct {
	Args []string `arg:"" optional:"" help:"Options of the daemon's ui command; see ui -h."`
}

func (c *UICmd) Run(s *session) error {
	args := c.Args
	hasSocket := false
	for _, a := range args {
		hasSocket = hasSocket || strings.HasPrefix(a, "--socket") || strings.HasPrefix(a, "-socket")
	}
	if !hasSocket {
		args = append([]string{"--socket", s.socketPath()}, args...)
	}
	env := uicmd.RealEnv()
	env.Prog = s.a.Prog
	env.Getenv = s.a.Getenv
	code := uicmd.Run(s.ctx, args, s.a.Stdout, s.a.Stderr, env)
	if code != 0 {
		return &exitError{Code: code}
	}
	return nil
}

// MCPCmd is the daemon's `mcp` command (internal/mcpcmd): the MCP server that AI clients start, and
// the commands for its tokens. It parses its own options. Standard output is protocol (or a token),
// so nothing here writes to it.
type MCPCmd struct {
	Args []string `arg:"" optional:"" help:"[--socket PATH] [token create|list|revoke ...]; see mcp help."`
}

func (c *MCPCmd) Run(s *session) error {
	env := mcpcmd.RealEnv()
	env.Prog = s.a.Prog
	env.Getenv = s.a.Getenv
	if s.a.Stdin != nil {
		env.Stdin = s.a.Stdin
	}
	args := c.Args
	if v := s.g.Socket; v != "" { // --socket before the command
		args = append([]string{"--socket", v}, args...)
	}
	code := mcpcmd.Run(s.ctx, args, s.a.Stdout, s.a.Stderr, env)
	if code != 0 {
		return &exitError{Code: code}
	}
	return nil
}

// ValidateCmd is `validate`.
type ValidateCmd struct {
	IgnoreProvider bool `name:"ignore-provider" short:"p" help:"Accepted; the provider is always checked."`
}

func (c *ValidateCmd) Run(s *session) error {
	ts := &targetSet{}
	proj, err := s.project()
	if err != nil {
		return s.noProjectError()
	}
	ts.Proj = proj
	if ts.Cfg, err = s.config(true); err != nil {
		return err
	}
	m, err := s.prepare(ts, true)
	if err != nil {
		return err
	}
	m.cleanup()
	s.ui.Say("The Vagrantfile is valid: " + plural(len(ts.Cfg.Machines), "machine", "machines") + ".")
	return nil
}
