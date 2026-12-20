package vagrantcli

import (
	"errors"
	"fmt"
	"regexp"
	"strconv"
	"strings"

	"github.com/moriyoshi/wei/api"
	"github.com/moriyoshi/wei/client"
)

// EnvAddMachineCmd is `env add-machine`: one more machine, from a box, in an environment that was made by launching a box.
type EnvAddMachineCmd struct {
	Env             string   `arg:"" name:"environment" help:"The environment (as 'global-status' and the web UI name it)."`
	Name            string   `arg:"" name:"name" help:"The new machine's name."`
	Box             string   `required:"" placeholder:"BOX" help:"The box to make it from: its name, or its id (as 'box list --box-info' shows it)."`
	BoxVersion      string   `name:"box-version" placeholder:"VERSION" help:"Which version of the box, when it has several."`
	VM              bool     `name:"vm" help:"Of the box's name, the virtual machine (the default is the container, when the box has both)."`
	CPUs            int      `name:"cpus" placeholder:"N" help:"The number of processors."`
	Memory          int      `placeholder:"MIB" help:"The memory, in MiB."`
	Disk            int      `placeholder:"GIB" help:"The disk, in GiB."`
	Ports           []string `name:"port" placeholder:"HOST:GUEST" help:"Forward a port of the host to the machine (repeatable)."`
	Parameters      []string `name:"parameter" short:"P" placeholder:"NAME=VALUE" help:"An answer for a parameter of the box (repeatable)."`
	PluginMachines  []string `name:"plugin-machines" placeholder:"PLUGIN" help:"Let the new machine reach this plugin, which serves a list of machines (repeatable): the machine is added to its list. Without it a machine is not added to any list."`
	ForwardSSHAgent bool     `name:"forward-ssh-agent" help:"Forward your SSH agent into the machine, under the policy of the machine (ssh-agent set)."`
}

var addPortRe = regexp.MustCompile(`^([0-9]{1,5}):([0-9]{1,5})$`)

func (c *EnvAddMachineCmd) Run(s *session) error {
	if err := s.daemon(true); err != nil {
		return err
	}
	req := api.MachineAdd{Name: api.Name(c.Name), CPUs: c.CPUs, MemoryMiB: c.Memory, DiskGiB: c.Disk, PluginMachines: c.PluginMachines, ForwardAgent: c.ForwardSSHAgent}
	for _, raw := range c.Ports {
		m := addPortRe.FindStringSubmatch(raw)
		if m == nil {
			return usagef("--port wants HOST:GUEST (two port numbers); %q is not that", clip(raw, 40))
		}
		host, _ := strconv.Atoi(m[1])
		guest, _ := strconv.Atoi(m[2])
		req.ForwardedPorts = append(req.ForwardedPorts, api.NewForwardedPort(guest, host))
	}
	for _, raw := range c.Parameters {
		k, v, ok := strings.Cut(raw, "=")
		if !ok || k == "" {
			return usagef("-P wants NAME=VALUE; %q has no = or no name", clip(raw, 40))
		}
		if req.Parameters == nil {
			req.Parameters = map[string]string{}
		}
		if _, dup := req.Parameters[k]; dup {
			return usagef("-P %s is given twice", clip(k, 40))
		}
		req.Parameters[k] = v
	}
	e, err := s.cl.GetEnvironment(s.ctx, c.Env)
	if err != nil {
		if client.IsNotFound(err) {
			return failf("No environment named %s. `%s global-status` lists them.", c.Env, s.a.Prog)
		}
		return err
	}
	// Said before anything else is asked, with the reason the daemon gives (the same words).
	if e.ProjectPath != "" {
		return failf("The environment %s can't take a machine this way: its machines come from its Vagrantfile (%s). Add the machine there and run `%s up`.", c.Env, e.ProjectPath, s.a.Prog)
	}
	id, err := s.boxIDFor(c)
	if err != nil {
		return err
	}
	req.Box = id
	if _, err := s.runOp(func() (*clientOp, error) { return s.cl.AddMachine(s.ctx, c.Env, req) }, nil); err != nil {
		var ce *client.Error
		if errors.As(err, &ce) && len(ce.Fields) > 0 {
			// The fields are the request's own (there is no Vagrantfile here): name them as they are.
			var lines []string
			for _, f := range ce.Fields {
				lines = append(lines, fmt.Sprintf("  %s: %s", f.Pointer, f.Reason))
			}
			return failf("The daemon refused the machine:\n%s", strings.Join(lines, "\n"))
		}
		return err
	}
	if s.ui.mr {
		s.ui.Record(c.Name, "machine-added", c.Env)
		return nil
	}
	s.ui.Say(fmt.Sprintf("Machine %s is added to the environment %s and up.", c.Name, c.Env))
	return nil
}

// boxIDFor finds the box the command names: by id, or by name (with --box-version and --vm to choose between several). Several that fit are
// listed, never guessed.
func (s *session) boxIDFor(c *EnvAddMachineCmd) (string, error) {
	boxes, err := s.cl.ListBoxes(s.ctx)
	if err != nil {
		return "", err
	}
	var fit []api.Box
	for _, b := range boxes {
		switch {
		case b.ID == c.Box:
			return b.ID, nil
		case string(b.Name) != c.Box:
		case c.BoxVersion != "" && b.Version != c.BoxVersion:
		case c.VM && b.Type != api.MachineVM:
		default:
			fit = append(fit, b)
		}
	}
	switch len(fit) {
	case 0:
		return "", failf("No box named %q has been added (with those options). `%s box list` shows them.", c.Box, s.a.Prog)
	case 1:
		return fit[0].ID, nil
	}
	var lines []string
	for _, b := range fit {
		lines = append(lines, fmt.Sprintf("  %s  version %s, %s", b.ID, b.Version, b.Type))
	}
	return "", failf("Several boxes are named %q:\n%s\nGive --box-version or --vm, or the id as --box.", c.Box, strings.Join(lines, "\n"))
}
