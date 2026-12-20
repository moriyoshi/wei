package vagrantcli

import (
	"bufio"
	"fmt"
	"strings"

	"github.com/moriyoshi/wei/api"
)

// printTailnetKeysAndDefaults says which auth keys there are (never a key) and which environments put their later machines on the
// tailnet by themselves.
func (s *session) printTailnetKeysAndDefaults(ov api.TailnetOverview) {
	withKey := map[string]api.TailnetEnvKey{}
	for _, k := range ov.EnvironmentKeys {
		withKey[string(k.Environment)] = k
	}
	if s.ui.mr {
		s.ui.Record("", "tailnet-host-key", fmt.Sprint(ov.AuthKeySet))
		for _, k := range ov.EnvironmentKeys {
			s.printEnvKey(k)
		}
		for _, d := range ov.EnvironmentDefaults {
			s.ui.Record(string(d.Environment), "tailnet-default", tailnetSettingsWords(d.Settings))
		}
		return
	}
	s.ui.Say("Host-wide auth key: " + yesNo(ov.AuthKeySet, "kept", "none") + ".")
	if len(withKey) == 0 {
		s.ui.Say("Environments with a key of their own: none.")
	} else {
		var names []string
		for _, k := range ov.EnvironmentKeys {
			names = append(names, string(k.Environment)+yesNo(k.Held, "", " (the host program does not have it)"))
		}
		s.ui.Say("Environments with a key of their own: " + strings.Join(names, ", ") + ".")
	}
	if len(ov.EnvironmentDefaults) == 0 {
		s.ui.Say("Environments that put machines added later on the tailnet: none.")
	}
	for _, d := range ov.EnvironmentDefaults {
		s.ui.Say(fmt.Sprintf("Environment %s puts machines added or made again later on the tailnet: %s.", d.Environment, tailnetSettingsWords(d.Settings)))
	}
}

func tailnetSettingsWords(st api.TailnetSettings) string {
	return tailnetChoices(api.TailnetMachine{IncomingOnly: st.IncomingOnly, DNS: st.DNS, SSH: st.SSH, FollowRecreate: st.FollowRecreate})
}

// tailnetEnvOf is the environment that --all is about: --env, else the project's.
func (s *session) tailnetEnvOf(name string) (string, error) {
	if name != "" {
		return name, nil
	}
	ts, err := s.targets(targetSpec{mode: allMachines, needsIncus: true}, nil)
	if err != nil {
		return "", err
	}
	return ts.Env, nil
}

func (s *session) printTailnetResults(res api.TailnetMembersResult, verb string) (failed bool) {
	for _, r := range res.Results {
		name := string(r.Machine)
		switch {
		case !r.OK:
			failed = true
			msg := "failed"
			if r.Error != nil {
				msg = r.Error.Message
			}
			if s.ui.mr {
				s.ui.Record(string(res.Environment)+"/"+name, "tailnet-error", msg)
			} else {
				s.ui.Error(fmt.Sprintf("%s: %s", name, msg))
			}
		case r.Member != nil:
			if !s.ui.mr {
				s.ui.Info(name, verb+": "+tailnetStateWords(r.Member.State)+".")
			}
			s.printTailnetMachine(*r.Member, false)
		default:
			if s.ui.mr {
				s.ui.Record(string(res.Environment)+"/"+name, "tailnet-enabled", "false")
			} else {
				s.ui.Info(name, verb+".")
			}
		}
	}
	return failed
}

func (s *session) tailnetEnableAll(c *TailnetEnableCmd) error {
	if len(c.Machines) > 0 {
		return failf("--all means every machine of the environment: leave the names out, or leave --all out.")
	}
	env, err := s.tailnetEnvOf(c.Env)
	if err != nil {
		return err
	}
	if err := s.daemon(false); err != nil {
		return err
	}
	future := c.Future != nil && *c.Future
	req := api.TailnetMembersRequest{Settings: api.TailnetRequest{IncomingOnly: c.IncomingOnly, SSH: c.SSH, FollowRecreate: c.FollowRecreate, DNS: c.DNS}, IncludeFuture: future}
	if !c.Force {
		if !s.interactive() {
			return failf("Making every machine of an environment a member of your network needs a confirmation, and there is no terminal to ask on. Use -f (--force) to do it without asking.")
		}
		s.ui.Raw(whatItDoes("every machine of "+env, "MACHINE-"+env, req.Settings))
		if future {
			s.ui.Raw("      - Machines added to the environment or made again later join too, with these settings.\n")
		}
		ok, err := s.confirm(bufio.NewReader(s.a.Stdin), fmt.Sprintf("    Make every machine of %s a member? [y/N] ", env))
		if err != nil {
			return err
		}
		if !ok {
			s.ui.Say("Left as it is, since the confirmation was declined.")
			return &exitError{Code: 1}
		}
	}
	res, err := s.cl.EnableTailnetAll(s.ctx, env, req)
	if err != nil {
		return err
	}
	failed := s.printTailnetResults(res, "Member of the tailnet")
	if !s.ui.mr {
		if res.Default != nil {
			s.ui.Say(fmt.Sprintf("Machines added or made again in %s later join with these settings. End that with `%s tailnet disable --future --env %s`.", env, s.a.Prog, env))
		}
	}
	if failed {
		return &exitError{Code: 1}
	}
	return nil
}

func (s *session) tailnetDisableAll(c *TailnetDisableCmd) error {
	if len(c.Machines) > 0 {
		return failf("--all and --future are about the whole environment: leave the names out.")
	}
	env, err := s.tailnetEnvOf(c.Env)
	if err != nil {
		return err
	}
	if err := s.daemon(false); err != nil {
		return err
	}
	if c.Future && !c.All {
		if err := s.cl.ClearTailnetDefault(s.ctx, env); err != nil {
			return err
		}
		s.ui.Say(fmt.Sprintf("Machines made later in %s no longer join the tailnet by themselves. The machines that are members stay.", env))
		return nil
	}
	if !c.Force {
		if !s.interactive() {
			return failf("Taking every machine off your network needs a confirmation, and there is no terminal to ask on. Use -f (--force) to do it without asking.")
		}
		ok, err := s.confirm(bufio.NewReader(s.a.Stdin), fmt.Sprintf("    Take every machine of %s off the tailnet? Their devices are removed from the network and their keys are deleted; the environment's default ends. [y/N] ", env))
		if err != nil {
			return err
		}
		if !ok {
			s.ui.Say("Left as it is, since the confirmation was declined.")
			return &exitError{Code: 1}
		}
	}
	res, err := s.cl.DisableTailnetAll(s.ctx, env)
	if err != nil {
		return err
	}
	if len(res.Results) == 0 && !s.ui.mr {
		s.ui.Say("No machine of " + env + " was a member.")
	}
	if s.printTailnetResults(res, "Taken off the tailnet") {
		return &exitError{Code: 1}
	}
	return nil
}
