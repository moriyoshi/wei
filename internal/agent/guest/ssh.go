//go:build !windows

package guest

import (
	"context"
	"fmt"
	"io"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/moriyoshi/wei/internal/agent/api"
)

// manageSSH reports on the SSH server and, with start, makes sure it runs and
// is enabled. It never installs packages: a guest without sshd is reported as
// such and the supervisor falls back to exec.
func manageSSH(ctx context.Context, start bool) api.SSHState {
	var st api.SSHState
	if _, err := lookTool("sshd"); err != nil {
		st.Detail = "no SSH server is installed in this machine"
		return st
	}
	st.Available = true
	detail := []string{}

	if len(hostKeyFiles()) == 0 && start {
		if out, err := runCmd(ctx, 60*time.Second, "ssh-keygen", "-A"); err != nil {
			detail = append(detail, "generating host keys failed: "+out)
		}
	}
	st.Port = sshPort(ctx)
	st.Running = sshRunning(st.Port)

	init := detectInit()
	if start {
		if !st.Running {
			if err := startSSH(ctx, init); err != nil {
				detail = append(detail, "starting sshd: "+err.Error())
			}
			for i := 0; i < 40 && !st.Running; i++ {
				st.Running = sshRunning(st.Port)
				if !st.Running {
					time.Sleep(125 * time.Millisecond)
				}
			}
		}
		switch init {
		case "systemd":
			if unit := sshUnit(ctx); unit != "" {
				_, err := runCmd(ctx, 30*time.Second, "systemctl", "enable", unit)
				st.Enabled = err == nil
			}
		case "openrc":
			if _, err := runCmd(ctx, 30*time.Second, "rc-update", "add", "sshd", "default"); err == nil {
				st.Enabled = true
			}
		default:
			detail = append(detail, "no init system: sshd was started directly and will not survive a reboot")
		}
	} else {
		st.Enabled = sshEnabled(ctx, init)
	}
	for _, f := range hostKeyFiles() {
		if k := publicKeyLine(f); k != "" {
			st.HostKeys = append(st.HostKeys, k)
		}
	}
	st.Detail = strings.Join(detail, "; ")
	return st
}

func hostKeyFiles() []string {
	m, _ := filepath.Glob("/etc/ssh/ssh_host_*_key.pub")
	return m
}

func publicKeyLine(path string) string {
	b, err := os.ReadFile(path)
	if err != nil {
		return ""
	}
	f := strings.Fields(string(b))
	if len(f) < 2 || len(b) > 4096 {
		return ""
	}
	return f[0] + " " + f[1]
}

func sshPort(ctx context.Context) int {
	out, err := runCmd(ctx, 5*time.Second, "sshd", "-T")
	if err == nil {
		for _, l := range strings.Split(out, "\n") {
			if f := strings.Fields(l); len(f) == 2 && f[0] == "port" {
				if p, err := strconv.Atoi(f[1]); err == nil && p > 0 && p < 65536 {
					return p
				}
			}
		}
	}
	return 22
}

// sshRunning reports whether a server accepts connections on port: something listens for them (see listeningOn; it leaves no
// trace in the server's log), and where the machine has no table of listeners, an SSH server answers on loopback (bannerAt).
func sshRunning(port int) bool {
	if ok, err := listeningOn(port); err == nil {
		return ok
	}
	return bannerAt(port)
}

// bannerAt reports whether an SSH server answers on loopback. It reads the whole identification line, so that sshd logs only
// that a connection closed, and not an error for a client that left in the middle of it. It is the way for systems where
// sshRunning cannot look at the listeners, and callers should not use it often: sshd logs every connection.
func bannerAt(port int) bool {
	for _, host := range []string{"127.0.0.1", "::1"} {
		c, err := net.DialTimeout("tcp", net.JoinHostPort(host, strconv.Itoa(port)), 500*time.Millisecond)
		if err != nil {
			continue
		}
		buf := make([]byte, 255)
		_ = c.SetReadDeadline(time.Now().Add(time.Second))
		n, _ := io.ReadAtLeast(c, buf, 4)
		c.Close()
		if n >= 4 && string(buf[:4]) == "SSH-" {
			return true
		}
	}
	return false
}

func sshUnit(ctx context.Context) string {
	for _, u := range []string{"ssh.service", "sshd.service"} {
		out, _ := runCmd(ctx, 10*time.Second, "systemctl", "list-unit-files", u, "--no-legend")
		if strings.HasPrefix(strings.TrimSpace(out), u) {
			return u
		}
	}
	return ""
}

func sshEnabled(ctx context.Context, init string) bool {
	switch init {
	case "systemd":
		for _, u := range []string{"ssh.service", "sshd.service", "ssh.socket", "sshd.socket"} {
			out, _ := runCmd(ctx, 10*time.Second, "systemctl", "is-enabled", u)
			if out == "enabled" {
				return true
			}
		}
	case "openrc":
		out, _ := runCmd(ctx, 10*time.Second, "rc-update", "show", "default")
		return strings.Contains(out, "sshd")
	}
	return false
}

func startSSH(ctx context.Context, init string) error {
	switch init {
	case "systemd":
		if unit := sshUnit(ctx); unit != "" {
			_, err := runCmd(ctx, 60*time.Second, "systemctl", "start", unit)
			return err
		}
	case "openrc":
		if _, err := runCmd(ctx, 60*time.Second, "rc-service", "sshd", "start"); err == nil {
			return nil
		}
		// OpenRC installed but not the init that booted this guest (a
		// container): fall through to starting sshd ourselves.
	}
	// Privilege separation directories that service managers normally create.
	for _, d := range []string{"/run/sshd", "/var/empty", "/var/run/sshd"} {
		_ = os.MkdirAll(d, 0o755)
	}
	path, err := lookTool("sshd")
	if err != nil {
		return err
	}
	cmd := exec.Command(path)
	cmd.Env = toolEnv()
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	if out, err := cmd.CombinedOutput(); err != nil {
		return fmt.Errorf("%w: %s", err, strings.TrimSpace(string(out)))
	}
	return nil
}
