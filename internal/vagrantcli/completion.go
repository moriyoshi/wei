package vagrantcli

import (
	"fmt"
	"sort"
	"strings"

	"github.com/alecthomas/kong"
)

// completionScript writes the completion script of the model: bash, and zsh
// through its bash compatibility. It lists the commands, the subcommands of
// those that have them, and the options of each (long names, and the --no-
// form of the switches that have one). Hidden commands and options are left
// out.
func completionScript(k *kong.Kong, prog, shell string) string {
	var b strings.Builder
	fn := "_" + strings.NewReplacer("-", "_", ".", "_").Replace(prog)
	fmt.Fprintf(&b, "# %s completion for %s: commands, subcommands and options.\n", shell, prog)
	if shell == "zsh" {
		b.WriteString("autoload -U +X bashcompinit && bashcompinit\n")
	}
	fmt.Fprintf(&b, "%s() {\n", fn)
	b.WriteString("  local cur=\"${COMP_WORDS[COMP_CWORD]}\" cmd=\"\" sub=\"\" sub2=\"\" i\n")
	b.WriteString("  for ((i = 1; i < COMP_CWORD; i++)); do\n")
	b.WriteString("    case \"${COMP_WORDS[i]}\" in\n      -*) ;;\n")
	b.WriteString("      *) if [ -z \"$cmd\" ]; then cmd=\"${COMP_WORDS[i]}\"; elif [ -z \"$sub\" ]; then sub=\"${COMP_WORDS[i]}\"; elif [ -z \"$sub2\" ]; then sub2=\"${COMP_WORDS[i]}\"; fi ;;\n")
	b.WriteString("    esac\n  done\n")
	b.WriteString("  local words=\"\" names=\"\"\n")
	b.WriteString("  case \"$cmd/$sub/$sub2\" in\n")
	root := k.Model.Node
	flags := func(n *kong.Node) string { return strings.Join(flagWords(n), " ") }
	cmds := visibleChildren(root)
	// Commands with subcommands first: `box add`, then `box` alone.
	for _, c := range cmds {
		subs := visibleChildren(c)
		for _, sc := range subs {
			for _, tc := range visibleChildren(sc) {
				fmt.Fprintf(&b, "    %s/%s/%s) words=%q ;;\n", c.Name, sc.Name, tc.Name, flags(tc))
			}
			fmt.Fprintf(&b, "    %s/%s/*) words=%q ;;\n", c.Name, sc.Name, flags(sc))
		}
		fmt.Fprintf(&b, "    %s/*/*) words=%q ;;\n", c.Name, flags(c))
	}
	fmt.Fprintf(&b, "    */*/*) words=%q ;;\n", flags(root))
	b.WriteString("  esac\n")
	// Words that complete a name: the commands, or the subcommands of the command.
	b.WriteString("  case \"$cmd\" in\n")
	b.WriteString("    \"\") names=" + fmt.Sprintf("%q", nameList(cmds)) + " ;;\n")
	for _, c := range cmds {
		if subs := visibleChildren(c); len(subs) > 0 {
			fmt.Fprintf(&b, "    %s) [ -z \"$sub\" ] && names=%q ;;\n", c.Name, nameList(subs))
		}
	}
	b.WriteString("  esac\n")
	// The words of a third level (`tailnet key set`).
	b.WriteString("  case \"$cmd/$sub\" in\n")
	for _, c := range cmds {
		for _, sc := range visibleChildren(c) {
			if tcs := visibleChildren(sc); len(tcs) > 0 {
				fmt.Fprintf(&b, "    %s/%s) [ -z \"$sub2\" ] && names=%q ;;\n", c.Name, sc.Name, nameList(tcs))
			}
		}
	}
	b.WriteString("  esac\n")
	b.WriteString("  if [[ \"$cur\" == -* ]]; then\n    COMPREPLY=( $(compgen -W \"$words\" -- \"$cur\") )\n")
	b.WriteString("  else\n    COMPREPLY=( $(compgen -W \"$names\" -- \"$cur\") )\n  fi\n}\n")
	fmt.Fprintf(&b, "complete -F %s %s\n", fn, prog)
	return b.String()
}

// visibleChildren are the commands under a node that the help shows.
func visibleChildren(n *kong.Node) []*kong.Node {
	var out []*kong.Node
	for _, c := range n.Children {
		if c.Type == kong.CommandNode && !c.Hidden {
			out = append(out, c)
		}
	}
	sort.SliceStable(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out
}

func nameList(ns []*kong.Node) string {
	var s []string
	for _, n := range ns {
		s = append(s, n.Name)
	}
	return strings.Join(s, " ")
}

// flagWords are the options of a command, with those of the commands above it.
func flagWords(n *kong.Node) []string {
	var out []string
	for _, group := range n.AllFlags(true) {
		for _, f := range group {
			out = append(out, "--"+f.Name)
			if f.Tag != nil && f.Tag.Negatable != "" {
				out = append(out, "--no-"+f.Name)
			}
		}
	}
	return out
}
