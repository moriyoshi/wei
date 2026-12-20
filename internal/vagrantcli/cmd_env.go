package vagrantcli

import (
	"bufio"
	"fmt"
	"slices"
	"strings"

	"github.com/moriyoshi/wei/api"
	"github.com/moriyoshi/wei/client"
)

// EnvCmd is `env`: the environments of the daemon: add-machine, remove.
type EnvCmd struct {
	AddMachine EnvAddMachineCmd `cmd:"" name:"add-machine" help:"Adds a machine, made from a box, to an environment that was made by launching a box, and brings it up."`
	Remove     EnvRemoveCmd     `cmd:"" help:"Removes an environment whose machines are all gone, and says what becomes of its volumes. The data of its plugins is deleted with it."`
}

// EnvRemoveCmd is `env remove`.
type EnvRemoveCmd struct {
	Name          string `arg:"" optional:"" name:"name" help:"The environment (as 'global-status' and the web UI name it). Default: this project's."`
	KeepVolumes   bool   `name:"keep-volumes" help:"Keep the environment's volumes, under its name: 'volume list --env NAME' lists them and 'volume delete' deletes them, and an environment of the same name that is made again has them again. The data of plugins (certificate authority, grants and the like) is not kept: it is deleted with the environment either way."`
	DeleteVolumes bool   `name:"delete-volumes" help:"Delete the environment's volumes, with everything in them (the data of plugins is deleted whatever you say)."`
}

func (c *EnvRemoveCmd) Run(s *session) error {
	if c.KeepVolumes && c.DeleteVolumes {
		return failf("--keep-volumes and --delete-volumes say opposite things; pick one.")
	}
	if err := s.daemon(false); err != nil {
		return err
	}
	env := c.Name
	if env == "" {
		var err error
		if env, err = s.tailnetEnvOf(""); err != nil {
			return err
		}
	}
	e, err := s.cl.GetEnvironment(s.ctx, env)
	if err != nil {
		if client.IsNotFound(err) {
			return failf("No environment named %s. `%s global-status` lists them.", env, s.a.Prog)
		}
		return err
	}
	var left []string
	for _, m := range e.Machines {
		if m.State != api.StateNotCreated {
			left = append(left, string(m.Name))
		}
	}
	if len(left) > 0 {
		return failf("Environment %s still has machines that exist: %s. Destroy them first (`%s destroy`).", env, strings.Join(left, ", "), s.a.Prog)
	}
	all, err := s.cl.Volumes(s.ctx, env)
	if err != nil {
		return err
	}
	// The question is about the person's volumes. What a plugin keeps in its volume is deleted with the environment whatever is answered
	// (the owner, 2026-12-27), so it is said, not asked.
	vs := personsVolumes(all)
	plugins := pluginsOf(all)
	if c.KeepVolumes && len(vs) == 0 && len(plugins) > 0 {
		return failf("Environment %s has no volume of yours to keep: its only volumes hold the data of the plugin %s, which is deleted with the environment. Drop --keep-volumes (or use --delete-volumes).", env, strings.Join(plugins, ", "))
	}
	choice := ""
	switch {
	case c.KeepVolumes:
		choice = "keep"
	case c.DeleteVolumes:
		choice = "delete"
	case len(vs) > 0:
		if !s.interactive() {
			return failf("Environment %s has %d volume(s), and there is no terminal to ask what becomes of them. Use --keep-volumes or --delete-volumes.", env, len(vs))
		}
		for _, v := range vs {
			size := humanBytes(v.SizeBytes)
			if v.Kind != api.VolumeShared {
				size = fmt.Sprintf("%d file(s)", len(v.Files))
			}
			s.ui.Say(fmt.Sprintf("  %s (%s, %s)", printable(string(v.Name)), v.Kind, size))
		}
		if len(plugins) > 0 {
			s.ui.Say(pluginDataSaid(plugins))
		}
		in := bufio.NewReader(s.a.Stdin)
		s.ui.Prompt(fmt.Sprintf("Environment %s has the volumes above. Keep them, or delete them with everything in them? [keep/delete/cancel] ", env))
		line, _ := in.ReadString('\n')
		switch strings.ToLower(strings.TrimSpace(line)) {
		case "keep", "k":
			choice = "keep"
		case "delete", "d":
			choice = "delete"
		default:
			s.ui.Say("The environment is not removed.")
			return &exitError{Code: 1}
		}
	}
	if len(vs) == 0 {
		choice = "" // nothing to decide; the daemon asks for no word when there is no volume of the person's
	}
	if choice == "" {
		err = s.cl.DeleteEnvironment(s.ctx, env)
	} else {
		err = s.cl.RemoveEnvironment(s.ctx, env, choice)
	}
	if err != nil {
		return err
	}
	if s.ui.mr {
		s.ui.Record(env, "environment-removed", choice)
		return nil
	}
	s.ui.Say("Environment " + env + " removed. Its egress rules, SSH-agent policy and introspection grants are forgotten.")
	if len(plugins) > 0 {
		s.ui.Say("The data of the plugin " + strings.Join(plugins, ", ") + " was deleted with it.")
	}
	switch choice {
	case "keep":
		s.ui.Say(fmt.Sprintf("Its volumes are kept: `%s volume list --env %s` lists them, and `%s volume delete NAME --env %s` deletes one.", s.a.Prog, env, s.a.Prog, env))
	case "delete":
		s.ui.Say("Its volumes are deleted.")
	}
	return nil
}

// pluginDataSaid is the line that says what becomes of the data of plugins when an environment is removed: no choice, and no way to keep it.
func pluginDataSaid(plugins []string) string {
	return fmt.Sprintf("  The data of the plugin %s (what it keeps in its volume: its keys, grants and the like) is deleted with the environment, whatever you answer: it is not kept.", strings.Join(plugins, ", "))
}

// personsVolumes are the volumes that a person decides about: not the data of plugins, which is deleted with the environment.
func personsVolumes(all []api.Volume) []api.Volume {
	return slices.DeleteFunc(slices.Clone(all), func(v api.Volume) bool { return api.PluginOfSource(v.Source) != "" })
}

func hasPersonsVolume(all []api.Volume) bool { return len(personsVolumes(all)) > 0 }

// pluginsOf names, sorted, the plugins whose data the volumes hold.
func pluginsOf(all []api.Volume) []string {
	var out []string
	for _, v := range all {
		if p := api.PluginOfSource(v.Source); p != "" {
			out = append(out, p)
		}
	}
	slices.Sort(out)
	return slices.Compact(out)
}
