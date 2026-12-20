package vagrantcli

import (
	"bufio"
	"fmt"
	"strings"
	"time"

	"github.com/moriyoshi/wei/api"
	"github.com/moriyoshi/wei/client"
	"github.com/moriyoshi/wei/internal/sshagent"
)

// SSHAgentCmd is `ssh-agent`: the person's SSH agent used by the programs of a machine through the daemon, and the person's
// decisions about it (docs/ssh-agent.md). Only a person decides: a Vagrantfile can say what a project needs, there is no MCP
// tool, and the commands refuse to run through a plain-http address of another computer. A bare `ssh-agent` is `ssh-agent status`.
type SSHAgentCmd struct {
	Status  SSHAgentStatusCmd  `cmd:"" default:"withargs" help:"Shows the agent forwarding of the machines, and the signatures that wait for you."`
	Pending SSHAgentPendingCmd `cmd:"" help:"Lists the signatures that wait for you to allow or deny them; --watch goes on listing new ones."`
	Allow   SSHAgentAllowCmd   `cmd:"" help:"Allows a signature that waits (by its ID): once, or for some minutes for the same kind of thing."`
	Deny    SSHAgentDenyCmd    `cmd:"" help:"Denies a signature that waits (by its ID)."`
	Set     SSHAgentSetCmd     `cmd:"" help:"Sets your own policy for machines: which keys, which hosts, whether each signature is confirmed (or turns forwarding off)."`
	Reset   SSHAgentResetCmd   `cmd:"" help:"Removes your own policy of machines; the Vagrantfile's applies again."`
	Log     SSHAgentLogCmd     `cmd:"" help:"Shows the last requests, questions and decisions of an environment."`
}

type sshAgentEnvFlag struct {
	Env string `name:"env" help:"The environment (default: the project's)."`
}

type SSHAgentStatusCmd struct {
	machineArgs
}

func (c *SSHAgentStatusCmd) Run(s *session) error { return s.sshAgentStatus(c) }

func sshAgentOriginWords(m api.SSHAgentMachine) string {
	switch m.Origin {
	case "vagrantfile":
		return "from the Vagrantfile"
	case "person":
		return "set by a person"
	}
	return "not turned on"
}

func sshAgentPolicyWords(p api.SSHAgentPolicy) string {
	var w []string
	if len(p.Keys) == 0 {
		w = append(w, "every key")
	} else {
		w = append(w, fmt.Sprintf("%d chosen key(s)", len(p.Keys)))
	}
	if len(p.Hosts) > 0 {
		w = append(w, fmt.Sprintf("signs only for %d named host(s)", len(p.Hosts)))
	}
	if p.Confirm == api.SSHAgentConfirmNever {
		w = append(w, "no questions")
	} else {
		w = append(w, "you confirm each signature")
	}
	switch p.Source {
	case api.SSHAgentSourceCLI:
		w = append(w, "only the agent of your own command line")
	case api.SSHAgentSourceDaemon:
		w = append(w, "only the daemon's agent")
	}
	return strings.Join(w, "; ")
}

// sshAgentLastSessionRecord is the machine-readable word for how the machine's last session went: socket, no-socket:<why> or none yet.
func sshAgentLastSessionRecord(m api.SSHAgentMachine) string {
	ls := m.LastSession
	switch {
	case ls == nil:
		return "none"
	case ls.Socket && ls.Why != "":
		return "socket:" + ls.Why
	case ls.Socket:
		return "socket"
	}
	return "no-socket:" + ls.Why
}

// sshAgentSessionWords says whether the machine's shells get an agent socket and, when they do not, why (a web terminal or a provisioner
// carries no command-line agent, so without an agent of the daemon's own it has none). Empty: nothing to say.
func sshAgentSessionWords(m api.SSHAgentMachine) string {
	ls := m.LastSession
	switch {
	case ls == nil && m.Global == "absent" && m.Policy.Source != api.SSHAgentSourceCLI:
		return "no session began yet; with no agent of the daemon's own, web terminals and provisioners get none (ssh_agent.socket or ssh_agent.command), and only wei ssh offers yours"
	case ls == nil:
		return ""
	case !ls.Socket:
		return "the last session got no socket: " + ls.Message
	case ls.Why == api.SSHAgentWhyAgentDown:
		return "the last session got a socket, but the daemon's agent does not answer: " + ls.Message
	}
	return ""
}

func (s *session) sshAgentStatus(c *SSHAgentStatusCmd) error {
	if err := s.daemon(false); err != nil {
		return err
	}
	ov, err := s.cl.SSHAgent(s.ctx)
	if err != nil {
		return err
	}
	ts, terr := s.targets(targetSpec{mode: allMachines, needsIncus: true}, c.Machines)
	if s.ui.mr {
		s.ui.Record("", "ssh-agent-enabled", fmt.Sprint(ov.Enabled))
		s.ui.Record("", "ssh-agent-global", ov.Global.State)
		s.ui.Record("", "ssh-agent-pending", fmt.Sprint(len(ov.Pending)))
	} else if !ov.Enabled {
		s.ui.Say("Agent forwarding is off in this daemon (ssh_agent.enabled in its configuration).")
	} else {
		switch ov.Global.State {
		case "ok":
			s.ui.Say("The daemon's own agent (" + ov.Global.Kind + ") answers.")
		case "down":
			s.ui.Say("The daemon's own agent (" + ov.Global.Kind + ") does not answer: " + ov.Global.Message)
		default:
			s.ui.Say("The daemon has no agent of its own (ssh_agent.socket, ssh_agent.command): web terminals and provisioners get none; a machine gets the agent of the command line that opens its session.")
		}
	}
	if terr == nil {
		for _, mi := range ts.Selected {
			m, err := s.cl.MachineSSHAgent(s.ctx, ts.Env, mi.Name)
			if err != nil {
				return err
			}
			name := ts.Env + "/" + mi.Name
			if s.ui.mr {
				s.ui.Record(name, "ssh-agent-enabled", fmt.Sprint(m.Enabled))
				s.ui.Record(name, "ssh-agent-origin", m.Origin)
				if m.Enabled {
					s.ui.Record(name, "ssh-agent-confirm", m.Policy.Confirm)
					s.ui.Record(name, "ssh-agent-source", m.Policy.Source)
					s.ui.Record(name, "ssh-agent-last-session", sshAgentLastSessionRecord(m))
				}
				continue
			}
			if !m.Enabled {
				s.ui.Say(fmt.Sprintf("%-28s agent forwarding is off (%s)", name, sshAgentOriginWords(m)))
				continue
			}
			s.ui.Say(fmt.Sprintf("%-28s %s: %s", name, sshAgentOriginWords(m), sshAgentPolicyWords(m.Policy)))
			s.ui.Say(fmt.Sprintf("%-28s %d session(s), %d agent(s) offered by command lines; %d listed, %d signed, %d refused, %d asked, %d denied", "",
				m.Sessions, m.Leases, m.Counters.Listed, m.Counters.Signed, m.Counters.Refused, m.Counters.Asked, m.Counters.Denied))
			if w := sshAgentSessionWords(m); w != "" {
				s.ui.Say(fmt.Sprintf("%-28s %s", "", w))
			}
			for _, h := range m.Hosts {
				s.ui.Say(fmt.Sprintf("%-28s host %s: %s", "", strings.Join(h.Names, ","), strings.Join(h.Fingerprints, " ")))
			}
			for _, p := range m.Problems {
				s.ui.Say(fmt.Sprintf("%-28s problem: %s", "", p))
			}
		}
	}
	if s.ui.mr {
		s.printSSHAgentPending(ov.Pending)
		return nil
	}
	if len(ov.Pending) == 0 {
		s.ui.Say("Nothing waits for you.")
		return nil
	}
	s.ui.Say("")
	s.printSSHAgentPending(ov.Pending)
	return nil
}

func sshAgentPurposeWords(p api.SSHAgentPurpose) string {
	switch p.Kind {
	case "userauth":
		who := ""
		if p.User != "" {
			who = p.User + " (as the machine says) "
		}
		if len(p.HostNames) > 0 {
			return "log in " + who + "to " + strings.Join(p.HostNames, ", ")
		}
		if p.HostFingerprint != "" {
			return "log in " + who + "to a host with key " + p.HostFingerprint
		}
		return "log in " + who + "(to a host it did not say)"
	case "sshsig":
		return "sign a message in the namespace " + p.Namespace
	}
	return "sign something that is neither a login nor a signed message (data " + p.Digest + ")"
}

func (s *session) printSSHAgentPending(ps []api.SSHAgentAsked) {
	for _, p := range ps {
		if p.State != "waiting" && !s.ui.mr {
			continue
		}
		who := p.Environment + "/" + p.Machine
		if s.ui.mr {
			s.ui.Record(p.ID, "ssh-agent-pending", sshAgentPurposeWords(p.Purpose), who, p.State)
			continue
		}
		extra := ""
		if p.Attempts > 1 {
			extra = fmt.Sprintf(", %d tries", p.Attempts)
		}
		s.ui.Say(fmt.Sprintf("%-12s %-30s %s%s [%s]", p.ID, who, sshAgentPurposeWords(p.Purpose), extra, p.State))
		line := "with key " + p.Key.Fingerprint
		if p.Key.Comment != "" {
			line += " (" + p.Key.Comment + ")"
		}
		s.ui.Say(fmt.Sprintf("%-12s %s", "", line))
		if p.Program != nil && p.Program.Name != "" {
			s.ui.Say(fmt.Sprintf("%-12s asked by %s (pid %d), as the machine reports", "", p.Program.Name, p.Program.PID))
		}
		if p.Purpose.Kind == "other" {
			s.ui.Say(fmt.Sprintf("%-12s this can only be allowed once", ""))
		}
	}
}

// ---- pending ----

type SSHAgentPendingCmd struct {
	Watch bool `short:"w" name:"watch" help:"Keep running and list new requests as they come."`
	sshAgentEnvFlag
}

func (c *SSHAgentPendingCmd) Run(s *session) error {
	if err := s.daemon(false); err != nil {
		return err
	}
	list := func() ([]api.SSHAgentAsked, error) {
		if c.Env != "" {
			return s.cl.SSHAgentPending(s.ctx, c.Env)
		}
		ov, err := s.cl.SSHAgent(s.ctx)
		return ov.Pending, err
	}
	ps, err := list()
	if err != nil {
		return err
	}
	var waiting []api.SSHAgentAsked
	seen := map[string]int{}
	for _, p := range ps {
		if p.State == "waiting" {
			waiting = append(waiting, p)
		}
		seen[p.ID] = p.Attempts
	}
	if len(waiting) == 0 && !c.Watch {
		s.ui.Say("Nothing waits for you.")
		return nil
	}
	s.printSSHAgentPending(waiting)
	if !c.Watch {
		return nil
	}
	w := s.cl.WatchState(s.ctx)
	defer w.Close()
	for {
		ev, err := w.Next()
		if err != nil {
			if s.ctx.Err() != nil {
				return nil
			}
			return err
		}
		if ev.Kind != api.StateKindSSHAgent || ev.SSHAgent == nil {
			continue
		}
		var fresh []api.SSHAgentAsked
		for _, p := range ev.SSHAgent.Pending {
			if c.Env != "" && p.Environment != c.Env {
				continue
			}
			if p.State != "waiting" {
				continue
			}
			if n, ok := seen[p.ID]; !ok || (p.Attempts > n && p.Attempts%10 == 1) {
				fresh = append(fresh, p)
			}
			seen[p.ID] = p.Attempts
		}
		s.printSSHAgentPending(fresh)
	}
}

// ---- allow and deny ----

type SSHAgentAllowCmd struct {
	ID      string `arg:"" name:"id" help:"The ID of a request that waits (see 'ssh-agent pending')."`
	Minutes int    `name:"minutes" placeholder:"N" help:"Also let the machine do the same kind of thing with the same key (a login to the same host, a message in the same namespace) for N minutes (the daemon caps it). Default: this one request."`
	sshAgentEnvFlag
}

type SSHAgentDenyCmd struct {
	ID string `arg:"" name:"id" help:"The ID of a request that waits."`
	sshAgentEnvFlag
}

func (c *SSHAgentAllowCmd) Run(s *session) error {
	d := api.SSHAgentDecision{Decision: "allow", Scope: "once"}
	if c.Minutes != 0 {
		if c.Minutes < 1 || c.Minutes > 1440 {
			return failf("--minutes is not between 1 and 1440.")
		}
		d.Scope, d.Minutes = "minutes", c.Minutes
	}
	return s.sshAgentDecide(c.ID, c.Env, d)
}

func (c *SSHAgentDenyCmd) Run(s *session) error {
	return s.sshAgentDecide(c.ID, c.Env, api.SSHAgentDecision{Decision: "deny"})
}

func (s *session) sshAgentDecide(id, env string, d api.SSHAgentDecision) error {
	if err := s.daemon(false); err != nil {
		return err
	}
	if env == "" {
		ov, err := s.cl.SSHAgent(s.ctx)
		if err != nil {
			return err
		}
		for _, p := range ov.Pending {
			if p.ID == id {
				env = p.Environment
			}
		}
		if env == "" {
			return failf("No request %s waits. See `%s ssh-agent pending`.", id, s.a.Prog)
		}
	}
	res, err := s.cl.DecideSSHAgent(s.ctx, env, id, d)
	if err != nil {
		if client.IsNotFound(err) {
			return failf("No request %s waits in environment %s.", id, env)
		}
		return err
	}
	word := "Allowed"
	if res.State == "denied" {
		word = "Denied"
	}
	if res.State == "expired" {
		word = "The request had given up; it is " + d.Decision + "ed for the next try:"
	}
	s.ui.Say(fmt.Sprintf("%s %s: %s.", word, id, sshAgentPurposeWords(res.Purpose)))
	return nil
}

// ---- set and reset ----

type SSHAgentSetCmd struct {
	machineArgs
	Key     []string `name:"key" placeholder:"SHA256:..." help:"Only this key is listed and signs, by its fingerprint (as ssh-keygen -l prints it). Can be repeated. Default: every key of the agent."`
	Host    []string `name:"host" placeholder:"NAME" help:"Signing for logins to this host only: a name that your known_hosts files know, or 'name SHA256:...'. Can be repeated. Default: any host."`
	Confirm string   `name:"confirm" enum:"each,never," default:"" help:"each: you decide every signature (the default). never: no questions."`
	Source  string   `name:"source" enum:"any,cli,daemon," default:"" help:"any: the agent of the command line that opens the session, else the daemon's (the default). cli: only the former. daemon: only the latter."`
	Off     bool     `name:"off" help:"Turn agent forwarding off for these machines, whatever their Vagrantfile says."`
	Yes     bool     `name:"yes" short:"y" help:"Don't ask before 'never' with every key lets every program of the machine sign with every key."`
	sshAgentEnvFlag
}

// userKnownHosts are the files in which the command line resolves bare host names before it sends them.
func (s *session) userKnownHosts() []string {
	var files []string
	if home, err := s.a.Home(); err == nil {
		files = append(files, home+"/.ssh/known_hosts")
	}
	return append(files, "/etc/ssh/ssh_known_hosts")
}

// resolveHostEntries turns the bare names of `hosts` into `name SHA256:...` lines, with the host keys of the person's own known_hosts
// files: what is sent is what the person's files said now. An entry that resolves to nothing is refused here, naming it.
func (s *session) resolveHostEntries(hosts []string) ([]string, error) {
	kh := sshagent.KnownHosts{Files: s.userKnownHosts()}
	var out []string
	for i, h := range hosts {
		if len(strings.Fields(h)) != 1 {
			out = append(out, h)
			continue
		}
		e, err := sshagent.ParseHostEntry(h, kh)
		if err != nil {
			return nil, failf("host %d (%s): %v", i+1, h, err)
		}
		for _, fp := range e.Fingerprints {
			out = append(out, strings.Join(e.Names, ",")+" "+fp)
		}
	}
	return out, nil
}

func (c *SSHAgentSetCmd) Run(s *session) error {
	if err := s.daemon(false); err != nil {
		return err
	}
	ts, err := s.targets(targetSpec{mode: allMachines, needsIncus: true}, c.Machines)
	if err != nil {
		return err
	}
	pol := api.SSHAgentPolicy{Enabled: !c.Off, Keys: c.Key, Confirm: c.Confirm, Source: c.Source}
	if c.Off && (len(c.Key) > 0 || len(c.Host) > 0 || c.Confirm != "" || c.Source != "") {
		return failf("--off turns forwarding off; it takes no other option.")
	}
	if pol.Hosts, err = s.resolveHostEntries(c.Host); err != nil {
		return err
	}
	if pol.Enabled && pol.Confirm == api.SSHAgentConfirmNever && len(pol.Keys) == 0 && len(pol.Hosts) == 0 && !c.Yes {
		if !s.interactive() {
			return failf("--confirm never with no --key and no --host lets every program of the machine sign with every key of the agent without asking. Say --yes to mean it.")
		}
		ok, _ := s.confirm(bufioReader(s), "Every program in the machine, and everything that runs there as any user, will sign with every key of your agent without asking. Continue? [y/N] ")
		if !ok {
			return failf("Nothing was changed.")
		}
	}
	for _, mi := range ts.Selected {
		m, err := s.cl.SetSSHAgent(s.ctx, ts.Env, mi.Name, pol)
		if err != nil {
			return err
		}
		if m.Enabled {
			s.ui.Info(mi.Name, "Agent forwarding: "+sshAgentPolicyWords(m.Policy)+".")
		} else {
			s.ui.Info(mi.Name, "Agent forwarding is off.")
		}
		for _, p := range m.Problems {
			s.ui.Warn(mi.Name, p)
		}
	}
	return nil
}

type SSHAgentResetCmd struct {
	machineArgs
}

func (c *SSHAgentResetCmd) Run(s *session) error {
	if err := s.daemon(false); err != nil {
		return err
	}
	ts, err := s.targets(targetSpec{mode: allMachines, needsIncus: true}, c.Machines)
	if err != nil {
		return err
	}
	for _, mi := range ts.Selected {
		m, err := s.cl.ResetSSHAgent(s.ctx, ts.Env, mi.Name)
		if err != nil {
			return err
		}
		if m.Enabled {
			s.ui.Info(mi.Name, "The Vagrantfile's policy applies again: "+sshAgentPolicyWords(m.Policy)+".")
		} else {
			s.ui.Info(mi.Name, "Your policy is removed; the machine's Vagrantfile has no agent forwarding.")
		}
	}
	return nil
}

func bufioReader(s *session) *bufio.Reader { return bufio.NewReader(s.a.Stdin) }

// ---- log ----

type SSHAgentLogCmd struct {
	Lines int `short:"n" name:"lines" default:"50" help:"How many of the last entries."`
	sshAgentEnvFlag
}

func (c *SSHAgentLogCmd) Run(s *session) error {
	if err := s.daemon(false); err != nil {
		return err
	}
	env, err := s.tailnetEnvOf(c.Env)
	if err != nil {
		return err
	}
	l, err := s.cl.SSHAgentLog(s.ctx, env)
	if err != nil {
		return err
	}
	es := l.Entries
	if c.Lines > 0 && len(es) > c.Lines {
		es = es[len(es)-c.Lines:]
	}
	if len(es) == 0 {
		s.ui.Say("Nothing was logged for environment " + env + ".")
		return nil
	}
	for _, e := range es {
		what := e.Kind
		if e.Outcome != "" {
			what += " " + e.Outcome
		}
		line := fmt.Sprintf("%s %-14s %-14s", e.Time.Local().Format(time.TimeOnly), e.Machine, what)
		if e.Purpose.Kind != "" {
			line += " " + sshAgentPurposeWords(e.Purpose)
		}
		if e.Key != "" {
			line += " key " + e.Key
		}
		if e.Reason != "" {
			line += " (" + e.Reason + ")"
		}
		if e.By != "" {
			line += " by " + e.By
		}
		if s.ui.mr {
			s.ui.Record(e.Machine, "ssh-agent-log", e.Kind, e.Outcome, e.Reason)
			continue
		}
		s.ui.Say(line)
	}
	return nil
}
