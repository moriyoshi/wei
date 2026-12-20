package vagrantcli

import (
	"errors"
	"fmt"
	"time"

	"github.com/moriyoshi/wei/api"
	"github.com/moriyoshi/wei/client"
	"github.com/moriyoshi/wei/internal/logtext"
)

// AgentCmd is `agent`: where the replacing of the guest agents by the daemon's own stands (docs/guest-agent.md).
type AgentCmd struct {
	Status AgentStatusCmd `cmd:"" default:"withargs" help:"Shows the guest agent of the machines: its version and whether it is being updated."`
	Update AgentUpdateCmd `cmd:"" help:"Updates the guest agent of the machines now, whatever the automatic-update settings say."`
}

type AgentStatusCmd struct{ machineArgs }

func (c *AgentStatusCmd) Run(s *session) error {
	ts, err := s.targets(targetSpec{mode: allMachines}, c.Machines)
	if err != nil {
		return err
	}
	sel := ts.Selected
	if !ts.Explicit {
		sel = ts.All
	}
	w := 0
	for _, m := range sel {
		w = max(w, len(m.Name))
	}
	for _, m := range sel {
		if s.ui.mr {
			continue
		}
		a := (*api.AgentInfo)(nil)
		if m.Server != nil {
			a = m.Server.Agent
		}
		s.ui.Say(fmt.Sprintf("%-*s  %s", max(w, 12), m.Name, describeAgent(a, time.Now())))
	}
	for _, m := range sel {
		if !s.ui.mr {
			break
		}
		a := (*api.AgentInfo)(nil)
		if m.Server != nil {
			a = m.Server.Agent
		}
		if a == nil || a.Update == nil {
			s.ui.Record(m.Name, "agent-update-state", "none")
			continue
		}
		s.ui.Record(m.Name, "agent-update-state", string(a.Update.State))
		s.ui.Record(m.Name, "agent-update-reason", string(a.Update.Reason))
		s.ui.Record(m.Name, "agent-version", a.RunningVersion)
		s.ui.Record(m.Name, "daemon-version", a.Version)
	}
	return nil
}

// describeAgent is one line about a machine's agent.
func describeAgent(a *api.AgentInfo, now time.Time) string {
	if a == nil {
		return "no agent (the machine is not running)"
	}
	var ver string
	switch {
	case a.RunningVersion != "" && a.RunningVersion != a.Version:
		ver = fmt.Sprintf("agent %s, daemon %s", a.RunningVersion, a.Version)
	default:
		ver = "agent " + a.Version
	}
	if a.Update == nil {
		if a.Current {
			return ver + ": current"
		}
		return ver + ": out of date"
	}
	return ver + ": " + describeAgentUpdate(*a.Update, now)
}

// describeAgentUpdate is a sentence about the state of an update.
func describeAgentUpdate(u api.AgentUpdate, now time.Time) string {
	next := ""
	if u.NextTryAt != nil {
		next = " Next try at " + u.NextTryAt.Local().Format("15:04") + "."
	}
	detail := ""
	if u.Detail != "" {
		detail = ": " + logtext.Visible(u.Detail)
	}
	switch u.State {
	case api.AgentUpdateCurrent:
		return "current"
	case api.AgentUpdateUpdating:
		return "being updated now"
	case api.AgentUpdateDisabled:
		return "out of date; automatic updates are off (`agent update` does it now)"
	case api.AgentUpdateUnreachable:
		return "unreachable" + detail + "." + next
	case api.AgentUpdateFailed:
		return "update failed" + detail + "." + next + " (`agent update` tries now)"
	}
	switch u.Reason {
	case api.AgentReasonJobs:
		return fmt.Sprintf("out of date; the update waits for %d job(s) to finish", u.Jobs)
	case api.AgentReasonOperation:
		return "out of date; the update waits for an operation on the machine to end"
	case api.AgentReasonWindowsTerminal:
		return "out of date; the update waits for the terminal on the machine to close (`agent update --force` goes on)"
	case api.AgentReasonHoldoff:
		return "out of date; the daemon left it alone for a while." + next
	}
	return "out of date; the update is about to start"
}

type AgentUpdateCmd struct {
	machineArgs
	Force bool `help:"Go on although a terminal is open on a Windows machine (the update may end it)."`
}

func (c *AgentUpdateCmd) Run(s *session) error {
	ts, err := s.targets(targetSpec{mode: allMachines}, c.Machines)
	if err != nil {
		return err
	}
	sel := ts.Selected
	if !ts.Explicit {
		sel = ts.All
	}
	failed := false
	for _, m := range sel {
		if m.Server == nil || m.State != api.StateRunning {
			if ts.Explicit {
				s.ui.Say(fmt.Sprintf("%s: not running, nothing to update.", m.Name))
				failed = true
			}
			continue
		}
		st, err := s.cl.UpdateAgent(s.ctx, ts.Env, m.Name, c.Force)
		var ce *client.Error
		switch {
		case errors.As(err, &ce) && ce.Code == api.CodeTerminalOpen:
			s.ui.Say(fmt.Sprintf("%s: %s Run it again with --force.", m.Name, logtext.Visible(ce.Message)))
			failed = true
		case errors.As(err, &ce) && ce.StatusCode == 501:
			return failf("This daemon does not update guest agents.")
		case err != nil:
			return err
		default:
			s.ui.Say(fmt.Sprintf("%s: %s", m.Name, describeAgentUpdate(st, time.Now())))
		}
	}
	if failed {
		return &exitError{Code: 1}
	}
	return nil
}
