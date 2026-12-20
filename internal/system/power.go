package system

import "context"

// Systemctl controls the host through systemd.
type Systemctl struct{ Runner Runner }

func (s Systemctl) run(ctx context.Context, args ...string) error {
	r := s.Runner
	if r == nil {
		r = ExecRunner{}
	}
	_, err := r.Run(ctx, "systemctl", args...)
	return err
}

// Poweroff asks systemd to power the machine off. On WSL this stops the
// distro; whether it also stops the WSL VM is not something this code decides.
func (s Systemctl) Poweroff(ctx context.Context) error { return s.run(ctx, "poweroff") }
