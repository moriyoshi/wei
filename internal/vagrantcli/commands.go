package vagrantcli

import (
	"fmt"

	"github.com/alecthomas/kong"

	"github.com/moriyoshi/wei/client"
)

type clientOp = client.Operation

// HelpCmd is `help`: the same as `COMMAND --help`.
type HelpCmd struct {
	Command []string `arg:"" optional:"" name:"command" help:"The command, and its subcommand if it has one."`
}

func (c *HelpCmd) Run(s *session) error {
	n := s.kctx.Model.Node
	for _, w := range c.Command {
		var next *kong.Node
		for _, ch := range n.Children {
			if ch.Name == w {
				next = ch
			}
		}
		if next == nil {
			return failf("unknown command %q. Run `%s --help` to see the commands.", w, s.a.Prog)
		}
		n = next
	}
	if n.Hidden {
		fmt.Fprintf(s.a.Stdout, "%s: %s\n", s.a.Prog, n.Help)
		return nil
	}
	ctx, err := kong.Trace(s.kctx.Kong, c.Command)
	if err != nil {
		return err
	}
	return ctx.PrintUsage(false)
}
