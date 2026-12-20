package vagrantcli

import (
	"errors"
	"fmt"
	"os"
	"path"
	"path/filepath"
	"strings"

	"github.com/moriyoshi/wei/api"
)

// SSHCmd is `ssh`. What follows `--` goes to ssh as it is (session.rest).
type SSHCmd struct {
	machineArgs
	Command *string `short:"c" placeholder:"COMMAND" help:"Run one command and exit with its status."`
	Plain   bool    `short:"p" help:"Connect without our key, and let ssh ask for a password."`
	TTY     bool    `name:"tty" short:"t" help:"Ask ssh for a terminal when running a command."`
}

func (p *SSHCmd) Run(s *session) error {
	ts, err := s.targets(targetSpec{mode: oneMachine}, p.Machines)
	if err != nil {
		return err
	}
	name := ts.Selected[0].Name
	cmdline := ""
	if p.Command != nil {
		cmdline = *p.Command
	}
	action := "ssh"
	if p.Command != nil {
		action = "ssh_run"
	}
	trs := s.triggersFor(ts.Proj, ts.Cfg, name)
	if err := s.fireCommand(ts, "before", action); err != nil {
		return err
	}
	if err := s.fire(s.ctx, trs, "before", action, ts, name); err != nil {
		return err
	}
	e := execSpec{command: cmdline, extra: s.rest, plain: p.Plain}
	if ts.Cfg != nil {
		for _, m := range ts.Cfg.Machines {
			if m.Name == name {
				e.x11, e.sshArgs, e.shell = m.SSH.ForwardX11, m.SSH.ExtraArgs, m.SSH.Shell
			}
		}
	}
	// A command gets a terminal when we have one, unless told otherwise; -t makes it certain.
	// --no-tty is the global option, so a terminal can only be asked for, not refused.
	if p.TTY {
		e.tty = 2
	} else {
		e.tty = 1
	}
	var code int
	if p.Command != nil {
		code, err = s.execInMachine(s.ctx, ts, name, e)
	} else {
		code, err = s.sshInteractive(ts, name, e)
	}
	if err != nil {
		return err
	}
	if err := s.fire(s.ctx, trs, "after", action, ts, name); err != nil {
		return err
	}
	if err := s.fireCommand(ts, "after", action); err != nil {
		return err
	}
	if code != 0 {
		return &exitError{Code: code}
	}
	return nil
}

// sshInteractive opens a shell: ssh when the machine has an SSH server, the
// API's terminal when it hasn't.
func (s *session) sshInteractive(ts *targetSet, name string, e execSpec) (int, error) {
	acc, err := s.access(s.ctx, ts, name)
	if errors.Is(err, errNoSSHServer) {
		if !ts.windows(name) {
			s.ui.WarnOnce("no-sshd:"+name, name, "This machine has no SSH server (images from cloud images have none), so the API's terminal is used instead.")
		}
		if len(e.extra) > 0 {
			return 0, failf("%s: extra ssh arguments can't be used on a machine without an SSH server.", name)
		}
		return s.terminalInteractive(s.ctx, ts, name)
	}
	if err != nil {
		return 0, err
	}
	ssh, err := s.a.LookPath("ssh")
	if err != nil {
		s.ui.WarnOnce("no-ssh-binary", "", "The ssh program wasn't found (install openssh-client); the API's terminal is used instead.")
		return s.terminalInteractive(s.ctx, ts, name)
	}
	offer := s.offerAgent(s.ctx, ts, name, true)
	defer offer.Close()
	if offer != nil {
		acc.NoAgent = offer.noAgent
	}
	args := append(acc.options(e.plain), e.sshArgs...)
	if e.x11 {
		args = append(args, "-X")
	}
	args = append(args, e.extra...)
	args = append(args, acc.Config.Host)
	cmd := s.a.Command(s.ctx, ssh, args...)
	cmd.Env = childEnv(offer.Env())
	cmd.Stdin, cmd.Stdout, cmd.Stderr = s.a.Stdin, s.a.Stdout, s.a.Stderr
	return s.runChild(cmd)
}

// SSHConfigCmd is `ssh-config`.
type SSHConfigCmd struct {
	machineArgs
	Host string `placeholder:"NAME" help:"Name the Host entry NAME instead of the machine's name."`
}

func (p *SSHConfigCmd) Run(s *session) error {
	ts, err := s.targets(targetSpec{mode: allMachines}, p.Machines)
	if err != nil {
		return err
	}
	var failed bool
	first := true
	for _, mi := range ts.Selected {
		acc, err := s.access(s.ctx, ts, mi.Name)
		if err != nil {
			if errors.Is(err, errNoSSHServer) {
				err = failf("%s: %s, so there is no SSH configuration. `%s ssh` uses the API's terminal instead.", mi.Name, noSSHServerWhy(err), s.a.Prog)
			}
			s.ui.Error(s.explain(err))
			failed = true
			continue
		}
		host := mi.Name
		if h := p.Host; h != "" {
			host = h
		}
		text := acc.configText(host)
		if s.ui.mr {
			s.ui.Record(mi.Name, "ssh-config", text)
		} else {
			if !first {
				s.ui.Raw("\n")
			}
			s.ui.Raw(text)
		}
		first = false
	}
	if failed {
		return &exitError{Code: 1}
	}
	return nil
}

// UploadCmd is `upload`: it copies a file or folder into a machine.
type UploadCmd struct {
	Args            []string `arg:"" optional:"" name:"source" help:"The file or folder, then where to put it in the machine and the machine's name or ID; both are optional."`
	Temporary       bool     `short:"t" help:"Not supported."`
	Compress        bool     `short:"c" help:"Accepted; no effect."`
	CompressionType *string  `name:"compression-type" short:"C" placeholder:"TYPE" help:"Accepted; no effect."`
}

func (p *UploadCmd) Run(s *session) error {
	if p.Temporary {
		return failf("upload --temporary isn't supported.")
	}
	if len(p.Args) < 1 || len(p.Args) > 3 {
		return usagef("upload takes a source, then a destination and a machine name or ID, both optional")
	}
	src := p.Args[0]
	var rest []string
	if len(p.Args) >= 3 {
		rest = p.Args[2:]
	}
	ts, err := s.targets(targetSpec{mode: oneMachine, needsIncus: true}, rest)
	if err != nil {
		return err
	}
	name := ts.Selected[0].Name
	if ts.Selected[0].State != api.StateRunning {
		return failf("%s: the machine isn't running. Run `%s up` first.", name, s.a.Prog)
	}
	var host string
	if ts.Proj != nil {
		if host, err = s.resolveHostPath(ts.Proj, src); err != nil {
			return err
		}
	} else if host, err = filepath.Abs(src); err != nil {
		return err
	}
	if p.Compress || p.CompressionType != nil {
		s.ui.WarnOnce("upload-compress", "", "Compression options have no effect here.")
	}
	user := "vagrant"
	if ts.Cfg != nil {
		for _, m := range ts.Cfg.Machines {
			if m.Name == name && m.SSH.Username != "" {
				user = m.SSH.Username
			}
		}
	}
	home := "/home/" + user
	if user == "root" {
		home = "/root"
	}
	dest := path.Base(filepath.Clean(src))
	if len(p.Args) >= 2 {
		dest = p.Args[1]
	}
	switch {
	case strings.HasPrefix(dest, "~/"):
		dest = home + dest[1:]
	case !strings.HasPrefix(dest, "/"):
		dest = home + "/" + dest
	}
	contents := strings.HasSuffix(host, "/")
	a, err := buildArchive(host, contents)
	if err != nil {
		return failf("%s: %v", src, err)
	}
	defer a.remove()
	if a.Entries == 0 {
		return failf("%s holds nothing to upload.", src)
	}
	f, err := os.Open(a.Path)
	if err != nil {
		return err
	}
	defer f.Close()
	s.ui.Info(name, fmt.Sprintf("Uploading %s to %s", src, dest))
	res, err := s.cl.Upload(s.ctx, f, "application/x-tar")
	if err != nil {
		return err
	}
	_, err = s.runOp(func() (*clientOp, error) {
		return s.cl.UploadToMachine(s.ctx, ts.Env, name, api.UploadRequest{Upload: res.ID, Destination: api.GuestPath(dest)})
	}, nil)
	return err
}
