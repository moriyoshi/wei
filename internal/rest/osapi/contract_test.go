package osapi

import (
	"bytes"
	"io"
	"net/http"
	"os"
	"strings"
	"testing"

	oscli "github.com/lxc/incus-os/incus-osd/cli"
)

// runCLI runs upstream's own `incus admin os` command tree against the fake
// incusd, so what is checked is that the real client can read our replies,
// not that we match our own idea of them. The commands print to os.Stdout.
func runCLI(t *testing.T, e *testEnv, args ...string) (stdout string, err error) {
	t.Helper()
	cmd := oscli.NewCommand(&oscli.Args{
		DefaultListFormat: "table",
		DoHTTP: func(_ string, req *http.Request) (*http.Response, error) {
			u := *req.URL
			u.Scheme = "http"
			u.Host = strings.TrimPrefix(e.incusd.URL, "http://")
			req.URL = &u
			req.RequestURI = ""
			return http.DefaultClient.Do(req)
		},
	})
	cmd.SetArgs(args)
	var errBuf bytes.Buffer
	cmd.SetErr(&errBuf)
	cmd.SetOut(&errBuf)

	r, w, perr := os.Pipe()
	if perr != nil {
		t.Fatal(perr)
	}
	old := os.Stdout
	os.Stdout = w
	done := make(chan string, 1)
	go func() { b, _ := io.ReadAll(r); done <- string(b) }()
	err = cmd.Execute()
	os.Stdout = old
	w.Close()
	out := <-done
	r.Close()
	if err != nil {
		err = &cliError{err: err, stderr: errBuf.String()}
	}
	return out, err
}

type cliError struct {
	err    error
	stderr string
}

func (c *cliError) Error() string { return c.err.Error() + " " + c.stderr }

func TestUpstreamCLIContract(t *testing.T) {
	e := startEnv(t, nil)
	e.runner.out["journalctl"] = `{"MESSAGE":"one","SYSLOG_IDENTIFIER":"incus-osd","__REALTIME_TIMESTAMP":"1765800000000000"}` + "\n" +
		`{"MESSAGE":"other","SYSLOG_IDENTIFIER":"sshd","__REALTIME_TIMESTAMP":"1765800000000001"}` + "\n"

	tests := []struct {
		name string
		args []string
		want []string // substrings of the output
		not  []string
	}{
		{"info", []string{"info"}, []string{
			"Hostname: wsl-box", "OS: Debian GNU/Linux 13", "Uptime: 1h23m20s", "Processor: Test CPU", "Memory: 8GiB",
			"eth0: 192.168.0.5", "incusbr0: 10.4.5.1", "Applications:", "incus (7.7)",
			"Degraded security state: Secure Boot is disabled",
		}, []string{"IncusOS", "encryption recovery keys"}},
		{"application list", []string{"application", "list"}, []string{"incus"}, nil},
		{"application show", []string{"application", "show", "incus"}, []string{"friendly_version: \"7.7\"", "is_primary: true", "pin_current_versions"}, nil},
		{"service list", []string{"service", "list"}, []string{"ceph", "iscsi", "lvm", "ovn"}, nil},
		{"service show", []string{"service", "show", "ovn"}, []string{"enabled: false"}, nil},
		{"system network show", []string{"system", "network", "show"}, []string{"eth0", "hwaddr", "instances"}, nil},
		{"system security show", []string{"system", "security", "show"}, []string{"system_state_is_trusted: false", "secure_boot_enabled: false", "not trusted"}, nil},
		{"system storage show", []string{"system", "storage", "show"}, []string{"drives", "sda", "root_partition"}, nil},
		{"system update show", []string{"system", "update", "show"}, []string{"check_frequency: never", "status:"}, nil},
		{"system resources show", []string{"system", "resources", "show"}, []string{"architecture: x86_64", "total: 4"}, nil},
		{"license list", []string{"license", "list"}, []string{"debian", "incus", "local", "wei"}, nil},
		{"license show", []string{"license", "show", "debian", "incus"}, []string{"Incus is Apache-2.0"}, nil},
		{"debug processes", []string{"debug", "processes"}, []string{"/sbin/init"}, nil},
		{"debug log", []string{"debug", "log", "--entries", "10"}, []string{"one"}, nil},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			out, err := runCLI(t, e, tt.args...)
			if err != nil {
				t.Fatalf("%v\noutput: %s", err, out)
			}
			for _, w := range tt.want {
				if !strings.Contains(out, w) {
					t.Errorf("output lacks %q:\n%s", w, out)
				}
			}
			for _, n := range tt.not {
				if strings.Contains(out, n) {
					t.Errorf("output has %q:\n%s", n, out)
				}
			}
		})
	}

	// info reads incus-osd's own log lines only; ours are filtered out by the
	// CLI because they come from another identifier, which is accurate.
	out, _ := runCLI(t, e, "info")
	if strings.Contains(out, "Log:") && !strings.Contains(out, "one") {
		t.Errorf("log section: %s", out)
	}
}

func TestUpstreamCLIActions(t *testing.T) {
	e := startEnv(t, nil)
	tests := []struct {
		name  string
		args  []string
		event string
		ch    func() chan string
	}{
		{"application restart", []string{"application", "restart", "incus", "--force"}, "restart", func() chan string { return e.app.events }},
		{"application start", []string{"application", "start", "incus"}, "start", func() chan string { return e.app.events }},
		{"application check-update", []string{"application", "check-update", "incus"}, "check-update", func() chan string { return e.app.events }},
		{"system update check", []string{"system", "update", "check", "--force"}, "check-update", func() chan string { return e.app.events }},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if out, err := runCLI(t, e, tt.args...); err != nil {
				t.Fatalf("%v\n%s", err, out)
			}
			if tt.event != "start" {
				<-e.clock.seen
				e.clock.fire()
			}
			if got := recv(t, tt.ch()); got != tt.event {
				t.Fatalf("event = %q", got)
			}
		})
	}
	t.Run("stop is refused with the server's message", func(t *testing.T) {
		_, err := runCLI(t, e, "application", "stop", "incus", "--force")
		if err == nil || !strings.Contains(err.Error(), "fallback listener") {
			t.Fatalf("err = %v", err)
		}
	})
	t.Run("unsupported commands report 501", func(t *testing.T) {
		_, err := runCLI(t, e, "system", "kernel", "show")
		if err == nil || !strings.Contains(err.Error(), "not implemented") {
			t.Fatalf("err = %v", err)
		}
		_, err = runCLI(t, e, "application", "show", "nothing")
		if err == nil || !strings.Contains(err.Error(), "not found") {
			t.Fatalf("err = %v", err)
		}
	})
}
