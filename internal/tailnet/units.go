package tailnet

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"strings"
	"time"
)

// The units of the host program, which the daemon starts while the feature is on and stops when it is turned off. The path unit
// takes a new host-wide auth key into the service (it restarts the service when the key file changes).
const (
	ServiceUnit = "wei-tailscale.service"
	PathUnit    = "wei-tailscale.path"
)

// Units starts and stops the host program's units.
type Units interface {
	// Start starts the units (nothing happens to a running one). It returns when systemd has started the service.
	Start(ctx context.Context) error
	// Stop stops them. The devices keep their keys.
	Stop(ctx context.Context) error
	// Active says whether the service is running.
	Active(ctx context.Context) bool
}

// RunFunc runs a program and returns its output.
type RunFunc func(ctx context.Context, name string, args ...string) ([]byte, error)

// Systemctl is Units for a computer that systemd runs. The daemon runs as root, so systemd needs no other permission for it (no
// polkit); the program that stops and starts is `systemctl`, which the daemon's other features use as well.
type Systemctl struct {
	// Run runs systemctl; default: it is executed.
	Run RunFunc
}

// SystemdRuns says whether systemd is this computer's init system (the same test that sd_booted makes).
func SystemdRuns() bool {
	st, err := os.Stat("/run/systemd/system")
	return err == nil && st.IsDir()
}

func execRun(ctx context.Context, name string, args ...string) ([]byte, error) {
	cmd := exec.CommandContext(ctx, name, args...)
	cmd.Env = []string{"PATH=/usr/sbin:/usr/bin:/sbin:/bin", "LC_ALL=C", "SYSTEMD_COLORS=0"}
	return cmd.CombinedOutput()
}

func (s Systemctl) run(ctx context.Context, args ...string) ([]byte, error) {
	r := s.Run
	if r == nil {
		r = execRun
	}
	return r(ctx, "systemctl", args...)
}

// firstLine cuts what systemctl says to one short line for a person.
func firstLine(b []byte) string {
	t := strings.TrimSpace(string(b))
	if i := strings.IndexByte(t, '\n'); i >= 0 {
		t = t[:i]
	}
	if len(t) > 200 {
		t = t[:200]
	}
	return t
}

// Start implements Units.
func (s Systemctl) Start(ctx context.Context) error {
	ctx, cancel := context.WithTimeout(ctx, 60*time.Second)
	defer cancel()
	if out, err := s.run(ctx, "start", "--", PathUnit, ServiceUnit); err != nil {
		return fmt.Errorf("systemctl start %s: %s", ServiceUnit, errText(err, out))
	}
	return nil
}

// Stop implements Units.
func (s Systemctl) Stop(ctx context.Context) error {
	ctx, cancel := context.WithTimeout(ctx, 45*time.Second)
	defer cancel()
	if out, err := s.run(ctx, "stop", "--", ServiceUnit, PathUnit); err != nil {
		return fmt.Errorf("systemctl stop %s: %s", ServiceUnit, errText(err, out))
	}
	return nil
}

// Active implements Units.
func (s Systemctl) Active(ctx context.Context) bool {
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	out, _ := s.run(ctx, "is-active", "--", ServiceUnit)
	return strings.TrimSpace(string(out)) == "active"
}

func errText(err error, out []byte) string {
	if t := firstLine(out); t != "" {
		return t
	}
	var ee *exec.ExitError
	if errors.As(err, &ee) {
		return ee.Error()
	}
	return err.Error()
}
