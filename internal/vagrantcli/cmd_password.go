package vagrantcli

import (
	"errors"
	"fmt"
	"os"

	"github.com/moriyoshi/wei/api"
	"github.com/moriyoshi/wei/client"
	"github.com/moriyoshi/wei/internal/logtext"
)

// PasswordCmd is `password`: the password of the user that a Windows machine signs in on its console (docs/windows.md).
type PasswordCmd struct {
	Args  []string `arg:"" optional:"" name:"machine" help:"The machine (one)."`
	Reset bool     `help:"Make a new password, set it on the user whatever the user has now, and turn automatic sign-in on. For a password that was changed in the machine. The new password is not printed: run the command again without --reset."`
}

// Help is the paragraph above the options.
func (PasswordCmd) Help() string {
	return "A Windows machine's user is signed in on its console at boot with a password that the daemon made and keeps (docs/windows.md); this prints it, for when the screen is locked or the user has signed out. On a terminal it prints the user and the password; piped or redirected it prints the password alone, so `password | clip.exe` and `$(password)` work. It is not printed with --machine-readable, and not into the logs of the daemon. It works on the daemon's Unix socket only, as the other commands do."
}

func (c *PasswordCmd) Run(s *session) error {
	env, name, err := s.oneMachineTarget(c.Args, "password")
	if err != nil {
		return err
	}
	if c.Reset {
		st, err := s.cl.ResetSignIn(s.ctx, env, name)
		if err != nil {
			return s.passwordErr(err, name)
		}
		s.ui.Say(fmt.Sprintf("%s: a new password is set for %s and the console signs it in at boot. `%s password %s` shows it.", name, st.User, s.a.Prog, name))
		return nil
	}
	if s.ui.mr {
		return usagef("the password is not put into the machine-readable output; run it without --machine-readable")
	}
	v, err := s.cl.SignInPassword(s.ctx, env, name)
	if err != nil {
		return s.passwordErr(err, name)
	}
	if f, ok := s.a.Stdout.(*os.File); ok && s.a.IsTerminal(f) {
		s.ui.Raw(fmt.Sprintf("User:     %s\nPassword: %s\n", v.User, v.Password))
		return nil
	}
	s.ui.Raw(v.Password + "\n")
	return nil
}

func (s *session) passwordErr(err error, name string) error {
	var e *client.Error
	if errors.As(err, &e) {
		switch e.Code {
		case api.CodeNoSignIn:
			return failf("%s: %s", name, logtext.Visible(e.Message))
		case api.CodeTooManyAttempts:
			return failf("Too many requests for a password; wait a minute.")
		}
		if e.StatusCode == 501 {
			return failf("This daemon does not set console passwords.")
		}
	}
	return err
}
