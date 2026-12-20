package vagrantcli

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/moriyoshi/wei/api"
)

// PackageCmd is `package`.
type PackageCmd struct {
	machineArgs
	Output      string  `short:"o" placeholder:"NAME" help:"The box's name (not a file name)."`
	Base        *string `placeholder:"NAME" help:"Not supported."`
	Include     *string `placeholder:"FILES" help:"Not supported."`
	Vagrantfile *string `placeholder:"FILE" help:"Not supported."`

	Live             bool     `help:"Make the box from a running machine, from a snapshot of it taken while it runs. The copy is crash-consistent, as if the power had been cut; use --stop for a clean one."`
	Stop             bool     `help:"Halt a running machine first (cleanly) so that the box is a clean copy of it; the machine stays halted."`
	SuggestPlugin    []string `name:"suggest-plugin" placeholder:"NAME" help:"A built-in plugin the box suggests turning on in a machine made from it (repeatable, at most 8). Without this and --no-suggest-plugins, the box suggests the built-in plugins that are on in the environment."`
	NoSuggestPlugins bool     `name:"no-suggest-plugins" help:"The box suggests no plugins."`
}

func (p *PackageCmd) Run(s *session) error {
	for _, k := range []struct {
		name string
		v    *string
	}{{"base", p.Base}, {"include", p.Include}, {"vagrantfile", p.Vagrantfile}} {
		if k.v != nil {
			return failf("package --%s isn't supported: the box stays on the daemon and is made from the machine as it is; no file is written.", k.name)
		}
	}
	if p.Live && p.Stop {
		return usagef("package --live and --stop say opposite things: --live copies the machine as it runs, --stop halts it first. Give one.")
	}
	if p.NoSuggestPlugins && len(p.SuggestPlugin) > 0 {
		return usagef("package --no-suggest-plugins and --suggest-plugin say opposite things: give one.")
	}
	suggested, err := suggestedFlag("--suggest-plugin", p.SuggestPlugin)
	if err != nil {
		return err
	}
	ts, err := s.targets(targetSpec{mode: oneMachine, needsIncus: true}, p.Machines)
	if err != nil {
		return err
	}
	name := ts.Selected[0].Name
	if !ts.Selected[0].created() {
		return failf("%s: the machine isn't created. Run `%s up` first.", name, s.a.Prog)
	}
	boxName := p.Output
	switch {
	case boxName == "":
		prefix := "package"
		if ts.Proj != nil {
			prefix = slug(filepath.Base(ts.Proj.Dir))
		}
		boxName = prefix + "/" + name
	case strings.HasPrefix(boxName, "/") || strings.HasPrefix(boxName, ".") || strings.HasSuffix(boxName, ".box") || strings.Contains(boxName, "\\"):
		return failf("package --output %q looks like a file. The daemon keeps the box itself and gives no file, so --output is the box's name here, such as \"mybox\" or \"me/mybox\".", boxName)
	}
	if !p.NoSuggestPlugins && len(suggested) == 0 {
		// What the environment has on, as the dialog of the web page offers it. A daemon that cannot say makes a box that suggests nothing, which
		// is no loss: the suggestions only save a person some ticks.
		if on, err := s.cl.OnBuiltinPlugins(s.ctx, ts.Env); err == nil {
			suggested = on
		}
	}
	if err := s.fireCommand(ts, "before", "package"); err != nil {
		return err
	}
	if err := s.fireFor(ts, nil, "before", "package", []string{name}); err != nil {
		return err
	}
	req := api.PackageRequest{Box: api.BoxName(boxName), Live: p.Live, StopFirst: p.Stop, SuggestedPlugins: suggested}
	switch {
	case p.Live:
		s.ui.Info(name, fmt.Sprintf("Packaging the machine as the box '%s' from a snapshot of it while it runs (crash-consistent: the copy is as if its power had been cut)...", boxName))
	case p.Stop:
		s.ui.Info(name, fmt.Sprintf("Packaging the machine as the box '%s' (a running machine is halted first, and stays halted)...", boxName))
	default:
		s.ui.Info(name, fmt.Sprintf("Packaging the machine as the box '%s' on the daemon...", boxName))
	}
	if _, err := s.runOp(func() (*clientOp, error) { return s.cl.PackageRequest(s.ctx, ts.Env, name, req) }, nil); err != nil {
		return err
	}
	if len(suggested) > 0 {
		s.ui.Info(name, fmt.Sprintf("The box suggests the plugins %s; change that with `%s box plugins`.", strings.Join(suggested, ", "), s.a.Prog))
	}
	s.ui.Info(name, fmt.Sprintf("Done. The box is '%s' on the daemon; no file was made. Use it with config.vm.box = %q, and see it with `%s box list`.", boxName, boxName, s.a.Prog))
	if err := s.fireFor(ts, nil, "after", "package", []string{name}); err != nil {
		return err
	}
	return s.fireCommand(ts, "after", "package")
}

// --- init -----------------------------------------------------------------

const defaultBox = "images:debian/13/cloud"

// InitCmd is `init`.
type InitCmd struct {
	Args       []string `arg:"" optional:"" name:"name" help:"The box's name, then the address to take it from."`
	Force      bool     `short:"f" help:"Overwrite an existing Vagrantfile."`
	Minimal    bool     `short:"m" help:"Write a Vagrantfile without comments."`
	Output     string   `short:"o" placeholder:"FILE" help:"Write to FILE; \"-\" prints it."`
	BoxVersion string   `name:"box-version" placeholder:"VERSION" help:"The box version to use."`
	Template   *string  `placeholder:"FILE" help:"Not supported."`
}

func (p *InitCmd) Run(s *session) error {
	if len(p.Args) > 2 {
		return usagef("init takes a box name and an address at most")
	}
	if p.Template != nil {
		return failf("init --template isn't supported.")
	}
	boxName, url := defaultBox, ""
	if len(p.Args) > 0 {
		boxName = p.Args[0]
	}
	if len(p.Args) > 1 {
		url = p.Args[1]
	}
	text := vagrantfileTemplate(boxName, url, p.BoxVersion, p.Minimal)
	out := p.Output
	if out == "-" {
		s.ui.Raw(text)
		return nil
	}
	if out == "" {
		out = "Vagrantfile"
	}
	dir, _ := s.a.Getwd()
	path := out
	if !filepath.IsAbs(path) {
		path = filepath.Join(dir, path)
	}
	if _, err := os.Stat(path); err == nil && !p.Force {
		return failf("%s already exists. Remove it, choose another name with -o, or overwrite it with --force.", s.display(path))
	}
	if err := os.WriteFile(path, []byte(text), 0o644); err != nil {
		return failf("couldn't write %s: %v", s.display(path), err)
	}
	s.ui.Say(fmt.Sprintf("A Vagrantfile was written to %s.", s.display(path)))
	if !p.Minimal {
		s.ui.Say(fmt.Sprintf("Edit it, then run `%s up` to start the machine.", s.a.Prog))
	}
	return nil
}

func rubyString(s string) string {
	return `"` + strings.NewReplacer(`\`, `\\`, `"`, `\"`, "#{", `\#{`, "#$", `\#$`, "#@", `\#@`, "\n", `\n`).Replace(s) + `"`
}

func vagrantfileTemplate(boxName, url, version string, minimal bool) string {
	var b strings.Builder
	b.WriteString("Vagrant.configure(\"2\") do |config|\n")
	if !minimal {
		b.WriteString("  # The image or box of the machine. An Incus image such as images:debian/13/cloud\n  # is fetched when needed; `box list` shows the boxes that were added.\n")
	}
	fmt.Fprintf(&b, "  config.vm.box = %s\n", rubyString(boxName))
	if version != "" {
		fmt.Fprintf(&b, "  config.vm.box_version = %s\n", rubyString(version))
	}
	if url != "" {
		fmt.Fprintf(&b, "  config.vm.box_url = %s\n", rubyString(url))
	}
	if !minimal {
		b.WriteString(`
  # config.vm.hostname = "dev"

  # A port of the machine on this computer:
  # config.vm.network "forwarded_port", guest: 80, host: 8080

  # The project's folder is shared as /vagrant. Another folder:
  # config.vm.synced_folder "../data", "/data"

  # What the machine gets: type is "container" (the default) or "vm";
  # memory is in MiB (or text such as "2GB"), disk in GiB, config sets
  # Incus instance options.
  config.vm.provider "incus" do |incus|
    # incus.type = "container"
    # incus.cpus = 2
    # incus.memory = 2048
    # incus.disk = 20
    # incus.config = { "security.nesting" => "true" }
  end

  # Commands to run once the machine is up:
  # config.vm.provision "shell", inline: "apt-get update && apt-get install -y nginx"
`)
	}
	b.WriteString("end\n")
	return b.String()
}

// --- operation ------------------------------------------------------------

// OperationCmd is `operation`.
type OperationCmd struct {
	ID     []string `arg:"" optional:"" name:"ID" help:"The operation; the recent operations are listed when none is given."`
	Cancel bool     `help:"Ask the daemon to cancel the operation."`
}

func (p *OperationCmd) Run(s *session) error {
	if err := s.daemon(false); err != nil {
		return err
	}
	if len(p.ID) == 0 {
		if p.Cancel {
			return usagef("operation --cancel needs the ID of an operation")
		}
		ops, err := s.cl.ListOperations(s.ctx, "", 20)
		if err != nil {
			return err
		}
		if len(ops) == 0 {
			s.ui.Say("The daemon has no recent operations.")
			return nil
		}
		for _, o := range ops {
			ms := make([]string, len(o.Machines))
			for i, m := range o.Machines {
				ms[i] = string(m)
			}
			s.ui.Say(fmt.Sprintf("%s  %-10s %-9s %s %s", o.ID, o.Action, o.Status, o.Environment, strings.Join(ms, ",")))
		}
		return nil
	}
	if len(p.ID) > 1 {
		return usagef("operation takes one ID")
	}
	id := p.ID[0]
	if p.Cancel {
		if err := s.cl.CancelOperation(s.ctx, id); err != nil {
			return err
		}
		s.ui.Say("Asked the daemon to cancel operation " + id + ".")
		return nil
	}
	op, err := s.cl.GetOperation(s.ctx, id)
	if err != nil {
		return err
	}
	_, err = s.wait(s.cl.Operation(op), newRenderer(s.ui, nil))
	return err
}

// --- completion -----------------------------------------------------------

// CompletionCmd is `completion`.
type CompletionCmd struct {
	Shell string `arg:"" enum:"bash,zsh" help:"The shell: bash or zsh."`
}

func (c *CompletionCmd) Run(s *session) error {
	s.ui.Raw(completionScript(s.kctx.Kong, s.a.Prog, c.Shell))
	return nil
}
