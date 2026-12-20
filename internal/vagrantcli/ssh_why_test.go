package vagrantcli

import (
	"errors"
	"strings"
	"testing"

	"github.com/moriyoshi/wei/api"
)

func TestNoSSHServerWhySaysWhatTheDaemonKnows(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		name string
		err  error
		want []string
		not  []string
	}{
		{"nothing known", errNoSSHServer, []string{"no SSH server", "cloud images"}, []string{"found by itself"}},
		{"absent, watched", &noSSHServerError{ssh: &api.SSHStatus{State: api.SSHAbsent, Watching: true}}, []string{"no SSH server", "found by itself"}, nil},
		{"absent, an older agent", &noSSHServerError{ssh: &api.SSHStatus{State: api.SSHAbsent}}, []string{"no SSH server"}, []string{"found by itself"}},
		{"stopped, watched", &noSSHServerError{ssh: &api.SSHStatus{State: api.SSHStopped, Watching: true}}, []string{"installed but isn't running", "found by itself"}, []string{"cloud images"}},
	} {
		got := noSSHServerWhy(c.err)
		for _, w := range c.want {
			if !strings.Contains(got, w) {
				t.Errorf("%s: %q lacks %q", c.name, got, w)
			}
		}
		for _, w := range c.not {
			if strings.Contains(got, w) {
				t.Errorf("%s: %q has %q", c.name, got, w)
			}
		}
	}
	if !errors.Is(&noSSHServerError{}, errNoSSHServer) {
		t.Error("the typed error is not errNoSSHServer")
	}
}
