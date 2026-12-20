package main

import (
	"flag"
	"fmt"
	"io"
	"os"
	"strings"

	"github.com/moriyoshi/wei/internal/manpage"
	"github.com/moriyoshi/wei/internal/product"
	"github.com/moriyoshi/wei/internal/uicmd"
)

// manCmd writes the manual page, in roff. The commands come from the list the help uses and the options from the
// flag sets of the commands, so the page says what the program accepts.
func manCmd(stdout, stderr io.Writer) int {
	date := manpage.DateFromEpoch(os.Getenv("SOURCE_DATE_EPOCH"))
	if _, err := io.WriteString(stdout, manPage(date).Roff()); err != nil {
		fmt.Fprintf(stderr, "%s man: %v\n", product.DaemonName, err)
		return 1
	}
	return 0
}

// flagOptions turns a flag set into options.
func flagOptions(set *flag.FlagSet) []manpage.Option {
	var out []manpage.Option
	set.VisitAll(func(f *flag.Flag) {
		arg, usage := flag.UnquoteUsage(f)
		o := manpage.Option{Names: []string{"--" + f.Name}, Help: strings.ToUpper(usage[:1]) + usage[1:]}
		// "bool" is what UnquoteUsage says for a switch it names nothing for.
		if bf, ok := f.Value.(interface{ IsBoolFlag() bool }); !ok || !bf.IsBoolFlag() {
			o.Arg = strings.ToUpper(arg)
		}
		if f.DefValue != "" && f.DefValue != "false" && f.DefValue != "0" {
			o.Default = f.DefValue
		}
		out = append(out, o)
	})
	return out
}

func manPage(date string) manpage.Page {
	serve := flag.NewFlagSet("serve", flag.ContinueOnError)
	defineServeFlags(serve)
	name := product.DaemonName

	help := map[string]string{}
	opts := map[string][]manpage.Option{"serve": flagOptions(serve), "ui": flagOptions(uicmd.Flags())}
	for _, c := range commands {
		help[c.name] = c.help
	}
	// The sentences of the help start with a lower-case verb and have no full stop.
	sentence := func(s string) string { return strings.ToUpper(s[:1]) + s[1:] + "." }
	cmds := []manpage.Command{
		{Name: "serve", Usage: "[options]", Options: opts["serve"], Help: sentence(help["serve"]) + `

It serves the provisioning API on a Unix socket (` + product.SocketPath + `) and the web UI on a loopback port (` + product.DefaultUIListen + `), and uses Incus to run the machines. It tells systemd when it is ready (Type=notify). Its settings are in ` + product.ConfigPath + `, which is optional; see the documentation for the keys.`},
		{Name: "ui", Usage: "[options]", Options: opts["ui"], Help: uicmd.Description(name)},
		{Name: "version", Help: sentence(help["version"])},
		{Name: "man", Help: sentence(help["man"])},
	}
	return manpage.Page{
		Name: name, Section: "8", Version: product.Version, Date: date,
		Title: "the supervisor of wei: development machines on Incus",
		Synopsis: []string{
			name + " serve [options]", name + " ui [options]", name + " version",
		},
		Description: name + ` is the daemon of wei. It serves a provisioning API on a Unix socket and a web UI on a loopback port, and uses Incus to run the development machines of Vagrant-style projects. It normally runs as the systemd service weid.service, started by the package; the people who use it run wei(1), which reads a Vagrantfile and has the daemon do the work, or open the web UI (` + name + ` ui).

The socket is owned by the group ` + product.SocketGroup + `: membership is as powerful as membership of that group for Incus itself.`,
		Commands: cmds,
		Sections: []manpage.Section{
			{Title: "Exit status", Text: "0 on success, 1 when the command failed, 2 for a wrong command line."},
			{Title: "Environment", Text: "- BROWSER: what " + name + " ui opens the link with.\n- INCUS_SOCKET, INCUS_DIR: where to find the Incus socket, unless --incus-socket says."},
			{Title: "Files", Text: strings.Join([]string{
				"- " + product.ConfigPath + ": the settings (optional).",
				"- " + product.StateDir + ": specs, uploads and operation logs.",
				"- " + product.SocketPath + ": the provisioning API.",
			}, "\n")},
		},
		SeeAlso: []string{"wei(1)", "/usr/share/doc/" + product.Name + "/install.md", "/usr/share/doc/" + product.Name + "/configuration.md", "/usr/share/doc/" + product.Name + "/web-ui.md"},
	}
}
