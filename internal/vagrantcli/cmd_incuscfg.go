package vagrantcli

import (
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/moriyoshi/wei/api"
	"github.com/moriyoshi/wei/client"
)

// IncusConfigCmd is `incus-config`: the Incus options that a Vagrantfile sets on a machine (`incus_config`) and that are not on the daemon's
// list of safe ones. The daemon applies the options on its list and makes the machine without the others until you allow them. Only a person
// answers: the commands refuse to run through a plain-http address of another computer. A bare `incus-config` is `incus-config list`.
type IncusConfigCmd struct {
	List      IncusConfigListCmd      `cmd:"" default:"withargs" help:"Shows, for each machine, the Incus options that wait for you, those you allowed and those that are applied."`
	Allow     IncusConfigAllowCmd     `cmd:"" help:"Allows the options a machine's Vagrantfile asks for and that are not on the list: you read each one with its reason first."`
	Decline   IncusConfigDeclineCmd   `cmd:"" help:"Says no to them: they stay out of the machine and are not asked about again while the Vagrantfile says the same."`
	Revoke    IncusConfigRevokeCmd    `cmd:"" help:"Takes an allowance back; the option leaves the machine at its next reload."`
	Allowlist IncusConfigAllowlistCmd `cmd:"" help:"Shows the list of options that are applied without asking, and what is not on it."`
}

type incusConfigEnvFlag struct {
	Env string `name:"env" help:"The environment (default: the project's)."`
}

type IncusConfigListCmd struct {
	machineArgs
	incusConfigEnvFlag
}

func (s *session) incusConfigTargets(machines []string) (*targetSet, error) {
	if err := s.daemon(false); err != nil {
		return nil, err
	}
	return s.targets(targetSpec{mode: allMachines, needsIncus: true}, machines)
}

func incusConfigClassWords(c string) string {
	switch c {
	case api.IncusHeldRaw:
		return "raw configuration"
	case api.IncusHeldPrivilege:
		return "more privilege"
	case api.IncusHeldHost:
		return "reaches the host"
	case api.IncusHeldNetwork:
		return "the guest's network"
	case api.IncusHeldManagement:
		return "gets in the daemon's way"
	case api.IncusHeldValue:
		return "value outside the list's bounds"
	case api.IncusHeldUnchecked:
		return "not judged"
	}
	return "unknown option"
}

func (s *session) printHeld(h api.IncusConfigHeld) {
	state := "waits for you"
	if h.State == api.IncusHeldDeclined {
		state = "you declined"
	}
	s.ui.Say(fmt.Sprintf("    %s = %q  (%s, %s)", h.Key, h.Value, incusConfigClassWords(h.Class), state))
	s.ui.Say(fmt.Sprintf("      %s %s", h.Key, h.Reason))
}

func (c *IncusConfigListCmd) Run(s *session) error {
	ts, err := s.incusConfigTargets(c.Machines)
	if err != nil {
		return err
	}
	for _, mi := range ts.Selected {
		st, err := s.cl.IncusConfig(s.ctx, ts.Env, mi.Name)
		if err != nil {
			return err
		}
		name := ts.Env + "/" + mi.Name
		if s.ui.mr {
			for _, h := range st.Held {
				s.ui.Record(name, "incus-config-held", h.Key, h.Value, h.Class, h.State)
			}
			for _, a := range st.Allowed {
				s.ui.Record(name, "incus-config-allowed", a.Key, a.Value)
			}
			for _, k := range st.Applied {
				s.ui.Record(name, "incus-config-applied", k.Key, k.Value)
			}
			continue
		}
		if len(st.Held)+len(st.Allowed)+len(st.Applied)+len(st.Refused) == 0 {
			s.ui.Say(fmt.Sprintf("%-28s no incus_config", name))
			continue
		}
		s.ui.Say(fmt.Sprintf("%-28s %d applied, %d allowed by you, %d held back", name, len(st.Applied), len(st.Allowed), len(st.Held)))
		for _, h := range st.Held {
			s.printHeld(h)
		}
		for _, a := range st.Allowed {
			s.ui.Say(fmt.Sprintf("    %s = %q  (allowed by you)", a.Key, a.Value))
		}
		for _, r := range st.Refused {
			s.ui.Say(fmt.Sprintf("    %s = %q  (never applied to this machine)", r.Key, r.Value))
		}
	}
	return nil
}

type IncusConfigAllowCmd struct {
	machineArgs
	Key []string `name:"key" short:"k" help:"Only this option (can be repeated). Default: every one that waits."`
	Yes bool     `name:"yes" short:"y" help:"Allow without asking: you have read what the list command prints."`
	incusConfigEnvFlag
}

type IncusConfigDeclineCmd struct {
	machineArgs
	Key []string `name:"key" short:"k" help:"Only this option (can be repeated). Default: every one that waits."`
	incusConfigEnvFlag
}

type IncusConfigRevokeCmd struct {
	machineArgs
	Key []string `name:"key" short:"k" required:"" help:"The option to take back (can be repeated)."`
	incusConfigEnvFlag
}

func (c *IncusConfigAllowCmd) Run(s *session) error {
	return s.incusConfigDecide(api.IncusDecisionAllow, c.Machines, c.Key, c.Yes)
}

func (c *IncusConfigDeclineCmd) Run(s *session) error {
	return s.incusConfigDecide(api.IncusDecisionDecline, c.Machines, c.Key, true)
}

func (c *IncusConfigRevokeCmd) Run(s *session) error {
	return s.incusConfigDecide(api.IncusDecisionRevoke, c.Machines, c.Key, true)
}

// incusConfigError says what a refusal means in the words of the command line.
func incusConfigError(err error) error {
	var ce *client.Error
	if errors.As(err, &ce) {
		if ce.Code == api.CodeIncusConfigChanged {
			return failf("%s Look at `incus-config list` again.", ce.Message)
		}
		if len(ce.Fields) > 0 {
			var w []string
			for _, e := range ce.Fields {
				w = append(w, e.Pointer+": "+e.Reason)
			}
			return failf("Refused: %s", strings.Join(w, "; "))
		}
	}
	return err
}

func (s *session) incusConfigDecide(decision string, machines, only []string, yes bool) error {
	ts, err := s.incusConfigTargets(machines)
	if err != nil {
		return err
	}
	for _, mi := range ts.Selected {
		st, err := s.cl.IncusConfig(s.ctx, ts.Env, mi.Name)
		if err != nil {
			return err
		}
		var pick []api.IncusConfigKV
		var shown []api.IncusConfigHeld
		switch decision {
		case api.IncusDecisionRevoke:
			for _, a := range st.Allowed {
				if slices.Contains(only, a.Key) {
					pick = append(pick, api.IncusConfigKV{Key: a.Key, Value: a.Value})
				}
			}
		default:
			for _, h := range st.Held {
				if h.State == api.IncusHeldPending && (len(only) == 0 || slices.Contains(only, h.Key)) {
					pick = append(pick, api.IncusConfigKV{Key: h.Key, Value: h.Value})
					shown = append(shown, h)
				}
			}
		}
		for _, k := range only {
			if !slices.ContainsFunc(pick, func(p api.IncusConfigKV) bool { return p.Key == k }) {
				s.ui.Warn(mi.Name, fmt.Sprintf("%s is not something to %s here: `incus-config list` shows what waits and what is allowed.", k, decision))
			}
		}
		if len(pick) == 0 {
			s.ui.Info(mi.Name, "Nothing to "+decision+".")
			continue
		}
		if decision == api.IncusDecisionAllow && !yes {
			s.ui.Say(mi.Name + ": the Vagrantfile asks for Incus options that are not on the list of safe ones:")
			for _, h := range shown {
				s.printHeld(h)
			}
			if !s.interactive() {
				return failf("Say --yes to allow them without being asked.")
			}
			ok, err := s.confirm(bufioReader(s), fmt.Sprintf("Allow these %d option(s) for %s of environment %s? [y/N] ", len(pick), mi.Name, ts.Env))
			if err != nil {
				return err
			}
			if !ok {
				return failf("Nothing was changed.")
			}
		}
		if _, err := s.cl.DecideIncusConfig(s.ctx, ts.Env, mi.Name, api.IncusConfigDecision{Decision: decision, Keys: pick}); err != nil {
			return incusConfigError(err)
		}
		past := map[string]string{api.IncusDecisionAllow: "allowed", api.IncusDecisionDecline: "declined", api.IncusDecisionRevoke: "taken back"}[decision]
		names := make([]string, len(pick))
		for i, p := range pick {
			names[i] = p.Key
		}
		msg := fmt.Sprintf("%s %s.", strings.Join(names, ", "), past)
		if decision != api.IncusDecisionDecline {
			msg += " The machine gets the change at its next `reload` (it shows as out of date until then)."
		}
		s.ui.Info(mi.Name, msg)
	}
	return nil
}

type IncusConfigAllowlistCmd struct{}

func (c *IncusConfigAllowlistCmd) Run(s *session) error {
	if err := s.daemon(false); err != nil {
		return err
	}
	l, err := s.cl.IncusConfigAllowlist(s.ctx)
	if err != nil {
		return err
	}
	if s.ui.mr {
		for _, r := range l.Safe {
			s.ui.Record("", "incus-config-safe", r.Key, r.Class, r.Bounds)
		}
		for _, k := range l.Extra {
			s.ui.Record("", "incus-config-extra", k)
		}
		for _, r := range l.Held {
			s.ui.Record("", "incus-config-held-rule", r.Key, r.Class)
		}
		return nil
	}
	s.ui.Say("Applied without asking:")
	for _, r := range l.Safe {
		line := fmt.Sprintf("  %-34s %-12s", r.Key, r.Class)
		if r.Bounds != "" {
			line += " " + r.Bounds
		}
		s.ui.Say(strings.TrimRight(line, " "))
	}
	if len(l.Extra) > 0 {
		s.ui.Say("Added by this daemon's configuration (incus_config.allow): " + strings.Join(l.Extra, ", "))
	}
	s.ui.Say("Asked about (the machine is made without them until you allow each):")
	for _, r := range l.Held {
		s.ui.Say(fmt.Sprintf("  %-34s %-10s %s", r.Key, r.Class, r.Reason))
	}
	s.ui.Say("Any other key is asked about too, as an option the daemon does not know.")
	s.ui.Say("Never applied, and never allowed: " + strings.Join(l.Never, ", "))
	s.ui.Say("Never on a machine that is isolated (its egress.isolation, or the daemon's egress.force_isolation): " + strings.Join(l.IsolatedNever, ", "))
	return nil
}

// sayHeldIncusConfig tells, after the daemon took a Vagrantfile, which machines have `incus_config` keys that are not on the daemon's list:
// they are not applied, and the person is asked. It turns nothing on.
func (s *session) sayHeldIncusConfig(env api.Environment) {
	if s.ui.mr {
		return
	}
	for _, m := range env.Machines {
		ic := m.IncusConfig
		if ic.Pending() == 0 {
			continue
		}
		var keys []string
		for _, h := range ic.Held {
			if h.State == api.IncusHeldPending {
				keys = append(keys, h.Key)
			}
		}
		s.ui.Warn(string(m.Name), fmt.Sprintf("incus_config has options that are not on the list of safe ones and are NOT applied: %s. `%s incus-config list %s` says why; `%s incus-config allow %s` asks you about each.",
			strings.Join(keys, ", "), s.a.Prog, m.Name, s.a.Prog, m.Name))
	}
}
