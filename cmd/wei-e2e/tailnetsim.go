package main

import (
	"flag"
	"fmt"
	"io"

	"github.com/moriyoshi/wei/internal/tailnetsim"
)

// tailnetSim is `wei-e2e tailnet-sim`: the simulated tailnet of the
// scenarios (internal/tailnetsim). The runner starts it in a network namespace
// of its own; it is not for people to run.
func tailnetSim(args []string, stderr io.Writer) int {
	fs := flag.NewFlagSet("tailnet-sim", flag.ContinueOnError)
	fs.SetOutput(stderr)
	var o tailnetsim.Options
	fs.StringVar(&o.Dir, "dir", "", "folder for the socket, the logs and the state")
	fs.StringVar(&o.Program, "program", "", "the host program (wei-tailscale) to run against the simulated control server")
	fs.StringVar(&o.NarrowSocket, "narrow-socket", "", "the daemon's narrow socket, given to the program")
	fs.StringVar(&o.KeyFile, "key-file", "", "against a REAL tailnet: the path of a file holding an auth key (mode 0600); never the key itself")
	fs.BoolVar(&o.NoHostKey, "no-host-key", false, "start the program without a host-wide auth key")
	fs.StringVar(&o.Prefix, "prefix", "", "with --key-file: the name devices of the run start with")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	if o.Dir == "" {
		fmt.Fprintln(stderr, "tailnet-sim: --dir is required")
		return 2
	}
	if err := tailnetsim.Run(o); err != nil {
		fmt.Fprintln(stderr, "tailnet-sim:", err)
		return 1
	}
	return 0
}
