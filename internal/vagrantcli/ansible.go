package vagrantcli

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"github.com/moriyoshi/wei/api"
)

// runHostAnsible runs an ansible provisioner: ansible-playbook on this
// machine, with an inventory made from the machines' SSH details.
func (s *session) runHostAnsible(ctx context.Context, ts *targetSet, plan *machinePlan, p *provInfo) error {
	h := p.Ansible
	machine := plan.Name
	bin := h.Command
	if bin == "" {
		bin = "ansible-playbook"
	}
	path, err := s.a.LookPath(bin)
	if err != nil {
		return failf("%s: the provisioner %q runs %s on this computer, and it isn't installed. Install Ansible here (for example `pip install ansible`, or your distribution's ansible package), or use the ansible_local provisioner, which runs inside the machine.", machine, p.Name, bin)
	}
	dir, err := s.hostStateDir(ts)
	if err != nil {
		return err
	}
	inv := h.InventoryPath
	if inv == "" {
		if inv, err = s.writeInventory(ctx, ts, plan, h, dir); err != nil {
			return err
		}
	}
	args := []string{"--inventory-file=" + inv}
	limit := h.Limit
	if len(limit) == 0 && h.InventoryPath == "" {
		limit = []string{machine}
	}
	if len(limit) > 0 {
		args = append(args, "--limit="+strings.Join(limit, ","))
	}
	if len(h.Tags) > 0 {
		args = append(args, "--tags="+strings.Join(h.Tags, ","))
	}
	if len(h.SkipTags) > 0 {
		args = append(args, "--skip-tags="+strings.Join(h.SkipTags, ","))
	}
	if h.ForceUser != "" {
		args = append(args, "--user="+h.ForceUser)
	}
	if h.Become {
		args = append(args, "--become")
	}
	if h.BecomeUser != "" {
		args = append(args, "--become-user="+h.BecomeUser)
	}
	if len(h.ExtraVars) > 0 {
		// In a file: a command line is visible to every user of this computer.
		data, _ := json.Marshal(h.ExtraVars)
		f := filepath.Join(dir, fmt.Sprintf("extra-vars-%s-%s.json", machine, p.Name))
		if err := writeFileAtomic(f, data, 0o600); err != nil {
			return err
		}
		defer os.Remove(f)
		args = append(args, "--extra-vars=@"+f)
	}
	args = append(args, h.Args...)
	args = append(args, h.Playbook)

	env := os.Environ()
	env = append(env, "PYTHONUNBUFFERED=1")
	if s.ui.color {
		env = append(env, "ANSIBLE_FORCE_COLOR=1")
	} else {
		env = append(env, "ANSIBLE_NOCOLOR=1")
	}
	if h.HostKeyCheck != nil {
		env = append(env, fmt.Sprintf("ANSIBLE_HOST_KEY_CHECKING=%v", *h.HostKeyCheck))
	}
	if h.ConfigFile != "" {
		cf, err := s.resolveHostPath(ts.Proj, h.ConfigFile)
		if err != nil {
			return err
		}
		env = append(env, "ANSIBLE_CONFIG="+cf)
	}
	if h.GalaxyPath != "" {
		env = append(env, "ANSIBLE_ROLES_PATH="+h.GalaxyPath)
	}
	if h.GalaxyFile != "" {
		galaxy, err := s.a.LookPath("ansible-galaxy")
		if err != nil {
			return failf("%s: galaxy_role_file is set, and ansible-galaxy isn't installed on this computer.", machine)
		}
		gf, err := s.resolveHostPath(ts.Proj, h.GalaxyFile)
		if err != nil {
			return err
		}
		gargs := []string{"install", "-r", gf}
		if h.GalaxyPath != "" {
			gargs = append(gargs, "-p", h.GalaxyPath)
		}
		cmd := s.a.Command(ctx, galaxy, gargs...)
		cmd.Dir, cmd.Env = ts.Proj.Dir, env
		s.ui.Info(machine, "Installing Ansible roles from "+h.GalaxyFile)
		code, err := s.runLines(cmd, machine, s.ui.color)
		if err != nil {
			return err
		}
		if code != 0 {
			return fmt.Errorf("ansible-galaxy exited with status %d", code)
		}
	}
	cmd := s.a.Command(ctx, path, args...)
	cmd.Dir, cmd.Env = ts.Proj.Dir, env
	code, err := s.runLines(cmd, machine, s.ui.color)
	if err != nil {
		return err
	}
	if code != 0 {
		return fmt.Errorf("%s exited with status %d", filepath.Base(path), code)
	}
	return nil
}

// hostStateDir is where files for host-side tools are made.
func (s *session) hostStateDir(ts *targetSet) (string, error) {
	if ts.Proj == nil {
		return "", failf("Ansible on the host needs the Vagrantfile's folder; run the command there.")
	}
	d := filepath.Join(ts.Proj.State, "ansible")
	if err := ts.Proj.stateDir(); err != nil {
		return "", err
	}
	return d, os.MkdirAll(d, 0o700)
}

// writeInventory makes an inventory of the environment's running machines.
// The one that is provisioned must be reachable by ssh.
func (s *session) writeInventory(ctx context.Context, ts *targetSet, plan *machinePlan, h *hostAnsible, dir string) (string, error) {
	var b strings.Builder
	have := map[string]bool{}
	hostLine := func(name string, a *machineAccess) string {
		line := fmt.Sprintf("%s ansible_host=%s ansible_port=%d ansible_user=%s ansible_ssh_private_key_file=%s ansible_ssh_common_args=%s",
			name, a.Config.Host, a.Config.Port, a.Config.User, shQuote(a.Key),
			shQuote("-o StrictHostKeyChecking=yes -o UserKnownHostsFile="+shQuote(a.Hosts)+" -o IdentitiesOnly=yes"))
		for _, k := range sortedKeys(h.HostVars[name]) {
			line += fmt.Sprintf(" %s=%s", k, shQuote(h.HostVars[name][k]))
		}
		return line
	}
	// The machines' states are read now, not taken from before the command began.
	env, err := s.cl.GetEnvironment(ctx, ts.Env)
	if err != nil {
		return "", err
	}
	state := map[string]api.MachineState{}
	var names []string
	for _, m := range env.Machines {
		names = append(names, string(m.Name))
		state[string(m.Name)] = m.State
	}
	sort.Strings(names)
	for _, n := range names {
		if state[n] != api.StateRunning {
			if n == plan.Name {
				return "", failf("%s: the machine isn't running.", n)
			}
			continue
		}
		a, err := s.access(ctx, ts, n)
		switch {
		case errors.Is(err, errNoSSHServer):
			if n == plan.Name {
				return "", failf("%s: Ansible on the host reaches machines by SSH, and this machine has no SSH server (images from cloud images have none). Install openssh-server in it, or use the ansible_local provisioner.", n)
			}
			continue
		case err != nil:
			if n == plan.Name {
				return "", err
			}
			continue
		}
		fmt.Fprintln(&b, hostLine(n, a))
		have[n] = true
	}
	for _, g := range sortedKeys(h.Groups) {
		fmt.Fprintf(&b, "\n[%s]\n", g)
		for _, m := range h.Groups[g] {
			fmt.Fprintln(&b, m)
		}
	}
	path := filepath.Join(dir, "inventory-"+plan.Name)
	return path, writeFileAtomic(path, []byte(b.String()), 0o600)
}
