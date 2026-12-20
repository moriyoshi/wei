package vagrantcli

import (
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/moriyoshi/wei/api"
	"github.com/moriyoshi/wei/client"
)

// IntrospectCmd is `introspect`: which of the host's MCP tools the AI agent inside a machine may use through the machine's endpoint
// (`wei-agent mcp`), and the calls it made (docs/introspection.md). Only a person grants: a Vagrantfile can ask, there is no MCP tool,
// and the commands refuse to run through a plain-http address of another computer. A bare `introspect` is `introspect list`.
type IntrospectCmd struct {
	List     IntrospectListCmd     `cmd:"" default:"withargs" help:"Shows each machine's endpoint, what its AI agent may use, and what its Vagrantfile asks for."`
	Grant    IntrospectGrantCmd    `cmd:"" help:"Lets the AI agent of machines use a tool or a group of tools: on the machine itself, on named machines, or on the environment."`
	Revoke   IntrospectRevokeCmd   `cmd:"" help:"Takes a grant away; what the machine opened through it is closed."`
	Adopt    IntrospectAdoptCmd    `cmd:"" help:"Makes what the Vagrantfile asks for your grant."`
	Decline  IntrospectDeclineCmd  `cmd:"" help:"Declines what the Vagrantfile asks for."`
	Endpoint IntrospectEndpointCmd `cmd:"" help:"Turns the endpoint of machines on or off, whatever their Vagrantfile says (or back to what it says)."`
	Tools    IntrospectToolsCmd    `cmd:"" help:"Lists the tools and groups that can be granted, and what can never be."`
	Log      IntrospectLogCmd      `cmd:"" help:"Shows the calls that machines' AI agents made through their endpoints, refused ones included."`
}

type introspectEnvFlag struct {
	Env string `name:"env" help:"The environment (default: the project's)."`
}

func introspectScopeWords(s api.IntrospectionScope, machines []string) string {
	switch s {
	case api.IntrospectSelf:
		return "this machine only"
	case api.IntrospectEnvironment:
		return "every machine of the environment (their data, screens and logs included)"
	case api.IntrospectMachines:
		return "machines " + strings.Join(machines, ", ")
	}
	return string(s)
}

func introspectEndpointWords(e api.IntrospectionEndpoint) string {
	var how string
	switch e.Origin {
	case "person":
		how = "set by a person"
	case "vagrantfile":
		how = "asked for by the Vagrantfile"
	default:
		how = "not asked for"
	}
	state := e.State
	if e.Reason != "" {
		state += " (" + e.Reason + ")"
	}
	if !e.On {
		return "off (" + how + ")"
	}
	return "on, " + state + " (" + how + ")"
}

type IntrospectListCmd struct {
	machineArgs
}

func (c *IntrospectListCmd) Run(s *session) error {
	if err := s.daemon(false); err != nil {
		return err
	}
	ov, err := s.cl.Introspection(s.ctx)
	if err != nil {
		return err
	}
	if !ov.Enabled {
		if s.ui.mr {
			s.ui.Record("", "introspection-enabled", "false")
		} else {
			s.ui.Say("Introspection is off in this daemon (introspection.enabled in its configuration).")
		}
		return nil
	}
	ts, err := s.targets(targetSpec{mode: allMachines, needsIncus: true}, c.Machines)
	if err != nil {
		return err
	}
	if !s.ui.mr {
		line := "Requests in Vagrantfiles are " + map[string]string{"propose": "shown to you to adopt", "honor": "honored as grants", "ignore": "ignored"}[ov.SpecPolicy] + " (introspection.spec)."
		s.ui.Say(line)
	}
	for _, mi := range ts.Selected {
		m, err := s.cl.MachineIntrospection(s.ctx, ts.Env, mi.Name)
		if err != nil {
			return err
		}
		name := ts.Env + "/" + mi.Name
		if s.ui.mr {
			s.ui.Record(name, "introspection-endpoint", fmt.Sprint(m.Endpoint.On), m.Endpoint.State, m.Endpoint.Origin)
			for _, g := range m.Grants {
				s.ui.Record(name, "introspection-grant", g.Tool, string(g.Scope), strings.Join(g.Machines, ","), g.Origin)
			}
			for _, p := range m.Proposals {
				s.ui.Record(name, "introspection-proposal", p.ID, p.Tool, string(p.Scope), string(p.State))
			}
			continue
		}
		s.ui.Say(fmt.Sprintf("%-28s endpoint %s", name, introspectEndpointWords(m.Endpoint)))
		if m.Endpoint.On && len(m.Grants) == 0 {
			s.ui.Say(fmt.Sprintf("%-28s nothing is granted: its AI agent sees no tools", ""))
		}
		for _, g := range m.Grants {
			who := "you"
			if g.Origin == "vagrantfile" {
				who = "the Vagrantfile"
			}
			line := fmt.Sprintf("%-28s %-18s %s (by %s)", "", g.Tool, introspectScopeWords(g.Scope, g.Machines), who)
			if g.Capped != "" {
				line += " [held back: " + g.Capped + "]"
			}
			s.ui.Say(line)
		}
		for _, p := range m.Proposals {
			line := fmt.Sprintf("%-28s %-12s %-18s %s [%s]", "", p.ID, p.Tool, introspectScopeWords(p.Scope, p.Machines), string(p.State))
			if p.Problem != "" {
				line += ": " + p.Problem
			}
			s.ui.Say(line)
		}
		c := m.Counters
		if c.Calls+c.Refused+c.Errors > 0 {
			s.ui.Say(fmt.Sprintf("%-28s %d call(s), %d refused, %d failed", "", c.Calls, c.Refused, c.Errors))
		}
	}
	return nil
}

type IntrospectGrantCmd struct {
	Tool string `arg:"" name:"tool" help:"A tool (logs_search) or a group (observe, screen-view, terminal, screen-control); see 'introspect tools'."`
	machineArgs
	Scope string   `name:"scope" enum:"self,environment,machines," default:"" help:"self: the machine itself (the default; the only one for tools that act). machines: named machines of the environment (--peer). environment: every machine of it."`
	Peer  []string `name:"peer" placeholder:"NAME" help:"With --scope machines: a machine of the environment the tool may be used on. Can be repeated."`
	Yes   bool     `name:"yes" short:"y" help:"Don't ask before --scope environment, which lets the machine read its neighbours' data."`
	introspectEnvFlag
}

func (c *IntrospectGrantCmd) Run(s *session) error {
	if err := s.daemon(false); err != nil {
		return err
	}
	scope := api.IntrospectionScope(c.Scope)
	if scope == "" {
		scope = api.IntrospectSelf
		if len(c.Peer) > 0 {
			scope = api.IntrospectMachines
		}
	}
	if scope == api.IntrospectMachines && len(c.Peer) == 0 {
		return failf("--scope machines needs --peer NAME.")
	}
	if scope != api.IntrospectMachines && len(c.Peer) > 0 {
		return failf("--peer goes with --scope machines.")
	}
	ts, err := s.targets(targetSpec{mode: allMachines, needsIncus: true}, c.Machines)
	if err != nil {
		return err
	}
	if scope == api.IntrospectEnvironment && !c.Yes {
		if !s.interactive() {
			return failf("--scope environment lets the machine's AI agent read what every machine of the environment shows and logs. Say --yes to mean it.")
		}
		ok, _ := s.confirm(bufioReader(s), "The AI agent in the machine will be able to use "+c.Tool+" on every machine of the environment: their screens, terminals' output and logs, whatever is shown there. Continue? [y/N] ")
		if !ok {
			return failf("Nothing was changed.")
		}
	}
	g := api.IntrospectionGrant{Tool: c.Tool, Scope: scope}
	for _, p := range c.Peer {
		g.Machines = append(g.Machines, api.Name(p))
	}
	for _, mi := range ts.Selected {
		m, err := s.cl.GrantIntrospection(s.ctx, ts.Env, mi.Name, g)
		if err != nil {
			return introspectError(err)
		}
		s.ui.Info(mi.Name, fmt.Sprintf("%s: %s.", c.Tool, introspectScopeWords(scope, c.Peer)))
		if !m.Endpoint.On {
			s.ui.Warn(mi.Name, "The endpoint is off, so the grant has no effect yet: `"+s.a.Prog+" introspect endpoint on`.")
		}
	}
	return nil
}

// introspectError says what a refusal of a grant means in the words of the command line.
func introspectError(err error) error {
	var ce *client.Error
	if errors.As(err, &ce) && len(ce.Fields) > 0 {
		var w []string
		for _, e := range ce.Fields {
			w = append(w, e.Pointer+": "+e.Reason)
		}
		return failf("Refused: %s", strings.Join(w, "; "))
	}
	return err
}

type IntrospectRevokeCmd struct {
	Tool string `arg:"" name:"tool" help:"A tool or a group; every grant that names it is taken away."`
	machineArgs
	Scope string `name:"scope" enum:"self,environment,machines," default:"" help:"Only the grant at this scope."`
	introspectEnvFlag
}

func (c *IntrospectRevokeCmd) Run(s *session) error {
	if err := s.daemon(false); err != nil {
		return err
	}
	ts, err := s.targets(targetSpec{mode: allMachines, needsIncus: true}, c.Machines)
	if err != nil {
		return err
	}
	for _, mi := range ts.Selected {
		if _, err := s.cl.RevokeIntrospection(s.ctx, ts.Env, mi.Name, c.Tool, api.IntrospectionScope(c.Scope)); err != nil {
			return introspectError(err)
		}
		s.ui.Info(mi.Name, c.Tool+" is no longer granted.")
	}
	return nil
}

type IntrospectAdoptCmd struct {
	machineArgs
	ID string `name:"id" placeholder:"ip_..." help:"Only this proposal (see 'introspect list'). Default: every one that waits."`
	introspectEnvFlag
}

func (c *IntrospectAdoptCmd) Run(s *session) error {
	return s.introspectDecide("adopt", c.ID, c.Machines)
}

type IntrospectDeclineCmd struct {
	machineArgs
	ID string `name:"id" placeholder:"ip_..." help:"Only this proposal. Default: every one that waits."`
	introspectEnvFlag
}

func (c *IntrospectDeclineCmd) Run(s *session) error {
	return s.introspectDecide("decline", c.ID, c.Machines)
}

func (s *session) introspectDecide(decision, id string, machines []string) error {
	if err := s.daemon(false); err != nil {
		return err
	}
	ts, err := s.targets(targetSpec{mode: allMachines, needsIncus: true}, machines)
	if err != nil {
		return err
	}
	for _, mi := range ts.Selected {
		m, err := s.cl.DecideIntrospection(s.ctx, ts.Env, mi.Name, decision, id)
		if err != nil {
			if client.IsNotFound(err) && id != "" {
				return failf("No proposal %s for %s.", id, mi.Name)
			}
			return introspectError(err)
		}
		s.ui.Info(mi.Name, fmt.Sprintf("%s; %d grant(s) now.", map[string]string{"adopt": "Adopted", "decline": "Declined"}[decision], len(m.Grants)))
	}
	return nil
}

type IntrospectEndpointCmd struct {
	State string `arg:"" name:"state" enum:"on,off,default" help:"on, off, or default (what the Vagrantfile says)."`
	machineArgs
	introspectEnvFlag
}

func (c *IntrospectEndpointCmd) Run(s *session) error {
	if err := s.daemon(false); err != nil {
		return err
	}
	ts, err := s.targets(targetSpec{mode: allMachines, needsIncus: true}, c.Machines)
	if err != nil {
		return err
	}
	var on *bool
	switch c.State {
	case "on":
		v := true
		on = &v
	case "off":
		v := false
		on = &v
	}
	for _, mi := range ts.Selected {
		m, err := s.cl.SetIntrospectionEndpoint(s.ctx, ts.Env, mi.Name, on)
		if err != nil {
			return introspectError(err)
		}
		s.ui.Info(mi.Name, "Endpoint "+introspectEndpointWords(m.Endpoint)+".")
	}
	return nil
}

type IntrospectToolsCmd struct{}

func (c *IntrospectToolsCmd) Run(s *session) error {
	if err := s.daemon(false); err != nil {
		return err
	}
	ov, err := s.cl.Introspection(s.ctx)
	if err != nil {
		return err
	}
	if s.ui.mr {
		for _, g := range ov.Groups {
			s.ui.Record("", "introspection-group", g.Name, string(g.MaxScope), fmt.Sprint(g.Acting), strings.Join(g.Tools, ","))
		}
		for _, n := range ov.NeverGrantable {
			s.ui.Record("", "introspection-never", n.Match)
		}
		return nil
	}
	for _, g := range ov.Groups {
		kind := "reads"
		if g.Acting {
			kind = "acts"
		}
		s.ui.Say(fmt.Sprintf("%-15s %s, %s; up to: %s", g.Name, kind, g.Description, introspectScopeWords(g.MaxScope, nil)))
		s.ui.Say(fmt.Sprintf("%-15s %s", "", strings.Join(g.Tools, " ")))
	}
	s.ui.Say("")
	s.ui.Say("These can never be granted, whatever anything says:")
	for _, n := range ov.NeverGrantable {
		s.ui.Say(fmt.Sprintf("  %-22s %s", n.Match, n.Reason))
	}
	if len(ov.AllowTools) > 0 || (ov.MaxScope != "" && ov.MaxScope != api.IntrospectEnvironment) {
		s.ui.Say("")
		s.ui.Say(fmt.Sprintf("This daemon allows only: %s; up to %s (introspection.allow_tools, introspection.max_scope).", strings.Join(ov.AllowTools, ", "), ov.MaxScope))
	}
	return nil
}

type IntrospectLogCmd struct {
	Lines   int    `short:"n" name:"lines" default:"50" help:"How many of the last entries."`
	Machine string `name:"machine" help:"Only this machine (needs --env or a project)."`
	All     bool   `name:"all" help:"Every environment, not only the project's."`
	introspectEnvFlag
}

func (c *IntrospectLogCmd) Run(s *session) error {
	if err := s.daemon(false); err != nil {
		return err
	}
	env := ""
	if !c.All {
		var err error
		if env, err = s.tailnetEnvOf(c.Env); err != nil {
			return err
		}
	}
	l, err := s.cl.IntrospectionLog(s.ctx, env, c.Machine, c.Lines)
	if err != nil {
		return err
	}
	if len(l.Entries) == 0 {
		s.ui.Say("Nothing was logged.")
		return nil
	}
	for _, e := range l.Entries {
		if s.ui.mr {
			s.ui.Record(e.Environment+"/"+e.Machine, "introspection-call", e.Method, e.Tool, e.Scope, e.Result)
			continue
		}
		what := e.Method
		if e.Tool != "" {
			what = e.Tool
		}
		line := fmt.Sprintf("%s %-24s %-22s %-12s %s", e.Time.Local().Format(time.TimeOnly), e.Environment+"/"+e.Machine, what, e.Scope, e.Result)
		if e.Detail != "" {
			line += ": " + e.Detail
		}
		s.ui.Say(line)
	}
	return nil
}
