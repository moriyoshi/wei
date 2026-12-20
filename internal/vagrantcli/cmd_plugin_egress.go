package vagrantcli

import (
	"fmt"

	"github.com/moriyoshi/wei/api"
	"github.com/moriyoshi/wei/client"
)

// PluginEgressCmd is `plugin egress NAME`: a plugin's container has no network card, and its only way out is the proxy of its guest agent, which the
// daemon judges as it judges a machine's connection (docs/egress.md). This prints what the plugin's manifest lets it ask for, the rules for it, the
// questions that wait for you, and how its proxy stands. Rules are made with `egress allow DESTINATION --plugin NAME`.
type PluginEgressCmd struct {
	Name string `arg:"" help:"The plugin."`
	pluginEnvFlag
}

func (c *PluginEgressCmd) Run(s *session) error {
	env, err := s.pluginEnv(c.Env)
	if err != nil {
		return err
	}
	p, err := s.cl.GetPluginEgress(s.ctx, env, c.Name)
	if err != nil {
		if client.IsNotFound(err) {
			return failf("The plugin %s has no way out of its own: it is not turned on in environment %s, or its manifest asks for none (`%s plugin status %s`).", c.Name, env, s.a.Prog, c.Name)
		}
		return err
	}
	if s.ui.mr {
		name := string(p.Plugin)
		s.ui.Record(name, "plugin-egress", p.State, p.Kind, fmt.Sprint(p.Connections), fmt.Sprint(p.Muted))
		for _, d := range p.Declared {
			s.ui.Record(name, "plugin-egress-declared", d)
		}
		for _, r := range p.Rules {
			s.ui.Record(r.ID, "egress-rule", r.Action, egressRuleWords(r), r.Source, egressRuleForShort(r))
		}
		s.printEgressPending(p.Pending)
		return nil
	}
	s.ui.Say(fmt.Sprintf("%s (%s) in %s: %s", p.Plugin, egressPluginKindWords(p), env, egressPluginStateWords(p)))
	if len(p.Declared) == 0 && !p.DaemonRules {
		s.ui.Say("It may ask for nothing: its manifest declares no destination.")
	}
	for _, d := range p.Declared {
		if d == api.PluginEgressDaemon {
			continue
		}
		s.ui.Say("  may ask for " + cleanText(d, false))
	}
	if p.DaemonRules {
		s.ui.Say("  may have rules that the daemon makes on your confirmed word (a Gossip remote: `" + s.a.Prog + " gossip remote`)")
	}
	s.ui.Say(fmt.Sprintf("%d connection(s) open; %d allowed, %d denied, %d refused", p.Connections, p.Counters.Allowed, p.Counters.Denied, p.Counters.Refused))
	if p.BytesPerSecond > 0 {
		s.ui.Say("held to " + humanBytes(p.BytesPerSecond) + " a second in each direction")
	}
	if in := p.Inspection; in != nil && in.State != api.InspectionOff {
		s.ui.Say("HTTPS inspection: " + egressInspectionWords(in))
	}
	if p.Muted {
		s.ui.Say("muted: asking is paused after repeated denials")
	}
	if len(p.Rules) == 0 {
		s.ui.Say("No rule is made for it yet: `" + s.a.Prog + " egress allow DESTINATION --plugin " + string(p.Plugin) + "` makes one.")
	} else {
		s.ui.Say("Rules:")
		for _, r := range p.Rules {
			state := ""
			if r.State != "" {
				state = " [" + r.State + "]"
			}
			s.ui.Say(fmt.Sprintf("  %-14s %-5s %-44s %s, %d hit(s)%s", r.ID, r.Action, egressRuleWords(r), egressRuleMadeBy(r), r.Hits, state))
		}
	}
	if len(p.Pending) > 0 {
		s.ui.Say("Waiting for you:")
		s.printEgressPending(p.Pending)
	} else {
		s.ui.Say("Nothing waits for you.")
	}
	return nil
}
