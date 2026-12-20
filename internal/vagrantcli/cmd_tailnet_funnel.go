package vagrantcli

import (
	"bufio"
	"fmt"
	"strings"

	"github.com/moriyoshi/wei/api"
)

// TailnetFunnelCmd is `tailnet funnel`: the person's own command for making one port of a machine public on the internet through Tailscale
// Funnel. It is never done without the public address typed by the person (or, in a script, given with --confirm-url): `-f` does not skip
// it, and no MCP tool, guest or Vagrantfile can do it. A Vagrantfile can only ask (`tailnet_funnel`), and the ask waits here.
type TailnetFunnelCmd struct {
	Status  TailnetFunnelStatusCmd  `cmd:"" default:"withargs" help:"Lists what is public and what Vagrantfiles ask for."`
	Open    TailnetFunnelOpenCmd    `cmd:"" help:"Makes a port of a machine public on the internet; you type the public address to confirm."`
	Close   TailnetFunnelCloseCmd   `cmd:"" help:"Closes a public port of a machine."`
	Decline TailnetFunnelDeclineCmd `cmd:"" help:"Says no to what a machine's Vagrantfile asks for on a public port."`
}

type TailnetFunnelStatusCmd struct{ machineArgs }

func (c *TailnetFunnelStatusCmd) Run(s *session) error { return s.funnelStatus(c.Machines) }

type TailnetFunnelOpenCmd struct {
	Machine     string `arg:"" name:"machine" help:"The machine."`
	PublicPort  int    `arg:"" name:"public-port" help:"The public port: 443, 8443 or 10000."`
	MachinePort int    `name:"machine-port" short:"p" help:"The machine's port it leads to (default: what the machine's Vagrantfile asks for on that public port)."`
	ConfirmURL  string `name:"confirm-url" help:"For scripts: the public address, as you would type it. The daemon checks it; anything else is refused."`
	Force       bool   `short:"f" hidden:"" help:"Does not skip the confirmation."`
}

func (c *TailnetFunnelOpenCmd) Run(s *session) error { return s.funnelOpen(c) }

type TailnetFunnelCloseCmd struct {
	Machine    string `arg:"" name:"machine" help:"The machine."`
	PublicPort int    `arg:"" name:"public-port" help:"The public port: 443, 8443 or 10000."`
}

func (c *TailnetFunnelCloseCmd) Run(s *session) error {
	if err := funnelPortCheck(c.PublicPort); err != nil {
		return err
	}
	env, name, err := s.funnelMachine(c.Machine)
	if err != nil {
		return err
	}
	if err := s.cl.CloseTailnetFunnel(s.ctx, env, name, c.PublicPort); err != nil {
		return err
	}
	s.ui.Say(fmt.Sprintf("%s/%s: public port %d is closed.", env, name, c.PublicPort))
	return nil
}

type TailnetFunnelDeclineCmd struct {
	Machine    string `arg:"" name:"machine" help:"The machine."`
	PublicPort int    `arg:"" name:"public-port" help:"The public port: 443, 8443 or 10000."`
}

func (c *TailnetFunnelDeclineCmd) Run(s *session) error {
	if err := funnelPortCheck(c.PublicPort); err != nil {
		return err
	}
	env, name, err := s.funnelMachine(c.Machine)
	if err != nil {
		return err
	}
	if err := s.cl.DeclineTailnetFunnel(s.ctx, env, name, c.PublicPort); err != nil {
		return err
	}
	s.ui.Say(fmt.Sprintf("%s/%s: what the Vagrantfile asks for on public port %d is declined. It stays declined until the Vagrantfile asks for something else.", env, name, c.PublicPort))
	return nil
}

func funnelPortCheck(p int) error {
	if !api.ValidFunnelPublicPort(p) {
		return failf("The public port is %d: Funnel serves 443, 8443 and 10000.", p)
	}
	return nil
}

// funnelMachine resolves the one machine the command is about.
func (s *session) funnelMachine(name string) (env, machine string, err error) {
	if err := s.daemon(false); err != nil {
		return "", "", err
	}
	env, names, err := s.tailnetTargets([]string{name})
	if err != nil {
		return "", "", err
	}
	if len(names) != 1 {
		return "", "", failf("%s is not a machine that exists; nothing was done.", name)
	}
	return env, names[0], nil
}

func (s *session) funnelOpen(c *TailnetFunnelOpenCmd) error {
	if c.Force && c.ConfirmURL == "" {
		return failf("-f does not skip the confirmation: a service is made public only when you type its public address. In a script, give the address with --confirm-url.")
	}
	if err := funnelPortCheck(c.PublicPort); err != nil {
		return err
	}
	if c.MachinePort < 0 || c.MachinePort > 65535 {
		return failf("--machine-port is %d: a port from 1 to 65535.", c.MachinePort)
	}
	if c.ConfirmURL == "" && !s.interactive() {
		return failf("Making a service public needs the public address typed in, and there is no terminal to ask on. In a script, give it with --confirm-url ADDRESS (nothing was opened).")
	}
	env, name, err := s.funnelMachine(c.Machine)
	if err != nil {
		return err
	}
	port, err := s.cl.TailnetFunnelPort(s.ctx, env, name, c.PublicPort)
	if err != nil {
		return err
	}
	mp := c.MachinePort
	if mp == 0 && port.Ask != nil {
		mp = port.Ask.MachinePort
	}
	if mp == 0 {
		return failf("--machine-port is needed: the machine's port that public port %d is to lead to.", c.PublicPort)
	}
	if port.URL == "" {
		return failf("The public address of %s/%s is not known yet: its device must be up on the tailnet first (`%s tailnet status %s`).", env, name, s.a.Prog, name)
	}
	confirm := c.ConfirmURL
	if confirm == "" {
		s.ui.Raw(fmt.Sprintf("    %s/%s port %d will be public at\n\n        %s\n\n    %s\n    It stays public until you close it, and ends when the machine is destroyed or made again.\n\n",
			env, name, mp, port.URL, port.Notice))
		s.ui.Prompt("    Type the address above to make it public: ")
		in := bufio.NewReader(s.a.Stdin)
		line, err := s.readLine(in)
		if err != nil {
			return err
		}
		confirm = strings.TrimSpace(line)
		if !api.SameFunnelURL(confirm, port.URL) {
			s.ui.Say("That is not the address, so nothing was made public.")
			return &exitError{Code: 1}
		}
	}
	rule, err := s.cl.OpenTailnetFunnel(s.ctx, env, name, c.PublicPort, api.TailnetFunnelRequest{MachinePort: mp, ConfirmURL: confirm})
	if err != nil {
		return err
	}
	if s.ui.mr {
		s.printFunnelRule(env+"/"+name, rule)
		return nil
	}
	s.ui.Say(fmt.Sprintf("%s/%s: port %d is public at %s (%s).", env, name, rule.MachinePort, rule.URL, funnelStateWords(rule)))
	s.ui.Say("Close it with `" + s.a.Prog + " tailnet funnel close " + name + " " + fmt.Sprint(c.PublicPort) + "`.")
	return nil
}

func funnelStateWords(r api.TailnetFunnelRule) string {
	switch r.State {
	case api.FunnelUp:
		return "up"
	case api.FunnelPending:
		return "starting"
	case api.FunnelHalted:
		return "not served while the machine is not running"
	case api.FunnelError:
		if r.Message != "" {
			return "error: " + r.Message
		}
		return "error"
	}
	return r.State
}

func (s *session) printFunnelRule(name string, r api.TailnetFunnelRule) {
	if s.ui.mr {
		p := fmt.Sprintf("funnel-%d", r.PublicPort)
		s.ui.Record(name, p+"-state", r.State)
		s.ui.Record(name, p+"-machine-port", fmt.Sprint(r.MachinePort))
		if r.URL != "" {
			s.ui.Record(name, p+"-url", r.URL)
		}
		if r.Message != "" {
			s.ui.Record(name, p+"-message", r.Message)
		}
		s.ui.Record(name, p+"-source", r.Source)
		return
	}
	s.ui.Say(fmt.Sprintf("%-28s PUBLIC  %s -> port %d  %s", name, strings.TrimSuffix(r.URL, "/"), r.MachinePort, funnelStateWords(r)))
}

// printFunnelAsk lists what a Vagrantfile asks for.
func (s *session) printFunnelAsk(a api.TailnetFunnelAsk) {
	name := string(a.Environment) + "/" + string(a.Machine)
	if s.ui.mr {
		p := fmt.Sprintf("funnel-ask-%d", a.PublicPort)
		s.ui.Record(name, p+"-state", a.State)
		s.ui.Record(name, p+"-machine-port", fmt.Sprint(a.MachinePort))
		return
	}
	what := map[string]string{
		api.FunnelAskPending:     "waiting for you: `" + s.a.Prog + " tailnet funnel open " + string(a.Machine) + " " + fmt.Sprint(a.PublicPort) + "`",
		api.FunnelAskDeclined:    "declined",
		api.FunnelAskNeedsMember: "needs the machine to be a member of the tailnet first",
		api.FunnelAskForbidden:   "this daemon does not allow Funnel (tailscale.funnel: forbid)",
	}[a.State]
	s.ui.Say(fmt.Sprintf("%-28s asks   public port %d -> port %d  %s", name, a.PublicPort, a.MachinePort, what))
}

func (s *session) funnelStatus(args []string) error {
	if err := s.daemon(false); err != nil {
		return err
	}
	only := map[string]bool{}
	envOnly := ""
	if len(args) > 0 {
		env, names, err := s.tailnetTargets(args)
		if err != nil {
			return err
		}
		envOnly = env
		for _, n := range names {
			only[n] = true
		}
	}
	ov, err := s.cl.Tailnet(s.ctx)
	if err != nil {
		return err
	}
	want := func(env, m api.Name) bool { return len(args) == 0 || (string(env) == envOnly && only[string(m)]) }
	var shown int
	for _, m := range ov.Machines {
		if !want(m.Environment, m.Machine) {
			continue
		}
		for _, r := range m.Funnel {
			s.printFunnelRule(string(m.Environment)+"/"+string(m.Machine), r)
			shown++
		}
	}
	for _, a := range ov.FunnelRequests {
		if want(a.Environment, a.Machine) {
			s.printFunnelAsk(a)
			shown++
		}
	}
	if ov.FunnelForbidden && !s.ui.mr {
		s.ui.Say("This daemon does not allow Funnel (tailscale.funnel: forbid).")
	}
	if shown == 0 && !s.ui.mr {
		s.ui.Say("Nothing is public through Funnel.")
	}
	return nil
}
