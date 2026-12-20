package vagrantcli

import (
	"bufio"
	"fmt"
	"strings"

	"github.com/moriyoshi/wei/api"
)

// AppCmd is `app`: the application that a machine's box launches (a database, a cluster), whose settings a Vagrantfile can change later.
type AppCmd struct {
	Status  AppStatusCmd  `cmd:"" default:"withargs" help:"Shows whether the applications of the machines wait for a restart to use a changed setting."`
	Restart AppRestartCmd `cmd:"" help:"Restarts the application of the machines now, and waits until it answers again."`
}

// pendingNames is the names of the parameters that wait for a restart, as one line.
func pendingNames(lc *api.MachineLifecycle) string {
	var names []string
	for _, p := range lc.Pending {
		names = append(names, p.Name)
	}
	return strings.Join(names, ", ")
}

type AppStatusCmd struct{ machineArgs }

func (c *AppStatusCmd) Run(s *session) error {
	ts, err := s.targets(targetSpec{mode: allMachines}, c.Machines)
	if err != nil {
		return err
	}
	sel := ts.Selected
	if !ts.Explicit {
		sel = ts.All
	}
	w := 12
	for _, m := range sel {
		w = max(w, len(m.Name))
	}
	for _, m := range sel {
		var lc *api.MachineLifecycle
		if m.Server != nil {
			lc = m.Server.Lifecycle
		}
		state, pending := "no application of a box", ""
		switch {
		case lc == nil:
		case !lc.Supported:
			state = "the guest agent can't say (update it: agent update)"
		case m.Server.State != api.StateRunning:
			state = "the machine is not running"
		default:
			state = "up to date"
			if lc.Launcher != nil {
				state = fmt.Sprintf("%s, up to date", lc.Launcher.State)
			}
			if lc.Phase != "" && lc.Phase != api.LifecyclePhaseIdle {
				state = strings.ReplaceAll(lc.Phase, "_", " ")
			}
			if len(lc.Pending) > 0 {
				pending = pendingNames(lc)
				state = "restart pending for " + pending
			}
		}
		if s.ui.mr {
			s.ui.Record(m.Name, "app-state", state)
			s.ui.Record(m.Name, "restart-pending", pending)
			continue
		}
		s.ui.Say(fmt.Sprintf("%-*s  %s", w, m.Name, state))
	}
	return nil
}

type AppRestartCmd struct{ machineArgs }

func (c *AppRestartCmd) Run(s *session) error {
	ts, err := s.targets(targetSpec{mode: allMachines, needsIncus: true}, c.Machines)
	if err != nil {
		return err
	}
	if len(ts.Selected) == 0 {
		return usagef("name a machine: no machine of the project was found")
	}
	for _, m := range ts.Selected {
		if !m.created() {
			s.ui.Info(m.Name, "The machine isn't created. Moving on...")
			continue
		}
		s.ui.Info(m.Name, "Restarting the application...")
		if _, err := s.runOp(func() (*clientOp, error) { return s.cl.RestartApp(s.ctx, ts.Env, m.Name) }, nil); err != nil {
			return err
		}
	}
	return nil
}

// afterUp says which applications wait for a restart after an `up`, and asks on a terminal whether to restart them now. With --restart-app
// the daemon already did it; with --no-restart-app, or without a terminal, nothing is restarted and the answer is the line "restart pending"
// (the exit status stays 0: the files and the configure steps are applied, and the person decides when the application restarts).
func (s *session) afterUp(ts *targetSet, names []string, flag *bool) error {
	if flag != nil && *flag {
		return nil
	}
	var in *bufio.Reader
	for _, n := range names {
		cur, err := s.cl.GetMachine(s.ctx, ts.Env, n)
		if err != nil || cur.Lifecycle == nil || len(cur.Lifecycle.Pending) == 0 {
			continue
		}
		list := pendingNames(cur.Lifecycle)
		if s.ui.mr {
			s.ui.Record(n, "restart-pending", list)
			continue
		}
		if flag == nil && s.interactive() {
			if in == nil {
				in = bufio.NewReader(s.a.Stdin)
			}
			s.ui.Info(n, "The application runs with the old value of "+list+".")
			yes, err := s.confirm(in, fmt.Sprintf("Restart the application on %s now? [y/N] ", n))
			if err != nil {
				return err
			}
			if yes {
				if _, err := s.runOp(func() (*clientOp, error) { return s.cl.RestartApp(s.ctx, ts.Env, n) }, nil); err != nil {
					return err
				}
				continue
			}
		}
		s.ui.Info(n, fmt.Sprintf("Restart pending: the application runs with the old value of %s. Run `%s app restart %s` when it suits you.", list, s.a.Prog, n))
	}
	return nil
}
