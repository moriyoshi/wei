package vagrantcli

import (
	"fmt"
	"strings"
	"time"

	"github.com/moriyoshi/wei/api"
	"github.com/moriyoshi/wei/client"
)

// ChangesCmd is `changes`: the daemon's change log, what the Activity page of the web UI lists.
type ChangesCmd struct {
	Env     string        `name:"env" help:"Only this environment (default: every environment, also one that has been forgotten)."`
	Machine string        `name:"machine" help:"Only the entries of this machine of --env."`
	Kind    []string      `name:"kind" help:"Only this kind: operation, volume, egress-rule, ssh-server, service, usb, lifecycle, plugin, incus-config, funnel or peer-rule. Can be repeated."`
	By      string        `name:"by" help:"Only the changes of this class of actor: person, vagrantfile, machine (a program in a machine asked) or daemon."`
	Since   time.Duration `name:"since" help:"Only the last so long, for example 2h or 30m."`
	Lines   int           `short:"n" name:"lines" default:"50" help:"How many of the last entries (at most 500)."`
}

func (c *ChangesCmd) Run(s *session) error {
	for _, k := range c.Kind {
		if k != api.ChangeOperation && k != api.ChangeVolume && k != api.ChangeEgressRule && k != api.ChangeSSHServer && k != api.ChangeService && k != api.ChangeUSB && k != api.ChangeLifecycle && k != api.ChangePlugin && k != api.ChangeIncusConfig && k != api.ChangeFunnel && k != api.ChangePeerRule {
			return fmt.Errorf("--kind: %q is not a kind of change (operation, volume, egress-rule, ssh-server, service, usb, lifecycle, plugin, incus-config, funnel or peer-rule)", k)
		}
	}
	if c.Machine != "" && c.Env == "" {
		return usagef("--machine needs --env: a machine is named in an environment")
	}
	if c.By != "" && !api.ValidChangeByClass(c.By) {
		return fmt.Errorf("--by: %q is not a class of actor (person, vagrantfile, machine or daemon)", c.By)
	}
	if err := s.daemon(false); err != nil {
		return err
	}
	return s.printChanges(client.ChangesQuery{Environment: c.Env, Machine: c.Machine, Kinds: c.Kind, By: c.By, Limit: min(max(c.Lines, 1), 500)}, c.Since)
}

// printChanges lists a page of the change log, the oldest of it first (the newest is at the bottom, as in a log).
func (s *session) printChanges(q client.ChangesQuery, since time.Duration) error {
	if since > 0 {
		q.Since = time.Now().Add(-since)
	}
	list, err := s.cl.Changes(s.ctx, q)
	if err != nil {
		return err
	}
	if len(list.Entries) == 0 {
		s.ui.Say("The change log has nothing that matches.")
		return nil
	}
	for i := len(list.Entries) - 1; i >= 0; i-- {
		e := list.Entries[i]
		if s.ui.mr {
			s.ui.Record(e.Time.UTC().Format(time.RFC3339), "change", e.Environment, e.Kind, e.Action, e.Subject, e.By, e.Outcome, e.Detail, e.Operation)
			continue
		}
		s.ui.Say(changeLine(e))
	}
	return nil
}

func changeLine(e api.ChangeEntry) string {
	when := e.Time.Local().Format("15:04:05")
	if time.Since(e.Time) > 20*time.Hour {
		when = e.Time.Local().Format("Jan 2 15:04")
	}
	what := e.Kind + "/" + e.Action
	line := fmt.Sprintf("%-11s %-14s %-24s %-24s %-14s %-9s", when, e.Environment, what, e.Subject, e.By, e.Outcome)
	if e.Detail != "" {
		line += " " + e.Detail
	}
	if e.Operation != "" {
		line += " (operation " + e.Operation + ")"
	}
	return strings.TrimRight(line, " ")
}
