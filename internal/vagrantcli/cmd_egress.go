package vagrantcli

import (
	"errors"
	"fmt"
	"io"
	"os"
	"slices"
	"sort"
	"strings"
	"time"

	"github.com/moriyoshi/wei/api"
	"github.com/moriyoshi/wei/client"
)

// EgressCmd is `egress`: how isolated machines reach the internet through their guest agent, and the person's decisions about
// it. Only a person decides: the Vagrantfile can list what a project needs (it is honoured within the daemon's cap), and there
// is no MCP tool. A bare `egress` is `egress status`.
type EgressCmd struct {
	Status  EgressStatusCmd  `cmd:"" default:"withargs" help:"Shows the way out of the machines, and the questions that wait for you."`
	Pending EgressPendingCmd `cmd:"" help:"Lists the connections that wait for you to allow or deny them; --watch goes on listing new ones."`
	Allow   EgressAllowCmd   `cmd:"" help:"Allows a connection that waits (by its ID), or a destination (a name, *.name, **.name, an address, a CIDR); --plugin NAME makes it a plugin's."`
	Deny    EgressDenyCmd    `cmd:"" help:"Denies a connection that waits (by its ID), or a destination."`
	Rules   EgressRulesCmd   `cmd:"" help:"Lists the rules of an environment, or removes one."`
	Log     EgressLogCmd     `cmd:"" help:"Shows the last connections, questions and decisions of an environment."`
	Unmute  EgressUnmuteCmd  `cmd:"" help:"Asks about a muted machine's connections again."`
	Adopt   EgressAdoptCmd   `cmd:"" help:"Makes the allow rules of the Vagrantfile your own (when the daemon only proposes them, or to change them yourself)."`
	Forget  EgressForgetCmd  `cmd:"" help:"Removes every rule that a person made in the environment (the Vagrantfile's stay)."`
	CA      EgressCACmd      `cmd:"" name:"ca" help:"Shows the CA certificate of HTTPS inspection, or makes it again."`
}

type egressEnvFlag struct {
	Env string `name:"env" help:"The environment (default: the project's)."`
}

type EgressStatusCmd struct {
	machineArgs
	egressEnvFlag
}

func (c *EgressStatusCmd) Run(s *session) error { return s.egressStatus(c) }

// egressViaWords names the way out, and says whether the spec chose it or it is the default of the isolation.
func egressViaWords(m api.EgressMachine) string {
	var w string
	switch m.Via {
	case api.EgressTransparent:
		w = "transparent (every TCP connection and DNS request goes to the host, and the programs need no settings)"
	case api.EgressProxy:
		w = "through the proxy"
	default:
		w = "no way out"
	}
	if m.ViaDefault {
		w += "; the default of isolation " + string(m.Isolation) + ", set egress to say another"
	}
	return w
}

// peersNetworkWords says what the machines of a peers environment can do to each other: filtered (the host holds each to its own MAC and
// IP address), routed (and they reach each other through the host) or open (they can pose as each other and redirect each other's traffic). "" when the machine has no peers' network.
func peersNetworkWords(m api.EgressMachine) string {
	if m.Isolation != api.IsolationPeers {
		return ""
	}
	if m.PeerNetwork == api.PeerOpen {
		return "open: nothing stops a machine of the environment from taking another's address, answering its DHCP requests or redirecting its traffic"
	}
	if m.PeerNetwork == api.PeerRouted {
		return "routed: the host holds each machine to its own MAC and IP address, and the machines reach each other only through the host's firewall"
	}
	return "filtered: the host holds each machine to its own MAC and IP address"
}

func egressStateWords(m api.EgressMachine) string {
	what := "proxy"
	if m.Via == api.EgressTransparent {
		what = "transparent way out"
	}
	switch m.State {
	case "ok":
		if m.Via == api.EgressTransparent {
			return "transparent way out in place"
		}
		return "proxy attached"
	case "off":
		if m.Reason != "" {
			return "no way out: " + m.Reason
		}
		return "no way out"
	case "stopped":
		return "machine not running"
	case "away":
		if m.Via == api.EgressTransparent {
			return "transparent way out not in place yet" + egressReason(m)
		}
		return "proxy not attached yet" + egressReason(m)
	case "down":
		return what + " can't work (the machine has no way out)" + egressReason(m)
	case "unsupported":
		return "this machine can't have the " + what + egressReason(m)
	}
	return m.State
}

func egressInspectionWords(in *api.EgressInspection) string {
	switch in.State {
	case api.InspectionOK:
		return "on; the machine trusts the environment's CA"
	case api.InspectionPending:
		return "being set up" + egressWhy(in.Reason)
	case api.InspectionDown:
		return "not working yet" + egressWhy(in.Reason)
	case api.InspectionUnsupported:
		return "this machine can't trust the CA, so connections that a rule inspects are refused" + egressWhy(in.Reason)
	}
	return in.State
}

// egressResolverWords says in a line how the machine gets the names of its environment: its agent's resolver, and whether the machine's own
// resolution reaches it.
func egressResolverWords(r *api.EgressResolver) string {
	switch r.State {
	case api.ResolverOK:
		how := r.Pointed
		if how == "" {
			how = "the machine's own settings"
		}
		return fmt.Sprintf("the agent's resolver, through %s; %d name(s), generation %d", how, r.Records, r.Generation)
	case api.ResolverFallback:
		return "the agent's resolver is not reached by the machine's own resolution; the machines' short names are in /etc/hosts" + egressWhy(r.Reason)
	case api.ResolverPending:
		return "being set up" + egressWhy(r.Reason)
	case api.ResolverStopped:
		return "the machine is stopped"
	case api.ResolverDown:
		return "the agent's resolver is not working" + egressWhy(r.Reason)
	case api.ResolverUnsupported:
		return "this machine has no resolver" + egressWhy(r.Reason)
	}
	return "its own (the agent's resolver is not used)" + egressWhy(r.Reason)
}

func egressWhy(r string) string {
	if r == "" {
		return ""
	}
	return ": " + r
}

func egressReason(m api.EgressMachine) string {
	if m.Reason == "" {
		return ""
	}
	return ": " + m.Reason
}

func (s *session) egressStatus(c *EgressStatusCmd) error {
	if err := s.daemon(false); err != nil {
		return err
	}
	ov, err := s.cl.Egress(s.ctx)
	if err != nil {
		return err
	}
	env := c.Env
	if env == "" {
		if e, err := s.tailnetEnvOf(""); err == nil {
			env = e
		}
	}
	var ee *api.EgressEnvironment
	if env != "" {
		if v, err := s.cl.EnvironmentEgress(s.ctx, env); err == nil {
			ee = &v
		}
	}
	if s.ui.mr {
		s.ui.Record("", "egress-enabled", fmt.Sprint(ov.Enabled))
		s.ui.Record("", "egress-pending", fmt.Sprint(len(ov.Pending)))
		if ee != nil {
			s.recordEgressPlugins(ee.Plugins)
			for _, m := range ee.Machines {
				name := string(m.Environment) + "/" + string(m.Machine)
				s.ui.Record(name, "egress-state", m.State)
				s.ui.Record(name, "egress-via", string(m.Via))
				s.ui.Record(name, "egress-via-default", fmt.Sprint(m.ViaDefault))
				if w := peersNetworkWords(m); w != "" {
					s.ui.Record(name, "egress-peer-network", string(m.PeerNetwork))
				}
				if m.Inspection != nil {
					s.ui.Record(name, "egress-inspection", m.Inspection.State)
				}
				if m.Resolver != nil {
					s.ui.Record(name, "egress-resolver", m.Resolver.State)
				}
				if m.BytesPerSecond > 0 {
					s.ui.Record(name, "egress-bytes-per-second", fmt.Sprint(m.BytesPerSecond))
				}
			}
		}
		return nil
	}
	if !ov.Enabled {
		s.ui.Say("Ways out for isolated machines are off (egress.enabled in the daemon's configuration).")
	}
	if ee != nil && len(ee.Machines) > 0 {
		for _, m := range ee.Machines {
			if len(c.Machines) > 0 && !slices.Contains(c.Machines, string(m.Machine)) {
				continue
			}
			s.ui.Say(fmt.Sprintf("%-28s %s, %s", string(m.Environment)+"/"+string(m.Machine), m.Isolation, egressStateWords(m)))
			s.ui.Say(fmt.Sprintf("%-28s way out: %s", "", egressViaWords(m)))
			if w := peersNetworkWords(m); w != "" {
				s.ui.Say(fmt.Sprintf("%-28s peers' network: %s", "", w))
			}
			if m.Via == api.EgressProxy || m.Via == api.EgressTransparent {
				s.ui.Say(fmt.Sprintf("%-28s %d connection(s) open; %d allowed, %d denied, %d refused", "", m.Connections, m.Counters.Allowed, m.Counters.Denied, m.Counters.Refused))
			}
			if r := m.Resolver; r != nil {
				s.ui.Say(fmt.Sprintf("%-28s names: %s", "", egressResolverWords(r)))
				for _, c := range r.Coverage {
					if c.State == "not_covered" {
						s.ui.Say(fmt.Sprintf("%-28s   %-12s %s%s", "", "not covered", c.Target, egressCoverageDetail(c.Detail)))
					}
				}
				// what the agent warns of (a file of the machine's resolution that something else keeps rewriting, a network manager it can't take over)
				for _, w := range r.Warnings {
					s.ui.Say(fmt.Sprintf("%-28s   warning: %s", "", w))
				}
			}
			if m.BytesPerSecond > 0 {
				s.ui.Say(fmt.Sprintf("%-28s held to %s a second in each direction", "", humanBytes(m.BytesPerSecond)))
			}
			if in := m.Inspection; in != nil && in.State != api.InspectionOff {
				line := "HTTPS inspection: " + egressInspectionWords(in)
				s.ui.Say(fmt.Sprintf("%-28s %s", "", line))
				for _, c := range in.Coverage {
					// What the machine's agent reported: text for a person, nothing the host acts on.
					s.ui.Say(fmt.Sprintf("%-28s   %-12s %s%s", "", strings.ReplaceAll(string(c.State), "_", " "), c.Target, egressCoverageDetail(c.Detail)))
				}
			}
			if m.Muted {
				s.ui.Say(fmt.Sprintf("%-28s muted: asking is paused after repeated denials; `%s egress unmute %s` asks again", "", s.a.Prog, m.Machine))
			}
			for _, w := range m.Warnings {
				s.ui.Say(fmt.Sprintf("%-28s warning: %s", "", w))
			}
		}
	} else if ee != nil && len(ee.Plugins) == 0 {
		s.ui.Say("No machine of environment " + env + " is isolated.")
	}
	if ee != nil {
		s.printEgressPlugins(ee.Plugins, c.Machines)
	}
	if ov.Helper.State != "ok" && ov.Helper.Message != "" && !s.ui.mr {
		s.ui.Say("Transparent way out: " + ov.Helper.Message)
	}
	if len(ov.Pending) == 0 {
		s.ui.Say("Nothing waits for you.")
		return nil
	}
	s.ui.Say("")
	s.printEgressPending(ov.Pending)
	return nil
}

// egressPluginStateWords says how a plugin's way out stands: its only way is the proxy of its guest agent.
func egressPluginStateWords(p api.EgressPlugin) string {
	if p.State == "stopped" {
		return "the plugin's container is not running"
	}
	return egressStateWords(api.EgressMachine{Via: api.EgressProxy, State: p.State, Reason: p.Reason})
}

func egressPluginKindWords(p api.EgressPlugin) string {
	if p.Kind == api.EgressPluginThirdParty {
		return "third party"
	}
	return "first party"
}

// egressDeclaredWords is what a plugin's manifest lets it ask for, in a line.
func egressDeclaredWords(p api.EgressPlugin) string {
	var w []string
	for _, d := range p.Declared {
		if d == api.PluginEgressDaemon {
			continue
		}
		w = append(w, cleanText(d, false))
	}
	if p.DaemonRules {
		w = append(w, "rules that the daemon makes on your confirmed word (a Gossip remote)")
	}
	if len(w) == 0 {
		return "nothing of its own"
	}
	return strings.Join(w, ", ")
}

func (s *session) recordEgressPlugins(ps []api.EgressPlugin) {
	for _, p := range ps {
		name := string(p.Environment) + "/" + api.PluginSubject(string(p.Plugin))
		s.ui.Record(name, "egress-state", p.State)
		s.ui.Record(name, "egress-via", string(api.EgressProxy))
		s.ui.Record(name, "egress-plugin-kind", p.Kind)
		if p.Inspection != nil {
			s.ui.Record(name, "egress-inspection", p.Inspection.State)
		}
		if p.BytesPerSecond > 0 {
			s.ui.Record(name, "egress-bytes-per-second", fmt.Sprint(p.BytesPerSecond))
		}
	}
}

// printEgressPlugins prints a row for each plugin that has a way out of its own, after the machines'. only, when it is not empty, names the
// subjects wanted (`plugin:NAME`, or the plugin's name when it is not also a machine's).
func (s *session) printEgressPlugins(ps []api.EgressPlugin, only []string) {
	for _, p := range ps {
		if len(only) > 0 && !slices.Contains(only, api.PluginSubject(string(p.Plugin))) && !slices.Contains(only, string(p.Plugin)) {
			continue
		}
		s.ui.Say(fmt.Sprintf("%-28s plugin (%s), %s", string(p.Environment)+"/plugin "+string(p.Plugin), egressPluginKindWords(p), egressPluginStateWords(p)))
		s.ui.Say(fmt.Sprintf("%-28s may ask for: %s", "", egressDeclaredWords(p)))
		s.ui.Say(fmt.Sprintf("%-28s %d connection(s) open; %d allowed, %d denied, %d refused", "", p.Connections, p.Counters.Allowed, p.Counters.Denied, p.Counters.Refused))
		if p.BytesPerSecond > 0 {
			s.ui.Say(fmt.Sprintf("%-28s held to %s a second in each direction", "", humanBytes(p.BytesPerSecond)))
		}
		if in := p.Inspection; in != nil && in.State != api.InspectionOff {
			s.ui.Say(fmt.Sprintf("%-28s HTTPS inspection: %s", "", egressInspectionWords(in)))
		}
		if p.Muted {
			s.ui.Say(fmt.Sprintf("%-28s muted: asking is paused after repeated denials", ""))
		}
	}
}

func egressDest(p api.EgressPending) string {
	d := p.Destination
	if p.Unicode != "" {
		d += " (" + p.Unicode + ")"
	}
	if p.Kind == "dns" {
		return d + " (name lookup)"
	}
	return fmt.Sprintf("%s:%d", d, p.Port)
}

// egressAskers names who asked: the machines, and the plugins as `NAME (plugin)` (`plugin:NAME` in a machine-readable record, the subject's own name).
func egressAskers(p api.EgressPending, record bool) string {
	var who []string
	who = append(who, p.Machines...)
	for _, pl := range p.Plugins {
		if record {
			who = append(who, api.PluginSubject(pl))
		} else {
			who = append(who, pl+" (plugin)")
		}
	}
	return strings.Join(who, ",")
}

func (s *session) printEgressPending(ps []api.EgressPending) {
	for _, p := range ps {
		who := string(p.Environment) + "/" + egressAskers(p, s.ui.mr)
		if s.ui.mr {
			s.ui.Record(p.ID, "egress-pending", egressDest(p), who, p.State)
			continue
		}
		extra := ""
		if p.Attempts > 1 {
			extra = fmt.Sprintf(", %d tries", p.Attempts)
		}
		s.ui.Say(fmt.Sprintf("%-12s %-30s %s%s [%s]", p.ID, who, egressDest(p), extra, p.State))
		if p.Address != "" && p.Address != p.Destination {
			line := "address " + p.Address
			if len(p.Names) > 0 {
				line += ", recently looked up as " + strings.Join(p.Names, ", ")
			}
			if p.ClaimedName != "" {
				line += ", the machine's own hello says " + p.ClaimedName + " (its word; the answer is for the address)"
			}
			s.ui.Say(fmt.Sprintf("%-12s %s", "", line))
		}
		if p.Program != nil && p.Program.Name != "" {
			s.ui.Say(fmt.Sprintf("%-12s asked by %s (pid %d), as the machine reports", "", p.Program.Name, p.Program.PID))
		}
		if len(p.Plugins) > 0 {
			s.ui.Say(fmt.Sprintf("%-12s asked by a plugin: answer with --scope once, or --scope plugin (a rule for the plugin; the default)", ""))
		}
		if p.Kind == "dns" {
			s.ui.Say(fmt.Sprintf("%-12s the machine looked this name up; allowing it lets the machine learn its addresses, whatever port it then uses", ""))
		}
		if p.Via == string(api.EgressTransparent) {
			s.ui.Say(fmt.Sprintf("%-12s through the transparent way out: the program that asked can't be known", ""))
		}
	}
}

type EgressPendingCmd struct {
	Watch bool `short:"w" name:"watch" help:"Keep running and list new questions as they come."`
	egressEnvFlag
}

func (c *EgressPendingCmd) Run(s *session) error {
	if err := s.daemon(false); err != nil {
		return err
	}
	list := func() ([]api.EgressPending, error) {
		if c.Env != "" {
			return s.cl.EgressPending(s.ctx, c.Env)
		}
		ov, err := s.cl.Egress(s.ctx)
		return ov.Pending, err
	}
	ps, err := list()
	if err != nil {
		return err
	}
	var waiting []api.EgressPending
	seen := map[string]int{}
	for _, p := range ps {
		if p.State == "waiting" || p.State == "muted" {
			waiting = append(waiting, p)
		}
		seen[p.ID] = p.Attempts
	}
	if len(waiting) == 0 && !c.Watch {
		s.ui.Say("Nothing waits for you.")
		return nil
	}
	s.printEgressPending(waiting)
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
		if ev.Kind != api.StateKindEgress || ev.Egress == nil {
			continue
		}
		var fresh []api.EgressPending
		for _, p := range ev.Egress.Pending {
			if c.Env != "" && string(p.Environment) != c.Env {
				continue
			}
			if p.State != "waiting" && p.State != "muted" {
				continue
			}
			if n, ok := seen[p.ID]; !ok || (p.Attempts > n && p.Attempts%10 == 1) {
				fresh = append(fresh, p)
			}
			seen[p.ID] = p.Attempts
		}
		s.printEgressPending(fresh)
	}
}

// ---- allow and deny ----

// egressHeaderFlags give the headers that the host adds to the requests of a rule, with their values; never as an argument.
type egressHeaderFlags struct {
	HeaderFile []string `name:"header-from-file" placeholder:"NAME=PATH" help:"Add this header to the requests of the rule (plain HTTP, or HTTPS with --inspect), with the value read from a file. Can be repeated."`
	HeaderIn   string   `name:"header-stdin" placeholder:"NAME" help:"Add this header to the requests of the rule, with the value read from standard input."`
	Header     []string `name:"header" placeholder:"NAME" help:"Add this header with a value that you type on the terminal (it is not shown). A value on the command line (NAME=VALUE) is refused: arguments are visible to every program on the computer."`
}

type egressRuleFlags struct {
	egressHeaderFlags
	Machine    string   `name:"machine" help:"A destination: the rule is for this machine only (default: the whole environment). A question: with --scope machine, the one machine the rule is for when several asked."`
	Plugin     string   `name:"plugin" placeholder:"NAME" help:"A destination: the rule is for this plugin of the environment (only for what its manifest declares; see 'plugin egress NAME'). Not with --machine."`
	Once       bool     `name:"once" help:"A question: --scope once. A destination: the rule ends after a few minutes (the daemon's egress.once_seconds), as an answer of once does."`
	Port       []int    `name:"port" short:"p" help:"The ports the rule is about (default: every port). Can be repeated."`
	Protocol   string   `name:"protocol" enum:"tls,http,ssh,any," default:"" help:"What the host expects to see on the connection: tls, http, ssh or any (default: by the port)."`
	ECH        bool     `name:"allow-ech" help:"Let a TLS hello that hides its server name (ECH) through."`
	Method     []string `name:"method" help:"Plain HTTP, or HTTPS with --inspect: the methods that are allowed. Can be repeated."`
	Path       []string `name:"path" help:"Plain HTTP, or HTTPS with --inspect: the paths (prefixes) that are allowed. Can be repeated."`
	Inspect    bool     `name:"inspect" help:"Inspect HTTPS: the host ends the TLS connection with the environment's CA (put in the machine's trust store), judges each request, and opens its own TLS connection to the server."`
	ClientCert string   `name:"client-cert" placeholder:"NAME" help:"With --inspect: present this client certificate (imported with 'certs client import') when the server asks for one."`
	DuringProv bool     `name:"during-provision" help:"The rule applies only while the machine is being provisioned."`
	For        string   `name:"for" help:"The rule ends after this long (for example 10m, 2h)."`
	UntilStop  bool     `name:"until-stop" help:"The rule ends when the machine stops."`
	Scope      string   `name:"scope" enum:"once,machine,environment,plugin," default:"" help:"For a question (by its ID): once (a few minutes), machine (the one that asked), or environment (default: machine); for a question of a plugin: once or plugin (default: plugin)."`
	egressEnvFlag
}

type EgressAllowCmd struct {
	Target string `arg:"" name:"id|destination" help:"The ID of a question that waits (see 'egress pending'), or a destination: a name, *.name (one label), **.name (any depth), an address, a CIDR."`
	egressRuleFlags
}

type EgressDenyCmd struct {
	Target string `arg:"" name:"id|destination" help:"The ID of a question that waits, or a destination."`
	egressRuleFlags
}

func (c *EgressAllowCmd) Run(s *session) error {
	return s.egressDecide("allow", c.Target, &c.egressRuleFlags)
}
func (c *EgressDenyCmd) Run(s *session) error {
	return s.egressDecide("deny", c.Target, &c.egressRuleFlags)
}

func isPendingID(t string) bool { return strings.HasPrefix(t, "p_") || strings.HasPrefix(t, "m_") }

func (f *egressRuleFlags) spec(host, action string) (api.EgressRuleRequest, error) {
	r := api.EgressRuleRequest{Action: action, Host: host, Ports: f.Port, Protocol: f.Protocol, Methods: f.Method, PathPrefixes: f.Path, Inspect: f.Inspect, ClientCert: api.Name(f.ClientCert), UntilStop: f.UntilStop, Machine: api.Name(f.Machine)}
	for i := range r.Methods {
		r.Methods[i] = strings.ToUpper(r.Methods[i])
	}
	if f.ECH {
		r.ECH = "allow"
	}
	if f.DuringProv {
		r.During = "provision"
	}
	if f.For != "" {
		d, err := time.ParseDuration(f.For)
		if err != nil || d < time.Second {
			return r, failf("--for %q is not a duration such as 10m or 2h.", f.For)
		}
		r.ExpiresIn = int(d.Seconds())
	}
	return r, nil
}

// credentials reads the values of the headers a rule adds, each from the one place the person named, and never from the command
// line itself.
func (s *session) egressCredentials(f *egressHeaderFlags) ([]api.EgressCredentialRequest, error) {
	var out []api.EgressCredentialRequest
	seen := map[string]bool{}
	add := func(name, value string) error {
		value = strings.TrimRight(value, "\r\n")
		l := strings.ToLower(name)
		if name == "" {
			return failf("A header needs a name.")
		}
		if seen[l] {
			return failf("The header %s is given twice.", name)
		}
		if value == "" {
			return failf("The value of the header %s is empty.", name)
		}
		seen[l] = true
		s.ui.mask.Add(value) // whatever is printed from here on does not show it
		out = append(out, api.EgressCredentialRequest{Header: name, Value: value})
		return nil
	}
	for _, hf := range f.HeaderFile {
		name, path, ok := strings.Cut(hf, "=")
		if !ok || path == "" {
			return nil, failf("--header-from-file takes NAME=PATH, the name of the header and the file with its value.")
		}
		b, err := os.ReadFile(path)
		if err != nil {
			var pe *os.PathError
			if errors.As(err, &pe) {
				err = pe.Err
			}
			return nil, failf("The file %s can't be read: %v.", path, err)
		}
		if len(b) > 8192 {
			return nil, failf("The file %s is too long for a header value.", path)
		}
		if err := add(name, string(b)); err != nil {
			return nil, err
		}
	}
	if f.HeaderIn != "" {
		b, err := io.ReadAll(io.LimitReader(s.a.Stdin, 8192))
		if err != nil {
			return nil, failf("The value of the header %s could not be read from standard input.", f.HeaderIn)
		}
		if err := add(f.HeaderIn, string(b)); err != nil {
			return nil, err
		}
	}
	for _, h := range f.Header {
		if strings.Contains(h, "=") {
			return nil, failf("--header takes only the name of the header: a value on the command line is visible to every program on this computer and stays in the shell's history. Use --header-from-file NAME=PATH, --header-stdin NAME, or give the name alone and type the value on the terminal. If you just typed a secret on a command line, delete that line from your history and make a new one.")
		}
		if !s.interactive() {
			return nil, failf("There is no terminal to ask for the value of the header %s. Use --header-from-file NAME=PATH, or --header-stdin NAME.", h)
		}
		s.ui.Prompt("Value of the header " + h + " (not shown): ")
		v, err := s.a.ReadSecret(s.a.Stdin)
		s.ui.Prompt("\n")
		if err != nil {
			return nil, failf("No value was entered for the header %s.", h)
		}
		if err := add(h, v); err != nil {
			return nil, err
		}
	}
	return out, nil
}

func (s *session) egressDecide(action, target string, f *egressRuleFlags) error {
	if f.Plugin != "" && f.Machine != "" {
		return failf("--plugin and --machine exclude each other: a rule is for a machine, for a plugin, or for the environment.")
	}
	if f.Once && f.Scope != "" && f.Scope != "once" {
		return failf("--once and --scope %s say different things: --once is --scope once.", f.Scope)
	}
	if f.Once && (f.For != "" || f.UntilStop) {
		return failf("--once already says how long the rule lasts: give it without --for and --until-stop.")
	}
	if len(f.HeaderFile)+len(f.Header) > 0 || f.HeaderIn != "" {
		if isPendingID(target) {
			return failf("Headers that the host adds are for a rule of your own: make one with `%s egress allow DESTINATION --header-from-file NAME=PATH` (an answer to a question can't carry a secret).", s.a.Prog)
		}
	}
	if err := s.daemon(false); err != nil {
		return err
	}
	if !isPendingID(target) {
		env, err := s.tailnetEnvOf(f.Env)
		if err != nil {
			return err
		}
		req, err := f.spec(target, action)
		if err != nil {
			return err
		}
		if f.Scope != "" && f.Scope != "once" {
			return failf("--scope %s is for a question (by its ID); a destination has --machine, --plugin or neither.", f.Scope)
		}
		if f.Once {
			once, err := s.egressOnceSeconds()
			if err != nil {
				return err
			}
			req.ExpiresIn = once
		}
		if req.Credentials, err = s.egressCredentials(&f.egressHeaderFlags); err != nil {
			return err
		}
		var r api.EgressRule
		if f.Plugin != "" {
			req.Machine = ""
			r, err = s.cl.AddPluginEgressRule(s.ctx, env, f.Plugin, req)
		} else {
			r, err = s.cl.AddEgressRule(s.ctx, env, req)
		}
		if err != nil {
			return s.egressRefusal(err, f.Plugin)
		}
		s.ui.Say(fmt.Sprintf("Rule %s: %s %s for %s.", r.ID, action, egressRuleWords(r), egressRuleFor(r)))
		return nil
	}
	ov, err := s.cl.Egress(s.ctx)
	if err != nil {
		return err
	}
	var p *api.EgressPending
	for i := range ov.Pending {
		if ov.Pending[i].ID == target {
			p = &ov.Pending[i]
		}
	}
	if p == nil {
		return failf("No question has the ID %s. `%s egress pending` lists them.", target, s.a.Prog)
	}
	forPlugin := len(p.Plugins) > 0
	scope := f.Scope
	if f.Once {
		scope = "once"
	}
	switch {
	case forPlugin:
		// A plugin's question is answered for once or for the plugin: a machine or an environment is not what asked.
		if f.Machine != "" {
			return failf("--machine is for a question of a machine; %s was asked by the plugin %s.", target, strings.Join(p.Plugins, ", "))
		}
		if f.Plugin != "" && !slices.Contains(p.Plugins, f.Plugin) {
			return failf("--plugin %s: question %s was asked by the plugin %s.", f.Plugin, target, strings.Join(p.Plugins, ", "))
		}
		if scope == "" {
			scope = "plugin"
		}
		if scope != "once" && scope != "plugin" {
			return failf("--scope %s: a plugin's question is answered with --scope once or --scope plugin (the plugin that asked); an environment or a machine is not what asked.", scope)
		}
	default:
		if f.Plugin != "" {
			return failf("--plugin is for a destination or a question of a plugin; %s was asked by a machine.", target)
		}
		if scope == "" {
			scope = "machine"
		}
		if scope == "plugin" {
			return failf("--scope plugin: question %s was asked by a machine, not by a plugin.", target)
		}
	}
	d := api.EgressDecision{Decision: action, Scope: scope, Machine: api.Name(f.Machine)}
	if len(f.Port) > 0 || f.Protocol != "" || f.ECH || f.Inspect || f.ClientCert != "" || len(f.Method) > 0 || len(f.Path) > 0 || f.DuringProv || f.For != "" || f.UntilStop {
		req, err := f.spec(p.Destination, action)
		if err != nil {
			return err
		}
		if len(req.Ports) == 0 {
			req.Ports = []int{p.Port}
		}
		spec := req.Spec()
		d.Rule = &spec
	}
	res, err := s.cl.DecideEgress(s.ctx, string(p.Environment), p.ID, d)
	if err != nil {
		return s.egressRefusal(err, strings.Join(p.Plugins, ","))
	}
	if len(res.Rules) == 0 {
		s.ui.Say(fmt.Sprintf("%s %s once.", strings.ToUpper(action[:1])+action[1:], egressDest(res.Pending)))
		return nil
	}
	for _, r := range res.Rules {
		s.ui.Say(fmt.Sprintf("Rule %s: %s %s for %s.", r.ID, action, egressRuleWords(r), egressRuleFor(r)))
	}
	return nil
}

// egressOnceSeconds is how long an answer of once lasts, as the daemon is set (a few minutes).
func (s *session) egressOnceSeconds() (int, error) {
	ov, err := s.cl.Egress(s.ctx)
	if err != nil {
		return 0, err
	}
	if ov.Settings.OnceSeconds > 0 {
		return ov.Settings.OnceSeconds, nil
	}
	return 300, nil
}

// egressPointerFlags names the option or argument of the command that each field of an egress request comes from, so that a refusal of the daemon
// says what to change (the pointer stays in the text: it is the field's name in the API).
var egressPointerFlags = []struct{ ptr, flag string }{
	{"/host", "the destination"}, {"/scope", "--scope"}, {"/machine", "--machine"}, {"/plugin", "--plugin"}, {"/ports", "--port"},
	{"/protocol", "--protocol"}, {"/ech", "--allow-ech"}, {"/methods", "--method"}, {"/path_prefixes", "--path"}, {"/inspect", "--inspect"},
	{"/client_cert", "--client-cert"}, {"/during", "--during-provision"}, {"/expires_in", "--for or --once"}, {"/until_stop", "--until-stop"},
	{"/credentials", "--header-from-file, --header-stdin or --header"}, {"/rule", "the rule's options"},
}

func flagOfPointer(ptr string, table []struct{ ptr, flag string }) string {
	for _, t := range table {
		if ptr == t.ptr || strings.HasPrefix(ptr, t.ptr+"/") {
			return t.flag
		}
	}
	return ""
}

// egressRefusal makes the daemon's refusal of a field readable: each field is named with the pointer and with the option it comes from. A refusal
// without fields is left to the usual way of printing errors. plugin is the plugin the request was for (for the hint).
func (s *session) egressRefusal(err error, plugin string) error {
	var ce *client.Error
	if !errors.As(err, &ce) {
		return err
	}
	var lines []string
	for _, f := range ce.Fields {
		name := flagOfPointer(f.Pointer, egressPointerFlags)
		if name != "" {
			name += " (" + f.Pointer + ")"
		} else if f.Pointer != "" {
			name = f.Pointer
		} else {
			name = "the request"
		}
		lines = append(lines, name+": "+f.Reason)
	}
	if len(lines) == 0 && ce.Code == "" {
		return err
	}
	if len(lines) == 0 {
		lines = append(lines, ce.Message)
	}
	msg := strings.Join(lines, "\n")
	switch ce.Code {
	case api.CodeEgressNotDeclared:
		msg += fmt.Sprintf("\nThe plugin's manifest does not ask for this destination, so a rule that allows it would never be in force. `%s plugin egress %s` lists what it may ask for.", s.a.Prog, plugin)
	case api.CodeRuleFromDaemon:
		msg += fmt.Sprintf("\nThe daemon made this rule for a feature of the plugin: change the feature (for a Gossip remote, `%s gossip remote`), not the rule.", s.a.Prog)
	}
	return failf("%s", msg)
}

func egressRuleFor(r api.EgressRule) string {
	if r.Plugin != "" {
		return "plugin " + string(r.Plugin)
	}
	if r.Machine != "" {
		return "machine " + string(r.Machine)
	}
	return "every machine of " + string(r.Environment)
}

// egressRuleMadeBy says who made a rule: a Vagrantfile, a person, or the daemon (for a feature of its own, such as a Gossip remote; created_by says which).
func egressRuleMadeBy(r api.EgressRule) string {
	if r.Source == "daemon" {
		if r.CreatedBy != "" {
			return "made by the daemon (" + cleanText(r.CreatedBy, false) + ")"
		}
		return "made by the daemon"
	}
	return "from " + r.Source
}

func egressRuleWords(r api.EgressRule) string {
	var b strings.Builder
	b.WriteString(r.Host)
	if len(r.Ports) > 0 {
		var ps []string
		for _, p := range r.Ports {
			ps = append(ps, fmt.Sprint(p))
		}
		b.WriteString(" port " + strings.Join(ps, ","))
	}
	if r.Protocol != "" {
		b.WriteString(" (" + r.Protocol + ")")
	}
	if r.Inspect {
		b.WriteString(" (HTTPS inspected)")
	}
	if r.ClientCert != "" {
		b.WriteString(" with client certificate " + string(r.ClientCert))
		if r.ClientCertMissing {
			b.WriteString(" (NOT IMPORTED: connections are refused until it is: `certs client import`)")
		}
	}
	if len(r.Methods) > 0 {
		b.WriteString(" methods " + strings.Join(r.Methods, ","))
	}
	if len(r.PathPrefixes) > 0 {
		b.WriteString(" paths " + strings.Join(r.PathPrefixes, ","))
	}
	if len(r.Credentials) > 0 { // the names, never the values
		var hs []string
		for _, c := range r.Credentials {
			h := c.Header
			if !c.Set {
				h += " (no value)"
			}
			hs = append(hs, h)
		}
		b.WriteString(" adds " + strings.Join(hs, ","))
	}
	if r.During != "" {
		b.WriteString(" during " + r.During)
	}
	if r.UntilStop {
		b.WriteString(" until the machine stops")
	}
	if r.ExpiresAt != nil {
		b.WriteString(" until " + r.ExpiresAt.Local().Format("15:04:05"))
	}
	return b.String()
}

// ---- rules ----

type EgressRulesCmd struct {
	List    EgressRulesListCmd    `cmd:"" default:"withargs" help:"Lists the rules of an environment."`
	Remove  EgressRulesRemoveCmd  `cmd:"" name:"rm" help:"Removes rules that you made (a rule of the Vagrantfile is changed in the Vagrantfile)."`
	Headers EgressRulesHeadersCmd `cmd:"" name:"headers" help:"Replaces or removes the headers that a rule of yours adds."`
}

type EgressRulesListCmd struct{ egressEnvFlag }

func (c *EgressRulesListCmd) Run(s *session) error {
	if err := s.daemon(false); err != nil {
		return err
	}
	env, err := s.tailnetEnvOf(c.Env)
	if err != nil {
		return err
	}
	rules, err := s.cl.EgressRules(s.ctx, env)
	if err != nil {
		return err
	}
	if len(rules) == 0 && !s.ui.mr {
		s.ui.Say("Environment " + env + " has no egress rules.")
		return nil
	}
	sort.SliceStable(rules, func(i, j int) bool { return rules[i].Host < rules[j].Host })
	if !s.ui.mr {
		s.ui.Say(fmt.Sprintf("%-14s %-5s %-44s %-24s %s", "ID", "", "RULE", "FOR", "MADE BY"))
	}
	for _, r := range rules {
		if s.ui.mr {
			s.ui.Record(r.ID, "egress-rule", r.Action, egressRuleWords(r), r.Source, egressRuleForShort(r))
			continue
		}
		state := ""
		if r.State != "" {
			state = " [" + r.State + "]"
		}
		s.ui.Say(fmt.Sprintf("%-14s %-5s %-44s %-24s %s, %d hit(s)%s", r.ID, r.Action, egressRuleWords(r), egressRuleForShort(r), egressRuleMadeBy(r), r.Hits, state))
	}
	return nil
}

// egressRuleForShort is the FOR column of the rules: a machine, `plugin NAME`, or the environment.
func egressRuleForShort(r api.EgressRule) string {
	switch {
	case r.Plugin != "":
		return "plugin " + string(r.Plugin)
	case r.Machine != "":
		return string(r.Machine)
	}
	return "the environment"
}

type EgressRulesRemoveCmd struct {
	IDs []string `arg:"" name:"id" help:"The rules' IDs."`
	egressEnvFlag
}

func (c *EgressRulesRemoveCmd) Run(s *session) error {
	if err := s.daemon(false); err != nil {
		return err
	}
	env, err := s.tailnetEnvOf(c.Env)
	if err != nil {
		return err
	}
	rules, _ := s.cl.EgressRules(s.ctx, env) // to know whose a rule is; a rule that is not listed is asked about as it is
	for _, id := range c.IDs {
		plugin := ""
		for _, r := range rules {
			if r.ID != id {
				continue
			}
			if r.Source == "daemon" {
				return failf("Rule %s is %s: change what made it, not the rule (for a Gossip remote, `%s gossip remote`).", id, egressRuleMadeBy(r), s.a.Prog)
			}
			plugin = string(r.Plugin)
		}
		var err error
		if plugin != "" {
			err = s.cl.DeletePluginEgressRule(s.ctx, env, plugin, id)
		} else {
			err = s.cl.DeleteEgressRule(s.ctx, env, id)
		}
		if err != nil {
			return s.egressRefusal(err, plugin)
		}
		s.ui.Say("Removed rule " + id + ".")
	}
	return nil
}

// ---- log, unmute, adopt ----

type EgressLogCmd struct {
	Follow bool `short:"f" name:"follow" help:"Keep running and show new entries."`
	Lines  int  `short:"n" name:"lines" default:"50" help:"How many of the last entries."`
	egressEnvFlag
}

func (c *EgressLogCmd) Run(s *session) error {
	if err := s.daemon(false); err != nil {
		return err
	}
	env, err := s.tailnetEnvOf(c.Env)
	if err != nil {
		return err
	}
	lg, err := s.cl.EgressLog(s.ctx, env, time.Time{}, min(max(c.Lines, 1), 500))
	if err != nil {
		return err
	}
	// The daemon writes some entries a little after they happened (refusals and denials are counted per minute and destination and
	// written when the minute is over, with the time of the first), so what is new is not only what is later than the last entry
	// shown: the follow asks for the last few minutes each time and shows what it has not shown.
	var latest time.Time
	seen := map[string]time.Time{}
	print := func(es []api.EgressLogEntry) {
		for _, e := range es {
			k := fmt.Sprintf("%d|%s|%s|%s|%d|%s|%d", e.At.UnixNano(), e.Kind, e.Machine, e.Destination, e.Port, e.Detail, e.Count)
			if _, dup := seen[k]; dup {
				continue
			}
			seen[k] = e.At
			if e.At.After(latest) {
				latest = e.At
			}
			n := ""
			if e.Count > 1 {
				n = fmt.Sprintf(" x%d", e.Count)
			}
			dst := e.Destination
			if dst != "" && e.Port != 0 {
				dst = fmt.Sprintf("%s:%d", dst, e.Port)
			}
			s.ui.Say(fmt.Sprintf("%s %-9s %-14s %s%s %s", e.At.Local().Format("15:04:05"), e.Kind, e.Machine, dst, n, e.Detail))
		}
	}
	print(lg.Entries)
	for c.Follow {
		select {
		case <-s.ctx.Done():
			return nil
		case <-time.After(egressFollowEvery):
		}
		var since time.Time
		if !latest.IsZero() {
			since = latest.Add(-egressFollowLookback)
		}
		lg, err = s.cl.EgressLog(s.ctx, env, since, 500)
		if err != nil {
			if s.ctx.Err() != nil {
				return nil
			}
			return err
		}
		print(lg.Entries)
		for k, at := range seen { // what is older than the look-back can't come again
			if at.Before(since) {
				delete(seen, k)
			}
		}
	}
	return nil
}

// How often `egress log -f` asks the daemon, and how far back each time (see the follow loop).
const (
	egressFollowEvery    = 1500 * time.Millisecond
	egressFollowLookback = 2 * time.Minute
)

type EgressUnmuteCmd struct {
	machineArgs
}

func (c *EgressUnmuteCmd) Run(s *session) error {
	ts, err := s.targets(targetSpec{mode: allMachines}, c.Machines)
	if err != nil {
		return err
	}
	for _, mi := range ts.Selected {
		if _, err := s.cl.UnmuteEgress(s.ctx, ts.Env, mi.Name); err != nil {
			return err
		}
		s.ui.Info(mi.Name, "Asks about this machine's connections again.")
	}
	return nil
}

type EgressAdoptCmd struct{ egressEnvFlag }

func (c *EgressAdoptCmd) Run(s *session) error {
	if err := s.daemon(false); err != nil {
		return err
	}
	env, err := s.tailnetEnvOf(c.Env)
	if err != nil {
		return err
	}
	res, err := s.cl.AdoptEgressRules(s.ctx, env)
	if err != nil {
		return err
	}
	s.ui.Say(fmt.Sprintf("%d rule(s) of the Vagrantfile are your own now.", res.Adopted))
	if res.PeerRules > 0 {
		s.ui.Say(fmt.Sprintf("%d rule(s) between its machines (peer_rules) are your own now.", res.PeerRules))
	}
	return nil
}

type EgressForgetCmd struct{ egressEnvFlag }

func (c *EgressForgetCmd) Run(s *session) error {
	if err := s.daemon(false); err != nil {
		return err
	}
	env, err := s.tailnetEnvOf(c.Env)
	if err != nil {
		return err
	}
	res, err := s.cl.ForgetEgressRules(s.ctx, env)
	if err != nil {
		return err
	}
	s.ui.Say(fmt.Sprintf("%d rule(s) that people made in %s are gone. The Vagrantfile's rules stay.", res.Forgotten, env))
	return nil
}

// ---- the CA of HTTPS inspection ----

type EgressCACmd struct {
	Show   EgressCAShowCmd   `cmd:"" default:"withargs" help:"Shows the CA certificate of an environment's HTTPS inspection."`
	Rotate EgressCARotateCmd `cmd:"" help:"Makes the environment's CA again: the machines get the new one, and the old one stops being trusted."`
}

type EgressCAShowCmd struct {
	PEM bool `name:"pem" help:"Print the certificate (PEM) and nothing else, for a program that has a trust store of its own."`
	egressEnvFlag
}

func (c *EgressCAShowCmd) Run(s *session) error {
	if err := s.daemon(false); err != nil {
		return err
	}
	env, err := s.tailnetEnvOf(c.Env)
	if err != nil {
		return err
	}
	ca, err := s.cl.EgressCA(s.ctx, env)
	if err != nil {
		return err
	}
	if c.PEM {
		if !ca.Present {
			return failf("Environment %s has no CA yet: its certs plugin makes it when a rule with --inspect exists (the plugin has to be turned on: `%s plugin enable certs`).", env, s.a.Prog)
		}
		s.ui.Say(strings.TrimRight(ca.Certificate, "\n"))
		return nil
	}
	if s.ui.mr {
		s.ui.Record(env, "egress-ca", fmt.Sprint(ca.Present), ca.Fingerprint)
		return nil
	}
	if !ca.Present {
		s.ui.Say("Environment " + env + " has no CA: its certs plugin makes one when a rule with --inspect exists (turn the plugin on with `" + s.a.Prog + " plugin enable certs`).")
		return nil
	}
	use := "no rule of the environment inspects HTTPS now, so no machine has it"
	if ca.InUse {
		use = "put in the trust store of the machines of the environment while a rule inspects HTTPS"
	}
	s.ui.Say(fmt.Sprintf("CA %s: %s", ca.Subject, use))
	s.ui.Say("SHA-256 " + ca.Fingerprint)
	if ca.NotAfter != nil {
		s.ui.Say("valid until " + ca.NotAfter.Local().Format("2006-01-02"))
	}
	s.ui.Say("The key stays in the environment's certs plugin (`" + s.a.Prog + " certs` shows it). `" + s.a.Prog + " egress ca --pem` prints the certificate for a program with a trust store of its own.")
	return nil
}

type EgressCARotateCmd struct{ egressEnvFlag }

func (c *EgressCARotateCmd) Run(s *session) error {
	if err := s.daemon(false); err != nil {
		return err
	}
	env, err := s.tailnetEnvOf(c.Env)
	if err != nil {
		return err
	}
	ca, err := s.cl.RotateEgressCA(s.ctx, env)
	if err != nil {
		return err
	}
	s.ui.Say("Environment " + env + " has a new CA (SHA-256 " + ca.Fingerprint + ").")
	return nil
}

// ---- the headers of a rule ----

type EgressRulesHeadersCmd struct {
	ID    string `arg:"" name:"id" help:"The rule's ID."`
	Clear bool   `name:"clear" help:"Remove the headers that the rule adds."`
	egressHeaderFlags
	egressEnvFlag
}

func (c *EgressRulesHeadersCmd) Run(s *session) error {
	if err := s.daemon(false); err != nil {
		return err
	}
	env, err := s.tailnetEnvOf(c.Env)
	if err != nil {
		return err
	}
	creds, err := s.egressCredentials(&c.egressHeaderFlags)
	if err != nil {
		return err
	}
	if c.Clear == (len(creds) > 0) {
		return failf("Say what to do with the headers: --clear removes them; --header-from-file, --header-stdin or --header give them (a header that is not named is removed).")
	}
	rules, err := s.cl.EgressRules(s.ctx, env)
	if err != nil {
		return err
	}
	var cur *api.EgressRule
	for i := range rules {
		if rules[i].ID == c.ID {
			cur = &rules[i]
		}
	}
	if cur == nil {
		return failf("Environment %s has no rule %s.", env, c.ID)
	}
	req := api.EgressRuleRequest{Action: cur.Action, Host: cur.Host, Proto: cur.Proto, Ports: cur.Ports, Protocol: cur.Protocol, ECH: cur.ECH,
		Methods: cur.Methods, PathPrefixes: cur.PathPrefixes, Inspect: cur.Inspect, ClientCert: cur.ClientCert, During: cur.During, UntilStop: cur.UntilStop, Machine: cur.Machine,
		Credentials: creds}
	if creds == nil {
		req.Credentials = []api.EgressCredentialRequest{}
	}
	if cur.ExpiresAt != nil {
		req.ExpiresIn = max(1, int(time.Until(*cur.ExpiresAt).Seconds()))
	}
	if cur.Source == "daemon" {
		return failf("Rule %s is %s: it adds no headers of a person's; change what made it (for a Gossip remote, `%s gossip remote credential`).", c.ID, egressRuleMadeBy(*cur), s.a.Prog)
	}
	var r api.EgressRule
	if cur.Plugin != "" {
		req.Machine = ""
		r, err = s.cl.UpdatePluginEgressRule(s.ctx, env, string(cur.Plugin), c.ID, req)
	} else {
		r, err = s.cl.UpdateEgressRule(s.ctx, env, c.ID, req)
	}
	if err != nil {
		return s.egressRefusal(err, string(cur.Plugin))
	}
	s.ui.Say(fmt.Sprintf("Rule %s: %s %s.", r.ID, r.Action, egressRuleWords(r)))
	return nil
}

func egressCoverageDetail(d string) string {
	if d == "" {
		return ""
	}
	return " (" + d + ")"
}
