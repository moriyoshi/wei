package guest

import (
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"io/fs"
	"net"
	"path/filepath"
	"strings"
	"syscall"
	"text/tabwriter"
	"time"

	"github.com/moriyoshi/wei/internal/agent/api"
)

// `wei-agent volume mount NAME [PATH]`, `unmount NAME`, `list`: a program in the machine asks for a volume that it is a member of
// (docs/volumes.md, "Mounting on request"). The command writes one JSON line to the agent's local socket and reads one back; the
// agent carries them to the daemon, which decides on the machine's membership and the path. This command reads no policy and holds no
// secret, so a machine that rewrites it gains nothing: the daemon checks what it gets.

// VolumeMain is the command. args are what follows `volume`; getenv reads the environment (os.Getenv).
func VolumeMain(args []string, stdout, stderr io.Writer, getenv func(string) string) int {
	fs := flag.NewFlagSet("volume", flag.ContinueOnError)
	fs.SetOutput(stderr)
	sock := fs.String("socket", "", "the agent's socket (default: $"+api.VolumesSocketEnv+", else "+filepath.Join(defaultVolumesDirOr(), api.VolumesSocketName)+")")
	asJSON := fs.Bool("json", false, "print the host's answer as JSON")
	fs.Usage = func() {
		fmt.Fprintln(stderr, "usage: wei-agent volume [--socket PATH] [--json] mount NAME [PATH] | unmount NAME | list\n\nMounts, unmounts or lists the volumes that this machine is a member of (wei volume member add ...). Run as root.")
		fs.PrintDefaults()
	}
	if err := fs.Parse(args); err != nil {
		return 2
	}
	rest := fs.Args()
	if len(rest) == 0 {
		fs.Usage()
		return 2
	}
	var req api.VolumesRequest
	switch rest[0] {
	case "mount":
		if len(rest) < 2 || len(rest) > 3 {
			fs.Usage()
			return 2
		}
		req = api.VolumesRequest{Op: api.VolumesOpMount, Volume: rest[1]}
		if len(rest) == 3 {
			req.Path = rest[2]
		}
	case "unmount":
		if len(rest) != 2 {
			fs.Usage()
			return 2
		}
		req = api.VolumesRequest{Op: api.VolumesOpUnmount, Volume: rest[1]}
	case "list":
		if len(rest) != 1 {
			fs.Usage()
			return 2
		}
		req = api.VolumesRequest{Op: api.VolumesOpList}
	default:
		fmt.Fprintf(stderr, "wei-agent volume: %q is not mount, unmount or list\n", rest[0])
		return 2
	}
	if err := req.Check(); err != nil {
		fmt.Fprintf(stderr, "wei-agent volume: %v\n", err)
		return 2
	}
	path := *sock
	if path == "" {
		path = getenv(api.VolumesSocketEnv)
	}
	if path == "" {
		path = filepath.Join(defaultVolumesDirOr(), api.VolumesSocketName)
	}
	rep, err := askVolumes(path, req)
	if err != nil {
		fmt.Fprintf(stderr, "wei-agent volume: %v\n", err)
		return 1
	}
	if *asJSON {
		b, _ := json.Marshal(rep)
		fmt.Fprintln(stdout, string(b))
		if !rep.OK {
			return 1
		}
		return 0
	}
	if !rep.OK {
		fmt.Fprintf(stderr, "wei-agent volume: %s\n", cleanReply(rep.Reason))
		if rep.Code != "" {
			fmt.Fprintf(stderr, "(%s)\n", cleanReply(rep.Code))
		}
		return 1
	}
	switch req.Op {
	case api.VolumesOpList:
		tw := tabwriter.NewWriter(stdout, 0, 4, 2, ' ', 0)
		fmt.Fprintln(tw, "VOLUME\tKIND\tPATH\tACCESS\tSTATE")
		for _, v := range rep.Volumes {
			st := cleanReply(v.State)
			if v.Reason != "" {
				st += " (" + cleanReply(v.Reason) + ")"
			}
			fmt.Fprintf(tw, "%s\t%s\t%s\t%s\t%s\n", cleanReply(v.Volume), cleanReply(v.Kind), cleanReply(v.Path), cleanReply(v.Access), st)
		}
		_ = tw.Flush()
	default:
		if v := rep.Volume; v != nil {
			switch {
			case req.Op == api.VolumesOpUnmount:
				fmt.Fprintf(stdout, "%s is unmounted from this machine\n", cleanReply(v.Volume))
			case v.State == api.VolumesStatePendingRestart:
				fmt.Fprintf(stdout, "%s is asked for at %s; it takes effect when the machine next starts: %s\n", cleanReply(v.Volume), cleanReply(v.Path), cleanReply(v.Reason))
			default:
				fmt.Fprintf(stdout, "%s is mounted at %s (%s)\n", cleanReply(v.Volume), cleanReply(v.Path), cleanReply(v.Access))
			}
		}
	}
	return 0
}

func defaultVolumesDirOr() string { return defaultVolumesDir }

// cleanReply removes what could move a terminal's cursor or change its title from text that came from the host.
func cleanReply(s string) string {
	return strings.Map(func(r rune) rune {
		if r < 0x20 || r == 0x7f {
			return ' '
		}
		return r
	}, s)
}

// askVolumes sends one request to the agent's socket and reads its reply.
func askVolumes(path string, req api.VolumesRequest) (api.VolumesReply, error) {
	c, err := net.DialTimeout("unix", path, 10*time.Second)
	if err != nil {
		switch {
		case errors.Is(err, fs.ErrNotExist):
			return api.VolumesReply{}, fmt.Errorf("this machine's agent has no volume socket at %s (is wei-agent running, and is it new enough? `wei-agent version --json` lists volumes/1)", path)
		case errors.Is(err, fs.ErrPermission), errors.Is(err, syscall.EACCES):
			return api.VolumesReply{}, fmt.Errorf("the agent's socket %s is for root: run this command with sudo", path)
		}
		return api.VolumesReply{}, fmt.Errorf("the agent's socket %s can't be used: %v", path, err)
	}
	defer c.Close()
	_ = c.SetDeadline(time.Now().Add(6 * time.Minute))
	b, _ := json.Marshal(req)
	if _, err := c.Write(append(b, '\n')); err != nil {
		return api.VolumesReply{}, err
	}
	line, err := api.ReadVolumesLine(c)
	if err != nil {
		return api.VolumesReply{}, fmt.Errorf("the agent did not answer: %v", err)
	}
	var rep api.VolumesReply
	if err := json.Unmarshal(line, &rep); err != nil {
		return api.VolumesReply{}, fmt.Errorf("the agent's answer is not understood")
	}
	return rep, nil
}
