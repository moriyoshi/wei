package vagrantcli

import (
	"errors"
	"fmt"
	"io"
	"os"
	"strings"

	"github.com/moriyoshi/wei/api"
)

// TailnetKeyCmd is `tailnet key`: the auth key that machines join the tailnet with. Without --env it is the host-wide key; with
// it, the key of one environment, which its machines use instead. The key is write-only: it is read from a file, from standard
// input or from a terminal that does not echo it, never from an argument, and nothing ever shows it again.
type TailnetKeyCmd struct {
	Set    TailnetKeySetCmd    `cmd:"" help:"Keeps an auth key (read from a file, from standard input or from the terminal; never an argument)."`
	Remove TailnetKeyRemoveCmd `cmd:"" help:"Takes an auth key away (the machines already on the network stay)."`
	Status TailnetKeyStatusCmd `cmd:"" default:"withargs" help:"Shows which keys are kept (never the keys)."`
}

type TailnetKeySetCmd struct {
	Env         string `name:"env" help:"Keep the key for this environment: its machines use it instead of the host-wide key. Without it, the host-wide key."`
	AuthKeyFile string `name:"auth-key-file" type:"path" help:"Read the key from this file."`
	AuthKey     string `name:"auth-key" help:"Only '-' is accepted: read the key from standard input. The key itself is refused here: an argument is seen by every program on the computer and kept in the shell's history."`
	Ephemeral   bool   `name:"ephemeral" help:"For --env: the devices that join with this key are ephemeral (the key must have been made so)."`
}

func (c *TailnetKeySetCmd) Run(s *session) error { return s.tailnetKeySet(c) }

type TailnetKeyRemoveCmd struct {
	Env string `name:"env" help:"Take the key of this environment away. Without it, the host-wide key."`
}

func (c *TailnetKeyRemoveCmd) Run(s *session) error { return s.tailnetKeyRemove(c) }

type TailnetKeyStatusCmd struct {
	Env string `name:"env" help:"Show this environment only."`
}

func (c *TailnetKeyStatusCmd) Run(s *session) error { return s.tailnetKeyStatus(c) }

// refusedAsArgument is what a person is told who gave the key as an argument; the message never repeats the key.
const refusedAsArgument = "--auth-key does not take the key itself: an argument is visible to every program on this computer and is kept in the shell's history. " +
	"Put the key in a file and use --auth-key-file PATH, or pipe it in with --auth-key - , or run the command on a terminal and type it there (it is not shown). " +
	"If you just typed the key on a command line, delete that line from your history and make a new key."

// tailnetKeySecret reads the key from the one place the person named.
func (s *session) tailnetKeySecret(c *TailnetKeySetCmd) (string, error) {
	if c.AuthKey != "" && c.AuthKey != "-" {
		return "", failf("%s", refusedAsArgument)
	}
	if c.AuthKey != "" && c.AuthKeyFile != "" {
		return "", failf("Give the key in one way: --auth-key-file PATH or --auth-key -, not both.")
	}
	var key string
	switch {
	case c.AuthKeyFile != "":
		b, err := os.ReadFile(c.AuthKeyFile)
		if err != nil {
			var pe *os.PathError
			if errors.As(err, &pe) {
				err = pe.Err
			}
			return "", failf("The key file %s can't be read: %v.", c.AuthKeyFile, err)
		}
		key = string(b)
	case c.AuthKey == "-":
		b, err := io.ReadAll(io.LimitReader(s.a.Stdin, 4096))
		if err != nil {
			return "", failf("The key could not be read from standard input.")
		}
		key = string(b)
	default:
		if !s.interactive() {
			return "", failf("No key was given, and there is no terminal to ask on. Use --auth-key-file PATH, or --auth-key - to read it from standard input.")
		}
		s.ui.Prompt("Auth key (not shown): ")
		k, err := s.a.ReadSecret(s.a.Stdin)
		s.ui.Prompt("\n")
		if err != nil {
			return "", failf("No key was entered.")
		}
		key = k
	}
	key = strings.TrimSpace(key)
	if key == "" {
		return "", failf("The key is empty.")
	}
	s.ui.mask.Add(key) // whatever is printed from here on does not show it
	return key, nil
}

func (s *session) tailnetKeySet(c *TailnetKeySetCmd) error {
	if c.Ephemeral && c.Env == "" {
		return failf("--ephemeral belongs to a key of an environment: give --env NAME. (The host-wide key is as it was made; its devices follow the program's own --ephemeral option.)")
	}
	key, err := s.tailnetKeySecret(c)
	if err != nil {
		return err
	}
	if err := s.daemon(false); err != nil {
		return err
	}
	if c.Env == "" {
		if _, err := s.cl.SetTailnetAuthKey(s.ctx, key); err != nil {
			return s.keyError(err)
		}
		s.ui.Info("", "The host-wide auth key is kept. Machines of environments without a key of their own use it when they join; the host program takes it within a moment.")
		return nil
	}
	if _, err := s.cl.SetEnvironmentTailnetKey(s.ctx, c.Env, key, c.Ephemeral); err != nil {
		return s.keyError(err)
	}
	extra := ""
	if c.Ephemeral {
		extra = " Its devices are ephemeral."
	}
	s.ui.Info("", fmt.Sprintf("The auth key of environment %s is kept by the host program. Machines of the environment use it when they join, not the host-wide key.%s Machines that are on the network already keep the key they joined with.", c.Env, extra))
	return nil
}

// keyError is an error of a key request in words; what the daemon said never holds the key.
func (s *session) keyError(err error) error {
	return failf("%s", s.explain(err))
}

func (s *session) tailnetKeyRemove(c *TailnetKeyRemoveCmd) error {
	if err := s.daemon(false); err != nil {
		return err
	}
	if c.Env == "" {
		if _, err := s.cl.ClearTailnetAuthKey(s.ctx); err != nil {
			return s.keyError(err)
		}
		s.ui.Info("", "The host-wide auth key is removed. Machines on the network stay; machines that join later need a key (the environment's own, or a new host-wide one).")
		return nil
	}
	if _, err := s.cl.ClearEnvironmentTailnetKey(s.ctx, c.Env); err != nil {
		return s.keyError(err)
	}
	s.ui.Info("", fmt.Sprintf("The auth key of environment %s is removed: its machines use the host-wide key when they join. Machines on the network stay.", c.Env))
	return nil
}

func yesNo(b bool, yes, no string) string {
	if b {
		return yes
	}
	return no
}

func (s *session) tailnetKeyStatus(c *TailnetKeyStatusCmd) error {
	if err := s.daemon(false); err != nil {
		return err
	}
	if c.Env != "" {
		k, err := s.cl.EnvironmentTailnetKey(s.ctx, c.Env)
		if err != nil {
			return s.keyError(err)
		}
		s.printEnvKey(k)
		return nil
	}
	host, err := s.cl.TailnetAuthKey(s.ctx)
	if err != nil {
		return s.keyError(err)
	}
	ov, err := s.cl.Tailnet(s.ctx)
	if err != nil {
		return err
	}
	if s.ui.mr {
		s.ui.Record("", "tailnet-host-key", fmt.Sprint(host.AuthKeySet))
	} else {
		s.ui.Say("Host-wide auth key: " + yesNo(host.AuthKeySet, "kept", "none") + ".")
	}
	for _, k := range ov.EnvironmentKeys {
		s.printEnvKey(k)
	}
	if len(ov.EnvironmentKeys) == 0 && !s.ui.mr {
		s.ui.Say("No environment has a key of its own: every machine joins with the host-wide key.")
	}
	return nil
}

func (s *session) printEnvKey(k api.TailnetEnvKey) {
	env := string(k.Environment)
	if s.ui.mr {
		s.ui.Record(env, "tailnet-env-key", fmt.Sprint(k.AuthKeySet))
		s.ui.Record(env, "tailnet-env-key-held", fmt.Sprint(k.Held))
		s.ui.Record(env, "tailnet-env-key-ephemeral", fmt.Sprint(k.Ephemeral))
		if k.Tailnet != "" {
			s.ui.Record(env, "tailnet-env-tailnet", k.Tailnet)
		}
		return
	}
	if !k.AuthKeySet {
		s.ui.Say(fmt.Sprintf("Environment %s: no key of its own; its machines join with the host-wide key.", env))
		return
	}
	line := fmt.Sprintf("Environment %s: has a key of its own", env)
	if k.Ephemeral {
		line += " (ephemeral devices)"
	}
	if k.Tailnet != "" {
		line += "; its devices are on " + k.Tailnet
	}
	s.ui.Say(line + ".")
	if !k.Held {
		s.ui.Say(fmt.Sprintf("  The host program does not say that it has this key: if it stays so, set it again with `%s tailnet key set --env %s`.", s.a.Prog, env))
	}
}
