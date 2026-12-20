package vagrantcli

import (
	"strings"

	"github.com/alecthomas/kong"

	"github.com/moriyoshi/wei/internal/manpage"
	"github.com/moriyoshi/wei/internal/product"
)

// ManCmd is `man`: the manual page, in roff, made from this model.
type ManCmd struct{}

func (c *ManCmd) Run(s *session) error {
	date := ""
	if v := s.a.Getenv("SOURCE_DATE_EPOCH"); v != "" {
		date = manpage.DateFromEpoch(v)
	}
	s.ui.Raw(ManPage(s.kctx.Kong, s.a.Prog, s.a.Version, date).Roff())
	return nil
}

// ManPage describes the command line for a manual page. Commands and options
// are read from the kong model, so they are always those that the program
// accepts; hidden ones are left out, as in the help.
func ManPage(k *kong.Kong, prog, version, date string) manpage.Page {
	p := manpage.Page{
		Name: prog, Section: "1", Version: version, Date: date,
		Title:    "a Vagrant-compatible command line for Incus",
		Synopsis: []string{prog + " [options] command [options] [arguments]", prog + " help [command]"},
		Description: prog + ` is a Vagrant-compatible command line for the wei daemon, weid(8). It reads the Vagrantfile of a project, with a Ruby interpreter that is built into the program, turns it into a specification, and has the daemon create, start and provision the machines on Incus. It has the commands, options, argument rules and exit codes of Vagrant, for the commands that mean something here; the others answer with one sentence that says why (` + strings.Join(unsupportedNames(k), ", ") + `).

You must be a member of the ` + product.SocketGroup + ` group: the daemon's socket is owned by it.

The program names itself after the file it was started as, so a link called vagrant shows vagrant in its messages.`,
		Options: manOptions(k.Model.Node),
		Sections: []manpage.Section{
			{Title: "Exit status", Text: "0 on success. 1 for any failure, including a declined destroy and an interrupted command. ssh -c returns the status of the remote command."},
			{Title: "Environment", Text: strings.Join([]string{
				"- " + product.SocketEnv + ": the daemon's socket (default " + product.SocketPath + ").",
				"- WEI_RUBY: which Ruby reads the Vagrantfile: unset or builtin, host, or the path of a Ruby.",
				"- NO_COLOR, VAGRANT_NO_COLOR, VAGRANT_FORCE_COLOR: colour only on a terminal, unless forced.",
				"- BROWSER: what " + prog + " ui opens the link with.",
			}, "\n")},
			{Title: "Files", Text: strings.Join([]string{
				"- Vagrantfile: the project's machines, found in the current folder or the nearest one above it.",
				"- " + product.ProjectDir + "/: the project's state that this program keeps (the environment's name, the SSH keys it fetches).",
				"- " + product.SocketPath + ": the daemon's socket.",
			}, "\n")},
		},
		SeeAlso: []string{"weid(8)", "/usr/share/doc/" + product.Name + "/cli.md", "/usr/share/doc/" + product.Name + "/vagrant-compat.md", "/usr/share/doc/" + product.Name + "/mcp.md"},
	}
	var walkNodes func(n *kong.Node)
	walkNodes = func(n *kong.Node) {
		for _, c := range n.Children {
			if c.Type != kong.CommandNode || c.Hidden {
				continue
			}
			p.Commands = append(p.Commands, manpage.Command{
				Name: strings.TrimSpace(c.Path()), Usage: manUsage(c), Help: c.Help, Options: manOptions(c),
			})
			walkNodes(c)
		}
	}
	walkNodes(k.Model.Node)
	return p
}

// manUsage is what follows a command's name: its arguments, its subcommand, and its options.
func manUsage(c *kong.Node) string {
	var parts []string
	for _, a := range c.Positional {
		if a.Tag != nil && a.Tag.Hidden {
			continue
		}
		t := "<" + a.Name + ">"
		if a.IsCumulative() {
			t += " ..."
		}
		if !a.Required {
			t = "[" + t + "]"
		}
		parts = append(parts, t)
	}
	if len(parts) == 0 {
		for _, sc := range c.Children {
			if sc.Type == kong.CommandNode && !sc.Hidden {
				parts = append(parts, "<command>")
				break
			}
		}
	}
	return strings.Join(append([]string{"[options]"}, parts...), " ")
}

// manOptions are the visible options of one node, not those of its parents.
func manOptions(n *kong.Node) []manpage.Option {
	var out []manpage.Option
	for _, f := range n.Flags {
		if f.Hidden {
			continue
		}
		var o manpage.Option
		if f.Short != 0 {
			o.Names = append(o.Names, "-"+string(f.Short))
		}
		o.Names = append(o.Names, "--"+f.Name)
		if f.Tag != nil && f.Tag.Negatable != "" {
			o.Names = append(o.Names, "--no-"+f.Name)
		}
		if !f.IsBool() && !isBoolPtr(f) {
			o.Arg = f.FormatPlaceHolder()
		}
		o.Help = f.Help
		if f.HasDefault && f.Default != "" && f.Default != "false" {
			o.Default = f.Default
		}
		out = append(out, o)
	}
	return out
}

// isBoolPtr says whether the option is a *bool (a switch that says whether it was given).
func isBoolPtr(f *kong.Flag) bool {
	t := f.Target.Type()
	return t.Kind().String() == "ptr" && t.Elem().Kind().String() == "bool"
}
