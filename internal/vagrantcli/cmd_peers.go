package vagrantcli

import (
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/moriyoshi/wei/api"
	"github.com/moriyoshi/wei/client"
)

// PeersCmd is `peers`: which machine of an environment may reach which port of another. It works on routed peers only (`peer_network: routed`),
// where the host sees the traffic between the machines. Only a person writes rules here: there is no MCP tool; the rules of a Vagrantfile (peer_rules) are listed with their source and change in the Vagrantfile.
// A bare `peers` is `peers status`.
type PeersCmd struct {
	Status PeersStatusCmd `cmd:"" default:"withargs" help:"Shows the mode, and the rules between the machines with what they matched."`
	Allow  PeersAllowCmd  `cmd:"" help:"Allows one machine to reach another: 'web -> db:5432', or web db 5432."`
	Deny   PeersDenyCmd   `cmd:"" help:"Denies one machine to reach another (a deny rule beats an allow rule)."`
	Rules  PeersRulesCmd  `cmd:"" help:"Lists the rules, or removes one."`
	Mode   PeersModeCmd   `cmd:"" help:"Restricts the machines to what the allow rules say, or opens them to each other again."`
	Denied PeersDeniedCmd `cmd:"" help:"Lists what the host denied between the machines lately: who tried to reach whom, on which port, and how often."`
}

type peersEnvFlag struct {
	Env string `name:"env" help:"The environment (default: the project's)."`
}

// ParsePeerRule reads what `peers allow` and `peers deny` are given. Two forms: one word (or more, joined) with an arrow,
//
//	web -> db:5432      web,api -> udp://db:5433,5434      '* -> icmp://*'
//
// or the three words that need no quoting (`>` is a word of the shell): FROM TO [PORTS], where TO may have the protocol (`udp://db`). FROM may
// list machines with commas, which makes a rule for each. The protocol is tcp when none is said; icmp and any take no ports.
func ParsePeerRule(words []string, action string) ([]api.PeerRuleRequest, error) {
	var from, to string
	joined := strings.Join(words, " ")
	if strings.Contains(joined, "->") {
		f, t, _ := strings.Cut(joined, "->")
		from, to = strings.TrimSpace(f), strings.TrimSpace(t)
	} else {
		switch len(words) {
		case 2:
			from, to = words[0], words[1]
		case 3:
			from, to = words[0], words[1]+":"+words[2]
		default:
			return nil, errors.New("a rule is 'FROM -> TO[:PORTS]' in one word, or FROM TO [PORTS] in two or three")
		}
	}
	if from == "" || to == "" {
		return nil, errors.New("a rule needs a machine on each side: 'FROM -> TO[:PORTS]' (FROM or TO may be *)")
	}
	proto := ""
	if p, rest, ok := strings.Cut(to, "://"); ok {
		proto, to = p, rest
	}
	ports := ""
	if t, p, ok := strings.Cut(to, ":"); ok {
		to, ports = t, p
	}
	if strings.ContainsAny(to, " ,") || to == "" {
		return nil, fmt.Errorf("the destination %q is one machine name (or *)", to)
	}
	req := api.PeerRuleRequest{Action: action, To: to, Proto: proto}
	if ports != "" {
		ps, err := api.ParsePeerPorts(ports)
		if err != nil {
			return nil, err
		}
		req.Ports = ps
	}
	var out []api.PeerRuleRequest
	for _, f := range strings.Split(from, ",") {
		f = strings.TrimSpace(f)
		if f == "" {
			return nil, fmt.Errorf("an empty machine name in %q", from)
		}
		r := req
		r.From = f
		out = append(out, r)
	}
	return out, nil
}

// peersRefusal says what the daemon refused in the words of the command line.
func (s *session) peersRefusal(err error) error {
	var ce *client.Error
	if !errors.As(err, &ce) {
		return err
	}
	var lines []string
	for _, f := range ce.Fields {
		switch f.Pointer {
		case "/from", "/to":
			lines = append(lines, "the machine on the "+strings.TrimPrefix(f.Pointer, "/")+" side: "+f.Reason)
		case "/egress/peer_network":
			lines = append(lines, "this environment's peers are not routed ("+f.Pointer+"): "+f.Reason+". Set `peer_network` to `routed` in the Vagrantfile (or the launch) and run `up` again.")
		default:
			lines = append(lines, strings.TrimPrefix(f.Pointer, "/")+": "+f.Reason)
		}
	}
	if len(lines) == 0 {
		return err
	}
	return failf("%s", strings.Join(lines, "\n"))
}

// ---- status ----

type PeersStatusCmd struct{ peersEnvFlag }

func (c *PeersStatusCmd) Run(s *session) error {
	if err := s.daemon(false); err != nil {
		return err
	}
	env, err := s.tailnetEnvOf(c.Env)
	if err != nil {
		return err
	}
	pol, err := s.cl.Peers(s.ctx, env)
	if err != nil {
		return s.peersRefusal(err)
	}
	if s.ui.mr {
		s.ui.Record(env, "peers", pol.Mode, pol.State, fmt.Sprint(len(pol.Rules)))
		for _, r := range pol.Rules {
			s.ui.Record(r.ID, "peer-rule", r.Action, r.String(), fmt.Sprint(r.Hits))
		}
		return nil
	}
	if pol.State == "not_routed" {
		s.ui.Say("Environment " + env + ": the peers are not routed, so no rule applies (the machines share one segment, or have none).")
		s.ui.Say("Set peer_network to routed to decide which machine reaches which: " + peersWords())
		return nil
	}
	s.ui.Say(fmt.Sprintf("Environment %s: %s, %s", env, peersModeWords(pol), peersStateWords(pol)))
	if len(pol.Rules) == 0 {
		s.ui.Say("No rules between the machines.")
	} else {
		printPeerRules(s, pol.Rules)
	}
	if pol.Drops != nil && (pol.Drops.Packets > 0 || pol.Mode == api.PeerModeRestricted) {
		s.ui.Say(fmt.Sprintf("The end of the rules dropped %d packet(s), %d byte(s) since the table was made.", pol.Drops.Packets, pol.Drops.Bytes))
	}
	if pol.CutPending {
		s.ui.Say("Connections that the last change no longer allows are not all cut yet; the host tries again.")
	}
	return nil
}

func peersWords() string {
	return "docs/egress.md, \"Between machines\" (egress: peer_network: routed in the Vagrantfile)."
}

func peersModeWords(p api.PeerPolicy) string {
	switch p.Mode {
	case api.PeerModeRestricted:
		w := "restricted: only what an allow rule says goes through"
		if p.ModeSource == api.PeerModeByVagrantfile {
			w += " (the Vagrantfile says peer_default :deny: open it there)"
		}
		if p.ModeSource == "network_mark" {
			w += " (the rules were lost; the network's mark kept it restricted, with nothing allowed)"
		}
		return w
	}
	return "open: every machine reaches every port of the others (allow rules have no effect until it is restricted)"
}

func peersStateWords(p api.PeerPolicy) string {
	if p.State == "enforced" {
		if p.Reason != "" {
			return "in force (" + p.Reason + ")"
		}
		return "in force on the host"
	}
	return "NOT in force on the host: " + p.Reason
}

func printPeerRules(s *session, rules []api.PeerRule) {
	s.ui.Say(fmt.Sprintf("%-12s %-6s %-40s %s", "ID", "", "RULE", "HITS"))
	for _, r := range rules {
		note := ""
		switch {
		case r.Waiting != "":
			note = " [waits for " + r.Waiting + "]"
		case r.Held != "":
			note = " [not in force, " + r.Held + "]"
		case r.Inert:
			note = " [no effect while the mode is open]"
		}
		if r.Source == api.PeerSourceVagrantfile {
			note += " [Vagrantfile, from " + r.DeclaredBy + "]"
		}
		if r.LastHit != nil {
			note += " [last matched " + r.LastHit.Local().Format("15:04:05") + "]"
		}
		s.ui.Say(fmt.Sprintf("%-12s %-6s %-40s %d%s", r.ID, r.Action, strings.TrimPrefix(r.String(), "deny "), r.Hits, note))
	}
}

// ---- allow, deny ----

type PeersAllowCmd struct {
	Rule []string `arg:"" name:"rule" help:"'FROM -> [tcp://|udp://|icmp://|any://]TO[:PORTS]', or FROM TO [PORTS]. FROM and TO are machine names or *; PORTS is 5432, 5432,5433 or 6000-6010."`
	peersEnvFlag
}

func (c *PeersAllowCmd) Run(s *session) error { return s.peersAdd(c.Env, c.Rule, api.PeerActionAllow) }

type PeersDenyCmd struct {
	Rule []string `arg:"" name:"rule" help:"As for allow."`
	peersEnvFlag
}

func (c *PeersDenyCmd) Run(s *session) error { return s.peersAdd(c.Env, c.Rule, api.PeerActionDeny) }

func (s *session) peersAdd(envName string, words []string, action string) error {
	reqs, err := ParsePeerRule(words, action)
	if err != nil {
		return failf("%v", err)
	}
	if err := s.daemon(false); err != nil {
		return err
	}
	env, err := s.tailnetEnvOf(envName)
	if err != nil {
		return err
	}
	for _, req := range reqs {
		r, err := s.cl.AddPeerRule(s.ctx, env, req)
		if err != nil {
			return s.peersRefusal(err)
		}
		if s.ui.mr {
			s.ui.Record(r.ID, "peer-rule", r.Action, r.String())
			continue
		}
		s.ui.Say(fmt.Sprintf("Rule %s: %s %s.", r.ID, r.Action, strings.TrimPrefix(r.String(), "deny ")))
		if r.Inert {
			s.ui.Say("It has no effect yet: the machines reach each other freely while the mode is open. `" + s.a.Prog + " peers mode restricted` makes only the allow rules count.")
		}
	}
	return nil
}

// ---- rules ----

type PeersRulesCmd struct {
	List   PeersRulesListCmd   `cmd:"" default:"withargs" help:"Lists the rules between the machines."`
	Remove PeersRulesRemoveCmd `cmd:"" name:"rm" help:"Removes rules."`
}

type PeersRulesListCmd struct{ peersEnvFlag }

func (c *PeersRulesListCmd) Run(s *session) error {
	if err := s.daemon(false); err != nil {
		return err
	}
	env, err := s.tailnetEnvOf(c.Env)
	if err != nil {
		return err
	}
	rules, err := s.cl.PeerRules(s.ctx, env)
	if err != nil {
		return s.peersRefusal(err)
	}
	if s.ui.mr {
		for _, r := range rules {
			s.ui.Record(r.ID, "peer-rule", r.Action, r.String(), fmt.Sprint(r.Hits))
		}
		return nil
	}
	if len(rules) == 0 {
		s.ui.Say("Environment " + env + " has no rules between its machines.")
		return nil
	}
	printPeerRules(s, rules)
	return nil
}

type PeersRulesRemoveCmd struct {
	IDs []string `arg:"" name:"id" help:"The rules' IDs."`
	peersEnvFlag
}

func (c *PeersRulesRemoveCmd) Run(s *session) error {
	if err := s.daemon(false); err != nil {
		return err
	}
	env, err := s.tailnetEnvOf(c.Env)
	if err != nil {
		return err
	}
	for _, id := range c.IDs {
		if err := s.cl.DeletePeerRule(s.ctx, env, id); err != nil {
			return s.peersRefusal(err)
		}
		s.ui.Say("Removed rule " + id + ".")
	}
	return nil
}

// ---- mode ----

type PeersModeCmd struct {
	Mode string `arg:"" name:"mode" enum:"open,restricted" help:"restricted: only what an allow rule says goes through; open: every machine reaches every port of the others (the deny rules still count)."`
	peersEnvFlag
}

func (c *PeersModeCmd) Run(s *session) error {
	if err := s.daemon(false); err != nil {
		return err
	}
	env, err := s.tailnetEnvOf(c.Env)
	if err != nil {
		return err
	}
	pol, err := s.cl.SetPeersMode(s.ctx, env, c.Mode)
	if err != nil {
		return s.peersRefusal(err)
	}
	if s.ui.mr {
		s.ui.Record(env, "peers", pol.Mode, pol.State)
		return nil
	}
	if pol.Mode == api.PeerModeOpen {
		s.ui.Say("Environment " + env + " is open: every machine reaches every port of the others, except what a deny rule says.")
		return nil
	}
	var allowing []string
	for _, r := range pol.Rules {
		if r.Action == api.PeerActionAllow {
			allowing = append(allowing, strings.TrimPrefix(r.String(), "deny "))
		}
	}
	s.ui.Say("Environment " + env + " is restricted. Connections that the rules do not allow were cut, and new ones are dropped.")
	if len(allowing) == 0 {
		s.ui.Say("Allowed: nothing. Every connection between your machines will fail (ping included) until you write an allow rule.")
	} else {
		s.ui.Say("Allowed: " + strings.Join(allowing, "; ") + ".")
	}
	return nil
}

// ---- denied ----

type PeersDeniedCmd struct{ peersEnvFlag }

func (c *PeersDeniedCmd) Run(s *session) error {
	if err := s.daemon(false); err != nil {
		return err
	}
	env, err := s.tailnetEnvOf(c.Env)
	if err != nil {
		return err
	}
	d, err := s.cl.PeerDenied(s.ctx, env)
	if err != nil {
		return s.peersRefusal(err)
	}
	if s.ui.mr {
		for _, e := range d.Entries {
			s.ui.Record(e.From, "peer-denied", e.To, e.Proto, fmt.Sprint(e.Port), fmt.Sprint(e.Count), e.Last.UTC().Format(time.RFC3339))
		}
		return nil
	}
	if len(d.Entries) == 0 {
		s.ui.Say("Environment " + env + ": the host denied nothing between the machines lately (it keeps a tuple for ten minutes).")
	} else {
		s.ui.Say(fmt.Sprintf("%-14s %-14s %-6s %-6s %-6s %s", "FROM", "TO", "PROTO", "PORT", "TIMES", "LAST"))
		for _, e := range d.Entries {
			port := "-"
			if e.Port > 0 {
				port = fmt.Sprint(e.Port)
			}
			s.ui.Say(fmt.Sprintf("%-14s %-14s %-6s %-6s %-6d %s", e.From, e.To, e.Proto, port, e.Count, e.Last.Local().Format("15:04:05")))
		}
		s.ui.Say("TIMES is how often the host listed the connection, which is limited per second: the exact number of packets dropped is below.")
	}
	if d.Full {
		s.ui.Say("The host's list is full: a machine tried many different ports or machines, and the rest is not listed here (it is dropped all the same).")
	}
	if d.Dropped > 0 {
		s.ui.Say(fmt.Sprintf("The end of the rules dropped %d packet(s) in all since the table was made.", d.Dropped))
	}
	return nil
}
