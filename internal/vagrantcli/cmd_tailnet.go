package vagrantcli

import (
	"bufio"
	"fmt"
	"strings"
	"time"

	"github.com/moriyoshi/wei/api"
	"github.com/moriyoshi/wei/internal/narrow/devicelabel"
)

// TailnetCmd is `tailnet`: the person's own command for making machines members of
// their Tailscale network. The Vagrantfile has no setting for it, and there is no
// MCP tool. A bare `tailnet`, or one with only machine names, is `tailnet status`.
type TailnetCmd struct {
	Status  TailnetStatusCmd  `cmd:"" default:"withargs" help:"Shows the state of the tailnet, or of the machines named."`
	On      TailnetOnCmd      `cmd:"" help:"Turns the Tailscale feature on: the daemon starts the host program. Nothing joins until you enable machines."`
	Off     TailnetOffCmd     `cmd:"" help:"Turns the Tailscale feature off: the host program is stopped, the devices keep their keys (asks first)."`
	Enable  TailnetEnableCmd  `cmd:"" help:"Makes machines members of your Tailscale network (asks first)."`
	Disable TailnetDisableCmd `cmd:"" help:"Takes machines off your Tailscale network (asks first)."`
	Key     TailnetKeyCmd     `cmd:"" help:"Sets, removes and shows the auth key that machines join with: the host-wide one, or one for an environment."`
	Funnel  TailnetFunnelCmd  `cmd:"" help:"Makes a port of a machine public on the internet through Tailscale Funnel (you type the public address to confirm)."`
}

type TailnetStatusCmd struct{ machineArgs }

func (c *TailnetStatusCmd) Run(s *session) error { return s.tailnetStatus(c.Machines) }

type TailnetOnCmd struct{}

func (c *TailnetOnCmd) Run(s *session) error { return s.tailnetSwitch(true, true) }

type TailnetOffCmd struct {
	Force bool `short:"f" help:"Do not ask."`
}

func (c *TailnetOffCmd) Run(s *session) error { return s.tailnetSwitch(false, c.Force) }

// tailnetSwitch turns the feature on or off in the running daemon.
func (s *session) tailnetSwitch(on, force bool) error {
	if err := s.daemon(false); err != nil {
		return err
	}
	if !on && !force {
		if !s.interactive() {
			return failf("Turning Tailscale off needs a confirmation, and there is no terminal to ask on. Use -f (--force) to do it without asking.")
		}
		ok, err := s.confirm(bufio.NewReader(s.a.Stdin), "    Turn Tailscale off? The devices of the machines go offline until it is turned on again; they keep their keys, and the machines stay chosen. [y/N] ")
		if err != nil {
			return err
		}
		if !ok {
			s.ui.Say("Left as it is, since the confirmation was declined.")
			return &exitError{Code: 1}
		}
	}
	ov, err := s.cl.SetTailnet(s.ctx, on)
	if err != nil {
		return err
	}
	switch {
	case !on:
		s.ui.Say("Tailscale is off. The host program is stopped; its devices keep their keys.")
	case ov.AuthKeySet || len(ov.EnvironmentKeys) > 0:
		s.ui.Say("Tailscale is on. The daemon starts the host program. Choose machines with `" + s.a.Prog + " tailnet enable NAME`.")
	default:
		s.ui.Say("Tailscale is on. The daemon starts the host program. Machines can't join before there is an auth key: `" + s.a.Prog + " tailnet key set` (or one per environment with --env).")
	}
	return nil
}

type TailnetEnableCmd struct {
	machineArgs
	IncomingOnly   bool   `name:"incoming-only" help:"The machine only answers: devices of the network connect to it, and it starts no connection of its own."`
	DNS            *bool  `name:"dns" negatable:"" help:"Let the machine look up the network's names (MagicDNS; the default)."`
	SSH            bool   `name:"ssh" help:"Answer on port 22 with Tailscale SSH, in place of the machine's own sshd."`
	FollowRecreate bool   `name:"follow-recreate" help:"Keep the membership for the name: a machine made again under it joins without asking again."`
	Force          bool   `short:"f" help:"Do not ask."`
	Wait           *bool  `name:"wait" negatable:"" help:"Wait until the machine's device is up, at most a minute (the default)."`
	All            bool   `name:"all" help:"Every machine of the environment, with these settings, in one go. Machines that can't be done are listed and the others are done."`
	Env            string `name:"env" help:"With --all: the environment (default: the project's)."`
	Future         *bool  `name:"future" negatable:"" help:"With --all: also make these settings the environment's default, so a machine added or made again later joins with them (the daemon keeps it). --no-future (the default) ends a default that the environment has."`
}

func (c *TailnetEnableCmd) Run(s *session) error { return s.tailnetEnable(c) }

type TailnetDisableCmd struct {
	machineArgs
	Force  bool   `short:"f" help:"Do not ask."`
	All    bool   `name:"all" help:"Every machine of the environment that is a member. It also ends the environment's default."`
	Env    string `name:"env" help:"With --all or --future: the environment (default: the project's)."`
	Future bool   `name:"future" help:"Only end the environment's default (machines made later no longer join by themselves); machines that are members stay."`
}

func (c *TailnetDisableCmd) Run(s *session) error { return s.tailnetDisable(c) }

// tailnetStateWords says what a state means to a person, in a few words.
func tailnetStateWords(st api.TailnetState) string {
	switch st {
	case api.TailnetUp:
		return "up"
	case api.TailnetPending:
		return "joining"
	case api.TailnetLinkDown:
		return "on the network, but the machine is not connected"
	case api.TailnetHalted:
		return "machine not running"
	case api.TailnetReplaced:
		return "replaced by another machine; not a member"
	case api.TailnetMissing:
		return "machine does not exist"
	case api.TailnetProgramAway:
		return "host program not running"
	case api.TailnetError:
		return "error"
	}
	return string(st)
}

func tailnetChoices(m api.TailnetMachine) string {
	var c []string
	if m.IncomingOnly {
		c = append(c, "incoming only")
	} else {
		c = append(c, "both ways")
	}
	if m.DNS {
		c = append(c, "names")
	}
	if m.SSH {
		c = append(c, "SSH")
	}
	if m.FollowRecreate {
		c = append(c, "follows re-creation")
	}
	return strings.Join(c, ", ")
}

func (s *session) tailnetStatus(args []string) error {
	if len(args) > 0 {
		ts, err := s.targets(targetSpec{mode: allMachines}, args)
		if err != nil {
			return err
		}
		for _, mi := range ts.Selected {
			if !mi.created() {
				s.ui.Info(mi.Name, "The machine isn't created.")
				continue
			}
			m, err := s.cl.MachineTailnet(s.ctx, ts.Env, mi.Name)
			if err != nil {
				return err
			}
			s.printTailnetMachine(m, true)
		}
		return nil
	}
	if err := s.daemon(false); err != nil {
		return err
	}
	ov, err := s.cl.Tailnet(s.ctx)
	if err != nil {
		return err
	}
	if s.ui.mr {
		s.ui.Record("", "tailnet-configured", fmt.Sprint(ov.Configured))
		s.ui.Record("", "tailnet-program", fmt.Sprint(ov.Program.Connected))
		for _, pr := range ov.Problems {
			s.ui.Record("", "tailnet-problem", pr)
		}
		s.printTailnetKeysAndDefaults(ov)
		for _, m := range ov.Machines {
			s.printTailnetMachine(m, false)
		}
		return nil
	}
	if !ov.Configured {
		s.ui.Say("Tailscale is off.")
		for _, pr := range ov.Problems {
			s.ui.Say(pr)
		}
		return nil
	}
	head := "Tailscale is on."
	if ov.Tailnet != "" {
		head = "Tailscale is on; the network is " + ov.Tailnet + "."
	}
	s.ui.Say(head)
	for _, pr := range ov.Problems {
		s.ui.Say("Problem: " + pr)
	}
	s.printTailnetKeysAndDefaults(ov)
	if len(ov.Machines) == 0 {
		s.ui.Say("")
		s.ui.Say(fmt.Sprintf("No machine is a member. `%s tailnet enable NAME` makes one a member.", s.a.Prog))
		return nil
	}
	s.ui.Say("")
	for _, m := range ov.Machines {
		s.printTailnetMachine(m, false)
	}
	return nil
}

// tailnetDevice is the name to use for the device: the one the network gave it, and what was asked for when that
// differs.
func tailnetDevice(m api.TailnetMachine) string {
	switch {
	case m.Assigned == "":
		return m.Node
	case m.Assigned != m.Node && m.Node != "":
		return m.Assigned + " (asked for " + m.Node + ")"
	}
	return m.Assigned
}

func (s *session) printTailnetMachine(m api.TailnetMachine, detail bool) {
	name := string(m.Environment) + "/" + string(m.Machine)
	if s.ui.mr {
		s.ui.Record(name, "tailnet-state", string(m.State))
		s.ui.Record(name, "tailnet-enabled", fmt.Sprint(m.Enabled))
		if m.Node != "" {
			s.ui.Record(name, "tailnet-node", m.Node)
		}
		if m.Assigned != "" {
			s.ui.Record(name, "tailnet-assigned", m.Assigned)
		}
		if m.Key != "" {
			s.ui.Record(name, "tailnet-key", m.Key)
		}
		if m.Tailnet != "" {
			s.ui.Record(name, "tailnet-network", m.Tailnet)
		}
		if m.IP4 != "" {
			s.ui.Record(name, "tailnet-ip4", m.IP4)
		}
		if m.IP6 != "" {
			s.ui.Record(name, "tailnet-ip6", m.IP6)
		}
		if m.Enabled {
			s.ui.Record(name, "tailnet-choices", tailnetChoices(m))
		}
		if m.Message != "" {
			s.ui.Record(name, "tailnet-message", m.Message)
		}
		s.ui.Record(name, "tailnet-public", fmt.Sprint(len(m.Funnel) > 0))
		for _, r := range m.Funnel {
			s.printFunnelRule(name, r)
		}
		return
	}
	if !m.Enabled {
		s.ui.Say(fmt.Sprintf("%s: not a member of the tailnet.", name))
		return
	}
	addr := strings.TrimSpace(m.IP4 + " " + m.IP6)
	if addr != "" {
		addr = "  " + addr
	}
	s.ui.Say(fmt.Sprintf("%-28s %s%s", name, tailnetStateWords(m.State), addr))
	if detail || m.State != api.TailnetUp {
		s.ui.Say(fmt.Sprintf("%-28s device %s; %s", "", tailnetDevice(m), tailnetChoices(m)))
		if m.DNSStatus != "" && m.DNS {
			s.ui.Say(fmt.Sprintf("%-28s names: %s", "", m.DNSStatus))
		}
		if m.Key != "" {
			s.ui.Say(fmt.Sprintf("%-28s joined with %s auth key%s", "", map[string]string{"environment": "the environment's", "host": "the host-wide"}[m.Key], yesNo(m.Tailnet != "", "; network "+m.Tailnet, "")))
		}
	}
	if m.Message != "" && m.State != api.TailnetUp {
		s.ui.Say(fmt.Sprintf("%-28s %s", "", m.Message))
	}
	for _, r := range m.Funnel {
		s.printFunnelRule(name, r)
	}
}

// tailnetTargets resolves the machines the command is about.
func (s *session) tailnetTargets(args []string) (env string, names []string, err error) {
	ts, err := s.targets(targetSpec{mode: allMachines, needsIncus: true}, args)
	if err != nil {
		return "", nil, err
	}
	for _, mi := range ts.Selected {
		if !mi.created() {
			s.ui.Info(mi.Name, "The machine isn't created. Moving on...")
			continue
		}
		names = append(names, mi.Name)
	}
	return ts.Env, names, nil
}

// whatItDoes is what a person is told before a machine joins, in plain words.
func whatItDoes(m, node string, req api.TailnetRequest) string {
	var b strings.Builder
	fmt.Fprintf(&b, "    %s will become a device of your Tailscale network, named %s\n      (the network may add a number if it has that name already).\n", m, node)
	b.WriteString("      - Devices of the network can connect to it. Which ones may is decided by the\n        network's access rules, not by this program.\n")
	if req.IncomingOnly {
		b.WriteString("      - It only answers: it can't start a connection to the network.\n")
	} else {
		b.WriteString("      - It can also connect to the network's devices, as far as the access rules let it.\n")
	}
	if req.WantsDNS() {
		b.WriteString("      - It can look up the network's names (MagicDNS), when it runs systemd-resolved.\n")
	} else {
		b.WriteString("      - It does not look up the network's names.\n")
	}
	if req.SSH {
		b.WriteString("      - Tailscale SSH answers on its port 22 in place of the machine's own sshd. No\n        password or key is asked: a device that the network's access rules let reach\n        port 22 gets a shell as the machine's normal user. Shells, commands, sftp and scp\n        work (sftp and scp need the machine to have its sftp-server, for example the\n        package openssh-sftp-server); port forwarding does not.\n")
	}
	if req.FollowRecreate {
		b.WriteString("      - The choice is for the name: if the machine is destroyed and made again under\n        the same name, the new machine joins without asking again.\n")
	} else {
		b.WriteString("      - If the machine is destroyed and made again, the new one does not join until\n        you ask.\n")
	}
	b.WriteString("      - The network's keys stay on this computer, not in the machine.\n")
	return b.String()
}

func (s *session) tailnetEnable(c *TailnetEnableCmd) error {
	if c.All {
		return s.tailnetEnableAll(c)
	}
	if c.Future != nil || c.Env != "" {
		return failf("--future and --env go with --all.")
	}
	req := api.TailnetRequest{IncomingOnly: c.IncomingOnly, SSH: c.SSH, FollowRecreate: c.FollowRecreate, DNS: c.DNS}
	env, names, err := s.tailnetTargets(c.Machines)
	if err != nil {
		return err
	}
	if len(names) == 0 {
		return nil
	}
	if !c.Force {
		if !s.interactive() {
			return failf("Making a machine a member of your network needs a confirmation, and there is no terminal to ask on. Use -f (--force) to do it without asking.")
		}
		var yes []string
		in := bufio.NewReader(s.a.Stdin)
		for _, n := range names {
			s.ui.Raw(whatItDoes(n, devicelabel.DeviceLabel(env, n), req))
			ok, err := s.confirm(in, fmt.Sprintf("    %s: Make it a member? [y/N] ", n))
			if err != nil {
				return err
			}
			if ok {
				yes = append(yes, n)
			} else {
				s.ui.Info(n, "Not made a member, since the confirmation was declined.")
			}
		}
		if len(yes) == 0 {
			return &exitError{Code: 1}
		}
		names = yes
	}
	var last api.TailnetMachine
	var failed bool
	for _, n := range names {
		m, err := s.cl.EnableTailnet(s.ctx, env, n, req)
		if err != nil {
			s.ui.Error(fmt.Sprintf("%s: %s", n, s.explain(err)))
			failed = true
			continue
		}
		last = m
		if c.Wait == nil || *c.Wait {
			m = s.tailnetWait(env, n, m)
		}
		if !s.ui.mr {
			s.ui.Info(n, "Member of the tailnet: "+tailnetStateWords(m.State)+".")
		}
		s.printTailnetMachine(m, true)
	}
	_ = last
	if failed {
		return &exitError{Code: 1}
	}
	return nil
}

// tailnetWait follows a machine that has just joined until its device is up
// or something needs a person, at most a minute.
func (s *session) tailnetWait(env, name string, m api.TailnetMachine) api.TailnetMachine {
	deadline := time.Now().Add(time.Minute)
	for m.State == api.TailnetPending && time.Now().Before(deadline) {
		select {
		case <-s.ctx.Done():
			return m
		case <-time.After(time.Second):
		}
		next, err := s.cl.MachineTailnet(s.ctx, env, name)
		if err != nil {
			return m
		}
		m = next
	}
	return m
}

func (s *session) tailnetDisable(c *TailnetDisableCmd) error {
	if c.All || c.Future {
		return s.tailnetDisableAll(c)
	}
	if c.Env != "" {
		return failf("--env goes with --all or --future.")
	}
	env, names, err := s.tailnetTargets(c.Machines)
	if err != nil {
		return err
	}
	var members []string
	for _, n := range names {
		m, err := s.cl.MachineTailnet(s.ctx, env, n)
		if err != nil {
			return err
		}
		if !m.Enabled {
			s.ui.Info(n, "Not a member of the tailnet. Moving on...")
			continue
		}
		members = append(members, n)
	}
	if len(members) == 0 {
		return nil
	}
	if !c.Force {
		if !s.interactive() {
			return failf("Taking a machine off your network needs a confirmation, and there is no terminal to ask on. Use -f (--force) to do it without asking.")
		}
		var yes []string
		in := bufio.NewReader(s.a.Stdin)
		for _, n := range members {
			ok, err := s.confirm(in, fmt.Sprintf("    %s: Take it off the tailnet? Its device is removed from the network and its keys are deleted. [y/N] ", n))
			if err != nil {
				return err
			}
			if ok {
				yes = append(yes, n)
			} else {
				s.ui.Info(n, "Left as it is, since the confirmation was declined.")
			}
		}
		if len(yes) == 0 {
			return &exitError{Code: 1}
		}
		members = yes
	}
	for _, n := range members {
		if err := s.cl.DisableTailnet(s.ctx, env, n); err != nil {
			return err
		}
		s.ui.Info(n, "Taken off the tailnet.")
	}
	return nil
}
