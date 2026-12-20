package vagrantcli

import (
	"errors"
	"fmt"
	"io"
	"strings"

	"github.com/alecthomas/kong"
)

// The command line is a kong model: CLI is the root, every command is one
// struct (a field of CLI, or of its parent command) with a Run method that
// takes the session. To add a command: write its struct next to its code,
// with kong tags for its options and arguments, give it a Run(s *session)
// error method, and add one field to CLI in the right group. Nothing else
// lists commands: help, completion and the tests all read the model.

// Globals are accepted by every command, before or after its name.
type Globals struct {
	Color           *bool            `negatable:"" help:"Enable or disable colored output."`
	MachineReadable bool             `name:"machine-readable" help:"Make output machine-friendly (comma-separated records)."`
	NoTTY           bool             `name:"no-tty" help:"Never ask questions or draw on the terminal; for logs and scripts."`
	Timestamp       bool             `help:"Put a timestamp in front of each line."`
	Debug           bool             `hidden:"" help:"Accepted for compatibility; no effect."`
	Socket          string           `hidden:"" placeholder:"PATH" help:"The daemon's Unix socket."`
	Version         kong.VersionFlag `short:"v" help:"Print the version and exit."`
}

// Groups of commands in the help.
const (
	groupCommon = "common"
	groupOther  = "other"
	groupHidden = "unsupported"
)

// CLI is the whole command line. Fields are in the order of the help.
type CLI struct {
	Globals

	// Common commands.
	Up           UpCmd           `cmd:"" group:"common" help:"Starts and provisions the machines."`
	Halt         HaltCmd         `cmd:"" group:"common" help:"Stops the machines."`
	Reload       ReloadCmd       `cmd:"" group:"common" help:"Restarts the machines, applying changes of the Vagrantfile."`
	Suspend      SuspendCmd      `cmd:"" group:"common" help:"Suspends the machines."`
	Resume       ResumeCmd       `cmd:"" group:"common" help:"Resumes suspended machines."`
	Destroy      DestroyCmd      `cmd:"" group:"common" help:"Stops and deletes the machines."`
	Provision    ProvisionCmd    `cmd:"" group:"common" help:"Runs the provisioners again."`
	Status       StatusCmd       `cmd:"" group:"common" help:"Shows the state of the machines of this project."`
	GlobalStatus GlobalStatusCmd `cmd:"" group:"common" name:"global-status" help:"Shows the state of every machine on this computer."`
	SSH          SSHCmd          `cmd:"" group:"common" name:"ssh" help:"Connects to a machine by SSH."`
	Snapshot     SnapshotCmd     `cmd:"" group:"common" help:"Manages snapshots: save, restore, list, delete, push, pop."`
	Box          BoxCmd          `cmd:"" group:"common" help:"Manages boxes: add, create, list, remove, outdated, prune, update."`
	Init         InitCmd         `cmd:"" group:"common" help:"Writes a starter Vagrantfile."`

	// Other commands, in alphabetical order.
	App         AppCmd         `cmd:"" group:"other" help:"The application a machine's box launches: whether it waits for a restart, and restarting it: status, restart."`
	Agent       AgentCmd       `cmd:"" group:"other" help:"Shows the guest agents of the machines, or updates them now: status, update."`
	Certs       CertsCmd       `cmd:"" group:"other" help:"The environment's certificate manager: its authority, what it issued, what is trusted of servers: status, issued, trust, requests."`
	Changes     ChangesCmd     `cmd:"" group:"other" help:"Shows the change log: what changed in the environments and who changed it."`
	Completion  CompletionCmd  `cmd:"" group:"other" help:"Prints a shell completion script."`
	Env         EnvCmd         `cmd:"" group:"other" help:"The environments of the daemon: add-machine, remove."`
	Egress      EgressCmd      `cmd:"" group:"other" help:"How isolated machines reach the internet, and what you allow: status, pending, allow, deny, rules, log."`
	Peers       PeersCmd       `cmd:"" group:"other" help:"Which machine may reach which port of another, on routed peers: status, allow, deny, rules, mode."`
	IncusConfig IncusConfigCmd `cmd:"" name:"incus-config" group:"other" help:"The Incus options a Vagrantfile sets that are not on the list of safe ones, and what you allow: list, allow, decline, revoke, allowlist."`
	Introspect  IntrospectCmd  `cmd:"" group:"other" help:"What the AI agents inside machines may use of the host's MCP tools, and what they did: list, grant, revoke, adopt, decline, endpoint, tools, log."`
	Help        HelpCmd        `cmd:"" group:"other" help:"Shows help for a command."`
	MCP         MCPCmd         `cmd:"" passthrough:"" name:"mcp" group:"other" help:"The MCP server for AI clients, and its tokens."`
	Observe     ObserveCmd     `cmd:"" group:"other" help:"Shows what the daemon knows of the machines: their logs."`
	Operation   OperationCmd   `cmd:"" group:"other" help:"Watches or cancels an operation of the daemon."`
	Package     PackageCmd     `cmd:"" group:"other" help:"Turns a halted machine into a box on the daemon."`
	Password    PasswordCmd    `cmd:"" group:"other" help:"Shows the console password of a Windows machine's user, or sets a new one."`
	Port        PortCmd        `cmd:"" group:"other" help:"Shows the forwarded ports of a machine."`
	SSHAgent    SSHAgentCmd    `cmd:"" name:"ssh-agent" group:"other" help:"Your SSH agent in machines, and what you allow: status, pending, allow, deny, set, reset, log."`
	SSHConfig   SSHConfigCmd   `cmd:"" name:"ssh-config" group:"other" help:"Prints an OpenSSH configuration for the machines."`
	UI          UICmd          `cmd:"" passthrough:"" name:"ui" group:"other" help:"Opens the web UI of the daemon."`
	Tailnet     TailnetCmd     `cmd:"" group:"other" help:"Makes machines members of your Tailscale network: status, enable, disable."`
	Usb         UsbCmd         `cmd:"" group:"other" help:"The USB devices of the host, and giving one to a machine: list, status, attach, detach."`
	Upload      UploadCmd      `cmd:"" group:"other" help:"Copies a file or folder into a machine."`
	Validate    ValidateCmd    `cmd:"" group:"other" help:"Checks the Vagrantfile."`
	VersionCmd  VersionCmd     `cmd:"" name:"version" group:"other" help:"Prints the version."`
	Plugin      PluginCmd      `cmd:"" group:"other" help:"The services of an environment, from the daemon or from a third-party package: list, status, enable, disable, call, install, packages, inspect, uninstall, pack."`
	Gossip      GossipCmd      `cmd:"" group:"other" help:"The environment's own Git repository (the Gossip plugin): status, log, diff."`
	Jobs        JobsCmd        `cmd:"" group:"other" help:"The environment's job queue (the jobs plugin): who runs heavy work and who waits; cancel or move a job."`
	Volume      VolumeCmd      `cmd:"" group:"other" help:"Files shared between the machines of an environment: list, create, member, mount, delete, log."`
	Man         ManCmd         `cmd:"" group:"other" help:"Prints the manual page, in roff."`

	// Vagrant commands that have no meaning here. They answer with one
	// sentence; the help names them in one line.
	Cloud       unsupportedCmd `cmd:"" passthrough:"" hidden:"" why:"why_cloud"`
	Login       unsupportedCmd `cmd:"" passthrough:"" hidden:"" why:"why_login"`
	Share       unsupportedCmd `cmd:"" passthrough:"" hidden:"" why:"why_share"`
	RDP         unsupportedCmd `cmd:"" passthrough:"" name:"rdp" hidden:"" why:"why_rdp"`
	WinRM       unsupportedCmd `cmd:"" passthrough:"" name:"winrm" hidden:"" why:"why_winrm"`
	WinRMConfig unsupportedCmd `cmd:"" passthrough:"" name:"winrm-config" hidden:"" why:"why_winrm_config"`
	PowerShell  unsupportedCmd `cmd:"" passthrough:"" name:"powershell" hidden:"" why:"why_powershell"`
	Serve       unsupportedCmd `cmd:"" passthrough:"" hidden:"" why:"why_serve"`
	Push        unsupportedCmd `cmd:"" passthrough:"" hidden:"" why:"why_push"`
}

// unsupportedWhy says, for each Vagrant command that has no meaning here, why.
var unsupportedWhy = map[string]string{
	"why_plugin":       "Vagrant plugins are not installed; provisioners, triggers and the Incus provider are built in (`plugin list` and the other plugin commands are the daemon's own plugins).",
	"why_cloud":        "it needs Vagrant Cloud, which isn't available here.",
	"why_login":        "it needs Vagrant Cloud, which isn't available here.",
	"why_share":        "it needs the Vagrant Share service, which isn't available here.",
	"why_rdp":          "there is no RDP here; the web UI shows the machine's screen, and `ssh` opens a terminal.",
	"why_winrm":        "WinRM isn't used: the machine's agent runs commands; `ssh` opens a PowerShell terminal.",
	"why_winrm_config": "WinRM isn't used: the machine's agent runs commands.",
	"why_powershell":   "use `ssh` to open a PowerShell terminal.",
	"why_serve":        "there is no Vagrant server here; the daemon is weid.",
	"why_push":         "push strategies aren't supported.",
}

// unsupportedCmd is a Vagrant command that doesn't exist here. It takes
// anything, and answers with the sentence of its help.
type unsupportedCmd struct {
	Args []string `arg:"" optional:"" hidden:""`
}

func (unsupportedCmd) Run(s *session) error {
	n := s.kctx.Selected()
	fmt.Fprintf(s.a.Stderr, "%s: the %s command isn't supported: %s\n", s.a.Prog, n.Name, n.Help)
	return &exitError{Code: 1}
}

// unsupportedNames lists the commands of the model that have no meaning here.
func unsupportedNames(k *kong.Kong) []string {
	var out []string
	for _, c := range k.Model.Children {
		if c.Hidden {
			out = append(out, c.Name)
		}
	}
	return out
}

// exitRequest is panicked by kong's Exit hook, to unwind out of the parser.
type exitRequest struct{ code int }

// newParser builds the kong parser for one run.
func (s *session) newParser(cli *CLI) (*kong.Kong, error) {
	a := s.a
	k, err := kong.New(cli,
		kong.Name(a.Prog),
		kong.Description("A Vagrant-compatible command line for Incus."),
		kong.Writers(a.Stdout, a.Stderr),
		kong.Exit(func(code int) { panic(exitRequest{code}) }),
		kong.Vars{"version": a.Prog + " " + a.Version},
		kong.Bind(s),
		kong.ExplicitGroups([]kong.Group{
			{Key: groupCommon, Title: "Common commands:"},
			{Key: groupOther, Title: "Other commands:"},
		}),
		kong.ConfigureHelp(kong.HelpOptions{Compact: true, NoExpandSubcommands: true}),
		kong.Help(s.printHelp),
	)
	if err != nil {
		return nil, err
	}
	sayWhy(k.Model.Node)
	return k, nil
}

// sayWhy gives the commands that have no meaning here the sentence of their `why` tag as their help. (Kong's own ${name} variables would do
// it, but it reads every variable into every option when it makes the parser: dozens of options times as many variables, which took a fifth
// of a second under the race detector, for every run of every test.)
func sayWhy(n *kong.Node) {
	for _, c := range n.Children {
		if w := c.Tag.Get("why"); w != "" {
			c.Help = unsupportedWhy[w]
		}
		sayWhy(c)
	}
}

// printHelp is kong's help, with the list of commands that are not available
// here after the help of the program itself.
func (s *session) printHelp(opts kong.HelpOptions, ctx *kong.Context) error {
	if err := kong.DefaultHelpPrinter(opts, ctx); err != nil {
		return err
	}
	if ctx.Selected() == nil {
		fmt.Fprintf(ctx.Stdout, "\nNot available here: %s.\n", strings.Join(unsupportedNames(ctx.Kong), ", "))
	}
	return nil
}

// isPassthrough says whether the command takes its arguments unparsed.
func isPassthrough(k *kong.Kong, name string) bool {
	for _, c := range k.Model.Children {
		if c.Name == name {
			return c.Passthrough
		}
	}
	return false
}

// splitArgs separates what follows `--` after the command's name, which only
// ssh passes on. Commands that take their arguments unparsed keep everything.
// Options before the command may be given before a `--` too.
func splitArgs(k *kong.Kong, args []string) (kargs, rest []string) {
	i := 0
	for ; i < len(args); i++ {
		t := args[i]
		if !strings.HasPrefix(t, "-") || t == "--" {
			break
		}
		if t == "--socket" && i+1 < len(args) {
			i++
		}
	}
	pre := append([]string{}, args[:i]...)
	args = args[i:]
	if len(args) > 0 && args[0] == "--" {
		args = args[1:]
	}
	if len(args) == 0 || isPassthrough(k, args[0]) {
		return append(pre, args...), nil
	}
	for j, t := range args {
		if t == "--" {
			return hoistArguments(k, append(pre, args[:j]...)), args[j+1:]
		}
	}
	return hoistArguments(k, append(pre, args...)), nil
}

// hoistArguments moves the arguments that are not options to the end, so that
// options may stand among them (`destroy web -f db`, as in Vagrant): kong
// ends a list of arguments at the first option. Options, their values and the
// words of commands keep their order.
func hoistArguments(k *kong.Kong, args []string) []string {
	node := k.Model.Node
	flagsOf := func(n *kong.Node) (long map[string]*kong.Flag, short map[rune]*kong.Flag) {
		long, short = map[string]*kong.Flag{}, map[rune]*kong.Flag{}
		for ; n != nil; n = n.Parent {
			for _, f := range n.Flags {
				long[f.Name] = f
				if f.Tag != nil && f.Tag.Negatable != "" {
					long["no-"+f.Name] = f
				}
				if f.Short != 0 {
					short[f.Short] = f
				}
			}
		}
		return long, short
	}
	long, short := flagsOf(node)
	var front, held []string
	for i := 0; i < len(args); i++ {
		a := args[i]
		switch {
		case strings.HasPrefix(a, "--") && len(a) > 2:
			front = append(front, a)
			name, _, hasVal := strings.Cut(a[2:], "=")
			if f, ok := long[name]; ok && !hasVal && !f.IsBool() && i+1 < len(args) {
				i++
				front = append(front, args[i])
			}
		case strings.HasPrefix(a, "-") && len(a) > 1:
			front = append(front, a)
			for j, c := range a[1:] {
				f, ok := short[c]
				if !ok {
					break
				}
				if !f.IsBool() {
					if j == len(a[1:])-1 && i+1 < len(args) {
						i++
						front = append(front, args[i])
					}
					break
				}
			}
		default:
			if len(held) == 0 {
				// A word of the command: `box list`, not the name of a machine.
				var next *kong.Node
				for _, c := range node.Children {
					if c.Type == kong.CommandNode && c.Name == a {
						next = c
					}
				}
				if next != nil {
					node = next
					long, short = flagsOf(node)
					front = append(front, a)
					continue
				}
			}
			held = append(held, a)
		}
	}
	return append(front, held...)
}

// parse reads the command line. When it has answered (help, version, a
// mistake) it returns done with the exit status.
func (s *session) parse(k *kong.Kong, args []string) (ctx *kong.Context, code int, done bool) {
	defer func() {
		if r := recover(); r != nil {
			e, ok := r.(exitRequest)
			if !ok {
				panic(r)
			}
			ctx, code, done = nil, e.code, true
		}
	}()
	ctx, err := k.Parse(args)
	if err != nil {
		s.usageError(k, err)
		return nil, 1, true
	}
	return ctx, 0, false
}

// usageError prints a mistake of the command line the way kong does: the
// short usage of the command, then "prog: error: message", on standard error.
func (s *session) usageError(k *kong.Kong, err error) {
	var pe *kong.ParseError
	if errors.As(err, &pe) && pe.Context != nil {
		if pe.Context.Selected() == nil {
			// No command yet: the whole help would only bury the mistake.
			fmt.Fprintf(s.a.Stderr, "Usage: %s <command> [flags]\n\nRun \"%s --help\" for more information.\n\n", s.a.Prog, s.a.Prog)
		} else {
			s.usageTo(s.a.Stderr, pe.Context)
		}
	}
	fmt.Fprintf(s.a.Stderr, "%s: error: %s\n", s.a.Prog, err)
}

// usageTo prints the short usage of the selected command.
func (s *session) usageTo(w io.Writer, ctx *kong.Context) {
	old := ctx.Stdout
	ctx.Stdout = w
	defer func() { ctx.Stdout = old }()
	_ = ctx.PrintUsage(true)
	fmt.Fprintln(w)
}

// cleanList splits the values of an option that takes a comma-separated
// list, which may also be given several times.
func cleanList(vals []string) []string {
	var out []string
	for _, v := range vals {
		for _, e := range strings.Split(v, ",") {
			if e = strings.TrimSpace(e); e != "" {
				out = append(out, e)
			}
		}
	}
	return out
}
